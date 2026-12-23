package platform

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testSubscriber = "test-subscriber"

// savedPosition returns the test subscriber's saved position and whether a run has finished.
func savedPosition(t *testing.T, pool *pgxpool.Pool) (position int64, finished bool) {
	t.Helper()
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT position, last_finished_at IS NOT NULL FROM event_subscriptions WHERE subscriber = $1`, testSubscriber).
		Scan(&position, &finished))
	return position, finished
}

// parkedRows returns the test subscriber's parked rows as "key@position state last_error", in position order.
func parkedRows(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		`SELECT trim(ordering_key || '@' || position || ' ' || state || ' ' || last_error)
		 FROM event_deliveries_parked WHERE subscriber = $1 ORDER BY position`, testSubscriber)
	require.NoError(t, err)
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return got
}

// startedState returns a delivery state over a truncated database, with the test subscriber's row created.
func startedState(t *testing.T) (*deliveryState, *pgxpool.Pool) {
	t.Helper()
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	pool := pgContainer.NewPool(t)
	s := &deliveryState{pool: pool}
	position, err := s.start(context.Background(), testSubscriber)
	require.NoError(t, err)
	require.Equal(t, int64(0), position)
	return s, pool
}

// parkedAt returns a parked event on key "a".
func parkedAt(position int64, state ParkedState, lastError string) *ParkedEvent {
	return &ParkedEvent{EventID: uuid.NewString(), Key: "a", Position: position, State: state, LastError: lastError}
}

func TestDeliveryState_StartKeepsAnExistingPosition(t *testing.T) {
	s, pool := startedState(t)
	ctx := context.Background()
	require.NoError(t, s.advance(ctx, testSubscriber, 0, 7, nil))

	position, err := s.start(ctx, testSubscriber)

	require.NoError(t, err)
	assert.Equal(t, int64(7), position)
	saved, finished := savedPosition(t, pool)
	assert.Equal(t, int64(7), saved)
	assert.False(t, finished, "last_finished_at is set")
}

func TestDeliveryState_FinishSetsTheTime(t *testing.T) {
	s, pool := startedState(t)

	require.NoError(t, s.finish(context.Background(), testSubscriber))

	_, finished := savedPosition(t, pool)
	assert.True(t, finished, "last_finished_at is null")
}

func TestDeliveryState_AdvanceFromAStalePositionSavesNothing(t *testing.T) {
	s, pool := startedState(t)
	ctx := context.Background()
	require.NoError(t, s.advance(ctx, testSubscriber, 0, 5, nil))

	err := s.advance(ctx, testSubscriber, 0, 1, parkedAt(1, ParkedFailed, "boom"))

	require.ErrorIs(t, err, ErrDeliveryOvertaken)
	position, _ := savedPosition(t, pool)
	assert.Equal(t, int64(5), position)
	assert.Empty(t, parkedRows(t, pool))
}

func TestDeliveryState_AFailedParkLeavesThePositionWhereItWas(t *testing.T) {
	s, pool := startedState(t)
	ctx := context.Background()
	parked := parkedAt(1, ParkedFailed, "boom")
	require.NoError(t, s.advance(ctx, testSubscriber, 0, 1, parked))

	// Parking the same event twice is the failure this test needs.
	err := s.advance(ctx, testSubscriber, 1, 2, parked)

	require.ErrorContains(t, err, "park event "+parked.EventID)
	position, _ := savedPosition(t, pool)
	assert.Equal(t, int64(1), position)
}

func TestDeliveryState_OpenListsUnresolvedRowsByKeyThenPosition(t *testing.T) {
	s, _ := startedState(t)
	ctx := context.Background()
	b := &ParkedEvent{EventID: uuid.NewString(), Key: "b", Position: 1, State: ParkedNotReady}
	a2, a3, a4 := parkedAt(2, ParkedFailed, "boom"), parkedAt(3, ParkedBlocked, ""), parkedAt(4, ParkedBlocked, "")
	for i, p := range []*ParkedEvent{b, a2, a3, a4} {
		require.NoError(t, s.advance(ctx, testSubscriber, int64(i), int64(i+1), p))
	}
	require.NoError(t, s.recordRetry(ctx, testSubscriber, a3.EventID, ParkedResolved, ""))

	open, err := s.open(ctx, testSubscriber)

	require.NoError(t, err)
	assert.Equal(t, []ParkedEvent{*a2, *a4, *b}, open)
}

func TestDeliveryState_RecordRetry(t *testing.T) {
	tests := []struct {
		name  string
		state ParkedState
		text  string
		want  string
	}{
		{"failed replaces the text", ParkedFailed, "second", "a@1 failed second"},
		{"not ready keeps the text", ParkedNotReady, "", "a@1 not_ready first"},
		{"resolved keeps the text", ParkedResolved, "", "a@1 resolved first"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s, pool := startedState(t)
			ctx := context.Background()
			parked := parkedAt(1, ParkedFailed, "first")
			require.NoError(t, s.advance(ctx, testSubscriber, 0, 1, parked))

			require.NoError(t, s.recordRetry(ctx, testSubscriber, parked.EventID, tc.state, tc.text))

			assert.Equal(t, []string{tc.want}, parkedRows(t, pool))
		})
	}

	t.Run("a resolved row is refused and kept", func(t *testing.T) {
		s, pool := startedState(t)
		ctx := context.Background()
		parked := parkedAt(1, ParkedNotReady, "")
		require.NoError(t, s.advance(ctx, testSubscriber, 0, 1, parked))
		require.NoError(t, s.recordRetry(ctx, testSubscriber, parked.EventID, ParkedResolved, ""))

		err := s.recordRetry(ctx, testSubscriber, parked.EventID, ParkedFailed, "late")

		require.ErrorIs(t, err, ErrDeliveryOvertaken)
		assert.Equal(t, []string{"a@1 resolved"}, parkedRows(t, pool))
	})
}

func TestDeliveryState_OneSubscriberDoesNotTouchAnother(t *testing.T) {
	s, pool := startedState(t)
	ctx := context.Background()
	const other = "another-subscriber"
	_, err := s.start(ctx, other)
	require.NoError(t, err)
	parked := parkedAt(1, ParkedFailed, "boom")
	require.NoError(t, s.advance(ctx, testSubscriber, 0, 1, parked))
	require.NoError(t, s.advance(ctx, other, 0, 1, parked))

	require.NoError(t, s.advance(ctx, other, 1, 2, nil))
	require.NoError(t, s.recordRetry(ctx, other, parked.EventID, ParkedResolved, ""))
	require.NoError(t, s.finish(ctx, other))

	position, finished := savedPosition(t, pool)
	assert.Equal(t, int64(1), position)
	assert.False(t, finished, "last_finished_at is set")
	open, err := s.open(ctx, testSubscriber)
	require.NoError(t, err)
	assert.Equal(t, []ParkedEvent{*parked}, open)
	open, err = s.open(ctx, other)
	require.NoError(t, err)
	assert.Empty(t, open)
	for subscriber, want := range map[string]int64{testSubscriber: 1, other: 2} {
		position, err := s.start(ctx, subscriber)
		require.NoError(t, err)
		assert.Equal(t, want, position, "position returned for %s", subscriber)
	}
}

func TestDeliveryState_StartAndFinishQueuedBehindAnotherRunSucceed(t *testing.T) {
	tests := []struct {
		name   string
		exists bool
		other  string
		queued func(ctx context.Context, s *deliveryState) error
	}{
		{"start", false, `INSERT INTO event_subscriptions (subscriber, position) VALUES ($1, 5)`, func(ctx context.Context, s *deliveryState) error {
			_, err := s.start(ctx, testSubscriber)
			return err
		}},
		{"finish", true, `UPDATE event_subscriptions SET position = 5 WHERE subscriber = $1`, func(ctx context.Context, s *deliveryState) error {
			return s.finish(ctx, testSubscriber)
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			onEachIsolation(t, func(t *testing.T, base *pgxpool.Pool, isolation string) {
				ctx := t.Context()
				if tc.exists {
					_, err := (&deliveryState{pool: base}).start(ctx, testSubscriber)
					require.NoError(t, err)
				}
				pool, app := isolationPool(t, isolation)
				other, err := base.Begin(ctx)
				require.NoError(t, err)
				t.Cleanup(func() { _ = other.Rollback(context.Background()) })
				_, err = other.Exec(ctx, tc.other, testSubscriber)
				require.NoError(t, err)

				done := make(chan error, 1)
				go func() { done <- tc.queued(ctx, &deliveryState{pool: pool}) }()
				waitForAppLockWaiters(t, base, app, 1)
				require.NoError(t, other.Commit(ctx))

				require.NoError(t, receiveWithin(t, done, 10*time.Second, "the queued call"))
				position, finished := savedPosition(t, base)
				assert.Equal(t, int64(5), position)
				assert.Equal(t, tc.name == "finish", finished, "whether last_finished_at is set")
			})
		})
	}
}

func TestDeliveryState_AdvanceParksAtTheNewPosition(t *testing.T) {
	s, pool := startedState(t)

	require.NoError(t, s.advance(context.Background(), testSubscriber, 0, 3, parkedAt(9, ParkedNotReady, "")))

	assert.Equal(t, []string{"a@3 not_ready"}, parkedRows(t, pool))
}

func TestDeliveryState_ACallQueuedBehindANewerSaveIsOvertaken(t *testing.T) {
	parked := parkedAt(1, ParkedFailed, "first")
	tests := []struct {
		name  string
		newer string
		stale func(ctx context.Context, s *deliveryState) error
	}{
		{"advance", `UPDATE event_subscriptions SET position = 5`, func(ctx context.Context, s *deliveryState) error {
			return s.advance(ctx, testSubscriber, 1, 2, nil)
		}},
		{"recordRetry", `UPDATE event_deliveries_parked SET state = 'resolved', resolved_at = clock_timestamp()`, func(ctx context.Context, s *deliveryState) error {
			return s.recordRetry(ctx, testSubscriber, parked.EventID, ParkedFailed, "late")
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			onEachIsolation(t, func(t *testing.T, base *pgxpool.Pool, isolation string) {
				ctx := t.Context()
				setup := &deliveryState{pool: base}
				_, err := setup.start(ctx, testSubscriber)
				require.NoError(t, err)
				require.NoError(t, setup.advance(ctx, testSubscriber, 0, 1, parked))
				pool, app := isolationPool(t, isolation)
				newer, err := base.Begin(ctx)
				require.NoError(t, err)
				t.Cleanup(func() { _ = newer.Rollback(context.Background()) })
				_, err = newer.Exec(ctx, tc.newer)
				require.NoError(t, err)

				done := make(chan error, 1)
				go func() { done <- tc.stale(ctx, &deliveryState{pool: pool}) }()
				waitForAppLockWaiters(t, base, app, 1)
				require.NoError(t, newer.Commit(ctx))

				require.ErrorIs(t, receiveWithin(t, done, 10*time.Second, "the queued call"), ErrDeliveryOvertaken)
			})
		})
	}
}

func TestDeliveryState_AdvanceParksInsideItsTransaction(t *testing.T) {
	_, base := startedState(t)
	cfg := base.Config()
	cfg.MaxConns = 1
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	defer pool.Close()

	// With one connection, a park sent outside the transaction would wait until ctx ends.
	require.NoError(t, (&deliveryState{pool: pool}).advance(ctx, testSubscriber, 0, 1, parkedAt(1, ParkedFailed, "boom")))
}

func TestParkedEventsTable_HasAResolvedTimeOnlyWhenResolved(t *testing.T) {
	_, pool := startedState(t)
	tests := []struct {
		state    ParkedState
		resolved bool
		refused  bool
	}{
		{ParkedFailed, false, false},
		{ParkedFailed, true, true},
		{ParkedResolved, true, false},
		{ParkedResolved, false, true},
	}
	for _, tc := range tests {
		t.Run(fmt.Sprintf("%s with a resolved time %t", tc.state, tc.resolved), func(t *testing.T) {
			_, err := pool.Exec(context.Background(), `INSERT INTO event_deliveries_parked
				(subscriber, event_id, ordering_key, position, state, last_error, resolved_at)
				VALUES ($1, $2, 'a', 1, $3, '', CASE WHEN $4::boolean THEN clock_timestamp() END)`,
				testSubscriber, uuid.NewString(), tc.state, tc.resolved)

			if tc.refused {
				require.ErrorContains(t, err, "violates check constraint")
				return
			}
			require.NoError(t, err)
		})
	}
}
