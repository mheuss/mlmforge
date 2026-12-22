package platform

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// safeResult is what one SafePosition call returned.
type safeResult struct {
	position int64
	err      error
}

// startSafePosition calls SafePosition in the background and returns where its result arrives.
func startSafePosition(t *testing.T, pool *pgxpool.Pool) <-chan safeResult {
	t.Helper()
	// Ends before cleanups run, so a stuck call cannot hold up a pool's close.
	ctx := t.Context()
	done := make(chan safeResult, 1)
	go func() {
		position, err := NewPostgresEventStore(pool).SafePosition(ctx)
		done <- safeResult{position, err}
	}()
	return done
}

func TestPostgresSafePosition_CoversALowerPositionThatCommitsLast(t *testing.T) {
	onEachIsolation(t, func(t *testing.T, base *pgxpool.Pool, isolation string) {
		ctx := context.Background()
		finish := holdAppend(t, base, isolation, "tree-low")
		later, _ := isolationPool(t, isolation)
		require.NoError(t, receiveWithin(t, startAppend(t, later, "tree-high", 0), 10*time.Second, "an append while another is open"))
		runPool, runApp := isolationPool(t, isolation)

		run := startSafePosition(t, runPool)
		waitForAppLockWaiters(t, base, runApp, 1)
		finish()

		safe := receiveWithin(t, run, 10*time.Second, "SafePosition")
		require.NoError(t, safe.err)
		events, err := NewPostgresEventStore(runPool).ReadRange(ctx, []string{"tree"}, 0, safe.position, 0)
		require.NoError(t, err)
		require.Len(t, events, 2, "events at or below the safe position %d", safe.position)
		assert.Equal(t, []string{"tree-low", "tree-high"}, []string{events[0].Stream, events[1].Stream})
	})
}

func TestPostgresSafePosition_CountsAnAppendThatFinishedDuringTheWait(t *testing.T) {
	onEachIsolation(t, func(t *testing.T, base *pgxpool.Pool, isolation string) {
		ctx := context.Background()
		finish := holdAppend(t, base, isolation, "tree-a")
		runPool, runApp := isolationPool(t, isolation)

		run := startSafePosition(t, runPool)
		waitForAppLockWaiters(t, base, runApp, 1)
		finish()

		safe := receiveWithin(t, run, 10*time.Second, "SafePosition")
		require.NoError(t, safe.err)
		var highest int64
		require.NoError(t, base.QueryRow(ctx, "SELECT max(global_position) FROM events").Scan(&highest))
		assert.Equal(t, highest, safe.position)
	})
}

func TestPostgresAppend_QueuedBehindAWaitingRunSucceeds(t *testing.T) {
	onEachIsolation(t, func(t *testing.T, base *pgxpool.Pool, isolation string) {
		finish := holdAppend(t, base, isolation, "tree-a")
		runPool, runApp := isolationPool(t, isolation)
		queuedPool, queuedApp := isolationPool(t, isolation)

		run := startSafePosition(t, runPool)
		waitForAppLockWaiters(t, base, runApp, 1)
		queued := startAppend(t, queuedPool, "tree-a", 1)
		waitForAppLockWaiters(t, base, queuedApp, 1)
		finish()

		require.NoError(t, receiveWithin(t, run, 10*time.Second, "SafePosition").err)
		require.NoError(t, receiveWithin(t, queued, 10*time.Second, "the queued append at expected version 1"))
	})
}

func TestPostgresSafePosition_StopsWaitingAtItsLimitAndLetsQueuedAppendsThrough(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	base := pgContainer.NewPool(t)
	finish := holdAppend(t, base, "read committed", "tree-a")
	runPool, runApp := isolationPool(t, "read committed")
	queuedPool, queuedApp := isolationPool(t, "read committed")

	start := time.Now()
	run := startSafePosition(t, runPool)
	waitForAppLockWaiters(t, base, runApp, 1)
	queued := startAppend(t, queuedPool, "tree-b", 0)
	waitForAppLockWaiters(t, base, queuedApp, 1)

	safe := receiveWithin(t, run, 5*time.Second, "SafePosition")
	waited := time.Since(start)
	var pgErr *pgconn.PgError
	require.ErrorAs(t, safe.err, &pgErr)
	assert.Equal(t, "55P03", pgErr.Code)
	assert.ErrorContains(t, safe.err, "take the append lock with lock_timeout 2s")
	assert.GreaterOrEqual(t, waited, 2*time.Second)
	require.NoError(t, receiveWithin(t, queued, 10*time.Second, "the append queued behind the run"))
	finish()
}

func TestLockOutAppends_AStalledHolderLosesTheLock(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	ctx := context.Background()
	base := pgContainer.NewPool(t)
	stalled, _ := isolationPool(t, "read committed")
	tx, err := stalled.BeginTx(ctx, pgx.TxOptions{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	require.NoError(t, lockOutAppends(ctx, tx))

	require.NoError(t, receiveWithin(t, startAppend(t, base, "tree-a", 0), 10*time.Second, "an append behind a holder that sends nothing more"))
}

func TestPostgresSafePosition_LeavesNoTimeoutOnItsConnection(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	ctx := context.Background()
	cfg, err := pgxpool.ParseConfig(pgContainer.DSN)
	require.NoError(t, err)
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	_, err = NewPostgresEventStore(pool).SafePosition(ctx)
	require.NoError(t, err)

	var lock, idle string
	require.NoError(t, pool.QueryRow(ctx,
		"SELECT current_setting('lock_timeout'), current_setting('idle_in_transaction_session_timeout')").Scan(&lock, &idle))
	assert.Equal(t, "0", lock)
	assert.Equal(t, "0", idle)
}
