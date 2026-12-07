package networkengine

import (
	"context"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// binarySpot is where one user sits in a binary tree. A nil parent marks the
// root.
type binarySpot struct {
	parent  *string
	sponsor *string
	slot    int
	depth   uint32
}

// binaryPlacement is one node_placed a binary test writes.
type binaryPlacement struct {
	user, parent, sponsor string
	slot                  int
}

// binaryEnrolledAt gives each user a distinct enrollment time, from the
// number a testUserUUID ends in.
func binaryEnrolledAt(user string) time.Time {
	n, err := strconv.Atoi(user[len(user)-12:])
	if err != nil {
		panic(fmt.Sprintf("binaryEnrolledAt: %q does not end in a 12-digit number: %v", user, err))
	}
	return writeTime.Add(time.Duration(n) * time.Hour)
}

// binaryRemovedAt is later than every binaryEnrolledAt the tests use.
var binaryRemovedAt = writeTime.Add(24 * time.Hour)

// binaryWriter returns a writer over a fresh worker, and that worker.
func (it *writerIntegration) binaryWriter(t *testing.T) (*TreeWriter, *EngineClient) {
	t.Helper()
	engine := it.engine(t)
	return NewTreeWriter(it.events, it.store, it.snapshots, engine, NewPostgresTreeLocker(it.dsn)), engine
}

func (it *writerIntegration) binaryAddRoot(t *testing.T, tree, root string) {
	t.Helper()
	w, _ := it.binaryWriter(t)
	res, err := w.AddRoot(context.Background(), AddRootRequest{TreeID: tree, UserID: root, SponsorID: root,
		TreeType: treeTypeBinary, EnrolledAt: binaryEnrolledAt(root)})
	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
}

// binaryPlace writes each placement through its own writer, and returns the
// worker of the last one.
func (it *writerIntegration) binaryPlace(t *testing.T, tree string, places ...binaryPlacement) *EngineClient {
	t.Helper()
	var last *EngineClient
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

// binaryRemove removes user through a writer of its own, and returns that
// writer's worker.
func (it *writerIntegration) binaryRemove(t *testing.T, tree, user string) *EngineClient {
	t.Helper()
	w, last := it.binaryWriter(t)
	res, err := w.Remove(context.Background(), RemoveRequest{TreeID: tree, UserID: user, RemovedAt: binaryRemovedAt})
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

// binaryAssertSpots checks that engine holds exactly the users in want, from
// the root down, each at its spot and with its enrollment time.
func binaryAssertSpots(t *testing.T, engine *EngineClient, tree string, want map[string]binarySpot) {
	t.Helper()
	expected := make(map[string]restoredNode, len(want))
	for user, spot := range want {
		slot := spot.slot
		expected[user] = restoredNode{Parent: spot.parent, Sponsor: spot.sponsor, Depth: spot.depth,
			Slot: &slot, EnrolledAt: binaryEnrolledAt(user).Unix()}
	}
	got, err := readTreeState(context.Background(), engine, tree, binaryRoot, treeTypeBinary)
	require.NoError(t, err)
	assert.Equal(t, expected, got.Nodes)
}

// The binary tests place these users.
var (
	binaryRoot = testUserUUID(1)
	binaryL    = testUserUUID(2)
	binaryR    = testUserUUID(3)
	binaryLL   = testUserUUID(4)
	binaryLR   = testUserUUID(5)
	binaryRR   = testUserUUID(6)
)

// binaryTwoLevels is a tree two levels below its root. binaryLR is a leaf
// sponsored by binaryLL that sponsored binaryRR, the only child of binaryR,
// in its right slot.
var binaryTwoLevels = []binaryPlacement{
	{user: binaryL, parent: binaryRoot, sponsor: binaryRoot, slot: 0},
	{user: binaryR, parent: binaryRoot, sponsor: binaryRoot, slot: 1},
	{user: binaryLL, parent: binaryL, sponsor: binaryL, slot: 0},
	{user: binaryLR, parent: binaryL, sponsor: binaryLL, slot: 1},
	{user: binaryRR, parent: binaryR, sponsor: binaryLR, slot: 1},
}

// binaryRootSpot is where the root of every binary test tree sits.
var binaryRootSpot = binarySpot{parent: nil, sponsor: nil, slot: 0, depth: 0}

// binaryAfterRemoval is binaryTwoLevels once binaryLR is removed.
func binaryAfterRemoval() map[string]binarySpot {
	return map[string]binarySpot{
		binaryRoot: binaryRootSpot,
		binaryL:    {parent: &binaryRoot, sponsor: &binaryRoot, slot: 0, depth: 1},
		binaryR:    {parent: &binaryRoot, sponsor: &binaryRoot, slot: 1, depth: 1},
		binaryLL:   {parent: &binaryL, sponsor: &binaryL, slot: 0, depth: 2},
		binaryRR:   {parent: &binaryR, sponsor: &binaryLL, slot: 1, depth: 2},
	}
}

func TestTreeWriter_BinaryAddReloadsEveryField(t *testing.T) {
	it := newWriterIntegration(t)
	tree := testTreeUUID(3240)
	it.binaryAddRoot(t, tree, binaryRoot)
	last := it.binaryPlace(t, tree, binaryTwoLevels...)

	want := map[string]binarySpot{
		binaryRoot: binaryRootSpot,
		binaryL:    {parent: &binaryRoot, sponsor: &binaryRoot, slot: 0, depth: 1},
		binaryR:    {parent: &binaryRoot, sponsor: &binaryRoot, slot: 1, depth: 1},
		binaryLL:   {parent: &binaryL, sponsor: &binaryL, slot: 0, depth: 2},
		binaryLR:   {parent: &binaryL, sponsor: &binaryLL, slot: 1, depth: 2},
		binaryRR:   {parent: &binaryR, sponsor: &binaryLR, slot: 1, depth: 2},
	}
	binaryAssertSpots(t, last, tree, want)

	fresh := it.engine(t)
	loaded := it.binaryLoad(t, tree, fresh)

	assert.Empty(t, loaded.Warnings)
	assert.Equal(t, 6, loaded.Nodes)
	binaryAssertSpots(t, fresh, tree, want)
	binaryAssertSlotRules(t, fresh, tree)
	requireSameTree(t, last, fresh, tree, binaryRoot, treeTypeBinary)
}

func TestTreeWriter_BinaryRemoveReloadsEveryRemainingField(t *testing.T) {
	it := newWriterIntegration(t)
	ctx := context.Background()
	tree := testTreeUUID(3241)
	it.binaryAddRoot(t, tree, binaryRoot)
	it.binaryPlace(t, tree, binaryTwoLevels...)

	last := it.binaryRemove(t, tree, binaryLR)

	want := binaryAfterRemoval()
	binaryAssertRemoval(t, last, tree, want)
	row, err := it.store.GetNode(ctx, tree, binaryRR)
	require.NoError(t, err)
	require.NotNil(t, row)
	require.NotNil(t, row.SponsorID)
	assert.Equal(t, binaryLL, *row.SponsorID, "stored sponsor of the removed leaf's recruit")
	gone, err := it.store.GetNode(ctx, tree, binaryLR)
	require.NoError(t, err)
	assert.Nil(t, gone, "the removed leaf still has an active row")

	fresh := it.engine(t)
	loaded := it.binaryLoad(t, tree, fresh)

	assert.Empty(t, loaded.Warnings)
	assert.Equal(t, 5, loaded.Nodes)
	binaryAssertRemoval(t, fresh, tree, want)
	binaryAssertSlotRules(t, fresh, tree)
	requireSameTree(t, last, fresh, tree, binaryRoot, treeTypeBinary)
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
	last := it.binaryRemove(t, tree, binaryLR)

	want := binaryAfterRemoval()
	binaryAssertRemoval(t, last, tree, want)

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
	requireSameTree(t, last, fresh, tree, binaryRoot, treeTypeBinary)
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
