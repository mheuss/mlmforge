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

// newRacingCases returns a store, its sessions' application name and a plain
// pool. The store's sessions default to isolation.
func newRacingCases(t *testing.T, isolation string) (*PostgresCases, string, *pgxpool.Pool) {
	t.Helper()
	_, plain := newTestCases(t)
	app := "mlm1314-" + uuid.NewString()
	cfg, err := pgxpool.ParseConfig(pgContainer.DSN)
	require.NoError(t, err)
	cfg.ConnConfig.RuntimeParams["default_transaction_isolation"] = isolation
	cfg.ConnConfig.RuntimeParams["application_name"] = app
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	var level string
	require.NoError(t, pool.QueryRow(context.Background(), "SHOW transaction_isolation").Scan(&level))
	require.Equal(t, isolation, level, "the default isolation of the racing sessions")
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
			s, app, plain := newRacingCases(t, "repeatable read")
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
		secondErr     string // what the second one's error contains, or empty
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
			s, app, plain := newRacingCases(t, "repeatable read")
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

func TestPostgresCases_APlacementAndItsRejectionAtOnceLeaveTheCaseOpen(t *testing.T) {
	placed, rejected := notice(EntryPlaced, 2), undone(3, 2)
	for name, tc := range map[string]struct {
		first, second CaseNotice
		blocker       string
		history       []CaseEntryKind
	}{
		"the placement first": {placed, rejected, `SELECT 1 FROM cases FOR UPDATE`, []CaseEntryKind{EntryTanked, EntryPlaced, EntryUndone}},
		"the rejection first": {rejected, placed, `LOCK TABLE cases IN ACCESS EXCLUSIVE MODE`, []CaseEntryKind{EntryTanked}},
	} {
		t.Run(name, func(t *testing.T) {
			s, app, plain := newRacingCases(t, "repeatable read")
			handleAll(t, s, notice(EntryTanked, 1))
			want := onlyOpen(t, s)
			blocker := held(t, plain, tc.blocker)
			first := start(t, func(ctx context.Context) error { return s.Handle(ctx, tc.first) })
			waitForLockWaiters(t, plain, app, 1)
			second := start(t, func(ctx context.Context) error { return s.Handle(ctx, tc.second) })
			waitForLockWaiters(t, plain, app, 2)

			require.NoError(t, blocker.Rollback(context.Background()))

			require.NoError(t, <-first)
			require.NoError(t, <-second)
			assert.Equal(t, want, onlyOpen(t, s))
			_, entries, err := s.Get(context.Background(), want.ID)
			require.NoError(t, err)
			assert.Equal(t, tc.history, kinds(entries))
		})
	}
}

func TestPostgresCases_AWithdrawalReadsTheClockAfterItHoldsTheCase(t *testing.T) {
	s, app, plain := newRacingCases(t, "repeatable read")
	ctx := context.Background()
	handleAll(t, s, notice(EntryRefused, 1))
	id := onlyOpen(t, s).ID
	blocker := held(t, plain, `SELECT 1 FROM cases WHERE id = $1 FOR UPDATE`, id)
	var got Case
	done := start(t, func(ctx context.Context) (err error) {
		got, err = s.Withdraw(ctx, id, withdrawingAdmin, "r")
		return err
	})
	waitForLockWaiters(t, plain, app, 1)
	var waiting time.Time
	require.NoError(t, plain.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&waiting))

	require.NoError(t, blocker.Rollback(ctx))

	require.NoError(t, <-done)
	assert.False(t, got.ClosedAt.Before(waiting), "closed at %s; it was still waiting at %s", got.ClosedAt, waiting)
}

func TestPostgresCases_GetReadsTheCaseAndItsHistoryFromOneSnapshot(t *testing.T) {
	s, app, plain := newRacingCases(t, "read committed")
	ctx := context.Background()
	handleAll(t, s, notice(EntryRefused, 1))
	id := onlyOpen(t, s).ID
	blocker := held(t, plain, `LOCK TABLE case_entries IN ACCESS EXCLUSIVE MODE`)
	var c Case
	var entries []CaseEntry
	done := start(t, func(ctx context.Context) (err error) {
		c, entries, err = s.Get(ctx, id)
		return err
	})
	waitForLockWaiters(t, plain, app, 1)

	_, err := blocker.Exec(ctx, `INSERT INTO case_entries (case_id, user_id, kind, happened_at, actor_type, actor_id, reason)
		VALUES ($1, $2, 'withdrawn', now(), 'admin', 'a', 'r')`, id, userN(1))
	require.NoError(t, err)
	_, err = blocker.Exec(ctx, `UPDATE cases SET closed_at = now(), outcome = 'withdrawn' WHERE id = $1`, id)
	require.NoError(t, err)
	require.NoError(t, blocker.Commit(ctx))

	require.NoError(t, <-done)
	assert.Empty(t, c.Outcome)
	assert.Equal(t, []CaseEntryKind{EntryRefused}, kinds(entries))
}

func TestPostgresCases_AChangeStopsWaitingWhenItsContextEnds(t *testing.T) {
	for name, change := range map[string]func(ctx context.Context, s *PostgresCases, id string) error{
		"a notice": func(ctx context.Context, s *PostgresCases, _ string) error {
			return s.Handle(ctx, notice(EntryRefused, 2))
		},
		"a withdrawal": func(ctx context.Context, s *PostgresCases, id string) error {
			_, err := s.Withdraw(ctx, id, withdrawingAdmin, "r")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, app, plain := newRacingCases(t, "repeatable read")
			handleAll(t, s, notice(EntryRefused, 1))
			id := onlyOpen(t, s).ID
			held(t, plain, `SELECT 1 FROM cases WHERE id = $1 FOR UPDATE`, id)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := start(t, func(context.Context) error { return change(ctx, s, id) })
			waitForLockWaiters(t, plain, app, 1)

			cancel()

			select {
			case err := <-done:
				require.ErrorIs(t, err, context.Canceled)
			case <-time.After(10 * time.Second):
				t.Fatal("the change had not returned 10s after its context ended")
			}
			// The count can drop after the change returns.
			assert.Eventually(t, func() bool { return s.pool.Stat().AcquiredConns() == 0 }, 10*time.Second, 5*time.Millisecond,
				"connections still in use")
		})
	}
}
