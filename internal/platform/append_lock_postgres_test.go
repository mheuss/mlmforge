package platform

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// isolationPool returns a pool whose sessions default to isolation and carry a unique application_name, and that name.
func isolationPool(t *testing.T, isolation string) (*pgxpool.Pool, string) {
	t.Helper()
	pool, app := sessionPool(t, "mlm1313", map[string]string{"default_transaction_isolation": isolation})

	tx, err := pool.Begin(context.Background())
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(context.Background()) }()
	var level string
	require.NoError(t, tx.QueryRow(context.Background(), "SHOW transaction_isolation").Scan(&level))
	require.Equal(t, isolation, level, "transaction_isolation in a transaction begun with no options")
	return pool, app
}

// onEachIsolation runs test once for READ COMMITTED and once for REPEATABLE READ.
func onEachIsolation(t *testing.T, test func(t *testing.T, base *pgxpool.Pool, isolation string)) {
	for _, isolation := range []string{"read committed", "repeatable read"} {
		t.Run(isolation, func(t *testing.T) {
			if pgContainer == nil {
				t.Skip("Postgres container not available")
			}
			test(t, pgContainer.NewPool(t), isolation)
		})
	}
}

// testEvent returns a new event with a random ID.
func testEvent() NewEvent {
	return NewEvent{ID: uuid.NewString(), Type: "Happened", Payload: json.RawMessage(`{}`)}
}

// startAppend appends one event to stream in the background and returns where its error arrives.
func startAppend(t *testing.T, pool *pgxpool.Pool, stream string, expected int64) <-chan error {
	t.Helper()
	// Ends before cleanups run, so a stuck append cannot hold up a pool's close.
	ctx := t.Context()
	done := make(chan error, 1)
	go func() { done <- NewPostgresEventStore(pool).Append(ctx, stream, expected, []NewEvent{testEvent()}) }()
	return done
}

// holdAppend starts an append to a new stream, leaves it open at its insert, and returns a function that lets it finish.
func holdAppend(t *testing.T, base *pgxpool.Pool, isolation, stream string) func() {
	t.Helper()
	ctx := context.Background()
	pool, app := isolationPool(t, isolation)
	blocker, err := base.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = blocker.Rollback(ctx) })
	_, err = blocker.Exec(ctx, `INSERT INTO events (id, stream, type, version, payload) VALUES ($1, $2, 'Blocker', 1, '{}')`,
		uuid.NewString(), stream)
	require.NoError(t, err)

	done := startAppend(t, pool, stream, 0)
	waitForAppLockWaiters(t, base, app, 1)
	return func() {
		t.Helper()
		require.NoError(t, blocker.Rollback(ctx))
		require.NoError(t, receiveWithin(t, done, 10*time.Second, "the held append"))
	}
}

func TestPostgresAppend_ReadsTheStreamVersionAfterItsLockWait(t *testing.T) {
	onEachIsolation(t, func(t *testing.T, base *pgxpool.Pool, isolation string) {
		ctx := context.Background()
		pool, app := isolationPool(t, isolation)
		holder, err := base.Begin(ctx)
		require.NoError(t, err)
		t.Cleanup(func() { _ = holder.Rollback(ctx) })
		_, err = holder.Exec(ctx, `SELECT pg_advisory_xact_lock($1, 0)`, AppendLockNamespace)
		require.NoError(t, err)
		_, err = holder.Exec(ctx, `INSERT INTO events (id, stream, type, version, payload) VALUES ($1, 'tree-a', 'Holder', 1, '{}')`,
			uuid.NewString())
		require.NoError(t, err)

		done := startAppend(t, pool, "tree-a", 1)
		waitForAppLockWaiters(t, base, app, 1)
		require.NoError(t, holder.Commit(ctx))

		require.NoError(t, receiveWithin(t, done, 10*time.Second, "an append at expected version 1"))
	})
}

func TestPostgresAppend_DoesNotHoldUpAnAppendToAnotherStream(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	base := pgContainer.NewPool(t)
	finish := holdAppend(t, base, "read committed", "tree-a")

	other := startAppend(t, base, "tree-b", 0)

	require.NoError(t, receiveWithin(t, other, 10*time.Second, "an append while another is open"))
	finish()
}

func TestPostgresAppend_HoldsItsLockOnlyWhileItIsOpen(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	base := pgContainer.NewPool(t)
	exclusiveLockIsFree := func() bool {
		var free bool
		require.NoError(t, base.QueryRow(context.Background(),
			`SELECT pg_try_advisory_xact_lock($1, 0)`, AppendLockNamespace).Scan(&free))
		return free
	}
	finish := holdAppend(t, base, "read committed", "tree-a")

	require.False(t, exclusiveLockIsFree(), "pg_try_advisory_xact_lock while an append is open")
	finish()
	require.True(t, exclusiveLockIsFree(), "pg_try_advisory_xact_lock after the append returned")
}

func TestPostgresAppend_ALockTimeoutKeepsItsPostgresError(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	ctx := context.Background()
	base := pgContainer.NewPool(t)
	pool, _ := sessionPool(t, "mlm1313", map[string]string{"lock_timeout": "50ms"})
	holder, err := base.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = holder.Rollback(ctx) })
	_, err = holder.Exec(ctx, `SELECT pg_advisory_xact_lock($1, 0)`, AppendLockNamespace)
	require.NoError(t, err)

	err = receiveWithin(t, startAppend(t, pool, "tree-a", 0), 10*time.Second, "an append with lock_timeout 50ms")

	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr)
	assert.Equal(t, "55P03", pgErr.Code)
	assert.ErrorContains(t, err, "take the shared append lock")
}
