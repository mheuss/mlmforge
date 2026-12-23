package operations

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newRacingCases returns a store whose sessions default to REPEATABLE READ and
// share an application name, that name, and a plain pool.
func newRacingCases(t *testing.T) (*PostgresCases, string, *pgxpool.Pool) {
	t.Helper()
	_, plain := newTestCases(t)
	app := "mlm1314-" + uuid.NewString()
	cfg, err := pgxpool.ParseConfig(pgContainer.DSN)
	require.NoError(t, err)
	cfg.ConnConfig.RuntimeParams["default_transaction_isolation"] = "repeatable read"
	cfg.ConnConfig.RuntimeParams["application_name"] = app
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	var level string
	require.NoError(t, pool.QueryRow(context.Background(), "SHOW transaction_isolation").Scan(&level))
	require.Equal(t, "repeatable read", level, "the default isolation of the racing sessions")
	return NewPostgresCases(pool), app, plain
}

// waitForLockWaiters polls until n sessions named app wait on a lock.
func waitForLockWaiters(t *testing.T, plain *pgxpool.Pool, app string, n int) {
	t.Helper()
	seen := -1
	require.Eventually(t, func() bool {
		err := plain.QueryRow(context.Background(), `SELECT count(*) FROM pg_stat_activity
			WHERE application_name = $1 AND wait_event_type = 'Lock'`, app).Scan(&seen)
		return err == nil && seen == n
	}, 10*time.Second, 5*time.Millisecond, "sessions waiting on a lock: want %d", n)
}

// held begins a transaction on plain, runs sql in it, and returns it open.
func held(t *testing.T, plain *pgxpool.Pool, sql string, args ...any) pgx.Tx {
	t.Helper()
	tx, err := plain.Begin(context.Background())
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	_, err = tx.Exec(context.Background(), sql, args...)
	require.NoError(t, err)
	return tx
}

// start runs change in the background and returns where its error arrives.
func start(t *testing.T, change func(ctx context.Context) error) <-chan error {
	t.Helper()
	ctx := t.Context()
	done := make(chan error, 1)
	go func() { done <- change(ctx) }()
	return done
}

func TestPostgresCases_TwoCopiesOfOneNoticeAtOnceLeaveOneEntry(t *testing.T) {
	for _, kind := range []CaseEntryKind{EntryTanked, EntryRefused} {
		t.Run(string(kind), func(t *testing.T) {
			s, app, plain := newRacingCases(t)
			n := notice(kind, 1)
			// An uncommitted open case for the same person holds both copies at their insert.
			blocker := held(t, plain, openCaseSQL, CaseTank, n.TreeID, n.UserID, "", n.EnrolledAt, "", n.Since, eventN(9), 9)
			copyOf := func(ctx context.Context) error { return s.Handle(ctx, n) }
			first, second := start(t, copyOf), start(t, copyOf)
			waitForLockWaiters(t, plain, app, 2)

			require.NoError(t, blocker.Rollback(context.Background()))

			require.NoError(t, <-first)
			require.NoError(t, <-second)
			_, entries, err := s.Get(context.Background(), onlyOpen(t, s).ID)
			require.NoError(t, err)
			assert.Equal(t, []CaseEntryKind{kind}, kinds(entries))
		})
	}
}

func TestPostgresCases_AChangeThatWaitsForAnotherSeesWhatItLeft(t *testing.T) {
	type change func(s *PostgresCases, id string) func(ctx context.Context) error
	withdraw := func(s *PostgresCases, id string) func(ctx context.Context) error {
		return func(ctx context.Context) error {
			_, err := s.Withdraw(ctx, id, withdrawingAdmin, "wrong person")
			return err
		}
	}
	handle := func(kind CaseEntryKind) change {
		return func(s *PostgresCases, _ string) func(ctx context.Context) error {
			return func(ctx context.Context) error { return s.Handle(ctx, notice(kind, 2)) }
		}
	}
	for name, tc := range map[string]struct {
		first, second change
		secondErr     string // what the second one's error ends with, or empty
		outcome       CaseOutcome
		history       []CaseEntryKind
		open          int
	}{
		"a withdrawal, then a refusal": {withdraw, handle(EntryRefused), "", CaseWithdrawn, []CaseEntryKind{EntryRefused, EntryWithdrawn}, 1},
		"a refusal, then a withdrawal": {handle(EntryRefused), withdraw, "", CaseWithdrawn, []CaseEntryKind{EntryRefused, EntryRefused, EntryWithdrawn}, 0},
		"a placement, then a withdrawal": {handle(EntryPlaced), withdraw, "the case is closed as placed", CasePlaced,
			[]CaseEntryKind{EntryRefused, EntryPlaced}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			s, app, plain := newRacingCases(t)
			handleAll(t, s, notice(EntryRefused, 1))
			id := onlyOpen(t, s).ID
			blocker := held(t, plain, `SELECT 1 FROM cases WHERE id = $1 FOR UPDATE`, id)
			first := start(t, tc.first(s, id))
			waitForLockWaiters(t, plain, app, 1)
			second := start(t, tc.second(s, id))
			waitForLockWaiters(t, plain, app, 2)

			require.NoError(t, blocker.Rollback(context.Background()))

			require.NoError(t, <-first)
			if err := <-second; tc.secondErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.secondErr)
			}
			c, entries, err := s.Get(context.Background(), id)
			require.NoError(t, err)
			assert.Equal(t, tc.outcome, c.Outcome)
			assert.Equal(t, tc.history, kinds(entries))
			assert.Len(t, openCases(t, s), tc.open)
		})
	}
}
