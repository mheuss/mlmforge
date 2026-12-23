package platform

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recorder is a subscriber's Handle that lists each event it is given and answers with respond.
type recorder struct {
	seen    []string // "stream@position", in the order received
	respond func(e Event) error
}

func (r *recorder) handle(_ context.Context, e Event) error {
	r.seen = append(r.seen, fmt.Sprintf("%s@%d", e.Stream, e.GlobalPosition))
	if r.respond == nil {
		return nil
	}
	return r.respond(e)
}

// subscriber returns the test subscriber over tree events, handled by r.
func (r *recorder) subscriber() Subscriber {
	return Subscriber{Name: testSubscriber, Categories: []string{"tree"}, Handle: r.handle}
}

// refuseStream answers err for events on stream and nil for the rest.
func refuseStream(stream string, err error) func(Event) error {
	return func(e Event) error {
		if e.Stream == stream {
			return err
		}
		return nil
	}
}

// newTestDeliverer returns a deliverer over a truncated database, its store and its pool.
func newTestDeliverer(t *testing.T) (*Deliverer, *PostgresEventStore, *pgxpool.Pool) {
	t.Helper()
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	pool := countedPool(t, pgContainer.NewPool(t))
	store := NewPostgresEventStore(pool)
	return NewDeliverer(store, pool, pgContainer.DSN), store, pool
}

func TestDeliverer_DeliversEachMatchingEventOnceInOrder(t *testing.T) {
	d, store, pool := newTestDeliverer(t)
	appendTestEvents(t, store, "tree-a", "order-a", "tree-b", "tree-a", "order-b")
	r := &recorder{}

	report, err := d.Run(context.Background(), r.subscriber())

	require.NoError(t, err)
	require.NoError(t, report.ReleaseErr)
	assert.Equal(t, DeliveryReport{Subscriber: testSubscriber, Handled: 3, Open: []ParkedEvent{}}, report)
	assert.Equal(t, []string{"tree-a@1", "tree-b@3", "tree-a@4"}, r.seen)
	position, finished := savedPosition(t, pool)
	assert.Equal(t, int64(4), position)
	assert.True(t, finished, "last_finished_at is null")

	again, err := d.Run(context.Background(), r.subscriber())

	require.NoError(t, err)
	assert.Equal(t, 0, again.Handled)
	assert.Len(t, r.seen, 3, "events handed over across both runs")

	appendTestEvents(t, store, "tree-c")
	_, err = d.Run(context.Background(), r.subscriber())

	require.NoError(t, err)
	assert.Equal(t, "tree-c@6", r.seen[len(r.seen)-1])
	assert.Len(t, r.seen, 4, "events handed over across three runs")
}

func TestDeliverer_ReadsPastOnePage(t *testing.T) {
	d, store, pool := newTestDeliverer(t)
	total := 2*deliveryPageSize + 1
	events := make([]NewEvent, total)
	for i := range events {
		events[i] = testEvent()
	}
	require.NoError(t, store.Append(context.Background(), "tree-a", 0, events))
	var positions []int64
	sub := Subscriber{Name: testSubscriber, Categories: []string{"tree"}, Handle: func(_ context.Context, e Event) error {
		positions = append(positions, e.GlobalPosition)
		return nil
	}}

	report, err := d.Run(context.Background(), sub)

	require.NoError(t, err)
	assert.Equal(t, total, report.Handled)
	require.Len(t, positions, total)
	for i, p := range positions {
		require.Equal(t, int64(i+1), p, "position of the event handed over at index %d", i)
	}
	position, _ := savedPosition(t, pool)
	assert.Equal(t, int64(total), position)
}

func TestDeliverer_DeliversBothOverlappingAppends(t *testing.T) {
	onEachIsolation(t, func(t *testing.T, base *pgxpool.Pool, isolation string) {
		ctx := context.Background()
		finish := holdAppend(t, base, isolation, "tree-low")
		later, _ := isolationPool(t, isolation)
		require.NoError(t, receiveWithin(t, startAppend(t, later, "tree-high", 0), 10*time.Second, "an append while another is open"))
		uncounted, runApp := isolationPool(t, isolation)
		runPool := countedPool(t, uncounted)
		r := &recorder{}
		done := make(chan error, 1)
		go func() {
			_, err := NewDeliverer(NewPostgresEventStore(runPool), runPool, pgContainer.DSN).Run(ctx, r.subscriber())
			done <- err
		}()
		waitForAppLockWaiters(t, base, runApp, 1)
		finish()

		require.NoError(t, receiveWithin(t, done, 10*time.Second, "the delivery run"))
		var streams []string
		for _, s := range r.seen {
			stream, _, _ := strings.Cut(s, "@")
			streams = append(streams, stream)
		}
		assert.Equal(t, []string{"tree-low", "tree-high"}, streams)
	})
}

func TestDeliverer_AStuckKeyParksItsLaterEventsAndLetsOthersThrough(t *testing.T) {
	d, store, pool := newTestDeliverer(t)
	appendTestEvents(t, store, "tree-a", "tree-b", "tree-a", "tree-b")
	r := &recorder{respond: refuseStream("tree-a", errors.New("boom"))}

	report, err := d.Run(context.Background(), r.subscriber())

	require.NoError(t, err)
	assert.Equal(t, []string{"tree-a@1", "tree-b@2", "tree-b@4"}, r.seen)
	assert.Equal(t, []string{"a@1 failed boom", "a@3 blocked"}, parkedRows(t, pool))
	assert.Equal(t, 2, report.Handled)
	assert.Equal(t, 2, report.Parked)
	require.Len(t, report.Open, 2)
	assert.Equal(t, "boom", report.Open[0].LastError)
	assert.Equal(t, ParkedBlocked, report.Open[1].State)
	position, finished := savedPosition(t, pool)
	assert.Equal(t, int64(4), position)
	assert.True(t, finished, "last_finished_at is null")
}

func TestDeliverer_ParksAKeyTooLongToIndexWithItsSubscriber(t *testing.T) {
	d, store, pool := newTestDeliverer(t)
	// Keep the key random. A repeated one can pass without testing the size limit.
	const letters = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	random := rand.New(rand.NewPCG(1, 2))
	key := make([]byte, 2679)
	for i := range key {
		key[i] = letters[random.IntN(len(letters))]
	}
	long := "tree-" + string(key)
	appendTestEvents(t, store, long, "tree-b")
	r := &recorder{respond: refuseStream(long, errors.New("boom"))}

	report, err := d.Run(context.Background(), r.subscriber())

	require.NoError(t, err)
	assert.Equal(t, 1, report.Handled)
	assert.Equal(t, 1, report.Parked)
	position, _ := savedPosition(t, pool)
	assert.Equal(t, int64(2), position)
}

func TestDeliverer_APanicParksItsKeyAndLetsOthersThrough(t *testing.T) {
	d, store, pool := newTestDeliverer(t)
	appendTestEvents(t, store, "tree-a", "tree-b", "tree-a")
	r := &recorder{respond: func(e Event) error {
		if e.Stream == "tree-a" {
			panic("boom")
		}
		return nil
	}}

	report, err := d.Run(context.Background(), r.subscriber())

	require.NoError(t, err)
	assert.Equal(t, []string{"tree-a@1", "tree-b@2"}, r.seen)
	assert.Equal(t, 1, report.Handled)
	require.Len(t, report.Open, 2)
	assert.Equal(t, ParkedFailed, report.Open[0].State)
	assert.Equal(t, ParkedBlocked, report.Open[1].State)
	text := report.Open[0].LastError
	assert.True(t, strings.HasPrefix(text, "Handle panicked: boom\ngoroutine "), "last error %q", text)
	assert.Contains(t, text, "TestDeliverer_APanicParksItsKeyAndLetsOthersThrough.func", "expected the saved text to name the function that raised the panic")
	assert.Equal(t, "a@1 failed "+text, parkedRows(t, pool)[0], "the saved text")
}

// textError panics in Error when it is nil.
type textError struct{ text string }

func (e *textError) Error() string { return e.text }

// wrappingError panics in Unwrap when it is nil.
type wrappingError struct{ err error }

func (e *wrappingError) Error() string { return "wrapped" }
func (e *wrappingError) Unwrap() error { return e.err }

func TestDeliverer_AnErrorThatPanicsParksItsKeyAndLetsOthersThrough(t *testing.T) {
	for name, tc := range map[string]struct {
		broken error
		method string
	}{
		"in Error":  {(*textError)(nil), "(*textError).Error("},
		"in Unwrap": {(*wrappingError)(nil), "(*wrappingError).Unwrap("},
	} {
		t.Run(name, func(t *testing.T) {
			d, store, pool := newTestDeliverer(t)
			appendTestEvents(t, store, "tree-a", "tree-b")
			r := &recorder{respond: refuseStream("tree-a", tc.broken)}

			_, err := d.Run(context.Background(), r.subscriber())

			require.NoError(t, err)
			assert.Equal(t, []string{"tree-a@1", "tree-b@2"}, r.seen)
			rows := parkedRows(t, pool)
			require.Len(t, rows, 1)
			assert.Contains(t, rows[0], "a@1 failed Handle returned an error, and reading that error panicked: ")
			assert.Contains(t, rows[0], tc.method, "expected the stack trace to name the method that panicked")
		})
	}
}

func TestDeliverer_AnEventSavedDuringTheRunWaitsForTheNext(t *testing.T) {
	d, store, _ := newTestDeliverer(t)
	appendTestEvents(t, store, "tree-a")
	r := &recorder{}
	r.respond = func(Event) error {
		if len(r.seen) == 1 {
			appendTestEvents(t, store, "tree-b")
		}
		return nil
	}

	_, err := d.Run(context.Background(), r.subscriber())

	require.NoError(t, err)
	assert.Equal(t, []string{"tree-a@1"}, r.seen)

	_, err = d.Run(context.Background(), r.subscriber())

	require.NoError(t, err)
	assert.Equal(t, []string{"tree-a@1", "tree-b@2"}, r.seen)
}

func TestDeliverer_AKeySpansCategories(t *testing.T) {
	d, store, pool := newTestDeliverer(t)
	appendTestEvents(t, store, "tree-a", "refusal-a", "refusal-b")
	r := &recorder{respond: refuseStream("tree-a", ErrNotReady)}
	sub := r.subscriber()
	sub.Categories = []string{"tree", "refusal"}

	_, err := d.Run(context.Background(), sub)

	require.NoError(t, err)
	assert.Equal(t, []string{"tree-a@1", "refusal-b@3"}, r.seen)
	assert.Equal(t, []string{"a@1 not_ready", "a@2 blocked"}, parkedRows(t, pool))
}

func TestDeliverer_ParkedEventsSurviveARestartAndResolveInOrder(t *testing.T) {
	first, store, pool := newTestDeliverer(t)
	appendTestEvents(t, store, "tree-a", "tree-a", "tree-a")
	refusing := &recorder{respond: refuseStream("tree-a", fmt.Errorf("tree a: %w", ErrNotReady))}
	_, err := first.Run(context.Background(), refusing.subscriber())
	require.NoError(t, err)
	require.Equal(t, []string{"a@1 not_ready", "a@2 blocked", "a@3 blocked"}, parkedRows(t, pool))

	// Still blocked by a row an earlier Deliverer wrote.
	appendTestEvents(t, store, "tree-a")
	restarted := NewDeliverer(NewPostgresEventStore(pool), pool, pgContainer.DSN)
	_, err = restarted.Run(context.Background(), refusing.subscriber())
	require.NoError(t, err)
	require.Equal(t, []string{"tree-a@1", "tree-a@1"}, refusing.seen)
	require.Equal(t, []string{"a@1 not_ready", "a@2 blocked", "a@3 blocked", "a@4 blocked"}, parkedRows(t, pool))

	accepting := &recorder{}
	report, err := NewDeliverer(NewPostgresEventStore(pool), pool, pgContainer.DSN).Run(context.Background(), accepting.subscriber())

	require.NoError(t, err)
	assert.Equal(t, []string{"tree-a@1", "tree-a@2", "tree-a@3", "tree-a@4"}, accepting.seen)
	assert.Equal(t, 4, report.Resolved)
	assert.Empty(t, report.Open)
	assert.Equal(t, []string{"a@1 resolved", "a@2 resolved", "a@3 resolved", "a@4 resolved"}, parkedRows(t, pool))
}

func TestDeliverer_ARetryStopsItsKeyAtTheFirstFailure(t *testing.T) {
	d, store, pool := newTestDeliverer(t)
	appendTestEvents(t, store, "tree-a", "tree-a", "tree-a", "tree-b", "tree-b")
	_, err := d.Run(context.Background(), (&recorder{respond: func(Event) error { return errors.New("down") }}).subscriber())
	require.NoError(t, err)
	r := &recorder{respond: func(e Event) error {
		if e.GlobalPosition == 2 {
			return errors.New("second")
		}
		return nil
	}}

	report, err := d.Run(context.Background(), r.subscriber())

	require.NoError(t, err)
	assert.Equal(t, []string{"tree-a@1", "tree-a@2", "tree-b@4", "tree-b@5"}, r.seen)
	assert.Equal(t, 3, report.Resolved)
	assert.Equal(t, []string{"a@1 resolved down", "a@2 failed second", "a@3 blocked", "b@4 resolved down", "b@5 resolved"},
		parkedRows(t, pool))
}

func TestDeliverer_ASecondRunDuringTheFirstDeliversNothing(t *testing.T) {
	d, store, pool := newTestDeliverer(t)
	appendTestEvents(t, store, "tree-a")
	second := &recorder{}
	var report DeliveryReport
	var secondErr error
	first := &recorder{respond: func(Event) error {
		report, secondErr = NewDeliverer(store, pool, pgContainer.DSN).Run(context.Background(), second.subscriber())
		return nil
	}}

	_, err := d.Run(context.Background(), first.subscriber())

	require.NoError(t, err)
	require.NoError(t, secondErr)
	assert.Equal(t, DeliveryReport{Subscriber: testSubscriber, LockHeld: true}, report)
	assert.Empty(t, second.seen)
	assert.Equal(t, []string{"tree-a@1"}, first.seen)
}

// overtake ends the running delivery's lock session, then runs a whole second delivery with second's Handle.
func overtake(pool *pgxpool.Pool, second *recorder) error {
	ctx := context.Background()
	var terminated int
	if err := pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE pg_terminate_backend(pid, 5000)) FROM pg_stat_activity
		WHERE application_name = $1 AND datname = current_database()`, deliveryLockApplicationName).Scan(&terminated); err != nil {
		return err
	}
	if terminated != 1 {
		return fmt.Errorf("terminated %d lock sessions, want 1", terminated)
	}
	report, err := NewDeliverer(NewPostgresEventStore(pool), pool, pgContainer.DSN).Run(ctx, second.subscriber())
	if err == nil && report.LockHeld {
		return errors.New("the second run found the subscriber lock held")
	}
	return err
}

func TestDeliverer_ARunThatLostItsLockConnectionCannotMoveThePositionBack(t *testing.T) {
	d, store, pool := newTestDeliverer(t)
	appendTestEvents(t, store, "tree-a", "tree-b", "tree-c")
	first, second := &recorder{}, &recorder{}
	var overtakeErr error
	first.respond = func(Event) error {
		if len(first.seen) == 1 {
			overtakeErr = overtake(pool, second)
		}
		return nil
	}

	report, err := d.Run(context.Background(), first.subscriber())

	require.NoError(t, overtakeErr)
	require.ErrorIs(t, err, ErrDeliveryOvertaken)
	assert.Error(t, report.ReleaseErr)
	assert.Equal(t, []string{"tree-a@1"}, first.seen)
	assert.Equal(t, []string{"tree-a@1", "tree-b@2", "tree-c@3"}, second.seen)
	position, _ := savedPosition(t, pool)
	assert.Equal(t, int64(3), position)
}

func TestDeliverer_ARunThatLostItsLockConnectionCannotReopenAResolvedEvent(t *testing.T) {
	d, store, pool := newTestDeliverer(t)
	appendTestEvents(t, store, "tree-a")
	_, err := d.Run(context.Background(), (&recorder{respond: func(Event) error { return ErrNotReady }}).subscriber())
	require.NoError(t, err)
	var overtakeErr error
	late := &recorder{respond: func(Event) error {
		overtakeErr = overtake(pool, &recorder{})
		return errors.New("boom")
	}}

	_, err = d.Run(context.Background(), late.subscriber())

	require.NoError(t, overtakeErr)
	require.ErrorIs(t, err, ErrDeliveryOvertaken)
	assert.Equal(t, []string{"a@1 resolved"}, parkedRows(t, pool))
}

func TestDeliverer_WithoutTheAppendLockItRetriesParkedEventsAndDeliversNothingNew(t *testing.T) {
	d, store, pool := newTestDeliverer(t)
	ctx := context.Background()
	appendTestEvents(t, store, "tree-a", "tree-b")
	_, err := d.Run(ctx, (&recorder{respond: func(Event) error { return errors.New("down") }}).subscriber())
	require.NoError(t, err)
	appendTestEvents(t, store, "tree-c")
	finish := holdAppend(t, pgContainerPool(t), "read committed", "tree-d")
	r := &recorder{respond: refuseStream("tree-b", errors.New("still down"))}

	report, err := d.Run(ctx, r.subscriber())

	require.ErrorContains(t, err, "find the safe position: take the append lock with lock_timeout 2s")
	assert.Equal(t, []string{"tree-a@1", "tree-b@2"}, r.seen)
	assert.Equal(t, 1, report.Resolved)
	require.Len(t, report.Open, 1)
	assert.Equal(t, "still down", report.Open[0].LastError)
	position, _ := savedPosition(t, pool)
	assert.Equal(t, int64(2), position)
	finish()
}

func TestDeliverer_ACancelledRunParksNothing(t *testing.T) {
	d, store, pool := newTestDeliverer(t)
	appendTestEvents(t, store, "tree-a", "tree-b")
	ctx, cancel := context.WithCancel(context.Background())
	r := &recorder{respond: func(Event) error {
		cancel()
		return ctx.Err()
	}}

	_, err := d.Run(ctx, r.subscriber())

	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, []string{"tree-a@1"}, r.seen)
	assert.Empty(t, parkedRows(t, pool))
	position, finished := savedPosition(t, pool)
	assert.Equal(t, int64(0), position)
	assert.False(t, finished, "last_finished_at is set")
}

func TestDeliverer_ACancelledRetryLeavesItsRowAsItWas(t *testing.T) {
	d, store, pool := newTestDeliverer(t)
	appendTestEvents(t, store, "tree-a")
	_, err := d.Run(context.Background(), (&recorder{respond: refuseStream("tree-a", ErrNotReady)}).subscriber())
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := &recorder{respond: func(Event) error {
		cancel()
		return ctx.Err()
	}}

	_, err = d.Run(ctx, r.subscriber())

	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, []string{"tree-a@1"}, r.seen)
	assert.Equal(t, []string{"a@1 not_ready"}, parkedRows(t, pool))
}

type tracedSQLKey struct{}

// cancelAfterCommitOf is a pgx tracer that calls cancel when the commit after a statement containing sql ends.
type cancelAfterCommitOf struct {
	sql    string
	cancel context.CancelFunc
	ran    bool
	fired  int
}

func (c *cancelAfterCommitOf) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, tracedSQLKey{}, data.SQL)
}

func (c *cancelAfterCommitOf) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	sql, _ := ctx.Value(tracedSQLKey{}).(string)
	if c.ran && sql == "commit" {
		c.ran = false
		c.fired++
		c.cancel()
	}
	if strings.Contains(sql, c.sql) {
		c.ran = true
	}
}

func TestDeliverer_AContextThatEndsAfterTheLastEventIsReported(t *testing.T) {
	_, store, base := newTestDeliverer(t)
	appendTestEvents(t, store, "tree-a")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tracer := &cancelAfterCommitOf{sql: "last_finished_at", cancel: cancel}
	cfg := base.Config()
	cfg.ConnConfig.Tracer = tracer
	CountPoolConns(cfg)
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	defer pool.Close()
	r := &recorder{respond: refuseStream("tree-a", errors.New("boom"))}

	report, err := NewDeliverer(NewPostgresEventStore(pool), pool, pgContainer.DSN).Run(ctx, r.subscriber())

	require.ErrorIs(t, err, context.Canceled)
	assert.Nil(t, report.Open)
	assert.Equal(t, 1, tracer.fired, "commits that ended the context")
	_, finished := savedPosition(t, base)
	assert.True(t, finished, "last_finished_at is null")
}

func TestDeliverer_StoresFailureTextPostgresWouldRefuse(t *testing.T) {
	const text = "a\x00b\xffc"
	for name, tc := range map[string]struct {
		respond func(Event) error
		want    string
	}{
		"from an error": {func(Event) error { return errors.New(text) }, "a@1 failed a\uFFFDb\uFFFDc"},
		"from a panic":  {func(Event) error { panic(text) }, "a@1 failed Handle panicked: a\uFFFDb\uFFFDc\ngoroutine "},
	} {
		t.Run(name, func(t *testing.T) {
			d, store, pool := newTestDeliverer(t)
			appendTestEvents(t, store, "tree-a")

			_, err := d.Run(context.Background(), (&recorder{respond: tc.respond}).subscriber())

			require.NoError(t, err)
			rows := parkedRows(t, pool)
			require.Len(t, rows, 1)
			assert.True(t, strings.HasPrefix(rows[0], tc.want), "row %q", rows[0])
		})
	}
}

func TestDeliverer_AParkedEventItCannotReadBackIsFailed(t *testing.T) {
	d, store, pool := newTestDeliverer(t)
	appendTestEvents(t, store, "tree-a")
	_, err := d.Run(context.Background(), (&recorder{respond: func(Event) error { return ErrNotReady }}).subscriber())
	require.NoError(t, err)
	r := &recorder{}
	sub := r.subscriber()
	sub.Categories = []string{"refusal"}

	report, err := d.Run(context.Background(), sub)

	require.NoError(t, err)
	assert.Empty(t, r.seen)
	require.Len(t, report.Open, 1)
	assert.Equal(t, ParkedFailed, report.Open[0].State)
	assert.Contains(t, report.Open[0].LastError, `a read of position 1 in categories ["refusal"] did not return event`)
	assert.Len(t, parkedRows(t, pool), 1)
}

func TestDeliverer_ARetryDoesNotHandOverADifferentEvent(t *testing.T) {
	d, store, pool := newTestDeliverer(t)
	appendTestEvents(t, store, "tree-a")
	_, err := d.Run(context.Background(), (&recorder{respond: refuseStream("tree-a", ErrNotReady)}).subscriber())
	require.NoError(t, err)
	_, err = pool.Exec(context.Background(), "UPDATE event_deliveries_parked SET event_id = gen_random_uuid()")
	require.NoError(t, err)
	r := &recorder{}

	report, err := d.Run(context.Background(), r.subscriber())

	require.NoError(t, err)
	assert.Empty(t, r.seen)
	require.Len(t, report.Open, 1)
	assert.Equal(t, ParkedFailed, report.Open[0].State)
}

func TestDeliverer_RefusesAnIncompleteSubscriber(t *testing.T) {
	d, _, pool := newTestDeliverer(t)
	complete := (&recorder{}).subscriber()
	tests := map[string]func(*Subscriber){
		"no name":       func(s *Subscriber) { s.Name = "" },
		"no categories": func(s *Subscriber) { s.Categories = nil },
		"no Handle":     func(s *Subscriber) { s.Handle = nil },
	}
	for name, remove := range tests {
		t.Run(name, func(t *testing.T) {
			sub := complete
			remove(&sub)

			_, err := d.Run(context.Background(), sub)

			require.ErrorContains(t, err, "needs a name, a category and a Handle function")
			var rows int
			require.NoError(t, pool.QueryRow(context.Background(), `SELECT count(*) FROM event_subscriptions`).Scan(&rows))
			assert.Equal(t, 0, rows, "event_subscriptions rows")
		})
	}
}

func TestOrderingKey(t *testing.T) {
	assert.Equal(t, "550e8400-e29b-41d4", orderingKey("tree-550e8400-e29b-41d4"))
}
