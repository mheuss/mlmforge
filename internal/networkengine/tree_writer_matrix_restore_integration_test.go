package networkengine

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// matrixLoadCounter counts the calls that show how a worker got its matrix
// tree, and passes every call through.
type matrixLoadCounter struct {
	TreeRebuilder
	restores int
	creates  int
}

func (e *matrixLoadCounter) CreateMatrixTree(ctx context.Context, structure string, width int, spillover string) error {
	e.creates++
	return e.TreeRebuilder.CreateMatrixTree(ctx, structure, width, spillover)
}

func (e *matrixLoadCounter) CreateTree(ctx context.Context, structure, treeType string) error {
	e.creates++
	return e.TreeRebuilder.CreateTree(ctx, structure, treeType)
}

func (e *matrixLoadCounter) RestoreSnapshot(ctx context.Context, structure string, format int, treeType string, data json.RawMessage) error {
	e.restores++
	return e.TreeRebuilder.RestoreSnapshot(ctx, structure, format, treeType, data)
}

var (
	matrixRoot = testUserUUID(1)
	matrixA    = testUserUUID(2)
	matrixX    = testUserUUID(3)
	matrixC    = testUserUUID(4)
	matrixB    = testUserUUID(5)
	matrixD    = testUserUUID(6)
	matrixE    = testUserUUID(7)
)

var (
	matrixWidth     = 2
	matrixSpillover = "breadth_first"
)

// matrixPlacement is one node_placed a matrix restore test writes.
type matrixPlacement struct {
	user, parent, sponsor string
	slot                  int
	after                 time.Duration
}

// matrixFixture is the tree under matrixRoot, in placement order.
var matrixFixture = []matrixPlacement{
	{user: matrixA, parent: matrixRoot, sponsor: matrixRoot, slot: 0, after: time.Hour},
	{user: matrixX, parent: matrixRoot, sponsor: matrixA, slot: 1, after: 2 * time.Hour},
	{user: matrixC, parent: matrixA, sponsor: matrixA, slot: 1, after: 3 * time.Hour},
	{user: matrixB, parent: matrixA, sponsor: matrixA, slot: 0, after: 4 * time.Hour},
	{user: matrixD, parent: matrixC, sponsor: matrixC, slot: 0, after: 5 * time.Hour},
	{user: matrixE, parent: matrixB, sponsor: matrixX, slot: 0, after: 6 * time.Hour},
}

// matrixFixtureVersion is the expected stream version after the root and
// matrixFixture.
const matrixFixtureVersion = 7

var matrixRemovedAt = writeTime.Add(7 * time.Hour)

// matrixWriterOver builds a TreeWriter over engine and snapshots, with the
// Postgres event store, tree store and lock.
func (it *writerIntegration) matrixWriterOver(engine TreeRebuilder, snapshots SnapshotStore) *TreeWriter {
	return NewTreeWriter(it.events, it.store, snapshots, engine, NewPostgresTreeLocker(it.dsn))
}

// matrixBuild writes the root and matrixFixture, each through a writer over a
// worker of its own.
func (it *writerIntegration) matrixBuild(t *testing.T, tree string) {
	t.Helper()
	ctx := context.Background()
	res, err := it.writer(t).AddRoot(ctx, AddRootRequest{TreeID: tree, UserID: matrixRoot, SponsorID: matrixRoot,
		TreeType: treeTypeMatrix, MatrixWidth: &matrixWidth, MatrixSpillover: &matrixSpillover, EnrolledAt: writeTime})
	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	require.NoError(t, res.ReleaseErr)
	assert.Empty(t, res.Warnings, "warnings adding root %s", matrixRoot)
	for _, p := range matrixFixture {
		res, err := it.writer(t).Place(ctx, PlaceRequest{TreeID: tree, UserID: p.user, ParentID: p.parent,
			SponsorID: p.sponsor, Position: intPtr(p.slot), EnrolledAt: writeTime.Add(p.after)})
		require.NoError(t, err, "placing %s", p.user)
		require.NoError(t, res.ProjectionErr, "projecting %s", p.user)
		require.NoError(t, res.ReleaseErr, "unlocking after %s", p.user)
		assert.Empty(t, res.Warnings, "warnings placing %s", p.user)
	}
}

// matrixStoreSnapshot loads tree into a fresh worker, and stores its snapshot
// in Postgres at matrixFixtureVersion.
func (it *writerIntegration) matrixStoreSnapshot(t *testing.T, tree string) {
	t.Helper()
	ctx := context.Background()
	seeding := it.engine(t)
	it.matrixLoad(t, seeding, NewMemorySnapshotStore(), tree)
	taken, err := seeding.TakeSnapshot(ctx, tree)
	require.NoError(t, err)
	requireStored(t, ctx, it.snapshots,
		Snapshot{TreeID: tree, Version: matrixFixtureVersion, Format: taken.Format, TreeType: taken.TreeType, Data: taken.Data})
}

// matrixRemove removes matrixA from tree under mode, through a writer over
// engine and snapshots.
func (it *writerIntegration) matrixRemove(t *testing.T, engine TreeRebuilder, snapshots SnapshotStore, tree string,
	mode PruningMode) {
	t.Helper()
	res, err := it.matrixWriterOver(engine, snapshots).Remove(context.Background(),
		RemoveRequest{TreeID: tree, UserID: matrixA, RemovedAt: matrixRemovedAt, PruningMode: mode})
	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	require.NoError(t, res.ReleaseErr)
	assert.Empty(t, res.Warnings, "warnings removing %s", matrixA)
	require.Equal(t, int64(matrixFixtureVersion+1), res.Version, "stream version after the removal")
}

// matrixLoad loads tree into engine through a writer over snapshots that has
// no policy to ask.
func (it *writerIntegration) matrixLoad(t *testing.T, engine TreeRebuilder, snapshots SnapshotStore, tree string) LoadResult {
	t.Helper()
	w := it.matrixWriterOver(engine, snapshots)
	w.policy = func(treeShape, SponsorHistory) Policy { panic("the load asked for a policy") }
	loaded, err := w.Load(context.Background(),
		LoadRequest{TreeID: tree, TreeType: treeTypeMatrix, MatrixWidth: &matrixWidth, MatrixSpillover: &matrixSpillover})
	require.NoError(t, err)
	require.NoError(t, loaded.ReleaseErr)
	assert.Empty(t, loaded.Warnings)
	return loaded
}

// matrixNode is a matrix user's expected place.
func matrixNode(parent, sponsor *string, depth uint32, slot int, after time.Duration) restoredNode {
	return restoredNode{Parent: parent, Sponsor: sponsor, Depth: depth, Slot: &slot,
		EnrolledAt: writeTime.Add(after).Unix()}
}

// matrixAfterPromoteEarliest is matrixFixture after matrixA's promote_earliest
// removal.
func matrixAfterPromoteEarliest() treeState {
	return treeState{Nodes: map[string]restoredNode{
		matrixRoot: matrixNode(nil, nil, 0, 0, 0),
		matrixX:    matrixNode(&matrixRoot, &matrixRoot, 1, 1, 2*time.Hour),
		matrixC:    matrixNode(&matrixRoot, &matrixRoot, 1, 0, 3*time.Hour),
		matrixB:    matrixNode(&matrixC, &matrixRoot, 2, 1, 4*time.Hour),
		matrixD:    matrixNode(&matrixC, &matrixC, 2, 0, 5*time.Hour),
		matrixE:    matrixNode(&matrixB, &matrixX, 3, 0, 6*time.Hour),
	}}
}

// matrixAfterHoldingTank is matrixFixture after matrixA's holding_tank
// removal.
func matrixAfterHoldingTank() treeState {
	return treeState{Nodes: map[string]restoredNode{
		matrixRoot: matrixNode(nil, nil, 0, 0, 0),
		matrixX:    matrixNode(&matrixRoot, &matrixRoot, 1, 1, 2*time.Hour),
	}}
}

// matrixTankAfterHoldingTank is the holding tank after matrixA's holding_tank
// removal, in tank order.
func matrixTankAfterHoldingTank() []TankEntry {
	entry := func(user, sponsor string, placed int64, after time.Duration) TankEntry {
		return TankEntry{UserID: user, SponsorID: sponsor, EnrolledAt: writeTime.Add(after).Unix(),
			FirstPlacedVersion: &placed, EnteredVersion: matrixFixtureVersion + 1}
	}
	return []TankEntry{
		entry(matrixA, matrixRoot, 2, time.Hour),
		entry(matrixC, matrixA, 4, 3*time.Hour),
		entry(matrixB, matrixA, 5, 4*time.Hour),
		entry(matrixD, matrixC, 6, 5*time.Hour),
		entry(matrixE, matrixX, 7, 6*time.Hour),
	}
}

// matrixRequireTank fails t unless the store's holding tank for tree is want.
func (it *writerIntegration) matrixRequireTank(t *testing.T, tree string, want []TankEntry) {
	t.Helper()
	got, err := it.writer(t).HoldingTank(context.Background(), tree, nil)
	require.NoError(t, err)
	require.Equal(t, want, got)
}

// matrixRequireState fails t unless engine holds want in tree, every user and
// the holding tank, from the root down.
func matrixRequireState(t *testing.T, engine treeStateReader, tree string, want treeState, which string) {
	t.Helper()
	got, err := readTreeState(context.Background(), engine, tree, matrixRoot, treeTypeMatrix)
	require.NoError(t, err)
	if diffs := diffTreeStates(want, got); len(diffs) > 0 {
		require.Failf(t, "tree differs from its expected state",
			"%s worker, tree %s:\n%s",
			which, tree, strings.Join(diffs, "\n"))
	}
}

func TestTreeWriter_AMatrixRemovalRestartsAsTheSameTree(t *testing.T) {
	cases := []struct {
		mode     PruningMode
		snapshot bool
		want     func() treeState
		tank     []TankEntry
		nodes    int
	}{
		{PruningPromoteEarliest, false, matrixAfterPromoteEarliest, []TankEntry{}, 6},
		{PruningPromoteEarliest, true, matrixAfterPromoteEarliest, []TankEntry{}, 6},
		{PruningHoldingTank, false, matrixAfterHoldingTank, matrixTankAfterHoldingTank(), 2},
		{PruningHoldingTank, true, matrixAfterHoldingTank, matrixTankAfterHoldingTank(), 2},
	}
	for i, tc := range cases {
		t.Run(fmt.Sprintf("%s, snapshot %t", tc.mode, tc.snapshot), func(t *testing.T) {
			it := newWriterIntegration(t)
			ctx := context.Background()
			tree := testTreeUUID(12411 + i)
			it.matrixBuild(t, tree)
			if tc.snapshot {
				it.matrixStoreSnapshot(t, tree)
			}
			want := tc.want()

			base := it.engine(t)
			writing := &matrixLoadCounter{TreeRebuilder: base}
			it.matrixRemove(t, writing, NewMemorySnapshotStore(), tree, tc.mode)
			require.Zero(t, writing.restores, "restores by the writing worker")
			require.Equal(t, 1, writing.creates, "creates by the writing worker")
			matrixRequireState(t, base, tree, want, "writing")
			it.matrixRequireTank(t, tree, tc.tank)
			requireAbsent(t, base, tree, matrixA)
			for _, e := range tc.tank {
				requireAbsent(t, base, tree, e.UserID)
			}
			if !tc.snapshot {
				it.requireNoStoredSnapshot(t, tree)
			}

			fresh := it.engine(t)
			reloading := &matrixLoadCounter{TreeRebuilder: fresh}
			loaded := it.matrixLoad(t, reloading, it.snapshots, tree)

			assert.Equal(t, tc.nodes, loaded.Nodes)
			if tc.snapshot {
				assert.Equal(t, 1, reloading.restores, "restores by the reloading worker")
				assert.Zero(t, reloading.creates, "creates by the reloading worker")
				stored, found, err := it.snapshots.Get(ctx, tree)
				require.NoError(t, err)
				require.True(t, found, "tree %s has no stored snapshot after the reload", tree)
				assert.Equal(t, int64(matrixFixtureVersion), stored.Version, "stored snapshot version after the reload")
			} else {
				assert.Zero(t, reloading.restores, "restores by the reloading worker")
				assert.Equal(t, 1, reloading.creates, "creates by the reloading worker")
			}
			matrixRequireState(t, fresh, tree, want, "reloading")
			it.matrixRequireTank(t, tree, tc.tank)
			requireAbsent(t, fresh, tree, matrixA)
			for _, e := range tc.tank {
				requireAbsent(t, fresh, tree, e.UserID)
			}
			requireSameTree(t, base, fresh, tree, matrixRoot, treeTypeMatrix)
		})
	}
}
