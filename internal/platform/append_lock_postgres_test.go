package platform

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

// isolationPool returns a pool whose sessions default to isolation and carry a unique application_name, and that name.
func isolationPool(t *testing.T, isolation string) (*pgxpool.Pool, string) {
	t.Helper()
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	app := "mlm1313-" + uuid.NewString()
	cfg, err := pgxpool.ParseConfig(pgContainer.DSN)
	require.NoError(t, err)
	cfg.ConnConfig.RuntimeParams["application_name"] = app
	cfg.ConnConfig.RuntimeParams["default_transaction_isolation"] = isolation
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	tx, err := pool.Begin(context.Background())
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(context.Background()) }()
	var level string
	require.NoError(t, tx.QueryRow(context.Background(), "SHOW transaction_isolation").Scan(&level))
	require.Equal(t, isolation, level, "transaction_isolation in a transaction begun with no options")
	return pool, app
}

// onEachIsolation runs test once per default isolation level, on truncated tables.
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
func startAppend(ctx context.Context, pool *pgxpool.Pool, stream string, expected int64) <-chan error {
	done := make(chan error, 1)
	go func() { done <- NewPostgresEventStore(pool).Append(ctx, stream, expected, []NewEvent{testEvent()}) }()
	return done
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

		done := startAppend(ctx, pool, "tree-a", 1)
		waitForAppLockWaiters(t, base, app, 1)
		require.NoError(t, holder.Commit(ctx))

		require.NoError(t, receiveWithin(t, done, 10*time.Second, "an append at expected version 1"))
	})
}
