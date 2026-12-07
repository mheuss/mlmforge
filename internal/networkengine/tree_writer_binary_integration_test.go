package networkengine

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// binarySpot is where one user sits in a binary tree. A nil parent marks the
// root.
type binarySpot struct {
	parent  *string
	sponsor string
	slot    int
	depth   uint32
}

// binaryPlacement is one node_placed a binary test writes.
type binaryPlacement struct {
	user, parent, sponsor string
	slot                  int
}

// binaryEnrolledAt gives each user a distinct enrollment time.
func binaryEnrolledAt(user string) time.Time {
	n := 0
	for _, r := range user[len(user)-4:] {
		n = n*10 + int(r-'0')
	}
	return writeTime.Add(time.Duration(n) * time.Hour)
}

// binaryWrite is the worker one write went through. A writer's worker takes
// one write only: its next write would build the tree again.
type binaryWrite struct {
	engine *EngineClient
}

// binaryWriter returns a writer over a fresh worker, and that worker.
func (it *writerIntegration) binaryWriter(t *testing.T) (*TreeWriter, binaryWrite) {
	t.Helper()
	engine := it.engine(t)
	return NewTreeWriter(it.events, it.store, it.snapshots, engine, NewPostgresTreeLocker(it.dsn)), binaryWrite{engine: engine}
}

func (it *writerIntegration) binaryAddRoot(t *testing.T, tree, root string) binaryWrite {
	t.Helper()
	w, last := it.binaryWriter(t)
	res, err := w.AddRoot(context.Background(), AddRootRequest{TreeID: tree, UserID: root, SponsorID: root,
		TreeType: treeTypeBinary, EnrolledAt: binaryEnrolledAt(root)})
	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	return last
}

// binaryPlace writes each placement through its own writer, and returns the
// worker of the last one.
func (it *writerIntegration) binaryPlace(t *testing.T, tree string, places ...binaryPlacement) binaryWrite {
	t.Helper()
	var last binaryWrite
	for _, p := range places {
		var w *TreeWriter
		w, last = it.binaryWriter(t)
		slot := p.slot
		res, err := w.Place(context.Background(), PlaceRequest{TreeID: tree, UserID: p.user, ParentID: p.parent,
			SponsorID: p.sponsor, Position: &slot, EnrolledAt: binaryEnrolledAt(p.user)})
		require.NoError(t, err, "placing %s", p.user)
		require.NoError(t, res.ProjectionErr, "placing %s", p.user)
	}
	return last
}

func (it *writerIntegration) binaryRemove(t *testing.T, tree, user string) binaryWrite {
	t.Helper()
	w, last := it.binaryWriter(t)
	res, err := w.Remove(context.Background(), RemoveRequest{TreeID: tree, UserID: user, RemovedAt: writeTime.Add(time.Hour)})
	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	return last
}

// binaryLoad loads tree into engine through a new writer.
func (it *writerIntegration) binaryLoad(t *testing.T, tree string, engine TreeRebuilder) LoadResult {
	t.Helper()
	loaded, err := NewTreeWriter(it.events, it.store, it.snapshots, engine, NewPostgresTreeLocker(it.dsn)).
		Load(context.Background(), LoadRequest{TreeID: tree, TreeType: treeTypeBinary})
	require.NoError(t, err)
	require.NoError(t, loaded.ReleaseErr)
	return loaded
}

// binaryAssertSpots checks each user's parent, sponsor, slot, depth and
// enrollment time in engine against want.
func binaryAssertSpots(t *testing.T, engine *EngineClient, tree string, want map[string]binarySpot) {
	t.Helper()
	ctx := context.Background()
	for user, spot := range want {
		got, err := engine.GetPosition(ctx, tree, user)
		require.NoError(t, err, "GetPosition(%s)", user)
		assert.Equal(t, spot.parent, got.ParentUserID, "parent of %s", user)
		require.NotNil(t, got.SponsorUserID, "sponsor of %s", user)
		assert.Equal(t, spot.sponsor, *got.SponsorUserID, "sponsor of %s", user)
		assert.Equal(t, spot.slot, got.Position, "slot of %s", user)
		assert.Equal(t, spot.depth, got.Depth, "depth of %s", user)
		assert.Equal(t, binaryEnrolledAt(user).Unix(), got.EnrolledAt, "enrolled_at of %s", user)
	}
}

// The binary tests place these users.
var (
	binaryRoot = testUserUUID(1)
	binaryL    = testUserUUID(2)
	binaryR    = testUserUUID(3)
	binaryLL   = testUserUUID(4)
	binaryLR   = testUserUUID(5)
	binaryRL   = testUserUUID(6)
)

// binaryTwoLevels is a tree two levels below its root. binaryLR is a leaf that
// sponsored binaryRL, which sits under the other branch.
var binaryTwoLevels = []binaryPlacement{
	{user: binaryL, parent: binaryRoot, sponsor: binaryRoot, slot: 0},
	{user: binaryR, parent: binaryRoot, sponsor: binaryRoot, slot: 1},
	{user: binaryLL, parent: binaryL, sponsor: binaryL, slot: 0},
	{user: binaryLR, parent: binaryL, sponsor: binaryRoot, slot: 1},
	{user: binaryRL, parent: binaryR, sponsor: binaryLR, slot: 0},
}

func TestTreeWriter_BinaryAddReloadsEveryField(t *testing.T) {
	it := newWriterIntegration(t)
	tree := testTreeUUID(3240)
	it.binaryAddRoot(t, tree, binaryRoot)
	w := it.binaryPlace(t, tree, binaryTwoLevels...)

	want := map[string]binarySpot{
		binaryL:  {parent: &binaryRoot, sponsor: binaryRoot, slot: 0, depth: 1},
		binaryR:  {parent: &binaryRoot, sponsor: binaryRoot, slot: 1, depth: 1},
		binaryLL: {parent: &binaryL, sponsor: binaryL, slot: 0, depth: 2},
		binaryLR: {parent: &binaryL, sponsor: binaryRoot, slot: 1, depth: 2},
		binaryRL: {parent: &binaryR, sponsor: binaryLR, slot: 0, depth: 2},
	}
	binaryAssertSpots(t, w.engine, tree, want)

	fresh := it.engine(t)
	loaded := it.binaryLoad(t, tree, fresh)

	assert.Empty(t, loaded.Warnings)
	assert.Equal(t, 6, loaded.Nodes)
	binaryAssertSpots(t, fresh, tree, want)
	binaryAssertSlotRules(t, fresh, tree)
	requireSameTree(t, w.engine, fresh, tree, binaryRoot, treeTypeBinary)
}

func TestTreeWriter_BinaryRemoveReloadsEveryRemainingField(t *testing.T) {
	it := newWriterIntegration(t)
	ctx := context.Background()
	tree := testTreeUUID(3241)
	it.binaryAddRoot(t, tree, binaryRoot)
	it.binaryPlace(t, tree, binaryTwoLevels...)

	w := it.binaryRemove(t, tree, binaryLR)

	want := map[string]binarySpot{
		binaryL:  {parent: &binaryRoot, sponsor: binaryRoot, slot: 0, depth: 1},
		binaryR:  {parent: &binaryRoot, sponsor: binaryRoot, slot: 1, depth: 1},
		binaryLL: {parent: &binaryL, sponsor: binaryL, slot: 0, depth: 2},
		binaryRL: {parent: &binaryR, sponsor: binaryRoot, slot: 0, depth: 2},
	}
	binaryAssertRemoval(t, w.engine, tree, want)
	row, err := it.store.GetNode(ctx, tree, binaryRL)
	require.NoError(t, err)
	require.NotNil(t, row)
	require.NotNil(t, row.SponsorID)
	assert.Equal(t, binaryRoot, *row.SponsorID, "stored sponsor of the removed leaf's recruit")
	gone, err := it.store.GetNode(ctx, tree, binaryLR)
	require.NoError(t, err)
	assert.Nil(t, gone, "the removed leaf still has an active row")

	fresh := it.engine(t)
	loaded := it.binaryLoad(t, tree, fresh)

	assert.Empty(t, loaded.Warnings)
	assert.Equal(t, 5, loaded.Nodes)
	binaryAssertRemoval(t, fresh, tree, want)
	binaryAssertSlotRules(t, fresh, tree)
	requireSameTree(t, w.engine, fresh, tree, binaryRoot, treeTypeBinary)
}

func TestTreeWriter_BinarySnapshotRestoreReloadsEveryField(t *testing.T) {
	it := newWriterIntegration(t)
	ctx := context.Background()
	tree := testTreeUUID(3242)
	it.binaryAddRoot(t, tree, binaryRoot)
	it.binaryPlace(t, tree, binaryTwoLevels[:3]...)
	seeding := it.engine(t)
	seeded := it.binaryLoad(t, tree, seeding)
	require.Empty(t, seeded.Warnings)
	taken, err := seeding.TakeSnapshot(ctx, tree)
	require.NoError(t, err)
	requireStored(t, ctx, it.snapshots, Snapshot{TreeID: tree, Version: 4, TreeType: taken.TreeType, Data: taken.Data})
	it.binaryPlace(t, tree, binaryTwoLevels[3:]...)
	w := it.binaryRemove(t, tree, binaryLR)

	want := map[string]binarySpot{
		binaryL:  {parent: &binaryRoot, sponsor: binaryRoot, slot: 0, depth: 1},
		binaryR:  {parent: &binaryRoot, sponsor: binaryRoot, slot: 1, depth: 1},
		binaryLL: {parent: &binaryL, sponsor: binaryL, slot: 0, depth: 2},
		binaryRL: {parent: &binaryR, sponsor: binaryRoot, slot: 0, depth: 2},
	}
	binaryAssertRemoval(t, w.engine, tree, want)

	fresh := it.engine(t)
	counting := &restoreCountingEngine{TreeRebuilder: fresh}
	loaded := it.binaryLoad(t, tree, counting)

	assert.Empty(t, loaded.Warnings)
	assert.Equal(t, 5, loaded.Nodes)
	assert.Equal(t, 1, counting.restores)
	assert.Zero(t, counting.creates, "the load created the structure rather than building on the restore")
	snap, found, err := it.snapshots.Get(ctx, tree)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, int64(4), snap.Version)
	binaryAssertRemoval(t, fresh, tree, want)
	binaryAssertSlotRules(t, fresh, tree)
	requireSameTree(t, w.engine, fresh, tree, binaryRoot, treeTypeBinary)
}

// binaryAssertSlotRules checks that engine holds tree as binary.
func binaryAssertSlotRules(t *testing.T, engine *EngineClient, tree string) {
	t.Helper()
	err := engine.CheckMutation(context.Background(), tree,
		CheckAddNode(testUserUUID(99), binaryRoot, binaryRoot, writeTime.Unix(), WithPosition(1)))
	assert.True(t, isEngineCode(err, "POSITION_OCCUPIED"), "check_mutation into a filled slot returned %v", err)
}

// binaryAssertRemoval checks want, that binaryLR is gone, and that binaryL's
// right slot is empty.
func binaryAssertRemoval(t *testing.T, engine *EngineClient, tree string, want map[string]binarySpot) {
	t.Helper()
	ctx := context.Background()
	binaryAssertSpots(t, engine, tree, want)
	requireAbsent(t, engine, tree, binaryLR)
	children, err := engine.GetChildren(ctx, tree, binaryL)
	require.NoError(t, err)
	ids := make([]string, 0, len(children))
	for _, c := range children {
		ids = append(ids, c.UserID)
	}
	assert.Equal(t, []string{binaryLL}, ids, "children of the removed leaf's parent")
	err = engine.CheckMutation(ctx, tree,
		CheckAddNode(testUserUUID(99), binaryL, binaryRoot, writeTime.Unix(), WithPosition(1)))
	assert.NoError(t, err, "check_mutation into the vacated slot")
}
