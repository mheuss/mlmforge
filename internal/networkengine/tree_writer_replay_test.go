package networkengine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTreeWriter_LoadBuildsTheEngineInStreamOrder(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	w, _ := env.writer()
	_, err := w.Place(context.Background(), PlaceRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: writerChild,
		ParentID: writerRoot, SponsorID: writerRoot, EnrolledAt: writeTime.Add(2 * time.Hour)})
	require.NoError(t, err)
	w, _ = env.writer()
	_, err = w.Place(context.Background(), PlaceRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: writerOther,
		ParentID: writerRoot, SponsorID: writerRoot, EnrolledAt: writeTime.Add(time.Hour)})
	require.NoError(t, err)

	w, engine := env.writer()
	res, err := w.Load(context.Background(), loadRequest())

	require.NoError(t, err)
	assert.Equal(t, 3, res.Nodes)
	assert.Equal(t, []string{writerChild, writerOther}, placedUsers(engine))
}

// writeCountingStore fails the test on any store write.
type writeCountingStore struct {
	TreeStore
	t *testing.T
}

func (s writeCountingStore) ProjectInsert(context.Context, TreeNodeRow, int64) error {
	s.t.Error("the load wrote a row")
	return nil
}

func (s writeCountingStore) ProjectChange(context.Context, string, RemovalProjection, string, int64) error {
	s.t.Error("the load wrote a removal")
	return nil
}

func (s writeCountingStore) ProjectRejection(context.Context, string, string, string, int64) error {
	s.t.Error("the load wrote a rejection")
	return nil
}

func (s writeCountingStore) ProjectTankDrop(context.Context, string, string, string, int64) error {
	s.t.Error("the load wrote a tank drop")
	return nil
}

func TestTreeWriter_ALoadWithNothingBehindWritesNothingToTheStore(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	mustPlace(t, env, writerChild, nil)
	w := NewTreeWriter(env.events, writeCountingStore{TreeStore: env.store, t: t}, env.snapshots,
		newFakeWriterEngine(), env.locker)

	_, err := w.Load(context.Background(), loadRequest())

	require.NoError(t, err)
}

func TestTreeWriter_LoadFailsWhenTheStoreHoldsARowTheStreamLacks(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	require.NoError(t, env.store.insertNode(context.Background(), TreeNodeRow{
		ID: testNodeUUID(9), TreeID: writerTree, UserID: writerOther,
		ParentID: &writerRoot, SponsorID: &writerRoot, Depth: 1, EnrolledAt: writeTime,
	}))
	w, _ := env.writer()

	_, err := w.Load(context.Background(), loadRequest())

	var replay *TreeReplayError
	require.ErrorAs(t, err, &replay)
	assert.Equal(t, TreeReplayStageMembership, replay.Stage)
	assert.Contains(t, replay.Mismatch, "the engine holds 1 nodes under root "+writerRoot+"; the store holds 2 active rows")
	assert.Contains(t, replay.Mismatch, "only in the store: ["+writerOther+"]")
}

func TestTreeWriter_ALoadAfterARefusedRootRemovalKeepsTheRoot(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	w, _ := env.writer()
	_, err := w.Remove(context.Background(), RemoveRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: writerRoot, RemovedAt: writeTime})
	requireRefusal(t, err, policyCodeCannotRemoveRoot)

	w, _ = env.writer()
	loaded, err := w.Load(context.Background(), loadRequest())

	require.NoError(t, err)
	assert.Equal(t, 1, loaded.Nodes)
}

func TestTreeWriter_ALoadAppliesAnEventWhoseRejectionIsPending(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	child := mustPlace(t, env, writerChild, nil)
	appendDirect(t, env.events, EventTypeEventRejected, EventRejectedPayload{
		TreeID: writerTree, RejectedEventID: child.EventID, RejectedVersion: child.Version,
		RejectedType: EventTypeNodePlaced, Reason: "test",
	})
	w, engine := env.writer()

	_, err := w.Load(context.Background(), loadRequest())

	var pending *RejectionPendingError
	require.ErrorAs(t, err, &pending)
	_, held := engine.trees[writerTree].nodes[writerChild]
	assert.True(t, held, "the event at the projected version was not applied")
}

func TestTreeWriter_ALoadSkipsABadPlacementRejectEventRejected(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	one := 1
	bad := childPlacedPayload(writerChild)
	bad.Position = &one
	stuck := appendDirect(t, env.events, EventTypeNodePlaced, bad)
	w, _ := env.writer()
	rejected, err := w.Reject(context.Background(), rejectRequest(stuck.ID))
	require.NoError(t, err)
	require.Equal(t, RejectOutcomeRejected, rejected.Outcome)

	w, _ = env.writer()
	res, err := w.Load(context.Background(), loadRequest())

	require.NoError(t, err)
	assert.Equal(t, 1, res.Nodes)
}

func TestTreeWriter_APreflightFailureBeforeAPendingRejectionReportsThePendingRejection(t *testing.T) {
	env := newWriterEnv()
	stuck := stuckPlacement(t, env)
	appendDirect(t, env.events, EventTypeEventRejected, EventRejectedPayload{
		TreeID: writerTree, RejectedEventID: stuck.ID, RejectedVersion: stuck.Version,
		RejectedType: stuck.Type, Reason: "test",
	})
	w, _ := env.writer()

	_, err := w.Load(context.Background(), loadRequest())

	var pending *RejectionPendingError
	require.ErrorAs(t, err, &pending)
}

func TestTreeWriter_AFailedMatrixCreateIsACreateStageFailure(t *testing.T) {
	env := newWriterEnv()
	engine := newFakeWriterEngine()
	require.NoError(t, engine.CreateMatrixTree(context.Background(), writerTree, 3, "breadth_first"))
	w := NewTreeWriter(env.events, env.store, env.snapshots, engine, env.locker)
	width, spillover := 3, "breadth_first"

	_, err := w.Load(context.Background(), LoadRequest{
		TreeID: writerTree, TreeType: treeTypeMatrix, MatrixWidth: &width, MatrixSpillover: &spillover,
	})

	var replay *TreeReplayError
	require.ErrorAs(t, err, &replay)
	assert.Equal(t, TreeReplayStageCreate, replay.Stage)
	assert.ErrorContains(t, err, "TREE_EXISTS")
}

func TestTreeWriter_AFailedMembershipReadFailsTheLoad(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	w, engine := env.writer()
	readErr := errors.New("worker pipe closed")
	engine.positionErr = readErr

	_, err := w.Load(context.Background(), loadRequest())

	var replay *TreeReplayError
	require.ErrorAs(t, err, &replay)
	assert.Equal(t, TreeReplayStageMembership, replay.Stage)
	assert.ErrorIs(t, err, readErr)
}

func TestTreeWriter_LoadRefusesARootTheStoreDoesNotHold(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	require.NoError(t, env.store.deleteNode(context.Background(), writerTree, writerRoot))
	w, _ := env.writer()

	_, err := w.Load(context.Background(), loadRequest())

	var replay *TreeReplayError
	require.ErrorAs(t, err, &replay)
	assert.Equal(t, TreeReplayStageMembership, replay.Stage)
	assert.Equal(t, "the replay left root "+writerRoot+"; the store holds no active rows", replay.Mismatch)
}

func TestTreeWriter_LoadRefusesAStoreRootTheReplayDidNotLeave(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	ctx := context.Background()
	require.NoError(t, env.store.deleteNode(ctx, writerTree, writerRoot))
	require.NoError(t, env.store.insertNode(ctx, TreeNodeRow{
		ID: testNodeUUID(9), TreeID: writerTree, UserID: writerOther, SponsorID: &writerOther, EnrolledAt: writeTime,
	}))
	w, _ := env.writer()

	_, err := w.Load(ctx, loadRequest())

	var replay *TreeReplayError
	require.ErrorAs(t, err, &replay)
	assert.Equal(t, TreeReplayStageMembership, replay.Stage)
	assert.Equal(t, "the replay left root "+writerRoot+"; the store's root is "+writerOther, replay.Mismatch)
}

func TestTreeWriter_AFenceRefusalKeepsTheFailedBuild(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	appendDirect(t, env.events, EventTypeNodePlaced, childPlacedPayload(writerChild))
	appendDirect(t, env.events, EventTypeNodePlaced, childPlacedPayload(writerOther))
	w, engine := env.writer()
	readErr := errors.New("worker pipe closed")
	engine.positionErr = readErr

	_, err := w.Load(context.Background(), loadRequest())

	var both *RefusedAfterFailedBuildError
	require.ErrorAs(t, err, &both)
	var moved *StreamMovedError
	require.ErrorAs(t, err, &moved)
	var replay *TreeReplayError
	require.ErrorAs(t, err, &replay)
	assert.Equal(t, TreeReplayStageMembership, replay.Stage)
	assert.ErrorIs(t, err, readErr)
}

func TestTreeWriter_AMalformedPendingRejectionKeepsTheFailedBuild(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	appendDirect(t, env.events, EventTypeEventRejected, "not an object")
	w, engine := env.writer()
	readErr := errors.New("worker pipe closed")
	engine.positionErr = readErr

	_, err := w.Load(context.Background(), loadRequest())

	var both *RefusedAfterFailedBuildError
	require.ErrorAs(t, err, &both)
	assert.ErrorContains(t, err, "ends with rejection")
	assert.ErrorIs(t, err, readErr)
	assert.NotContains(t, err.Error(), "\n")
}

func TestTreeWriterLoad_ReplaysARemovalStoredWithModeLeaf(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	mustPlace(t, env, writerChild, nil)
	removal := removalOf(writerChild)
	require.Equal(t, storedLeafMode, removal.Reason.Mode)
	appendDirect(t, env.events, EventTypeNodesChanged, removal)
	w, engine := env.writer()

	loaded, err := w.Load(context.Background(), loadRequest())

	require.NoError(t, err)
	assert.Equal(t, 1, loaded.Nodes)
	_, err = engine.GetPosition(context.Background(), writerTree, writerChild)
	assert.Equal(t, engineCodeUserNotFound, engineCodeOf(err), "%v", err)
}
