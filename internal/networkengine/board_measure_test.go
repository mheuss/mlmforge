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
	"strings"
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
	// The sponsor read that named the most people, and how many it named.
	batch   time.Duration
	batched int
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
	start := time.Now()
	lines, err := l.SponsorLines.LinesOf(ctx, people...)
	l.read(start)
	if len(people) > l.clock.batched {
		l.clock.batch, l.clock.batched = time.Since(start), len(people)
	}
	return lines, err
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
	return SponsorLine{InTree: true, SponsorID: l[person], Above: func(yield func(string, error) bool) {
		for sponsor := l[person]; sponsor != "" && yield(sponsor, nil); sponsor = l[sponsor] {
		}
	}}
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

// newSeeder opens a pool whose commits do not wait for the disk.
func newSeeder(t *testing.T, env *boardEnv) *pgxpool.Pool {
	t.Helper()
	config, err := pgxpool.ParseConfig(env.dsn)
	require.NoError(t, err)
	config.ConnConfig.RuntimeParams["synchronous_commit"] = "off"
	seeder, err := pgxpool.NewWithConfig(context.Background(), config)
	require.NoError(t, err)
	t.Cleanup(seeder.Close)
	return seeder
}

// newMeasuredBoards saves a board plan of this shape, and joins people to it.
func newMeasuredBoards(t *testing.T, worker string, shape boardShape, people int) *measuredBoards {
	t.Helper()
	ctx := context.Background()
	env := newEmptyBoardEnv(t)
	env.worker = worker
	seeder := newSeeder(t, env)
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

// deepen lengthens people's sponsor lines by depth people who are on no board.
func (m *measuredBoards) deepen(t *testing.T, people []string, depth int) {
	t.Helper()
	sponsor := testUserUUID(1)
	var line []string
	for range depth {
		sponsor = m.newPerson(sponsor)
		line = append(line, sponsor)
	}
	m.addToTree(t, line...)
	for _, person := range people {
		m.sponsors[person] = sponsor
	}
	tag, err := m.seeder.Exec(context.Background(), `UPDATE board_members SET sponsor_id = $2
		WHERE structure_id = $1 AND user_id = ANY($3::text[]::uuid[]) AND left_version IS NULL`, boardStructure, sponsor, people)
	require.NoError(t, err)
	require.Equal(t, int64(len(people)), tag.RowsAffected())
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
// The stored snapshot has to be at version snapshot, or absent when that is 0. The command must not warn.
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

// keptPlan is a board plan kept in memory, so another plan can take its place in the tables.
type keptPlan struct {
	worker   string
	people   int
	sponsors measuredLines
	state    *BoardPlanState
	snapshot *SnapshotResultDTO
}

// held loads the saved plan, and keeps a copy of it.
func (m *measuredBoards) held(t *testing.T) keptPlan {
	t.Helper()
	ctx, w := context.Background(), m.env.writer(t)
	_, err := w.Load(ctx, boardStructure)
	require.NoError(t, err)
	state, err := w.engine.GetBoardPlan(ctx, boardStructure)
	require.NoError(t, err)
	snapshot, err := w.engine.TakeSnapshot(ctx, boardStructure)
	require.NoError(t, err)
	drafted, loaded := 0, 0
	for _, b := range m.draft.boards {
		drafted += len(b.people)
	}
	for _, b := range state.Boards {
		loaded += len(b.UserIDs)
	}
	require.Equal(t, drafted, loaded, "the people seated on the loaded boards")
	return keptPlan{worker: m.env.worker, people: loaded, sponsors: maps.Clone(m.sponsors), state: state, snapshot: snapshot}
}

// open restores the plan in a fresh worker.
func (h keptPlan) open(t *testing.T) *EngineClient {
	t.Helper()
	ctx := context.Background()
	worker, err := NewStdioTransport(h.worker)
	require.NoError(t, err)
	engine, err := newCheckedClient(ctx, worker)
	require.NoError(t, err)
	require.NoError(t, engine.RestoreSnapshot(ctx, boardStructure, h.snapshot.Format, h.snapshot.TreeType, h.snapshot.Data))
	return engine
}

// sizesWithRoom returns how many people sit on each board that has people and room.
func (h keptPlan) sizesWithRoom() []int {
	var sizes []int
	for _, b := range h.state.Boards {
		if len(b.UserIDs) > 0 && !boardIsFull(h.state, b) {
			sizes = append(sizes, len(b.UserIDs))
		}
	}
	return sizes
}

// likeSizes matches each size to the ID of a board in state with about that many people. It names no board twice.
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
	held           keptPlan
	engine         *EngineClient
	fill           []string
	steps, refused []BoardStep
	cycles         int
	best           stepTimes
	// What scaledSteps steps took in each group of rounds.
	engineTook, planTook []time.Duration
}

// stepTimes are the fastest times in one group of rounds.
type stepTimes struct {
	planned, checked, applied time.Duration
	// A refused copy of the change costs about what sending it does.
	checkSent, applySent time.Duration
}

const (
	scaledSteps = 100_000
	stepGroups  = 5
)

func newStepCosts(t *testing.T, held keptPlan, sizes []int) *stepCosts {
	t.Helper()
	c := &stepCosts{held: held, engine: held.open(t), fill: likeSizes(t, held.state, sizes)}
	t.Cleanup(func() { _ = c.engine.Stop() })
	c.planOnce(t)
	require.Positive(t, c.cycles)
	bad := BoardStep{Kind: BoardStepUnseat, BoardID: uuid.NewString(), UserID: testUserUUID(10_000_000)}
	c.refused = append([]BoardStep{bad}, c.steps...)
	return c
}

// fastest runs call, and lowers best to the time it took.
func fastest(best *time.Duration, call func()) {
	start := time.Now()
	call()
	*best = min(*best, time.Since(start))
}

// planOnce plans the change. Loading the boards is not timed.
func (c *stepCosts) planOnce(t *testing.T) {
	t.Helper()
	ctx, person := context.Background(), 10_000_000
	policy := boardPolicyFor(t, sponsorBoards())
	policy.MaxCascadeDepth = 1
	lines := maps.Clone(c.held.sponsors)
	d := &boardDraft{policy: policy, lines: lines, newID: uuid.NewString, at: writeTime.Unix(), maxBytes: math.MaxInt}
	d.load(c.held.state)
	boards := map[string]*draftBoard{}
	for _, b := range d.boards {
		boards[b.id] = b
	}
	fastest(&c.best.planned, func() {
		for _, id := range c.fill {
			for b := boards[id]; !b.gone && !d.full(b); {
				person++
				joiner := testUserUUID(person)
				lines[joiner] = b.people[0]
				require.NoError(t, d.seatAndCycle(ctx, joiner))
			}
		}
	})
	c.steps, c.cycles = d.change.Steps, len(d.change.Cycles)
}

// refuse sends engine the change behind a bad first step.
func (c *stepCosts) refuse(t *testing.T, engine *EngineClient, best *time.Duration) {
	t.Helper()
	var err error
	fastest(best, func() {
		err = engine.CheckBoardChange(context.Background(), boardStructure, c.refused, writeTime.Unix())
	})
	require.True(t, isEngineCode(err, engineCodeChangeStepRefused), "%v", err)
}

func (c *stepCosts) checkOnce(t *testing.T) {
	t.Helper()
	c.refuse(t, c.engine, &c.best.checkSent)
	var err error
	fastest(&c.best.checked, func() {
		err = c.engine.CheckBoardChange(context.Background(), boardStructure, c.steps, writeTime.Unix())
	})
	require.NoError(t, err)
}

// applyOnce applies the change in a fresh worker, after two refusals of it.
func (c *stepCosts) applyOnce(t *testing.T) {
	t.Helper()
	engine := c.held.open(t)
	defer func() { _ = engine.Stop() }()
	first := time.Duration(math.MaxInt64)
	c.refuse(t, engine, &first) // a worker's first large request is slower
	c.refuse(t, engine, &c.best.applySent)
	var err error
	fastest(&c.best.applied, func() {
		err = engine.ApplyBoardChange(context.Background(), boardStructure, c.steps, writeTime.Unix(), nextEventUUID())
	})
	require.NoError(t, err)
}

// endGroup scales the group's times to scaledSteps steps, and starts the next group.
func (c *stepCosts) endGroup() {
	scaled := func(took time.Duration) time.Duration { return took * scaledSteps / time.Duration(len(c.steps)) }
	b := c.best
	c.engineTook = append(c.engineTook, scaled(b.checked-b.checkSent+b.applied-b.applySent))
	c.planTook = append(c.planTook, scaled(b.planned))
	c.startGroup()
}

func (c *stepCosts) startGroup() {
	const none = time.Duration(math.MaxInt64)
	c.best = stepTimes{none, none, none, none, none}
}

// bothTook returns each group's planning and engine time together.
func (c *stepCosts) bothTook() []time.Duration {
	var both []time.Duration
	for i, took := range c.engineTook {
		both = append(both, took+c.planTook[i])
	}
	return both
}

// compareStepTimes reports what scaledSteps steps take on large and on small.
func compareStepTimes(t *testing.T, large, small keptPlan, rounds int, report boardReport) {
	t.Helper()
	require.Greater(t, large.people, small.people)
	sizes := small.sizesWithRoom()
	big, little := newStepCosts(t, large, sizes), newStepCosts(t, small, sizes)
	big.startGroup()
	little.startGroup()
	for range stepGroups {
		for round := range rounds {
			for _, c := range []*stepCosts{big, little} {
				c.checkOnce(t)
				if round%4 == 0 {
					c.applyOnce(t)
					c.planOnce(t)
				}
			}
		}
		big.endGroup()
		little.endGroup()
	}
	middle := func(took []time.Duration) time.Duration { return slices.Sorted(slices.Values(took))[len(took)/2] }
	for _, part := range []struct {
		name      string
		many, few []time.Duration
	}{
		{"checked and applied, sending left out", big.engineTook, little.engineTook},
		{"planned", big.planTook, little.planTook},
		{"planned, checked and applied", big.bothTook(), little.bothTook()},
	} {
		var ratios []string
		for i, took := range part.many {
			ratios = append(ratios, fmt.Sprintf("%.2f", float64(took)/float64(part.few[i])))
		}
		few := middle(part.few)
		report(fmt.Sprintf("%d steps %s, from %d steps with %d cycles on %d boards; %s from %d steps with %d cycles on %d boards with %d people; times as long in each group: %s; "+
			"the rebuild and reading the boards grow with the plan and are left out",
			scaledSteps, part.name, len(big.steps), big.cycles, len(large.state.Boards),
			few.Round(100*time.Microsecond), len(little.steps), little.cycles, len(small.state.Boards), small.people, strings.Join(ratios, " ")),
			0, boardClock{total: middle(part.many)})
	}
}

// boardReport receives one measurement. A limit of zero means there is none.
type boardReport func(name string, limit time.Duration, c boardClock)

// measureBoards times commands on one board plan of at least people people, and the cost of a step in groups of rounds rounds.
func measureBoards(t *testing.T, worker string, shape boardShape, people, rounds int, report boardReport) {
	t.Helper()
	ctx, later, deep := context.Background(), min(snapshotInterval-1, people/2), min(10_000, people/10)
	dissolved := func(short *draftBoard, saved BoardPlanChangedPayload) {
		require.Equal(t, BoardStep{Kind: BoardStepDissolve, BoardID: short.id, UserIDs: short.people}, saved.Steps[0])
	}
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
			require.True(t, slices.ContainsFunc(saved.Cycles, func(c BoardCycle) bool { return c.BoardID == short.id }), "a cycle of the short board")
		}},
		{"leave from the top of a board one short", false, func(short *draftBoard) boardRequest {
			return boardRequest{op: boardLeave, people: short.people[:1]}
		}, func(short *draftBoard, saved BoardPlanChangedPayload) {
			require.Contains(t, saved.Steps, BoardStep{Kind: BoardStepUnseat, BoardID: short.id, UserID: short.people[0]})
		}},
		{"dissolve a board one short", true, func(short *draftBoard) boardRequest {
			return boardRequest{op: boardDissolve, boardID: short.id}
		}, dissolved},
		{fmt.Sprintf("dissolve a board one short, after putting %d more people above each person", deep), true, func(short *draftBoard) boardRequest {
			m.deepen(t, short.people, deep)
			return boardRequest{op: boardDissolve, boardID: short.id}
		}, dissolved},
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
		require.Equal(t, c.readsSponsor || len(saved.Cycles) > 0, clock.sponsors > 0, "%s read sponsors for %s", c.name, clock.sponsors)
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
	m.env.load(t)      // the rows still match the engine
	large := m.held(t) // before the next plan replaces its rows
	compareStepTimes(t, large, newMeasuredBoards(t, worker, shape, min(1000, people/2)).held(t), rounds, report)
}

// firstBatchCycles is the fewest cycles that make a change read sponsors in a batch.
const firstBatchCycles = returnsBeforeBatch + 1

// measureFirstBatch times one join that cycles firstBatchCycles boards, on a plan of at least people people.
func measureFirstBatch(t *testing.T, worker string, shape boardShape, people int, report boardReport) {
	t.Helper()
	ctx, env := context.Background(), newEmptyBoardEnv(t)
	env.worker = worker
	settings := savedBoardSettings()
	settings.Width, settings.Height, settings.Rules = shape.width, shape.height, sponsorBoards()
	settings.Rules.MaxCascadeDepth = 1 // a board that a cycle fills does not cycle, so there is no chain
	filled := boardSeats(int(shape.width), int(shape.height)) - 1
	engine, state, joiner := seedFilledBoards(t, env, settings, max(firstBatchCycles+1, (people+filled-1)/filled), 1)
	taken, err := engine.TakeSnapshot(ctx, boardStructure)
	require.NoError(t, err)
	stored, err := env.snapshots.Put(ctx, Snapshot{TreeID: boardStructure, Version: 1, Format: taken.Format, TreeType: taken.TreeType, Data: taken.Data})
	require.NoError(t, err)
	require.True(t, stored)

	m := &measuredBoards{env: env, seeder: newSeeder(t, env), sponsors: measuredLines{}, people: 1_000_000, at: settings.CreatedAt, version: 1}
	m.hold(t, state)
	m.draft.policy.MaxCascadeDepth = 0 // a board that fills stays full
	last := m.draft.boards[len(m.draft.boards)-1]
	var later []BoardPlanChangedPayload
	for range (snapshotInterval - 1 - firstBatchCycles) / 2 {
		later = append(later, m.leave(t, last.people[len(last.people)-1]))
		later = append(later, m.join(t, last.people[0]))
	}
	for _, b := range m.draft.boards[:firstBatchCycles] {
		later = append(later, m.join(t, b.people[0]))
	}
	require.Len(t, m.draft.fullBoards(), firstBatchCycles)
	m.save(t, later)

	clock := m.timed(t, 1, func(w *BoardWriter) ([]string, error) {
		res, err := askBoards(w, boardRequest{op: boardJoin, people: []string{joiner}, at: m.at + 1})
		return res.Warnings, errors.Join(err, res.ProjectionErr, res.ReleaseErr)
	})
	saved, err := readBoardPlanChanged(lastEvent(t, env.events, BoardStreamName(boardStructure)))
	require.NoError(t, err)
	require.Len(t, saved.Cycles, firstBatchCycles)
	require.Greater(t, clock.batched, len(state.Boards), "the people in the largest sponsor read")
	report(fmt.Sprintf("join that cycles %d boards of %d, from a snapshot and %d later changes", len(saved.Cycles), len(state.Boards), len(later)),
		5*time.Second, clock)
	report(fmt.Sprintf("the sponsor batch in that join, for %d people", clock.batched), 0, boardClock{total: clock.batch, postgres: clock.batch, sponsors: clock.batch, planning: clock.batch})
	env.load(t) // the rows still match the events
}

// largeChangeBoards is how many full boards make one change of about 30 MiB.
var largeChangeBoards = map[boardShape]int{{5, 4}: 1000, {2, 1}: 23_000}

// largeChanges returns the large changes to time: full boards under each seating, then a chain of short boards.
func largeChanges(full, chain int) []largeChange {
	return []largeChange{{full, ReEntryBottom, false}, {full, ReEntrySponsorBoard, false}, {chain, ReEntrySponsorBoard, true}}
}

// largeChange is one change that cycles at least boards boards.
type largeChange struct {
	boards  int
	seating string
	// chained leaves every board one seat short, and one join cycles them in a chain, up to the cascade limit.
	// Otherwise they are all full.
	chained bool
}

func (c largeChange) String() string {
	if c.chained {
		return c.seating + " seating, one chain"
	}
	return c.seating + " seating, full boards"
}

// measureLargeChange times the plan, the check, the apply and the store of one large change. It returns the size of its event.
func measureLargeChange(t *testing.T, worker string, shape boardShape, c largeChange, report boardReport) int {
	t.Helper()
	ctx, env := context.Background(), newEmptyBoardEnv(t)
	env.worker = worker
	settings := savedBoardSettings()
	settings.Width, settings.Height, settings.Rules.ReEntryPosition = shape.width, shape.height, c.seating
	short, request := 0, boardRequest{op: boardCompress, at: writeTime.Add(time.Hour).Unix()}
	if c.chained {
		short, settings.Rules.MaxCascadeDepth = 1, maxBoardCascadeDepth
	}
	store := NewPostgresBoardStore(env.pool)
	engine, state, joiner := seedFilledBoards(t, env, settings, c.boards, short)
	if c.chained {
		request.op, request.people = boardJoin, []string{joiner}
	}

	clock, at, people := &boardClock{}, time.Unix(request.at, 0).UTC(), len(seatedPeople(state))
	planner := newBoardPlanner(timedBoards{engine, clock}, boardStructure, boardPolicyFor(t, settings.Rules), func() SponsorLines {
		return timedBoardStore{store, clock}.SponsorLines(boardStructure, writerTree)
	})
	start := time.Now()
	change, err := planBoardRequest(ctx, planner, request)
	clock.planning = time.Since(start) - clock.engine
	require.NoError(t, err)
	operation := map[bool]string{true: BoardOperationJoin, false: BoardOperationCompress}[c.chained]
	event, err := newTreeEvent(EventTypeBoardChanged, BoardPlanChangedPayload{Schema: boardSchema, StructureID: boardStructure, ChangedAt: at,
		Policy: policyNameV1, Operation: operation, Steps: change.Steps, Cycles: change.Cycles, Joined: change.Joined}, nil)
	require.NoError(t, err)
	appending := time.Now()
	require.NoError(t, env.events.Append(ctx, BoardStreamName(boardStructure), 1, []platform.NewEvent{event}))
	appended, err := env.events.ReadStream(ctx, BoardStreamName(boardStructure), 2, 1)
	require.NoError(t, err)
	require.Len(t, appended, 1)
	clock.postgres = clock.sponsors + time.Since(appending)
	saved, err := readBoardPlanChanged(appended[0])
	require.NoError(t, err)
	applying := time.Now()
	require.NoError(t, engine.ApplyBoardChange(ctx, boardStructure, saved.Steps, saved.ChangedAt.Unix(), appended[0].ID))
	applied := time.Now()
	clock.engine += applied.Sub(applying)
	require.NoError(t, store.ProjectChange(ctx, boardStructure, storedBoardChange{version: 2, eventID: appended[0].ID, at: saved.ChangedAt,
		operation: saved.Operation, change: saved.change()}))
	clock.postgres += time.Since(applied)
	clock.total = time.Since(start)
	require.Positive(t, clock.planning)
	require.GreaterOrEqual(t, len(change.Cycles), c.boards)
	require.Equal(t, c.seating == ReEntrySponsorBoard, clock.sponsors > 0, "sponsor reads took %s", clock.sponsors)
	require.LessOrEqual(t, clock.engine+clock.postgres, clock.total)
	require.LessOrEqual(t, len(event.Payload), platform.MaxJSONFieldBytes)
	size := fmt.Sprintf("%s, %d cycles in %.1f MiB, with %d people on %d boards", c, len(change.Cycles), float64(len(event.Payload))/(1<<20), people, len(state.Boards))
	alone := clock.planning - clock.sponsors
	report("planning alone, for "+size, 5*time.Second, boardClock{total: alone, planning: alone})
	report("read the boards, plan, check, append, read back, apply and store, "+size, 30*time.Second, *clock)

	state, err = engine.GetBoardPlan(ctx, boardStructure)
	require.NoError(t, err)
	_, rows, err := store.ProjectedRows(ctx, boardStructure)
	require.NoError(t, err)
	require.Empty(t, boardDifference(state, rows.state()))
	return len(event.Payload)
}

// seedFilledBoards saves a plan of at least count boards with short open seats on each. It also returns a person who can join.
func seedFilledBoards(t *testing.T, env *boardEnv, settings boardPlanSettings, count, short int) (*EngineClient, *BoardPlanState, string) {
	t.Helper()
	ctx, engine := context.Background(), env.engine(t)
	require.NoError(t, engine.CreateChangeSetBoardPlan(ctx, boardStructure, settings.Width, settings.Height, settings.FirstBoardID, settings.CreatedAt))
	require.NoError(t, NewPostgresBoardStore(env.pool).ProjectCreated(ctx, boardStructure, settings))
	fillBoards(t, engine, settings, count, short)
	state, err := engine.GetBoardPlan(ctx, boardStructure)
	require.NoError(t, err)
	storeBoards(t, env.pool, state)
	joiner := storeSponsors(t, env.pool, state)
	env.saveBoardEvent(t, EventTypeBoardCreated, newBoardPlanCreated(boardStructure, settings))
	return engine, state, joiner
}

// fillBoards gives the engine at least count boards, and leaves short open seats on each.
func fillBoards(t *testing.T, engine BoardPlanEngine, settings boardPlanSettings, count, short int) {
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
	fill := func(b *draftBoard, seats int) {
		for len(b.people) < seats {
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
		fill(b, d.seats)
		_, err := d.split(b)
		require.NoError(t, err)
	}
	for _, b := range d.boards {
		fill(b, d.seats-short)
	}
	send()
}

// storeBoards makes the open boards and their seats those of state.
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

// storeSponsors makes everyone in state a member, and gives them a place in the sponsor tree. It returns a person who can join.
func storeSponsors(t *testing.T, pool *pgxpool.Pool, state *BoardPlanState) string {
	t.Helper()
	ctx, root, joiner := context.Background(), uuid.NewString(), uuid.NewString()
	var members, places [][]any
	place := func(person string, sponsor any, depth int) {
		places = append(places, []any{writerTree, person, sponsor, sponsor, depth, writeTime, int64(1)})
	}
	place(root, nil, 0)
	place(joiner, state.Boards[0].UserIDs[1], 1)
	for i, b := range state.Boards {
		for seat, person := range b.UserIDs {
			sponsor := root
			if seat == 0 && i < len(state.Boards)-1 {
				sponsor = state.Boards[i+1].UserIDs[1]
			}
			place(person, sponsor, 1)
			members = append(members, []any{boardStructure, person, int64(1), sponsor, writeTime})
		}
	}
	_, err := pool.CopyFrom(ctx, pgx.Identifier{"tree_nodes"},
		[]string{"tree_id", "user_id", "parent_id", "sponsor_id", "depth", "enrolled_at", "placed_version"}, pgx.CopyFromRows(places))
	require.NoError(t, err)
	_, err = pool.CopyFrom(ctx, pgx.Identifier{"board_members"},
		[]string{"structure_id", "user_id", "joined_version", "sponsor_id", "joined_at"}, pgx.CopyFromRows(members))
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `ANALYZE tree_nodes, board_members`)
	require.NoError(t, err)
	return joiner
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
			measureBoards(t, findWorkerBinary(t), shape, minMeasuredPeople, 1, report)
			require.Equal(t, 14, seen)
			measureFirstBatch(t, findWorkerBinary(t), shape, minMeasuredPeople, report)
			require.Equal(t, 16, seen)
			for _, c := range largeChanges(10, 10) {
				measureLargeChange(t, findWorkerBinary(t), shape, c, report)
			}
			require.Equal(t, 22, seen)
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
			measureBoards(t, releaseWorkerPath, shape, people, 40, report)
			measureFirstBatch(t, releaseWorkerPath, shape, people, report)
			scaled := func(boards int) int { return max(10, boards*people/limitPeople) }
			for _, c := range largeChanges(scaled(largeChangeBoards[shape]), scaled(maxBoardCascadeDepth)) {
				size := measureLargeChange(t, releaseWorkerPath, shape, c, report)
				if people == limitPeople && !c.chained {
					require.GreaterOrEqual(t, size, 28<<20, "the large change is meant to be about 30 MiB")
				}
			}
		})
	}
}
