package platform

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestPostgresStore(t *testing.T) *PostgresEventStore {
	t.Helper()
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	pool := pgContainer.NewPool(t)
	return NewPostgresEventStore(pool)
}

func TestTxStreamReader_ReadsInsideItsTransaction(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	ctx := context.Background()
	pool := pgContainer.NewPool(t)
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, `INSERT INTO events (id, stream, type, version, payload, metadata) VALUES (gen_random_uuid(), 'order-1', 'order.placed', 1, '{}', '{}')`)
	require.NoError(t, err)

	inside, err := NewTxStreamReader(tx).ReadStream(ctx, "order-1", 1, 0)
	require.NoError(t, err)
	last, err := NewTxStreamReader(tx).ReadLastEvent(ctx, "order-1")
	require.NoError(t, err)
	outside, err := NewPostgresEventStore(pool).ReadStream(ctx, "order-1", 1, 0)
	require.NoError(t, err)

	require.Len(t, inside, 1)
	assert.Equal(t, &inside[0], last)
	assert.Empty(t, outside, "events another connection reads before the commit")
}

// TestPostgresRefusesUnstorableValuesDirectly checks that Postgres itself refuses each listed value, bypassing the store's validators.
func TestPostgresRefusesUnstorableValuesDirectly(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	ctx := context.Background()
	insert := func(t *testing.T, stream string, e NewEvent, sqlstate string) {
		t.Helper()
		pool := pgContainer.NewPool(t)

		_, err := pool.Exec(ctx, `INSERT INTO events (id, stream, type, version, payload, metadata) VALUES ($1, $2, $3, 1, $4, $5)`,
			e.ID, stream, e.Type, e.Payload, e.Metadata)

		require.ErrorContains(t, err, sqlstate)
		var n int
		require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM events`).Scan(&n))
		assert.Zero(t, n, "rows in events after a refused insert")
	}

	t.Run("the unedited event is stored", func(t *testing.T) {
		pool := pgContainer.NewPool(t)

		_, err := pool.Exec(ctx, `INSERT INTO events (id, stream, type, version, payload, metadata) VALUES ($1, $2, $3, 1, $4, $5)`,
			"00000000-0000-0000-0000-000000000001", "order-abc", "OrderCreated", json.RawMessage(`{}`), json.RawMessage(nil))

		require.NoError(t, err)
	})
	for _, tc := range unstorableEvents() {
		t.Run(tc.name+" is refused by Postgres itself", func(t *testing.T) {
			insert(t, tc.stream, tc.event, "(SQLSTATE 22")
		})
	}
	for _, tc := range unstorableClaimKeys() {
		t.Run(tc.name+" is refused by Postgres itself", func(t *testing.T) {
			pool := pgContainer.NewPool(t)

			_, err := pool.Exec(ctx, `INSERT INTO event_claims (claim_key, stream) VALUES ($1, $2)`, tc.event.ClaimKey, tc.stream)

			require.ErrorContains(t, err, "(SQLSTATE 22")
		})
	}
	for _, tc := range unstorableNumbers() {
		t.Run(tc.name+" is refused by Postgres itself with 22003", func(t *testing.T) {
			insert(t, tc.stream, tc.event, "(SQLSTATE 22003)")
		})
	}
	t.Run("a clean stream name and category are read", func(t *testing.T) {
		pool := pgContainer.NewPool(t)
		var n int

		require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM events WHERE stream = $1`, "order-abc").Scan(&n))
		require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM events WHERE split_part(stream, '-', 1) = $1`, "order").Scan(&n))
	})
	for _, tc := range unstorableNames() {
		t.Run("a stream name holding "+tc.name+" is refused by Postgres itself", func(t *testing.T) {
			pool := pgContainer.NewPool(t)
			var n int

			err := pool.QueryRow(ctx, `SELECT count(*) FROM events WHERE stream = $1`, tc.stream).Scan(&n)

			require.ErrorContains(t, err, "(SQLSTATE 22")
		})
		t.Run("a category holding "+tc.name+" is refused by Postgres itself", func(t *testing.T) {
			pool := pgContainer.NewPool(t)
			var n int

			err := pool.QueryRow(ctx, `SELECT count(*) FROM events WHERE split_part(stream, '-', 1) = $1`, tc.category).Scan(&n)

			require.ErrorContains(t, err, "(SQLSTATE 22")
		})
	}
}

// TestPostgresStoresOneDigitNumbersAtTheCap checks that Postgres stores an array of one-digit numbers at the size cap.
func TestPostgresStoresOneDigitNumbersAtTheCap(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	ctx := context.Background()
	pool := pgContainer.NewPool(t)
	const id = "00000000-0000-0000-0000-000000000001"
	payload := "[" + strings.Repeat("0,", 16777214) + "0 ]"
	require.Len(t, payload, 33554432)

	_, err := pool.Exec(ctx, `INSERT INTO events (id, stream, type, version, payload, metadata) VALUES ($1, $2, $3, 1, $4, $5)`,
		id, "order-abc", "OrderCreated", json.RawMessage(payload), json.RawMessage(nil))

	require.NoError(t, err)
	var n int
	require.NoError(t, pool.QueryRow(ctx, `SELECT jsonb_array_length(payload) FROM events WHERE id = $1`, id).Scan(&n))
	assert.Equal(t, 16777215, n)
}

// TestPostgresPrintsEachNumberAtTheLengthTheValidatorCounts checks numberProblem's count against the length Postgres prints.
func TestPostgresPrintsEachNumberAtTheLengthTheValidatorCounts(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	ctx := context.Background()
	pool := pgContainer.NewPool(t)
	literals := append(storableNumbers(),
		`0`, `-0`, `0.0`, `-0.0`, `-0e-5`, `-0.00e1`, `0.0e-3`, `0e5`,
		`1`, `-1`, `7`, `123`, `-123`, `0.5`, `-0.5`, `1.50`, `-1.5`, `1.000e2`, `1e2`, `1E+2`, `1e-3`, `-1e-2`,
		`1e21`, `5e-324`, `1.7976931348623157e+308`, `-9223372036854775808`, `18446744073709551615`,
		`12.5e1`, `12.5e-1`, `0.00123`, `0.00123e3`, `100e-2`, `9.99e131070`, `-1.5e-16382`)
	for _, lit := range literals {
		name := lit
		if len(name) > 40 {
			name = fmt.Sprintf("%s... (%d bytes)", name[:12], len(name))
		}
		t.Run(name, func(t *testing.T) {
			var printed int64

			require.NoError(t, pool.QueryRow(ctx, `SELECT octet_length($1::jsonb::text)`, json.RawMessage(lit)).Scan(&printed))

			problem, counted := numberProblem(lit)
			require.Empty(t, problem)
			assert.Equal(t, printed, counted)
		})
	}
}

func TestMigrateUpIdempotent(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}

	// The container already has migrations applied by StartPostgres.
	// Running MigrateUp again should not error (ErrNoChange is swallowed).
	migrationsPath := FindMigrationsDir(t)
	err := MigrateUp(context.Background(), pgContainer.DSN, migrationsPath, nil)
	require.NoError(t, err)
}

// appNamedPool returns a pool whose sessions carry a unique application_name, and that name.
func appNamedPool(t *testing.T, prefix string) (*pgxpool.Pool, string) {
	t.Helper()
	return sessionPool(t, prefix, nil)
}

// sessionPool returns a pool whose sessions start with settings and a unique application_name, and that name.
func sessionPool(t *testing.T, prefix string, settings map[string]string) (*pgxpool.Pool, string) {
	t.Helper()
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	app := prefix + "-" + uuid.NewString()
	cfg, err := pgxpool.ParseConfig(pgContainer.DSN)
	require.NoError(t, err)
	cfg.ConnConfig.RuntimeParams["application_name"] = app
	for name, value := range settings {
		cfg.ConnConfig.RuntimeParams[name] = value
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool, app
}

// waitForAppLockWaiters polls until exactly n sessions named app wait on a lock, and returns their pids.
func waitForAppLockWaiters(t *testing.T, pool *pgxpool.Pool, app string, n int) []int32 {
	t.Helper()
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var pids []int32
	reads := 0
	for {
		var seen []int32
		err := pool.QueryRow(ctx,
			`SELECT coalesce(array_agg(pid ORDER BY pid), '{}') FROM pg_stat_activity
			 WHERE application_name = $1 AND wait_event_type = 'Lock'`, app).Scan(&seen)
		if err != nil && reads == 0 {
			t.Fatalf("after %s, no pg_stat_activity read for application_name %s succeeded; want %d session(s) waiting on a lock. The read returned: %v",
				time.Since(start).Round(time.Millisecond), app, n, err)
		}
		if err != nil {
			t.Fatalf("after %s, %d session(s) with application_name %s were waiting on a lock (pids %v); want %d. The last pg_stat_activity read returned: %v",
				time.Since(start).Round(time.Millisecond), len(pids), app, pids, n, err)
		}
		reads++
		pids = seen
		if len(pids) == n {
			return pids
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// receiveWithin returns the next value from ch, or fails the test naming what did not arrive.
func receiveWithin[T any](t *testing.T, ch <-chan T, bound time.Duration, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(bound):
		t.Fatalf("no result from %s arrived within %s", what, bound)
		var zero T
		return zero
	}
}

// appendResult is one racing append's event ID and what the append returned.
type appendResult struct {
	id  string
	err error
}

// String formats the result as its ID and the error's text.
func (r appendResult) String() string {
	return fmt.Sprintf("{%s: %v}", r.id, r.err)
}

func TestPostgresAppend_TwoAppendsPastThePreCheckGiveOneConcurrencyError(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	base := pgContainer.NewPool(t)
	racePool, app := appNamedPool(t, "heu1113-append")
	store := NewPostgresEventStore(racePool)
	const stream = "race-1"

	blocker, err := base.Begin(context.Background())
	require.NoError(t, err)
	t.Cleanup(func() { _ = blocker.Rollback(context.Background()) })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	_, err = blocker.Exec(ctx,
		`INSERT INTO events (id, stream, type, version, payload) VALUES ($1, $2, 'Blocker', 1, '{}')`,
		uuid.NewString(), stream)
	require.NoError(t, err)

	results := make(chan appendResult, 2)
	for _, id := range []string{"00000000-0000-0000-0000-0000000000a1", "00000000-0000-0000-0000-0000000000a2"} {
		go func() {
			err := store.Append(ctx, stream, 0, []NewEvent{{ID: id, Type: "Raced", Payload: json.RawMessage(`{}`)}})
			results <- appendResult{id: id, err: err}
		}()
	}
	waitForAppLockWaiters(t, base, app, 2)
	require.NoError(t, blocker.Rollback(ctx))

	var won, lost []appendResult
	for range 2 {
		r := receiveWithin(t, results, 10*time.Second,
			fmt.Sprintf("an append at expected version 0 (received so far: %v)", slices.Concat(won, lost)))
		if r.err == nil {
			won = append(won, r)
		} else {
			lost = append(lost, r)
		}
	}
	require.Len(t, won, 1, "appends that returned nil: %v; appends that returned an error: %v", won, lost)
	require.Len(t, lost, 1, "appends that returned nil: %v; appends that returned an error: %v", won, lost)
	var ce *ConcurrencyError
	require.ErrorAs(t, lost[0].err, &ce)
	assert.Equal(t, stream, ce.Stream)
	assert.Equal(t, int64(0), ce.ExpectedVersion)
	assert.Equal(t, int64(1), ce.ActualVersion)

	events, err := NewPostgresEventStore(base).ReadStream(ctx, stream, 0, 0)
	require.NoError(t, err)
	require.Len(t, events, 1, "events in %s after the race", stream)
	assert.Equal(t, won[0].id, events[0].ID)
	assert.Equal(t, int64(1), events[0].Version)
}

func TestPostgresAppend_LostVersionRaceReportsTheVersionReadAfterRollback(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	base := pgContainer.NewPool(t)
	pool, app := appNamedPool(t, "mlm1164-append")
	store := NewPostgresEventStore(pool)
	const stream = "race-1"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)

	blocker, err := base.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = blocker.Rollback(context.Background()) })
	blockerIDs := []string{uuid.NewString(), uuid.NewString()}
	for i, id := range blockerIDs {
		_, err = blocker.Exec(ctx,
			`INSERT INTO events (id, stream, type, version, payload) VALUES ($1, $2, 'Blocker', $3, '{}')`,
			id, stream, i+1)
		require.NoError(t, err)
	}

	result := make(chan error, 1)
	go func() {
		result <- store.Append(ctx, stream, 0, []NewEvent{{ID: "00000000-0000-0000-0000-0000000000c1", Type: "Raced", Payload: json.RawMessage(`{}`)}})
	}()
	waitForAppLockWaiters(t, base, app, 1)
	require.NoError(t, blocker.Commit(ctx))

	err = receiveWithin(t, result, 10*time.Second, "the append at expected version 0")
	var ce *ConcurrencyError
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, ConcurrencyError{Stream: stream, ExpectedVersion: 0, ActualVersion: 2}, *ce)

	events, err := NewPostgresEventStore(base).ReadStream(ctx, stream, 0, 0)
	require.NoError(t, err)
	require.Len(t, events, 2, "events in %s after the race", stream)
	for i, e := range events {
		assert.Equal(t, blockerIDs[i], e.ID)
		assert.Equal(t, int64(i+1), e.Version)
	}
}

func TestPostgresAppend_UnconditionalAppendLandsPastARowCommittedAtItsVersion(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	base := pgContainer.NewPool(t)
	pool, app := appNamedPool(t, "mlm1046-append")
	store := NewPostgresEventStore(pool)
	const (
		stream   = "race-1"
		appended = "00000000-0000-0000-0000-0000000000b1"
	)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)

	blocker, err := base.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = blocker.Rollback(context.Background()) })
	blockerID := uuid.NewString()
	_, err = blocker.Exec(ctx,
		`INSERT INTO events (id, stream, type, version, payload) VALUES ($1, $2, 'Blocker', 1, '{}')`,
		blockerID, stream)
	require.NoError(t, err)

	result := make(chan error, 1)
	go func() {
		result <- store.Append(ctx, stream, -1, []NewEvent{{ID: appended, Type: "Raced", Payload: json.RawMessage(`{}`)}})
	}()
	waitForAppLockWaiters(t, base, app, 1)
	require.NoError(t, blocker.Commit(ctx))

	require.NoError(t, receiveWithin(t, result, 10*time.Second, "the append at expected version -1"))
	events, err := NewPostgresEventStore(base).ReadStream(ctx, stream, 0, 0)
	require.NoError(t, err)
	require.Len(t, events, 2, "events in %s", stream)
	assert.Equal(t, blockerID, events[0].ID)
	assert.Equal(t, int64(1), events[0].Version)
	assert.Equal(t, appended, events[1].ID)
	assert.Equal(t, int64(2), events[1].Version)
}

func TestPostgresAppend_UnconditionalBatchLosingItsSecondInsertLandsWholeAfterTheWinner(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	base := pgContainer.NewPool(t)
	pool, app := appNamedPool(t, "mlm1046-batch")
	store := NewPostgresEventStore(pool)
	const (
		stream = "race-1"
		first  = "00000000-0000-0000-0000-0000000000d1"
		second = "00000000-0000-0000-0000-0000000000d2"
	)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)

	blocker, err := base.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = blocker.Rollback(context.Background()) })
	blockerID := uuid.NewString()
	_, err = blocker.Exec(ctx,
		`INSERT INTO events (id, stream, type, version, payload) VALUES ($1, $2, 'Blocker', 2, '{}')`,
		blockerID, stream)
	require.NoError(t, err)

	result := make(chan error, 1)
	go func() {
		result <- store.Append(ctx, stream, -1, []NewEvent{
			{ID: first, Type: "Raced", Payload: json.RawMessage(`{}`)},
			{ID: second, Type: "Raced", Payload: json.RawMessage(`{}`)},
		})
	}()
	waitForAppLockWaiters(t, base, app, 1)
	require.NoError(t, blocker.Commit(ctx))

	require.NoError(t, receiveWithin(t, result, 10*time.Second, "the two-event append at expected version -1"))
	events, err := NewPostgresEventStore(base).ReadStream(ctx, stream, 0, 0)
	require.NoError(t, err)
	require.Len(t, events, 3, "events in %s", stream)
	assert.Equal(t, []string{blockerID, first, second}, []string{events[0].ID, events[1].ID, events[2].ID})
	assert.Equal(t, []int64{2, 3, 4}, []int64{events[0].Version, events[1].Version, events[2].Version})
}

func TestPostgresVersionConflict_ReadsTheStreamsVersionAfterTheCallersContextEnds(t *testing.T) {
	store := newTestPostgresStore(t)
	const stream = "race-1"
	require.NoError(t, store.Append(context.Background(), stream, 0, []NewEvent{
		{ID: "00000000-0000-0000-0000-0000000000e1", Type: "Committed", Payload: json.RawMessage(`{}`)},
		{ID: "00000000-0000-0000-0000-0000000000e2", Type: "Committed", Payload: json.RawMessage(`{}`)},
	}))
	ended, cancel := context.WithCancel(context.Background())
	cancel()

	err := store.versionConflict(ended, stream, 0, 1)

	var ce *ConcurrencyError
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, ConcurrencyError{Stream: stream, ExpectedVersion: 0, ActualVersion: 2}, *ce)
}

func TestPostgresAppend_UnconditionalAppendWaitingOnARowReturnsWhenItsContextIsCancelled(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	base := pgContainer.NewPool(t)
	pool, app := appNamedPool(t, "mlm1046-cancel")
	store := NewPostgresEventStore(pool)
	const stream = "race-1"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)

	blocker, err := base.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = blocker.Rollback(context.Background()) })
	_, err = blocker.Exec(ctx,
		`INSERT INTO events (id, stream, type, version, payload) VALUES ($1, $2, 'Blocker', 1, '{}')`,
		uuid.NewString(), stream)
	require.NoError(t, err)

	appendCtx, cancelAppend := context.WithCancel(ctx)
	defer cancelAppend()
	result := make(chan error, 1)
	go func() {
		result <- store.Append(appendCtx, stream, -1, []NewEvent{{ID: "00000000-0000-0000-0000-0000000000f1", Type: "Raced", Payload: json.RawMessage(`{}`)}})
	}()
	waitForAppLockWaiters(t, base, app, 1)
	cancelAppend()

	err = receiveWithin(t, result, 10*time.Second, "the cancelled append at expected version -1")
	require.ErrorIs(t, err, context.Canceled)
	var ce *ConcurrencyError
	assert.False(t, errors.As(err, &ce), "the cancelled append returned a *ConcurrencyError: %v", err)
	require.NoError(t, blocker.Rollback(ctx))
	events, err := NewPostgresEventStore(base).ReadStream(ctx, stream, 0, 0)
	require.NoError(t, err)
	assert.Empty(t, events, "events in %s after the cancelled append and the blocker's rollback", stream)
}

func TestPostgresAppend_AStreamNameTooLongForTheIndexIsNotAVersionConflict(t *testing.T) {
	store := newTestPostgresStore(t)
	// Random, because Postgres compresses a repetitive name to fit the index.
	raw := make([]byte, 2250)
	_, err := rand.NewChaCha8([32]byte{}).Read(raw)
	require.NoError(t, err)
	stream := "long-" + base64.RawStdEncoding.EncodeToString(raw)

	for _, expected := range []int64{-1, 0} {
		t.Run(fmt.Sprintf("expected version %d", expected), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			err := store.Append(ctx, stream, expected, []NewEvent{{ID: uuid.NewString(), Type: "Refused", Payload: json.RawMessage(`{}`)}})

			assert.NoError(t, ctx.Err(), "the append's context when the append returned")
			var ce *ConcurrencyError
			assert.False(t, errors.As(err, &ce), "the append returned a *ConcurrencyError: %+v", ce)
			var pgErr *pgconn.PgError
			require.ErrorAs(t, err, &pgErr)
			assert.Equal(t, "54000", pgErr.Code, "SQLSTATE of the refusal")
			assert.Equal(t, "events_stream_version_key", pgErr.ConstraintName, "constraint the refusal names")
		})
	}
}
