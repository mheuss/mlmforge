package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// versionedEvent builds an event of tree's stream at version.
func versionedEvent(t *testing.T, tree string, version int64, eventType string, payload any) platform.Event {
	t.Helper()
	data, err := json.Marshal(payload)
	require.NoError(t, err)
	return platform.Event{ID: uuid.NewString(), Stream: TreeStreamName(tree), Type: eventType, Version: version, Payload: data}
}

// orNone renders an optional identifier for a failure message.
func orNone(id *string) string {
	if id == nil {
		return "none"
	}
	return *id
}

// treeLister is an engine a test can read a whole tree from.
type treeLister interface {
	TreeInspector
	GetDownline(ctx context.Context, structure, userID string, depth uint32) ([]EngineNode, error)
}

// requireRowsMatchEngine fails unless the users the engine holds from the root
// down are exactly the users with an active row in tree, and every active row
// agrees with the engine's position for that user on parent and depth, and
// every non-root row on position and sponsor.
func requireRowsMatchEngine(t *testing.T, store TreeStore, engine treeLister, tree string) {
	t.Helper()
	requireRowsAgree(t, store, engine, tree, true)
}

// requireRowsAgree compares tree's active rows with the engine. In a tree that
// is not slotted, every non-root row's position must be nil.
func requireRowsAgree(t *testing.T, store TreeStore, engine treeLister, tree string, slotted bool) {
	t.Helper()
	ctx := context.Background()
	rows, err := store.GetByTree(ctx, tree)
	require.NoError(t, err)
	require.NotEmpty(t, rows)
	var root string
	stored := make(map[uuid.UUID]bool, len(rows))
	for _, row := range rows {
		stored[uuid.MustParse(row.UserID)] = true
		if row.ParentID == nil {
			require.Empty(t, root, "two active rows have no parent: %s and %s", root, row.UserID)
			root = row.UserID
		}
	}
	require.NotEmpty(t, root, "no active row has no parent")
	below, err := engine.GetDownline(ctx, tree, root, 0)
	require.NoError(t, err, "engine downline of %s", root)
	held := []string{root}
	for _, n := range below {
		held = append(held, n.UserID)
	}
	for _, user := range held {
		assert.True(t, stored[uuid.MustParse(user)], "the engine holds %s, which has no active row", user)
	}
	assert.Len(t, held, len(rows), "the engine holds %d users and the store has %d active rows", len(held), len(rows))
	for _, row := range rows {
		pos, err := engine.GetPosition(ctx, tree, row.UserID)
		require.NoError(t, err, "engine position of %s", row.UserID)
		assert.True(t, assert.ObjectsAreEqual(row.ParentID, pos.ParentUserID),
			"parent of %s: engine %s, row %s", row.UserID, orNone(pos.ParentUserID), orNone(row.ParentID))
		assert.Equal(t, int(pos.Depth), row.Depth, "depth of %s", row.UserID)
		if row.ParentID == nil {
			continue
		}
		if !slotted {
			assert.Nil(t, row.Position, "position of %s", row.UserID)
		} else if assert.NotNil(t, row.Position, "position of %s", row.UserID) {
			assert.Equal(t, *row.Position, pos.Position, "position of %s", row.UserID)
		}
		assert.True(t, assert.ObjectsAreEqual(row.SponsorID, pos.SponsorUserID),
			"sponsor of %s: engine %s, row %s", row.UserID, orNone(pos.SponsorUserID), orNone(row.SponsorID))
	}
}

// matrixConsumerEnv drives one matrix tree's events through a consumer over
// Postgres and a real worker.
type matrixConsumerEnv struct {
	store    *PostgresTreeStore
	engine   *EngineClient
	consumer *TreeEventConsumer
	tree     string
	shape    treeShape
	version  int64
}

func newMatrixConsumerEnv(t *testing.T, tree string, width int) *matrixConsumerEnv {
	t.Helper()
	store := newTestPostgresTreeStore(t)
	engine, err := NewEngineClient(context.Background(), findWorkerBinary(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = engine.Stop() })
	require.NoError(t, engine.CreateMatrixTree(context.Background(), tree, width, "breadth_first"))
	env := &matrixConsumerEnv{store: store, engine: engine, consumer: NewTreeEventConsumer(store, engine), tree: tree,
		shape: matrixShapeOf(width)}
	spillover := "breadth_first"
	env.handle(t, EventTypeRootAdded, RootAddedPayload{TreeID: tree, UserID: testUserUUID(1), SponsorID: testUserUUID(1),
		EnrolledAt: writeTime, TreeType: treeTypeMatrix, MatrixWidth: &width, MatrixSpillover: &spillover})
	return env
}

func (e *matrixConsumerEnv) handle(t *testing.T, eventType string, payload any) {
	t.Helper()
	e.version++
	require.NoError(t, deliver(context.Background(), e.consumer, versionedEvent(t, e.tree, e.version, eventType, payload)),
		"event at version %d", e.version)
}

func (e *matrixConsumerEnv) place(t *testing.T, user, parent string, position int, after time.Duration) {
	t.Helper()
	e.handle(t, EventTypeNodePlaced, NodePlacedPayload{TreeID: e.tree, UserID: user, ParentID: parent, SponsorID: parent,
		Position: &position, TreeType: treeTypeMatrix, EnrolledAt: writeTime.Add(after)})
}

func (e *matrixConsumerEnv) remove(t *testing.T, user string, mode RemovalMode) {
	t.Helper()
	e.handle(t, EventTypeNodesChanged, plannedRemoval(t, e.engine, e.tree, e.shape, user, mode))
}

// engineCopy returns a new worker holding tree as engine holds it.
func engineCopy(t *testing.T, engine *EngineClient, tree string) *EngineClient {
	t.Helper()
	ctx := context.Background()
	taken, err := engine.TakeSnapshot(ctx, tree)
	require.NoError(t, err)
	second, err := NewEngineClient(ctx, findWorkerBinary(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = second.Stop() })
	require.NoError(t, second.RestoreSnapshot(ctx, tree, taken.Format, taken.TreeType, taken.Data))
	return second
}

// applyMatrixRemoval removes user from tree through a planned change set, and
// returns what it changed.
func applyMatrixRemoval(t *testing.T, engine *EngineClient, tree string, width int, user string, mode RemovalMode) engineOutcome {
	t.Helper()
	out, err := nodesChangedCall(plannedRemoval(t, engine, tree, matrixShapeOf(width), user, mode), nextEventUUID()).
		apply(context.Background(), engine)
	require.NoError(t, err)
	return out
}

func TestTreeConsumer_ARedeliveredHoldingTankRemovalConverges(t *testing.T) {
	env := newMatrixConsumerEnv(t, testTreeUUID(5825), 2)
	root, x, a := testUserUUID(1), testUserUUID(2), testUserUUID(3)
	env.place(t, x, root, 0, time.Hour)
	env.place(t, a, x, 0, 2*time.Hour)
	before := engineCopy(t, env.engine, env.tree)
	removal := versionedEvent(t, env.tree, 4, EventTypeNodesChanged,
		plannedRemoval(t, env.engine, env.tree, env.shape, x, RemovalHoldingTank))
	require.NoError(t, deliver(context.Background(), env.consumer, removal))
	projected := readProjectionState(t, env.store, env.tree, root, x, a)
	tank := readTank(t, env.store, env.tree)
	require.Equal(t, []string{x, a}, heldUsers(t, env.store, env.tree))

	err := deliver(context.Background(), NewTreeEventConsumer(env.store, before), removal)

	require.NoError(t, err)
	assert.Equal(t, projected, readProjectionState(t, env.store, env.tree, root, x, a))
	assert.Equal(t, tank, readTank(t, env.store, env.tree))
	requireRowsMatchEngine(t, env.store, before, env.tree)
}

func TestTreeConsumer_ProjectsAMatrixRemovalTheEngineAgreesWith(t *testing.T) {
	for i, tc := range []struct {
		mode   RemovalMode
		active int
	}{
		{RemovalPromoteEarliest, 5},
		{RemovalHoldingTank, 1},
	} {
		t.Run(string(tc.mode), func(t *testing.T) {
			env := newMatrixConsumerEnv(t, testTreeUUID(5821+i), 2)
			root, x, a, b, c, d := testUserUUID(1), testUserUUID(2), testUserUUID(3), testUserUUID(4), testUserUUID(5), testUserUUID(6)
			env.place(t, x, root, 0, time.Hour)
			env.place(t, a, x, 0, 2*time.Hour)
			env.place(t, b, x, 1, 3*time.Hour)
			env.place(t, c, a, 0, 4*time.Hour)
			env.place(t, d, a, 1, 5*time.Hour)

			env.remove(t, x, tc.mode)

			requireRowsMatchEngine(t, env.store, env.engine, env.tree)
			rows, err := env.store.GetByTree(context.Background(), env.tree)
			require.NoError(t, err)
			assert.Len(t, rows, tc.active)
		})
	}
}

func TestTreeWriter_AHoldingTankRemovalIsTankedInTheStore(t *testing.T) {
	it := newWriterIntegration(t)
	ctx := context.Background()
	tree, root, a, b, c := testTreeUUID(5824), testUserUUID(1), testUserUUID(2), testUserUUID(3), testUserUUID(4)
	width, spillover := 3, "breadth_first"
	// Each write gets its own writer over a fresh worker.
	writer := func(engine TreeRebuilder) *TreeWriter {
		return NewTreeWriter(it.events, it.store, NewMemorySnapshotStore(), engine, NewPostgresTreeLocker(it.dsn))
	}
	res, err := writer(it.engine(t)).AddRoot(ctx, AddRootRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: root, SponsorID: root,
		TreeType: treeTypeMatrix, MatrixWidth: &width, MatrixSpillover: &spillover, EnrolledAt: writeTime})
	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	for i, p := range []struct{ user, parent string }{{a, root}, {b, a}, {c, a}} {
		res, err := writer(it.engine(t)).Place(ctx, PlaceRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: p.user, ParentID: p.parent,
			SponsorID: p.parent, Position: intPtr(i % 2), EnrolledAt: writeTime.Add(time.Duration(i+1) * time.Hour)})
		require.NoError(t, err)
		require.NoError(t, res.ProjectionErr)
	}
	res, err = writer(it.engine(t)).Remove(ctx, RemoveRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: a, RemovedAt: writeTime, PruningMode: PruningHoldingTank})
	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)

	fresh := it.engine(t)
	_, err = writer(fresh).Load(ctx, LoadRequest{TreeID: tree, TreeType: treeTypeMatrix, MatrixWidth: &width, MatrixSpillover: &spillover})
	require.NoError(t, err)

	tank, err := writer(fresh).HoldingTank(ctx, tree, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{a, b, c}, tankUsers(tank))
}

// failOnceRemovalStore fails its first ProjectChange and passes every other
// call through.
type failOnceRemovalStore struct {
	TreeStore
	removals int
}

func (s *failOnceRemovalStore) ProjectChange(ctx context.Context, treeID string, r RemovalProjection,
	removalEventID string, eventVersion int64) error {
	s.removals++
	if s.removals == 1 {
		return errors.New("failOnceRemovalStore: first ProjectChange refused")
	}
	return s.TreeStore.ProjectChange(ctx, treeID, r, removalEventID, eventVersion)
}

// matrixRestoreCounter counts RestoreSnapshot calls and passes every call
// through.
type matrixRestoreCounter struct {
	TreeRebuilder
	restores int
}

func (e *matrixRestoreCounter) RestoreSnapshot(ctx context.Context, structure string, format int, treeType string, data json.RawMessage) error {
	e.restores++
	return e.TreeRebuilder.RestoreSnapshot(ctx, structure, format, treeType, data)
}

// seedRealSnapshot loads tree into a fresh worker, snapshots it, and stores the
// snapshot at version.
func seedRealSnapshot(t *testing.T, it *writerIntegration, tree string, width int, spillover string, version int64) {
	t.Helper()
	ctx := context.Background()
	engine := it.engine(t)
	_, err := NewTreeWriter(it.events, it.store, NewMemorySnapshotStore(), engine, NewPostgresTreeLocker(it.dsn)).
		Load(ctx, LoadRequest{TreeID: tree, TreeType: treeTypeMatrix, MatrixWidth: &width, MatrixSpillover: &spillover})
	require.NoError(t, err)
	taken, err := engine.TakeSnapshot(ctx, tree)
	require.NoError(t, err)
	requireStored(t, ctx, it.snapshots, Snapshot{TreeID: tree, Version: version, Format: taken.Format, TreeType: taken.TreeType, Data: taken.Data})
}

func TestTreeWriter_AMatrixRemovalWhoseProjectionFailedConvergesOnTheNextWrite(t *testing.T) {
	cases := []struct {
		mode     PruningMode
		snapshot bool
		active   int
	}{
		{PruningPromoteEarliest, false, 4},
		{PruningPromoteEarliest, true, 4},
		{PruningHoldingTank, false, 2},
		{PruningHoldingTank, true, 2},
	}
	for i, tc := range cases {
		t.Run(fmt.Sprintf("%s, snapshot %t", tc.mode, tc.snapshot), func(t *testing.T) {
			it := newWriterIntegration(t)
			ctx := context.Background()
			tree := testTreeUUID(5831 + i)
			root, a, b, c, d := testUserUUID(1), testUserUUID(2), testUserUUID(3), testUserUUID(4), testUserUUID(5)
			width, spillover := 2, "breadth_first"
			res, err := it.writer(t).AddRoot(ctx, AddRootRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: root, SponsorID: root,
				TreeType: treeTypeMatrix, MatrixWidth: &width, MatrixSpillover: &spillover, EnrolledAt: writeTime})
			require.NoError(t, err)
			require.NoError(t, res.ProjectionErr)
			for _, p := range []struct {
				user, parent string
				position     int
				after        time.Duration
			}{{a, root, 0, time.Hour}, {b, a, 0, 2 * time.Hour}, {c, a, 1, 3 * time.Hour}} {
				res, err := it.writer(t).Place(ctx, PlaceRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: p.user, ParentID: p.parent,
					SponsorID: p.parent, Position: intPtr(p.position), EnrolledAt: writeTime.Add(p.after)})
				require.NoError(t, err)
				require.NoError(t, res.ProjectionErr)
			}
			if tc.snapshot {
				seedRealSnapshot(t, it, tree, width, spillover, 4)
			}

			failing := &failOnceRemovalStore{TreeStore: it.store}
			removal, err := NewTreeWriter(it.events, failing, it.snapshots, it.engine(t), NewPostgresTreeLocker(it.dsn)).
				Remove(ctx, RemoveRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: a, RemovedAt: writeTime, PruningMode: tc.mode})
			require.NoError(t, err)
			require.ErrorContains(t, removal.ProjectionErr, "failOnceRemovalStore: first ProjectChange refused")
			version, _, err := it.store.ProjectedVersion(ctx, tree)
			require.NoError(t, err)
			require.Equal(t, int64(4), version)

			engine := &matrixRestoreCounter{TreeRebuilder: it.engine(t)}
			next, err := NewTreeWriter(it.events, it.store, it.snapshots, engine, NewPostgresTreeLocker(it.dsn)).
				Place(ctx, PlaceRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: d, ParentID: root, SponsorID: root,
					Position: intPtr(1), EnrolledAt: writeTime.Add(4 * time.Hour)})

			require.NoError(t, err)
			require.NoError(t, next.ProjectionErr)
			require.NotNil(t, next.CaughtUp)
			assert.Equal(t, removal.EventID, next.CaughtUp.EventID)
			wantRestores := 0
			if tc.snapshot {
				wantRestores = 1
			}
			assert.Equal(t, wantRestores, engine.restores, "load path")
			if tc.snapshot {
				assert.Empty(t, next.Warnings, "warnings from the next write")
				stored, found, err := it.snapshots.Get(ctx, tree)
				require.NoError(t, err)
				require.True(t, found, "a stored snapshot of %s after the next write", tree)
				assert.Equal(t, int64(4), stored.Version)
			}
			requireRowsMatchEngine(t, it.store, engine, tree)
			rows, err := it.store.GetByTree(ctx, tree)
			require.NoError(t, err)
			assert.Len(t, rows, tc.active)
			tanked := []string{}
			if tc.mode == PruningHoldingTank {
				tanked = []string{a, b, c}
			}
			assert.Equal(t, tanked, heldUsers(t, it.store, tree))
		})
	}
}

func TestTreeConsumer_SeededMatrixRemovalsKeepEveryRowOnTheEngine(t *testing.T) {
	store := newTestPostgresTreeStore(t)
	engine, err := NewEngineClient(context.Background(), findWorkerBinary(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = engine.Stop() })
	for seed := uint64(1); seed <= 100; seed++ {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			runSeededMatrixRemoval(t, store, engine, seed)
		})
	}
}

// runSeededMatrixRemoval builds one explicit-placement matrix tree through the
// consumer, removes one node that is not the root, and compares every active
// row against the engine.
func runSeededMatrixRemoval(t *testing.T, store TreeStore, engine *EngineClient, seed uint64) {
	ctx := context.Background()
	rng := rand.New(rand.NewPCG(seed, 582))
	width := 2 + rng.IntN(4)
	nodes := 2 + rng.IntN(39)
	mode := RemovalPromoteEarliest
	if rng.IntN(2) == 1 {
		mode = RemovalHoldingTank
	}
	tree := fmt.Sprintf("eeeeeeee-eeee-eeee-5820-%012d", seed)
	user := func(i int) string { return fmt.Sprintf("00000000-0000-0000-%04d-%012d", seed, i) }
	require.NoError(t, engine.CreateMatrixTree(ctx, tree, width, "breadth_first"))
	consumer := NewTreeEventConsumer(store, engine)
	version := int64(0)
	handle := func(eventType string, payload any) {
		version++
		require.NoError(t, deliver(ctx, consumer, versionedEvent(t, tree, version, eventType, payload)),
			"seed %d, event at version %d", seed, version)
	}
	spillover := "breadth_first"
	handle(EventTypeRootAdded, RootAddedPayload{TreeID: tree, UserID: user(0), SponsorID: user(0), EnrolledAt: writeTime,
		TreeType: treeTypeMatrix, MatrixWidth: &width, MatrixSpillover: &spillover})
	taken := map[int][]bool{0: make([]bool, width)}
	parentOf := map[int]int{}
	for i := 1; i < nodes; i++ {
		var open [][2]int
		for parent := range i {
			for slot, used := range taken[parent] {
				if !used {
					open = append(open, [2]int{parent, slot})
				}
			}
		}
		pick := open[rng.IntN(len(open))]
		taken[pick[0]][pick[1]] = true
		taken[i] = make([]bool, width)
		parentOf[i] = pick[0]
		position := pick[1]
		handle(EventTypeNodePlaced, NodePlacedPayload{TreeID: tree, UserID: user(i), ParentID: user(pick[0]),
			SponsorID: user(rng.IntN(i)), Position: &position, TreeType: treeTypeMatrix,
			EnrolledAt: writeTime.Add(time.Duration(rng.IntN(50)) * time.Minute)})
	}
	removed := 1 + rng.IntN(nodes-1)
	handle(EventTypeNodesChanged, plannedRemoval(t, engine, tree, matrixShapeOf(width), user(removed), mode))

	requireRowsMatchEngine(t, store, engine, tree)
	gone := 1
	if mode == RemovalHoldingTank {
		gone = 0
		for i := range nodes {
			for n := i; n != 0; n = parentOf[n] {
				if n == removed {
					gone++
					break
				}
			}
		}
	}
	rows, err := store.GetByTree(ctx, tree)
	require.NoError(t, err)
	assert.Len(t, rows, nodes-gone, "seed %d, %s removal of node %d", seed, mode, removed)
}

func TestTreeWriter_RefusesToPlaceAUserInTheHoldingTank(t *testing.T) {
	it := newWriterIntegration(t)
	ctx := context.Background()
	tree, root, a, b := testTreeUUID(5841), testUserUUID(1), testUserUUID(2), testUserUUID(3)
	width, spillover := 2, "breadth_first"
	res, err := it.writer(t).AddRoot(ctx, AddRootRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: root, SponsorID: root,
		TreeType: treeTypeMatrix, MatrixWidth: &width, MatrixSpillover: &spillover, EnrolledAt: writeTime})
	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	res, err = it.writer(t).Place(ctx, PlaceRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: a, ParentID: root, SponsorID: root,
		Position: intPtr(0), EnrolledAt: writeTime.Add(time.Hour)})
	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	res, err = it.writer(t).Remove(ctx, RemoveRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: a, RemovedAt: writeTime, PruningMode: PruningHoldingTank})
	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)

	_, err = it.writer(t).Place(ctx, PlaceRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: a, ParentID: root, SponsorID: root,
		Position: intPtr(1), EnrolledAt: writeTime.Add(2 * time.Hour)})

	requireRefusal(t, err, policyCodeUserInHoldingTank)
	stored, err := it.events.ReadStream(ctx, TreeStreamName(tree), 1, 0)
	require.NoError(t, err)
	assert.Len(t, stored, 3)

	res, err = it.writer(t).Place(ctx, PlaceRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: b, ParentID: root, SponsorID: root,
		Position: intPtr(1), EnrolledAt: writeTime.Add(3 * time.Hour)})
	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	loaded := it.engine(t)
	_, err = NewTreeWriter(it.events, it.store, NewMemorySnapshotStore(), loaded, NewPostgresTreeLocker(it.dsn)).
		Load(ctx, LoadRequest{TreeID: tree, TreeType: treeTypeMatrix, MatrixWidth: &width, MatrixSpillover: &spillover})
	require.NoError(t, err)
	taken, err := loaded.TakeSnapshot(ctx, tree)
	require.NoError(t, err)
	assert.NoError(t, it.engine(t).RestoreSnapshot(ctx, tree, taken.Format, taken.TreeType, taken.Data))
}

func TestTreeConsumer_SeededMatrixRemovalsKeepEveryRowOnTheEngineInSmallChunks(t *testing.T) {
	for _, chunk := range []int{1, 2} {
		t.Run(fmt.Sprintf("chunk %d", chunk), func(t *testing.T) {
			store := newTestPostgresTreeStore(t)
			store.removalChunk = chunk
			engine, err := NewEngineClient(context.Background(), findWorkerBinary(t))
			require.NoError(t, err)
			t.Cleanup(func() { _ = engine.Stop() })
			for seed := uint64(1); seed <= 100; seed++ {
				t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
					runSeededMatrixRemoval(t, store, engine, seed)
				})
			}
		})
	}
}

func TestPostgresTreeStore_AReversedRelocationInChunksOfOneMatchesTheEngine(t *testing.T) {
	es, store, engine, pool := newIntegrationDeps(t)
	store.removalChunk = 1
	ctx := context.Background()
	m := matrixShape{width: 2}
	tree := generateMatrixTree(t, es, engine, pool, m, 255)
	outcome := applyMatrixRemoval(t, engine, tree.id, m.width, measureUser(1), RemovalPromoteEarliest)
	slotChanges := 0
	for _, r := range outcome.relocated {
		row, err := store.GetNode(ctx, tree.id, r.UserID)
		require.NoError(t, err)
		require.NotNil(t, row, "no active row for relocated user %s", r.UserID)
		if row.ParentID == nil || *row.ParentID != r.ParentID || !assert.ObjectsAreEqual(r.Position, row.Position) {
			slotChanges++
		}
	}
	require.GreaterOrEqual(t, slotChanges, 2, "relocations that change parent or position, of %d relocated", len(outcome.relocated))
	reversed := slices.Clone(outcome.relocated)
	slices.Reverse(reversed)

	require.NoError(t, store.ProjectChange(ctx, tree.id,
		RemovalProjection{Users: outcome.removed, Responsored: outcome.responsored, Relocated: reversed},
		nextEventUUID(), tree.version+1))

	requireRowsMatchEngine(t, store, engine, tree.id)
}

func TestTreeConsumer_AUnilevelRemovalReSponsorsInChunksOfOne(t *testing.T) {
	store := newTestPostgresTreeStore(t)
	store.removalChunk = 1
	ctx := context.Background()
	engine, err := NewEngineClient(ctx, findWorkerBinary(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = engine.Stop() })
	tree, root, x := testTreeUUID(10427), testUserUUID(1), testUserUUID(2)
	require.NoError(t, engine.CreateTree(ctx, tree, treeTypeUnilevel))
	consumer := NewTreeEventConsumer(store, engine)
	version := int64(0)
	handle := func(eventType string, payload any) {
		version++
		require.NoError(t, deliver(ctx, consumer, versionedEvent(t, tree, version, eventType, payload)), "event at version %d", version)
	}
	handle(EventTypeRootAdded, RootAddedPayload{TreeID: tree, UserID: root, SponsorID: root, EnrolledAt: writeTime, TreeType: treeTypeUnilevel})
	handle(EventTypeNodePlaced, NodePlacedPayload{TreeID: tree, UserID: x, ParentID: root, SponsorID: root,
		TreeType: treeTypeUnilevel, EnrolledAt: writeTime})
	for i := range 5 {
		handle(EventTypeNodePlaced, NodePlacedPayload{TreeID: tree, UserID: testUserUUID(3 + i), ParentID: root, SponsorID: x,
			TreeType: treeTypeUnilevel, EnrolledAt: writeTime.Add(time.Duration(i+1) * time.Minute)})
	}

	handle(EventTypeNodesChanged, plannedRemoval(t, engine, tree, unilevelShape, x, RemovalAttach))

	rows, err := store.GetByTree(ctx, tree)
	require.NoError(t, err)
	require.Len(t, rows, 6, "active rows after removing %s", x)
	for _, row := range rows {
		pos, err := engine.GetPosition(ctx, tree, row.UserID)
		require.NoError(t, err, "engine position of %s", row.UserID)
		assert.True(t, assert.ObjectsAreEqual(row.ParentID, pos.ParentUserID),
			"parent of %s: engine %s, row %s", row.UserID, orNone(pos.ParentUserID), orNone(row.ParentID))
		assert.Equal(t, int(pos.Depth), row.Depth, "depth of %s", row.UserID)
		if row.ParentID == nil {
			continue
		}
		assert.True(t, assert.ObjectsAreEqual(row.SponsorID, pos.SponsorUserID),
			"sponsor of %s: engine %s, row %s", row.UserID, orNone(pos.SponsorUserID), orNone(row.SponsorID))
	}
	for i := range 5 {
		row, err := store.GetNode(ctx, tree, testUserUUID(3+i))
		require.NoError(t, err)
		require.NotNil(t, row)
		require.NotNil(t, row.SponsorID)
		assert.Equal(t, root, *row.SponsorID, "recruit %d's sponsor", i)
	}
}
