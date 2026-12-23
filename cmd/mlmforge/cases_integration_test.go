package main

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/mlmforge/mlmforge/internal/operations"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// caseEnv is a matrix tree written through the commands, and the database under it.
type caseEnv struct {
	pool   *pgxpool.Pool
	events platform.EventStore
	conn   []string // the flags that name the database, the worker and the tree
	tree   string
}

const (
	personA = 2 // below the root
	personB = 3 // below A
	personC = 4 // below A
	absent  = 9 // never in the tree
)

// newCaseEnv builds the tree: a root, A below it, and B and C below A.
func newCaseEnv(t *testing.T, treeNumber int) caseEnv {
	t.Helper()
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	worker := requireWorker(t)
	env := caseEnv{pool: pgContainer.NewPool(t), tree: testTreeID(treeNumber)}
	env.events = platform.NewPostgresEventStore(env.pool)
	env.conn = []string{"--db-url", pgContainer.DSN, "--worker", worker, "--tree-id", env.tree}
	root := testUserID(1)
	place := func(user, parent int, slot string) []string {
		return []string{"place", "--user-id", testUserID(user), "--parent-id", testUserID(parent), "--sponsor-id", testUserID(parent),
			"--position", slot, "--enrolled-at", "2026-09-23T12:00:00Z"}
	}
	runTree(t, env.conn, []string{"add-root", "--user-id", root, "--sponsor-id", root, "--tree-type", "matrix",
		"--matrix-width", "2", "--matrix-spillover", "breadth_first", "--enrolled-at", "2026-09-23T12:00:00Z"},
		place(personA, 1, "0"), place(personB, personA, "0"), place(personC, personA, "1"))
	return env
}

func (e caseEnv) lastEvent(t *testing.T, stream string) platform.Event {
	t.Helper()
	last, err := e.events.ReadLastEvent(t.Context(), stream)
	require.NoError(t, err)
	require.NotNil(t, last, "events in stream %s", stream)
	return *last
}

// tank removes user into the holding tank and returns the event's ID.
func (e caseEnv) tank(t *testing.T, user int) string {
	t.Helper()
	runTree(t, e.conn, []string{"remove", "--user-id", testUserID(user), "--pruning-mode", "holding_tank"})
	return e.lastEvent(t, networkengine.TreeStreamName(e.tree)).ID
}

// refuse asks for a placement of user under a sponsor who is not in the tree and returns the refusal event's ID.
func (e caseEnv) refuse(t *testing.T, user int) string {
	t.Helper()
	_, err := runTreeCmd(t, append([]string{"place", "--user-id", testUserID(user), "--sponsor-id", testUserID(absent),
		"--enrolled-at", "2026-10-01T08:00:00Z"}, e.conn...)...)
	require.ErrorContains(t, err, "SPONSOR_NOT_IN_TREE")
	return e.lastEvent(t, networkengine.RefusalStreamName(e.tree)).ID
}

// placeStuck saves and projects a placement of user under an absent sponsor, and returns its event.
func (e caseEnv) placeStuck(t *testing.T, user int) platform.Event {
	t.Helper()
	slot := 1
	p := networkengine.NodePlacedPayload{TreeID: e.tree, UserID: testUserID(user), ParentID: testUserID(1), SponsorID: testUserID(absent),
		Position: &slot, TreeType: "matrix", EnrolledAt: rejectTime}
	version := e.lastEvent(t, networkengine.TreeStreamName(e.tree)).Version
	placed := appendUnprojected(t, e.events, e.tree, version, networkengine.EventTypeNodePlaced, p)
	require.NoError(t, networkengine.NewPostgresTreeStore(e.pool).ProjectInsert(t.Context(), networkengine.TreeNodeRow{ID: placed.ID, TreeID: e.tree,
		UserID: p.UserID, ParentID: &p.ParentID, SponsorID: &p.SponsorID, Position: &slot, Depth: 1, EnrolledAt: rejectTime}, placed.Version))
	return placed
}

// runRoot runs one command from the root command over the test database.
func runRoot(args ...string) (stdout, stderr string, err error) {
	return executeRootCaptured(append(args, "--db-url", pgContainer.DSN)...)
}

// deliver runs events deliver and requires that no event is still parked.
func deliver(t *testing.T) {
	t.Helper()
	stdout, stderr, err := runRoot("events", "deliver")
	require.NoError(t, err, stderr)
	require.Regexp(t, `^operations-cases: \d+ new event\(s\) handled, 0 parked, 0 parked earlier and handled now\.\n$`, stdout)
}

// list runs cases list and returns its output.
func list(t *testing.T, args ...string) string {
	t.Helper()
	stdout, stderr, err := runRoot(append([]string{"cases", "list"}, args...)...)
	require.NoError(t, err, stderr)
	return stdout
}

var caseLine = regexp.MustCompile(`(?m)^case: (\S+)$`)

// onlyCaseID returns the ID of the one case in a list.
func onlyCaseID(t *testing.T, listed string) string {
	t.Helper()
	found := caseLine.FindAllStringSubmatch(listed, -1)
	require.Len(t, found, 1, "cases in:\n%s", listed)
	return found[0][1]
}

func show(t *testing.T, id string) string {
	t.Helper()
	stdout, stderr, err := runRoot("cases", "show", "--case-id", id)
	require.NoError(t, err, stderr)
	return stdout
}

func TestCases_ARemovalIntoTheTankListsOneCasePerPerson(t *testing.T) {
	env := newCaseEnv(t, 1314)
	require.Equal(t, "events last delivered: never\nopen cases: 0\n", list(t))
	removal := env.tank(t, personA)
	assert.Equal(t, "events last delivered: never\nopen cases: 0\n", list(t), "before the first delivery")

	deliver(t)

	got := list(t)
	require.Regexp(t, `^events last delivered: 20\d\d-\d\d-\d\dT\d\d:\d\d:\d\dZ\nopen cases: 3\n\n`, got)
	var change networkengine.NodesChangedPayload
	require.NoError(t, json.Unmarshal(env.lastEvent(t, networkengine.TreeStreamName(env.tree)).Payload, &change))
	since := change.ChangedAt.UTC().Format(time.RFC3339)
	for _, person := range [][2]string{
		{testUserID(personA), testUserID(1)},
		{testUserID(personB), testUserID(personA) + " (waiting in this tree)"},
		{testUserID(personC), testUserID(personA) + " (waiting in this tree)"},
	} {
		assert.Contains(t, got, "kind: tank\ntree: "+env.tree+"\nperson: "+person[0]+"\nsponsor: "+person[1]+
			"\nenrolled: 2026-09-23T12:00:00Z\nrefusal code: none\nwaiting since: "+since+"\n")
	}
	assert.Equal(t, 3, strings.Count(got, "opened by event: "+removal+"\n"))
	assert.Equal(t, got, list(t, "--tree-id", env.tree))
	assert.Equal(t, got, list(t, "--event-id", removal))
	assert.Contains(t, list(t, "--tree-id", testTreeID(1)), "open cases: 0\n")
	assert.Contains(t, list(t, "--event-id", uuid.NewString()), "open cases: 0\n")
}

func TestCasesList_ReadsTheDeliveryTimeBeforeTheCases(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	pool := pgContainer.NewPool(t)
	ctx := t.Context()
	_, err := pool.Exec(ctx, `INSERT INTO event_subscriptions (subscriber, position, last_finished_at) VALUES ($1, 0, '2026-10-01T00:00:00Z')`, caseSubscriberName)
	require.NoError(t, err)
	delivery, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = delivery.Rollback(context.Background()) }()
	_, err = delivery.Exec(ctx, `LOCK TABLE cases IN ACCESS EXCLUSIVE MODE`)
	require.NoError(t, err)
	type result struct {
		stdout, stderr string
		err            error
	}
	done := make(chan result, 1)
	go func() {
		var r result
		r.stdout, r.stderr, r.err = runRoot("cases", "list")
		done <- r
	}()
	require.Eventually(t, func() bool {
		var waiting int
		err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE '%FROM cases c%'`).Scan(&waiting)
		return err == nil && waiting == 1
	}, 10*time.Second, 5*time.Millisecond, "did not see exactly one lock wait on a query of the cases table within 10s")

	_, err = delivery.Exec(ctx, `UPDATE event_subscriptions SET last_finished_at = '2026-10-02T00:00:00Z'`)
	require.NoError(t, err)
	require.NoError(t, delivery.Commit(ctx))

	got := <-done
	require.NoError(t, got.err, got.stderr)
	assert.Equal(t, "events last delivered: 2026-10-01T00:00:00Z\nopen cases: 0\n", got.stdout)
}

func TestCases_PlacingOrDroppingClosesTheCaseAndNamesTheEvent(t *testing.T) {
	for command, outcome := range map[string]string{"place-from-tank": "placed", "drop-from-tank": "dropped"} {
		t.Run(command, func(t *testing.T) {
			env := newCaseEnv(t, 1315)
			removal := env.tank(t, personB)
			deliver(t)
			id := onlyCaseID(t, list(t))

			runTree(t, env.conn, []string{command, "--user-id", testUserID(personB)})
			closing := env.lastEvent(t, networkengine.TreeStreamName(env.tree))
			deliver(t)

			assert.Contains(t, list(t), "open cases: 0\n")
			got := show(t, id)
			assert.Contains(t, got, "state: closed as "+outcome+"\n")
			assert.Contains(t, got, "closed by event: "+closing.ID+"\n")
			by := `, by admin ` + testAdmin + ` (unverified), reason "` + testReason + `", event `
			assert.Contains(t, got, " tanked, sponsor "+testUserID(personA)+by+removal+"\n")
			under := map[string]string{"placed": ", sponsor " + testUserID(personA)}[outcome]
			assert.Contains(t, got, " "+outcome+under+by+closing.ID+"\n")
		})
	}
}

func TestCases_APlacementPastAWaitingSponsorClosesOnlyThatPersonsCase(t *testing.T) {
	env := newCaseEnv(t, 1322)
	env.tank(t, personA)
	deliver(t)
	before := list(t)
	_, err := runTreeCmd(t, append([]string{"place-from-tank", "--user-id", testUserID(personB)}, env.conn...)...)
	require.ErrorContains(t, err, "SPONSOR_IN_HOLDING_TANK")
	deliver(t)
	_, unchanged, _ := strings.Cut(before, "\n")
	_, after, _ := strings.Cut(list(t), "\n")
	require.Equal(t, unchanged, after, "the list after the SPONSOR_IN_HOLDING_TANK refusal")
	var id string
	require.NoError(t, env.pool.QueryRow(t.Context(), `SELECT id::text FROM cases WHERE user_id = $1`, testUserID(personB)).Scan(&id))

	runTree(t, env.conn, []string{"place-from-tank", "--user-id", testUserID(personB), "--skip-waiting-sponsor"})
	deliver(t)

	shown := show(t, id)
	assert.Contains(t, shown, "sponsor: "+testUserID(personA)+" (waiting in this tree)\n")
	assert.Contains(t, shown, "state: closed as placed\n")
	assert.Contains(t, shown, " placed, sponsor "+testUserID(1)+", by admin ")
	listed := list(t)
	assert.Contains(t, listed, "open cases: 2\n")
	assert.NotContains(t, listed, "person: "+testUserID(personB)+"\n")
	assert.Contains(t, listed, "person: "+testUserID(personC)+"\nsponsor: "+testUserID(personA)+" (waiting in this tree)\n")
}

func TestCases_APlacementUnderAnAbsentSponsorListsAndCanBeWithdrawn(t *testing.T) {
	env := newCaseEnv(t, 1316)
	refusal := env.refuse(t, 5)
	deliver(t)
	got := list(t)
	id := onlyCaseID(t, got)
	assert.Contains(t, got, "kind: refused_placement\ntree: "+env.tree+"\nperson: "+testUserID(5)+"\nsponsor: "+testUserID(absent)+
		"\nenrolled: 2026-10-01T08:00:00Z\nrefusal code: SPONSOR_NOT_IN_TREE\n")
	assert.Contains(t, got, "opened by event: "+refusal+"\n")

	stdout, stderr, err := runRoot("cases", "withdraw", "--case-id", id, "--admin-id", testAdmin, "--reason", " wrong person ")

	require.NoError(t, err, stderr)
	assert.Equal(t, "withdrew case "+id+", for person "+testUserID(5)+" in tree "+env.tree+"\n", stdout)
	assert.Contains(t, list(t), "open cases: 0\n")
	shown := show(t, id)
	assert.Contains(t, shown, "state: closed as withdrawn\n")
	assert.NotContains(t, shown, "closed by event:")
	assert.Contains(t, shown, " withdrawn, by admin "+testAdmin+` (unverified), reason "wrong person"`+"\n")
	var permission, request string
	require.NoError(t, env.pool.QueryRow(t.Context(), `SELECT permission, request_id FROM case_entries WHERE kind = 'withdrawn'`).Scan(&permission, &request))
	assert.Equal(t, "cases.withdraw", permission)
	require.NoError(t, uuid.Validate(request))

	_, _, err = runRoot("cases", "withdraw", "--case-id", id, "--admin-id", testAdmin, "--reason", "again")
	require.EqualError(t, err, "withdraw case "+id+": the case is closed as withdrawn")
	assert.Equal(t, 1, exitCode(err))

	env.refuse(t, 5)
	deliver(t)
	assert.NotEqual(t, id, onlyCaseID(t, list(t)), "the open case after a refusal that followed the withdrawal: want a new ID")
}

func TestCases_ARefusedPersonAddedAsRootIsNoLongerWaiting(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	worker := requireWorker(t)
	env := caseEnv{pool: pgContainer.NewPool(t), tree: testTreeID(1327)}
	env.events = platform.NewPostgresEventStore(env.pool)
	env.conn = []string{"--db-url", pgContainer.DSN, "--worker", worker, "--tree-id", env.tree}
	refusedRoot := appendRefusedRoot(t, env.events, env.tree, testUserID(1))
	runTree(t, env.conn, []string{"reject-event", "--event-id", refusedRoot.ID})
	person := testUserID(5)
	_, err := runTreeCmd(t, append([]string{"place", "--user-id", person, "--parent-id", testUserID(1), "--sponsor-id", testUserID(absent)}, env.conn...)...)
	require.ErrorContains(t, err, "SPONSOR_NOT_IN_TREE")
	deliver(t)
	id := onlyCaseID(t, list(t))

	runTree(t, env.conn, []string{"add-root", "--user-id", person, "--sponsor-id", person, "--tree-type", "unilevel"})
	root := env.lastEvent(t, networkengine.TreeStreamName(env.tree))
	deliver(t)

	assert.Contains(t, list(t), "open cases: 0\n")
	shown := show(t, id)
	assert.Contains(t, shown, "state: closed as placed\n")
	assert.Contains(t, shown, "closed by event: "+root.ID+"\n")

	rejection := appendUnprojected(t, env.events, env.tree, root.Version, networkengine.EventTypeEventRejected, networkengine.EventRejectedPayload{
		TreeID: env.tree, RejectedEventID: root.ID, RejectedVersion: root.Version, RejectedType: root.Type, Reason: "command test"})
	require.NoError(t, networkengine.NewPostgresTreeStore(env.pool).ProjectRejection(t.Context(), env.tree, root.ID, rejection.ID, rejection.Version))
	deliver(t)
	assert.Contains(t, show(t, id), "state: open\n", "after the root was rejected")
}

// closedOutput refuses every write.
type closedOutput struct{}

func (closedOutput) Write([]byte) (int, error) { return 0, errors.New("the output is closed") }

func TestCasesWithdraw_SucceedsWhenItsOutputCannotBeWritten(t *testing.T) {
	env := newCaseEnv(t, 1326)
	env.refuse(t, 5)
	deliver(t)
	id := onlyCaseID(t, list(t))
	root := newRootCmd()
	root.SetOut(closedOutput{})
	root.SetArgs([]string{"cases", "withdraw", "--case-id", id, "--admin-id", testAdmin, "--reason", "r", "--db-url", pgContainer.DSN})

	require.NoError(t, root.Execute())

	assert.Contains(t, show(t, id), "state: closed as withdrawn\n")
}

func TestCases_ARefusedRemovalOpensNoCase(t *testing.T) {
	env := newCaseEnv(t, 1317)
	_, err := runTreeCmd(t, append([]string{"remove", "--user-id", testUserID(personA)}, env.conn...)...)
	require.ErrorContains(t, err, "REMOVAL_DOWNLINE_DOES_NOT_FIT")
	refusals, err := env.events.ReadStream(t.Context(), networkengine.RefusalStreamName(env.tree), 1, 0)
	require.NoError(t, err)
	require.Len(t, refusals, 1)
	require.Contains(t, string(refusals[0].Payload), "REMOVAL_DOWNLINE_DOES_NOT_FIT")

	deliver(t)

	assert.Contains(t, list(t), "open cases: 0\n")
}

func TestCases_AStuckTreeDoesNotHoldUpAnother(t *testing.T) {
	stuck := newCaseEnv(t, 1323)
	slot := 1
	placed := appendUnprojected(t, stuck.events, stuck.tree, stuck.lastEvent(t, networkengine.TreeStreamName(stuck.tree)).Version,
		networkengine.EventTypeNodePlaced, networkengine.NodePlacedPayload{TreeID: stuck.tree, UserID: testUserID(5),
			ParentID: testUserID(1), SponsorID: testUserID(absent), Position: &slot, TreeType: "matrix", EnrolledAt: rejectTime})
	other := stuck
	other.tree = testTreeID(1324)
	other.conn = append(append([]string{}, stuck.conn[:len(stuck.conn)-1]...), other.tree)
	root, recruit := testUserID(11), testUserID(12)
	runTree(t, other.conn, []string{"add-root", "--user-id", root, "--sponsor-id", root, "--tree-type", "matrix",
		"--matrix-width", "2", "--matrix-spillover", "breadth_first"},
		[]string{"place", "--user-id", recruit, "--parent-id", root, "--sponsor-id", root, "--position", "0"})
	removal := other.tank(t, 12)

	stdout, stderr, err := runRoot("events", "deliver")

	require.NoError(t, err, stderr)
	require.Contains(t, stdout, "  not_ready event "+placed.ID)
	listed := list(t)
	onlyCaseID(t, listed)
	assert.Contains(t, listed, "tree: "+other.tree+"\nperson: "+recruit+"\n")
	assert.Contains(t, listed, "opened by event: "+removal+"\n")
}

func TestCases_APlacementRejectedAfterDeliveryReopensTheCase(t *testing.T) {
	env := newCaseEnv(t, 1318)
	env.tank(t, personB)
	deliver(t)
	opened := list(t)
	id := onlyCaseID(t, opened)
	placed := env.placeStuck(t, personB)
	deliver(t)
	require.Contains(t, list(t), "open cases: 0\n")
	require.Contains(t, show(t, id), " placed, sponsor "+testUserID(absent)+", by not recorded, event "+placed.ID+"\n")

	runTree(t, env.conn, []string{"reject-event", "--event-id", placed.ID})
	deliver(t)

	_, before, _ := strings.Cut(opened, "\n")
	_, after, _ := strings.Cut(list(t), "\n")
	assert.Equal(t, before, after, "the list after the time of the last delivery")
	assert.Contains(t, show(t, id), "state: open\n")
	assert.Contains(t, show(t, id), " undone, by admin "+testAdmin+" (unverified)")
}

// sourceThen calls its then function once, after noticeSource returns the notices of the event eventID.
type sourceThen struct {
	noticeSource
	eventID string
	then    func()
}

func (s *sourceThen) Notices(ctx context.Context, e platform.Event) ([]networkengine.Notice, error) {
	notices, err := s.noticeSource.Notices(ctx, e)
	if e.ID == s.eventID && s.then != nil {
		then := s.then
		s.then = nil
		then()
	}
	return notices, err
}

func TestCases_ARunThatLostItsLockClosesNoCaseForARejectedPlacement(t *testing.T) {
	env := newCaseEnv(t, 1326)
	env.tank(t, personB)
	deliver(t)
	id := onlyCaseID(t, list(t))
	before := show(t, id)
	placed := env.placeStuck(t, personB)
	overtaken := false
	late := func(pool *pgxpool.Pool) platform.Subscriber {
		reader := networkengine.NewNoticeReader(platform.NewPostgresEventStore(pool), networkengine.NewPostgresTreeStore(pool))
		return caseSubscriber(&sourceThen{noticeSource: reader, eventID: placed.ID, then: func() {
			var ended int
			require.NoError(t, env.pool.QueryRow(t.Context(), `SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity
				WHERE application_name = 'mlmforge-delivery-lock'`).Scan(&ended))
			require.Equal(t, 1, ended, "lock sessions ended")
			runTree(t, env.conn, []string{"reject-event", "--event-id", placed.ID})
			deliver(t)
			overtaken = true
		}}, operations.NewPostgresCases(pool))
	}
	target, err := resolveDBURL(pgContainer.DSN)
	require.NoError(t, err)
	var out cmdOutput

	err = deliverEvents(t.Context(), &out.stdout, &out.stderr, target, []subscriberFor{late})

	require.Error(t, err)
	require.True(t, overtaken, "overtaken is false: the callback that runs the second delivery did not reach its end")
	deliver(t)
	assert.Equal(t, before, show(t, id))
}

func TestCases_RollingTheTablesBackAndForwardKeepsTheOpenCases(t *testing.T) {
	env := newCaseEnv(t, 1327)
	env.tank(t, personA)
	env.refuse(t, 5)
	appendUnprojected(t, env.events, env.tree, env.lastEvent(t, networkengine.TreeStreamName(env.tree)).Version,
		networkengine.EventTypeNodePlaced, networkengine.NodePlacedPayload{TreeID: env.tree, UserID: testUserID(6),
			ParentID: testUserID(1), SponsorID: testUserID(1), TreeType: "matrix", EnrolledAt: rejectTime})
	run := func() string {
		stdout, stderr, err := runRoot("events", "deliver")
		require.NoError(t, err, stderr)
		require.Contains(t, stdout, "  not_ready event ")
		_, cases, _ := strings.Cut(list(t), "\n")
		return caseLine.ReplaceAllString(cases, "case:")
	}
	want := run()
	require.Contains(t, want, "open cases: 4\n")
	_, err := env.pool.Exec(t.Context(), `INSERT INTO event_subscriptions (subscriber, position) VALUES ('another', 1)`)
	require.NoError(t, err)
	_, err = env.pool.Exec(t.Context(), `INSERT INTO event_deliveries_parked (subscriber, event_id, ordering_key, position, state, last_error)
		VALUES ('another', gen_random_uuid(), 'k', 1, 'failed', '')`)
	require.NoError(t, err)
	up := func() error {
		_, _, err := runRoot("migrate", "up", "--migrations", platform.FindMigrationsDir(t))
		return err
	}
	t.Cleanup(func() { assert.NoError(t, up()) })

	migrateTo(t, pgContainer.DSN, 16)

	for _, table := range []string{"event_subscriptions", "event_deliveries_parked"} {
		var own, others int
		require.NoError(t, env.pool.QueryRow(t.Context(), `SELECT count(*) FILTER (WHERE subscriber = $1),
			count(*) FILTER (WHERE subscriber = 'another') FROM `+table, caseSubscriberName).Scan(&own, &others))
		assert.Equal(t, 0, own, "%s rows of %s", table, caseSubscriberName)
		assert.Equal(t, 1, others, "%s rows of another subscriber", table)
	}
	require.NoError(t, up())
	assert.Contains(t, list(t), "open cases: 0\n")
	assert.Equal(t, want, run())
}

func TestCases_RollingTheTablesBackWaitsForAChangeInProgress(t *testing.T) {
	const caseID, user = "00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002"
	const aCase = `INSERT INTO cases (id, kind, tree_id, user_id, enrolled_at, opened_at, opened_by_event_id, opened_position)
		VALUES ('` + caseID + `', 'refused_placement', gen_random_uuid(), '` + user + `', now(), now(), gen_random_uuid(), 1)`
	for name, tc := range map[string]struct{ seed, first, second string }{
		"a delivery that parks an event": {
			`INSERT INTO event_subscriptions (subscriber, position) VALUES ('` + caseSubscriberName + `', 1)`,
			`UPDATE event_subscriptions SET position = 2`,
			`INSERT INTO event_deliveries_parked (subscriber, event_id, ordering_key, position, state, last_error)
				VALUES ('` + caseSubscriberName + `', gen_random_uuid(), 'k', 2, 'failed', '')`,
		},
		"a withdrawal": {
			aCase,
			`SELECT 1 FROM cases FOR UPDATE`,
			`INSERT INTO case_entries (case_id, user_id, kind, happened_at, actor_type, actor_id, reason)
				VALUES ('` + caseID + `', '` + user + `', 'withdrawn', now(), 'admin', 'a', 'r')`,
		},
		"a placement notice": {
			aCase,
			`INSERT INTO case_events (event_id, undone) VALUES (gen_random_uuid(), false)`,
			`SELECT 1 FROM cases FOR UPDATE`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			if pgContainer == nil {
				t.Skip("Postgres container not available")
			}
			ctx := t.Context()
			pool := pgContainer.NewPool(t)
			_, err := pool.Exec(ctx, tc.seed)
			require.NoError(t, err)
			m, err := migrate.New("file://"+platform.FindMigrationsDir(t), pgContainer.DSN)
			require.NoError(t, err)
			t.Cleanup(func() { _, _ = m.Close() })
			t.Cleanup(func() { assert.NoError(t, m.Up()) })
			change, err := pool.Begin(ctx)
			require.NoError(t, err)
			defer func() { _ = change.Rollback(context.Background()) }()
			_, err = change.Exec(ctx, tc.first)
			require.NoError(t, err)
			var downErr error
			down := make(chan struct{})
			go func() {
				defer close(down)
				downErr = m.Migrate(16)
			}()
			t.Cleanup(func() { <-down })
			require.Eventually(t, func() bool {
				var waiting int
				err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
					WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE '%DROP TABLE%'`).Scan(&waiting)
				return err == nil && waiting == 1
			}, 10*time.Second, 5*time.Millisecond, "did not see exactly one lock wait on a DROP TABLE query within 10s")

			_, err = change.Exec(ctx, tc.second)
			require.NoError(t, err)
			require.NoError(t, change.Commit(ctx))

			<-down
			require.NoError(t, downErr)
		})
	}
}

func TestCases_APlacementRejectedBeforeDeliveryLeavesTheCaseOpen(t *testing.T) {
	env := newCaseEnv(t, 1319)
	env.tank(t, personB)
	slot := 1
	placed := appendUnprojected(t, env.events, env.tree, env.lastEvent(t, networkengine.TreeStreamName(env.tree)).Version,
		networkengine.EventTypeNodePlaced, networkengine.NodePlacedPayload{TreeID: env.tree, UserID: testUserID(personB),
			ParentID: testUserID(1), SponsorID: testUserID(absent), Position: &slot, TreeType: "matrix", EnrolledAt: rejectTime})
	stdout, stderr, err := runRoot("events", "deliver")
	require.NoError(t, err, stderr)
	require.Contains(t, stdout, "  not_ready event "+placed.ID)

	runTree(t, env.conn, []string{"reject-event", "--event-id", placed.ID})
	stdout, stderr, err = runRoot("events", "deliver")

	require.NoError(t, err, stderr)
	assert.Equal(t, "operations-cases: 1 new event(s) handled, 0 parked, 1 parked earlier and handled now.\n", stdout)
	shown := show(t, onlyCaseID(t, list(t)))
	assert.NotContains(t, shown, " placed,")
	assert.NotContains(t, shown, " undone,")
}

func TestCases_DeliveringTheWholeHistoryAgainChangesNothing(t *testing.T) {
	env := newCaseEnv(t, 1325)
	env.tank(t, personB)
	runTree(t, env.conn, []string{"place-from-tank", "--user-id", testUserID(personB)})
	env.tank(t, personB)
	runTree(t, env.conn, []string{"drop-from-tank", "--user-id", testUserID(personB)})
	env.refuse(t, 5)
	env.tank(t, personA)
	deliver(t)
	tables := func() []string {
		rows, err := env.pool.Query(t.Context(), `SELECT row_to_json(c)::text FROM cases c
			UNION ALL SELECT row_to_json(e)::text FROM case_entries e
			UNION ALL SELECT row_to_json(v)::text FROM case_events v ORDER BY 1`)
		require.NoError(t, err)
		out, err := pgx.CollectRows(rows, pgx.RowTo[string])
		require.NoError(t, err)
		return out
	}
	want := tables()
	require.Contains(t, list(t), "open cases: 3\n")
	_, err := env.pool.Exec(t.Context(), `DELETE FROM event_subscriptions`)
	require.NoError(t, err)

	stdout, stderr, err := runRoot("events", "deliver")

	require.NoError(t, err, stderr)
	assert.Equal(t, "operations-cases: 10 new event(s) handled, 0 parked, 0 parked earlier and handled now.\n", stdout)
	assert.Equal(t, want, tables())
}

func TestCasesWithdraw_Refusals(t *testing.T) {
	env := newCaseEnv(t, 1320)
	env.tank(t, personB)
	deliver(t)
	id := onlyCaseID(t, list(t))
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"a tank case": {[]string{"--case-id", id, "--admin-id", testAdmin, "--reason", "r"},
			"withdraw case " + id + ": the case is a tank case, and only a refused_placement case can be withdrawn"},
		"no admin":    {[]string{"--case-id", id, "--reason", "r"}, `required flag(s) "admin-id" not set`},
		"no reason":   {[]string{"--case-id", id, "--admin-id", testAdmin}, `required flag(s) "reason" not set`},
		"no case":     {[]string{"--admin-id", testAdmin, "--reason", "r"}, `required flag(s) "case-id" not set`},
		"blank admin": {[]string{"--case-id", id, "--admin-id", " ", "--reason", "r"}, "withdraw case " + id + ": the request names no admin"},
		"nil admin": {[]string{"--case-id", id, "--admin-id", uuid.Nil.String(), "--reason", "r"},
			"withdraw case " + id + ": the admin ID is the nil UUID"},
		"blank reason": {[]string{"--case-id", id, "--admin-id", testAdmin, "--reason", " "}, `--reason " " is blank`},
		"blank case":   {[]string{"--case-id", "", "--admin-id", testAdmin, "--reason", "r"}, `withdraw a case: the case ID "" is not a UUID`},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := runRoot(append([]string{"cases", "withdraw"}, tc.args...)...)

			require.EqualError(t, err, tc.want)
			assert.Equal(t, 1, exitCode(err))
			assert.Contains(t, show(t, id), "state: open\n")
		})
	}
}

func TestCasesShowAndList_Refusals(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	pgContainer.NewPool(t)
	unknown := uuid.NewString()
	for want, args := range map[string][]string{
		"read case " + unknown + ": " + operations.ErrCaseNotFound.Error(): {"show", "--case-id", unknown},
		`read a case: the case ID "x" is not a UUID`:                       {"show", "--case-id", "x"},
		`required flag(s) "case-id" not set`:                               {"show"},
		"--tree-id was given an empty value":                               {"list", "--tree-id", ""},
		"--event-id was given an empty value":                              {"list", "--event-id", " "},
		`list open cases: the tree ID "x" is not a UUID`:                   {"list", "--tree-id", "x"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			_, _, err := runRoot(append([]string{"cases"}, args...)...)

			require.EqualError(t, err, want)
		})
	}
}
