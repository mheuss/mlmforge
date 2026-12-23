package networkengine

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	matrixF = testUserUUID(8)
	matrixG = testUserUUID(9)
)

// matrixSpill places user with no parent and no position through a writer over
// engine, and returns the node_placed the write appended.
func (it *writerIntegration) matrixSpill(t *testing.T, engine TreeRebuilder, tree, user, sponsor string,
	after time.Duration, version int64) NodePlacedPayload {
	t.Helper()
	ctx := context.Background()
	res, err := it.matrixWriterOver(engine, NewMemorySnapshotStore()).Place(ctx,
		PlaceRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: user, SponsorID: sponsor, EnrolledAt: writeTime.Add(after)})
	require.NoError(t, err, "placing %s", user)
	require.NoError(t, res.ProjectionErr, "projecting %s", user)
	require.NoError(t, res.ReleaseErr, "unlocking after %s", user)
	assert.Empty(t, res.Warnings, "warnings placing %s", user)
	require.Equal(t, version, res.Version, "stream version after placing %s", user)
	stored, err := it.events.ReadStream(ctx, TreeStreamName(tree), version, 1)
	require.NoError(t, err)
	require.Len(t, stored, 1)
	require.Equal(t, EventTypeNodePlaced, stored[0].Type, "event type at version %d", version)
	var p NodePlacedPayload
	require.NoError(t, json.Unmarshal(stored[0].Payload, &p))
	require.Equal(t, user, p.UserID, "user_id at version %d", version)
	return p
}

// matrixAfterSpillover is the expected tree after matrixF and matrixG are
// placed by spillover.
func matrixAfterSpillover() treeState {
	return treeState{Nodes: map[string]restoredNode{
		matrixRoot: matrixNode(nil, nil, 0, 0, 0),
		matrixA:    matrixNode(&matrixRoot, &matrixRoot, 1, 0, time.Hour),
		matrixX:    matrixNode(&matrixRoot, &matrixA, 1, 1, 2*time.Hour),
		matrixC:    matrixNode(&matrixA, &matrixA, 2, 1, 3*time.Hour),
		matrixB:    matrixNode(&matrixA, &matrixA, 2, 0, 4*time.Hour),
		matrixD:    matrixNode(&matrixC, &matrixC, 3, 0, 5*time.Hour),
		matrixE:    matrixNode(&matrixB, &matrixX, 3, 0, 6*time.Hour),
		matrixF:    matrixNode(&matrixB, &matrixA, 3, 1, 8*time.Hour),
		matrixG:    matrixNode(&matrixX, &matrixRoot, 2, 0, 9*time.Hour),
	}}
}

// matrixStoreSnapshotAt loads tree into a fresh worker, and stores its
// snapshot in it.snapshots at version.
func (it *writerIntegration) matrixStoreSnapshotAt(t *testing.T, tree string, version int64) {
	t.Helper()
	ctx := context.Background()
	seeding := it.engine(t)
	it.matrixLoad(t, seeding, NewMemorySnapshotStore(), tree)
	taken, err := seeding.TakeSnapshot(ctx, tree)
	require.NoError(t, err)
	requireStored(t, ctx, it.snapshots,
		Snapshot{TreeID: tree, Version: version, Format: taken.Format, TreeType: taken.TreeType, Data: taken.Data})
}

func TestTreeWriter_AMatrixSpilloverPlacementRestartsAsTheSameTree(t *testing.T) {
	const none, before, after = "no snapshot", "a snapshot before the spillovers", "a snapshot after the spillovers"
	for i, snapshot := range []string{none, before, after} {
		t.Run(snapshot, func(t *testing.T) {
			it := newWriterIntegration(t)
			ctx := context.Background()
			tree := testTreeUUID(12531 + i)
			it.matrixBuild(t, tree)
			if snapshot == before {
				it.matrixStoreSnapshotAt(t, tree, matrixFixtureVersion)
			}
			want := matrixAfterSpillover()

			f := it.matrixSpill(t, it.engine(t), tree, matrixF, matrixA, 8*time.Hour, matrixFixtureVersion+1)
			writing := it.engine(t)
			g := it.matrixSpill(t, writing, tree, matrixG, matrixRoot, 9*time.Hour, matrixFixtureVersion+2)

			assert.Equal(t, matrixB, f.ParentID, "F's recorded parent")
			assert.Equal(t, intPtr(1), f.Position, "F's recorded slot")
			assert.Equal(t, matrixX, g.ParentID, "G's recorded parent")
			assert.Equal(t, intPtr(0), g.Position, "G's recorded slot")
			for user, node := range map[string]restoredNode{matrixF: want.Nodes[matrixF], matrixG: want.Nodes[matrixG]} {
				row, err := it.store.GetNode(ctx, tree, user)
				require.NoError(t, err)
				require.NotNil(t, row, "no active row for %s", user)
				assert.Equal(t, node.Parent, row.ParentID, "row parent of %s", user)
				assert.Equal(t, node.Sponsor, row.SponsorID, "row sponsor of %s", user)
				assert.Equal(t, node.Slot, row.Position, "row slot of %s", user)
				assert.Equal(t, int(node.Depth), row.Depth, "row depth of %s", user)
			}
			matrixRequireState(t, writing, tree, want, "writing")
			if snapshot == after {
				it.matrixStoreSnapshotAt(t, tree, matrixFixtureVersion+2)
			}

			fresh := it.engine(t)
			reloading := &matrixLoadCounter{TreeRebuilder: fresh}
			loaded := it.matrixLoad(t, reloading, it.snapshots, tree)

			assert.Equal(t, len(want.Nodes), loaded.Nodes)
			if snapshot != none {
				assert.Equal(t, 1, reloading.restores, "restores by the reloading worker")
				assert.Zero(t, reloading.creates, "creates by the reloading worker")
			} else {
				assert.Zero(t, reloading.restores, "restores by the reloading worker")
				assert.Equal(t, 1, reloading.creates, "creates by the reloading worker")
			}
			matrixRequireState(t, fresh, tree, want, "reloading")
			requireSameTree(t, writing, fresh, tree, matrixRoot, treeTypeMatrix)
		})
	}
}
