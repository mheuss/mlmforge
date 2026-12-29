package testutil

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/postgres"
	_ "github.com/golang-migrate/migrate/v4/source/file"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"
)

// PostgresContainer holds a running Postgres test container.
type PostgresContainer struct {
	DSN       string
	container testcontainers.Container
}

// StartPostgres starts a throwaway Postgres container and runs migrations.
// Call Terminate() when done (typically in TestMain after m.Run()). Each of
// settings is a server setting, such as "fsync=on".
func StartPostgres(settings ...string) (*PostgresContainer, error) {
	ctx := context.Background()

	container, err := runContainer(ctx, settings)
	if err != nil {
		return nil, fmt.Errorf("start postgres container: %w", err)
	}

	dsn, err := container.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		_ = container.Terminate(ctx)
		return nil, fmt.Errorf("get connection string: %w", err)
	}

	if err := migrateUp(dsn, findMigrationsDir()); err != nil {
		_ = container.Terminate(ctx)
		return nil, fmt.Errorf("run migrations: %w", err)
	}

	return &PostgresContainer{
		DSN:       dsn,
		container: container,
	}, nil
}

// runContainer starts the Postgres container.
//
// Workaround: some of the container library's Docker lookups panic rather than
// return an error, and a panic reaches no guard (HEU-682). The recover is scoped
// to this call alone so that a panic raised anywhere else still crashes the run.
func runContainer(ctx context.Context, settings []string) (c *postgres.PostgresContainer, err error) {
	// c is still nil here. A panic in the call below never completes the
	// return, so the named result is never assigned.
	defer func() {
		if r := recover(); r != nil {
			err = panicToError(r)
		}
	}()

	var args []string
	for _, setting := range settings {
		args = append(args, "-c", setting)
	}
	return postgres.Run(ctx, "postgres:16-alpine",
		testcontainers.WithCmdArgs(args...),
		postgres.WithDatabase("mlmforge_test"),
		postgres.WithUsername("test"),
		postgres.WithPassword("test"),
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).WithStartupTimeout(30*time.Second),
		),
	)
}

// panicToError turns a recovered panic value into an error.
func panicToError(r any) error {
	if r == nil {
		return nil
	}
	if err, ok := r.(error); ok {
		return fmt.Errorf("panicked: %w", err)
	}
	return fmt.Errorf("panicked: %v", r)
}

// RequirePostgresInCI ends the run when StartPostgres failed and CI is set.
//
// Call it from TestMain immediately after StartPostgres, before m.Run(). go
// test counts a skipped test as a success, so a CI run whose container never
// started would report green having asserted nothing about any Postgres seam
// (HEU-678). With CI unset it reports and returns, leaving the per-test
// container checks to skip as they always have.
//
// Exported: an external test package calls it.
func RequirePostgresInCI(err error) {
	if err == nil {
		return
	}
	ci := os.Getenv("CI")
	if postgresStartupIsFatal(err, ci) {
		fmt.Fprintf(os.Stderr, "Postgres container failed to start and CI=%q; not skipping (HEU-678): %v\n", ci, err)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "Postgres container unavailable: %v\n", err)
}

// postgresStartupIsFatal reports whether a failed StartPostgres should end the
// run rather than let the per-test container checks skip.
func postgresStartupIsFatal(err error, ci string) bool {
	return err != nil && ci != ""
}

// Terminate stops and removes the container.
func (c *PostgresContainer) Terminate() {
	if c != nil && c.container != nil {
		_ = c.container.Terminate(context.Background())
	}
}

// NewPool creates a connection pool and truncates all application tables
// for test isolation. The pool is closed when the test finishes.
//
// It takes testing.TB rather than *testing.T so benchmarks can use it too.
// Every existing caller passes a *testing.T, which already satisfies
// testing.TB, so no call site changes.
func (c *PostgresContainer) NewPool(tb testing.TB) *pgxpool.Pool {
	tb.Helper()
	ctx := context.Background()

	pool, err := pgxpool.New(ctx, c.DSN)
	if err != nil {
		tb.Fatalf("create pool: %v", err)
	}
	tb.Cleanup(func() { pool.Close() })

	// One TRUNCATE covers all tables atomically, so foreign keys between them
	// need neither CASCADE nor a particular order.
	_, err = pool.Exec(ctx, "TRUNCATE events, event_claims, tree_nodes, holding_tank, tree_projections, tree_snapshots, tree_snapshot_attempts, "+
		"event_subscriptions, event_deliveries_parked, case_events, case_entries, cases, "+
		"qualification_history, rank_evaluation_structures, commission_results, commission_run_structures, commission_runs, "+
		"structure_links, streamlines, streamline_streams, streamline_seats, streamline_members, "+
		"board_plans, boards, board_seats, board_members, board_cycles, "+
		"order_refund_items, order_refunds, order_chargebacks, order_items, orders, company_time_zones RESTART IDENTITY")
	if err != nil {
		tb.Fatalf("truncate tables: %v", err)
	}

	return pool
}

// migrateUp applies all pending migrations. Uses golang-migrate directly
// to avoid an import cycle with the platform package.
func migrateUp(dbURL, migrationsPath string) error {
	absPath, err := filepath.Abs(migrationsPath)
	if err != nil {
		return fmt.Errorf("resolve migrations path: %w", err)
	}
	sourceURL := fmt.Sprintf("file://%s", absPath)

	m, err := migrate.New(sourceURL, dbURL)
	if err != nil {
		return fmt.Errorf("create migrator: %w", err)
	}
	defer func() { _, _ = m.Close() }()

	if err := m.Up(); err != nil && err != migrate.ErrNoChange {
		return fmt.Errorf("apply migrations: %w", err)
	}
	return nil
}

// findMigrationsDir locates the migrations/ directory relative to the
// project root by walking up from this source file.
func findMigrationsDir() string {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		panic("cannot determine source file path")
	}
	// thisFile is internal/testutil/postgres.go
	// project root is three levels up: testutil -> internal -> repo root
	projectRoot := filepath.Dir(filepath.Dir(filepath.Dir(thisFile)))
	dir := filepath.Join(projectRoot, "migrations")
	if _, err := os.Stat(dir); err != nil {
		panic(fmt.Sprintf("migrations directory not found at %s: %v", dir, err))
	}
	return dir
}
