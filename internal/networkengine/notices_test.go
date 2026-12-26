package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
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

func TestNoticeReader_ARootGivesPlaced(t *testing.T) {
	ctx := context.Background()
	env := newWriterEnv()
	w, _ := env.writer()
	res, err := w.AddRoot(ctx, AddRootRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: writerRoot,
		SponsorID: writerOther, TreeType: treeTypeUnilevel})
	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	root := lastEvent(t, env.events, TreeStreamName(writerTree))
	reader := NewNoticeReader(env.events, env.store)

	got, err := reader.Notices(ctx, root)

	require.NoError(t, err)
	assert.Equal(t, []Notice{{Kind: NoticePlaced, TreeID: writerTree, UserID: writerRoot, SponsorID: writerOther, Actor: &testActor, Reason: testReason,
		EventID: root.ID, EventPosition: root.GlobalPosition, EventAt: root.Timestamp}}, got)

	appendDirect(t, env.events, EventTypeEventRejected, EventRejectedPayload{TreeID: writerTree, RejectedEventID: root.ID,
		RejectedVersion: root.Version, RejectedType: EventTypeRootAdded, Reason: "r"})
	got, err = reader.Notices(ctx, root)
	require.NoError(t, err)
	assert.Empty(t, got, "once the next event rejects the root")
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

// stubReads is a store whose reads for notices give what a test sets.
type stubReads struct {
	TreeStore
	beforeVersion func()
	versionErr    error
	tanked        []TankedUser
	tankedErr     error
}

func (s stubReads) ProjectedVersion(ctx context.Context, tree string) (int64, bool, error) {
	if s.beforeVersion != nil {
		s.beforeVersion()
	}
	if s.versionErr != nil {
		return 0, false, s.versionErr
	}
	return s.TreeStore.ProjectedVersion(ctx, tree)
}

func (s stubReads) TankedBy(context.Context, string, string) ([]TankedUser, error) {
	return s.tanked, s.tankedErr
}

// brokenStream is an event store whose stream reads fail.
type brokenStream struct{ err error }

func (s brokenStream) ReadStream(context.Context, string, int64, int64) ([]platform.Event, error) {
	return nil, s.err
}

func TestNoticeReader_ARemovalIntoTheTankWithNoTankRowsIsAnError(t *testing.T) {
	tree := noticeTree(t)
	tree.tank(t, writerChild)
	removal := lastEvent(t, tree.events, TreeStreamName(writerTree))

	got, err := NewNoticeReader(tree.events, stubReads{TreeStore: tree.store}).Notices(context.Background(), removal)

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

func TestNoticeReader_ARejectionThatLandsBeforeTheVersionReadGivesNoNotice(t *testing.T) {
	ctx := context.Background()
	tree := noticeTree(t)
	tree.tank(t, writerChild)
	slot := 1
	placed := appendDirect(t, tree.events, EventTypeNodePlaced, NodePlacedPayload{TreeID: writerTree, UserID: writerChild,
		ParentID: writerRoot, SponsorID: writerAbsentSponsor, Position: &slot, TreeType: treeTypeMatrix, EnrolledAt: writeTime})
	store := stubReads{TreeStore: tree.store, beforeVersion: func() {
		res, err := tree.writer(t).Reject(ctx, rejectRequest(placed.ID))
		require.NoError(t, err)
		require.NoError(t, res.ProjectionErr)
	}}

	got, err := NewNoticeReader(tree.events, store).Notices(ctx, placed)

	require.NoError(t, err)
	assert.Empty(t, got)
}

func TestNoticeReader_ARejectionThatSpellsTheEventIDInUppercaseCounts(t *testing.T) {
	tree := noticeTree(t)
	placed := lastEvent(t, tree.events, TreeStreamName(writerTree))
	appendDirect(t, tree.events, EventTypeEventRejected, EventRejectedPayload{TreeID: writerTree,
		RejectedEventID: strings.ToUpper(placed.ID), RejectedVersion: placed.Version, RejectedType: EventTypeNodePlaced, Reason: "r"})

	assert.Empty(t, noticesOf(t, tree, placed))
}

func TestNoticeReader_AFailedReadIsAnError(t *testing.T) {
	tree := noticeTree(t)
	tree.tank(t, writerChild)
	removal := lastEvent(t, tree.events, TreeStreamName(writerTree))
	failure := errors.New("connection reset")
	for name, reader := range map[string]*NoticeReader{
		"the stored version": NewNoticeReader(tree.events, stubReads{TreeStore: tree.store, versionErr: failure}),
		"the next event":     NewNoticeReader(brokenStream{failure}, tree.store),
		"the tank":           NewNoticeReader(tree.events, stubReads{TreeStore: tree.store, tankedErr: failure}),
	} {
		t.Run(name, func(t *testing.T) {
			got, err := reader.Notices(context.Background(), removal)

			require.ErrorIs(t, err, failure)
			require.NotErrorIs(t, err, platform.ErrNotReady)
			assert.Empty(t, got)
		})
	}
}

func TestNoticeReader_AnEventThatDoesNotDecodeIsAnError(t *testing.T) {
	tree := noticeTree(t)
	last := lastEvent(t, tree.events, TreeStreamName(writerTree))
	toTank := `{"changed_at":"2026-01-01T00:00:00Z","steps":[{"kind":"detach_subtree","user_id":"u","to_tank":true}]}`
	store := stubReads{TreeStore: tree.store, tanked: []TankedUser{{UserID: writerChild}}}
	for eventType, payload := range map[string]string{
		EventTypeRootAdded:        `{}`,
		EventTypeNodePlaced:       `{}`,
		EventTypeTankEntryDropped: `{}`,
		EventTypeEventRejected:    `{}`,
		EventTypeNodesChanged:     toTank,
		EventTypePlacementRefused: `{"code":"SPONSOR_NOT_IN_TREE"}`,
	} {
		for name, change := range map[string]func(e *platform.Event){
			"payload":  func(e *platform.Event) { e.Payload = []byte(`[]`) },
			"metadata": func(e *platform.Event) { e.Metadata = []byte(`[]`) },
		} {
			t.Run(eventType+" "+name, func(t *testing.T) {
				e := last
				e.Type, e.Payload = eventType, []byte(payload)
				if eventType == EventTypePlacementRefused {
					e.Stream = RefusalStreamName(writerTree)
				}
				reader := NewNoticeReader(tree.events, store)
				control, err := reader.Notices(context.Background(), e)
				require.NoError(t, err)
				require.Len(t, control, 1, "the control: the event as it was")
				change(&e)

				got, err := reader.Notices(context.Background(), e)

				require.ErrorContains(t, err, "unmarshal")
				require.NotErrorIs(t, err, platform.ErrNotReady)
				assert.Empty(t, got)
			})
		}
	}
}

func TestNoticeReader_ARejectionThatDoesNotDecodeIsAnError(t *testing.T) {
	tree := noticeTree(t)
	placed := lastEvent(t, tree.events, TreeStreamName(writerTree))
	appendDirect(t, tree.events, EventTypeEventRejected, []int{})

	got, err := NewNoticeReader(tree.events, tree.store).Notices(context.Background(), placed)

	require.ErrorContains(t, err, "unmarshal")
	assert.Empty(t, got)
}

func TestNoticeReader_ADetachThatSkipsTheTankGivesNoNotice(t *testing.T) {
	tree := noticeTree(t)
	e := lastEvent(t, tree.events, TreeStreamName(writerTree))
	e.Type = EventTypeNodesChanged
	var err error
	e.Payload, err = json.Marshal(NodesChangedPayload{TreeID: writerTree, ChangedAt: writeTime,
		Steps: []ChangeStep{{Kind: StepDetachSubtree, UserID: writerChild, ToTank: ptrTo(false)}}})
	require.NoError(t, err)

	assert.Empty(t, noticesOf(t, tree, e))
}

func TestNoticeReader_ATankedPersonWithNoSponsorNamesNone(t *testing.T) {
	tree := noticeTree(t)
	tree.tank(t, writerChild)
	removal := lastEvent(t, tree.events, TreeStreamName(writerTree))
	store := stubReads{TreeStore: tree.store, tanked: []TankedUser{{UserID: writerChild, EnrolledAt: writeTime}}}

	got, err := NewNoticeReader(tree.events, store).Notices(context.Background(), removal)

	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Empty(t, got[0].SponsorID)
}

func TestNoticeReader_AnUnknownEventTypeIsAnError(t *testing.T) {
	tree := noticeTree(t)
	placed := lastEvent(t, tree.events, TreeStreamName(writerTree))
	for name, tc := range map[string]struct{ stream, eventType string }{
		"in the tree stream":         {TreeStreamName(writerTree), "tree.node_paused"},
		"in the refusal stream":      {RefusalStreamName(writerTree), "placement.postponed"},
		"a refusal among the tree":   {TreeStreamName(writerTree), EventTypePlacementRefused},
		"a placement among refusals": {RefusalStreamName(writerTree), EventTypeNodePlaced},
	} {
		t.Run(name, func(t *testing.T) {
			e := placed
			e.Stream, e.Type = tc.stream, tc.eventType

			got, err := NewNoticeReader(tree.events, tree.store).Notices(context.Background(), e)

			assert.Empty(t, got)
			require.EqualError(t, err, "work out the notices of event "+e.ID+" ("+tc.eventType+") in stream "+tc.stream+
				`: the notice reader knows no event type "`+tc.eventType+`" in this stream`)
			require.NotErrorIs(t, err, platform.ErrNotReady)
		})
	}
}

func TestNoticeReader_AnUnknownEventIsNotReadyUntilStoredAndGivesNoNoticeOnceRejected(t *testing.T) {
	tree := noticeTree(t)
	unknown := appendDirect(t, tree.events, "tree.node_paused", map[string]string{})

	_, err := NewNoticeReader(tree.events, tree.store).Notices(context.Background(), unknown)
	require.ErrorIs(t, err, platform.ErrNotReady)

	rejection := appendDirect(t, tree.events, EventTypeEventRejected, EventRejectedPayload{TreeID: writerTree, RejectedEventID: unknown.ID,
		RejectedVersion: unknown.Version, RejectedType: unknown.Type, Reason: "r"})
	require.NoError(t, tree.store.ProjectRejection(context.Background(), writerTree, unknown.ID, rejection.ID, rejection.Version))
	assert.Empty(t, noticesOf(t, tree, unknown))
}

// eventTypeConstants returns the value of every EventType constant this package declares.
func eventTypeConstants(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	var types []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		require.NoError(t, err)
		ast.Inspect(file, func(n ast.Node) bool {
			spec, ok := n.(*ast.ValueSpec)
			if !ok {
				return true
			}
			for i, id := range spec.Names {
				if !strings.HasPrefix(id.Name, "EventType") {
					continue
				}
				require.Greater(t, len(spec.Values), i, "%s has no value of its own", id.Name)
				lit, ok := spec.Values[i].(*ast.BasicLit)
				require.True(t, ok, "%s is not a string literal", id.Name)
				value, err := strconv.Unquote(lit.Value)
				require.NoError(t, err)
				types = append(types, value)
			}
			return true
		})
	}
	return types
}

func TestNoticeReader_KnowsEveryEventTypeOfThePackage(t *testing.T) {
	tree := noticeTree(t)
	last := lastEvent(t, tree.events, TreeStreamName(writerTree))
	types := eventTypeConstants(t)
	require.Subset(t, types, []string{EventTypeRootAdded, EventTypePlacementRefused}, "the constants found")
	for _, eventType := range types {
		t.Run(eventType, func(t *testing.T) {
			e := last
			e.Type, e.Payload = eventType, []byte(`{}`)
			switch {
			case strings.HasPrefix(eventType, "placement."):
				e.Stream = RefusalStreamName(writerTree)
			case eventType == EventTypeStreamlineJoinRefused:
				e.Stream = StreamlineRefusalStreamName(writerTree)
			case strings.HasPrefix(eventType, "streamline."):
				e.Stream = StreamlineStreamName(writerTree)
			case strings.HasPrefix(eventType, "board."):
				e.Stream = BoardStreamName(writerTree)
			}

			_, err := NewNoticeReader(tree.events, tree.store).Notices(context.Background(), e)

			require.NoError(t, err, "decide what notice this event type gives, or that it gives none")
		})
	}
}

func TestNoticeReader_StreamlineEventsGiveNoNotices(t *testing.T) {
	tree := noticeTree(t)
	main, refusals := StreamlineStreamName(writerTree), StreamlineRefusalStreamName(writerTree)
	for eventType, home := range map[string]string{
		EventTypeStreamlineCreated:       main,
		EventTypeStreamlineChanged:       main,
		EventTypeStreamlineEventRejected: main,
		EventTypeStreamlineJoinRefused:   refusals,
		"streamline.renamed":             "",
	} {
		for _, stream := range []string{main, refusals} {
			notices, err := NewNoticeReader(tree.events, tree.store).Notices(context.Background(),
				platform.Event{ID: "e", Stream: stream, Type: eventType, Version: 9, Payload: []byte(`{}`)})

			assert.Empty(t, notices, "%s in %s", eventType, stream)
			if stream == home {
				assert.NoError(t, err, "%s in %s", eventType, stream)
			} else {
				assert.ErrorContains(t, err, fmt.Sprintf("the notice reader knows no event type %q in this stream", eventType), stream)
			}
		}
	}
}

func TestNoticeReader_AnOldRemovalGivesNoNotice(t *testing.T) {
	tree := noticeTree(t)
	e := lastEvent(t, tree.events, TreeStreamName(writerTree))
	e.Type = EventTypeNodeRemoved

	assert.Empty(t, noticesOf(t, tree, e))
}

func TestNoticeCategories_CoverBothStreamsOfATree(t *testing.T) {
	var want []string
	for _, stream := range []string{TreeStreamName(writerTree), RefusalStreamName(writerTree)} {
		category, _, _ := strings.Cut(stream, "-")
		want = append(want, category)
	}

	assert.Equal(t, want, NoticeCategories())
}

// changedAt returns the time a nodes_changed event's payload holds.
func changedAt(t *testing.T, e platform.Event) time.Time {
	t.Helper()
	var p NodesChangedPayload
	require.NoError(t, json.Unmarshal(e.Payload, &p))
	require.False(t, p.ChangedAt.IsZero())
	return p.ChangedAt
}

func TestNoticeReader_BoardEventsGiveNoNotices(t *testing.T) {
	tree := noticeTree(t)
	for eventType, known := range map[string]bool{
		EventTypeBoardCreated: true, EventTypeBoardChanged: true, EventTypeBoardEventRejected: true, "board.renamed": false,
	} {
		notices, err := NewNoticeReader(tree.events, tree.store).Notices(context.Background(),
			platform.Event{ID: "e", Stream: BoardStreamName(writerTree), Type: eventType, Version: 9, Payload: []byte(`{}`)})

		assert.Empty(t, notices, eventType)
		if known {
			assert.NoError(t, err, eventType)
		} else {
			assert.ErrorContains(t, err, fmt.Sprintf("the notice reader knows no event type %q in this stream", eventType))
		}
	}
}
