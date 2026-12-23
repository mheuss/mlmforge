package platform

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/url"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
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
	base, err := pgxpool.New(context.Background(), pgContainer.DSN)
	require.NoError(t, err)
	t.Cleanup(base.Close)
	return countedPool(t, base)
}

// countedPool returns a pool with base's config that counts its connections.
func countedPool(t *testing.T, base *pgxpool.Pool) *pgxpool.Pool {
	t.Helper()
	cfg := base.Config()
	CountPoolConns(cfg)
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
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
			assert.Equal(t, 1, unreleased.Count)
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
	CountPoolConns(cfg)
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

// holdingCancels starts a proxy for the database at dsn that holds each cancel
// request until letGo closes. It returns the proxy's DSN and a channel that
// gets a value for each held request.
func holdingCancels(t *testing.T, dsn string, letGo <-chan struct{}) (string, <-chan error) {
	t.Helper()
	const cancelRequestCode = 80877102
	u, err := url.Parse(dsn)
	require.NoError(t, err)
	backend := u.Host
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	held := make(chan error, 8)
	forward := func(client net.Conn) {
		defer func() { _ = client.Close() }()
		// Every first message starts with its length and a four-byte code.
		first := make([]byte, 8)
		if _, err := io.ReadFull(client, first); err != nil {
			return
		}
		if binary.BigEndian.Uint32(first[4:]) == cancelRequestCode {
			held <- nil
			<-letGo
		}
		server, err := net.Dial("tcp", backend)
		if err != nil {
			return
		}
		defer func() { _ = server.Close() }()
		if _, err := server.Write(first); err != nil {
			return
		}
		go func() {
			_, _ = io.Copy(server, client)
			_ = server.(*net.TCPConn).CloseWrite()
		}()
		_, _ = io.Copy(client, server)
	}
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go forward(client)
		}
	}()
	u.Host = listener.Addr().String()
	return u.String(), held
}

// poolWith returns a counted pool over dsn, after change to its config.
func poolWith(t *testing.T, dsn string, change func(*pgxpool.Config)) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(dsn)
	require.NoError(t, err)
	change(cfg)
	CountPoolConns(cfg)
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	require.NoError(t, pool.Ping(context.Background()))
	return pool
}

// handOver hands one event to handle over pool.
func handOver(pool *pgxpool.Pool, handle func(context.Context, Event) error) (ParkedState, string, error) {
	return NewDeliverer(nil, pool, "").hand(context.Background(), Subscriber{Name: testSubscriber, Handle: handle}, Event{ID: "e1"})
}

func TestDeliverer_ATimedOutQueryPgxIsStillCancelingIsNotReported(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	letGo := make(chan struct{})
	dsn, held := holdingCancels(t, pgContainer.DSN, letGo)
	pool := poolWith(t, dsn, func(*pgxpool.Config) {})
	t.Cleanup(func() { close(letGo) })

	state, text, err := handOver(pool, func(ctx context.Context, _ Event) error {
		ctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		defer cancel()
		_, err := pool.Exec(ctx, "SELECT pg_sleep(60)")
		return err
	})

	require.NoError(t, err)
	assert.Equal(t, ParkedFailed, state)
	assert.Contains(t, text, "context deadline exceeded")
	require.NoError(t, receiveWithin(t, held, 5*time.Second, "the cancel request"))
	assert.Equal(t, int32(1), pool.Stat().AcquiredConns(), "connections the pool counts as acquired")
}

func TestDeliverer_AConnectionReleasedInATransactionAndStillClosingIsNotReported(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	letGo := make(chan struct{})
	pool := poolWith(t, pgContainer.DSN, func(cfg *pgxpool.Config) {
		cfg.BeforeClose = func(*pgx.Conn) { <-letGo }
	})
	t.Cleanup(func() { close(letGo) })

	state, _, err := handOver(pool, func(ctx context.Context, _ Event) error {
		conn, err := pool.Acquire(ctx)
		if err != nil {
			return err
		}
		defer conn.Release()
		_, err = conn.Exec(ctx, "BEGIN")
		return err
	})

	require.NoError(t, err)
	assert.Equal(t, ParkedResolved, state)
	assert.Equal(t, int32(1), pool.Stat().AcquiredConns(), "connections the pool counts as acquired")
}

func TestDeliverer_AFailedAcquireIsNotReported(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	pool := poolWith(t, pgContainer.DSN, func(cfg *pgxpool.Config) { cfg.MaxConns = 1 })

	state, text, err := handOver(pool, func(ctx context.Context, _ Event) error {
		conn, err := pool.Acquire(ctx)
		if err != nil {
			return err
		}
		defer conn.Release()
		ctx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
		defer cancel()
		_, err = pool.Acquire(ctx)
		return err
	})

	require.NoError(t, err)
	assert.Equal(t, ParkedFailed, state)
	assert.Contains(t, text, "context deadline exceeded")
}

func TestDeliverer_AConnectionOfAnotherPoolIsNotReported(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	pool := poolWith(t, pgContainer.DSN, func(*pgxpool.Config) {})
	other, err := pgxpool.NewWithConfig(context.Background(), pool.Config())
	require.NoError(t, err)
	t.Cleanup(other.Close)

	_, _, err = handOver(pool, func(_ context.Context, e Event) error {
		return leaking(t, other, "", func() error { return nil })(e)
	})

	require.NoError(t, err)
}

func TestDeliverer_ReportsALeakFromAPoolThatAlreadyHadATracer(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	pool := poolWith(t, pgContainer.DSN, func(cfg *pgxpool.Config) {
		cfg.ConnConfig.Tracer = &cancelAfterCommitOf{sql: "last_finished_at", cancel: func() {}}
	})
	d := NewDeliverer(nil, pool, "")
	d.releaseWait = 20 * time.Millisecond
	leaks := Subscriber{Name: testSubscriber, Handle: func(_ context.Context, e Event) error {
		return leaking(t, pool, "", func() error { return nil })(e)
	}}

	_, _, err := d.hand(context.Background(), leaks, Event{ID: "e1"})

	var unreleased *UnreleasedConnError
	require.ErrorAs(t, err, &unreleased)
	assert.Equal(t, 1, unreleased.Count)
}

func TestDeliverer_RefusesAPoolThatDoesNotCountItsConnections(t *testing.T) {
	_, store, _ := newTestDeliverer(t)
	appendTestEvents(t, store, "tree-a")
	pool, err := pgxpool.New(context.Background(), pgContainer.DSN)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	r := &recorder{}

	_, err = NewDeliverer(store, pool, pgContainer.DSN).Run(context.Background(), r.subscriber())

	require.ErrorContains(t, err, "the run's pool does not count its connections")
	assert.Empty(t, r.seen)
}

func TestLastDelivery(t *testing.T) {
	d, store, pool := newTestDeliverer(t)
	ctx := context.Background()
	appendTestEvents(t, store, "tree-a")

	at, err := LastDelivery(ctx, pool, testSubscriber)
	require.NoError(t, err)
	assert.Nil(t, at, "before the first run")

	d.releaseWait = 20 * time.Millisecond
	_, err = d.Run(ctx, (&recorder{respond: leaking(t, pool, "tree-a", func() error { return nil })}).subscriber())
	require.Error(t, err)
	at, err = LastDelivery(ctx, pool, testSubscriber)
	require.NoError(t, err)
	assert.Nil(t, at, "after a run that did not finish")

	fresh := pgContainerPool(t)
	_, err = NewDeliverer(NewPostgresEventStore(fresh), fresh, pgContainer.DSN).Run(ctx, (&recorder{}).subscriber())
	require.NoError(t, err)
	var want time.Time
	require.NoError(t, fresh.QueryRow(ctx, `SELECT last_finished_at FROM event_subscriptions`).Scan(&want))
	at, err = LastDelivery(ctx, fresh, testSubscriber)
	require.NoError(t, err)
	require.NotNil(t, at)
	assert.Equal(t, want.UTC(), *at)

	at, err = LastDelivery(ctx, fresh, "another")
	require.NoError(t, err)
	assert.Nil(t, at, "for another subscriber")
}
