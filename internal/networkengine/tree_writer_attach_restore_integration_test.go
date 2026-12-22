package networkengine

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTreeWriter_AUnilevelAttachRemovalRestartsAsTheSameTree(t *testing.T) {
	it := newWriterIntegration(t)
	tree := testTreeUUID(12431)
	root, s, x, a, b, c, q, r := testUserUUID(1), testUserUUID(2), testUserUUID(3), testUserUUID(4), testUserUUID(5), testUserUUID(6), testUserUUID(7), testUserUUID(8)
	it.addUnilevelRoot(t, tree, root)
	placeUnilevel(t, it.writer(t), tree, s, root, root, time.Hour)
	placeUnilevel(t, it.writer(t), tree, q, s, s, 90*time.Minute)
	placeUnilevel(t, it.writer(t), tree, x, s, s, 2*time.Hour)
	placeUnilevel(t, it.writer(t), tree, r, s, s, 150*time.Minute)
	placeUnilevel(t, it.writer(t), tree, a, x, x, 3*time.Hour)
	placeUnilevel(t, it.writer(t), tree, b, x, root, 4*time.Hour)
	placeUnilevel(t, it.writer(t), tree, c, a, x, 5*time.Hour)
	writing := it.engine(t)
	removeUnilevel(t, it.unilevelWriterOver(writing), tree, x, 6*time.Hour)
	it.requireNoStoredSnapshot(t, tree)

	reloaded := it.engine(t)
	loaded := it.loadUnilevel(t, reloaded, tree)

	assert.Equal(t, 7, loaded.Nodes)
	requireAbsent(t, reloaded, tree, x)
	for name, engine := range map[string]*EngineClient{"writing": writing, "reloaded": reloaded} {
		children, err := engine.GetChildren(context.Background(), tree, s)
		require.NoError(t, err)
		ids := make([]string, len(children))
		for i, n := range children {
			ids[i] = n.UserID
		}
		assert.Equal(t, []string{q, r, a, b}, ids, "children of s in the %s engine", name)
	}
	requireNode(t, reloaded, tree, a, treeTypeUnilevel,
		restoredNode{Parent: ptr(s), Sponsor: ptr(s), Depth: 2, EnrolledAt: writeTime.Add(3 * time.Hour).Unix()})
	requireNode(t, reloaded, tree, b, treeTypeUnilevel,
		restoredNode{Parent: ptr(s), Sponsor: ptr(root), Depth: 2, EnrolledAt: writeTime.Add(4 * time.Hour).Unix()})
	requireNode(t, reloaded, tree, c, treeTypeUnilevel,
		restoredNode{Parent: ptr(a), Sponsor: ptr(s), Depth: 3, EnrolledAt: writeTime.Add(5 * time.Hour).Unix()})
	requireSameTree(t, writing, reloaded, tree, root, treeTypeUnilevel)
}

func TestTreeWriter_ABinaryAttachRemovalRestartsAsTheSameTree(t *testing.T) {
	it := newWriterIntegration(t)
	ctx := context.Background()
	tree := testTreeUUID(12432)
	it.binaryAddRoot(t, tree, binaryRoot)
	// RR must not start in R's slot, or the slot assertion cannot tell a move from no move.
	places := append([]binaryPlacement(nil), binaryTwoLevels[:4]...)
	places = append(places, binaryPlacement{user: binaryRR, parent: binaryR, sponsor: binaryLR, slot: 0})
	it.binaryPlace(t, tree, places...)

	last := it.binaryRemove(t, tree, binaryR)

	row, err := it.store.GetNode(ctx, tree, binaryRR)
	require.NoError(t, err)
	require.NotNil(t, row)
	require.NotNil(t, row.ParentID, "stored parent of the attached child")
	require.NotNil(t, row.Position, "stored slot of the attached child")
	assert.Equal(t, binaryRoot, *row.ParentID, "stored parent of the attached child")
	assert.Equal(t, 1, *row.Position, "stored slot of the attached child")
	assert.Equal(t, 1, row.Depth, "stored depth of the attached child")
	fresh := it.engine(t)
	loaded := it.binaryLoad(t, tree, fresh)
	assert.Equal(t, 5, loaded.Nodes)
	requireAbsent(t, fresh, tree, binaryR)
	requireNode(t, fresh, tree, binaryRR, treeTypeBinary, restoredNode{Parent: ptr(binaryRoot), Sponsor: ptr(binaryLR),
		Depth: 1, Slot: intPtr(1), EnrolledAt: binaryEnrolledAt(binaryRR).Unix()})
	requireSameTree(t, last, fresh, tree, binaryRoot, treeTypeBinary)
}

func TestTreeWriter_AMatrixRemovalWithNoModeAttachesAndRestartsAsTheSameTree(t *testing.T) {
	it := newWriterIntegration(t)
	tree := testTreeUUID(12433)
	it.matrixBuild(t, tree)
	writing := it.engine(t)
	res, err := it.matrixWriterOver(writing, it.snapshots).Remove(context.Background(),
		RemoveRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: matrixC, RemovedAt: matrixRemovedAt})
	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	require.NoError(t, res.ReleaseErr)
	assert.Empty(t, res.Warnings, "warnings removing %s", matrixC)
	require.Equal(t, int64(matrixFixtureVersion+1), res.Version, "stream version after the removal")
	events, err := it.events.ReadStream(context.Background(), TreeStreamName(tree), 1, 0)
	require.NoError(t, err)
	require.Len(t, events, matrixFixtureVersion+1)
	var removal NodesChangedPayload
	require.NoError(t, json.Unmarshal(events[matrixFixtureVersion].Payload, &removal))
	require.Equal(t, RemovalAttach, removal.Reason.Mode)

	fresh := it.engine(t)
	it.matrixLoad(t, fresh, it.snapshots, tree)

	requireAbsent(t, fresh, tree, matrixC)
	requireNode(t, fresh, tree, matrixD, treeTypeMatrix, matrixNode(&matrixA, &matrixA, 2, 1, 5*time.Hour))
	requireSameTree(t, writing, fresh, tree, matrixRoot, treeTypeMatrix)
}

func TestTreeWriter_AMatrixRemovalThatDoesNotFitAppendsNothing(t *testing.T) {
	it := newWriterIntegration(t)
	ctx := context.Background()
	tree := testTreeUUID(12434)
	it.matrixBuild(t, tree)

	_, err := it.writer(t).Remove(ctx, RemoveRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: matrixA, RemovedAt: matrixRemovedAt})

	requireRefusal(t, err, policyCodeRemovalDownlineDoesNotFit,
		"cannot remove "+matrixA+": 2 children ("+matrixB+" in slot 0, "+matrixC+" in slot 1) need a slot under "+matrixRoot+
			", "+matrixA+"'s placement parent; only "+matrixA+"'s freed slot 0 counts; "+matrixRoot+" has no other free slots; shortfall 1")
	events, err := it.events.ReadStream(ctx, TreeStreamName(tree), 1, 0)
	require.NoError(t, err)
	assert.Len(t, events, matrixFixtureVersion)
}
