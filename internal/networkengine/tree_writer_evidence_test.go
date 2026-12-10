package networkengine

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var unilevelShape = treeShape{treeType: treeTypeUnilevel}

// caughtUpFailure wraps err in a CatchUpFailedError naming last.
func caughtUpFailure(last platform.Event, err error) error {
	return &CatchUpFailedError{TreeID: writerTree, EventID: last.ID, Version: last.Version, Type: last.Type, Err: err}
}

func TestRejectionEvidence_CountsWhatShowsTheEventCannotApply(t *testing.T) {
	w, _ := newWriterEnv().writer()
	last := platform.Event{ID: testNodeUUID(5), Type: EventTypeNodePlaced, Version: 2}
	counted := map[string]error{
		"a replayed placement":        fmt.Errorf("a: %w", ErrReplayedPlacement),
		"another event's active user": fmt.Errorf("store placed node: %w", ErrActiveUserConflict),
		"another event's slot":        fmt.Errorf("store placed node: %w", ErrSlotConflict),
		"another event's root":        fmt.Errorf("store root node: %w", ErrRootConflict),
		"an unprojectable event":      unprojectable(errors.New("unmarshal node_placed payload: bad")),
	}
	for _, code := range []string{
		"POSITION_OCCUPIED", "INVALID_POSITION", "HAS_CHILDREN", "CANNOT_REMOVE_ROOT", "TREE_EMPTY",
		"SPONSOR_NOT_FOUND", "SUBTREE_FULL", "SPONSORLESS_WITH_RECRUITS", "SPONSOR_CYCLE", "NIL_USER_ID", "USER_IN_HOLDING_TANK",
		"CHANGE_STEP_REFUSED", "CHANGE_FINAL_STATE_REFUSED", "SPONSORLESS_NON_ROOT",
	} {
		counted["engine "+code] = fmt.Errorf("engine add_node failed after 2 retries: %w", fakeEngineError(code, "refused"))
	}
	for name, err := range counted {
		t.Run(name, func(t *testing.T) {
			got, gerr := w.rejectionEvidence(context.Background(), writerTree, unilevelShape, last, caughtUpFailure(last, err))

			require.NoError(t, gerr)
			assert.True(t, got)
		})
	}
}

func TestRejectionEvidence_RefusesWhatSaysNothingAboutTheEvent(t *testing.T) {
	w, _ := newWriterEnv().writer()
	last := platform.Event{ID: testNodeUUID(5), Type: EventTypeNodePlaced, Version: 2}
	refused := map[string]error{
		"a cancelled retry":         caughtUpFailure(last, fmt.Errorf("engine add_node cancelled during retry: %w", context.Canceled)),
		"a retry past its deadline": caughtUpFailure(last, context.DeadlineExceeded),
		"a cancelled retry that also carries a refusal code": caughtUpFailure(last,
			errors.Join(context.Canceled, fakeEngineError("SPONSOR_NOT_FOUND", "refused"))),
		"a store error":                     caughtUpFailure(last, errors.New("store placed node: connection reset by peer")),
		"a transport error":                 caughtUpFailure(last, errors.New("engine add_node failed after 2 retries: write |1: broken pipe")),
		"an untyped error outside catch-up": errors.New("read the last event of stream x; nothing was appended: connection reset"),
		"a load whose store read failed": &TreeLoadRejectedError{
			TreeID: writerTree, Kind: TreeLoadStoreReadFailed, Err: errors.New("connection reset"),
		},
		"a load whose stored root is invalid": &TreeLoadRejectedError{
			TreeID: writerTree, Kind: TreeLoadStoredRootInvalid,
		},
		"a fence refusal":                       &StreamMovedError{TreeID: writerTree, LoadedVersion: 1, LastVersion: 3},
		"a replayed placement outside catch-up": fmt.Errorf("x: %w", ErrReplayedPlacement),
		"a refusal code outside catch-up":       fakeEngineError("SPONSOR_NOT_FOUND", "refused"),
		"a catch-up failure of another event": &CatchUpFailedError{
			TreeID: writerTree, EventID: testNodeUUID(6), Version: 2, Type: EventTypeNodePlaced, Err: ErrReplayedPlacement,
		},
	}
	for _, code := range []string{
		"USER_ALREADY_EXISTS", "ROOT_ALREADY_EXISTS", "USER_NOT_FOUND", "INTERNAL_ERROR",
		"INVALID_REQUEST", "INVALID_PARAMS", "MISSING_PARAM", "INVALID_UUID", "UNKNOWN_OP", "UNSUPPORTED_OP",
		"STRUCTURE_NOT_FOUND", "TREE_EXISTS", "INVALID_WIDTH", "UNSUPPORTED_SPILLOVER", "CALCULATION_ERROR", "TREE_UNUSABLE",
	} {
		refused["engine "+code] = caughtUpFailure(last,
			fmt.Errorf("engine add_node failed after 2 retries: %w", fakeEngineError(code, "refused")))
	}
	for name, err := range refused {
		t.Run(name, func(t *testing.T) {
			got, gerr := w.rejectionEvidence(context.Background(), writerTree, unilevelShape, last, err)

			require.NoError(t, gerr)
			assert.False(t, got)
		})
	}
}

func TestRejectionEvidence_CountsALoadStoppedOnlyByTheStuckRow(t *testing.T) {
	env := newWriterEnv()
	stuck := stuckRow(t, env)
	w, _ := env.writer()
	_, retryErr := w.Place(context.Background(), placeRequest(testUserUUID(4), nil))
	var rejected *TreeLoadRejectedError
	require.ErrorAs(t, retryErr, &rejected)
	require.Equal(t, TreeLoadDataInvalid, rejected.Kind)

	got, err := w.rejectionEvidence(context.Background(), writerTree, unilevelShape, stuck, retryErr)

	require.NoError(t, err)
	assert.True(t, got)
}

func TestRejectionEvidence_RefusesAStoredRootRefusalBesideAStuckRow(t *testing.T) {
	env := newWriterEnv()
	stuck := stuckRow(t, env)
	w, _ := env.writer()
	retryErr := &TreeLoadRejectedError{TreeID: writerTree, Kind: TreeLoadStoredRootInvalid}

	got, err := w.rejectionEvidence(context.Background(), writerTree, unilevelShape, stuck, retryErr)

	require.NoError(t, err)
	assert.False(t, got)
}

func TestRejectionEvidence_RefusesADropStageFailureAroundEvidence(t *testing.T) {
	env := newWriterEnv()
	stuck := stuckRow(t, env)
	w, _ := env.writer()
	_, loadErr := w.Place(context.Background(), placeRequest(testUserUUID(4), nil))
	var rejected *TreeLoadRejectedError
	require.ErrorAs(t, loadErr, &rejected)
	require.Equal(t, TreeLoadDataInvalid, rejected.Kind)
	dropped := func(err error) error {
		return &TreeReplayError{TreeID: writerTree, Stage: TreeReplayStageDrop, Err: err}
	}
	cases := map[string]error{
		"a load stopped only by the stuck row": loadErr,
		"a catch-up failure of the stuck event": caughtUpFailure(stuck,
			fmt.Errorf("store placed node: %w", ErrReplayedPlacement)),
	}
	for name, err := range cases {
		t.Run(name, func(t *testing.T) {
			unwrapped, uerr := w.rejectionEvidence(context.Background(), writerTree, unilevelShape, stuck, err)
			require.NoError(t, uerr)
			require.True(t, unwrapped, "without the drop-stage wrapper, rejectionEvidence returned false")

			got, gerr := w.rejectionEvidence(context.Background(), writerTree, unilevelShape, stuck, dropped(err))

			require.NoError(t, gerr)
			assert.False(t, got)
		})
	}
}

// orphanRow is an active row naming a sponsor the tree does not hold.
func orphanRow() TreeNodeRow {
	sponsor := testUserUUID(6)
	root := writerRoot
	return TreeNodeRow{
		ID: testNodeUUID(50), TreeID: writerTree, UserID: testUserUUID(5),
		ParentID: &root, SponsorID: &sponsor, Depth: 1, EnrolledAt: time.Unix(5, 0).UTC(),
	}
}

func TestRejectionEvidence_RefusesARemovalWhileAnotherRowBreaksTheLoad(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	mustPlace(t, env, writerChild, nil)
	require.NoError(t, env.store.insertNode(context.Background(), orphanRow()))
	removal := appendDirect(t, env.events, EventTypeNodeRemoved, NodeRemovedPayload{
		TreeID: writerTree, UserID: writerChild, RemovedAt: writeTime,
	})
	w, _ := env.writer()
	_, retryErr := w.Place(context.Background(), placeRequest(writerOther, nil))
	require.ErrorContains(t, retryErr, "references sponsor "+testUserUUID(6))

	got, err := w.rejectionEvidence(context.Background(), writerTree, unilevelShape, removal, retryErr)

	require.NoError(t, err)
	assert.False(t, got)
}

func TestRejectionEvidence_RefusesALoadThatStillFailsWithoutTheRow(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	mustPlace(t, env, writerChild, nil)
	placed := streamEvents(t, env.events, TreeStreamName(writerTree))[1]
	require.NoError(t, env.store.insertNode(context.Background(), orphanRow()))
	w, _ := env.writer()
	_, retryErr := w.Place(context.Background(), placeRequest(writerOther, nil))
	require.ErrorContains(t, retryErr, "references sponsor "+testUserUUID(6))

	got, err := w.rejectionEvidence(context.Background(), writerTree, unilevelShape, placed, retryErr)

	require.NoError(t, err)
	assert.False(t, got)
}

// depthReadFailingStore fails every GetByTreeDepthOrdered.
type depthReadFailingStore struct{ TreeStore }

func (depthReadFailingStore) GetByTreeDepthOrdered(context.Context, string) ([]TreeNodeRow, error) {
	return nil, errors.New("connection reset")
}

func TestRejectionEvidence_ReportsAFailedRowRead(t *testing.T) {
	env := newWriterEnv()
	w := NewTreeWriter(env.events, depthReadFailingStore{env.store}, env.snapshots, newFakeWriterEngine(), env.locker)
	last := platform.Event{ID: testNodeUUID(5), Type: EventTypeNodePlaced, Version: 2}

	_, err := w.rejectionEvidence(context.Background(), writerTree, unilevelShape, last,
		&TreeLoadRejectedError{TreeID: writerTree, Kind: TreeLoadDataInvalid})

	require.EqualError(t, err, "read the active rows of tree "+writerTree+" to preflight them without event "+
		last.ID+"'s row: connection reset")
}

func TestTreeConsumer_ARedeliveryMeetsItsOwnTombstoneBeforeAnotherEventsRow(t *testing.T) {
	tree, root, child := testTreeUUID(1), testUserUUID(1), testUserUUID(2)
	store := NewMemoryTreeStore()
	ctx := context.Background()
	require.NoError(t, store.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(1), tree, root, 0, nil, ptr(root), nil), 1))
	require.NoError(t, store.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(2), tree, child, 1, ptr(root), ptr(root), intPtr(0)), 2))
	require.NoError(t, store.ProjectChange(ctx, tree, RemovalProjection{Users: []string{child}}, testNodeUUID(9), 3))
	require.NoError(t, store.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(5), tree, child, 1, ptr(root), ptr(root), intPtr(0)), 4))
	consumer := NewTreeEventConsumer(store, newEngineClientWithTransport(newRecordingTransport()))
	zero := 0
	event := platform.Event{
		ID: testNodeUUID(2), Stream: TreeStreamName(tree), Type: EventTypeNodePlaced, Version: 4,
		Payload: mustJSON(t, NodePlacedPayload{
			TreeID: tree, UserID: child, ParentID: root, SponsorID: root,
			Position: &zero, TreeType: treeTypeBinary, EnrolledAt: time.Unix(2, 0).UTC(),
		}),
	}

	err := deliver(ctx, consumer, event)

	require.ErrorIs(t, err, ErrReplayedPlacement)
	for _, conflict := range []error{ErrActiveUserConflict, ErrSlotConflict, ErrRootConflict} {
		assert.NotErrorIs(t, err, conflict)
	}
}

func TestRejectionEvidence_RefusesWhenNoActiveRowCarriesTheEventsID(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	mustPlace(t, env, writerChild, nil)
	w, _ := env.writer()
	last := platform.Event{ID: testNodeUUID(5), Type: EventTypeNodePlaced, Version: 3}

	got, err := w.rejectionEvidence(context.Background(), writerTree, unilevelShape, last,
		&TreeLoadRejectedError{TreeID: writerTree, Kind: TreeLoadDataInvalid})

	require.NoError(t, err)
	assert.False(t, got, "a data_invalid load counted as evidence with no row carrying the event's ID")
}

// replayRefusal is a load that failed at replay on ev with an engine refusal of
// code.
func replayRefusal(ev platform.Event, code string) error {
	return fmt.Errorf("load tree %s; nothing was appended: %w", writerTree, &TreeReplayError{
		TreeID: writerTree, Stage: TreeReplayStageReplay, ReachedVersion: ev.Version - 1, ProjectedVersion: ev.Version,
		FailedVersion: ev.Version, FailedEventID: ev.ID, FailedType: ev.Type,
		Err: fmt.Errorf("engine add_node_at for %s: %w", writerChild, fakeEngineError(code, "refused")),
	})
}

func TestRejectionEvidence_CountsReplayRefusingTheLastPlacement(t *testing.T) {
	w, _ := newWriterEnv().writer()
	last := platform.Event{ID: testNodeUUID(5), Type: EventTypeNodePlaced, Version: 2}
	for _, code := range []string{"USER_IN_HOLDING_TANK", "POSITION_OCCUPIED", "SPONSOR_NOT_FOUND"} {
		t.Run(code, func(t *testing.T) {
			got, err := w.rejectionEvidence(context.Background(), writerTree, unilevelShape, last, replayRefusal(last, code))

			require.NoError(t, err)
			assert.True(t, got)
		})
	}
}

func TestRejectionEvidence_RefusesAReplayFailureThatIsNotTheLastPlacementsRefusal(t *testing.T) {
	w, _ := newWriterEnv().writer()
	placement := platform.Event{ID: testNodeUUID(5), Type: EventTypeNodePlaced, Version: 2}
	removal := platform.Event{ID: testNodeUUID(5), Type: EventTypeNodeRemoved, Version: 2}
	root := platform.Event{ID: testNodeUUID(5), Type: EventTypeRootAdded, Version: 2}
	earlier := platform.Event{ID: testNodeUUID(5), Type: EventTypeNodePlaced, Version: 1}
	sameVersion := platform.Event{ID: testNodeUUID(6), Type: EventTypeNodePlaced, Version: 2}
	cases := []struct {
		name string
		last platform.Event
		err  error
	}{
		{"a removal replay refused", removal, replayRefusal(removal, "HAS_CHILDREN")},
		{"a root replay refused", root, replayRefusal(root, "NIL_USER_ID")},
		{"an earlier placement replay refused", placement, replayRefusal(earlier, "POSITION_OCCUPIED")},
		{"another event at the same version", placement, replayRefusal(sameVersion, "POSITION_OCCUPIED")},
		{"a code that is not a refusal", placement, replayRefusal(placement, "USER_ALREADY_EXISTS")},
		{"an internal error", placement, replayRefusal(placement, "INTERNAL_ERROR")},
		{"a replay mismatch with no engine error", placement, &TreeReplayError{TreeID: writerTree,
			Stage: TreeReplayStageReplay, FailedVersion: placement.Version, FailedEventID: placement.ID,
			FailedType: placement.Type, Expected: "tree type unilevel", Observed: "tree type binary"}},
		{"a drop-stage failure carrying a refusal code", placement, &TreeReplayError{TreeID: writerTree,
			Stage: TreeReplayStageDrop, FailedVersion: placement.Version, FailedEventID: placement.ID,
			FailedType: placement.Type, Err: fakeEngineError("POSITION_OCCUPIED", "refused")}},
		{"a drop-stage failure wrapping a replay refusal of the placement", placement, fmt.Errorf("load tree %s; nothing was appended: %w",
			writerTree, &TreeReplayError{TreeID: writerTree, Stage: TreeReplayStageDrop,
				Err: errors.Unwrap(replayRefusal(placement, "POSITION_OCCUPIED"))})},
		{"a membership-stage failure naming the placement", placement, &TreeReplayError{TreeID: writerTree,
			Stage: TreeReplayStageMembership, FailedVersion: placement.Version, FailedEventID: placement.ID,
			FailedType: placement.Type, Err: fakeEngineError("POSITION_OCCUPIED", "refused")}},
		{"a fence refusal beside a replay refusal of the placement", placement, &RefusedAfterFailedBuildError{
			Refusal: &StreamMovedError{TreeID: writerTree, LoadedVersion: 1, LastVersion: 3},
			Build:   replayRefusal(placement, "POSITION_OCCUPIED")}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := w.rejectionEvidence(context.Background(), writerTree, unilevelShape, c.last, c.err)

			require.NoError(t, err)
			assert.False(t, got)
		})
	}
}
