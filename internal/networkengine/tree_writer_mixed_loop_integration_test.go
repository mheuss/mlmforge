package networkengine

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mixedLoopUsers are the members, by number. Index 0 is unused.
var mixedLoopUsers = func() (users [9]string) {
	for i := 1; i < len(users); i++ {
		users[i] = testUserUUID(i)
	}
	return users
}()

// mixedLoopFixture is the tree under member 1, in placement order.
func mixedLoopFixture() []matrixPlacement {
	u := mixedLoopUsers
	return []matrixPlacement{
		{user: u[2], parent: u[1], sponsor: u[1], slot: 0, after: time.Hour},
		{user: u[3], parent: u[2], sponsor: u[1], slot: 0, after: 2 * time.Hour},
		{user: u[4], parent: u[2], sponsor: u[1], slot: 1, after: 3 * time.Hour},
		{user: u[5], parent: u[4], sponsor: u[1], slot: 0, after: 4 * time.Hour},
		{user: u[6], parent: u[3], sponsor: u[5], slot: 0, after: 5 * time.Hour},
		{user: u[7], parent: u[3], sponsor: u[1], slot: 1, after: 6 * time.Hour},
	}
}

// mixedLoopAfterRemoval is mixedLoopFixture after member 2's promote_earliest
// removal. Member 6 is sponsored by 5, who sits below 4, who sits below 6.
func mixedLoopAfterRemoval() treeState {
	u := &mixedLoopUsers
	return treeState{Nodes: map[string]restoredNode{
		u[1]: matrixNode(nil, nil, 0, 0, 0),
		u[3]: matrixNode(&u[1], &u[1], 1, 0, 2*time.Hour),
		u[4]: matrixNode(&u[6], &u[1], 3, 0, 3*time.Hour),
		u[5]: matrixNode(&u[4], &u[1], 4, 0, 4*time.Hour),
		u[6]: matrixNode(&u[3], &u[5], 2, 0, 5*time.Hour),
		u[7]: matrixNode(&u[3], &u[1], 2, 1, 6*time.Hour),
	}}
}

func TestTreeWriter_AMixedParentAndSponsorLoopLoadsAndTakesWrites(t *testing.T) {
	for i, snapshot := range []bool{false, true} {
		t.Run(fmt.Sprintf("snapshot %t", snapshot), func(t *testing.T) {
			it := newWriterIntegration(t)
			ctx := context.Background()
			tree := testTreeUUID(12771 + i)
			u := &mixedLoopUsers

			// worker returns a fresh worker, and a check of how its load built the tree.
			worker := func() (*EngineClient, *matrixLoadCounter, func(step string)) {
				base := it.engine(t)
				counter := &matrixLoadCounter{TreeRebuilder: base}
				return base, counter, func(step string) {
					t.Helper()
					restores, creates := 0, 1
					if snapshot {
						restores, creates = 1, 0
					}
					assert.Equal(t, restores, counter.restores, "restores by the worker for the %s", step)
					assert.Equal(t, creates, counter.creates, "creates by the worker for the %s", step)
				}
			}
			requireWritten := func(res WriteResult, err error, version int64) {
				t.Helper()
				require.NoError(t, err)
				require.NoError(t, res.ProjectionErr)
				require.NoError(t, res.ReleaseErr)
				assert.Empty(t, res.Warnings)
				require.Equal(t, version, res.Version)
			}

			res, err := it.writer(t).AddRoot(ctx, AddRootRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: u[1], SponsorID: u[1],
				TreeType: treeTypeMatrix, MatrixWidth: &matrixWidth, MatrixSpillover: &matrixSpillover, EnrolledAt: writeTime})
			requireWritten(res, err, 1)
			for n, p := range mixedLoopFixture() {
				res, err := it.writer(t).Place(ctx, PlaceRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: p.user, ParentID: p.parent,
					SponsorID: p.sponsor, Position: intPtr(p.slot), EnrolledAt: writeTime.Add(p.after)})
				requireWritten(res, err, int64(n+2))
			}
			removing := it.engine(t)
			res, err = it.matrixWriterOver(removing, it.snapshots).Remove(ctx, RemoveRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: u[2],
				RemovedAt: matrixRemovedAt, PruningMode: PruningPromoteEarliest})
			requireWritten(res, err, 8)
			want := mixedLoopAfterRemoval()
			matrixRequireState(t, removing, tree, want, "removing")
			it.requireNoStoredSnapshot(t, tree)
			if snapshot {
				taken, err := removing.TakeSnapshot(ctx, tree)
				require.NoError(t, err)
				requireStored(t, ctx, it.snapshots, Snapshot{TreeID: tree, Version: 8, Format: taken.Format,
					TreeType: taken.TreeType, Data: taken.Data})
			}

			loading, counter, built := worker()
			loaded := it.matrixLoad(t, counter, it.snapshots, tree)
			assert.Equal(t, len(want.Nodes), loaded.Nodes)
			built("load")
			matrixRequireState(t, loading, tree, want, "loading")
			requireSameTree(t, removing, loading, tree, u[1], treeTypeMatrix)

			placing, counter, built := worker()
			res, err = it.matrixWriterOver(counter, it.snapshots).Place(ctx, PlaceRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: u[8],
				ParentID: u[7], SponsorID: u[6], Position: intPtr(0), EnrolledAt: writeTime.Add(8 * time.Hour)})
			requireWritten(res, err, 9)
			built("placement")
			want.Nodes[u[8]] = matrixNode(&u[7], &u[6], 3, 0, 8*time.Hour)
			matrixRequireState(t, placing, tree, want, "placing")

			removing, counter, built = worker()
			res, err = it.matrixWriterOver(counter, it.snapshots).Remove(ctx, RemoveRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: u[7],
				RemovedAt: matrixRemovedAt.Add(2 * time.Hour), PruningMode: PruningPromoteEarliest})
			requireWritten(res, err, 10)
			built("removal")
			delete(want.Nodes, u[7])
			want.Nodes[u[8]] = matrixNode(&u[3], &u[6], 2, 1, 8*time.Hour)
			matrixRequireState(t, removing, tree, want, "removing")

			reloading, counter, built := worker()
			it.matrixLoad(t, counter, it.snapshots, tree)
			built("reload")
			matrixRequireState(t, reloading, tree, want, "reloading")
			if snapshot {
				stored, found, err := it.snapshots.Get(ctx, tree)
				require.NoError(t, err)
				require.True(t, found, "tree %s has no stored snapshot after the reload", tree)
				assert.Equal(t, int64(8), stored.Version, "stored snapshot version after the reload")
			}
		})
	}
}
