package platform

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// leaking returns a respond function that takes a connection from pool for each event on stream and keeps it until the test ends.
func leaking(t *testing.T, pool *pgxpool.Pool, stream string, then func() error) func(Event) error {
	t.Helper()
	return func(e Event) error {
		if e.Stream != stream {
			return nil
		}
		conn, err := pool.Acquire(context.Background())
		if err != nil {
			return err
		}
		t.Cleanup(conn.Release)
		return then()
	}
}

// pgContainerPool returns another pool over the test database, without truncating it.
func pgContainerPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), pgContainer.DSN)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool
}

func TestDeliverer_ACallThatLeavesAConnectionInUseStopsTheRun(t *testing.T) {
	for name, tc := range map[string]struct {
		then  func() error
		state ParkedState
		text  string
		said  string
	}{
		"and returns nil":      {func() error { return nil }, ParkedResolved, "", "the call's result: Handle returned nil"},
		"and returns an error": {func() error { return errors.New("boom") }, ParkedFailed, "boom", "the call's result: failed: boom"},
		"and panics":           {func() error { panic("boom") }, ParkedFailed, "Handle panicked: boom\ngoroutine ", "the call's result: failed: Handle panicked: boom\ngoroutine "},
	} {
		t.Run(name, func(t *testing.T) {
			d, store, pool := newTestDeliverer(t)
			d.releaseWait = 20 * time.Millisecond
			appendTestEvents(t, store, "tree-a", "tree-b", "tree-c")
			leaked, err := store.ReadLastEvent(context.Background(), "tree-b")
			require.NoError(t, err)
			r := &recorder{respond: leaking(t, pool, "tree-b", tc.then)}

			report, err := d.Run(context.Background(), r.subscriber())

			var unreleased *UnreleasedConnError
			require.ErrorAs(t, err, &unreleased)
			assert.Equal(t, testSubscriber, unreleased.Subscriber)
			assert.Equal(t, leaked.ID, unreleased.EventID)
			assert.Equal(t, int32(1), unreleased.Count)
			assert.GreaterOrEqual(t, unreleased.Waited, d.releaseWait)
			assert.Equal(t, tc.state, unreleased.State)
			assert.Contains(t, unreleased.Text, tc.text)
			assert.Contains(t, err.Error(), testSubscriber)
			assert.Contains(t, err.Error(), leaked.ID)
			assert.Contains(t, err.Error(), tc.said)
			assert.Equal(t, []string{"tree-a@1", "tree-b@2"}, r.seen)
			assert.Equal(t, 1, report.Handled)
			require.NoError(t, report.ReleaseErr)
			position, finished := savedPosition(t, pool)
			assert.Equal(t, int64(1), position, "the saved position")
			assert.False(t, finished, "last_finished_at is set")
			assert.Empty(t, parkedRows(t, pool))

			again := &recorder{}
			_, err = NewDeliverer(store, pgContainerPool(t), pgContainer.DSN).Run(context.Background(), again.subscriber())

			require.NoError(t, err)
			assert.Equal(t, []string{"tree-b@2", "tree-c@3"}, again.seen)
		})
	}
}

func TestDeliverer_ARetryThatLeavesAConnectionInUseStopsTheRun(t *testing.T) {
	d, store, pool := newTestDeliverer(t)
	d.releaseWait = 20 * time.Millisecond
	appendTestEvents(t, store, "tree-a")
	_, err := d.Run(context.Background(), (&recorder{respond: refuseStream("tree-a", errors.New("first"))}).subscriber())
	require.NoError(t, err)

	_, err = d.Run(context.Background(), (&recorder{respond: leaking(t, pool, "tree-a", func() error { return nil })}).subscriber())

	var unreleased *UnreleasedConnError
	require.ErrorAs(t, err, &unreleased)
	assert.Equal(t, []string{"a@1 failed first"}, parkedRows(t, pool))
}

// TestDeliverer_StopsWhenACallTakesTheLastConnection uses a pool of one, so any later use of it waits.
func TestDeliverer_StopsWhenACallTakesTheLastConnection(t *testing.T) {
	_, store, _ := newTestDeliverer(t)
	appendTestEvents(t, store, "tree-a")
	cfg, err := pgxpool.ParseConfig(pgContainer.DSN)
	require.NoError(t, err)
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	d := NewDeliverer(NewPostgresEventStore(pool), pool, pgContainer.DSN)
	d.releaseWait = 20 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, err = d.Run(ctx, (&recorder{respond: leaking(t, pool, "tree-a", func() error { return nil })}).subscriber())

	var unreleased *UnreleasedConnError
	require.ErrorAs(t, err, &unreleased)
	require.NoError(t, ctx.Err(), "the context had ended when Run returned")
}

func TestDeliverer_WaitsForAConnectionThatComesBackLate(t *testing.T) {
	d, store, pool := newTestDeliverer(t)
	appendTestEvents(t, store, "tree-a", "tree-b")
	r := &recorder{respond: func(Event) error {
		conn, err := pool.Acquire(context.Background())
		if err != nil {
			return err
		}
		time.AfterFunc(50*time.Millisecond, conn.Release)
		return nil
	}}

	report, err := d.Run(context.Background(), r.subscriber())

	require.NoError(t, err)
	assert.Equal(t, 2, report.Handled)
}
