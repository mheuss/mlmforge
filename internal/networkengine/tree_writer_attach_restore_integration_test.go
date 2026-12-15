package networkengine

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTreeWriter_AUnilevelAttachRemovalRestartsAsTheSameTree(t *testing.T) {
	it := newWriterIntegration(t)
	tree := testTreeUUID(12431)
	root, s, x, a, b, c := testUserUUID(1), testUserUUID(2), testUserUUID(3), testUserUUID(4), testUserUUID(5), testUserUUID(6)
	it.addUnilevelRoot(t, tree, root)
	placeUnilevel(t, it.writer(t), tree, s, root, root, time.Hour)
	placeUnilevel(t, it.writer(t), tree, x, s, s, 2*time.Hour)
	placeUnilevel(t, it.writer(t), tree, a, x, x, 3*time.Hour)
	placeUnilevel(t, it.writer(t), tree, b, x, root, 4*time.Hour)
	placeUnilevel(t, it.writer(t), tree, c, a, x, 5*time.Hour)
	writing := it.engine(t)
	removeUnilevel(t, it.unilevelWriterOver(writing), tree, x, 6*time.Hour)
	it.requireNoStoredSnapshot(t, tree)

	reloaded := it.engine(t)
	loaded := it.loadUnilevel(t, reloaded, tree)

	assert.Equal(t, 5, loaded.Nodes)
	requireSameTree(t, writing, reloaded, tree, root, treeTypeUnilevel)
	requireAbsent(t, reloaded, tree, x)
	requireNode(t, reloaded, tree, a, treeTypeUnilevel,
		restoredNode{Parent: ptr(s), Sponsor: ptr(s), Depth: 2, EnrolledAt: writeTime.Add(3 * time.Hour).Unix()})
	requireNode(t, reloaded, tree, b, treeTypeUnilevel,
		restoredNode{Parent: ptr(s), Sponsor: ptr(root), Depth: 2, EnrolledAt: writeTime.Add(4 * time.Hour).Unix()})
	requireNode(t, reloaded, tree, c, treeTypeUnilevel,
		restoredNode{Parent: ptr(a), Sponsor: ptr(s), Depth: 3, EnrolledAt: writeTime.Add(5 * time.Hour).Unix()})
}

func TestTreeWriter_ABinaryAttachRemovalRestartsAsTheSameTree(t *testing.T) {
	it := newWriterIntegration(t)
	ctx := context.Background()
	tree := testTreeUUID(12432)
	it.binaryAddRoot(t, tree, binaryRoot)
	it.binaryPlace(t, tree, binaryTwoLevels...)

	last := it.binaryRemove(t, tree, binaryR)

	row, err := it.store.GetNode(ctx, tree, binaryRR)
	require.NoError(t, err)
	require.NotNil(t, row)
	assert.Equal(t, binaryRoot, *row.ParentID, "stored parent of the attached child")
	assert.Equal(t, 1, *row.Position, "stored slot of the attached child")
	assert.Equal(t, 1, row.Depth, "stored depth of the attached child")
	fresh := it.engine(t)
	loaded := it.binaryLoad(t, tree, fresh)
	assert.Equal(t, 5, loaded.Nodes)
	requireSameTree(t, last, fresh, tree, binaryRoot, treeTypeBinary)
	requireAbsent(t, fresh, tree, binaryR)
	requireNode(t, fresh, tree, binaryRR, treeTypeBinary, restoredNode{Parent: ptr(binaryRoot), Sponsor: ptr(binaryLR),
		Depth: 1, Slot: intPtr(1), EnrolledAt: binaryEnrolledAt(binaryRR).Unix()})
}

func TestTreeWriter_AMatrixRemovalWithNoModeAttachesAndRestartsAsTheSameTree(t *testing.T) {
	it := newWriterIntegration(t)
	tree := testTreeUUID(12433)
	it.matrixBuild(t, tree)
	writing := it.engine(t)
	res, err := it.matrixWriterOver(writing, it.snapshots).Remove(context.Background(),
		RemoveRequest{TreeID: tree, UserID: matrixC, RemovedAt: matrixRemovedAt})
	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)

	fresh := it.engine(t)
	it.matrixLoad(t, fresh, it.snapshots, tree)

	requireSameTree(t, writing, fresh, tree, matrixRoot, treeTypeMatrix)
	requireAbsent(t, fresh, tree, matrixC)
	requireNode(t, fresh, tree, matrixD, treeTypeMatrix, matrixNode(&matrixA, &matrixA, 2, 1, 5*time.Hour))
}

func TestTreeWriter_AMatrixRemovalThatDoesNotFitAppendsNothing(t *testing.T) {
	it := newWriterIntegration(t)
	ctx := context.Background()
	tree := testTreeUUID(12434)
	it.matrixBuild(t, tree)

	_, err := it.writer(t).Remove(ctx, RemoveRequest{TreeID: tree, UserID: matrixA, RemovedAt: matrixRemovedAt})

	requireRefusal(t, err, policyCodeRemovalDownlineDoesNotFit,
		"cannot remove "+matrixA+": 2 children ("+matrixB+" in slot 0, "+matrixC+" in slot 1) need a slot under "+matrixRoot+
			", "+matrixA+"'s placement parent; only "+matrixA+"'s freed slot 0 counts; "+matrixRoot+" has no other free slots; shortfall 1")
	events, err := it.events.ReadStream(ctx, TreeStreamName(tree), 1, 0)
	require.NoError(t, err)
	assert.Len(t, events, matrixFixtureVersion)
}
