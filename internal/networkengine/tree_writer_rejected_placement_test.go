package networkengine

import (
	"context"
	"testing"

	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// rejectedPlacementEnv is a matrix tree and the parts that write it.
type rejectedPlacementEnv struct {
	events platform.EventStore
	store  TreeStore
	writer func(t *testing.T) *TreeWriter
}

func (e rejectedPlacementEnv) place(t *testing.T, user, parent, sponsor string, slot int) {
	t.Helper()
	res, err := e.writer(t).Place(context.Background(), PlaceRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: user, ParentID: parent,
		SponsorID: sponsor, Position: &slot, EnrolledAt: writeTime})
	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
}

func (e rejectedPlacementEnv) tank(t *testing.T, user string) {
	t.Helper()
	res, err := e.writer(t).Remove(context.Background(), RemoveRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: user, RemovedAt: writeTime,
		PruningMode: PruningHoldingTank})
	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
}

// rejectAbsentSponsor appends a placement of user naming a sponsor the tree
// does not hold, stores its row when stored is set, and rejects it.
func (e rejectedPlacementEnv) rejectAbsentSponsor(t *testing.T, user string, slot int, stored bool) platform.Event {
	t.Helper()
	ctx := context.Background()
	p := NodePlacedPayload{TreeID: writerTree, UserID: user, ParentID: writerRoot, SponsorID: writerAbsentSponsor,
		Position: &slot, TreeType: treeTypeMatrix, EnrolledAt: writeTime}
	placed := appendDirect(t, e.events, EventTypeNodePlaced, p)
	if stored {
		require.NoError(t, e.store.ProjectInsert(ctx, TreeNodeRow{ID: placed.ID, TreeID: writerTree, UserID: user,
			ParentID: &p.ParentID, SponsorID: &p.SponsorID, Position: &slot, Depth: 1, EnrolledAt: writeTime}, placed.Version))
	}
	res, err := e.writer(t).Reject(ctx, rejectRequest(placed.ID))
	require.NoError(t, err)
	require.Equal(t, RejectOutcomeRejected, res.Outcome)
	require.NoError(t, res.ProjectionErr)
	return placed
}

func (e rejectedPlacementEnv) requireSponsor(t *testing.T, user, want string) {
	t.Helper()
	got, found, err := e.store.SponsorOf(context.Background(), writerTree, user)
	require.NoError(t, err)
	require.Equal(t, want != "", found, "a sponsor found for %s", user)
	require.Equal(t, want, got)
}

func runRejectedPlacementSuite(t *testing.T, newEnv func(t *testing.T) rejectedPlacementEnv) {
	t.Helper()
	ctx := context.Background()
	rooted := func(t *testing.T) rejectedPlacementEnv {
		t.Helper()
		env := newEnv(t)
		width, spillover := 3, "breadth_first"
		res, err := env.writer(t).AddRoot(ctx, AddRootRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: writerRoot, SponsorID: writerRoot,
			TreeType: treeTypeMatrix, MatrixWidth: &width, MatrixSpillover: &spillover, EnrolledAt: writeTime})
		require.NoError(t, err)
		require.NoError(t, res.ProjectionErr)
		return env
	}

	for name, stored := range map[string]bool{"a stored placement": true, "a placement never stored": false} {
		t.Run(name+", rejected, sets neither tank order nor sponsor", func(t *testing.T) {
			env := rooted(t)

			env.rejectAbsentSponsor(t, writerChild, 0, stored)

			env.requireSponsor(t, writerChild, "")
			row, err := env.store.GetNodeIncludingRemoved(ctx, writerTree, writerChild)
			require.NoError(t, err)
			require.Equal(t, stored, row != nil, "a row for %s", writerChild)
			env.place(t, writerOther, writerRoot, writerRoot, 0)
			env.place(t, writerChild, writerOther, writerOther, 0)
			env.tank(t, writerOther)
			assert.Equal(t, []string{writerOther, writerChild}, heldUsers(t, env.store, writerTree))
			env.requireSponsor(t, writerChild, writerOther)
		})
	}

	t.Run("a rejected placement of a tanked user puts them back in the tank", func(t *testing.T) {
		env := rooted(t)
		env.place(t, writerChild, writerRoot, writerRoot, 0)
		env.tank(t, writerChild)
		before := readTank(t, env.store, writerTree)

		placed := env.rejectAbsentSponsor(t, writerChild, 1, true)

		assert.Equal(t, before, readTank(t, env.store, writerTree))
		env.requireSponsor(t, writerChild, writerRoot)
		last, err := env.events.ReadLastEvent(ctx, TreeStreamName(writerTree))
		require.NoError(t, err)
		row, err := env.store.GetNodeIncludingRemoved(ctx, writerTree, writerChild)
		require.NoError(t, err)

		require.NoError(t, env.store.ProjectRejection(ctx, writerTree, placed.ID, last.ID, last.Version))

		assert.Equal(t, before, readTank(t, env.store, writerTree))
		again, err := env.store.GetNodeIncludingRemoved(ctx, writerTree, writerChild)
		require.NoError(t, err)
		assert.Equal(t, row, again)
		_, err = env.writer(t).Place(ctx, PlaceRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: writerChild, ParentID: writerRoot,
			SponsorID: writerRoot, Position: intPtr(2), EnrolledAt: writeTime})
		requireRefusal(t, err, policyCodeUserInHoldingTank)
	})
}

func runRejectedRemovalTest(t *testing.T, env rejectedPlacementEnv) {
	t.Helper()
	ctx := context.Background()
	width, spillover := 3, "breadth_first"
	res, err := env.writer(t).AddRoot(ctx, AddRootRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: writerRoot, SponsorID: writerRoot,
		TreeType: treeTypeMatrix, MatrixWidth: &width, MatrixSpillover: &spillover, EnrolledAt: writeTime})
	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	env.place(t, writerChild, writerRoot, writerRoot, 0)
	env.place(t, writerOther, writerChild, writerChild, 0)
	before, err := env.store.GetByTreeDepthOrdered(ctx, writerTree)
	require.NoError(t, err)
	bad := appendDirect(t, env.events, EventTypeNodesChanged, removalIn(writerTree, treeTypeMatrix, writerChild,
		NewChangeSet().DetachSubtree(writerChild, true).SetSponsor(writerChild, writerRoot).Steps()...))

	rejected, err := env.writer(t).Reject(ctx, rejectRequest(bad.ID))

	require.NoError(t, err)
	require.Equal(t, RejectOutcomeRejected, rejected.Outcome, "the retry returned %v", rejected.RetryErr)
	require.NoError(t, rejected.ProjectionErr)
	after, err := env.store.GetByTreeDepthOrdered(ctx, writerTree)
	require.NoError(t, err)
	assert.Equal(t, before, after)
	assert.Empty(t, readTank(t, env.store, writerTree))
	env.tank(t, writerChild)
	assert.Equal(t, []string{writerChild, writerOther}, heldUsers(t, env.store, writerTree))
}

func TestTreeWriter_ARejectedRemovalEntersNobodyInTheTankInMemory(t *testing.T) {
	env := newWriterEnv()
	runRejectedRemovalTest(t, rejectedPlacementEnv{events: env.events, store: env.store, writer: func(*testing.T) *TreeWriter {
		w, _ := env.writer()
		return w
	}})
}

func TestTreeWriter_ARejectedRemovalEntersNobodyInTheTankInPostgres(t *testing.T) {
	it := newWriterIntegration(t)
	runRejectedRemovalTest(t, rejectedPlacementEnv{events: it.events, store: it.store, writer: it.writer})
}

func TestTreeWriter_RejectedPlacementsInMemory(t *testing.T) {
	runRejectedPlacementSuite(t, func(*testing.T) rejectedPlacementEnv {
		env := newWriterEnv()
		return rejectedPlacementEnv{events: env.events, store: env.store, writer: func(*testing.T) *TreeWriter {
			w, _ := env.writer()
			return w
		}}
	})
}

func TestTreeWriter_RejectedPlacementsInPostgres(t *testing.T) {
	runRejectedPlacementSuite(t, func(t *testing.T) rejectedPlacementEnv {
		it := newWriterIntegration(t)
		return rejectedPlacementEnv{events: it.events, store: it.store, writer: it.writer}
	})
}
