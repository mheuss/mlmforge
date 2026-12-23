package networkengine

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestTreeWriter_PostgresRefusalsAreSavedOnceUnderTheLockAndLeaveTheTreeAlone(t *testing.T) {
	it := newWriterIntegration(t)
	ctx := context.Background()
	tree, absent, tanked := testTreeUUID(1312), testUserUUID(9), testUserUUID(10)
	it.matrixBuild(t, tree)
	without, with := it.engine(t), it.engine(t)
	it.matrixLoad(t, without, NewMemorySnapshotStore(), tree)
	before := streamEvents(t, it.events, TreeStreamName(tree))
	row := makeTankRow(tree, tanked, 1, nil)
	row.sponsorID = ptr(absent)
	require.NoError(t, insertTank(ctx, it.store, row))
	const wait = 500 * time.Millisecond
	locker := NewPostgresTreeLocker(it.dsn)
	checking := &lockCheckingEvents{EventStore: it.events, locker: locker, tree: tree, wait: wait}
	placedAt := writeTime.Add(time.Hour)

	writes := []struct {
		run  func(w *TreeWriter, actor Actor) (WriteResult, error)
		want PlacementRefusedPayload
	}{
		{func(w *TreeWriter, actor Actor) (WriteResult, error) {
			return w.Place(ctx, PlaceRequest{Actor: actor, Reason: testReason, TreeID: tree, UserID: testUserUUID(8), SponsorID: absent, EnrolledAt: writeTime})
		}, PlacementRefusedPayload{TreeID: tree, UserID: testUserUUID(8), SponsorID: absent, EnrolledAt: writeTime,
			Operation: "place", Code: "SPONSOR_NOT_IN_TREE"}},
		{func(w *TreeWriter, actor Actor) (WriteResult, error) {
			return w.PlaceFromTank(ctx, PlaceFromTankRequest{Actor: actor, TreeID: tree, UserID: tanked})
		}, PlacementRefusedPayload{TreeID: tree, UserID: tanked, SponsorID: absent, EnrolledAt: row.enrolledAt,
			Operation: "place_from_tank", Code: "NO_SURVIVING_SPONSOR"}},
		{func(w *TreeWriter, actor Actor) (WriteResult, error) {
			return w.Remove(ctx, RemoveRequest{Actor: actor, Reason: testReason, TreeID: tree, UserID: matrixA})
		}, PlacementRefusedPayload{TreeID: tree, UserID: matrixA, SponsorID: matrixRoot, EnrolledAt: placedAt,
			Operation: "remove", Code: "REMOVAL_DOWNLINE_DOES_NOT_FIT"}},
	}
	for i, write := range writes {
		actor := requester()
		for attempt := range 2 {
			w := NewTreeWriter(checking, it.store, NewMemorySnapshotStore(), it.engine(t), locker)

			res, err := write.run(w, actor)

			requireRefusal(t, err, write.want.Code)
			require.Equal(t, &RecordedRefusal{Stream: "refusal-" + tree, EventID: actor.RequestID}, res.Refusal, "attempt %d", attempt)
			require.NoError(t, res.ReleaseErr)
			stored := streamEvents(t, it.events, "refusal-"+tree)
			require.Len(t, stored, i+1, "refusals after attempt %d", attempt)
			got := refusalIn(t, stored[i])
			require.NotEmpty(t, got.Message)
			got.Message = ""
			require.Equal(t, write.want, got)
		}
	}
	require.Len(t, checking.got, 2*len(writes), "appends to the refusal stream")
	for _, err := range checking.got {
		require.ErrorIs(t, err, context.DeadlineExceeded, "a second lock on the tree during a save")
	}
	free, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	unlock, err := locker.Lock(free, uuid.MustParse(tree))
	require.NoError(t, err, "the lock after the writes, within the same wait")
	require.NoError(t, unlock())

	require.Equal(t, before, streamEvents(t, it.events, TreeStreamName(tree)))
	it.matrixLoad(t, with, NewMemorySnapshotStore(), tree)
	requireSameTree(t, without, with, tree, matrixRoot, treeTypeMatrix)
}
