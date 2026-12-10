package networkengine

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testTreeUUID generates a deterministic UUID for tree IDs.
func testTreeUUID(n int) string {
	return fmt.Sprintf("aaaaaaaa-aaaa-aaaa-aaaa-%012d", n)
}

// testUserUUID generates a deterministic UUID for user IDs.
func testUserUUID(n int) string {
	return fmt.Sprintf("00000000-0000-0000-0000-%012d", n)
}

// testNodeUUID generates a deterministic UUID for node row IDs.
func testNodeUUID(n int) string {
	return fmt.Sprintf("bbbbbbbb-bbbb-bbbb-bbbb-%012d", n)
}

// makeUUIDNode creates a TreeNodeRow with valid UUID strings for Postgres tests.
func makeUUIDNode(nodeID, treeID, userID string, depth int, parentID, sponsorID *string, position *int) TreeNodeRow {
	return TreeNodeRow{
		ID:         nodeID,
		TreeID:     treeID,
		UserID:     userID,
		ParentID:   parentID,
		SponsorID:  sponsorID,
		Position:   position,
		Depth:      depth,
		EnrolledAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
}

func newTestPostgresTreeStore(t *testing.T) *PostgresTreeStore {
	t.Helper()
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	pool := pgContainer.NewPool(t)
	return NewPostgresTreeStore(pool)
}

func TestPostgresTreeStore_InsertAndGetNode(t *testing.T) {
	store := newTestPostgresTreeStore(t)
	ctx := context.Background()

	tree1 := testTreeUUID(1)
	userA := testUserUUID(1)
	node := makeUUIDNode(testNodeUUID(1), tree1, userA, 0, nil, nil, nil)
	require.NoError(t, insertNode(ctx, store.pool, node))

	got, err := store.GetNode(ctx, tree1, userA)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, tree1, got.TreeID)
	assert.Equal(t, userA, got.UserID)
	assert.Equal(t, 0, got.Depth)
	assert.Nil(t, got.ParentID)
	assert.False(t, got.CreatedAt.IsZero())
}

func TestPostgresTreeStore_GetNodeNotFound(t *testing.T) {
	store := newTestPostgresTreeStore(t)
	ctx := context.Background()

	got, err := store.GetNode(ctx, testTreeUUID(1), testUserUUID(99))
	require.NoError(t, err)
	assert.Nil(t, got)
}

func TestPostgresTreeStore_DuplicateActiveSlotRejected(t *testing.T) {
	store := newTestPostgresTreeStore(t)
	ctx := context.Background()

	treeID := testTreeUUID(1)
	require.NoError(t, insertNode(ctx, store.pool,
		makeUUIDNode(testNodeUUID(1), treeID, testUserUUID(1), 0, nil, ptr(testUserUUID(1)), nil)))
	require.NoError(t, insertNode(ctx, store.pool,
		makeUUIDNode(testNodeUUID(2), treeID, testUserUUID(2), 1, ptr(testUserUUID(1)), ptr(testUserUUID(1)), intPtr(0))))

	err := insertNode(ctx, store.pool,
		makeUUIDNode(testNodeUUID(3), treeID, testUserUUID(3), 1, ptr(testUserUUID(1)), ptr(testUserUUID(1)), intPtr(0)))
	assert.ErrorIs(t, err, ErrSlotConflict)

	// Soft-delete frees the slot for a live replacement (ADR-023).
	require.NoError(t, tombstoneUser(ctx, store, treeID, testUserUUID(2)))
	require.NoError(t, insertNode(ctx, store.pool,
		makeUUIDNode(testNodeUUID(4), treeID, testUserUUID(4), 1, ptr(testUserUUID(1)), ptr(testUserUUID(1)), intPtr(0))))

	// Two active rows with positions but NULL parents do not conflict:
	// the index treats NULLs as distinct. This pins the real database's
	// behavior so the MemoryTreeStore mirror has a reference to drift from.
	// Depth 1 is deliberate; see HEU-810.
	treeID2 := testTreeUUID(2)
	require.NoError(t, insertNode(ctx, store.pool,
		makeUUIDNode(testNodeUUID(5), treeID2, testUserUUID(5), 1, nil, ptr(testUserUUID(5)), intPtr(0))))
	require.NoError(t, insertNode(ctx, store.pool,
		makeUUIDNode(testNodeUUID(6), treeID2, testUserUUID(6), 1, nil, ptr(testUserUUID(6)), intPtr(0))))
}

func TestPostgresTreeStore_ConflictNamesTheAttemptedInsert(t *testing.T) {
	store := newTestPostgresTreeStore(t)
	ctx := context.Background()
	cases := []struct {
		name     string
		tree     string
		user     string
		depth    int
		parent   *string
		sponsor  *string
		position *int
		want     error
	}{
		{name: "the active user", tree: testTreeUUID(1), user: testUserUUID(2), depth: 1,
			parent: ptr(testUserUUID(1)), sponsor: ptr(testUserUUID(1)), position: intPtr(1), want: ErrActiveUserConflict},
		{name: "the slot", tree: testTreeUUID(2), user: testUserUUID(3), depth: 1,
			parent: ptr(testUserUUID(1)), sponsor: ptr(testUserUUID(1)), position: intPtr(0), want: ErrSlotConflict},
		{name: "the root", tree: testTreeUUID(3), user: testUserUUID(3), depth: 0, want: ErrRootConflict},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			base := 10 * (i + 1)
			attempted := testNodeUUID(base + 3)
			require.NoError(t, insertNode(ctx, store.pool,
				makeUUIDNode(testNodeUUID(base+1), c.tree, testUserUUID(1), 0, nil, nil, nil)))
			require.NoError(t, insertNode(ctx, store.pool,
				makeUUIDNode(testNodeUUID(base+2), c.tree, testUserUUID(2), 1, ptr(testUserUUID(1)), ptr(testUserUUID(1)), intPtr(0))))

			err := insertNode(ctx, store.pool,
				makeUUIDNode(attempted, c.tree, c.user, c.depth, c.parent, c.sponsor, c.position))

			require.ErrorIs(t, err, c.want)
			assert.EqualError(t, err, c.want.Error()+": this insert was for tree="+c.tree+
				" user="+c.user+" id="+attempted)
		})
	}
}

func TestPostgresTreeStore_SecondRootRejected(t *testing.T) {
	store := newTestPostgresTreeStore(t)
	ctx := context.Background()

	treeID := testTreeUUID(1)
	require.NoError(t, insertNode(ctx, store.pool,
		makeUUIDNode(testNodeUUID(1), treeID, testUserUUID(1), 0, nil, nil, nil)))

	err := insertNode(ctx, store.pool,
		makeUUIDNode(testNodeUUID(2), treeID, testUserUUID(2), 0, nil, nil, nil))
	require.ErrorIs(t, err, ErrRootConflict)

	rows, gerr := store.GetByTree(ctx, treeID)
	require.NoError(t, gerr)
	roots := 0
	for _, r := range rows {
		if r.Depth == 0 {
			roots++
		}
	}
	assert.Equal(t, 1, roots, "the refused insert left no row behind")

	// A removed root does not block its replacement (ADR-023).
	require.NoError(t, tombstoneUser(ctx, store, treeID, testUserUUID(1)))
	require.NoError(t, insertNode(ctx, store.pool,
		makeUUIDNode(testNodeUUID(3), treeID, testUserUUID(3), 0, nil, nil, nil)))
}

// The reason this constraint lives in the database rather than in a Go check.
// Two processes can both read an empty tree and both decide to insert a root.
func TestPostgresTreeStore_ConcurrentRootsLeaveOne(t *testing.T) {
	store := newTestPostgresTreeStore(t)
	ctx := context.Background()
	treeID := testTreeUUID(1)

	var started, done sync.WaitGroup
	started.Add(2)
	done.Add(2)
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		go func(i int) {
			defer done.Done()
			started.Done()
			started.Wait()
			errs[i] = insertNode(ctx, store.pool,
				makeUUIDNode(testNodeUUID(i+1), treeID, testUserUUID(i+1), 0, nil, nil, nil))
		}(i)
	}
	done.Wait()

	okCount := 0
	for _, err := range errs {
		if err == nil {
			okCount++
			continue
		}
		require.ErrorIs(t, err, ErrRootConflict, "the loser is refused by the root index")
	}
	assert.Equal(t, 1, okCount, "exactly one insert wins")

	// The requirement is about rows, not return values. One nil return
	// strongly implies one row and does not prove it.
	rows, gerr := store.GetByTree(ctx, treeID)
	require.NoError(t, gerr)
	roots := 0
	for _, r := range rows {
		if r.Depth == 0 {
			roots++
		}
	}
	assert.Equal(t, 1, roots, "and the tree holds exactly one active root")
}

func TestPostgresTreeStore_GetNodeSkipsATombstone(t *testing.T) {
	store := newTestPostgresTreeStore(t)
	ctx := context.Background()

	tree1 := testTreeUUID(1)
	userA := testUserUUID(1)
	node := makeUUIDNode(testNodeUUID(1), tree1, userA, 0, nil, nil, nil)
	require.NoError(t, insertNode(ctx, store.pool, node))
	require.NoError(t, tombstoneUser(ctx, store, tree1, userA))

	got, err := store.GetNode(ctx, tree1, userA)
	require.NoError(t, err)
	assert.Nil(t, got, "soft-deleted node should not be returned by GetNode")
}

func TestPostgresTreeStore_GetChildren(t *testing.T) {
	store := newTestPostgresTreeStore(t)
	ctx := context.Background()

	tree1 := testTreeUUID(1)
	rootUser := testUserUUID(1)

	root := makeUUIDNode(testNodeUUID(1), tree1, rootUser, 0, nil, nil, nil)
	child1 := makeUUIDNode(testNodeUUID(2), tree1, testUserUUID(2), 1, ptr(rootUser), ptr(rootUser), intPtr(0))
	child2 := makeUUIDNode(testNodeUUID(3), tree1, testUserUUID(3), 1, ptr(rootUser), ptr(rootUser), intPtr(1))
	child3 := makeUUIDNode(testNodeUUID(4), tree1, testUserUUID(4), 1, ptr(rootUser), ptr(rootUser), intPtr(2))

	require.NoError(t, insertNode(ctx, store.pool, root))
	require.NoError(t, insertNode(ctx, store.pool, child1))
	require.NoError(t, insertNode(ctx, store.pool, child2))
	require.NoError(t, insertNode(ctx, store.pool, child3))

	children, err := store.GetChildren(ctx, tree1, rootUser)
	require.NoError(t, err)
	assert.Len(t, children, 3)
}

func TestPostgresTreeStore_GetByTree(t *testing.T) {
	store := newTestPostgresTreeStore(t)
	ctx := context.Background()

	tree1 := testTreeUUID(1)
	tree2 := testTreeUUID(2)
	userA := testUserUUID(1)
	userB := testUserUUID(2)
	userX := testUserUUID(3)

	require.NoError(t, insertNode(ctx, store.pool, makeUUIDNode(testNodeUUID(1), tree1, userA, 0, nil, nil, nil)))
	require.NoError(t, insertNode(ctx, store.pool, makeUUIDNode(testNodeUUID(2), tree1, userB, 1, ptr(userA), ptr(userA), nil)))
	require.NoError(t, insertNode(ctx, store.pool, makeUUIDNode(testNodeUUID(3), tree2, userX, 0, nil, nil, nil)))

	got, err := store.GetByTree(ctx, tree1)
	require.NoError(t, err)
	assert.Len(t, got, 2)
}

func TestPostgresTreeStore_GetByTreeDepthOrdered(t *testing.T) {
	store := newTestPostgresTreeStore(t)
	ctx := context.Background()

	tree1 := testTreeUUID(1)
	rootUser := testUserUUID(1)
	childUser := testUserUUID(2)
	grandchildUser := testUserUUID(3)

	// Insert out of depth order.
	require.NoError(t, insertNode(ctx, store.pool, makeUUIDNode(testNodeUUID(3), tree1, grandchildUser, 2, ptr(childUser), ptr(childUser), nil)))
	require.NoError(t, insertNode(ctx, store.pool, makeUUIDNode(testNodeUUID(1), tree1, rootUser, 0, nil, nil, nil)))
	require.NoError(t, insertNode(ctx, store.pool, makeUUIDNode(testNodeUUID(2), tree1, childUser, 1, ptr(rootUser), ptr(rootUser), nil)))

	got, err := store.GetByTreeDepthOrdered(ctx, tree1)
	require.NoError(t, err)
	require.Len(t, got, 3)
	assert.Equal(t, 0, got[0].Depth)
	assert.Equal(t, 1, got[1].Depth)
	assert.Equal(t, 2, got[2].Depth)
}

func TestPostgresTreeStore_DeletedNodeExcludedFromActive(t *testing.T) {
	store := newTestPostgresTreeStore(t)
	ctx := context.Background()

	tree1 := testTreeUUID(1)
	rootUser := testUserUUID(1)
	childUser := testUserUUID(2)

	root := makeUUIDNode(testNodeUUID(1), tree1, rootUser, 0, nil, nil, nil)
	child := makeUUIDNode(testNodeUUID(2), tree1, childUser, 1, ptr(rootUser), ptr(rootUser), nil)

	require.NoError(t, insertNode(ctx, store.pool, root))
	require.NoError(t, insertNode(ctx, store.pool, child))
	require.NoError(t, tombstoneUser(ctx, store, tree1, childUser))

	byTree, err := store.GetByTree(ctx, tree1)
	require.NoError(t, err)
	assert.Len(t, byTree, 1)

	children, err := store.GetChildren(ctx, tree1, rootUser)
	require.NoError(t, err)
	assert.Len(t, children, 0)

	ordered, err := store.GetByTreeDepthOrdered(ctx, tree1)
	require.NoError(t, err)
	assert.Len(t, ordered, 1)
}

func TestPostgresTreeStore_PartialIndex(t *testing.T) {
	store := newTestPostgresTreeStore(t)
	pool := pgContainer.NewPool(t)
	ctx := context.Background()

	tree1 := testTreeUUID(1)
	userA := testUserUUID(1)

	node := makeUUIDNode(testNodeUUID(1), tree1, userA, 0, nil, nil, nil)
	require.NoError(t, insertNode(ctx, store.pool, node))
	require.NoError(t, stampRemoval(ctx, store, tree1, userA, testNodeUUID(9), 1))

	got, err := store.GetNode(ctx, tree1, userA)
	require.NoError(t, err)
	assert.Nil(t, got)

	// Verify the row still exists in the table (soft delete, not hard delete).
	var count int
	err = pool.QueryRow(ctx,
		"SELECT count(*) FROM tree_nodes WHERE tree_id = $1 AND user_id = $2",
		tree1, userA,
	).Scan(&count)
	require.NoError(t, err)
	assert.Equal(t, 1, count, "soft-deleted row should still exist in table")
}

func TestPostgresTreeStore_RemovalStampLookupReadsOnlyTheStampedRow(t *testing.T) {
	store := newTestPostgresTreeStore(t)
	ctx := context.Background()
	tree1 := testTreeUUID(1)
	stamp := "cccccccc-cccc-cccc-cccc-000000000001"

	// Enough rows that a sequential scan costs more than the index. At 50
	// rows Postgres was seen to prefer the scan with the index present.
	_, err := store.pool.Exec(ctx, `
		INSERT INTO tree_nodes (tree_id, user_id, depth, enrolled_at, placed_version, removed_at, removed_by_event_id)
		SELECT $1, gen_random_uuid(), 1, now(), 1,
		       CASE WHEN g % 2 = 0 THEN now() END,
		       CASE WHEN g % 2 = 0 THEN gen_random_uuid() END
		FROM generate_series(1, 5000) g`, tree1)
	require.NoError(t, err)
	_, err = store.pool.Exec(ctx, `
		INSERT INTO tree_nodes (tree_id, user_id, depth, enrolled_at, placed_version, removed_at, removed_by_event_id)
		VALUES ($1, gen_random_uuid(), 1, now(), 1, now(), $2)`, tree1, stamp)
	require.NoError(t, err)
	_, err = store.pool.Exec(ctx, `ANALYZE tree_nodes`)
	require.NoError(t, err)

	var raw []byte
	require.NoError(t, store.pool.QueryRow(ctx,
		`EXPLAIN (ANALYZE, FORMAT JSON) `+getNodeByRemovalEventSQL, tree1, stamp,
	).Scan(&raw))
	var plans []struct {
		Plan planNode `json:"Plan"`
	}
	require.NoError(t, json.Unmarshal(raw, &plans))
	require.Len(t, plans, 1)

	var removed float64
	var indexes []string
	var walk func(n planNode)
	walk = func(n planNode) {
		removed += n.RowsRemovedByFilter
		if n.IndexName != "" {
			indexes = append(indexes, n.IndexName)
		}
		for _, child := range n.Plans {
			walk(child)
		}
	}
	walk(plans[0].Plan)

	assert.Zero(t, removed, "rows read and discarded by a filter; plan: %s", raw)
	assert.Contains(t, indexes, "idx_tree_nodes_tree_removed_by_event", "plan: %s", raw)
}

type planNode struct {
	IndexName           string     `json:"Index Name"`
	RowsRemovedByFilter float64    `json:"Rows Removed by Filter"`
	Plans               []planNode `json:"Plans"`
}

func TestPostgresTreeStore_Suite(t *testing.T) {
	runTreeStoreSuite(t, func(t *testing.T) TreeStore {
		return newTestPostgresTreeStore(t)
	}, func(t *testing.T, s TreeStore, nodeID string) *string {
		var stamp *string
		err := s.(*PostgresTreeStore).pool.QueryRow(context.Background(),
			`SELECT removed_by_event_id::text FROM tree_nodes WHERE id = $1`, nodeID,
		).Scan(&stamp)
		require.NoError(t, err)
		return stamp
	}, func(t *testing.T, s TreeStore, nodeID string, at time.Time) {
		tag, err := s.(*PostgresTreeStore).pool.Exec(context.Background(),
			`UPDATE tree_nodes SET updated_at = $2 WHERE id = $1`, nodeID, at)
		require.NoError(t, err)
		require.EqualValues(t, 1, tag.RowsAffected(), "rows updated for id %s", nodeID)
	}, func(t *testing.T, s TreeStore, nodeID string, at time.Time) {
		tag, err := s.(*PostgresTreeStore).pool.Exec(context.Background(),
			`UPDATE tree_nodes SET removed_at = $2 WHERE id = $1`, nodeID, at)
		require.NoError(t, err)
		require.EqualValues(t, 1, tag.RowsAffected(), "rows updated for id %s", nodeID)
	}, func(t *testing.T, s TreeStore, nodeID, eventID string) {
		tag, err := s.(*PostgresTreeStore).pool.Exec(context.Background(),
			`UPDATE tree_nodes SET removed_by_event_id = $2 WHERE id = $1`, nodeID, eventID)
		require.NoError(t, err)
		require.EqualValues(t, 1, tag.RowsAffected(), "rows updated for id %s", nodeID)
	})
}

func TestPostgresTreeStore_ProjectedRowsIgnoresAProjectionBetweenItsReads(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	pool := pgContainer.NewPool(t)
	store := NewPostgresTreeStore(pool)
	other := NewPostgresTreeStore(pool)
	ctx := context.Background()
	tree, root, child := testTreeUUID(1), testUserUUID(1), testUserUUID(2)
	require.NoError(t, store.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(1), tree, root, 0, nil, ptr(root), nil), 1))
	store.afterVersionRead = func() {
		require.NoError(t, other.ProjectInsert(ctx,
			makeUUIDNode(testNodeUUID(2), tree, child, 1, ptr(root), ptr(root), nil), 2))
	}

	version, found, rows, err := store.ProjectedRows(ctx, tree)

	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, int64(1), version)
	assert.Equal(t, []string{root}, nodeUserIDs(rows))
	after, _, err := store.ProjectedVersion(ctx, tree)
	require.NoError(t, err)
	assert.Equal(t, int64(2), after, "the projection between the reads never committed")
}

// largeRemovalRows is a root, a node R in its slot 0, R's only child P, and
// 10,000 nodes under P in a width-5 tree.
func largeRemovalRows(tree string) (rows []TreeNodeRow, r, p string, under []TreeNodeRow) {
	root, r, p := testUserUUID(1), testUserUUID(2), testUserUUID(3)
	rows = []TreeNodeRow{
		makeUUIDNode(testNodeUUID(1), tree, root, 0, nil, ptr(root), nil),
		makeUUIDNode(testNodeUUID(2), tree, r, 1, ptr(root), ptr(root), intPtr(0)),
		makeUUIDNode(testNodeUUID(3), tree, p, 2, ptr(r), ptr(root), intPtr(0)),
	}
	for k := range 10_000 {
		parent, depth := p, 3
		if k >= 5 {
			parent, depth = testUserUUID(10+k/5-1), under[k/5-1].Depth+1
		}
		n := makeUUIDNode(testNodeUUID(10+k), tree, testUserUUID(10+k), depth, ptr(parent), ptr(root), intPtr(k%5))
		under = append(under, n)
	}
	return append(rows, under...), r, p, under
}

func TestPostgresTreeStore_ProjectsALargeRemovalInsideTheWriteTimeout(t *testing.T) {
	tree := testTreeUUID(5840)
	rows, r, p, under := largeRemovalRows(tree)
	root := testUserUUID(1)
	promote := RemovalProjection{Users: []string{r},
		Relocated: []Relocation{{UserID: p, ParentID: root, Position: 0, Depth: 1}}}
	tank := RemovalProjection{Users: []string{r, p}}
	for _, n := range under {
		promote.Relocated = append(promote.Relocated,
			Relocation{UserID: n.UserID, ParentID: *n.ParentID, Position: *n.Position, Depth: n.Depth - 1})
		tank.Users = append(tank.Users, n.UserID)
	}
	for _, tc := range []struct {
		name string
		r    RemovalProjection
	}{
		{"a promotion relocating 10,001 rows", promote},
		{"a holding-tank removal tombstoning 10,002 rows", tank},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newTestPostgresTreeStore(t)
			tx, err := store.pool.Begin(context.Background())
			require.NoError(t, err)
			defer func() { _ = tx.Rollback(context.Background()) }()
			for _, row := range rows {
				require.NoError(t, insertNode(context.Background(), tx, row))
			}
			require.NoError(t, tx.Commit(context.Background()))

			ctx, cancel := context.WithTimeout(context.Background(), 10*storeWriteTimeout)
			defer cancel()

			start := time.Now()
			err = store.ProjectRemoval(ctx, tree, tc.r, testNodeUUID(999_999), 2)
			elapsed := time.Since(start)

			t.Logf("N2: %s projected in %s, against a %s timeout", tc.name, elapsed, storeWriteTimeout)
			require.NoError(t, err)
			assert.Less(t, elapsed, storeWriteTimeout)
		})
	}
}

// tombstoneTimes returns a row's removed_at and updated_at, read by its id.
func tombstoneTimes(t *testing.T, store *PostgresTreeStore, id string) (*time.Time, time.Time) {
	t.Helper()
	var removedAt *time.Time
	var updatedAt time.Time
	require.NoError(t, store.pool.QueryRow(context.Background(),
		`SELECT removed_at, updated_at FROM tree_nodes WHERE id = $1`, id).Scan(&removedAt, &updatedAt))
	return removedAt, updatedAt
}

func TestPostgresTreeStore_ARemovalThatWaitedOnTheLockStampsAfterIt(t *testing.T) {
	store := newTestPostgresTreeStore(t)
	ctx := context.Background()
	tree, root, u := testTreeUUID(1), testUserUUID(1), testUserUUID(2)
	r1, r2 := testNodeUUID(2), testNodeUUID(3)
	require.NoError(t, store.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(1), tree, root, 0, nil, ptr(root), nil), 1))
	require.NoError(t, store.ProjectInsert(ctx, makeUUIDNode(r1, tree, u, 1, ptr(root), ptr(root), nil), 2))

	holder, err := store.pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	_, err = holder.Exec(ctx, `SELECT 1 FROM tree_projections WHERE tree_id = $1 FOR UPDATE`, tree)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() {
		done <- store.ProjectRemoval(ctx, tree, RemovalProjection{Users: []string{u}}, testNodeUUID(9), 3)
	}()
	waitForLockWaiters(t, store.pool, 1)
	_, err = holder.Exec(ctx,
		`UPDATE tree_nodes SET removed_at = clock_timestamp(), updated_at = clock_timestamp() WHERE id = $1`, r1)
	require.NoError(t, err)
	require.NoError(t, insertNode(ctx, holder, makeUUIDNode(r2, tree, u, 1, ptr(root), ptr(root), nil)))
	require.NoError(t, holder.Commit(ctx))
	require.NoError(t, receive(t, done, 10*time.Second))

	r1Removed, _ := tombstoneTimes(t, store, r1)
	r2Removed, r2Updated := tombstoneTimes(t, store, r2)
	require.NotNil(t, r1Removed)
	require.NotNil(t, r2Removed)
	assert.False(t, r2Removed.Before(*r1Removed),
		"R2 removed at %s, before R1's %s; R1 committed after a lock waiter was seen", r2Removed, r1Removed)
	assert.True(t, r2Removed.Equal(r2Updated), "R2 removed_at %s, updated_at %s", r2Removed, r2Updated)
	newest, err := store.GetNodeIncludingRemoved(ctx, tree, u)
	require.NoError(t, err)
	require.NotNil(t, newest)
	assert.Equal(t, r2, newest.ID)
}

func TestPostgresTreeStore_ARemovalOfSeveralUsersStampsThemAllAlike(t *testing.T) {
	store := newTestPostgresTreeStore(t)
	ctx := context.Background()
	tree, root, a, b := testTreeUUID(1), testUserUUID(1), testUserUUID(2), testUserUUID(3)
	require.NoError(t, store.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(1), tree, root, 0, nil, ptr(root), nil), 1))
	require.NoError(t, store.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(2), tree, a, 1, ptr(root), ptr(root), nil), 2))
	require.NoError(t, store.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(3), tree, b, 1, ptr(root), ptr(root), nil), 3))

	require.NoError(t, store.ProjectRemoval(ctx, tree, RemovalProjection{Users: []string{a, b}}, testNodeUUID(9), 4))

	aRemoved, aUpdated := tombstoneTimes(t, store, testNodeUUID(2))
	bRemoved, bUpdated := tombstoneTimes(t, store, testNodeUUID(3))
	require.NotNil(t, aRemoved)
	require.NotNil(t, bRemoved)
	assert.True(t, aRemoved.Equal(*bRemoved), "A removed at %s, B at %s", aRemoved, bRemoved)
	assert.True(t, aRemoved.Equal(aUpdated), "A removed_at %s, updated_at %s", aRemoved, aUpdated)
	assert.True(t, bRemoved.Equal(bUpdated), "B removed_at %s, updated_at %s", bRemoved, bUpdated)
}

func TestPostgresTreeStore_ARejectionThatWaitedOnTheLockStampsAfterIt(t *testing.T) {
	store := newTestPostgresTreeStore(t)
	ctx := context.Background()
	tree, root, u := testTreeUUID(1), testUserUUID(1), testUserUUID(2)
	r1, r2 := testNodeUUID(2), testNodeUUID(3)
	require.NoError(t, store.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(1), tree, root, 0, nil, ptr(root), nil), 1))
	require.NoError(t, store.ProjectInsert(ctx, makeUUIDNode(r1, tree, u, 1, ptr(root), ptr(root), nil), 2))

	holder, err := store.pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	_, err = holder.Exec(ctx, `SELECT 1 FROM tree_projections WHERE tree_id = $1 FOR UPDATE`, tree)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() {
		done <- store.ProjectRejection(ctx, tree, r2, testNodeUUID(90), 3)
	}()
	waitForLockWaiters(t, store.pool, 1)
	_, err = holder.Exec(ctx,
		`UPDATE tree_nodes SET removed_at = clock_timestamp(), updated_at = clock_timestamp() WHERE id = $1`, r1)
	require.NoError(t, err)
	require.NoError(t, insertNode(ctx, holder, makeUUIDNode(r2, tree, u, 1, ptr(root), ptr(root), nil)))
	require.NoError(t, holder.Commit(ctx))
	require.NoError(t, receive(t, done, 10*time.Second))

	r1Removed, _ := tombstoneTimes(t, store, r1)
	r2Removed, r2Updated := tombstoneTimes(t, store, r2)
	require.NotNil(t, r1Removed)
	require.NotNil(t, r2Removed, "R2's removed_at is NULL after the rejection")
	assert.False(t, r2Removed.Before(*r1Removed),
		"R2 removed at %s, before R1's %s; R1 committed after a lock waiter was seen", r2Removed, r1Removed)
	assert.True(t, r2Removed.Equal(r2Updated), "R2 removed_at %s, updated_at %s", r2Removed, r2Updated)
}

func TestPostgresTreeStore_ARootUndoThatWaitedOnTheLockStampsAfterIt(t *testing.T) {
	store := newTestPostgresTreeStore(t)
	ctx := context.Background()
	tree, root := testTreeUUID(1), testUserUUID(1)
	require.NoError(t, store.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(1), tree, root, 0, nil, ptr(root), nil), 1))

	holder, err := store.pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	_, err = holder.Exec(ctx, `SELECT 1 FROM tree_projections WHERE tree_id = $1 FOR UPDATE`, tree)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() {
		done <- store.UndoRootProjection(ctx, tree, root, 1)
	}()
	waitForLockWaiters(t, store.pool, 1)
	var held time.Time
	require.NoError(t, holder.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&held))
	require.NoError(t, holder.Commit(ctx))
	require.NoError(t, receive(t, done, 10*time.Second))

	removed, updated := tombstoneTimes(t, store, testNodeUUID(1))
	require.NotNil(t, removed, "the root's removed_at is NULL after the undo")
	assert.False(t, removed.Before(held), "the root removed at %s, before %s, read after a lock waiter was seen", removed, held)
	assert.True(t, removed.Equal(updated), "the root removed_at %s, updated_at %s", removed, updated)
}

// chunkFailureCases names where a bad entry sits and the range a chunk error must report for it.
var chunkFailureCases = []struct {
	name  string
	bad   int
	where string
}{
	{"a middle chunk", 2, "rows 3-4 of 5"},
	{"a short last chunk", 4, "rows 5-5 of 5"},
}

func TestPostgresTreeStore_ATombstoneChunkErrorNamesItsRows(t *testing.T) {
	for _, tc := range chunkFailureCases {
		t.Run(tc.name, func(t *testing.T) {
			store := newTestPostgresTreeStore(t)
			store.removalChunk = 2
			ctx := context.Background()
			tree, root := testTreeUUID(10421), testUserUUID(1)
			require.NoError(t, store.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(1), tree, root, 0, nil, ptr(root), nil), 1))
			var active, users []string
			for i := range 4 {
				u := testUserUUID(2 + i)
				active = append(active, u)
				require.NoError(t, store.ProjectInsert(ctx,
					makeUUIDNode(testNodeUUID(2+i), tree, u, 1, ptr(root), ptr(root), intPtr(i)), int64(2+i)))
			}
			users = append(users, active[:tc.bad]...)
			users = append(users, notAUUID)
			users = append(users, active[tc.bad:]...)
			before := readProjectionState(t, store, tree, active...)

			err := store.ProjectRemoval(ctx, tree, RemovalProjection{Users: users}, testNodeUUID(9), 6)

			require.ErrorContains(t, err, "tombstone removed users in tree "+tree+", "+tc.where+": ")
			var pgErr *pgconn.PgError
			require.ErrorAs(t, err, &pgErr, "the driver error is still reachable")
			assert.Equal(t, "22P02", pgErr.Code, "expected SQLSTATE 22P02")
			assert.Equal(t, before, readProjectionState(t, store, tree, active...))
		})
	}
}

func TestPostgresTreeStore_AReSponsorChunkErrorNamesItsRows(t *testing.T) {
	for _, tc := range chunkFailureCases {
		t.Run(tc.name, func(t *testing.T) {
			store := newTestPostgresTreeStore(t)
			store.removalChunk = 2
			ctx := context.Background()
			tree, root, child := testTreeUUID(10422), testUserUUID(1), testUserUUID(2)
			require.NoError(t, store.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(1), tree, root, 0, nil, ptr(root), nil), 1))
			require.NoError(t, store.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(2), tree, child, 1, ptr(root), ptr(root), intPtr(0)), 2))
			watched := []string{root, child}
			var moved []Responsored
			for i := range 5 {
				u := testUserUUID(3 + i)
				watched = append(watched, u)
				require.NoError(t, store.ProjectInsert(ctx,
					makeUUIDNode(testNodeUUID(3+i), tree, u, 1, ptr(root), ptr(child), intPtr(1+i)), int64(3+i)))
				sponsor := root
				if i == tc.bad {
					sponsor = notAUUID
				}
				moved = append(moved, Responsored{UserID: u, NewSponsorID: sponsor})
			}
			before := readProjectionState(t, store, tree, watched...)

			err := store.ProjectRemoval(ctx, tree, RemovalProjection{Users: []string{child}, Responsored: moved}, testNodeUUID(9), 8)

			require.ErrorContains(t, err, "re-sponsor recruits in tree "+tree+", "+tc.where+": ")
			var pgErr *pgconn.PgError
			require.ErrorAs(t, err, &pgErr)
			assert.Equal(t, "22P02", pgErr.Code, "expected SQLSTATE 22P02")
			assert.Equal(t, before, readProjectionState(t, store, tree, watched...))
		})
	}
}

func TestPostgresTreeStore_ARelocationChunkConflictNamesItsRows(t *testing.T) {
	for _, tc := range chunkFailureCases {
		t.Run(tc.name, func(t *testing.T) {
			store := newTestPostgresTreeStore(t)
			store.removalChunk = 2
			ctx := context.Background()
			tree, root, holder, leaf := testTreeUUID(10423), testUserUUID(1), testUserUUID(2), testUserUUID(3)
			require.NoError(t, store.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(1), tree, root, 0, nil, ptr(root), nil), 1))
			watched := []string{root, holder, leaf}
			var survivors []string
			var moves []Relocation
			for i := range 5 {
				u := testUserUUID(4 + i)
				survivors = append(survivors, u)
				watched = append(watched, u)
				require.NoError(t, store.ProjectInsert(ctx,
					makeUUIDNode(testNodeUUID(4+i), tree, u, 1, ptr(root), ptr(root), intPtr(i)), int64(2+i)))
				slot := i
				if i == tc.bad {
					slot = 5
				}
				moves = append(moves, Relocation{UserID: u, ParentID: root, Position: slot, Depth: 1})
			}
			require.NoError(t, store.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(2), tree, holder, 1, ptr(root), ptr(root), intPtr(5)), 7))
			require.NoError(t, store.ProjectInsert(ctx,
				makeUUIDNode(testNodeUUID(3), tree, leaf, 2, ptr(survivors[0]), ptr(survivors[0]), intPtr(0)), 8))
			before := readProjectionState(t, store, tree, watched...)

			err := store.ProjectRemoval(ctx, tree, RemovalProjection{Users: []string{leaf}, Relocated: moves}, testNodeUUID(9), 9)

			require.ErrorContains(t, err, "relocate survivors in tree "+tree+", "+tc.where+": ")
			assert.ErrorIs(t, err, ErrSlotConflict)
			var pgErr *pgconn.PgError
			require.ErrorAs(t, err, &pgErr)
			assert.Equal(t, "23505", pgErr.Code, "expected SQLSTATE 23505")
			assert.Equal(t, before, readProjectionState(t, store, tree, watched...))
		})
	}
}

func TestPostgresTreeStore_ARelocationChunkErrorNamesItsRows(t *testing.T) {
	for _, tc := range chunkFailureCases {
		t.Run(tc.name, func(t *testing.T) {
			store := newTestPostgresTreeStore(t)
			store.removalChunk = 2
			ctx := context.Background()
			tree, root, leaf := testTreeUUID(10424), testUserUUID(1), testUserUUID(3)
			require.NoError(t, store.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(1), tree, root, 0, nil, ptr(root), nil), 1))
			watched := []string{root, leaf}
			var survivors []string
			var moves []Relocation
			for i := range 5 {
				u := testUserUUID(4 + i)
				survivors = append(survivors, u)
				watched = append(watched, u)
				require.NoError(t, store.ProjectInsert(ctx,
					makeUUIDNode(testNodeUUID(4+i), tree, u, 1, ptr(root), ptr(root), intPtr(i)), int64(2+i)))
				parent := root
				if i == tc.bad {
					parent = notAUUID
				}
				moves = append(moves, Relocation{UserID: u, ParentID: parent, Position: i, Depth: 1})
			}
			require.NoError(t, store.ProjectInsert(ctx,
				makeUUIDNode(testNodeUUID(3), tree, leaf, 2, ptr(survivors[0]), ptr(survivors[0]), intPtr(0)), 7))
			before := readProjectionState(t, store, tree, watched...)

			err := store.ProjectRemoval(ctx, tree, RemovalProjection{Users: []string{leaf}, Relocated: moves}, testNodeUUID(9), 8)

			require.ErrorContains(t, err, "relocate survivors in tree "+tree+", "+tc.where+": ")
			assert.NotErrorIs(t, err, ErrSlotConflict)
			var pgErr *pgconn.PgError
			require.ErrorAs(t, err, &pgErr)
			assert.Equal(t, "22P02", pgErr.Code, "expected SQLSTATE 22P02")
			assert.Equal(t, before, readProjectionState(t, store, tree, watched...))
		})
	}
}

func TestPostgresTreeStore_DefaultsToRemovalChunksOf25000Rows(t *testing.T) {
	assert.Equal(t, 25_000, NewPostgresTreeStore(nil).chunk())
}
