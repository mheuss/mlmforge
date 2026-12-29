package testutil_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mlmforge/mlmforge/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var migrationContainer *testutil.PostgresContainer

func TestMain(m *testing.M) {
	var err error
	migrationContainer, err = testutil.StartPostgres()
	testutil.RequirePostgresInCI(err)
	code := m.Run()
	if migrationContainer != nil {
		migrationContainer.Terminate()
	}
	os.Exit(code)
}

// dirtiedBy is the test whose restore cleanup last read the shared container's record as dirty, and the version it read.
var dirtiedBy struct {
	test    string
	version uint
}

// requireCleanContainer stops the test when the shared container's migration record is dirty.
func requireCleanContainer(t *testing.T, m *migrate.Migrate) {
	t.Helper()
	version, dirty, err := m.Version()
	if errors.Is(err, migrate.ErrNilVersion) {
		return
	}
	require.NoError(t, err, "read the shared container's migration record")
	if !dirty {
		return
	}
	if dirtiedBy.test == "" {
		t.Fatalf("the shared container reads version %d, dirty. No earlier test in this run recorded leaving it dirty", version)
	}
	t.Fatalf("the shared container reads version %d, dirty. %s's restore cleanup read version %d, dirty",
		version, dirtiedBy.test, dirtiedBy.version)
}

// restoreHead returns a cleanup that migrates the shared container back to head and fails the test when it cannot.
func restoreHead(t *testing.T, m *migrate.Migrate) func() {
	return func() {
		err := m.Up()
		if err == nil || errors.Is(err, migrate.ErrNoChange) {
			return
		}
		version, dirty, readErr := m.Version()
		if readErr != nil {
			t.Errorf("restoring the shared container to head failed, and reading its migration record then failed with %v: %v", readErr, err)
			return
		}
		if dirty {
			dirtiedBy.test, dirtiedBy.version = t.Name(), version
		}
		t.Errorf("restoring the shared container to head failed, and its migration record then read version %d, dirty=%t: %v", version, dirty, err)
	}
}

func TestMigrations_QualificationHistoryTableExists(t *testing.T) {
	if migrationContainer == nil {
		t.Skip("Postgres container not available")
	}
	pool, err := pgxpool.New(context.Background(), migrationContainer.DSN)
	require.NoError(t, err)
	defer pool.Close()

	var exists bool
	err = pool.QueryRow(context.Background(),
		`SELECT EXISTS (SELECT 1 FROM information_schema.tables
                        WHERE table_name = 'qualification_history')`,
	).Scan(&exists)
	require.NoError(t, err)
	assert.True(t, exists, "qualification_history table should exist after migrations")
}

func TestPostgresContainer_NewPool_TruncatesQualificationHistory(t *testing.T) {
	if migrationContainer == nil {
		t.Skip("Postgres container not available")
	}

	// Seed a row using an ad-hoc pool (we cannot use NewPool because
	// NewPool truncates).
	seedPool, err := pgxpool.New(context.Background(), migrationContainer.DSN)
	require.NoError(t, err)
	defer seedPool.Close()

	_, err = seedPool.Exec(context.Background(),
		`INSERT INTO qualification_history (period_id, user_id, rank, ordinal)
         VALUES ('2026-05', '00000000-0000-0000-0000-000000000001', 'silver', 2)`,
	)
	require.NoError(t, err)

	// NewPool should truncate.
	freshPool := migrationContainer.NewPool(t)

	var count int
	err = freshPool.QueryRow(context.Background(),
		"SELECT count(*) FROM qualification_history",
	).Scan(&count)
	require.NoError(t, err)
	assert.Equal(t, 0, count, "qualification_history must be empty after NewPool truncate")
}

// TestMigrations_SlotUniqueDownUp proves migration 000004's down file works,
// not just that it contains words: migrate down to version 3, confirm the
// index is gone, migrate back up to 4, confirm it returns. The source-URL
// construction mirrors testutil.migrateUp. The down/up pair restores the
// schema, so the shared container is left exactly as other tests expect it.
func TestMigrations_SlotUniqueDownUp(t *testing.T) {
	if migrationContainer == nil {
		t.Skip("Postgres container not available")
	}

	// Relative to this package's directory — Go sets a test's cwd to the
	// package dir. testutil.findMigrationsDir resolves the same path via
	// runtime.Caller but is unexported.
	absPath, err := filepath.Abs("../../migrations")
	require.NoError(t, err)
	// The postgres database and file source drivers are registered by
	// internal/testutil's blank imports, which this package already pulls in.
	m, err := migrate.New(fmt.Sprintf("file://%s", absPath), migrationContainer.DSN)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = m.Close() })
	requireCleanContainer(t, m)

	indexExists := func() bool {
		pool, err := pgxpool.New(context.Background(), migrationContainer.DSN)
		require.NoError(t, err)
		defer pool.Close()
		var exists bool
		require.NoError(t, pool.QueryRow(context.Background(),
			`SELECT EXISTS (SELECT 1 FROM pg_indexes
			                WHERE indexname = 'idx_tree_nodes_tree_parent_position_active')`,
		).Scan(&exists))
		return exists
	}

	require.True(t, indexExists(), "index present after full migrate up")
	// Cleanups are LIFO, so this restore runs before m.Close.
	t.Cleanup(restoreHead(t, m))
	// Pinned to versions 3 and 4, not Steps(-1): a relative step would roll
	// back whichever migration is newest and fail confusingly. This test is
	// about 000004's down file specifically.
	require.NoError(t, m.Migrate(3), "migrate down to version 3 (drops 000004)")
	require.False(t, indexExists(), "down file actually drops the index")
	require.NoError(t, m.Migrate(4), "migrate back up to version 4")
	require.True(t, indexExists(), "up file restores the index")
	// Migrate(3) rolled back every migration above 3, not just 000004, and
	// Migrate(4) restored only 000004. Head is now above 4, so the container
	// needs an explicit trip back or the tables those later migrations create
	// stay missing for every test that follows.
	require.NoError(t, m.Up(), "restore the shared container to head")
}

// TestMigrations_RootUniqueDownUp proves migration 000006's down file works,
// not just that it contains words.
func TestMigrations_RootUniqueDownUp(t *testing.T) {
	if migrationContainer == nil {
		t.Skip("Postgres container not available")
	}

	// Relative to this package's directory — Go sets a test's cwd to the
	// package dir.
	absPath, err := filepath.Abs("../../migrations")
	require.NoError(t, err)
	m, err := migrate.New(fmt.Sprintf("file://%s", absPath), migrationContainer.DSN)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = m.Close() })
	requireCleanContainer(t, m)

	indexExists := func() bool {
		pool, err := pgxpool.New(context.Background(), migrationContainer.DSN)
		require.NoError(t, err)
		defer pool.Close()
		var exists bool
		require.NoError(t, pool.QueryRow(context.Background(),
			`SELECT EXISTS (SELECT 1 FROM pg_indexes
			                WHERE indexname = 'idx_tree_nodes_tree_root_active')`,
		).Scan(&exists))
		return exists
	}

	require.True(t, indexExists(), "index present after full migrate up")
	// Cleanups are LIFO, so this restore runs before m.Close.
	t.Cleanup(restoreHead(t, m))
	// Pinned versions, not Steps(-1): a relative step would roll back
	// whichever migration is newest and fail confusingly. This test is about
	// 000006's down file specifically.
	require.NoError(t, m.Migrate(5), "migrate down to version 5 (drops 000006)")
	require.False(t, indexExists(), "down file actually drops the index")
	require.NoError(t, m.Migrate(6), "migrate back up to version 6")
	require.True(t, indexExists(), "up file restores the index")
	// Restore head. Up reports ErrNoChange when the steps above already
	// reached it, which is not a failure.
	if err := m.Up(); err != nil {
		require.ErrorIs(t, err, migrate.ErrNoChange, "restore the shared container to head")
	}
}

func TestMigrations_RemovedByEventDownUp(t *testing.T) {
	if migrationContainer == nil {
		t.Skip("Postgres container not available")
	}

	// This is relative to this package's directory. Go sets a test's cwd to
	// the package dir.
	absPath, err := filepath.Abs("../../migrations")
	require.NoError(t, err)
	m, err := migrate.New(fmt.Sprintf("file://%s", absPath), migrationContainer.DSN)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = m.Close() })
	requireCleanContainer(t, m)

	// Proves the migration files actually work, not just that they contain words.
	nullableUUIDColumnExists := func() bool {
		pool, err := pgxpool.New(context.Background(), migrationContainer.DSN)
		require.NoError(t, err)
		defer pool.Close()
		var exists bool
		require.NoError(t, pool.QueryRow(context.Background(),
			`SELECT EXISTS (SELECT 1 FROM information_schema.columns
			                WHERE table_schema = 'public'
			                  AND table_name = 'tree_nodes'
			                  AND column_name = 'removed_by_event_id'
			                  AND data_type = 'uuid'
			                  AND is_nullable = 'YES')`,
		).Scan(&exists))
		return exists
	}

	require.True(t, nullableUUIDColumnExists(), "nullable uuid column present after full migrate up")
	// Cleanups are LIFO, so this restore runs before m.Close.
	t.Cleanup(restoreHead(t, m))
	// Pinned versions, not Steps(-1): a relative step would roll back
	// whichever migration is newest and fail confusingly.
	require.NoError(t, m.Migrate(6), "migrate down to version 6 (drops 000007)")
	require.False(t, nullableUUIDColumnExists(), "down file actually drops the column")
	require.NoError(t, m.Migrate(7), "migrate back up to version 7")
	require.True(t, nullableUUIDColumnExists(), "up file restores it as a nullable uuid")
	// Restore head. Up reports ErrNoChange when the steps above already
	// reached it, which is not a failure.
	if err := m.Up(); err != nil {
		require.ErrorIs(t, err, migrate.ErrNoChange, "restore the shared container to head")
	}
}

func TestMigrations_RemovalStampIndexDownUp(t *testing.T) {
	if migrationContainer == nil {
		t.Skip("Postgres container not available")
	}

	// This is relative to this package's directory. Go sets a test's cwd to
	// the package dir.
	absPath, err := filepath.Abs("../../migrations")
	require.NoError(t, err)
	m, err := migrate.New(fmt.Sprintf("file://%s", absPath), migrationContainer.DSN)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = m.Close() })
	requireCleanContainer(t, m)

	indexExists := func() bool {
		pool, err := pgxpool.New(context.Background(), migrationContainer.DSN)
		require.NoError(t, err)
		defer pool.Close()
		var exists bool
		require.NoError(t, pool.QueryRow(context.Background(),
			`SELECT EXISTS (SELECT 1 FROM pg_indexes
			                WHERE indexname = 'idx_tree_nodes_tree_removed_by_event'
			                  AND indexdef LIKE '%WHERE (removed_by_event_id IS NOT NULL)')`,
		).Scan(&exists))
		return exists
	}

	require.True(t, indexExists(), "partial index present after full migrate up")
	// Cleanups are LIFO, so this restore runs before m.Close.
	t.Cleanup(restoreHead(t, m))
	// Pinned versions, not Steps(-1): a relative step would roll back
	// whichever migration is newest and fail confusingly.
	require.NoError(t, m.Migrate(7), "migrate down to version 7 (drops 000008)")
	require.False(t, indexExists(), "down file actually drops the index")
	require.NoError(t, m.Migrate(8), "migrate back up to version 8")
	require.True(t, indexExists(), "up file restores the index")
	// Restore head. Up reports ErrNoChange when the steps above already
	// reached it, which is not a failure.
	if err := m.Up(); err != nil {
		require.ErrorIs(t, err, migrate.ErrNoChange, "restore the shared container to head")
	}
}

// TestMigrations_SnapshotAttemptsDownUp proves migration 000011's files work.
func TestMigrations_SnapshotAttemptsDownUp(t *testing.T) {
	if migrationContainer == nil {
		t.Skip("Postgres container not available")
	}

	absPath, err := filepath.Abs("../../migrations")
	require.NoError(t, err)
	m, err := migrate.New(fmt.Sprintf("file://%s", absPath), migrationContainer.DSN)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = m.Close() })
	requireCleanContainer(t, m)

	tableExists := func() bool {
		pool, err := pgxpool.New(context.Background(), migrationContainer.DSN)
		require.NoError(t, err)
		defer pool.Close()
		var exists bool
		require.NoError(t, pool.QueryRow(context.Background(),
			`SELECT EXISTS (SELECT 1 FROM information_schema.tables
			                WHERE table_schema = 'public' AND table_name = 'tree_snapshot_attempts')`,
		).Scan(&exists))
		return exists
	}

	require.True(t, tableExists(), "table present after full migrate up")
	t.Cleanup(restoreHead(t, m))
	require.NoError(t, m.Migrate(10), "migrate down to version 10 (drops 000011)")
	require.False(t, tableExists(), "down file actually drops the table")
	require.NoError(t, m.Migrate(11), "migrate back up to version 11")
	require.True(t, tableExists(), "up file restores the table")
	if err := m.Up(); err != nil {
		require.ErrorIs(t, err, migrate.ErrNoChange, "restore the shared container to head")
	}
}

func TestPostgresContainer_NewPool_TruncatesSnapshotAttempts(t *testing.T) {
	if migrationContainer == nil {
		t.Skip("Postgres container not available")
	}
	seedPool, err := pgxpool.New(context.Background(), migrationContainer.DSN)
	require.NoError(t, err)
	defer seedPool.Close()
	_, err = seedPool.Exec(context.Background(),
		`INSERT INTO tree_snapshot_attempts (tree_id, version, stored, observed)
		 VALUES ('aaaaaaaa-aaaa-aaaa-aaaa-000000000001', 1000, false, 'seeded by the test')`)
	require.NoError(t, err)

	freshPool := migrationContainer.NewPool(t)

	var count int
	require.NoError(t, freshPool.QueryRow(context.Background(), "SELECT count(*) FROM tree_snapshot_attempts").Scan(&count))
	assert.Equal(t, 0, count, "tree_snapshot_attempts must be empty after NewPool truncate")
}

// TestMigrations_QualificationHistoryPeriodCollationDownUp checks that
// migration 000012 sets and restores period_id's collation.
func TestMigrations_QualificationHistoryPeriodCollationDownUp(t *testing.T) {
	if migrationContainer == nil {
		t.Skip("Postgres container not available")
	}

	absPath, err := filepath.Abs("../../migrations")
	require.NoError(t, err)
	m, err := migrate.New(fmt.Sprintf("file://%s", absPath), migrationContainer.DSN)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = m.Close() })
	requireCleanContainer(t, m)

	// Matched on attnum, so period_id's key position in each index does not
	// matter.
	indexCollations := func() map[string]string {
		pool, err := pgxpool.New(context.Background(), migrationContainer.DSN)
		require.NoError(t, err)
		defer pool.Close()
		rows, err := pool.Query(context.Background(),
			`SELECT i.indexrelid::regclass::text, coll.collname
			   FROM pg_index i
			   CROSS JOIN LATERAL unnest(i.indkey::int2[], i.indcollation::oid[]) AS k(attnum, colloid)
			   JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = k.attnum
			   JOIN pg_collation coll ON coll.oid = k.colloid
			  WHERE i.indrelid = 'public.qualification_history'::regclass
			    AND a.attname = 'period_id'`)
		require.NoError(t, err)
		defer rows.Close()
		got := map[string]string{}
		for rows.Next() {
			var index, collation string
			require.NoError(t, rows.Scan(&index, &collation))
			got[index] = collation
		}
		require.NoError(t, rows.Err())
		return got
	}
	collatedAs := func(collation string) map[string]string {
		return map[string]string{
			"qualification_history_pkey":            collation,
			"qualification_history_user_period_idx": collation,
		}
	}
	columnCollation := func() string {
		pool, err := pgxpool.New(context.Background(), migrationContainer.DSN)
		require.NoError(t, err)
		defer pool.Close()
		var collation string
		require.NoError(t, pool.QueryRow(context.Background(),
			`SELECT coll.collname
			   FROM pg_attribute a
			   JOIN pg_collation coll ON coll.oid = a.attcollation
			  WHERE a.attrelid = 'public.qualification_history'::regclass
			    AND a.attname = 'period_id'`,
		).Scan(&collation))
		return collation
	}

	assert.Equal(t, collatedAs("C"), indexCollations(), "index collations at head")
	require.Equal(t, "C", columnCollation(), "period_id collation at head")
	t.Cleanup(restoreHead(t, m))
	require.NoError(t, m.Migrate(11), "migrate down to version 11 (drops 000012)")
	assert.Equal(t, collatedAs("default"), indexCollations(), "index collations after migrating down to 11")
	require.Equal(t, "default", columnCollation(), "period_id collation after migrating down to 11")
	require.NoError(t, m.Migrate(12), "migrate back up to version 12")
	assert.Equal(t, collatedAs("C"), indexCollations(), "index collations after migrating up to 12")
	require.Equal(t, "C", columnCollation(), "period_id collation after migrating up to 12")
	if err := m.Up(); err != nil {
		require.ErrorIs(t, err, migrate.ErrNoChange, "restore the shared container to head")
	}
}

// TestMigrations_HoldingTankDownUp checks that the tank table is created going up and dropped going down.
func TestMigrations_HoldingTankDownUp(t *testing.T) {
	m := migrateShared(t)
	tableExists := func() bool {
		return sharedRowExists(t, `SELECT 1 FROM information_schema.tables
			WHERE table_schema = 'public' AND table_name = 'holding_tank'`)
	}

	require.True(t, tableExists(), "table present at head")
	require.NoError(t, m.Migrate(12), "migrate down to version 12 (drops 000013)")
	require.False(t, tableExists(), "table present after migrating down to 12")
	require.NoError(t, m.Migrate(13), "migrate back up to version 13")
	require.True(t, tableExists(), "table absent after migrating up to 13")
}

func TestMigrations_EventDeliveryDownUp(t *testing.T) {
	m := migrateShared(t)
	tables := func() []bool {
		var present []bool
		for _, name := range []string{"event_subscriptions", "event_deliveries_parked"} {
			present = append(present, sharedRowExists(t, `SELECT 1 FROM information_schema.tables
				WHERE table_schema = 'public' AND table_name = $1`, name))
		}
		return present
	}

	require.Equal(t, []bool{true, true}, tables(), "tables present at head")
	require.NoError(t, m.Migrate(15), "migrate down to version 15 (drops 000016)")
	require.Equal(t, []bool{false, false}, tables(), "tables present after migrating down to 15")
	require.NoError(t, m.Migrate(16), "migrate back up to version 16")
	require.Equal(t, []bool{true, true}, tables(), "tables present after migrating up to 16")
}

func TestMigrations_ParkedEventsIndexCoversOnlyUnresolvedRows(t *testing.T) {
	if migrationContainer == nil {
		t.Skip("Postgres container not available")
	}
	assert.True(t, sharedRowExists(t, `SELECT 1 FROM pg_indexes WHERE indexname = 'idx_event_deliveries_parked_open'
		AND indexdef LIKE '%(subscriber) WHERE (state <> ''resolved''::text)'`))
}

func TestPostgresContainer_NewPool_TruncatesEventDelivery(t *testing.T) {
	if migrationContainer == nil {
		t.Skip("Postgres container not available")
	}
	seedPool, err := pgxpool.New(context.Background(), migrationContainer.DSN)
	require.NoError(t, err)
	defer seedPool.Close()
	_, err = seedPool.Exec(context.Background(), `INSERT INTO event_subscriptions (subscriber, position) VALUES ('seeded-by-the-test', 1)`)
	require.NoError(t, err)
	_, err = seedPool.Exec(context.Background(), `INSERT INTO event_deliveries_parked
		(subscriber, event_id, ordering_key, position, state, last_error)
		VALUES ('seeded-by-the-test', gen_random_uuid(), 'a', 1, 'failed', 'boom')`)
	require.NoError(t, err)

	freshPool := migrationContainer.NewPool(t)

	for _, table := range []string{"event_subscriptions", "event_deliveries_parked"} {
		var count int
		require.NoError(t, freshPool.QueryRow(context.Background(), "SELECT count(*) FROM "+table).Scan(&count))
		assert.Equal(t, 0, count, "%s rows after NewPool", table)
	}
}

func TestMigrations_CasesDownUp(t *testing.T) {
	m := migrateShared(t)
	tables := func() []bool {
		var present []bool
		for _, name := range []string{"cases", "case_entries", "case_events"} {
			present = append(present, sharedRowExists(t, `SELECT 1 FROM information_schema.tables
				WHERE table_schema = 'public' AND table_name = $1`, name))
		}
		return present
	}

	require.Equal(t, []bool{true, true, true}, tables(), "tables present at head")
	require.NoError(t, m.Migrate(16), "migrate down to version 16 (drops 000017)")
	require.Equal(t, []bool{false, false, false}, tables(), "tables present after migrating down to 16")
	require.NoError(t, m.Migrate(17), "migrate back up to version 17")
	require.Equal(t, []bool{true, true, true}, tables(), "tables present after migrating up to 17")
}

func TestPostgresContainer_NewPool_TruncatesCases(t *testing.T) {
	if migrationContainer == nil {
		t.Skip("Postgres container not available")
	}
	seedPool, err := pgxpool.New(context.Background(), migrationContainer.DSN)
	require.NoError(t, err)
	defer seedPool.Close()
	_, err = seedPool.Exec(context.Background(), `WITH opened AS (
			INSERT INTO cases (kind, tree_id, user_id, enrolled_at, opened_at, opened_by_event_id, opened_position)
			VALUES ('tank', gen_random_uuid(), gen_random_uuid(), now(), now(), gen_random_uuid(), 1)
			RETURNING id, user_id, opened_by_event_id)
		INSERT INTO case_entries (case_id, user_id, kind, event_id, happened_at)
		SELECT id, user_id, 'tanked', opened_by_event_id, now() FROM opened`)
	require.NoError(t, err)
	_, err = seedPool.Exec(context.Background(), `INSERT INTO case_events (event_id, undone) VALUES (gen_random_uuid(), true)`)
	require.NoError(t, err)

	freshPool := migrationContainer.NewPool(t)

	for _, table := range []string{"cases", "case_entries", "case_events"} {
		var count int
		require.NoError(t, freshPool.QueryRow(context.Background(), "SELECT count(*) FROM "+table).Scan(&count))
		assert.Equal(t, 0, count, "%s rows after NewPool", table)
	}
}

// TestMigrations_TreeNodesVersionsDownUp checks that the version columns are added going up and dropped going down.
func TestMigrations_TreeNodesVersionsDownUp(t *testing.T) {
	m := migrateShared(t)
	columnExists := func(name, nullable string) bool {
		return sharedRowExists(t, `SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'tree_nodes' AND column_name = $1 AND is_nullable = $2`,
			name, nullable)
	}
	all := func() []bool {
		return []bool{columnExists("placed_version", "NO"), columnExists("removed_version", "YES"),
			columnExists("rejected_by_event_id", "YES")}
	}

	require.Equal(t, []bool{true, true, true}, all(), "columns present at head")
	require.NoError(t, m.Migrate(13), "migrate down to version 13 (drops 000014)")
	require.Equal(t, []bool{false, false, false}, all(), "columns present after migrating down to 13")
	require.NoError(t, m.Migrate(14), "migrate back up to version 14")
	require.Equal(t, []bool{true, true, true}, all(), "columns present after migrating up to 14")
}

func TestMigrations_TreeNodesVersionsFailsOnATableThatHoldsRows(t *testing.T) {
	m := migrateShared(t)
	require.NoError(t, m.Migrate(13), "migrate down to version 13 (drops 000014)")
	pool, err := pgxpool.New(context.Background(), migrationContainer.DSN)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	_, err = pool.Exec(context.Background(), `INSERT INTO tree_nodes (tree_id, user_id, depth, enrolled_at)
		VALUES (gen_random_uuid(), gen_random_uuid(), 0, now())`)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := pool.Exec(context.Background(), `DELETE FROM tree_nodes`)
		assert.NoError(t, err, "delete the row this test inserted")
		_, dirty, err := m.Version()
		if assert.NoError(t, err, "read the migration record") && dirty {
			assert.NoError(t, m.Force(13), "set the migration record to 13, clean")
		}
	})

	err = m.Migrate(14)

	require.ErrorContains(t, err, `column "placed_version" of relation "tree_nodes" contains null values`)
}

// migrateShared returns a migrator for the shared container, restored to head when the test ends.
func migrateShared(t *testing.T) *migrate.Migrate {
	t.Helper()
	if migrationContainer == nil {
		t.Skip("Postgres container not available")
	}
	absPath, err := filepath.Abs("../../migrations")
	require.NoError(t, err)
	m, err := migrate.New(fmt.Sprintf("file://%s", absPath), migrationContainer.DSN)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = m.Close() })
	requireCleanContainer(t, m)
	t.Cleanup(restoreHead(t, m))
	return m
}

// sharedRowExists reports whether query returns a row in the shared container.
func sharedRowExists(t *testing.T, query string, args ...any) bool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), migrationContainer.DSN)
	require.NoError(t, err)
	defer pool.Close()
	var exists bool
	require.NoError(t, pool.QueryRow(context.Background(), "SELECT EXISTS ("+query+")", args...).Scan(&exists))
	return exists
}

// TestMigrations_TreeSnapshotsFormatDownUp checks that the format column is added going up and dropped going down.
func TestMigrations_TreeSnapshotsFormatDownUp(t *testing.T) {
	m := migrateShared(t)
	columnExists := func() bool {
		return sharedRowExists(t, `SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'tree_snapshots' AND column_name = 'format'
			  AND is_nullable = 'NO' AND column_default IS NULL`)
	}

	require.True(t, columnExists(), "column present at head")
	require.NoError(t, m.Migrate(14), "migrate down to version 14 (drops 000015)")
	require.False(t, columnExists(), "column present after migrating down to 14")
	require.NoError(t, m.Migrate(15), "migrate back up to version 15")
	require.True(t, columnExists(), "column absent after migrating up to 15")
}

func TestMigrations_StructureLinksDownUp(t *testing.T) {
	m := migrateShared(t)
	tableExists := func() bool {
		return sharedRowExists(t, `SELECT 1 FROM information_schema.tables
			WHERE table_schema = 'public' AND table_name = 'structure_links'`)
	}

	require.True(t, tableExists(), "table absent at head")
	require.NoError(t, m.Migrate(17), "migrate down to version 17 (drops 000018)")
	require.False(t, tableExists(), "table present after migrating down to 17")
	require.NoError(t, m.Migrate(18), "migrate back up to version 18")
	require.True(t, tableExists(), "table absent after migrating up to 18")
}

func TestPostgresContainer_NewPool_TruncatesStructureLinks(t *testing.T) {
	if migrationContainer == nil {
		t.Skip("Postgres container not available")
	}
	seedPool, err := pgxpool.New(context.Background(), migrationContainer.DSN)
	require.NoError(t, err)
	defer seedPool.Close()
	_, err = seedPool.Exec(context.Background(), `INSERT INTO structure_links
		(id, plan_structure_id, saved_structure_id, saved_kind, metadata, reason, linked_at)
		VALUES (gen_random_uuid(), gen_random_uuid(), gen_random_uuid(), 'board', '{}', 'seeded by the test', now())`)
	require.NoError(t, err)

	freshPool := migrationContainer.NewPool(t)

	var count int
	require.NoError(t, freshPool.QueryRow(context.Background(), "SELECT count(*) FROM structure_links").Scan(&count))
	assert.Equal(t, 0, count, "structure_links rows after NewPool")
}

func TestMigrations_RunStructuresDownUp(t *testing.T) {
	m := migrateShared(t)
	present := func() []bool {
		table := func(name string) bool {
			return sharedRowExists(t, `SELECT 1 FROM information_schema.tables
				WHERE table_schema = 'public' AND table_name = $1`, name)
		}
		return []bool{table("commission_run_structures"), table("rank_evaluation_structures"),
			sharedRowExists(t, `SELECT 1 FROM information_schema.columns
				WHERE table_schema = 'public' AND table_name = 'commission_runs' AND column_name = 'run_number'`),
			sharedRowExists(t, `SELECT 1 FROM pg_indexes WHERE indexname = 'commission_results_run_structure_idx'
				AND indexdef LIKE '%(run_id, plan_structure_id)'`)}
	}

	require.Equal(t, []bool{true, true, true, true}, present(), "at head")
	require.NoError(t, m.Migrate(18), "migrate down to version 18 (drops 000019)")
	require.Equal(t, []bool{false, false, false, false}, present(), "after migrating down to 18")
	assert.True(t, sharedRowExists(t, `SELECT 1 FROM pg_indexes WHERE indexname = 'commission_results_run_structure_idx'
		AND indexdef LIKE '%(run_id, structure)'`), "the index on the name is back after migrating down to 18")
	assert.True(t, sharedRowExists(t, `SELECT 1 FROM pg_constraint WHERE conname = 'commission_results_run_id_fkey'`),
		"the foreign key on the run is back after migrating down to 18")
	require.NoError(t, m.Migrate(19), "migrate back up to version 19")
	require.Equal(t, []bool{true, true, true, true}, present(), "after migrating up to 19")
}

func TestMigrations_RunStructuresFailsOnATableThatHoldsResults(t *testing.T) {
	m := migrateShared(t)
	require.NoError(t, m.Migrate(18), "migrate down to version 18 (drops 000019)")
	pool, err := pgxpool.New(context.Background(), migrationContainer.DSN)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	_, err = pool.Exec(context.Background(), `WITH run AS (
			INSERT INTO commission_runs (id, period_id, plan_hash, status)
			VALUES (gen_random_uuid(), 'seeded by the test', 'sha256:' || repeat('a', 64), 'running') RETURNING id)
		INSERT INTO commission_results (run_id, structure, earner_id, dollar_amount, detail)
		SELECT id, 'Team', gen_random_uuid(), 1, '{}' FROM run`)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := pool.Exec(context.Background(), `TRUNCATE commission_runs CASCADE`)
		assert.NoError(t, err, "delete the rows this test inserted")
		_, dirty, err := m.Version()
		if assert.NoError(t, err, "read the migration record") && dirty {
			assert.NoError(t, m.Force(18), "set the migration record to 18, clean")
		}
	})

	err = m.Migrate(19)

	require.ErrorContains(t, err, `column "plan_structure_id" of relation "commission_results" contains null values`)
	assert.False(t, sharedRowExists(t, `SELECT 1 FROM information_schema.tables
		WHERE table_schema = 'public' AND table_name = 'commission_run_structures'`), "the new table is not there")
	assert.False(t, sharedRowExists(t, `SELECT 1 FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = 'commission_runs' AND column_name = 'run_number'`), "the new column is not there")
	assert.True(t, sharedRowExists(t, `SELECT 1 FROM pg_constraint WHERE conname = 'commission_results_run_id_fkey'`),
		"the foreign key on the run is still there")
	assert.True(t, sharedRowExists(t, `SELECT 1 FROM pg_indexes WHERE indexname = 'commission_results_run_structure_idx'
		AND indexdef LIKE '%(run_id, structure)'`), "the index on the name is still there")
	assert.True(t, sharedRowExists(t, `SELECT 1 FROM commission_results WHERE structure = 'Team'`), "the result is still there")
}

func TestPostgresContainer_NewPool_TruncatesRunStructures(t *testing.T) {
	if migrationContainer == nil {
		t.Skip("Postgres container not available")
	}
	seedPool, err := pgxpool.New(context.Background(), migrationContainer.DSN)
	require.NoError(t, err)
	defer seedPool.Close()
	_, err = seedPool.Exec(context.Background(), `WITH run AS (
			INSERT INTO commission_runs (id, period_id, plan_hash, status)
			VALUES (gen_random_uuid(), 'seeded by the test', 'sha256:' || repeat('a', 64), 'running') RETURNING id)
		INSERT INTO commission_run_structures (run_id, plan_structure_id, name, saved_structure_id, saved_kind)
		SELECT id, gen_random_uuid(), 'Team', gen_random_uuid(), 'board' FROM run`)
	require.NoError(t, err)
	_, err = seedPool.Exec(context.Background(), `INSERT INTO rank_evaluation_structures
		VALUES ('seeded by the test', gen_random_uuid(), gen_random_uuid(), true)`)
	require.NoError(t, err)

	freshPool := migrationContainer.NewPool(t)

	for _, table := range []string{"commission_run_structures", "rank_evaluation_structures"} {
		var count int
		require.NoError(t, freshPool.QueryRow(context.Background(), "SELECT count(*) FROM "+table).Scan(&count))
		assert.Equal(t, 0, count, "%s rows after NewPool", table)
	}
}

func TestMigrations_StreamlinesDownUp(t *testing.T) {
	m := migrateShared(t)
	tables := func() int {
		pool, err := pgxpool.New(context.Background(), migrationContainer.DSN)
		require.NoError(t, err)
		defer pool.Close()
		var count int
		require.NoError(t, pool.QueryRow(context.Background(), `SELECT count(*) FROM information_schema.tables
			WHERE table_schema = 'public' AND table_name = ANY($1)`, streamlineTables).Scan(&count))
		return count
	}
	takesStreamlineSnapshots := func() bool {
		return sharedRowExists(t, `SELECT 1 FROM pg_constraint WHERE conname = 'tree_snapshots_tree_type_check'
			AND pg_get_constraintdef(oid) LIKE '%streamline%'`)
	}

	require.Equal(t, len(streamlineTables), tables(), "streamline tables at head")
	require.True(t, takesStreamlineSnapshots(), "whether the snapshot type check names streamline at head")
	require.NoError(t, m.Migrate(19), "migrate down to version 19")
	require.Zero(t, tables(), "streamline tables after migrating down to 19")
	require.False(t, takesStreamlineSnapshots(), "whether the snapshot type check names streamline after migrating down to 19")
	require.NoError(t, m.Migrate(20), "migrate back up to version 20")
	require.Equal(t, len(streamlineTables), tables(), "streamline tables after migrating up to 20")
	require.True(t, takesStreamlineSnapshots(), "whether the snapshot type check names streamline after migrating up to 20")
}

// TestMigrations_StreamlinesDownRemovesStreamlineSnapshots checks that the down
// migration removes a streamline's snapshot and attempt, and keeps a tree's.
func TestMigrations_StreamlinesDownRemovesStreamlineSnapshots(t *testing.T) {
	m := migrateShared(t)
	pool, err := pgxpool.New(context.Background(), migrationContainer.DSN)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	_, err = pool.Exec(context.Background(), `INSERT INTO tree_snapshots (tree_id, version, tree_type, data, format)
		VALUES (gen_random_uuid(), 1, 'streamline', '\x00', 1), (gen_random_uuid(), 1, 'unilevel', '\x00', 1)`)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := pool.Exec(context.Background(), "TRUNCATE tree_snapshots, tree_snapshot_attempts")
		assert.NoError(t, err, "clear the snapshots and attempts this test inserted")
	})
	_, err = pool.Exec(context.Background(), `WITH saved AS (
			INSERT INTO streamlines VALUES (gen_random_uuid(), 'round_robin', true, 'no_effect', 1, 1, now()) RETURNING structure_id)
		INSERT INTO tree_snapshot_attempts (tree_id, version, stored, observed)
		SELECT structure_id, 1, false, 'a streamline' FROM saved UNION ALL SELECT gen_random_uuid(), 1, false, 'a tree'`)
	require.NoError(t, err)

	require.NoError(t, m.Migrate(19), "migrate down to version 19")

	require.False(t, sharedRowExists(t, "SELECT 1 FROM tree_snapshots WHERE tree_type = 'streamline'"), "a streamline snapshot after migrating down")
	require.True(t, sharedRowExists(t, "SELECT 1 FROM tree_snapshots WHERE tree_type = 'unilevel'"), "the unilevel snapshot after migrating down")
	require.False(t, sharedRowExists(t, "SELECT 1 FROM tree_snapshot_attempts WHERE observed = 'a streamline'"), "a streamline's attempt after migrating down")
	require.True(t, sharedRowExists(t, "SELECT 1 FROM tree_snapshot_attempts WHERE observed = 'a tree'"), "the tree's attempt after migrating down")
}

func TestMigrations_StreamlineTablesCheckTheirNumbers(t *testing.T) {
	if migrationContainer == nil {
		t.Skip("Postgres container not available")
	}
	ctx := context.Background()
	pool := migrationContainer.NewPool(t)
	const (
		stream = `INSERT INTO streamline_streams (structure_id, stream_id, frozen, created_at, opened_version, closed_version)
			VALUES (gen_random_uuid(), %d, false, now(), %d, %d)`
		seat = `INSERT INTO streamline_seats (structure_id, stream_id, seated_version, seated_step, user_id, enrolled_at, left_version)
			VALUES (gen_random_uuid(), %d, %d, %d, gen_random_uuid(), now(), %d)`
		member = `INSERT INTO streamline_members (structure_id, user_id, joined_version, joined_at, left_version)
			VALUES (gen_random_uuid(), gen_random_uuid(), %d, now(), %d)`
	)

	for constraint, insert := range map[string]string{
		"streamline_streams_stream_id_positive":      fmt.Sprintf(stream, 0, 2, 2),
		"streamline_streams_opened_version_positive": fmt.Sprintf(stream, 1, 0, 2),
		"streamline_streams_closed_after_opened":     fmt.Sprintf(stream, 1, 3, 2),
		"streamline_seats_stream_id_positive":        fmt.Sprintf(seat, 0, 2, 0, 2),
		"streamline_seats_seated_version_positive":   fmt.Sprintf(seat, 1, 0, 0, 2),
		"streamline_seats_seated_step_not_negative":  fmt.Sprintf(seat, 1, 2, -1, 2),
		"streamline_seats_left_after_seated":         fmt.Sprintf(seat, 1, 3, 0, 2),
		"streamline_members_joined_version_positive": fmt.Sprintf(member, 0, 2),
		"streamline_members_left_after_joined":       fmt.Sprintf(member, 3, 2),
	} {
		_, err := pool.Exec(ctx, insert)
		assert.ErrorContains(t, err, `"`+constraint+`"`)
	}

	for name, insert := range map[string]string{
		"a stream opened and closed by one event": fmt.Sprintf(stream, 1, 1, 1),
		"a seat taken and left in one event":      fmt.Sprintf(seat, 1, 1, 0, 1),
		"a member who joined and left in one":     fmt.Sprintf(member, 1, 1),
	} {
		_, err := pool.Exec(ctx, insert)
		assert.NoError(t, err, name)
	}
}

var streamlineTables = []string{"streamlines", "streamline_streams", "streamline_seats", "streamline_members"}

func TestPostgresContainer_NewPool_TruncatesStreamlines(t *testing.T) {
	if migrationContainer == nil {
		t.Skip("Postgres container not available")
	}
	ctx := context.Background()
	seedPool, err := pgxpool.New(ctx, migrationContainer.DSN)
	require.NoError(t, err)
	defer seedPool.Close()
	for _, insert := range []string{
		`INSERT INTO streamlines VALUES (gen_random_uuid(), 'round_robin', true, 'no_effect', 1, 1, now())`,
		`INSERT INTO streamline_streams VALUES (gen_random_uuid(), 1, NULL, false, now(), 2, NULL)`,
		`INSERT INTO streamline_seats VALUES (gen_random_uuid(), 1, 2, 0, gen_random_uuid(), now(), NULL)`,
		`INSERT INTO streamline_members VALUES (gen_random_uuid(), gen_random_uuid(), 2, NULL, now(), NULL)`,
	} {
		_, err = seedPool.Exec(ctx, insert)
		require.NoError(t, err)
	}

	freshPool := migrationContainer.NewPool(t)

	for _, table := range streamlineTables {
		var count int
		require.NoError(t, freshPool.QueryRow(ctx, "SELECT count(*) FROM "+table).Scan(&count))
		assert.Equal(t, 0, count, "%s rows after NewPool", table)
	}
}

var boardTables = []string{"board_plans", "boards", "board_seats", "board_members", "board_cycles"}

func TestPostgresContainer_NewPool_TruncatesBoardPlans(t *testing.T) {
	if migrationContainer == nil {
		t.Skip("Postgres container not available")
	}
	ctx := context.Background()
	seedPool, err := pgxpool.New(ctx, migrationContainer.DSN)
	require.NoError(t, err)
	defer seedPool.Close()
	for _, table := range boardTables {
		_, err = seedPool.Exec(ctx, boardRow(table, nil))
		require.NoError(t, err, table)
	}

	freshPool := migrationContainer.NewPool(t)

	for _, table := range boardTables {
		var count int
		require.NoError(t, freshPool.QueryRow(ctx, "SELECT count(*) FROM "+table).Scan(&count))
		assert.Equal(t, 0, count, "%s rows after NewPool", table)
	}
}

// boardRow returns an INSERT of one valid row, as SQL text. changes sets columns to other SQL expressions.
func boardRow(table string, changes map[string]string) string {
	row := map[string]map[string]string{
		"board_plans": {"structure_id": "gen_random_uuid()", "width": "2", "height": "1", "re_entry_enabled": "true",
			"re_entry_position": "'bottom'", "max_cascade_depth": "10", "max_seats_per_person": "1",
			"sponsor_tree_id": "gen_random_uuid()", "next_board_seq": "1", "projected_version": "1", "created_at": "now()"},
		"boards": {"structure_id": "gen_random_uuid()", "board_id": "gen_random_uuid()", "seq": "0", "created_at": "now()",
			"last_activity_at": "now()", "opened_version": "2"},
		"board_seats": {"structure_id": "gen_random_uuid()", "board_id": "gen_random_uuid()", "seated_version": "2",
			"seated_step": "0", "seated_index": "0", "user_id": "gen_random_uuid()"},
		"board_members": {"structure_id": "gen_random_uuid()", "user_id": "gen_random_uuid()", "joined_version": "2", "joined_at": "now()"},
		"board_cycles": {"structure_id": "gen_random_uuid()", "version": "2", "cycle_index": "0", "event_id": "gen_random_uuid()",
			"board_id": "gen_random_uuid()", "user_id": "gen_random_uuid()", "outcome": "'finished'",
			"new_board_ids": "ARRAY[gen_random_uuid()]", "cycled_at": "now()"},
	}[table]
	maps.Copy(row, changes)
	columns := slices.Sorted(maps.Keys(row))
	values := make([]string, len(columns))
	for i, c := range columns {
		values[i] = row[c]
	}
	return fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", table, strings.Join(columns, ", "), strings.Join(values, ", "))
}

func TestMigrations_BoardPlansDownUp(t *testing.T) {
	m := migrateShared(t)
	requireBoards := func(want bool, when string) {
		t.Helper()
		for _, table := range boardTables {
			require.Equal(t, want, sharedRowExists(t, `SELECT 1 FROM information_schema.tables
				WHERE table_schema = 'public' AND table_name = $1`, table), "whether %s exists %s", table, when)
		}
		require.Equal(t, want, sharedRowExists(t, `SELECT 1 FROM pg_constraint WHERE conname = 'tree_snapshots_tree_type_check'
			AND pg_get_constraintdef(oid) LIKE '%board_plan%'`), "whether the snapshot type check names board_plan %s", when)
		require.True(t, sharedRowExists(t, `SELECT 1 FROM pg_constraint WHERE conname = 'tree_snapshots_tree_type_check'
			AND pg_get_constraintdef(oid) LIKE '%streamline%'`), "whether the snapshot type check names streamline %s", when)
	}

	requireBoards(true, "at head")
	require.NoError(t, m.Migrate(20), "migrate down to version 20")
	requireBoards(false, "after migrating down to 20")
	require.NoError(t, m.Migrate(21), "migrate back up to version 21")
	requireBoards(true, "after migrating up to 21")
}

// TestMigrations_BoardPlansDownRemovesBoardSnapshots checks that the down
// migration removes a board plan's snapshot and attempt, and keeps a tree's.
func TestMigrations_BoardPlansDownRemovesBoardSnapshots(t *testing.T) {
	m := migrateShared(t)
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, migrationContainer.DSN)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	t.Cleanup(func() {
		_, err := pool.Exec(ctx, "TRUNCATE tree_snapshots, tree_snapshot_attempts")
		assert.NoError(t, err, "clear the snapshots and attempts this test inserted")
	})
	_, err = pool.Exec(ctx, `INSERT INTO tree_snapshots (tree_id, version, tree_type, data, format)
		VALUES (gen_random_uuid(), 1, 'board_plan', '\x00', 1), (gen_random_uuid(), 1, 'unilevel', '\x00', 1)`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, "WITH saved AS ("+boardRow("board_plans", nil)+` RETURNING structure_id)
		INSERT INTO tree_snapshot_attempts (tree_id, version, stored, observed)
		SELECT structure_id, 1, false, 'a board plan' FROM saved UNION ALL SELECT gen_random_uuid(), 1, false, 'a tree'`)
	require.NoError(t, err)

	require.NoError(t, m.Migrate(20), "migrate down to version 20")

	require.False(t, sharedRowExists(t, "SELECT 1 FROM tree_snapshots WHERE tree_type = 'board_plan'"), "a board plan's snapshot after migrating down")
	require.True(t, sharedRowExists(t, "SELECT 1 FROM tree_snapshots WHERE tree_type = 'unilevel'"), "the unilevel snapshot after migrating down")
	require.False(t, sharedRowExists(t, "SELECT 1 FROM tree_snapshot_attempts WHERE observed = 'a board plan'"), "a board plan's attempt after migrating down")
	require.True(t, sharedRowExists(t, "SELECT 1 FROM tree_snapshot_attempts WHERE observed = 'a tree'"), "the tree's attempt after migrating down")
}

func TestMigrations_BoardPlansTablesCheckTheirValues(t *testing.T) {
	if migrationContainer == nil {
		t.Skip("Postgres container not available")
	}
	ctx := context.Background()
	pool := migrationContainer.NewPool(t)
	type columns = map[string]string
	refused := map[string]struct {
		table string
		rows  []columns
	}{
		"board_plans_width_in_range":             {"board_plans", []columns{{"width": "1"}, {"width": "6"}}},
		"board_plans_height_in_range":            {"board_plans", []columns{{"height": "0"}, {"height": "5"}}},
		"board_plans_known_re_entry_position":    {"board_plans", []columns{{"re_entry_position": "'top'"}}},
		"board_plans_max_cascade_depth_in_range": {"board_plans", []columns{{"max_cascade_depth": "0"}, {"max_cascade_depth": "1001"}}},
		"board_plans_one_seat_per_person":        {"board_plans", []columns{{"max_seats_per_person": "0"}, {"max_seats_per_person": "2"}}},
		"board_plans_next_board_seq_positive":    {"board_plans", []columns{{"next_board_seq": "0"}}},
		"board_plans_projected_version_positive": {"board_plans", []columns{{"projected_version": "0"}}},
		"boards_seq_not_negative":                {"boards", []columns{{"seq": "-1"}}},
		"boards_opened_version_positive":         {"boards", []columns{{"opened_version": "0"}}},
		"boards_closed_after_opened":             {"boards", []columns{{"closed_version": "1", "close_reason": "'cycled'"}}},
		"boards_known_close_reason":              {"boards", []columns{{"closed_version": "2", "close_reason": "'lost'"}}},
		"boards_closed_with_reason":              {"boards", []columns{{"closed_version": "2"}, {"close_reason": "'cycled'"}}},
		"board_seats_seated_version_positive":    {"board_seats", []columns{{"seated_version": "0"}}},
		"board_seats_seated_step_not_negative":   {"board_seats", []columns{{"seated_step": "-1"}}},
		"board_seats_seated_index_not_negative":  {"board_seats", []columns{{"seated_index": "-1"}}},
		"board_seats_left_after_seated":          {"board_seats", []columns{{"left_version": "1"}}},
		"board_members_joined_version_positive":  {"board_members", []columns{{"joined_version": "0"}}},
		"board_members_left_after_joined":        {"board_members", []columns{{"left_version": "1", "leave_reason": "'removed'"}}},
		"board_members_known_leave_reason":       {"board_members", []columns{{"left_version": "2", "leave_reason": "'lost'"}}},
		"board_members_left_with_reason":         {"board_members", []columns{{"left_version": "2"}, {"leave_reason": "'removed'"}}},
		"board_cycles_version_positive":          {"board_cycles", []columns{{"version": "0"}}},
		"board_cycles_cycle_index_not_negative":  {"board_cycles", []columns{{"cycle_index": "-1"}}},
		"board_cycles_known_outcome":             {"board_cycles", []columns{{"outcome": "'left'"}}},
		"board_cycles_reentered_with_board":      {"board_cycles", []columns{{"outcome": "'reentered'"}, {"re_entry_board_id": "gen_random_uuid()"}}},
		"board_cycles_has_new_boards":            {"board_cycles", []columns{{"new_board_ids": "'{}'"}}},
	}
	for constraint, tc := range refused {
		for _, row := range tc.rows {
			_, err := pool.Exec(ctx, boardRow(tc.table, row))
			assert.ErrorContains(t, err, `violates check constraint "`+constraint+`"`, "%s row with %v", tc.table, row)
		}
	}

	for table, rows := range map[string][]columns{
		"board_plans": {{}, {"width": "5", "height": "4", "max_cascade_depth": "1000", "re_entry_position": "'sponsor_board'"}, {"max_cascade_depth": "1"}},
		"boards":      {{}, {"opened_version": "1"}, {"closed_version": "2", "close_reason": "'cycled'"}, {"closed_version": "3", "close_reason": "'dissolved'"}},
		"board_seats": {{}, {"left_version": "2"}},
		"board_members": {{}, {"left_version": "2", "leave_reason": "'removed'"}, {"left_version": "2", "leave_reason": "'compressed'"},
			{"left_version": "2", "leave_reason": "'finished'"}},
		"board_cycles": {{}, {"outcome": "'reentered'", "re_entry_board_id": "gen_random_uuid()"}},
	} {
		for _, row := range rows {
			_, err := pool.Exec(ctx, boardRow(table, row))
			assert.NoError(t, err, "%s row with %v", table, row)
		}
	}

	rows, err := pool.Query(ctx, `SELECT conname::text FROM pg_constraint
		WHERE contype = 'c' AND conrelid::regclass::text = ANY($1) ORDER BY conname`, boardTables)
	require.NoError(t, err)
	checks, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	assert.ElementsMatch(t, checks, slices.Collect(maps.Keys(refused)), "the CHECK constraints of the board tables, and those this test covers")
}

func TestMigrations_BoardPlansKeepOneOpenRow(t *testing.T) {
	if migrationContainer == nil {
		t.Skip("Postgres container not available")
	}
	ctx := context.Background()
	pool := migrationContainer.NewPool(t)
	insert := func(table string, changes map[string]string) error {
		row := map[string]string{"structure_id": "'11111111-1111-4111-8111-111111111111'"}
		maps.Copy(row, changes)
		_, err := pool.Exec(ctx, boardRow(table, row))
		return err
	}
	const person, board1, board2 = "'22222222-2222-4222-8222-222222222222'", "'33333333-3333-4333-8333-333333333333'", "'44444444-4444-4444-8444-444444444444'"

	require.NoError(t, insert("board_seats", map[string]string{"user_id": person, "board_id": board1}))
	require.NoError(t, insert("board_seats", map[string]string{"user_id": person, "board_id": board2}), "a seat on a second board")
	require.NoError(t, insert("board_seats", map[string]string{"board_id": board1, "seated_index": "1"}), "another person on the first board")
	require.NoError(t, insert("board_seats", map[string]string{"structure_id": "gen_random_uuid()", "user_id": person, "board_id": board1}),
		"the same seat in another board plan")
	require.ErrorContains(t, insert("board_seats", map[string]string{"user_id": person, "board_id": board1, "seated_version": "3"}),
		`"board_seats_active_idx"`, "a second open seat on the first board")
	_, err := pool.Exec(ctx, "UPDATE board_seats SET left_version = 3 WHERE board_id = "+board1)
	require.NoError(t, err)
	require.NoError(t, insert("board_seats", map[string]string{"user_id": person, "board_id": board1, "seated_version": "3"}),
		"a seat on the first board after leaving it")

	require.NoError(t, insert("board_members", map[string]string{"user_id": person}))
	require.NoError(t, insert("board_members", nil), "another person in the same board plan")
	require.NoError(t, insert("board_members", map[string]string{"structure_id": "gen_random_uuid()", "user_id": person}),
		"the same person in another board plan")
	require.ErrorContains(t, insert("board_members", map[string]string{"user_id": person, "joined_version": "3"}),
		`"board_members_active_idx"`, "a second open membership")
	_, err = pool.Exec(ctx, "UPDATE board_members SET left_version = 3, leave_reason = 'removed' WHERE user_id = "+person)
	require.NoError(t, err)
	require.NoError(t, insert("board_members", map[string]string{"user_id": person, "joined_version": "4"}), "a membership after leaving")

	require.NoError(t, insert("boards", map[string]string{"seq": "7"}))
	require.ErrorContains(t, insert("boards", map[string]string{"seq": "7"}), `"boards_seq_unique"`, "a second board with the same seq")

	require.NoError(t, insert("board_cycles", map[string]string{"board_id": board1}))
	require.ErrorContains(t, insert("board_cycles", map[string]string{"board_id": board1, "version": "3"}), `"board_cycles_board_unique"`, "a second cycle of the same board")
	require.NoError(t, insert("board_cycles", map[string]string{"cycle_index": "1"}), "a cycle of another board")
	require.NoError(t, insert("board_cycles", map[string]string{"structure_id": "gen_random_uuid()", "board_id": board1}),
		"a cycle of the same board in another board plan")
}

// insertFirstEvent stores version 1 of stream.
func insertFirstEvent(t *testing.T, pool *pgxpool.Pool, stream string) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `INSERT INTO events (id, stream, type, version, payload)
		VALUES (gen_random_uuid(), $1, 'seeded.by_the_test', 1, '{}')`, stream)
	require.NoError(t, err, stream)
}

// eventClaims returns each claim as key and stream.
func eventClaims(t *testing.T, pool *pgxpool.Pool) map[string]string {
	t.Helper()
	rows, err := pool.Query(context.Background(), "SELECT claim_key, stream FROM event_claims")
	require.NoError(t, err)
	defer rows.Close()
	claims := map[string]string{}
	for rows.Next() {
		var key, stream string
		require.NoError(t, rows.Scan(&key, &stream))
		claims[key] = stream
	}
	require.NoError(t, rows.Err())
	return claims
}

// migrateToBeforeClaims returns a migrator at version 21 and a pool on a database with no events.
func migrateToBeforeClaims(t *testing.T) (*migrate.Migrate, *pgxpool.Pool) {
	t.Helper()
	m := migrateShared(t)
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, migrationContainer.DSN)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	require.NoError(t, m.Migrate(21), "migrate down to version 21 (drops 000022)")
	_, err = pool.Exec(ctx, "TRUNCATE events")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := pool.Exec(ctx, "TRUNCATE events")
		assert.NoError(t, err, "delete the events this test inserted")
		_, dirty, err := m.Version()
		if assert.NoError(t, err, "read the migration record") && dirty {
			assert.NoError(t, m.Force(21), "set the migration record to 21, clean")
		}
	})
	return m, pool
}

func TestMigrations_EventClaimsClaimTheIDOfEverySavedStructure(t *testing.T) {
	m, pool := migrateToBeforeClaims(t)
	const (
		tree       = "aaaaaaaa-0000-4000-8000-000000000001"
		streamline = "aaaaaaaa-0000-4000-8000-000000000002"
		board      = "aaaaaaaa-0000-4000-8000-000000000003"
		upper      = "AAAAAAAA-0000-4000-8000-000000000004"
	)
	for _, stream := range []string{
		"tree-" + tree, "streamline-" + streamline, "board-" + board, "tree-" + upper,
		"refusal-" + tree, "streamline_refusal-" + streamline, "treetop-" + board, "xtree-" + board, "order-" + board,
		"Tree-" + board, "tree-" + board + "-old", "tree-a", "board-" + "aaaaaaaa00004000800000000000000f",
	} {
		insertFirstEvent(t, pool, stream)
	}
	_, err := pool.Exec(context.Background(), `INSERT INTO events (id, stream, type, version, payload)
		VALUES (gen_random_uuid(), $1, 'seeded.by_the_test', 2, '{}')`, "tree-"+tree)
	require.NoError(t, err)

	require.NoError(t, m.Migrate(22), "migrate up to version 22")

	want := map[string]string{
		"structure:" + tree:                   "tree-" + tree,
		"structure:" + streamline:             "streamline-" + streamline,
		"structure:" + board:                  "board-" + board,
		"structure:" + strings.ToLower(upper): "tree-" + upper,
	}
	assert.Equal(t, want, eventClaims(t, pool))
	require.NoError(t, m.Migrate(21), "migrate down to version 21")
	assert.False(t, sharedRowExists(t, "SELECT 1 FROM pg_tables WHERE tablename = 'event_claims'"), "event_claims after migrating down")
	require.NoError(t, m.Migrate(22), "migrate up to version 22 again")
	assert.Equal(t, want, eventClaims(t, pool), "the claims after a second migration up")
}

func TestMigrations_EventClaimsRefusesTwoStructuresWithOneID(t *testing.T) {
	m, pool := migrateToBeforeClaims(t)
	const id = "aaaaaaaa-0000-4000-8000-000000000001"
	insertFirstEvent(t, pool, "tree-"+id)
	insertFirstEvent(t, pool, "board-"+strings.ToUpper(id))

	err := m.Migrate(22)

	require.ErrorContains(t, err, "Key (claim_key)=(structure:"+id+") already exists.")
	assert.False(t, sharedRowExists(t, "SELECT 1 FROM pg_tables WHERE tablename = 'event_claims'"), "event_claims after the failed migration")
	var events int
	require.NoError(t, pool.QueryRow(context.Background(), "SELECT count(*) FROM events").Scan(&events))
	assert.Equal(t, 2, events, "events after the failed migration")
}

func TestMigrations_EventClaimsWaitsForAnOpenAppend(t *testing.T) {
	m, pool := migrateToBeforeClaims(t)
	ctx := context.Background()
	const stream = "tree-aaaaaaaa-0000-4000-8000-000000000001"
	var migration sync.WaitGroup
	t.Cleanup(migration.Wait)
	open, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = open.Rollback(ctx) })
	_, err = open.Exec(ctx, `INSERT INTO events (id, stream, type, version, payload)
		VALUES (gen_random_uuid(), $1, 'seeded.by_the_test', 1, '{}')`, stream)
	require.NoError(t, err)

	done := make(chan error, 1)
	migration.Go(func() { done <- m.Migrate(22) })
	require.Eventually(t, func() bool {
		var waiting bool
		err := pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_locks WHERE relation = 'events'::regclass AND NOT granted)").Scan(&waiting)
		return err == nil && waiting
	}, 10*time.Second, 20*time.Millisecond, "no read of pg_locks returned an ungranted lock on events within 10s")
	require.NoError(t, open.Commit(ctx))

	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("the migration did not return within 10s of the commit")
	}
	assert.Equal(t, map[string]string{"structure:aaaaaaaa-0000-4000-8000-000000000001": stream}, eventClaims(t, pool))
}

func TestPostgresContainer_NewPool_TruncatesEventClaims(t *testing.T) {
	if migrationContainer == nil {
		t.Skip("Postgres container not available")
	}
	ctx := context.Background()
	seedPool, err := pgxpool.New(ctx, migrationContainer.DSN)
	require.NoError(t, err)
	defer seedPool.Close()
	_, err = seedPool.Exec(ctx, "INSERT INTO event_claims (claim_key, stream) VALUES ('structure:1', 'tree-1')")
	require.NoError(t, err)

	assert.Empty(t, eventClaims(t, migrationContainer.NewPool(t)))
}

const (
	seedOrderSQL = `INSERT INTO orders (shop_id, id, distributor_id, market_id, order_type, currency, total, completed_at)
		VALUES ('web', 'A-1', gen_random_uuid(), 'us', 'store', 'USD', 10, now())`
	seedOrderItemSQL = `INSERT INTO order_items (shop_id, order_id, line_no, product_id, quantity, unit_price, unit_cv)
		VALUES ('web', 'A-1', 1, 'p1', 1, 10, 5)`
)

func TestMigrations_OrdersDownUpWithRowsInBothTables(t *testing.T) {
	m := migrateShared(t)
	ctx := context.Background()
	pool := migrationContainer.NewPool(t)
	for _, sql := range []string{seedOrderSQL, seedOrderItemSQL} {
		_, err := pool.Exec(ctx, sql)
		require.NoError(t, err)
	}
	tables := func() []bool {
		var present []bool
		for _, name := range []string{"orders", "order_items"} {
			present = append(present, sharedRowExists(t, `SELECT 1 FROM information_schema.tables
				WHERE table_schema = 'public' AND table_name = $1`, name))
		}
		return present
	}

	require.Equal(t, []bool{true, true}, tables(), "tables present at head")
	require.NoError(t, m.Migrate(22), "migrate down to version 22 (drops 000023)")
	require.Equal(t, []bool{false, false}, tables(), "tables present after migrating down to 22")
	require.NoError(t, m.Migrate(23), "migrate back up to version 23")
	require.Equal(t, []bool{true, true}, tables(), "tables present after migrating up to 23")
}

func TestPostgresContainer_NewPool_TruncatesOrders(t *testing.T) {
	if migrationContainer == nil {
		t.Skip("Postgres container not available")
	}
	ctx := context.Background()
	seedPool := migrationContainer.NewPool(t)
	for _, sql := range []string{seedOrderSQL, seedOrderItemSQL} {
		_, err := seedPool.Exec(ctx, sql)
		require.NoError(t, err)
	}

	freshPool := migrationContainer.NewPool(t)

	for _, table := range []string{"orders", "order_items"} {
		var count int
		require.NoError(t, freshPool.QueryRow(ctx, "SELECT count(*) FROM "+table).Scan(&count))
		assert.Equal(t, 0, count, "%s rows after NewPool", table)
	}
}

func TestMigrations_OrdersHoldOnlyTheDesignedColumns(t *testing.T) {
	if migrationContainer == nil {
		t.Skip("Postgres container not available")
	}
	rows, err := migrationContainer.NewPool(t).Query(context.Background(), `SELECT table_name || '.' || column_name || ' ' || data_type ||
			CASE is_nullable WHEN 'YES' THEN ' null' ELSE '' END
		FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name IN ('orders', 'order_items')`)
	require.NoError(t, err)
	columns, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{
		"orders.shop_id text", "orders.id text", "orders.distributor_id uuid", "orders.customer_id uuid null",
		"orders.market_id text", "orders.order_type text", "orders.currency text", "orders.total numeric",
		"orders.completed_at timestamp with time zone", "orders.saved_at timestamp with time zone",
		"order_items.shop_id text", "order_items.order_id text", "order_items.line_no integer", "order_items.product_id text",
		"order_items.quantity integer", "order_items.unit_price numeric", "order_items.unit_cv numeric",
	}, columns)
	assert.True(t, sharedRowExists(t, `SELECT 1 FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = 'orders' AND column_name = 'saved_at' AND column_default = $1`, "clock_timestamp()"), "found no orders.saved_at column with the default clock_timestamp()")
	for name, definition := range map[string]string{
		"orders_pkey":      "PRIMARY KEY (shop_id, id)",
		"order_items_pkey": "PRIMARY KEY (shop_id, order_id, line_no)",
	} {
		assert.True(t, sharedRowExists(t, `SELECT 1 FROM pg_constraint
			WHERE pg_get_constraintdef(oid) = $1 AND conname = '`+name+`'`, definition), "found no constraint %s defined as %s", name, definition)
	}
}

func TestMigrations_OrdersRefuseBadRows(t *testing.T) {
	if migrationContainer == nil {
		t.Skip("Postgres container not available")
	}
	ctx := context.Background()
	pool := migrationContainer.NewPool(t)
	const (
		zero = "'00000000-0000-0000-0000-000000000000'"
		one  = "'11111111-1111-4111-8111-111111111111'"
		two  = "'22222222-2222-4222-8222-222222222222'"
		long = "repeat('x', 201)"
		wide = "repeat('é', 101)" // 101 characters, 202 bytes
	)
	_, err := pool.Exec(ctx, seedOrderSQL)
	require.NoError(t, err)
	next := 0
	insert := func(table string, changes map[string]string) error {
		next++
		row := map[string]string{"shop_id": "'web'", "id": fmt.Sprintf("'B-%d'", next), "distributor_id": one, "customer_id": "NULL", "market_id": "'us'",
			"order_type": "'store'", "currency": "'USD'", "total": "10", "completed_at": "now()"}
		if table == "order_items" {
			row = map[string]string{"shop_id": "'web'", "order_id": "'A-1'", "line_no": fmt.Sprint(next), "product_id": "'p1'", "quantity": "1",
				"unit_price": "10", "unit_cv": "5"}
		}
		maps.Copy(row, changes)
		names := slices.Sorted(maps.Keys(row))
		values := make([]string, len(names))
		for i, name := range names {
			values[i] = row[name]
		}
		_, err := pool.Exec(ctx, "INSERT INTO "+table+" ("+strings.Join(names, ", ")+") VALUES ("+strings.Join(values, ", ")+")")
		return err
	}
	badAmounts := []string{"-0.01", "1000000000000000", "0.00000000001", "'NaN'", "'Infinity'", "'-Infinity'"}
	refused := map[string]struct {
		table, column string
		values        []string
	}{
		"orders_shop_id_length":              {"orders", "shop_id", []string{"''", long, wide}},
		"orders_id_length":                   {"orders", "id", []string{"''", long, wide}},
		"orders_distributor_id_not_zero":     {"orders", "distributor_id", []string{zero}},
		"orders_customer_id_not_zero":        {"orders", "customer_id", []string{zero}},
		"orders_customer_is_not_distributor": {"orders", "customer_id", []string{one}},
		"orders_market_id_length":            {"orders", "market_id", []string{"''", long, wide}},
		"orders_known_type":                  {"orders", "order_type", []string{"''", "'Store'"}},
		"orders_total_in_range":              {"orders", "total", badAmounts},
		"order_items_line_no_positive":       {"order_items", "line_no", []string{"0", "-1"}},
		"order_items_product_id_length":      {"order_items", "product_id", []string{"''", long, wide}},
		"order_items_quantity_positive":      {"order_items", "quantity", []string{"0", "-1"}},
		"order_items_unit_price_in_range":    {"order_items", "unit_price", badAmounts},
		"order_items_unit_cv_in_range":       {"order_items", "unit_cv", badAmounts},
	}
	for constraint, tc := range refused {
		for _, value := range tc.values {
			assert.ErrorContains(t, insert(tc.table, map[string]string{tc.column: value}),
				`violates check constraint "`+constraint+`"`, "%s row with %s %s", tc.table, tc.column, value)
		}
	}
	assert.ErrorContains(t, insert("order_items", map[string]string{"order_id": "'no such order'"}), "violates foreign key constraint")
	assert.ErrorContains(t, insert("order_items", map[string]string{"shop_id": "'phone'"}), "violates foreign key constraint")
	assert.ErrorContains(t, insert("orders", map[string]string{"id": "'A-1'"}), `"orders_pkey"`)
	require.NoError(t, insert("order_items", map[string]string{"line_no": "1000"}))
	assert.ErrorContains(t, insert("order_items", map[string]string{"line_no": "1000"}), `"order_items_pkey"`)

	for table, rows := range map[string][]map[string]string{
		"orders": {{}, {"id": "repeat('x', 200)"}, {"shop_id": "repeat('x', 200)"}, {"shop_id": "'phone'", "id": "'A-1'"}, {"customer_id": two},
			{"market_id": "repeat('x', 200)"}, {"order_type": "'signup'"}, {"order_type": "'autoship'"}, {"total": "0"}, {"total": "999999999999999.9999999999"}},
		"order_items": {{}, {"product_id": "repeat('x', 200)"}, {"quantity": "2147483647"}, {"unit_price": "0", "unit_cv": "0"},
			{"unit_price": "999999999999999.9999999999", "unit_cv": "999999999999999.9999999999"}},
	} {
		for _, row := range rows {
			assert.NoError(t, insert(table, row), "%s row with %v", table, row)
		}
	}

	rows, err := pool.Query(ctx, `SELECT conname::text FROM pg_constraint
		WHERE contype = 'c' AND conrelid::regclass::text IN ('orders', 'order_items')`)
	require.NoError(t, err)
	checks, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	assert.ElementsMatch(t, checks, slices.Collect(maps.Keys(refused)), "the CHECK constraints of the order tables, and those this test covers")
}

func TestPostgresContainer_NewPool_TruncatesCompanyTimeZones(t *testing.T) {
	if migrationContainer == nil {
		t.Skip("Postgres container not available")
	}
	seedPool, err := pgxpool.New(context.Background(), migrationContainer.DSN)
	require.NoError(t, err)
	defer seedPool.Close()
	_, err = seedPool.Exec(context.Background(), `INSERT INTO company_time_zones
		(zone, recorded_at, actor_type, actor_id, actor_verified, permission, request_id, reason)
		VALUES ('UTC', now(), 'admin', 'a', false, 'p', 'r', 'seeded by the test')`)
	require.NoError(t, err)

	freshPool := migrationContainer.NewPool(t)

	var count int
	require.NoError(t, freshPool.QueryRow(context.Background(), "SELECT count(*) FROM company_time_zones").Scan(&count))
	assert.Equal(t, 0, count, "company_time_zones rows after NewPool")
}

const (
	seedRefundSQL = `INSERT INTO order_refunds (shop_id, id, order_id, amount, currency, reason, refunded_at)
		VALUES ('web', 'R-1', 'A-1', 10, 'USD', '', now())`
	seedRefundItemSQL = `INSERT INTO order_refund_items (shop_id, refund_id, order_id, line_no, quantity, amount)
		VALUES ('web', 'R-1', 'A-1', 1, 1, 10)`
	seedChargebackSQL = `INSERT INTO order_chargebacks (shop_id, gateway_dispute_id, order_id, amount, currency, reason, charged_back_at)
		VALUES ('web', 'D-1', 'A-1', 10, 'USD', '', now())`
)

var refundTables = []string{"order_refunds", "order_refund_items", "order_chargebacks"}

func TestMigrations_OrderRefundsDownUpWithRowsInEveryTable(t *testing.T) {
	m := migrateShared(t)
	ctx := context.Background()
	pool := migrationContainer.NewPool(t)
	for _, sql := range []string{seedOrderSQL, seedOrderItemSQL, seedRefundSQL, seedRefundItemSQL, seedChargebackSQL} {
		_, err := pool.Exec(ctx, sql)
		require.NoError(t, err)
	}
	tables := func() []string {
		rows, err := pool.Query(ctx, `SELECT table_name::text FROM information_schema.tables
			WHERE table_schema = 'public' AND table_name = ANY($1)`, refundTables)
		require.NoError(t, err)
		present, err := pgx.CollectRows(rows, pgx.RowTo[string])
		require.NoError(t, err)
		return present
	}

	require.ElementsMatch(t, refundTables, tables(), "tables present at head")
	require.NoError(t, m.Migrate(24), "migrate down to version 24 (drops 000025)")
	require.Empty(t, tables(), "tables present after migrating down to 24")
	for _, table := range []string{"orders", "order_items"} {
		assert.True(t, sharedRowExists(t, "SELECT 1 FROM "+table), "found no row in %s after migrating down to 24", table)
	}
	require.NoError(t, m.Migrate(25), "migrate back up to version 25")
	require.ElementsMatch(t, refundTables, tables(), "tables present after migrating up to 25")
}

func TestPostgresContainer_NewPool_TruncatesOrderRefunds(t *testing.T) {
	if migrationContainer == nil {
		t.Skip("Postgres container not available")
	}
	ctx := context.Background()
	seedPool := migrationContainer.NewPool(t)
	for _, sql := range []string{seedOrderSQL, seedOrderItemSQL, seedRefundSQL, seedRefundItemSQL, seedChargebackSQL} {
		_, err := seedPool.Exec(ctx, sql)
		require.NoError(t, err)
	}

	freshPool := migrationContainer.NewPool(t)

	for _, table := range refundTables {
		var count int
		require.NoError(t, freshPool.QueryRow(ctx, "SELECT count(*) FROM "+table).Scan(&count))
		assert.Equal(t, 0, count, "%s rows after NewPool", table)
	}
}

func TestMigrations_OrderRefundsHoldOnlyTheDesignedColumnsAndIndexes(t *testing.T) {
	if migrationContainer == nil {
		t.Skip("Postgres container not available")
	}
	ctx := context.Background()
	pool := migrationContainer.NewPool(t)
	list := func(sql string) []string {
		rows, err := pool.Query(ctx, sql, refundTables)
		require.NoError(t, err)
		found, err := pgx.CollectRows(rows, pgx.RowTo[string])
		require.NoError(t, err)
		return found
	}

	assert.ElementsMatch(t, []string{
		"order_refunds.shop_id text", "order_refunds.id text", "order_refunds.order_id text", "order_refunds.amount numeric",
		"order_refunds.currency text", "order_refunds.reason text", "order_refunds.refunded_at timestamp with time zone",
		"order_refunds.saved_at timestamp with time zone clock_timestamp()",
		"order_refund_items.shop_id text", "order_refund_items.refund_id text", "order_refund_items.order_id text",
		"order_refund_items.line_no integer", "order_refund_items.quantity integer", "order_refund_items.amount numeric",
		"order_chargebacks.shop_id text", "order_chargebacks.gateway_dispute_id text", "order_chargebacks.order_id text",
		"order_chargebacks.amount numeric", "order_chargebacks.currency text", "order_chargebacks.reason text",
		"order_chargebacks.charged_back_at timestamp with time zone", "order_chargebacks.saved_at timestamp with time zone clock_timestamp()",
	}, list(`SELECT table_name || '.' || column_name || ' ' || data_type || CASE is_nullable WHEN 'YES' THEN ' null' ELSE '' END ||
			COALESCE(' ' || column_default, '')
		FROM information_schema.columns WHERE table_schema = 'public' AND table_name = ANY($1)`), "columns")
	assert.ElementsMatch(t, []string{
		"order_refunds_pkey unique btree (shop_id, id)",
		"order_refunds_order_key unique btree (shop_id, order_id, id)",
		"order_refunds_refunded_at_idx btree (refunded_at)",
		"order_refund_items_pkey unique btree (shop_id, refund_id, line_no)",
		"order_refund_items_line_idx btree (shop_id, order_id, line_no)",
		"order_chargebacks_pkey unique btree (shop_id, gateway_dispute_id)",
		"order_chargebacks_charged_back_at_idx btree (charged_back_at)",
	}, list(`SELECT indexname || CASE WHEN indexdef LIKE 'CREATE UNIQUE %' THEN ' unique ' ELSE ' ' END || substring(indexdef FROM 'USING (.*)')
		FROM pg_indexes WHERE schemaname = 'public' AND tablename = ANY($1)`), "indexes")
	assert.ElementsMatch(t, []string{
		"order_refunds_order_fkey FOREIGN KEY (shop_id, order_id) REFERENCES orders(shop_id, id)",
		"order_refund_items_refund_fkey FOREIGN KEY (shop_id, order_id, refund_id) REFERENCES order_refunds(shop_id, order_id, id)",
		"order_refund_items_line_fkey FOREIGN KEY (shop_id, order_id, line_no) REFERENCES order_items(shop_id, order_id, line_no)",
		"order_chargebacks_order_fkey FOREIGN KEY (shop_id, order_id) REFERENCES orders(shop_id, id)",
	}, list(`SELECT conname || ' ' || pg_get_constraintdef(oid) FROM pg_constraint
		WHERE contype = 'f' AND conrelid::regclass::text = ANY($1)`), "foreign keys")
}

func TestMigrations_OrderRefundsRefuseBadRows(t *testing.T) {
	if migrationContainer == nil {
		t.Skip("Postgres container not available")
	}
	ctx := context.Background()
	pool := migrationContainer.NewPool(t)
	const (
		long = "repeat('x', 201)"
		wide = "repeat('é', 101)" // 101 characters, 202 bytes
	)
	for _, sql := range []string{
		seedOrderSQL, seedOrderItemSQL, seedRefundSQL,
		strings.Replace(seedOrderSQL, "'A-1'", "'A-2'", 1),
		strings.Replace(strings.Replace(seedOrderItemSQL, "'A-1', 1", "'A-2', 2", 1), "'p1'", "'p2'", 1),
	} {
		_, err := pool.Exec(ctx, sql)
		require.NoError(t, err)
	}
	next := 0
	insert := func(table string, changes map[string]string) error {
		next++
		id := fmt.Sprintf("'B-%d'", next)
		row := map[string]map[string]string{
			"order_refunds":      {"shop_id": "'web'", "id": id, "order_id": "'A-1'", "amount": "10", "currency": "'USD'", "reason": "''", "refunded_at": "now()"},
			"order_refund_items": {"shop_id": "'web'", "refund_id": "'R-1'", "order_id": "'A-1'", "line_no": "1", "quantity": "1", "amount": "10"},
			"order_chargebacks": {"shop_id": "'web'", "gateway_dispute_id": id, "order_id": "'A-1'", "amount": "10", "currency": "'USD'", "reason": "''",
				"charged_back_at": "now()"},
		}[table]
		maps.Copy(row, changes)
		names := slices.Sorted(maps.Keys(row))
		values := make([]string, len(names))
		for i, name := range names {
			values[i] = row[name]
		}
		tx, err := pool.Begin(ctx)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback(ctx) }()
		_, err = tx.Exec(ctx, "INSERT INTO "+table+" ("+strings.Join(names, ", ")+") VALUES ("+strings.Join(values, ", ")+")")
		return err
	}
	badAmounts := []string{"-0.01", "1000000000000000", "0.00000000001", "'NaN'", "'Infinity'", "'-Infinity'"}
	refused := map[string]struct {
		table, column string
		values        []string
	}{
		"order_refunds_id_length":                  {"order_refunds", "id", []string{"''", long, wide}},
		"order_refunds_amount_in_range":            {"order_refunds", "amount", badAmounts},
		"order_refunds_reason_length":              {"order_refunds", "reason", []string{"repeat('x', 1001)", "repeat('é', 501)"}},
		"order_refund_items_quantity_not_negative": {"order_refund_items", "quantity", []string{"-1"}},
		"order_refund_items_amount_in_range":       {"order_refund_items", "amount", badAmounts},
		"order_refund_items_not_empty":             {"order_refund_items", "amount", []string{"0"}},
		"order_chargebacks_dispute_id_length":      {"order_chargebacks", "gateway_dispute_id", []string{"''", long, wide}},
		"order_chargebacks_amount_in_range":        {"order_chargebacks", "amount", append([]string{"0"}, badAmounts...)},
		"order_chargebacks_reason_length":          {"order_chargebacks", "reason", []string{"repeat('x', 1001)", "repeat('é', 501)"}},
	}
	for constraint, tc := range refused {
		for _, value := range tc.values {
			changes := map[string]string{tc.column: value}
			if constraint == "order_refund_items_not_empty" {
				changes["quantity"] = "0"
			}
			assert.ErrorContains(t, insert(tc.table, changes), `violates check constraint "`+constraint+`"`, "%s row with %v", tc.table, changes)
		}
	}
	for _, tc := range []struct {
		table      string
		changes    map[string]string
		constraint string
	}{
		{"order_refunds", map[string]string{"order_id": "'no such order'"}, "order_refunds_order_fkey"},
		{"order_refunds", map[string]string{"shop_id": "'phone'"}, "order_refunds_order_fkey"},
		{"order_refunds", map[string]string{"id": "'R-1'"}, "order_refunds_pkey"},
		{"order_refund_items", map[string]string{"line_no": "2"}, "order_refund_items_line_fkey"},
		{"order_refund_items", map[string]string{"refund_id": "'no such refund'"}, "order_refund_items_refund_fkey"},
		// The line exists, but on another order than the refund's.
		{"order_refund_items", map[string]string{"order_id": "'A-2'", "line_no": "2"}, "order_refund_items_refund_fkey"},
		{"order_chargebacks", map[string]string{"order_id": "'no such order'"}, "order_chargebacks_order_fkey"},
		{"order_chargebacks", map[string]string{"shop_id": "'phone'"}, "order_chargebacks_order_fkey"},
	} {
		assert.ErrorContains(t, insert(tc.table, tc.changes), `constraint "`+tc.constraint+`"`, "%s row with %v", tc.table, tc.changes)
	}

	for table, rows := range map[string][]map[string]string{
		"order_refunds":      {{}, {"id": "repeat('x', 200)"}, {"amount": "0"}, {"amount": "999999999999999.9999999999"}, {"reason": "repeat('é', 500)"}},
		"order_refund_items": {{}, {"quantity": "0"}, {"amount": "0"}, {"quantity": "2147483647", "amount": "999999999999999.9999999999"}},
		"order_chargebacks": {{}, {"gateway_dispute_id": "repeat('x', 200)"}, {"amount": "0.0000000001"}, {"amount": "999999999999999.9999999999"},
			{"reason": "repeat('é', 500)"}},
	} {
		for _, row := range rows {
			assert.NoError(t, insert(table, row), "%s row with %v", table, row)
		}
	}

	rows, err := pool.Query(ctx, `SELECT conname::text FROM pg_constraint WHERE contype = 'c' AND conrelid::regclass::text = ANY($1)`, refundTables)
	require.NoError(t, err)
	checks, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	assert.ElementsMatch(t, checks, slices.Collect(maps.Keys(refused)), "the CHECK constraints of the refund tables, and those this test covers")
}
