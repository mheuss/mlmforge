package networkengine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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

// timedBoards times the calls a planner makes.
type timedBoards struct {
	BoardEngine
	clock *boardClock
}

func (b timedBoards) GetBoardPlan(ctx context.Context, structure string) (*BoardPlanState, error) {
	defer b.called(time.Now())
	return b.BoardEngine.GetBoardPlan(ctx, structure)
}

func (b timedBoards) CheckBoardChange(ctx context.Context, structure string, steps []BoardStep, changedAt int64) error {
	defer b.called(time.Now())
	return b.BoardEngine.CheckBoardChange(ctx, structure, steps, changedAt)
}

func (b timedBoards) called(from time.Time) { b.clock.engine += time.Since(from) }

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
// The stored snapshot has to be at version snapshot, or absent when that is 0. The command cannot warn.
func (m *measuredBoards) timed(t *testing.T, snapshot int64, command func(w *BoardWriter) ([]string, error)) boardClock {
	t.Helper()
	ctx, clock := context.Background(), &boardClock{}
	stored, _, err := m.env.snapshots.Get(ctx, boardStructure)
	require.NoError(t, err)
	require.Equal(t, snapshot, stored.Version, "the stored snapshot's version")
	_, err = m.seeder.Exec(ctx, `ANALYZE events, tree_nodes, boards, board_seats, board_members`)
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
	warnings, err := command(NewBoardWriter(platform.NewPostgresEventStore(pool), timedBoardStore{NewPostgresBoardStore(pool), clock},
		NewPostgresSnapshotStore(pool), engine, NewPostgresTreeLocker(m.env.dsn)))
	clock.total = time.Since(start)
	require.NoError(t, err)
	require.Empty(t, warnings)
	require.Positive(t, clock.engine)
	require.Positive(t, clock.postgres)
	require.LessOrEqual(t, clock.engine+clock.postgres, clock.total)
	require.LessOrEqual(t, clock.sponsors, clock.planning)
	return *clock
}

// loaded builds the saved plan in a fresh worker. It returns that worker and the boards it holds.
func (m *measuredBoards) loaded(t *testing.T) (BoardPlanEngine, *BoardPlanState) {
	t.Helper()
	w := m.env.writer(t)
	_, err := w.Load(context.Background(), boardStructure)
	require.NoError(t, err)
	state, err := w.engine.GetBoardPlan(context.Background(), boardStructure)
	require.NoError(t, err)
	return w.engine, state
}

// likeSizes returns, for each size, the ID of a board in state with about that many people. It names no board twice.
func likeSizes(t *testing.T, state *BoardPlanState, sizes []int) []string {
	t.Helper()
	bySize := map[int][]string{}
	for _, b := range state.Boards {
		if len(b.UserIDs) > 0 && !boardIsFull(state, b) {
			bySize[len(b.UserIDs)] = append(bySize[len(b.UserIDs)], b.BoardID)
		}
	}
	var ids []string
	for _, size := range sizes {
		nearest, off := 0, math.MaxInt
		for held, boards := range bySize {
			if away := max(held-size, size-held); len(boards) > 0 && (away < off || away == off && held < nearest) {
				nearest, off = held, away
			}
		}
		require.NotZero(t, nearest, "boards with room")
		ids = append(ids, bySize[nearest][0])
		bySize[nearest] = bySize[nearest][1:]
	}
	return ids
}

// stepCosts times one change: joins that fill the boards named in fill, and one cycle of each.
type stepCosts struct {
	plan                   *measuredBoards
	engine                 BoardPlanEngine
	state                  *BoardPlanState
	fill                   []string
	steps, refused         []BoardStep
	cycles                 int
	planned                time.Duration // the fastest, as are the rest
	checked, applied, sent time.Duration
}

func newStepCosts(t *testing.T, m *measuredBoards, sizes []int) *stepCosts {
	t.Helper()
	c := &stepCosts{plan: m, planned: math.MaxInt64, checked: math.MaxInt64, applied: math.MaxInt64, sent: math.MaxInt64}
	c.engine, c.state = m.loaded(t)
	c.fill = likeSizes(t, c.state, sizes)
	c.planOnce(t)
	bad := BoardStep{Kind: BoardStepUnseat, BoardID: uuid.NewString(), UserID: testUserUUID(10_000_000)}
	c.refused = append([]BoardStep{bad}, c.steps...)
	return c
}

// planOnce plans the change from the loaded boards. Reading and loading them is not timed.
func (c *stepCosts) planOnce(t *testing.T) {
	t.Helper()
	ctx, person := context.Background(), 10_000_000
	policy := boardPolicyFor(t, sponsorBoards())
	policy.MaxCascadeDepth = 1
	lines := maps.Clone(c.plan.sponsors)
	d := &boardDraft{policy: policy, lines: lines, newID: uuid.NewString, at: writeTime.Unix(), maxBytes: math.MaxInt}
	d.load(c.state)
	boards := map[string]*draftBoard{}
	for _, b := range d.boards {
		boards[b.id] = b
	}
	start := time.Now()
	for _, id := range c.fill {
		for b := boards[id]; !b.gone && !d.full(b); {
			person++
			joiner := testUserUUID(person)
			lines[joiner] = b.people[0]
			require.NoError(t, d.seatAndCycle(ctx, joiner))
		}
	}
	c.planned = min(c.planned, time.Since(start))
	c.steps, c.cycles = d.change.Steps, len(d.change.Cycles)
}

func (c *stepCosts) checkOnce(t *testing.T) {
	t.Helper()
	ctx, start := context.Background(), time.Now()
	err := c.engine.CheckBoardChange(ctx, boardStructure, c.refused, writeTime.Unix())
	c.sent = min(c.sent, time.Since(start))
	require.True(t, isEngineCode(err, engineCodeChangeStepRefused), "%v", err)
	start = time.Now()
	err = c.engine.CheckBoardChange(ctx, boardStructure, c.steps, writeTime.Unix())
	c.checked = min(c.checked, time.Since(start))
	require.NoError(t, err)
}

// applyOnce applies the change in a fresh worker.
func (c *stepCosts) applyOnce(t *testing.T) {
	t.Helper()
	engine, _ := c.plan.loaded(t)
	start := time.Now()
	err := engine.ApplyBoardChange(context.Background(), boardStructure, c.steps, writeTime.Unix(), nextEventUUID())
	c.applied = min(c.applied, time.Since(start))
	require.NoError(t, err)
}

// compareStepTimes reports what 100,000 steps take on m, against twice what they take on small.
// It keeps the fastest of rounds checks, and of a tenth as many plans and applies.
func compareStepTimes(t *testing.T, m, small *measuredBoards, rounds int, report boardReport) {
	t.Helper()
	_, state := small.loaded(t)
	var sizes []int
	for _, b := range state.Boards {
		if len(b.UserIDs) > 0 && !boardIsFull(state, b) {
			sizes = append(sizes, len(b.UserIDs))
		}
	}
	m.snapshot(t)
	small.snapshot(t)
	big, little := newStepCosts(t, m, sizes), newStepCosts(t, small, sizes)
	require.Positive(t, big.cycles)
	require.Positive(t, little.cycles)
	for round := range rounds {
		for _, c := range []*stepCosts{big, little} {
			c.checkOnce(t)
			if round%10 == 0 {
				c.applyOnce(t)
				c.planOnce(t)
			}
		}
	}
	const scale = 100_000
	per := func(c *stepCosts, took time.Duration) time.Duration {
		return took * scale / time.Duration(len(c.steps))
	}
	engine := func(c *stepCosts) time.Duration { return per(c, c.checked+c.applied-2*c.sent) }
	planning := func(c *stepCosts) time.Duration { return per(c, c.planned) }
	for _, part := range []struct {
		name string
		took func(c *stepCosts) time.Duration
	}{
		{"checked and applied, sending left out", engine},
		{"planned", planning},
		{"planned, checked and applied", func(c *stepCosts) time.Duration { return planning(c) + engine(c) }},
	} {
		few, many := part.took(little), part.took(big)
		report(fmt.Sprintf("%d steps %s; the rebuild and reading the boards grow with the plan and are left out; from %d steps with %d cycles; %s with %d people, from %d steps with %d cycles",
			scale, part.name, len(big.steps), big.cycles, few.Round(100*time.Microsecond), small.people, len(little.steps), little.cycles),
			max(2*few, 1), boardClock{total: many})
	}
}

// boardReport receives one measurement. A limit of zero means there is none.
type boardReport func(name string, limit time.Duration, c boardClock)

// measureBoards times commands on one board plan of at least people people, and step checks over rounds rounds.
func measureBoards(t *testing.T, worker string, shape boardShape, people, rounds int, report boardReport) {
	t.Helper()
	ctx, later := context.Background(), min(snapshotInterval-1, people/2)
	m := newMeasuredBoards(t, worker, shape, people)
	load := func(w *BoardWriter) ([]string, error) {
		res, err := w.Load(ctx, boardStructure)
		return res.Warnings, err
	}
	for _, c := range []struct {
		name         string
		readsSponsor bool
		request      func(short *draftBoard) boardRequest
		check        func(short *draftBoard, saved BoardPlanChangedPayload)
	}{
		{"join that fills a board", true, func(short *draftBoard) boardRequest {
			joiner := m.newPerson(short.people[0])
			m.addToTree(t, joiner)
			return boardRequest{op: boardJoin, people: []string{joiner}}
		}, func(short *draftBoard, saved BoardPlanChangedPayload) {
			require.NotEmpty(t, saved.Cycles)
			require.Equal(t, short.id, saved.Cycles[0].BoardID)
		}},
		{"leave from the top of a board one short", false, func(short *draftBoard) boardRequest {
			return boardRequest{op: boardLeave, people: short.people[:1]}
		}, func(short *draftBoard, saved BoardPlanChangedPayload) {
			require.Equal(t, []BoardStep{{Kind: BoardStepUnseat, BoardID: short.id, UserID: short.people[0]}}, saved.Steps)
		}},
		{"dissolve a board one short", true, func(short *draftBoard) boardRequest {
			return boardRequest{op: boardDissolve, boardID: short.id}
		}, func(short *draftBoard, saved BoardPlanChangedPayload) {
			require.Equal(t, BoardStep{Kind: BoardStepDissolve, BoardID: short.id, UserIDs: short.people}, saved.Steps[0])
		}},
	} {
		short := m.leadUp(t, later)
		request, snapshot := c.request(short), m.version-int64(later)
		m.at++
		request.at = m.at
		report("the rebuild alone, before a "+c.name, 0, m.timed(t, snapshot, load))
		clock := m.timed(t, snapshot, func(w *BoardWriter) ([]string, error) {
			res, err := askBoards(w, request)
			return res.Warnings, errors.Join(err, res.ProjectionErr, res.ReleaseErr)
		})
		saved, err := readBoardPlanChanged(lastEvent(t, m.env.events, BoardStreamName(boardStructure)))
		require.NoError(t, err)
		c.check(short, saved)
		require.Equal(t, c.readsSponsor, clock.sponsors > 0, "%s read sponsors for %s", c.name, clock.sponsors)
		report(c.name, 5*time.Second, clock)
		m.reload(t)
	}

	m.snapshot(t)
	report("rebuild from a snapshot", 3*time.Second, m.timed(t, m.version, load))
	var leaves []BoardPlanChangedPayload
	for range later {
		open := m.open()
		leaves = append(leaves, m.leave(t, open[len(open)-1].people[0]))
	}
	m.save(t, leaves)
	report("rebuild from a snapshot and later leaves from the top", 5*time.Second, m.timed(t, m.version-int64(later), load))
	_, err := m.seeder.Exec(ctx, `DELETE FROM tree_snapshots`)
	require.NoError(t, err)
	report("replay every join and the changes after them", time.Minute, m.timed(t, 0, load))
	m.env.load(t) // the rows still match the engine
	compareStepTimes(t, m, newMeasuredBoards(t, worker, shape, min(1000, people/2)), rounds, report)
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
	at, people := writeTime.Add(time.Hour), 0
	for _, b := range state.Boards {
		people += len(b.UserIDs)
	}
	clock := &boardClock{}
	planner.engine = timedBoards{engine, clock}
	start := time.Now()
	change, err := planner.PlanCompress(ctx, nil, at.Unix())
	clock.planning = time.Since(start) - clock.engine
	require.NoError(t, err)
	applying := time.Now()
	require.NoError(t, engine.ApplyBoardChange(ctx, boardStructure, change.Steps, at.Unix(), nextEventUUID()))
	applied := time.Now()
	clock.engine += applied.Sub(applying)
	require.NoError(t, store.ProjectChange(ctx, boardStructure, storedBoardChange{version: 2, eventID: nextEventUUID(), at: at,
		operation: BoardOperationCompress, change: change}))
	clock.postgres, clock.total = time.Since(applied), time.Since(start)
	require.Positive(t, clock.planning)
	require.GreaterOrEqual(t, len(change.Cycles), count)
	payload, err := json.Marshal(BoardPlanChangedPayload{Schema: boardSchema, StructureID: boardStructure, ChangedAt: at, Policy: policyNameV1,
		Operation: BoardOperationCompress, Steps: change.Steps, Cycles: change.Cycles})
	require.NoError(t, err)
	require.LessOrEqual(t, len(payload), platform.MaxJSONFieldBytes)
	size := fmt.Sprintf("%d cycles in %.1f MiB, with %d people on full boards", len(change.Cycles), float64(len(payload))/(1<<20), people)
	report("planning alone, for "+size, 0, boardClock{total: clock.planning, planning: clock.planning})
	report("read the boards, plan, check, apply and store "+size, 30*time.Second, *clock)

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
	seeder := newMeasuredBoards(t, worker, shape, people)
	seeder.env.load(t)                // the rows match the events
	seeded := seeder.env.savedRows(t) // read before the next plan replaces them

	m := newMeasuredBoards(t, worker, shape, 0)
	for person := 1; person <= people; person++ {
		user := m.newPerson(m.usualSponsor())
		m.addToTree(t, user)
		m.env.run(t, boardRequest{op: boardJoin, people: []string{user}, at: m.at + int64(person)})
	}

	require.Equal(t, seeded, m.env.savedRows(t))
}

func TestBoardMeasurements_RunEveryCase(t *testing.T) {
	for _, shape := range []boardShape{{2, 1}, {2, 2}} {
		t.Run(fmt.Sprintf("%dx%d", shape.width, shape.height), func(t *testing.T) {
			seen := 0
			report := func(string, time.Duration, boardClock) { seen++ }
			measureBoards(t, findWorkerBinary(t), shape, minMeasuredPeople, 2, report)
			require.Equal(t, 12, seen)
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
			measureBoards(t, releaseWorkerPath, shape, people, 200, report)
			size := measureLargeChange(t, releaseWorkerPath, shape, max(10, largeChangeBoards[shape]*people/limitPeople), report)
			if people == limitPeople {
				require.GreaterOrEqual(t, size, 28<<20, "the large change is meant to be about 30 MiB")
			}
		})
	}
}
