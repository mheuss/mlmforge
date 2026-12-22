package networkengine

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// lostReplyEngine applies its first change set that detaches a user and then
// returns an error.
type lostReplyEngine struct {
	TreeRebuilder
	removes int
}

func (e *lostReplyEngine) ApplyChange(ctx context.Context, structure string, steps []ChangeStep, eventID string) (ApplyChangeResult, error) {
	r, err := e.TreeRebuilder.ApplyChange(ctx, structure, steps, eventID)
	if err != nil || !strings.Contains(stepKinds(steps), "detach_") {
		return r, err
	}
	e.removes++
	if e.removes == 1 {
		return ApplyChangeResult{}, errLostReply
	}
	return r, nil
}

func TestTreeWriter_ARemovalWhoseReplyWasLostKeepsWhatAnotherWriterProjected(t *testing.T) {
	it := newWriterIntegration(t)
	ctx := context.Background()
	tree, root, a, b, c := testTreeUUID(330), testUserUUID(1), testUserUUID(2), testUserUUID(3), testUserUUID(4)
	it.buildSponsorChain(t, tree, root, a, b, c)

	var load LoadResult
	var loadErr error
	events := &lockKillingEvents{EventStore: it.events, t: t, pool: it.pool, meanwhile: func() {
		load, loadErr = it.writer(t).Load(ctx, LoadRequest{TreeID: tree, TreeType: treeTypeUnilevel})
	}}
	engine := &lostReplyEngine{TreeRebuilder: it.engine(t)}
	first, firstErr := NewTreeWriter(events, it.store, NewMemorySnapshotStore(), engine, NewPostgresTreeLocker(it.dsn)).
		Remove(ctx, RemoveRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: b, RemovedAt: writeTime.Add(4 * time.Hour)})

	require.NoError(t, firstErr)
	require.NoError(t, loadErr)
	require.NotNil(t, load.CaughtUp, "the load reported no caught-up event")
	assert.Equal(t, first.EventID, load.CaughtUp.EventID)
	assert.Equal(t, 1, engine.removes, "removals applied on the first writer's engine")
	require.ErrorIs(t, first.ProjectionErr, errLostReply)
	assert.Equal(t, map[string]string{root: root, a: root, c: a}, activeSponsors(t, it.store, tree))
	assert.Equal(t, first.EventID, removalStamp(t, it.store, tree, b), "removal stamp")
	again, err := it.writer(t).Load(ctx, LoadRequest{TreeID: tree, TreeType: treeTypeUnilevel})
	require.NoError(t, err)
	assert.Nil(t, again.CaughtUp)
}

// mismatchRemovalStore returns a RemovalMismatchError from every
// ProjectChange and passes every other call through.
type mismatchRemovalStore struct {
	TreeStore
}

func (s *mismatchRemovalStore) ProjectChange(_ context.Context, treeID string, r RemovalProjection,
	_ string, _ int64) error {
	return &RemovalMismatchError{TreeID: treeID, Users: r.Users, Matched: 0}
}

func TestTreeWriter_ARemovalMismatchReachesTheWriteResultAsItsType(t *testing.T) {
	it := newWriterIntegration(t)
	ctx := context.Background()
	tree, root, a, b, c := testTreeUUID(332), testUserUUID(1), testUserUUID(2), testUserUUID(3), testUserUUID(4)
	it.buildSponsorChain(t, tree, root, a, b, c)

	store := &mismatchRemovalStore{TreeStore: it.store}
	res, err := NewTreeWriter(it.events, store, NewMemorySnapshotStore(), it.engine(t), NewPostgresTreeLocker(it.dsn)).
		Remove(ctx, RemoveRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: b, RemovedAt: writeTime.Add(4 * time.Hour)})

	require.NoError(t, err)
	var mismatch *RemovalMismatchError
	require.ErrorAs(t, res.ProjectionErr, &mismatch)
	assert.Equal(t, []string{b}, mismatch.Users)
	assert.Equal(t, 0, mismatch.Matched)
}

// appendForeign appends one tree event straight to the event store after the
// stream's last event, and returns the stored copy.
func appendForeign(t *testing.T, it *writerIntegration, tree, eventType string, payload any) platform.Event {
	t.Helper()
	ctx := context.Background()
	stream := TreeStreamName(tree)
	last, err := it.events.ReadLastEvent(ctx, stream)
	require.NoError(t, err)
	require.NotNil(t, last, "stream %s is empty", stream)
	ev, err := newTreeEvent(eventType, payload, nil)
	require.NoError(t, err)
	require.NoError(t, it.events.Append(ctx, stream, last.Version, []platform.NewEvent{ev}))
	stored, err := it.events.ReadStream(ctx, stream, last.Version+1, 1)
	require.NoError(t, err)
	require.Len(t, stored, 1)
	return stored[0]
}

func TestTreeWriter_AForeignRemovalOfAUserNeverHeldIsRefusedAndRejectEventClearsIt(t *testing.T) {
	it := newWriterIntegration(t)
	ctx := context.Background()
	tree, root, a, z, x, y := testTreeUUID(331), testUserUUID(1), testUserUUID(2), testUserUUID(9), testUserUUID(7), testUserUUID(8)
	it.addUnilevelRoot(t, tree, root)
	placedA, err := it.writer(t).Place(ctx, PlaceRequest{
		Actor: testActor, Reason: testReason,
		TreeID: tree, UserID: a, ParentID: root, SponsorID: root, EnrolledAt: writeTime.Add(time.Hour)})
	require.NoError(t, err)
	require.NoError(t, placedA.ProjectionErr)
	foreign := appendForeign(t, it, tree, EventTypeNodesChanged, removalIn(tree, treeTypeUnilevel, z))
	placeX := PlaceRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: x, ParentID: root, SponsorID: root, EnrolledAt: writeTime.Add(3 * time.Hour)}

	_, refusedErr := it.writer(t).Place(ctx, placeX)

	var caught *CatchUpFailedError
	require.ErrorAs(t, refusedErr, &caught)
	assert.Equal(t, foreign.ID, caught.EventID)
	requireStepRefusal(t, refusedErr, "USER_NOT_FOUND")
	last, err := it.events.ReadLastEvent(ctx, TreeStreamName(tree))
	require.NoError(t, err)
	assert.Equal(t, foreign.Version, last.Version, "the refused write appended an event")

	rejected, err := it.writer(t).Reject(ctx, RejectRequest{Actor: testActor, TreeID: tree, EventID: foreign.ID, Reason: "removes a user the tree never held"})
	require.NoError(t, err)
	assert.Equal(t, RejectOutcomeRejected, rejected.Outcome)
	requireStepRefusal(t, rejected.RetryErr, "USER_NOT_FOUND")
	assert.NoError(t, rejected.ProjectionErr)

	placedX, err := it.writer(t).Place(ctx, placeX)
	require.NoError(t, err)
	require.NoError(t, placedX.ProjectionErr)
	placedY, err := it.writer(t).Place(ctx, PlaceRequest{
		Actor: testActor, Reason: testReason,
		TreeID: tree, UserID: y, ParentID: root, SponsorID: root, EnrolledAt: writeTime.Add(4 * time.Hour)})
	require.NoError(t, err, "the place of Y after the rejection returned an error")
	require.NoError(t, placedY.ProjectionErr)
	assert.Equal(t, map[string]string{root: root, a: root, x: root, y: root}, activeSponsors(t, it.store, tree))
}

func TestTreeWriter_ARemovalOfAUserWhosePlacementWasRejectedIsRefused(t *testing.T) {
	it := newWriterIntegration(t)
	ctx := context.Background()
	tree, root, b, ghost, y := testTreeUUID(332), testUserUUID(1), testUserUUID(3), testUserUUID(9), testUserUUID(8)
	width, spillover := 2, "breadth_first"
	added, err := it.writer(t).AddRoot(ctx, AddRootRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: root, SponsorID: root,
		TreeType: treeTypeMatrix, MatrixWidth: &width, MatrixSpillover: &spillover, EnrolledAt: writeTime})
	require.NoError(t, err)
	require.NoError(t, added.ProjectionErr)
	stuck := appendForeign(t, it, tree, EventTypeNodePlaced, NodePlacedPayload{
		TreeID: tree, UserID: b, ParentID: root, SponsorID: ghost, Position: intPtr(0), TreeType: treeTypeMatrix,
		EnrolledAt: writeTime.Add(time.Hour)})
	rejected, err := it.writer(t).Reject(ctx, RejectRequest{Actor: testActor, TreeID: tree, EventID: stuck.ID, Reason: "sponsor never enrolled"})
	require.NoError(t, err)
	require.Equal(t, RejectOutcomeRejected, rejected.Outcome, "the retry returned %v", rejected.RetryErr)
	requireStepRefusal(t, rejected.RetryErr, "SPONSOR_NOT_FOUND")
	row, err := it.store.GetNodeIncludingRemoved(ctx, tree, b)
	require.NoError(t, err)
	require.Nil(t, row)

	removeRes, removeErr := it.writer(t).Remove(ctx, RemoveRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: b,
		RemovedAt: writeTime.Add(2 * time.Hour), PruningMode: PruningPromoteEarliest})
	require.Error(t, removeErr, "Remove of %s returned no error", b)
	assert.Equal(t, engineCodeUserNotFound, engineCodeOf(removeErr), "%v", removeErr)
	assert.Empty(t, removeRes.EventID)

	foreign := appendForeign(t, it, tree, EventTypeNodesChanged, removalIn(tree, treeTypeMatrix, b))
	placeY := PlaceRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: y, ParentID: root, SponsorID: root, Position: intPtr(0),
		EnrolledAt: writeTime.Add(3 * time.Hour)}
	_, refusedErr := it.writer(t).Place(ctx, placeY)
	var caught *CatchUpFailedError
	require.ErrorAs(t, refusedErr, &caught)
	assert.Equal(t, foreign.ID, caught.EventID)
	requireStepRefusal(t, refusedErr, "USER_NOT_FOUND")

	cleared, err := it.writer(t).Reject(ctx, RejectRequest{Actor: testActor, TreeID: tree, EventID: foreign.ID, Reason: "removes a user whose placement was rejected"})
	require.NoError(t, err)
	assert.Equal(t, RejectOutcomeRejected, cleared.Outcome)
	requireStepRefusal(t, cleared.RetryErr, "USER_NOT_FOUND")
	placedY, err := it.writer(t).Place(ctx, placeY)
	require.NoError(t, err)
	require.NoError(t, placedY.ProjectionErr)
}

func TestTreeWriter_ANilUserPlacementAnotherWriteDeliveredIsClearedByRejectEvent(t *testing.T) {
	it := newWriterIntegration(t)
	ctx := context.Background()
	tree, root, x := testTreeUUID(333), testUserUUID(1), testUserUUID(7)
	nilUser := uuid.Nil.String()
	it.addUnilevelRoot(t, tree, root)
	stuck := appendForeign(t, it, tree, EventTypeNodePlaced, NodePlacedPayload{
		TreeID: tree, UserID: nilUser, ParentID: root, SponsorID: root, TreeType: treeTypeUnilevel,
		EnrolledAt: writeTime.Add(time.Hour)})
	placeX := PlaceRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: x, ParentID: root, SponsorID: root, EnrolledAt: writeTime.Add(2 * time.Hour)}
	_, refusedErr := it.writer(t).Place(ctx, placeX)
	var caught *CatchUpFailedError
	require.ErrorAs(t, refusedErr, &caught)
	assert.Equal(t, stuck.ID, caught.EventID)
	require.ErrorIs(t, refusedErr, ErrUnprojectableEvent)
	stored, err := it.store.GetNodeIncludingRemoved(ctx, tree, nilUser)
	require.NoError(t, err)
	assert.Nil(t, stored, "expected no row for the nil user, found one")

	rejected, err := it.writer(t).Reject(ctx, RejectRequest{Actor: testActor, TreeID: tree, EventID: stuck.ID, Reason: "nil user id"})

	require.NoError(t, err)
	require.Equal(t, RejectOutcomeRejected, rejected.Outcome, "the retry returned %v", rejected.RetryErr)
	assert.ErrorIs(t, rejected.RetryErr, ErrUnprojectableEvent)
	assert.NoError(t, rejected.ProjectionErr)
	_, err = it.writer(t).Load(ctx, LoadRequest{TreeID: tree, TreeType: treeTypeUnilevel})
	require.NoError(t, err, "the load after the rejection returned an error")
	placedX, err := it.writer(t).Place(ctx, placeX)
	require.NoError(t, err)
	require.NoError(t, placedX.ProjectionErr)
	assert.Equal(t, map[string]string{root: root, x: root}, activeSponsors(t, it.store, tree))
}
