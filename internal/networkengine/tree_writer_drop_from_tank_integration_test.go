package networkengine

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	matrixDroppedAt = writeTime.Add(8 * time.Hour)
	dropOrphan      = testUserUUID(1007)
	dropGhost       = testUserUUID(1008)
)

// matrixDrop drops user from tree's holding tank through a writer over engine,
// and returns the event the write appended at version.
func (it *writerIntegration) matrixDrop(t *testing.T, engine TreeRebuilder, tree, user string, version int64) platform.Event {
	t.Helper()
	ctx := context.Background()
	res, err := it.matrixWriterOver(engine, NewMemorySnapshotStore()).DropFromTank(ctx,
		TankDropRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: user, DroppedAt: matrixDroppedAt})
	require.NoError(t, err, "dropping %s", user)
	require.NoError(t, res.ProjectionErr, "projecting the drop of %s", user)
	require.NoError(t, res.ReleaseErr, "unlocking after dropping %s", user)
	assert.Empty(t, res.Warnings, "warnings dropping %s", user)
	require.Equal(t, version, res.Version, "stream version after dropping %s", user)
	stored, err := it.events.ReadStream(ctx, TreeStreamName(tree), version, 1)
	require.NoError(t, err)
	require.Len(t, stored, 1)
	require.Equal(t, EventTypeTankEntryDropped, stored[0].Type, "event type at version %d", version)
	return stored[0]
}

// matrixTankWithout is matrixTankAfterHoldingTank without user's entry.
func matrixTankWithout(user string) []TankEntry {
	var out []TankEntry
	for _, e := range matrixTankAfterHoldingTank() {
		if e.UserID != user {
			out = append(out, e)
		}
	}
	return out
}

func TestTreeWriterDropFromTank_RestartIntegration(t *testing.T) {
	for i, snapshot := range []bool{false, true} {
		t.Run(fmt.Sprintf("snapshot %t", snapshot), func(t *testing.T) {
			it := newWriterIntegration(t)
			tree := testTreeUUID(10071 + i)
			it.matrixBuild(t, tree)
			if snapshot {
				it.matrixStoreSnapshot(t, tree)
			}
			it.matrixRemove(t, it.engine(t), NewMemorySnapshotStore(), tree, PruningHoldingTank)
			writing := it.engine(t)

			drop := it.matrixDrop(t, writing, tree, matrixD, matrixFixtureVersion+2)

			matrixRequireState(t, writing, tree, matrixAfterHoldingTank(), "writing")
			it.matrixRequireTank(t, tree, matrixTankWithout(matrixD))
			left := tankRowsOf(t, it.store, tree, matrixD)
			require.Len(t, left, 1)
			require.NotNil(t, left[0].leftAt)
			require.NotNil(t, left[0].leftByEventID)
			require.Equal(t, drop.ID, *left[0].leftByEventID)

			fresh := it.engine(t)
			reloading := &matrixLoadCounter{TreeRebuilder: fresh}
			loaded := it.matrixLoad(t, reloading, it.snapshots, tree)

			assert.Nil(t, loaded.CaughtUp, "event the reloading worker redelivered")
			assert.Equal(t, len(matrixAfterHoldingTank().Nodes), loaded.Nodes)
			if snapshot {
				assert.Equal(t, 1, reloading.restores, "restores by the reloading worker")
				assert.Zero(t, reloading.creates, "creates by the reloading worker")
			} else {
				assert.Zero(t, reloading.restores, "restores by the reloading worker")
				assert.Equal(t, 1, reloading.creates, "creates by the reloading worker")
			}
			matrixRequireState(t, fresh, tree, matrixAfterHoldingTank(), "reloading")
			it.matrixRequireTank(t, tree, matrixTankWithout(matrixD))
			assert.Equal(t, left, tankRowsOf(t, it.store, tree, matrixD), "the dropped row after the reload")
			requireSameTree(t, writing, fresh, tree, matrixRoot, treeTypeMatrix)
		})
	}
}

func TestTreeWriterDropFromTank_DropsAUserPlaceFromTankRefuses(t *testing.T) {
	it := newWriterIntegration(t)
	ctx := context.Background()
	tree := testTreeUUID(10073)
	it.matrixBuild(t, tree)
	row := makeTankRow(tree, dropOrphan, matrixFixtureVersion, nil)
	row.sponsorID = ptr(dropGhost)
	require.NoError(t, insertTank(ctx, it.store, row))
	_, err := it.matrixWriterOver(it.engine(t), NewMemorySnapshotStore()).PlaceFromTank(ctx,
		PlaceFromTankRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: dropOrphan})
	requireRefusal(t, err, policyCodeNoSurvivingSponsor)

	it.matrixDrop(t, it.engine(t), tree, dropOrphan, matrixFixtureVersion+1)

	held, err := it.store.InHoldingTank(ctx, tree, dropOrphan)
	require.NoError(t, err)
	assert.False(t, held, "active holding-tank entry of %s", dropOrphan)
	assert.Empty(t, heldUsers(t, it.store, tree))
}

func TestTreeWriterDropFromTank_ADroppedUserCanBePlacedAgain(t *testing.T) {
	it := newWriterIntegration(t)
	ctx := context.Background()
	tree := testTreeUUID(10074)
	it.matrixBuild(t, tree)
	it.matrixRemove(t, it.engine(t), NewMemorySnapshotStore(), tree, PruningHoldingTank)
	it.matrixDrop(t, it.engine(t), tree, matrixA, matrixFixtureVersion+2)
	enrolled := writeTime.Add(9 * time.Hour)

	res, err := it.matrixWriterOver(it.engine(t), NewMemorySnapshotStore()).Place(ctx, PlaceRequest{Actor: testActor, Reason: testReason, TreeID: tree,
		UserID: matrixA, ParentID: matrixX, SponsorID: matrixX, Position: intPtr(0), EnrolledAt: enrolled})

	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	require.NoError(t, res.ReleaseErr)
	require.Equal(t, int64(matrixFixtureVersion+3), res.Version)
	row, err := it.store.GetNode(ctx, tree, matrixA)
	require.NoError(t, err)
	require.NotNil(t, row, "active row of %s", matrixA)
	assert.True(t, sameUUID(res.EventID, row.ID), "row %s carries event %s", row.ID, res.EventID)
	assert.Equal(t, enrolled, row.EnrolledAt.UTC(), "enrolled_at of the new row")
	var active, removed int
	require.NoError(t, it.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE removed_at IS NULL),
		count(*) FILTER (WHERE removed_at IS NOT NULL) FROM tree_nodes WHERE tree_id = $1 AND user_id = $2`,
		tree, matrixA).Scan(&active, &removed))
	assert.Equal(t, []int{1, 1}, []int{active, removed}, "active and removed rows of %s", matrixA)
}

func TestTreeWriterDropFromTank_LeavesTankedRecruitsAndTheirClimbSkipsTheDropped(t *testing.T) {
	it := newWriterIntegration(t)
	tree := testTreeUUID(10075)
	it.matrixBuild(t, tree)
	it.matrixRemove(t, it.engine(t), NewMemorySnapshotStore(), tree, PruningHoldingTank)
	recruits := func() []tankRow {
		return append(tankRowsOf(t, it.store, tree, matrixC), tankRowsOf(t, it.store, tree, matrixB)...)
	}
	before := recruits()
	require.Len(t, before, 2)

	it.matrixDrop(t, it.engine(t), tree, matrixA, matrixFixtureVersion+2)

	assert.Equal(t, before, recruits(), "tank rows of A's recruits C and B")
	c := it.matrixFromTank(t, it.engine(t), tree, matrixC, "", nil, matrixFixtureVersion+3)
	assert.Equal(t, matrixRoot, c.SponsorID, "sponsor of C, which is A's recorded sponsor")
}
