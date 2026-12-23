package main

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/mlmforge/mlmforge/internal/operations"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// refusalEvent saves a refusal that opens a case and returns it.
func refusalEvent(t *testing.T, pool *pgxpool.Pool, user string) platform.Event {
	t.Helper()
	tree := testTreeID(1321)
	payload, err := json.Marshal(networkengine.PlacementRefusedPayload{TreeID: tree, UserID: user, SponsorID: testUserID(9),
		EnrolledAt: rejectTime, Operation: networkengine.RefusedPlace, Code: "SPONSOR_NOT_IN_TREE", Message: "no"})
	require.NoError(t, err)
	store := platform.NewPostgresEventStore(pool)
	stream := networkengine.RefusalStreamName(tree)
	require.NoError(t, store.Append(t.Context(), stream, -1,
		[]platform.NewEvent{{ID: uuid.NewString(), Type: networkengine.EventTypePlacementRefused, Payload: payload}}))
	last, err := store.ReadLastEvent(t.Context(), stream)
	require.NoError(t, err)
	return *last
}

// panicAt panics when a statement that names the case tables starts, on the nth one.
type panicAt struct{ n, seen int }

func (p *panicAt) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	if strings.Contains(q.SQL, "cases") || strings.Contains(q.SQL, "case_entries") {
		p.seen++
		if p.seen == p.n {
			panic("boom")
		}
	}
	return ctx
}

func (p *panicAt) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestCaseSubscriber_APanicInTheMiddleOfAChangeReleasesItsConnection panics in turn at each statement of a change that names a case table.
func TestCaseSubscriber_APanicInTheMiddleOfAChangeReleasesItsConnection(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	plain := pgContainer.NewPool(t)
	first := refusalEvent(t, plain, testUserID(5))
	again := refusalEvent(t, plain, testUserID(5))
	require.NoError(t, newCaseSubscriber(plain).Handle(t.Context(), first))
	panics := 0
	for n := 1; ; n++ {
		tracer := &panicAt{n: n}
		cfg, err := pgxpool.ParseConfig(pgContainer.DSN)
		require.NoError(t, err)
		cfg.ConnConfig.Tracer = tracer
		pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
		require.NoError(t, err)

		var recovered any
		func() {
			defer func() { recovered = recover() }()
			err = newCaseSubscriber(pool).Handle(t.Context(), again)
		}()

		require.Eventually(t, func() bool { return pool.Stat().AcquiredConns() == 0 }, 2*time.Second, time.Millisecond,
			"connections in use after a change with a panic set at statement %d", n)
		pool.Close()
		if recovered == nil {
			require.NoError(t, err)
			break
		}
		require.Equal(t, "boom", recovered)
		panics++
	}
	assert.Positive(t, panics, "statements that panicked")
}

func TestCaseSubscriber_HandleReturnsWhenItsContextEnds(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	pool := pgContainer.NewPool(t)
	sub := newCaseSubscriber(pool)
	require.NoError(t, sub.Handle(t.Context(), refusalEvent(t, pool, testUserID(5))))
	next := refusalEvent(t, pool, testUserID(5))
	blocker, err := pool.Begin(t.Context())
	require.NoError(t, err)
	defer func() { _ = blocker.Rollback(context.Background()) }()
	_, err = blocker.Exec(t.Context(), `SELECT 1 FROM cases FOR UPDATE`)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- sub.Handle(ctx, next) }()
	require.Eventually(t, func() bool {
		var waiting int
		err := pool.QueryRow(t.Context(), `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE '%FROM cases%FOR UPDATE'`).Scan(&waiting)
		return err == nil && waiting == 1
	}, 5*time.Second, 5*time.Millisecond, "Handle never waited for the locked case")

	cancel()

	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("Handle had not returned 5s after its context ended")
	}
	assert.Eventually(t, func() bool { return pool.Stat().AcquiredConns() == 1 }, 5*time.Second, 5*time.Millisecond,
		"connections in use: want only the one that holds the case")
}

// fakeNotices answers every event with the same notices and error until the context ends.
type fakeNotices struct {
	notices []networkengine.Notice
	err     error
}

func (f fakeNotices) Notices(ctx context.Context, _ platform.Event) ([]networkengine.Notice, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return f.notices, f.err
}

// recordingCases keeps the notices it takes and answers err for the second.
type recordingCases struct {
	operations.CaseManager
	got []operations.CaseNotice
	err error
}

func (r *recordingCases) Handle(_ context.Context, n operations.CaseNotice) error {
	r.got = append(r.got, n)
	if len(r.got) == 2 {
		return r.err
	}
	return nil
}

func TestCaseSubscriber_CarriesEveryFieldAndKindOfANotice(t *testing.T) {
	at := rejectTime
	full := networkengine.Notice{TreeID: "t", UserID: "u", SponsorID: "s", Code: "c", EnrolledAt: at, Since: at.Add(1),
		Actor: &networkengine.Actor{Type: "admin", ID: "a", Verified: true, Permission: "p", RequestID: "r"}, Reason: "why",
		EventID: "e", EventPosition: 7, EventAt: at.Add(2), UndoneEventID: "x"}
	want := operations.CaseNotice{TreeID: "t", UserID: "u", SponsorID: "s", Code: "c", EnrolledAt: at, Since: at.Add(1),
		Actor: &operations.CaseActor{Type: "admin", ID: "a", Verified: true, Permission: "p", RequestID: "r"}, Reason: "why",
		EventID: "e", EventPosition: 7, EventAt: at.Add(2), UndoneEventID: "x"}
	for from, to := range map[networkengine.NoticeKind]operations.CaseEntryKind{"tanked": "tanked", "refused": "refused",
		"placed": "placed", "dropped": "dropped", "undone": "undone"} {
		full.Kind, want.Kind = from, to
		for i, v := 0, reflect.ValueOf(full); i < v.NumField(); i++ {
			require.False(t, v.Field(i).IsZero(), "the notice under test leaves %s empty", v.Type().Field(i).Name)
		}
		cases := &recordingCases{}

		require.NoError(t, caseSubscriber(fakeNotices{notices: []networkengine.Notice{full}}, cases).Handle(t.Context(), platform.Event{}))

		assert.Equal(t, []operations.CaseNotice{want}, cases.got)
	}
	assert.Len(t, caseEntryKinds, 5)
}

func TestCaseSubscriber_StopsAtTheFirstError(t *testing.T) {
	cases := &recordingCases{err: errors.New("boom")}
	tanked := networkengine.Notice{Kind: networkengine.NoticeTanked}
	three := fakeNotices{notices: []networkengine.Notice{tanked, tanked, tanked}}

	require.EqualError(t, caseSubscriber(three, cases).Handle(t.Context(), platform.Event{}), "boom")
	assert.Len(t, cases.got, 2)

	err := caseSubscriber(fakeNotices{err: platform.ErrNotReady}, cases).Handle(t.Context(), platform.Event{})
	require.ErrorIs(t, err, platform.ErrNotReady)
	assert.Len(t, cases.got, 2)

	ended, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, caseSubscriber(three, cases).Handle(ended, platform.Event{}), context.Canceled)
	assert.Len(t, cases.got, 2)
}

func TestCaseSubscriber_RefusesANoticeKindNoEntryRecords(t *testing.T) {
	cases := &recordingCases{}
	unknown := fakeNotices{notices: []networkengine.Notice{{Kind: "transferred", EventID: "e"}}}

	err := caseSubscriber(unknown, cases).Handle(t.Context(), platform.Event{})

	require.EqualError(t, err, `event e gives a notice of kind "transferred", which no case entry records`)
	assert.Empty(t, cases.got)
}

func TestCaseSubscriber_NameAndCategories(t *testing.T) {
	sub := caseSubscriber(fakeNotices{}, &recordingCases{})

	assert.Equal(t, "operations-cases", sub.Name)
	assert.Equal(t, []string{"tree", "refusal"}, sub.Categories)
}

func TestEventsDeliver_AnUnknownEventTypeParksAndIsTriedAgainOnEachRun(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	pool := pgContainer.NewPool(t)
	unknown := uuid.NewString()
	require.NoError(t, platform.NewPostgresEventStore(pool).Append(t.Context(), networkengine.RefusalStreamName(testTreeID(1321)), -1,
		[]platform.NewEvent{{ID: unknown, Type: "refusal.from_a_newer_version", Payload: json.RawMessage(`{}`)}}))
	later := refusalEvent(t, pool, testUserID(5))

	for run := 1; run <= 2; run++ {
		stdout, _, err := executeRootCaptured("events", "deliver", "--db-url", pgContainer.DSN)

		require.EqualError(t, err, "operations-cases has 1 parked event(s) in the failed state", "run %d", run)
		assert.Contains(t, stdout, "  failed event "+unknown+",", "run %d", run)
		assert.Contains(t, stdout, `knows no event type \"refusal.from_a_newer_version\"`, "run %d", run)
		assert.Contains(t, stdout, "  blocked event "+later.ID+",", "run %d", run)
		// With the error overwritten, the next check fails unless the run writes it again.
		_, err = pool.Exec(t.Context(), `UPDATE event_deliveries_parked SET last_error = 'overwritten' WHERE event_id = $1`, unknown)
		require.NoError(t, err)
	}
}
