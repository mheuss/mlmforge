package networkengine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/mlmforge/mlmforge/internal/platform"
)

// boardClock adds up what the parts of a command took. planning includes
// sponsors, and postgres includes the sponsors' queries.
type boardClock struct {
	total, postgres, engine, sponsors, planning time.Duration
	answered                                    time.Time // when the engine last answered
}

type startedAt struct{}

func (c *boardClock) begin(ctx context.Context) context.Context {
	return context.WithValue(ctx, startedAt{}, time.Now())
}

func (c *boardClock) end(ctx context.Context) {
	c.postgres += time.Since(ctx.Value(startedAt{}).(time.Time))
}

func (c *boardClock) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return c.begin(ctx)
}
func (c *boardClock) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	c.end(ctx)
}
func (c *boardClock) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return c.begin(ctx)
}
func (c *boardClock) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (c *boardClock) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	c.end(ctx)
}

// timedTransport times the engine's calls. Planning runs from the last read of the boards to the check.
type timedTransport struct {
	EngineTransport
	clock *boardClock
}

func (t timedTransport) Call(ctx context.Context, op string, params json.RawMessage) (json.RawMessage, error) {
	if op == "check_board_change" {
		t.clock.planning += time.Since(t.clock.answered)
	}
	start := time.Now()
	answer, err := t.EngineTransport.Call(ctx, op, params)
	t.clock.answered = time.Now()
	t.clock.engine += t.clock.answered.Sub(start)
	return answer, err
}

// timedBoardStore times the sponsor lines it gives out.
type timedBoardStore struct {
	BoardStore
	clock *boardClock
}

func (s timedBoardStore) SponsorLines(structureID, treeID string) SponsorLines {
	return timedLines{s.BoardStore.SponsorLines(structureID, treeID), s.clock}
}

type timedLines struct {
	SponsorLines
	clock *boardClock
}

func (l timedLines) JoinerLine(ctx context.Context, person string) (SponsorLine, error) {
	defer l.read(time.Now())
	return l.SponsorLines.JoinerLine(ctx, person)
}

func (l timedLines) LinesOf(ctx context.Context, people ...string) ([]SponsorLine, error) {
	defer l.read(time.Now())
	return l.SponsorLines.LinesOf(ctx, people...)
}

func (l timedLines) read(from time.Time) { l.clock.sponsors += time.Since(from) }

// measuredLines are the sponsor lines of the people in a measured history.
type measuredLines map[string]string

func (l measuredLines) JoinerLine(_ context.Context, person string) (SponsorLine, error) {
	return l.line(person), nil
}

func (l measuredLines) LinesOf(_ context.Context, people ...string) ([]SponsorLine, error) {
	lines := make([]SponsorLine, 0, len(people))
	for _, person := range people {
		lines = append(lines, l.line(person))
	}
	return lines, nil
}

func (measuredLines) Close(context.Context)             {}
func (measuredLines) MissingSponsors() []MissingSponsor { return nil }

func (l measuredLines) line(person string) SponsorLine {
	line := SponsorLine{InTree: true, SponsorID: l[person]}
	for sponsor := line.SponsorID; sponsor != ""; sponsor = l[sponsor] {
		line.Above = append(line.Above, sponsor)
	}
	return line
}

// measuredBoards is a saved board plan that grows. Its draft plans the changes.
type measuredBoards struct {
	env      *boardEnv
	seeder   *pgxpool.Pool // its commits do not wait for the disk
	draft    *boardDraft
	sponsors measuredLines
	people   int   // the number of the last person named
	at       int64 // the time of the last change
	version  int64
}

// newMeasuredBoards saves a board plan of this shape, and joins people to it.
func newMeasuredBoards(t *testing.T, worker string, shape boardShape, people int) *measuredBoards {
	t.Helper()
	ctx := context.Background()
	env := newEmptyBoardEnv(t)
	env.worker = worker
	config, err := pgxpool.ParseConfig(env.dsn)
	require.NoError(t, err)
	config.ConnConfig.RuntimeParams["synchronous_commit"] = "off"
	seeder, err := pgxpool.NewWithConfig(ctx, config)
	require.NoError(t, err)
	t.Cleanup(seeder.Close)

	settings := savedBoardSettings()
	settings.Width, settings.Height, settings.Rules = shape.width, shape.height, sponsorBoards()
	env.saveBoardEvent(t, EventTypeBoardCreated, newBoardPlanCreated(boardStructure, settings))
	require.NoError(t, NewPostgresBoardStore(seeder).ProjectCreated(ctx, boardStructure, settings))
	m := &measuredBoards{env: env, seeder: seeder, sponsors: measuredLines{}, at: settings.CreatedAt, version: 1}
	m.hold(t, &BoardPlanState{Width: shape.width, Height: shape.height, NextBoardSeq: 1,
		Boards: []BoardState{{BoardID: settings.FirstBoardID, CreatedAt: settings.CreatedAt}}})
	var joins []BoardPlanChangedPayload
	for range people {
		joins = append(joins, m.join(t, m.usualSponsor()))
	}
	m.save(t, joins)
	return m
}

// hold starts a new draft from state.
func (m *measuredBoards) hold(t *testing.T, state *BoardPlanState) {
	t.Helper()
	m.draft = &boardDraft{policy: boardPolicyFor(t, sponsorBoards()), lines: m.sponsors, newID: uuid.NewString, maxBytes: maxBoardChangeBytes}
	m.draft.load(state)
}

// usualSponsor is the next person's sponsor: person n's is person n/2, and person 1 has none.
func (m *measuredBoards) usualSponsor() string {
	if m.people == 0 {
		return ""
	}
	return testUserUUID((m.people + 1) / 2)
}

// newPerson names the next person, and gives them a sponsor.
func (m *measuredBoards) newPerson(sponsor string) string {
	m.people++
	user := testUserUUID(m.people)
	m.sponsors[user] = sponsor
	return user
}

// join plans a new person's join under sponsor.
func (m *measuredBoards) join(t *testing.T, sponsor string) BoardPlanChangedPayload {
	t.Helper()
	joined := &BoardJoined{UserID: m.newPerson(sponsor)}
	if sponsor != "" {
		joined.SponsorID = &sponsor
	}
	return m.plan(t, BoardOperationJoin, joined, joined.UserID, m.draft.seatAndCycle)
}

// leave plans a person's leave.
func (m *measuredBoards) leave(t *testing.T, person string) BoardPlanChangedPayload {
	t.Helper()
	return m.plan(t, BoardOperationLeave, nil, person, m.draft.takeOff)
}

func (m *measuredBoards) plan(t *testing.T, operation string, joined *BoardJoined, person string,
	change func(context.Context, string) error) BoardPlanChangedPayload {
	t.Helper()
	ctx, d := context.Background(), m.draft
	m.at++
	d.at, d.bytes, d.change = m.at, 0, BoardChange{Joined: joined}
	require.NoError(t, d.cycleFullBoards(ctx))
	require.NoError(t, change(ctx, person))
	return BoardPlanChangedPayload{Schema: boardSchema, StructureID: boardStructure, ChangedAt: time.Unix(m.at, 0).UTC(), Policy: policyNameV1,
		Operation: operation, Steps: d.change.Steps, Cycles: nonNilList(d.change.Cycles), Joined: joined, Request: BoardChangeRequest{UserID: person}}
}

// save stores planned changes: their events, their rows, and the joiners' places in the sponsor tree.
func (m *measuredBoards) save(t *testing.T, changes []BoardPlanChangedPayload) {
	t.Helper()
	ctx, store := context.Background(), NewPostgresBoardStore(m.seeder)
	meta, err := newTreeEventMetadata(testActor, testReason)
	require.NoError(t, err)
	for part := range slices.Chunk(changes, measuredBatch) {
		var events []platform.NewEvent
		var joined []string
		for _, c := range part {
			event, err := newTreeEvent(EventTypeBoardChanged, c, meta)
			require.NoError(t, err)
			events = append(events, event)
			if c.Joined != nil {
				joined = append(joined, c.Joined.UserID)
			}
		}
		m.addToTree(t, joined...)
		require.NoError(t, platform.NewPostgresEventStore(m.seeder).Append(ctx, BoardStreamName(boardStructure), m.version, events))
		for i, c := range part {
			m.version++
			require.NoError(t, store.ProjectChange(ctx, boardStructure, storedBoardChange{version: m.version, eventID: events[i].ID,
				at: c.ChangedAt, operation: c.Operation, change: c.change()}))
		}
	}
}

// addToTree gives people their places in the sponsor tree.
func (m *measuredBoards) addToTree(t *testing.T, people ...string) {
	t.Helper()
	sponsors := make([]*string, len(people))
	for i, person := range people {
		if sponsor := m.sponsors[person]; sponsor != "" {
			sponsors[i] = &sponsor
		}
	}
	_, err := m.seeder.Exec(context.Background(), `INSERT INTO tree_nodes (tree_id, user_id, parent_id, sponsor_id, depth, enrolled_at, placed_version)
		SELECT $1, p.user_id, p.sponsor_id, p.sponsor_id, CASE WHEN p.sponsor_id IS NULL THEN 0 ELSE 1 END, $4, 1
		FROM unnest($2::text[]::uuid[], $3::text[]::uuid[]) AS p(user_id, sponsor_id)`, writerTree, people, sponsors, writeTime)
	require.NoError(t, err)
}

// open returns the boards that have both people and room, the one with the fewest people first.
func (m *measuredBoards) open() []*draftBoard {
	open := slices.DeleteFunc(slices.Clone(m.draft.boards), func(b *draftBoard) bool { return len(b.people) == 0 || m.draft.full(b) })
	slices.SortStableFunc(open, func(a, b *draftBoard) int { return cmp.Compare(len(a.people), len(b.people)) })
	return open
}

// leadUp stores a snapshot, then saves later joins that leave a board one seat short. It returns that board.
func (m *measuredBoards) leadUp(t *testing.T, later int) *draftBoard {
	t.Helper()
	m.snapshot(t)
	var joins []BoardPlanChangedPayload
	for left := later; left > 0; left-- {
		open := m.open()
		emptiest, fullest := open[0], open[len(open)-1]
		sponsor := m.usualSponsor()
		switch short := m.draft.seats - 1 - len(fullest.people); {
		case short >= left:
			sponsor = fullest.people[0]
		case left <= m.draft.seats:
			sponsor = emptiest.people[0]
		}
		joins = append(joins, m.join(t, sponsor))
	}
	m.save(t, joins)
	open := m.open()
	fullest := open[len(open)-1]
	require.Len(t, fullest.people, m.draft.seats-1, "the fullest board with room")
	return fullest
}

// snapshot stores a snapshot of the plan as it is now, unless one is there.
func (m *measuredBoards) snapshot(t *testing.T) {
	t.Helper()
	stored, _, err := m.env.snapshots.Get(context.Background(), boardStructure)
	require.NoError(t, err)
	if stored.Version != m.version {
		m.env.takeSnapshot(t)
	}
}

// reload brings the draft level with what is saved.
func (m *measuredBoards) reload(t *testing.T) {
	t.Helper()
	_, state := m.env.load(t)
	m.hold(t, state)
	version, _, err := m.env.store.ProjectedVersion(context.Background(), boardStructure)
	require.NoError(t, err)
	m.version = version
}

// timed runs command through a writer over a fresh worker, and returns what its parts took.
func (m *measuredBoards) timed(t *testing.T, command func(w *BoardWriter) error) boardClock {
	t.Helper()
	ctx, clock := context.Background(), &boardClock{}
	_, err := m.seeder.Exec(ctx, `ANALYZE events, tree_nodes, boards, board_seats, board_members`)
	require.NoError(t, err)
	config, err := pgxpool.ParseConfig(m.env.dsn)
	require.NoError(t, err)
	config.ConnConfig.Tracer = clock
	pool, err := pgxpool.NewWithConfig(ctx, config)
	require.NoError(t, err)
	defer pool.Close()

	start := time.Now()
	worker, err := NewStdioTransport(m.env.worker)
	require.NoError(t, err)
	engine, err := newCheckedClient(ctx, timedTransport{worker, clock})
	require.NoError(t, err)
	defer func() { _ = engine.Stop() }()
	err = command(NewBoardWriter(platform.NewPostgresEventStore(pool), timedBoardStore{NewPostgresBoardStore(pool), clock},
		NewPostgresSnapshotStore(pool), engine, NewPostgresTreeLocker(m.env.dsn)))
	clock.total = time.Since(start)
	require.NoError(t, err)
	return *clock
}

// checkTime returns how long the engine takes to check, rounds times, a join that splits a board one seat short.
// The join is not saved, so the draft cannot be used after it.
func (m *measuredBoards) checkTime(t *testing.T, short *draftBoard, rounds int) time.Duration {
	t.Helper()
	ctx, w := context.Background(), m.env.writer(t)
	_, err := w.Load(ctx, boardStructure)
	require.NoError(t, err)
	// With this limit the change is always a seat, a split and a return.
	m.draft.policy.MaxCascadeDepth = 1
	change := m.join(t, short.people[0])
	require.Len(t, change.Steps, 3)
	start := time.Now()
	for range rounds {
		require.NoError(t, w.engine.CheckBoardChange(ctx, boardStructure, change.Steps, change.ChangedAt.Unix()))
	}
	return time.Since(start)
}

// boardReport receives one measurement. A limit of zero means there is none.
type boardReport func(name string, limit time.Duration, c boardClock)

// measureBoards times commands on one board plan of at least people people.
func measureBoards(t *testing.T, worker string, shape boardShape, people int, report boardReport) {
	t.Helper()
	ctx, later := context.Background(), min(snapshotInterval-1, people/2)
	m := newMeasuredBoards(t, worker, shape, people)
	load := func(w *BoardWriter) error {
		_, err := w.Load(ctx, boardStructure)
		return err
	}
	for _, c := range []struct {
		name    string
		request func(short *draftBoard) boardRequest
	}{
		{"join that fills a board", func(short *draftBoard) boardRequest {
			joiner := m.newPerson(short.people[0])
			m.addToTree(t, joiner)
			return boardRequest{op: boardJoin, people: []string{joiner}}
		}},
		{"leave from the top of a board one short", func(short *draftBoard) boardRequest {
			return boardRequest{op: boardLeave, people: short.people[:1]}
		}},
		{"dissolve a board one short", func(short *draftBoard) boardRequest {
			return boardRequest{op: boardDissolve, boardID: short.id}
		}},
	} {
		request := c.request(m.leadUp(t, later))
		m.at++
		request.at = m.at
		report("the rebuild alone, before a "+c.name, 0, m.timed(t, load))
		report(c.name, 5*time.Second, m.timed(t, func(w *BoardWriter) error {
			res, err := askBoards(w, request)
			return errors.Join(err, res.ProjectionErr, res.ReleaseErr)
		}))
		m.reload(t)
	}

	m.snapshot(t)
	report("rebuild from a snapshot", 3*time.Second, m.timed(t, load))
	var leaves []BoardPlanChangedPayload
	for range later {
		open := m.open()
		leaves = append(leaves, m.leave(t, open[len(open)-1].people[0]))
	}
	m.save(t, leaves)
	report("rebuild from a snapshot and later leaves from the top", 5*time.Second, m.timed(t, load))
	_, err := m.seeder.Exec(ctx, `DELETE FROM tree_snapshots`)
	require.NoError(t, err)
	report("replay every join and the changes after them", time.Minute, m.timed(t, load))
	m.env.load(t) // the rows still match the engine

	const rounds = 200
	many := m.checkTime(t, m.leadUp(t, later), rounds)
	small := newMeasuredBoards(t, worker, shape, min(1000, people/2))
	few := small.checkTime(t, small.leadUp(t, later), rounds)
	report(fmt.Sprintf("%d checks of a split, without the apply; %s with %d people", rounds, few.Round(time.Millisecond), small.people), 2*few, boardClock{total: many, engine: many})
}

// largeChangeBoards is how many full boards make one change of about 30 MiB.
var largeChangeBoards = map[boardShape]int{{5, 4}: 1000, {2, 1}: 23_000}

// measureLargeChange times the check, the apply and the store of one change that starts with at least count full boards.
func measureLargeChange(t *testing.T, worker string, shape boardShape, count int, report boardReport) int {
	t.Helper()
	ctx, env := context.Background(), newEmptyBoardEnv(t)
	env.worker = worker
	settings := savedBoardSettings()
	settings.Width, settings.Height = shape.width, shape.height
	engine, store := env.engine(t), NewPostgresBoardStore(env.pool)
	require.NoError(t, engine.CreateChangeSetBoardPlan(ctx, boardStructure, shape.width, shape.height, settings.FirstBoardID, settings.CreatedAt))
	require.NoError(t, store.ProjectCreated(ctx, boardStructure, settings))
	fillBoards(t, engine, settings, count)
	state, err := engine.GetBoardPlan(ctx, boardStructure)
	require.NoError(t, err)
	storeBoards(t, env.pool, state)

	planner := newBoardPlanner(engine, boardStructure, boardPolicyFor(t, settings.Rules), func() SponsorLines { return measuredLines{} })
	at := writeTime.Add(time.Hour)
	change, err := planner.PlanCompress(ctx, nil, at.Unix())
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(change.Cycles), count)
	payload, err := json.Marshal(BoardPlanChangedPayload{Schema: boardSchema, StructureID: boardStructure, ChangedAt: at, Policy: policyNameV1,
		Operation: BoardOperationCompress, Steps: change.Steps, Cycles: change.Cycles})
	require.NoError(t, err)
	require.LessOrEqual(t, len(payload), platform.MaxJSONFieldBytes)

	start := time.Now()
	require.NoError(t, engine.CheckBoardChange(ctx, boardStructure, change.Steps, at.Unix()))
	require.NoError(t, engine.ApplyBoardChange(ctx, boardStructure, change.Steps, at.Unix(), nextEventUUID()))
	applied := time.Now()
	require.NoError(t, store.ProjectChange(ctx, boardStructure, storedBoardChange{version: 2, eventID: nextEventUUID(), at: at,
		operation: BoardOperationCompress, change: change}))
	stored := time.Now()
	report(fmt.Sprintf("check, apply and store %d cycles in %.1f MiB", len(change.Cycles), float64(len(payload))/(1<<20)), 30*time.Second,
		boardClock{total: stored.Sub(start), engine: applied.Sub(start), postgres: stored.Sub(applied)})

	state, err = engine.GetBoardPlan(ctx, boardStructure)
	require.NoError(t, err)
	_, rows, err := store.ProjectedRows(ctx, boardStructure)
	require.NoError(t, err)
	require.Empty(t, boardDifference(state, rows.state()))
	return len(payload)
}

// fillBoards gives the engine at least count boards, and fills them all.
func fillBoards(t *testing.T, engine BoardPlanEngine, settings boardPlanSettings, count int) {
	t.Helper()
	ctx, person := context.Background(), 0
	d := &boardDraft{policy: boardPolicyFor(t, settings.Rules), newID: uuid.NewString, at: settings.CreatedAt, maxBytes: math.MaxInt}
	d.load(&BoardPlanState{Width: settings.Width, Height: settings.Height, NextBoardSeq: 1,
		Boards: []BoardState{{BoardID: settings.FirstBoardID, CreatedAt: settings.CreatedAt}}})
	send := func() {
		if len(d.change.Steps) > 0 {
			require.NoError(t, engine.ApplyBoardChange(ctx, boardStructure, d.change.Steps, d.at, nextEventUUID()))
			d.change = BoardChange{}
		}
	}
	fill := func(b *draftBoard) {
		for !d.full(b) {
			person++
			position := uint32(len(b.people))
			b.people = append(b.people, testUserUUID(person))
			require.NoError(t, d.record(BoardStep{Kind: BoardStepSeat, BoardID: b.id, UserID: testUserUUID(person), Position: &position}))
			if len(d.change.Steps) >= measuredBatch {
				send()
			}
		}
	}
	for len(d.boards) < count {
		b := d.boards[0]
		fill(b)
		_, err := d.split(b)
		require.NoError(t, err)
	}
	for _, b := range d.boards {
		fill(b)
	}
	send()
}

// storeBoards makes the open boards and their seats those of state. It stores no members.
func storeBoards(t *testing.T, pool *pgxpool.Pool, state *BoardPlanState) {
	t.Helper()
	ctx := context.Background()
	var boards, seats [][]any
	for _, b := range state.Boards {
		boards = append(boards, []any{boardStructure, b.BoardID, b.Seq, b.ParentBoardID, time.Unix(b.CreatedAt, 0), time.Unix(b.LastActivityAt, 0), int64(1)})
		for i, person := range b.UserIDs {
			seats = append(seats, []any{boardStructure, b.BoardID, int64(1), int32(0), int32(i), person})
		}
	}
	_, err := pool.Exec(ctx, `DELETE FROM boards`)
	require.NoError(t, err)
	_, err = pool.CopyFrom(ctx, pgx.Identifier{"boards"},
		[]string{"structure_id", "board_id", "seq", "parent_board_id", "created_at", "last_activity_at", "opened_version"}, pgx.CopyFromRows(boards))
	require.NoError(t, err)
	_, err = pool.CopyFrom(ctx, pgx.Identifier{"board_seats"},
		[]string{"structure_id", "board_id", "seated_version", "seated_step", "seated_index", "user_id"}, pgx.CopyFromRows(seats))
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE board_plans SET next_board_seq = $1`, state.NextBoardSeq)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `ANALYZE boards, board_seats`)
	require.NoError(t, err)
}

func TestBoardMeasurements_SeedWhatTheWriterSaves(t *testing.T) {
	const people = 40
	worker, shape := findWorkerBinary(t), boardShape{2, 1}
	_, seeded := newMeasuredBoards(t, worker, shape, people).env.load(t)

	m := newMeasuredBoards(t, worker, shape, 0)
	for person := 1; person <= people; person++ {
		user := m.newPerson(m.usualSponsor())
		m.addToTree(t, user)
		m.env.run(t, boardRequest{op: boardJoin, people: []string{user}, at: m.at + int64(person)})
	}

	_, written := m.env.load(t)
	require.Equal(t, boardLists(seeded), boardLists(written))
}

func TestBoardMeasurements_RunEveryCase(t *testing.T) {
	for _, shape := range []boardShape{{2, 1}, {2, 2}} {
		t.Run(fmt.Sprintf("%dx%d", shape.width, shape.height), func(t *testing.T) {
			seen := 0
			report := func(name string, _ time.Duration, c boardClock) {
				seen++
				require.Positive(t, c.total, name)
				require.Positive(t, c.engine, name)
			}
			measureBoards(t, findWorkerBinary(t), shape, minMeasuredPeople, report)
			require.Equal(t, 10, seen)
			measureLargeChange(t, findWorkerBinary(t), shape, 10, report)
		})
	}
}

// TestMeasureBoards times board plan commands on 5x4 and 2x1 boards.
// Set MLMFORGE_MEASURE_BOARDS to a number of people, 2000 or more, to run it.
func TestMeasureBoards(t *testing.T) {
	setting := os.Getenv("MLMFORGE_MEASURE_BOARDS")
	if setting == "" {
		t.Skip("set MLMFORGE_MEASURE_BOARDS to a number of people to time board plans of that size")
	}
	people, err := strconv.Atoi(setting)
	require.NoError(t, err)
	require.GreaterOrEqual(t, people, 2000)
	newer, err := staleWorkerBinary(releaseWorkerPath, engineSourceRoot)
	require.NoError(t, err, "check whether %s is older than its source; 'cargo build --release --package network-engine-worker' in engine/ builds it", releaseWorkerPath)
	require.Empty(t, newer, "this source is newer than %s", releaseWorkerPath)
	findWorkerBinary(t)
	durablePostgres(t)

	for _, shape := range []boardShape{{5, 4}, {2, 1}} {
		t.Run(fmt.Sprintf("%dx%d", shape.width, shape.height), func(t *testing.T) {
			report := func(name string, limit time.Duration, c boardClock) {
				verdict := "no limit"
				switch {
				case limit != 0 && people != limitPeople:
					verdict = "not judged at this size"
				case limit != 0 && c.total > limit:
					verdict = "OVER " + limit.Round(time.Millisecond).String()
				case limit != 0:
					verdict = "within " + limit.Round(time.Millisecond).String()
				}
				ms := func(d time.Duration) time.Duration { return d.Round(time.Millisecond) }
				t.Logf("MEASURED %d people | %dx%d | %s | %s | %s | engine %s, postgres %s, the rest %s | planning %s, of which sponsor reads %s",
					people, shape.width, shape.height, name, ms(c.total), verdict,
					ms(c.engine), ms(c.postgres), ms(c.total-c.engine-c.postgres), ms(c.planning), ms(c.sponsors))
			}
			measureBoards(t, releaseWorkerPath, shape, people, report)
			size := measureLargeChange(t, releaseWorkerPath, shape, max(10, largeChangeBoards[shape]*people/limitPeople), report)
			if people == limitPeople {
				require.GreaterOrEqual(t, size, 28<<20, "the large change is meant to be about 30 MiB")
			}
		})
	}
}
