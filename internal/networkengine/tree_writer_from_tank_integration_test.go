package networkengine

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// matrixFromTank places user from tree's holding tank through a writer over
// engine, at parent and slot when given, and returns the node_placed the write
// appended at version. skip climbs past sponsors in the tank.
func (it *writerIntegration) matrixFromTank(t *testing.T, engine TreeRebuilder, tree, user, parent string, slot *int,
	skip bool, version int64) NodePlacedPayload {
	t.Helper()
	ctx := context.Background()
	res, err := it.matrixWriterOver(engine, NewMemorySnapshotStore()).PlaceFromTank(ctx,
		PlaceFromTankRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: user, ParentID: parent, Position: slot,
			SkipWaitingSponsor: skip})
	require.NoError(t, err, "placing %s from the tank", user)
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

// rowPlace is one active row's place, as matrixRequireRows compares it.
type rowPlace struct {
	Parent, Sponsor *string
	Depth           int
	Slot            *int
	EnrolledAt      int64
}

// matrixRequireRows fails t unless tree's active rows, the root's aside, hold
// want's users with want's parent, sponsor, depth, slot and enrolled_at.
func (it *writerIntegration) matrixRequireRows(t *testing.T, tree string, want treeState) {
	t.Helper()
	rows, err := it.store.GetByTree(context.Background(), tree)
	require.NoError(t, err)
	got := make(map[string]rowPlace, len(rows))
	for _, r := range rows {
		if r.UserID != matrixRoot {
			got[r.UserID] = rowPlace{Parent: r.ParentID, Sponsor: r.SponsorID, Depth: r.Depth, Slot: r.Position,
				EnrolledAt: r.EnrolledAt.Unix()}
		}
	}
	expected := make(map[string]rowPlace, len(want.Nodes))
	for user, n := range want.Nodes {
		if user != matrixRoot {
			expected[user] = rowPlace{Parent: n.Parent, Sponsor: n.Sponsor, Depth: int(n.Depth), Slot: n.Slot,
				EnrolledAt: n.EnrolledAt}
		}
	}
	require.Equal(t, expected, got, "active rows of tree %s", tree)
}

// matrixAfterTankReturns is the fixture tree after A's holding_tank removal and
// the return of A, D, C and E from the tank.
func matrixAfterTankReturns() treeState {
	return treeState{Nodes: map[string]restoredNode{
		matrixRoot: matrixNode(nil, nil, 0, 0, 0),
		matrixA:    matrixNode(&matrixRoot, &matrixRoot, 1, 0, time.Hour),
		matrixX:    matrixNode(&matrixRoot, &matrixRoot, 1, 1, 2*time.Hour),
		matrixD:    matrixNode(&matrixA, &matrixA, 2, 0, 5*time.Hour),
		matrixC:    matrixNode(&matrixA, &matrixA, 2, 1, 3*time.Hour),
		matrixE:    matrixNode(&matrixX, &matrixX, 2, 0, 6*time.Hour),
	}}
}

// matrixTankAfterReturns is the holding tank once A, D, C and E have left it.
func matrixTankAfterReturns() []TankEntry {
	placed := int64(5)
	return []TankEntry{{UserID: matrixB, SponsorID: matrixA, EnrolledAt: writeTime.Add(4 * time.Hour).Unix(),
		FirstPlacedVersion: &placed, EnteredVersion: matrixFixtureVersion + 1}}
}

func TestTreeWriter_UsersPlacedBackFromTheTankRestartAsTheSameTree(t *testing.T) {
	for i, snapshot := range []bool{false, true} {
		t.Run(fmt.Sprintf("snapshot %t", snapshot), func(t *testing.T) {
			it := newWriterIntegration(t)
			tree := testTreeUUID(12421 + i)
			it.matrixBuild(t, tree)
			if snapshot {
				it.matrixStoreSnapshot(t, tree)
			}
			want := matrixAfterTankReturns()
			it.matrixRemove(t, it.engine(t), NewMemorySnapshotStore(), tree, PruningHoldingTank)

			a := it.matrixFromTank(t, it.engine(t), tree, matrixA, "", nil, false, matrixFixtureVersion+2)
			d := it.matrixFromTank(t, it.engine(t), tree, matrixD, "", nil, true, matrixFixtureVersion+3)
			c := it.matrixFromTank(t, it.engine(t), tree, matrixC, matrixA, intPtr(1), false, matrixFixtureVersion+4)
			writing := it.engine(t)
			e := it.matrixFromTank(t, writing, tree, matrixE, "", nil, false, matrixFixtureVersion+5)

			assert.Equal(t, matrixRoot, a.SponsorID, "sponsor of A")
			assert.Equal(t, matrixA, d.SponsorID, "sponsor of D")
			assert.Equal(t, matrixA, c.SponsorID, "sponsor of C")
			assert.Equal(t, matrixX, e.SponsorID, "sponsor of E")
			matrixRequireState(t, writing, tree, want, "writing")
			it.matrixRequireRows(t, tree, want)
			it.matrixRequireTank(t, tree, matrixTankAfterReturns())
			requireAbsent(t, writing, tree, matrixB)

			fresh := it.engine(t)
			reloading := &matrixLoadCounter{TreeRebuilder: fresh}
			loaded := it.matrixLoad(t, reloading, it.snapshots, tree)

			assert.Equal(t, len(want.Nodes), loaded.Nodes)
			if snapshot {
				assert.Equal(t, 1, reloading.restores, "restores by the reloading worker")
				assert.Zero(t, reloading.creates, "creates by the reloading worker")
			} else {
				assert.Zero(t, reloading.restores, "restores by the reloading worker")
				assert.Equal(t, 1, reloading.creates, "creates by the reloading worker")
			}
			matrixRequireState(t, fresh, tree, want, "reloading")
			it.matrixRequireRows(t, tree, want)
			it.matrixRequireTank(t, tree, matrixTankAfterReturns())
			requireAbsent(t, fresh, tree, matrixB)
			requireSameTree(t, writing, fresh, tree, matrixRoot, treeTypeMatrix)
		})
	}
}

var (
	sequenceS = testUserUUID(127)
	sequenceX = testUserUUID(128)
	sequenceY = testUserUUID(129)
)

func TestTreeWriter_AUserWhoseSponsorLeftComesBackFromTheTankWithALiveSponsor(t *testing.T) {
	it := newWriterIntegration(t)
	ctx := context.Background()
	tree := testTreeUUID(11771)
	w := func(engine TreeRebuilder) *TreeWriter { return it.matrixWriterOver(engine, NewMemorySnapshotStore()) }
	res, err := w(it.engine(t)).AddRoot(ctx, AddRootRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: matrixRoot, SponsorID: matrixRoot,
		TreeType: treeTypeMatrix, MatrixWidth: &matrixWidth, MatrixSpillover: &matrixSpillover, EnrolledAt: writeTime})
	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	require.NoError(t, res.ReleaseErr)
	assert.Empty(t, res.Warnings, "warnings adding root %s", matrixRoot)
	for _, p := range []matrixPlacement{
		{user: sequenceS, parent: matrixRoot, sponsor: matrixRoot, slot: 0, after: time.Hour},
		{user: sequenceX, parent: sequenceS, sponsor: sequenceS, slot: 0, after: 2 * time.Hour},
	} {
		res, err := w(it.engine(t)).Place(ctx, PlaceRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: p.user, ParentID: p.parent, SponsorID: p.sponsor,
			Position: intPtr(p.slot), EnrolledAt: writeTime.Add(p.after)})
		require.NoError(t, err, "placing %s", p.user)
		require.NoError(t, res.ProjectionErr, "projecting %s", p.user)
		require.NoError(t, res.ReleaseErr, "unlocking after %s", p.user)
		assert.Empty(t, res.Warnings, "warnings placing %s", p.user)
	}
	remove := func(engine TreeRebuilder, user string, mode PruningMode, version int64) {
		t.Helper()
		res, err := w(engine).Remove(ctx, RemoveRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: user, PruningMode: mode})
		require.NoError(t, err, "removing %s", user)
		require.NoError(t, res.ProjectionErr, "projecting the removal of %s", user)
		require.NoError(t, res.ReleaseErr, "unlocking after removing %s", user)
		assert.Empty(t, res.Warnings, "warnings removing %s", user)
		require.Equal(t, version, res.Version, "stream version after removing %s", user)
	}

	remove(it.engine(t), sequenceS, PruningHoldingTank, 4)
	s := it.matrixFromTank(t, it.engine(t), tree, sequenceS, "", nil, false, 5)
	assert.Equal(t, matrixRoot, s.SponsorID, "sponsor of S")
	remove(it.engine(t), sequenceS, PruningPromoteEarliest, 6)
	x := it.matrixFromTank(t, it.engine(t), tree, sequenceX, "", nil, false, 7)
	assert.Equal(t, matrixRoot, x.SponsorID, "sponsor of X")
	beforeX := it.engine(t)
	res, err = w(beforeX).Place(ctx, PlaceRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: sequenceY, SponsorID: sequenceX,
		EnrolledAt: writeTime.Add(3 * time.Hour)})
	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	require.NoError(t, res.ReleaseErr)
	assert.Empty(t, res.Warnings, "warnings placing %s", sequenceY)
	require.Equal(t, int64(8), res.Version, "stream version after placing Y")
	matrixRequireState(t, beforeX, tree, treeState{Nodes: map[string]restoredNode{
		matrixRoot: matrixNode(nil, nil, 0, 0, 0),
		sequenceX:  matrixNode(&matrixRoot, &matrixRoot, 1, 0, 2*time.Hour),
		sequenceY:  matrixNode(&sequenceX, &sequenceX, 2, 0, 3*time.Hour),
	}}, "writing, before X leaves")

	writing := it.engine(t)
	remove(writing, sequenceX, PruningPromoteEarliest, 9)

	want := treeState{Nodes: map[string]restoredNode{
		matrixRoot: matrixNode(nil, nil, 0, 0, 0),
		sequenceY:  matrixNode(&matrixRoot, &matrixRoot, 1, 0, 3*time.Hour),
	}}
	matrixRequireState(t, writing, tree, want, "writing")
	it.matrixRequireRows(t, tree, want)
	it.matrixRequireTank(t, tree, []TankEntry{})
	requireAbsent(t, writing, tree, sequenceS)
	requireAbsent(t, writing, tree, sequenceX)
	fresh := it.engine(t)
	it.matrixLoad(t, fresh, it.snapshots, tree)
	matrixRequireState(t, fresh, tree, want, "reloading")
	it.matrixRequireRows(t, tree, want)
	it.matrixRequireTank(t, tree, []TankEntry{})
	requireAbsent(t, fresh, tree, sequenceS)
	requireAbsent(t, fresh, tree, sequenceX)
	requireSameTree(t, writing, fresh, tree, matrixRoot, treeTypeMatrix)
}
