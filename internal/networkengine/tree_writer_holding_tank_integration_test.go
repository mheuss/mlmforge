package networkengine

import (
	"context"
	"testing"
	"time"

	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tankedPlacement ends the tree's stream with a foreign placement of a tanked
// user a.
func tankedPlacement(t *testing.T, it *writerIntegration, tree, root, a string) (platform.Event, LoadRequest) {
	t.Helper()
	ctx := context.Background()
	width, spillover := 2, "breadth_first"
	added, err := it.writer(t).AddRoot(ctx, AddRootRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: root, SponsorID: root,
		TreeType: treeTypeMatrix, MatrixWidth: &width, MatrixSpillover: &spillover, EnrolledAt: writeTime})
	require.NoError(t, err)
	require.NoError(t, added.ProjectionErr)
	placed, err := it.writer(t).Place(ctx, PlaceRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: a, ParentID: root, SponsorID: root,
		Position: intPtr(0), EnrolledAt: writeTime.Add(time.Hour)})
	require.NoError(t, err)
	require.NoError(t, placed.ProjectionErr)
	removed, err := NewTreeWriter(it.events, it.store, it.snapshots, it.engine(t), NewPostgresTreeLocker(it.dsn),
		withClock(at(writeTime))).Remove(ctx, RemoveRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: a,
		PruningMode: PruningHoldingTank})
	require.NoError(t, err)
	require.NoError(t, removed.ProjectionErr)
	foreign := appendForeign(t, it, tree, EventTypeNodePlaced, NodePlacedPayload{TreeID: tree, UserID: a, ParentID: root,
		SponsorID: root, Position: intPtr(0), TreeType: treeTypeMatrix, EnrolledAt: writeTime.Add(2 * time.Hour)})
	require.Equal(t, int64(4), foreign.Version)
	return foreign, LoadRequest{TreeID: tree, TreeType: treeTypeMatrix, MatrixWidth: &width, MatrixSpillover: &spillover}
}

func TestTreeWriter_AForeignPlacementOfATankedUserIsCaughtUpAndLeavesTheTank(t *testing.T) {
	it := newWriterIntegration(t)
	ctx := context.Background()
	tree, root, a, b := testTreeUUID(9300), testUserUUID(1), testUserUUID(2), testUserUUID(3)
	foreign, load := tankedPlacement(t, it, tree, root, a)
	require.Equal(t, []string{a}, heldUsers(t, it.store, tree))

	placed, err := it.writer(t).Place(ctx, PlaceRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: b, ParentID: root, SponsorID: root,
		Position: intPtr(1), EnrolledAt: writeTime.Add(3 * time.Hour)})

	require.NoError(t, err)
	require.NoError(t, placed.ProjectionErr)
	require.NotNil(t, placed.CaughtUp)
	assert.Equal(t, foreign.ID, placed.CaughtUp.EventID)
	assert.Empty(t, heldUsers(t, it.store, tree))
	tank := readTank(t, it.store, tree)
	require.Len(t, tank, 1)
	assert.Equal(t, writeTime, tank[0].enteredAt)
	require.NotNil(t, tank[0].leftByEventID)
	assert.Equal(t, foreign.ID, *tank[0].leftByEventID)
	loaded, err := it.writer(t).Load(ctx, load)
	require.NoError(t, err)
	assert.Equal(t, 3, loaded.Nodes)
}
