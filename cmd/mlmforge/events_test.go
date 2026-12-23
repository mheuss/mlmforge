package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/mlmforge/mlmforge/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runEventsCmd runs one events command over subscribers and returns what it wrote.
func runEventsCmd(t *testing.T, subscribers []subscriberFor, args ...string) (*cmdOutput, error) {
	t.Helper()
	cmd := newEventsCmdWith(subscribers)
	out := &cmdOutput{}
	cmd.SetOut(&out.stdout)
	cmd.SetErr(&out.stderr)
	cmd.SetArgs(args)
	return out, cmd.Execute()
}

// answering returns a subscriber to tree events whose Handle calls respond.
func answering(name string, respond func(ctx context.Context, e platform.Event) error) subscriberFor {
	return func(*pgxpool.Pool) platform.Subscriber {
		return platform.Subscriber{Name: name, Categories: []string{"tree"}, Handle: respond}
	}
}

// seedEvents truncates the test database, appends one event to each stream and returns the pool and the event IDs.
func seedEvents(t *testing.T, streams ...string) (*pgxpool.Pool, []string) {
	t.Helper()
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	pool := pgContainer.NewPool(t)
	store := platform.NewPostgresEventStore(pool)
	var ids []string
	for _, stream := range streams {
		id := uuid.NewString()
		require.NoError(t, store.Append(context.Background(), stream, -1,
			[]platform.NewEvent{{ID: id, Type: "Happened", Payload: json.RawMessage(`{}`)}}))
		ids = append(ids, id)
	}
	return pool, ids
}

func TestEventsDeliver_WithNoSubscriberSaysSoAndWritesNoRow(t *testing.T) {
	pool, _ := seedEvents(t, "tree-a")
	root := newRootCmd()
	var stdout bytes.Buffer
	root.SetOut(&stdout)

	code := runArgs(root, []string{"events", "deliver", "--db-url", pgContainer.DSN})

	assert.Equal(t, 0, code)
	assert.Equal(t, "No subscriber is registered. Nothing was delivered.\n", stdout.String())
	var rows int
	require.NoError(t, pool.QueryRow(context.Background(), "SELECT count(*) FROM event_subscriptions").Scan(&rows))
	assert.Equal(t, 0, rows, "event_subscriptions rows")
}

func TestEventsDeliver_WithNoSubscriberNeedsNoDatabaseURL(t *testing.T) {
	t.Setenv("DATABASE_URL", "")

	out, err := runEventsCmd(t, nil, "deliver")

	require.NoError(t, err)
	assert.Equal(t, "No subscriber is registered. Nothing was delivered.\n", out.stdout.String())
}

func TestEventsDeliver_ASubscriberThatKeepsAConnectionEndsTheCommand(t *testing.T) {
	_, ids := seedEvents(t, "tree-a", "tree-b")
	accept := func(context.Context, platform.Event) error { return nil }
	type result struct {
		out *cmdOutput
		err error
	}
	endings := map[string]func() error{
		"returns": func() error { return nil },
		"panics":  func() error { panic("boom") },
	}
	// Both commands run at once, because each one waits out the whole limit.
	results := map[string]chan result{}
	for name, ending := range endings {
		keeps := func(pool *pgxpool.Pool) platform.Subscriber {
			return platform.Subscriber{Name: name, Categories: []string{"tree"}, Handle: func(ctx context.Context, _ platform.Event) error {
				conn, err := pool.Acquire(ctx)
				if err != nil {
					return err
				}
				t.Cleanup(conn.Release)
				return ending()
			}}
		}
		done := make(chan result, 1)
		results[name] = done
		go func() {
			out, err := runEventsCmd(t, []subscriberFor{keeps, answering("next", accept)}, "deliver", "--db-url", pgContainer.DSN)
			done <- result{out, err}
		}()
	}

	for name, done := range results {
		t.Run(name, func(t *testing.T) {
			var got result
			select {
			case got = <-done:
			case <-time.After(40 * time.Second):
				t.Fatal("the command was still running after 40s")
			}

			require.ErrorContains(t, got.err, `after subscriber "`+name+`" ended its call for event `+ids[0]+", 1 connection(s) of the run's pool were still in use")
			require.ErrorContains(t, got.err, "next was not run: an earlier subscriber's run left connections in use")
			assert.Equal(t, 1, exitCode(got.err))
			assert.Equal(t, name+": 0 new event(s) handled, 0 parked, 0 parked earlier and handled now. The run did not finish.\n", got.out.stdout.String())

			again, err := runEventsCmd(t, []subscriberFor{answering(name, accept)}, "deliver", "--db-url", pgContainer.DSN)
			require.NoError(t, err)
			assert.Equal(t, name+": 2 new event(s) handled, 0 parked, 0 parked earlier and handled now.\n", again.stdout.String())
		})
	}
}

func TestEventsDeliver_ReportsWhatEachSubscriberHandled(t *testing.T) {
	seedEvents(t, "tree-a", "order-a", "tree-b")
	accept := func(context.Context, platform.Event) error { return nil }

	out, err := runEventsCmd(t, []subscriberFor{answering("first", accept), answering("second", accept)},
		"deliver", "--db-url", pgContainer.DSN)

	require.NoError(t, err)
	assert.Equal(t, "first: 2 new event(s) handled, 0 parked, 0 parked earlier and handled now.\n"+
		"second: 2 new event(s) handled, 0 parked, 0 parked earlier and handled now.\n", out.stdout.String())
	assert.Empty(t, out.stderr.String())
}

func TestEventsDeliver_PrintsEveryParkedEventAndFailsWhileOneIsFailed(t *testing.T) {
	_, ids := seedEvents(t, "tree-a", "tree-a", "tree-b")
	fail := []subscriberFor{answering("cases", func(_ context.Context, e platform.Event) error {
		if e.Stream == "tree-a" {
			return errors.New("line one\nline two\n")
		}
		return platform.ErrNotReady
	})}
	parked := "  failed event " + ids[0] + `, key "a", position 1, last error "line one" (1 more line(s) in table event_deliveries_parked, column last_error, event_id ` + ids[0] + ")\n" +
		"  blocked event " + ids[1] + `, key "a", position 2` + "\n" +
		"  not_ready event " + ids[2] + `, key "b", position 3` + "\n"

	out, err := runEventsCmd(t, fail, "deliver", "--db-url", pgContainer.DSN)

	require.EqualError(t, err, "cases has 1 parked event(s) in the failed state")
	assert.Equal(t, 1, exitCode(err))
	assert.Equal(t, "cases: 0 new event(s) handled, 3 parked, 0 parked earlier and handled now.\n"+parked, out.stdout.String())

	again, err := runEventsCmd(t, fail, "deliver", "--db-url", pgContainer.DSN)

	require.EqualError(t, err, "cases has 1 parked event(s) in the failed state")
	assert.Equal(t, "cases: 0 new event(s) handled, 0 parked, 0 parked earlier and handled now.\n"+parked, again.stdout.String())
}

func TestEventsDeliver_AnEventThatIsOnlyNotReadyExitsZero(t *testing.T) {
	seedEvents(t, "tree-a", "tree-a")
	notReady := []subscriberFor{answering("cases", func(context.Context, platform.Event) error { return platform.ErrNotReady })}

	out, err := runEventsCmd(t, notReady, "deliver", "--db-url", pgContainer.DSN)

	require.NoError(t, err)
	assert.Contains(t, out.stdout.String(), "  not_ready event ")
	assert.Contains(t, out.stdout.String(), "  blocked event ")
}

func TestEventsDeliver_ASecondRunDuringTheFirstExitsZero(t *testing.T) {
	seedEvents(t, "tree-a")
	refuse := func(context.Context, platform.Event) error { return errors.New("the second run handed over an event") }
	var second *cmdOutput
	var secondErr error
	first := answering("cases", func(context.Context, platform.Event) error {
		second, secondErr = runEventsCmd(t, []subscriberFor{answering("cases", refuse)}, "deliver", "--db-url", pgContainer.DSN)
		return nil
	})

	_, err := runEventsCmd(t, []subscriberFor{first}, "deliver", "--db-url", pgContainer.DSN)

	require.NoError(t, err)
	require.NoError(t, secondErr)
	assert.Equal(t, "cases: another session holds this subscriber's lock. Nothing was delivered.\n", second.stdout.String())
}

func TestEventsDeliver_ARunThatCannotTakeTheAppendLockFails(t *testing.T) {
	seedEvents(t, "tree-a")
	tx := holdTx(t)
	_, err := tx.Exec(context.Background(), "SELECT pg_advisory_xact_lock_shared($1, 0)", platform.AppendLockNamespace)
	require.NoError(t, err)
	handed := 0

	out, err := runEventsCmd(t, []subscriberFor{answering("cases", func(context.Context, platform.Event) error {
		handed++
		return nil
	})}, "deliver", "--db-url", pgContainer.DSN)

	require.ErrorContains(t, err, "deliver events to cases: find the safe position: take the append lock with lock_timeout 2s")
	assert.NotContains(t, err.Error(), "lock_timeout is", "the error text")
	assert.Equal(t, 1, exitCode(err))
	assert.Equal(t, 0, handed, "events handed to the subscriber")
	assert.Contains(t, out.stdout.String(), "cases: 0 new event(s) handled")
}

func TestEventsDeliver_OneFailedSubscriberDoesNotStopTheNext(t *testing.T) {
	seedEvents(t, "tree-a")
	noCategories := func(*pgxpool.Pool) platform.Subscriber { return platform.Subscriber{Name: "broken"} }
	accept := func(context.Context, platform.Event) error { return nil }

	out, err := runEventsCmd(t, []subscriberFor{noCategories, answering("second", accept)}, "deliver", "--db-url", pgContainer.DSN)

	require.ErrorContains(t, err, "deliver events to broken: ")
	assert.Contains(t, out.stdout.String(), "second: 1 new event(s) handled")
}

// signalAndWait returns a Handle that sends sig to this process, then waits for its context to end.
func signalAndWait(sig syscall.Signal) func(context.Context, platform.Event) error {
	return func(ctx context.Context, _ platform.Event) error {
		if err := syscall.Kill(syscall.Getpid(), sig); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Second):
			return errors.New("the context did not end within 10s of the signal")
		}
	}
}

func TestEventsDeliver_ASignalEndsTheRunAndSavesNothingForTheEventInHand(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			keepSignalAlive(t, sig)
			pool, _ := seedEvents(t, "tree-a")

			_, err := runEventsCmd(t, []subscriberFor{answering("cases", signalAndWait(sig))}, "deliver", "--db-url", pgContainer.DSN)

			require.ErrorIs(t, err, context.Canceled)
			assert.Equal(t, 1, exitCode(err))
			var position, parked int64
			require.NoError(t, pool.QueryRow(context.Background(),
				"SELECT position, (SELECT count(*) FROM event_deliveries_parked) FROM event_subscriptions").Scan(&position, &parked))
			assert.Equal(t, int64(0), position)
			assert.Equal(t, int64(0), parked, "parked rows")
		})
	}
}

func TestEventsDeliver_ARepeatedSubscriberNameRunsNoSubscriber(t *testing.T) {
	pool, _ := seedEvents(t, "tree-a")
	handled := 0
	count := func(context.Context, platform.Event) error { handled++; return nil }

	out, err := runEventsCmd(t, []subscriberFor{answering("first", count), answering("second", count), answering("first", count)},
		"deliver", "--db-url", pgContainer.DSN)

	require.EqualError(t, err, `more than one subscriber is named "first"; no subscriber was run`)
	assert.Empty(t, out.stdout.String())
	assert.Equal(t, 0, handled, "events handled")
	var rows int
	require.NoError(t, pool.QueryRow(context.Background(), "SELECT count(*) FROM event_subscriptions").Scan(&rows))
	assert.Equal(t, 0, rows, "event_subscriptions rows")
}

func TestEventsDeliver_ASignalNamesTheSubscribersItDidNotRun(t *testing.T) {
	keepSignalAlive(t, syscall.SIGTERM)
	seedEvents(t, "tree-a")
	accept := func(context.Context, platform.Event) error { return nil }

	out, err := runEventsCmd(t, []subscriberFor{
		answering("first", signalAndWait(syscall.SIGTERM)), answering("second", accept), answering("third", accept),
	}, "deliver", "--db-url", pgContainer.DSN)

	require.Error(t, err)
	lines := strings.Split(err.Error(), "\n")
	require.Len(t, lines, 3)
	assert.Contains(t, lines[0], "deliver events to first: ")
	assert.Equal(t, []string{"second was not run: context canceled", "third was not run: context canceled"}, lines[1:])
	assert.Equal(t, "first: 0 new event(s) handled, 0 parked, 0 parked earlier and handled now. The run did not finish.\n", out.stdout.String())
}

func TestEventsDeliver_ThePoolUsesTheSessionTimeoutEnvVars(t *testing.T) {
	seedEvents(t, "tree-a")
	testutil.ClearTimeoutEnv(t)
	t.Setenv(statementTimeoutEnv, "41s")
	t.Setenv(lockTimeoutEnv, "7s")
	var statement, lock string
	read := func(pool *pgxpool.Pool) platform.Subscriber {
		return answering("cases", func(ctx context.Context, _ platform.Event) error {
			return pool.QueryRow(ctx, "SELECT current_setting('statement_timeout'), current_setting('lock_timeout')").Scan(&statement, &lock)
		})(pool)
	}

	_, err := runEventsCmd(t, []subscriberFor{read}, "deliver", "--db-url", pgContainer.DSN)

	require.NoError(t, err)
	assert.Equal(t, "41s", statement)
	assert.Equal(t, "7s", lock)
}

func TestEventsDeliver_ReportsAConnectTimeout(t *testing.T) {
	testutil.ClearTimeoutEnv(t)
	addr := testutil.SilentListener(t)

	_, err := runEventsCmd(t, []subscriberFor{answering("cases", nil)},
		"deliver", "--db-url", "postgres://app:s3cretpw@"+addr+"/app?sslmode=disable&connect_timeout=1")

	require.Error(t, err)
	text, _ := maskWait(t, err.Error())
	assert.Equal(t, "connect to the database: the connection to "+addr+" did not complete; waited Ns (set by: connect_timeout in the URL)", text)
	requireNoDriverText(t, err.Error(), "s3cretpw")
}

// forwardFirstConn returns dsn's URL through a proxy that serves one connection and leaves later ones without an answer.
func forwardFirstConn(t *testing.T, dsn string) *url.URL {
	t.Helper()
	u, err := url.Parse(dsn)
	require.NoError(t, err)
	server := u.Host
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	var mu sync.Mutex
	var conns []net.Conn
	done := make(chan struct{})
	go func() {
		defer close(done)
		for first := true; ; first = false {
			client, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, client)
			mu.Unlock()
			if !first {
				continue
			}
			upstream, err := net.Dial("tcp", server)
			if err != nil {
				_ = client.Close()
				continue
			}
			mu.Lock()
			conns = append(conns, upstream)
			mu.Unlock()
			go func() { _, _ = io.Copy(upstream, client) }()
			go func() { _, _ = io.Copy(client, upstream) }()
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		<-done
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			_ = c.Close()
		}
	})
	u.Host = ln.Addr().String()
	return u
}

func TestEventsDeliver_EachLockConnectionTimeoutNamesItsSource(t *testing.T) {
	seedEvents(t, "tree-a")
	testutil.ClearTimeoutEnv(t)
	u := forwardFirstConn(t, pgContainer.DSN)
	q := u.Query()
	q.Set("connect_timeout", "1")
	u.RawQuery = q.Encode()
	accept := func(context.Context, platform.Event) error { return nil }

	out, err := runEventsCmd(t, []subscriberFor{answering("first", accept), answering("second", accept)}, "deliver", "--db-url", u.String())

	require.Error(t, err)
	lines := strings.Split(err.Error(), "\n")
	require.Len(t, lines, 2)
	for i, name := range []string{"first", "second"} {
		text, _ := maskWait(t, lines[i])
		assert.Equal(t, "deliver events to "+name+": open the subscriber lock connection: the connection to "+u.Host+
			" did not complete; waited Ns (set by: connect_timeout in the URL)", text)
	}
	password, _ := u.User.Password()
	require.NotEmpty(t, password)
	requireNoDriverText(t, err.Error()+out.stdout.String()+out.stderr.String(), ":"+password+"@")
}

func TestPrintDelivery_AReleaseErrorIsAWarningOnStderr(t *testing.T) {
	out := &cmdOutput{}

	printDelivery(&out.stdout, &out.stderr, platform.DeliveryReport{Subscriber: "cases", ReleaseErr: errors.New("boom")}, nil)

	assert.Equal(t, "warning: releasing the lock for cases returned: boom\n", out.stderr.String())
	assert.Equal(t, "cases: 0 new event(s) handled, 0 parked, 0 parked earlier and handled now.\n", out.stdout.String())
}

func TestPrintDelivery_PrintsTheFirstLineOfAnErrorAndCountsTheRest(t *testing.T) {
	rest := func(n string) string {
		return ` "one" (` + n + " more line(s) in table event_deliveries_parked, column last_error, event_id e1)"
	}
	for text, want := range map[string]string{
		"one":               ` "one"`,
		"one\n":             ` "one"`,
		"one\ntwo":          rest("1"),
		"one\ntwo\nthree\n": rest("2"),
	} {
		t.Run(fmt.Sprintf("%q", text), func(t *testing.T) {
			out := &cmdOutput{}
			open := []platform.ParkedEvent{{EventID: "e1", Key: "a", Position: 1, State: platform.ParkedFailed, LastError: text}}

			printDelivery(&out.stdout, &out.stderr, platform.DeliveryReport{Subscriber: "cases", Open: open}, nil)

			_, line, _ := strings.Cut(out.stdout.String(), "\n")
			assert.Equal(t, `  failed event e1, key "a", position 1, last error`+want+"\n", line)
		})
	}
}

func TestEventsDeliver_ARefusedConnStringPrintsNoPassword(t *testing.T) {
	for _, tc := range testutil.ConnStringCases() {
		if tc.PgxStage == "" || tc.ResolveStage != "" {
			continue
		}
		t.Run(tc.Name, func(t *testing.T) {
			testutil.IsolatePgxEnv(t)
			want := "open database pool: " + testutil.RefusalText(t, "pgx", tc.PgxStage)

			out, err := runEventsCmd(t, []subscriberFor{answering("cases", nil)}, "deliver", "--db-url", tc.ConnString)

			require.EqualError(t, err, want)
			testutil.RequireNoPasswordWindow(t, out.stdout.String()+out.stderr.String(), tc.Password, want, tc.WithoutPassword())
		})
	}
}
