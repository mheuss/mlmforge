package platform

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// claimEvent returns a new event that claims key.
func claimEvent(key string) NewEvent {
	e := testEvent()
	e.ClaimKey = key
	return e
}

// testClaims checks that one stream at a time can hold a claim key.
func testClaims(t *testing.T, newStore func(t *testing.T) EventStore) {
	ctx := context.Background()
	requireStreamLen := func(t *testing.T, s EventStore, stream string, want int) {
		t.Helper()
		got, err := s.ReadStream(ctx, stream, 1, 0)
		require.NoError(t, err)
		require.Len(t, got, want, "events in %s", stream)
	}

	t.Run("a key another stream holds is refused and nothing is written", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.Append(ctx, "tree-1", 0, []NewEvent{claimEvent("structure:1")}))

		err := s.Append(ctx, "board-1", 0, []NewEvent{testEvent(), claimEvent("structure:1")})

		var taken *ClaimTakenError
		require.ErrorAs(t, err, &taken)
		assert.Equal(t, ClaimTakenError{Key: "structure:1", Stream: "tree-1"}, *taken)
		assert.EqualError(t, taken, `eventstore: claim key "structure:1" is held by stream "tree-1"`)
		requireStreamLen(t, s, "board-1", 0)
	})

	t.Run("the stream that holds a key can claim it again", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.Append(ctx, "tree-1", 0, []NewEvent{claimEvent("structure:1")}))

		require.NoError(t, s.Append(ctx, "tree-1", 1, []NewEvent{claimEvent("structure:1")}))

		requireStreamLen(t, s, "tree-1", 2)
	})

	t.Run("two keys are two claims", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.Append(ctx, "tree-1", 0, []NewEvent{claimEvent("structure:1")}))

		require.NoError(t, s.Append(ctx, "board-2", 0, []NewEvent{claimEvent("structure:2")}))
		require.NoError(t, s.Append(ctx, "board-1", 0, []NewEvent{claimEvent("other:1")}))
	})

	t.Run("an append refused after its claim leaves the key free", func(t *testing.T) {
		s := newStore(t)
		saved := testEvent()
		require.NoError(t, s.Append(ctx, "order-1", 0, []NewEvent{saved}))
		repeated := saved
		repeated.ClaimKey = "structure:1"

		var duplicate *DuplicateEventIDError
		require.ErrorAs(t, s.Append(ctx, "tree-1", 0, []NewEvent{repeated}), &duplicate)

		require.NoError(t, s.Append(ctx, "board-1", 0, []NewEvent{claimEvent("structure:1")}))
	})

	t.Run("a stale expected version is reported before a held key", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.Append(ctx, "tree-1", 0, []NewEvent{claimEvent("structure:1")}))
		require.NoError(t, s.Append(ctx, "board-1", 0, []NewEvent{testEvent()}))

		err := s.Append(ctx, "board-1", 0, []NewEvent{claimEvent("structure:1")})

		var conflict *ConcurrencyError
		require.ErrorAs(t, err, &conflict)
	})

	t.Run("a held key is reported before a repeated event ID", func(t *testing.T) {
		s := newStore(t)
		held := claimEvent("structure:1")
		require.NoError(t, s.Append(ctx, "tree-1", 0, []NewEvent{held}))

		err := s.Append(ctx, "board-1", 0, []NewEvent{held})

		var taken *ClaimTakenError
		require.ErrorAs(t, err, &taken)
	})

	t.Run("an append with two claim keys is refused and nothing is written", func(t *testing.T) {
		s := newStore(t)

		err := s.Append(ctx, "tree-1", 0, []NewEvent{claimEvent("structure:1"), testEvent(), claimEvent("structure:2")})

		require.ErrorIs(t, err, ErrInvalidEvent)
		require.ErrorContains(t, err, `event at index 2 has ClaimKey "structure:2", and an earlier event has "structure:1"; an append takes one`)
		requireStreamLen(t, s, "tree-1", 0)
		require.NoError(t, s.Append(ctx, "board-1", 0, []NewEvent{claimEvent("structure:1")}), "the first key after the refusal")
	})

	t.Run("an append with one claim key twice is refused and nothing is written", func(t *testing.T) {
		s := newStore(t)

		err := s.Append(ctx, "tree-1", 0, []NewEvent{claimEvent("structure:1"), claimEvent("structure:1")})

		require.ErrorIs(t, err, ErrInvalidEvent)
		requireStreamLen(t, s, "tree-1", 0)
	})

	t.Run("the longest key is accepted", func(t *testing.T) {
		s := newStore(t)

		require.NoError(t, s.Append(ctx, "tree-1", 0, []NewEvent{claimEvent(strings.Repeat("k", 255))}))
	})
}

func TestMemoryEventStore_Claims(t *testing.T) {
	testClaims(t, func(*testing.T) EventStore { return NewMemoryEventStore() })
}

func TestPostgresEventStore_Claims(t *testing.T) {
	testClaims(t, func(t *testing.T) EventStore { return newTestPostgresStore(t) })
}

// openClaim takes key for stream in a transaction that stays open, holding the shared append lock.
func openClaim(t *testing.T, base *pgxpool.Pool, key, stream string) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	tx, err := base.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	_, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared($1, 0)`, AppendLockNamespace)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `INSERT INTO event_claims (claim_key, stream) VALUES ($1, $2)`, key, stream)
	require.NoError(t, err)
	return tx
}

// startClaim appends one event that claims key to stream in the background and returns where its error arrives.
func startClaim(t *testing.T, pool *pgxpool.Pool, key, stream string) <-chan error {
	t.Helper()
	ctx := t.Context()
	done := make(chan error, 1)
	go func() { done <- NewPostgresEventStore(pool).Append(ctx, stream, 0, []NewEvent{claimEvent(key)}) }()
	return done
}

func TestPostgresAppend_AClaimThatWaitsLosesWhenTheFirstCommits(t *testing.T) {
	onEachIsolation(t, func(t *testing.T, base *pgxpool.Pool, isolation string) {
		pool, app := isolationPool(t, isolation)
		first := openClaim(t, base, "structure:1", "tree-1")

		done := startClaim(t, pool, "structure:1", "board-1")
		waitForAppLockWaiters(t, base, app, 1)
		require.NoError(t, first.Commit(context.Background()))

		var taken *ClaimTakenError
		require.ErrorAs(t, receiveWithin(t, done, 10*time.Second, "the waiting claim"), &taken)
		assert.Equal(t, ClaimTakenError{Key: "structure:1", Stream: "tree-1"}, *taken)
		stored, err := NewPostgresEventStore(base).ReadStream(context.Background(), "board-1", 1, 0)
		require.NoError(t, err)
		assert.Empty(t, stored)
	})
}

func TestPostgresAppend_AClaimThatWaitsWinsWhenTheFirstRollsBack(t *testing.T) {
	onEachIsolation(t, func(t *testing.T, base *pgxpool.Pool, isolation string) {
		ctx := context.Background()
		pool, app := isolationPool(t, isolation)
		first := openClaim(t, base, "structure:1", "tree-1")

		done := startClaim(t, pool, "structure:1", "board-1")
		waitForAppLockWaiters(t, base, app, 1)
		require.NoError(t, first.Rollback(ctx))

		require.NoError(t, receiveWithin(t, done, 10*time.Second, "the waiting claim"))
		var holder string
		require.NoError(t, base.QueryRow(ctx, `SELECT stream FROM event_claims WHERE claim_key = 'structure:1'`).Scan(&holder))
		assert.Equal(t, "board-1", holder)
	})
}

func TestPostgresAppend_AnUnconditionalAppendThatRetriesKeepsItsClaim(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	ctx := context.Background()
	base := pgContainer.NewPool(t)
	pool, app := appNamedPool(t, "mlm1346-retry")
	first, err := base.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = first.Rollback(ctx) })
	_, err = first.Exec(ctx, `INSERT INTO events (id, stream, type, version, payload) VALUES (gen_random_uuid(), 'tree-1', 'First', 1, '{}')`)
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() {
		done <- NewPostgresEventStore(pool).Append(t.Context(), "tree-1", -1, []NewEvent{claimEvent("structure:1")})
	}()
	waitForAppLockWaiters(t, base, app, 1)
	require.NoError(t, first.Commit(ctx))

	require.NoError(t, receiveWithin(t, done, 10*time.Second, "the append at expected version -1"))
	stored, err := NewPostgresEventStore(base).ReadStream(ctx, "tree-1", 1, 0)
	require.NoError(t, err)
	assert.Len(t, stored, 2)
	var holder string
	require.NoError(t, base.QueryRow(ctx, `SELECT stream FROM event_claims WHERE claim_key = 'structure:1'`).Scan(&holder))
	assert.Equal(t, "tree-1", holder)
}

func TestPostgresAppend_TwoClaimsOfOneKeyByOneStreamGiveOneConcurrencyError(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	base := pgContainer.NewPool(t)
	pool, app := appNamedPool(t, "mlm1346")
	blocker := openClaim(t, base, "structure:1", "tree-1")

	first := startClaim(t, pool, "structure:1", "tree-1")
	second := startClaim(t, pool, "structure:1", "tree-1")
	waitForAppLockWaiters(t, base, app, 2)
	require.NoError(t, blocker.Rollback(context.Background()))

	errs := []error{
		receiveWithin(t, first, 10*time.Second, "the first claim"),
		receiveWithin(t, second, 10*time.Second, "the second claim"),
	}
	if errs[0] != nil {
		errs[0], errs[1] = errs[1], errs[0]
	}
	require.NoError(t, errs[0])
	var conflict *ConcurrencyError
	require.ErrorAs(t, errs[1], &conflict)
}

func TestPostgresAppend_AWaitingClaimAndSafePositionBothFinish(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	ctx := context.Background()
	base := pgContainer.NewPool(t)
	claimPool, claimApp := appNamedPool(t, "mlm1346-claim")
	runPool, runApp := appNamedPool(t, "mlm1346-run")
	queuedPool, queuedApp := appNamedPool(t, "mlm1346-queued")
	first := openClaim(t, base, "structure:1", "tree-1")

	waiting := startClaim(t, claimPool, "structure:1", "board-1")
	waitForAppLockWaiters(t, base, claimApp, 1)
	run := startSafePosition(t, runPool)
	waitForAppLockWaiters(t, base, runApp, 1)
	queued := startClaim(t, queuedPool, "structure:1", "streamline-1")
	waitForAppLockWaiters(t, base, queuedApp, 1)
	_, err := first.Exec(ctx, `INSERT INTO events (id, stream, type, version, payload) VALUES (gen_random_uuid(), 'tree-1', 'Holder', 1, '{}')`)
	require.NoError(t, err, "the first claim's insert while the others wait")
	require.NoError(t, first.Commit(ctx))

	var taken *ClaimTakenError
	require.ErrorAs(t, receiveWithin(t, waiting, 10*time.Second, "the waiting claim"), &taken)
	safe := receiveWithin(t, run, 10*time.Second, "SafePosition")
	require.NoError(t, safe.err)
	assert.Equal(t, int64(1), safe.position)
	taken = nil
	require.ErrorAs(t, receiveWithin(t, queued, 10*time.Second, "the claim queued behind SafePosition"), &taken)
	assert.Equal(t, "tree-1", taken.Stream)
}
