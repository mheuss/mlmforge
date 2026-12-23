package networkengine

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// noticeTree is a matrix tree in memory whose root has writerChild below it,
// and writerChild has writerOther below them.
func noticeTree(t *testing.T) rejectedPlacementEnv {
	t.Helper()
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeMatrix)
	tree := rejectedPlacementEnv{events: env.events, store: env.store, writer: func(*testing.T) *TreeWriter {
		w, _ := env.writer()
		return w
	}}
	tree.place(t, writerChild, writerRoot, writerRoot, 0)
	tree.place(t, writerOther, writerChild, writerChild, 0)
	return tree
}

// lastEvent returns the last event of stream.
func lastEvent(t *testing.T, events platform.EventStore, stream string) platform.Event {
	t.Helper()
	last, err := events.ReadLastEvent(context.Background(), stream)
	require.NoError(t, err)
	require.NotNil(t, last, "events in stream %s", stream)
	return *last
}

// noticesOf returns the notices e gives over tree's stores.
func noticesOf(t *testing.T, tree rejectedPlacementEnv, e platform.Event) []Notice {
	t.Helper()
	got, err := NewNoticeReader(tree.events, tree.store).Notices(context.Background(), e)
	require.NoError(t, err)
	return got
}

func TestNoticeReader_ARemovalIntoTheTankGivesOneNoticePerPerson(t *testing.T) {
	tree := noticeTree(t)
	tree.tank(t, writerChild)
	removal := lastEvent(t, tree.events, TreeStreamName(writerTree))
	want := make([]Notice, 0, 2)
	for _, p := range [][2]string{{writerChild, writerRoot}, {writerOther, writerChild}} {
		want = append(want, Notice{Kind: NoticeTanked, TreeID: writerTree, UserID: p[0], SponsorID: p[1], EnrolledAt: writeTime,
			Since: changedAt(t, removal), Actor: &testActor, Reason: testReason,
			EventID: removal.ID, EventPosition: removal.GlobalPosition, EventAt: removal.Timestamp})
	}

	assert.Equal(t, want, noticesOf(t, tree, removal))

	placed, err := tree.writer(t).PlaceFromTank(context.Background(), PlaceFromTankRequest{Actor: testActor, Reason: testReason,
		TreeID: writerTree, UserID: writerChild})
	require.NoError(t, err)
	require.NoError(t, placed.ProjectionErr)
	assert.Equal(t, want, noticesOf(t, tree, removal), "after one of them left the tank")
}

func TestNoticeReader_APlacementAndADropEachGiveOneNotice(t *testing.T) {
	ctx := context.Background()
	for kind, tc := range map[NoticeKind]struct {
		sponsor string
		write   func(w *TreeWriter) (WriteResult, error)
	}{
		NoticePlaced: {writerRoot, func(w *TreeWriter) (WriteResult, error) {
			return w.PlaceFromTank(ctx, PlaceFromTankRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: writerOther,
				SkipWaitingSponsor: true})
		}},
		NoticeDropped: {"", func(w *TreeWriter) (WriteResult, error) {
			return w.DropFromTank(ctx, TankDropRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: writerOther})
		}},
	} {
		t.Run(string(kind), func(t *testing.T) {
			tree := noticeTree(t)
			tree.tank(t, writerChild)
			res, err := tc.write(tree.writer(t))
			require.NoError(t, err)
			require.NoError(t, res.ProjectionErr)
			e := lastEvent(t, tree.events, TreeStreamName(writerTree))

			assert.Equal(t, []Notice{{Kind: kind, TreeID: writerTree, UserID: writerOther, SponsorID: tc.sponsor, Actor: &testActor, Reason: testReason,
				EventID: e.ID, EventPosition: e.GlobalPosition, EventAt: e.Timestamp}}, noticesOf(t, tree, e))
		})
	}
}

func TestNoticeReader_ARefusalGivesANoticeOnlyForACodeThatLeavesSomeoneWaiting(t *testing.T) {
	refusal := func(t *testing.T, code string) (rejectedPlacementEnv, platform.Event) {
		t.Helper()
		tree := noticeTree(t)
		meta, err := newTreeEventMetadata(testActor, testReason)
		require.NoError(t, err)
		event, err := newTreeEvent(EventTypePlacementRefused, PlacementRefusedPayload{TreeID: writerTree, UserID: writerRemoved,
			SponsorID: writerAbsentSponsor, EnrolledAt: writeTime, Operation: RefusedPlace, Code: code, Message: "no"}, meta)
		require.NoError(t, err)
		require.NoError(t, tree.events.Append(context.Background(), RefusalStreamName(writerTree), -1, []platform.NewEvent{event}))
		return tree, lastEvent(t, tree.events, RefusalStreamName(writerTree))
	}
	for _, code := range []string{"SPONSOR_NOT_IN_TREE", "NO_SURVIVING_SPONSOR"} {
		t.Run(code, func(t *testing.T) {
			tree, e := refusal(t, code)

			assert.Equal(t, []Notice{{Kind: NoticeRefused, TreeID: writerTree, UserID: writerRemoved, SponsorID: writerAbsentSponsor,
				Code: code, EnrolledAt: writeTime, Since: e.Timestamp, Actor: &testActor, Reason: testReason,
				EventID: e.ID, EventPosition: e.GlobalPosition, EventAt: e.Timestamp}}, noticesOf(t, tree, e))
		})
	}
	for _, code := range []string{"REMOVAL_DOWNLINE_DOES_NOT_FIT", "SPONSOR_IN_HOLDING_TANK"} {
		t.Run(code, func(t *testing.T) {
			tree, e := refusal(t, code)

			assert.Empty(t, noticesOf(t, tree, e))
		})
	}
}

func TestNoticeReader_OtherEventsGiveNoNotice(t *testing.T) {
	ctx := context.Background()
	tree := noticeTree(t)
	stream, err := tree.events.ReadStream(ctx, TreeStreamName(writerTree), 1, 1)
	require.NoError(t, err)
	require.Equal(t, EventTypeRootAdded, stream[0].Type)
	assert.Empty(t, noticesOf(t, tree, stream[0]))

	slot := 1
	moved, err := tree.writer(t).Move(ctx, MoveRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: writerOther,
		ParentID: writerRoot, Position: &slot})
	require.NoError(t, err)
	require.NoError(t, moved.ProjectionErr)
	assert.Empty(t, noticesOf(t, tree, lastEvent(t, tree.events, TreeStreamName(writerTree))))

	removed, err := tree.writer(t).Remove(ctx, RemoveRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: writerChild})
	require.NoError(t, err)
	require.NoError(t, removed.ProjectionErr)
	assert.Empty(t, noticesOf(t, tree, lastEvent(t, tree.events, TreeStreamName(writerTree))))
}

func TestNoticeReader_AnEventTheStoredTreeHasNotReachedIsNotReady(t *testing.T) {
	tree := noticeTree(t)
	slot := 1
	stuck := appendDirect(t, tree.events, EventTypeNodePlaced, NodePlacedPayload{TreeID: writerTree, UserID: writerRemoved,
		ParentID: writerRoot, SponsorID: writerRoot, Position: &slot, TreeType: treeTypeMatrix, EnrolledAt: writeTime})

	_, err := NewNoticeReader(tree.events, tree.store).Notices(context.Background(), stuck)
	require.ErrorIs(t, err, platform.ErrNotReady)

	_, err = NewNoticeReader(tree.events, NewMemoryTreeStore()).Notices(context.Background(), stuck)
	require.ErrorIs(t, err, platform.ErrNotReady, "a tree with no projection row")
}

func TestNoticeReader_ARejectedEventGivesNoNoticeAndItsRejectionGivesUndone(t *testing.T) {
	for name, stored := range map[string]bool{"a stored placement": true, "a placement never stored": false} {
		t.Run(name, func(t *testing.T) {
			tree := noticeTree(t)
			tree.tank(t, writerChild)
			placed := tree.rejectAbsentSponsor(t, writerChild, 1, stored)
			rejection := lastEvent(t, tree.events, TreeStreamName(writerTree))

			assert.Empty(t, noticesOf(t, tree, placed))
			assert.Equal(t, []Notice{{Kind: NoticeUndone, TreeID: writerTree, Actor: &testActor, Reason: rejectRequest(placed.ID).Reason,
				EventID: rejection.ID, EventPosition: rejection.GlobalPosition, EventAt: rejection.Timestamp, UndoneEventID: placed.ID}},
				noticesOf(t, tree, rejection))
		})
	}
}

func TestNoticeReader_ARejectionOfAnotherEventLeavesTheNoticeInPlace(t *testing.T) {
	tree := noticeTree(t)
	placed := lastEvent(t, tree.events, TreeStreamName(writerTree))
	appendDirect(t, tree.events, EventTypeEventRejected, EventRejectedPayload{TreeID: writerTree, RejectedEventID: testNodeUUID(5),
		RejectedVersion: placed.Version, RejectedType: EventTypeNodePlaced, Reason: "names another event"})

	got := noticesOf(t, tree, placed)

	require.Len(t, got, 1)
	assert.Equal(t, NoticePlaced, got[0].Kind)
}

// noTankRows is a store that finds nobody any event sent to the tank.
type noTankRows struct{ TreeStore }

func (noTankRows) TankedBy(context.Context, string, string) ([]TankedUser, error) { return nil, nil }

func TestNoticeReader_ARemovalIntoTheTankWithNoTankRowsIsAnError(t *testing.T) {
	tree := noticeTree(t)
	tree.tank(t, writerChild)
	removal := lastEvent(t, tree.events, TreeStreamName(writerTree))

	got, err := NewNoticeReader(tree.events, noTankRows{tree.store}).Notices(context.Background(), removal)

	assert.Empty(t, got)
	require.EqualError(t, err, "work out the notices of event "+removal.ID+" (tree.nodes_changed) in stream tree-"+writerTree+
		": the event sends people to the holding tank, and a read of the tank found no entry it made")
	require.NotErrorIs(t, err, platform.ErrNotReady)
}

func TestNoticeReader_AnEventWithNoMetadataNamesNoActor(t *testing.T) {
	tree := noticeTree(t)
	placed := lastEvent(t, tree.events, TreeStreamName(writerTree))
	for name, meta := range map[string]string{"none": "", "null": "null", "no actor": `{"correlation":"x"}`} {
		t.Run(name, func(t *testing.T) {
			placed.Metadata = []byte(meta)

			got := noticesOf(t, tree, placed)

			require.Len(t, got, 1)
			assert.Nil(t, got[0].Actor)
			assert.Empty(t, got[0].Reason)
		})
	}
}

// changedAt returns the time a nodes_changed event's payload holds.
func changedAt(t *testing.T, e platform.Event) time.Time {
	t.Helper()
	var p NodesChangedPayload
	require.NoError(t, json.Unmarshal(e.Payload, &p))
	require.False(t, p.ChangedAt.IsZero())
	return p.ChangedAt
}
