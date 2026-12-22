package networkengine

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTreeWriter_TheEngineRefusesToMoveTheRoot(t *testing.T) {
	it := newWriterIntegration(t)
	for name, tc := range map[string]struct {
		tree    string
		sponsor string
	}{
		"sponsored by itself":             {testTreeUUID(12557), writerRoot},
		"sponsored from outside the tree": {testTreeUUID(12558), testUserUUID(99)},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			res, err := it.writer(t).AddRoot(ctx, AddRootRequest{
				Actor: testActor, Reason: testReason,
				TreeID: tc.tree, UserID: writerRoot, SponsorID: tc.sponsor, TreeType: treeTypeUnilevel, EnrolledAt: writeTime,
			})
			require.NoError(t, err)
			require.NoError(t, res.ProjectionErr)
			place := placeRequest(writerChild, nil)
			place.TreeID = tc.tree
			res, err = it.writer(t).Place(ctx, place)
			require.NoError(t, err)
			require.NoError(t, res.ProjectionErr)
			before := streamEvents(t, it.events, TreeStreamName(tc.tree))

			_, err = it.writer(t).Move(ctx, MoveRequest{Actor: testActor, Reason: testReason, TreeID: tc.tree, UserID: writerRoot, ParentID: writerChild, MovedAt: writeTime})

			require.Error(t, err)
			assert.Equal(t, engineCodeChangeStepRefused, engineCodeOf(err))
			assert.ErrorContains(t, err, "step 0 (move) refused: ROOT_CANNOT_MOVE")
			assert.Len(t, streamEvents(t, it.events, TreeStreamName(tc.tree)), len(before))
		})
	}
}

// moveAt must fall after every enrollment the move tests write.
var moveAt = writeTime.Add(48 * time.Hour)

// moveThrough moves user under parent through a writer over engine.
func (it *writerIntegration) moveThrough(t *testing.T, engine TreeRebuilder, tree, user, parent string, position *int) {
	t.Helper()
	res, err := NewTreeWriter(it.events, it.store, it.snapshots, engine, NewPostgresTreeLocker(it.dsn)).Move(context.Background(),
		MoveRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: user, ParentID: parent, Position: position, MovedAt: moveAt})
	require.NoError(t, err, "moving %s", user)
	require.NoError(t, res.ProjectionErr, "projecting the move of %s", user)
	require.NoError(t, res.ReleaseErr, "unlocking after moving %s", user)
	assert.Empty(t, res.Warnings, "warnings moving %s", user)
}

// requireStoredPlace fails t unless user's active row has parent, position and depth.
func (it *writerIntegration) requireStoredPlace(t *testing.T, tree, user, parent string, position *int, depth int) {
	t.Helper()
	row, err := it.store.GetNode(context.Background(), tree, user)
	require.NoError(t, err)
	require.NotNil(t, row, "stored row of %s", user)
	require.NotNil(t, row.ParentID, "stored parent of %s", user)
	assert.Equal(t, parent, *row.ParentID, "stored parent of %s", user)
	assert.Equal(t, position, row.Position, "stored slot of %s", user)
	assert.Equal(t, depth, row.Depth, "stored depth of %s", user)
}

// requireStoredSponsor fails t unless user's active row has sponsor.
func (it *writerIntegration) requireStoredSponsor(t *testing.T, tree, user, sponsor string) {
	t.Helper()
	row, err := it.store.GetNode(context.Background(), tree, user)
	require.NoError(t, err)
	require.NotNil(t, row, "stored row of %s", user)
	require.NotNil(t, row.SponsorID, "stored sponsor of %s", user)
	assert.Equal(t, sponsor, *row.SponsorID, "stored sponsor of %s", user)
}

// unilevelMoveFixture writes root, s under root, q under s, a under root and b under a.
func (it *writerIntegration) unilevelMoveFixture(t *testing.T, tree string) (root, s, q, a, b string) {
	t.Helper()
	root, s, q, a, b = testUserUUID(1), testUserUUID(2), testUserUUID(3), testUserUUID(4), testUserUUID(5)
	it.addUnilevelRoot(t, tree, root)
	placeUnilevel(t, it.writer(t), tree, s, root, root, time.Hour)
	placeUnilevel(t, it.writer(t), tree, q, s, s, 2*time.Hour)
	placeUnilevel(t, it.writer(t), tree, a, root, root, 3*time.Hour)
	placeUnilevel(t, it.writer(t), tree, b, a, a, 4*time.Hour)
	return root, s, q, a, b
}

func TestTreeWriter_AUnilevelMoveRestartsAsTheSameTree(t *testing.T) {
	it := newWriterIntegration(t)
	tree := testTreeUUID(12551)
	root, s, q, a, b := it.unilevelMoveFixture(t, tree)
	writing := it.engine(t)

	it.moveThrough(t, writing, tree, s, a, nil)

	it.requireStoredPlace(t, tree, s, a, nil, 2)
	it.requireStoredPlace(t, tree, q, s, nil, 3)
	it.requireStoredSponsor(t, tree, s, root)
	it.requireStoredSponsor(t, tree, q, s)
	reloaded := it.engine(t)
	it.loadUnilevel(t, reloaded, tree)
	for name, engine := range map[string]*EngineClient{"writing": writing, "reloaded": reloaded} {
		children, err := engine.GetChildren(context.Background(), tree, a)
		require.NoError(t, err)
		ids := make([]string, len(children))
		for i, n := range children {
			ids[i] = n.UserID
		}
		assert.Equal(t, []string{b, s}, ids, "children of a in the %s engine", name)
	}
	requireSameTree(t, writing, reloaded, tree, root, treeTypeUnilevel)
}

func TestTreeWriter_AMoveUnderItsOwnDownlineIsRefusedAndAppendsNothing(t *testing.T) {
	it := newWriterIntegration(t)
	ctx := context.Background()
	tree := testTreeUUID(12552)
	_, s, q, _, _ := it.unilevelMoveFixture(t, tree)
	before, err := it.events.ReadStream(ctx, TreeStreamName(tree), 1, 0)
	require.NoError(t, err)

	_, err = it.writer(t).Move(ctx, MoveRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: s, ParentID: q, MovedAt: moveAt})

	require.Error(t, err)
	assert.Equal(t, engineCodeChangeStepRefused, engineCodeOf(err))
	assert.ErrorContains(t, err, "step 0 (move) refused: TARGET_INSIDE_OWN_SUBTREE")
	assert.ErrorContains(t, err, "nothing was appended")
	after, err := it.events.ReadStream(ctx, TreeStreamName(tree), 1, 0)
	require.NoError(t, err)
	assert.Len(t, after, len(before))
}

func TestTreeWriter_ABinaryRemovalRefusedForRoomSucceedsAfterAMove(t *testing.T) {
	it := newWriterIntegration(t)
	ctx := context.Background()
	tree := testTreeUUID(12553)
	it.binaryAddRoot(t, tree, binaryRoot)
	it.binaryPlace(t, tree, binaryTwoLevels...)
	w, _ := it.binaryWriter(t)
	_, err := w.Remove(ctx, RemoveRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: binaryL, RemovedAt: binaryRemovedAt})
	requireRefusal(t, err, policyCodeRemovalDownlineDoesNotFit)
	writing := it.engine(t)

	it.moveThrough(t, writing, tree, binaryLR, binaryR, intPtr(0))
	it.requireStoredPlace(t, tree, binaryLR, binaryR, intPtr(0), 2)
	it.requireStoredSponsor(t, tree, binaryLR, binaryLL)
	afterMove := it.engine(t)
	it.binaryLoad(t, tree, afterMove)
	requireSameTree(t, writing, afterMove, tree, binaryRoot, treeTypeBinary)
	retrying := it.engine(t)
	res, err := NewTreeWriter(it.events, it.store, it.snapshots, retrying, NewPostgresTreeLocker(it.dsn)).
		Remove(ctx, RemoveRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: binaryL, RemovedAt: moveAt.Add(time.Hour)})

	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	it.requireStoredPlace(t, tree, binaryLL, binaryRoot, intPtr(0), 1)
	fresh := it.engine(t)
	it.binaryLoad(t, tree, fresh)
	requireAbsent(t, fresh, tree, binaryL)
	requireSameTree(t, retrying, fresh, tree, binaryRoot, treeTypeBinary)
}

func TestTreeWriter_AMatrixRemovalRefusedForRoomSucceedsAfterAMove(t *testing.T) {
	it := newWriterIntegration(t)
	ctx := context.Background()
	tree := testTreeUUID(12554)
	it.matrixBuild(t, tree)
	_, err := it.writer(t).Remove(ctx, RemoveRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: matrixA, RemovedAt: matrixRemovedAt})
	requireRefusal(t, err, policyCodeRemovalDownlineDoesNotFit)
	writing := it.engine(t)

	it.moveThrough(t, writing, tree, matrixC, matrixX, intPtr(1))
	it.requireStoredPlace(t, tree, matrixC, matrixX, intPtr(1), 2)
	it.requireStoredPlace(t, tree, matrixD, matrixC, intPtr(0), 3)
	it.requireStoredSponsor(t, tree, matrixC, matrixA)
	afterMove := it.engine(t)
	it.matrixLoad(t, afterMove, it.snapshots, tree)
	requireSameTree(t, writing, afterMove, tree, matrixRoot, treeTypeMatrix)
	retrying := it.engine(t)
	res, err := it.matrixWriterOver(retrying, it.snapshots).
		Remove(ctx, RemoveRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: matrixA, RemovedAt: moveAt.Add(time.Hour)})

	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	it.requireStoredPlace(t, tree, matrixB, matrixRoot, intPtr(0), 1)
	fresh := it.engine(t)
	it.matrixLoad(t, fresh, it.snapshots, tree)
	requireAbsent(t, fresh, tree, matrixA)
	requireSameTree(t, retrying, fresh, tree, matrixRoot, treeTypeMatrix)
}
