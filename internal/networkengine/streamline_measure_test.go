package networkengine

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mlmforge/mlmforge/internal/config"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/mlmforge/mlmforge/internal/testutil"
)

const (
	releaseWorkerPath = "../../engine/target/release/network-engine-worker"
	limitPeople       = 100_000 // how many people the limits are for
	minMeasuredPeople = 40
	measuredBatch     = 1000
)

// measuredLine is one stream of people, numbered from 1 at the top. The person
// above recruited each of them, except that the last fan people share a sponsor.
type measuredLine struct {
	people, fan int
	removed     int // how many then leave, from the top
}

func (l measuredLine) sponsor(person int) int { return min(person-1, l.people-l.fan) }

func (l measuredLine) enrolled(person int) int64 { return writeTime.Unix() + int64(person) }

func (l measuredLine) version() int64 { return int64(1 + l.people + l.removed) }

// left returns the version at which person left, or nil.
func (l measuredLine) left(person int) any {
	if person > l.removed {
		return nil
	}
	return int64(1 + l.people + person)
}

// steps returns the steps of the event at version.
func (l measuredLine) steps(version int64) []StreamStep {
	person := int(version) - 1
	user := testUserUUID(person)
	switch {
	case person == 1:
		return []StreamStep{openStreams(user, 1, 1, l.enrolled(1))}
	case person <= l.people:
		sponsor := testUserUUID(l.sponsor(person))
		return []StreamStep{{Kind: StreamStepJoin, UserID: user, StreamID: 1, SponsorID: &sponsor, EnrolledAt: l.enrolled(person)}}
	}
	leaver := person - l.people
	steps := []StreamStep{
		{Kind: StreamStepSetSponsor, UserIDs: []string{testUserUUID(leaver + 1)}},
		{Kind: StreamStepLeave, UserID: testUserUUID(leaver)},
	}
	if leaver == 1 {
		steps = append(steps, StreamStep{Kind: StreamStepSetOwner, StreamIDs: []uint32{1}})
	}
	return steps
}

// event returns the event at version, with its request and metadata.
func (l measuredLine) event(t *testing.T, version int64) platform.NewEvent {
	t.Helper()
	payload := changeOf(l.steps(version)...)
	person := int(version) - 1
	if person <= l.people {
		payload.ChangedAt = time.Unix(l.enrolled(person), 0).UTC()
		payload.Request = StreamlineChangeRequest{Operation: StreamlineOperationJoin, UserID: testUserUUID(person)}
		if person > 1 {
			payload.Request.SponsorID = testUserUUID(l.sponsor(person))
		}
	} else {
		payload.Request = StreamlineChangeRequest{Operation: StreamlineOperationRemove, UserID: testUserUUID(person - l.people)}
	}
	meta, err := newTreeEventMetadata(testActor, testReason)
	require.NoError(t, err)
	event, err := newTreeEvent(EventTypeStreamlineChanged, payload, meta)
	require.NoError(t, err)
	return event
}

// state returns the streamline the events leave.
func (l measuredLine) state() *StreamlineState {
	stream := StreamState{ID: 1, CreatedAt: l.enrolled(1)}
	if l.removed == 0 {
		owner := testUserUUID(1)
		stream.OwnerID = &owner
	}
	state := &StreamlineState{NextStreamID: 2}
	for person := l.removed + 1; person <= l.people; person++ {
		stream.People = append(stream.People, StreamPerson{UserID: testUserUUID(person), EnrolledAt: l.enrolled(person)})
		if person > l.removed+1 {
			state.Sponsors = append(state.Sponsors, StreamlineSponsor{UserID: testUserUUID(person), SponsorID: testUserUUID(l.sponsor(person))})
		}
	}
	state.Streams = []StreamState{stream}
	return state
}

// seed saves the line's events and rows, and a snapshot at version snapshotAt
// unless that is zero.
func (l measuredLine) seed(t *testing.T, env *streamlineEnv, snapshotAt int64) {
	t.Helper()
	ctx, stream := context.Background(), StreamlineStreamName(historyStructure)
	for from := int64(2); from <= l.version(); from += measuredBatch {
		var batch []platform.NewEvent
		for v := from; v < from+measuredBatch && v <= l.version(); v++ {
			batch = append(batch, l.event(t, v))
		}
		require.NoError(t, env.events.Append(ctx, stream, from-1, batch))
	}
	if snapshotAt != 0 {
		engine := env.engine(t)
		require.NoError(t, engine.CreateEmptyStreamline(ctx, historyStructure))
		for from := int64(2); from <= snapshotAt; from += measuredBatch {
			var steps []StreamStep
			for v := from; v < from+measuredBatch && v <= snapshotAt; v++ {
				steps = append(steps, l.steps(v)...)
			}
			require.NoError(t, engine.ApplyStreamChange(ctx, historyStructure, steps, nextEventUUID()))
		}
		taken, err := engine.TakeSnapshot(ctx, historyStructure)
		require.NoError(t, err)
		requireStored(t, ctx, env.snapshots, Snapshot{TreeID: historyStructure, Version: snapshotAt, Format: taken.Format,
			TreeType: taken.TreeType, Data: taken.Data})
	}
	l.writeRows(t, env)
}

// writeRows saves the rows the events leave, those of the people who left included.
func (l measuredLine) writeRows(t *testing.T, env *streamlineEnv) {
	t.Helper()
	ctx, state := context.Background(), l.state()
	_, err := env.pool.Exec(ctx, `UPDATE streamlines SET next_stream_id = $1, projected_version = $2`, int64(state.NextStreamID), l.version())
	require.NoError(t, err)
	stream := state.Streams[0]
	_, err = env.pool.Exec(ctx, `INSERT INTO streamline_streams (structure_id, stream_id, owner_id, frozen, created_at, opened_version)
		VALUES ($1, 1, $2, false, $3, 2)`, historyStructure, stream.OwnerID, time.Unix(stream.CreatedAt, 0))
	require.NoError(t, err)
	sponsors := map[string]any{}
	for _, s := range state.Sponsors {
		sponsors[s.UserID] = s.SponsorID
	}
	_, err = env.pool.CopyFrom(ctx, pgx.Identifier{"streamline_seats"},
		[]string{"structure_id", "stream_id", "seated_version", "seated_step", "user_id", "enrolled_at", "left_version"},
		pgx.CopyFromSlice(l.people, func(i int) ([]any, error) {
			person := i + 1
			return []any{historyStructure, int64(1), int64(person + 1), int32(0), testUserUUID(person), time.Unix(l.enrolled(person), 0), l.left(person)}, nil
		}))
	require.NoError(t, err)
	_, err = env.pool.CopyFrom(ctx, pgx.Identifier{"streamline_members"},
		[]string{"structure_id", "user_id", "joined_version", "sponsor_id", "joined_at", "left_version"},
		pgx.CopyFromSlice(l.people, func(i int) ([]any, error) {
			person := i + 1
			user := testUserUUID(person)
			return []any{historyStructure, user, int64(person + 1), sponsors[user], time.Unix(l.enrolled(person), 0), l.left(person)}, nil
		}))
	require.NoError(t, err)
	_, err = env.pool.Exec(ctx, `ANALYZE events, streamline_seats, streamline_members`)
	require.NoError(t, err)
}

// streamlineCase is one command to time. Its limit holds for limitPeople.
type streamlineCase struct {
	name     string
	limit    time.Duration
	line     measuredLine
	later    int            // how many events follow the snapshot
	noSnap   bool           // replay every event
	rebuild  bool           // empty the tables, then time their rebuild
	request  historyRequest // the write to time; without one, a load, unless rebuild is set
	expected int            // how many people the streamline then has
}

func streamlineCases(n int) []streamlineCase {
	later, fan := min(snapshotInterval-1, n/4), min(100, n/4)
	line := measuredLine{people: n, fan: 1}
	fanned, topped, square := line, line, line
	fanned.fan, topped.removed, square.removed = fan, later, n/2
	return []streamlineCase{
		{name: "join", limit: 5 * time.Second, line: line, later: later, request: streamJoin(n+1, n, line.enrolled(n+1)), expected: n + 1},
		{name: "remove the top", limit: 5 * time.Second, line: line, later: later, request: streamLeave(1), expected: n - 1},
		{name: "remove the middle", limit: 5 * time.Second, line: line, later: later, request: streamLeave(n / 2), expected: n - 1},
		{name: "remove the bottom", limit: 5 * time.Second, line: line, later: later, request: streamLeave(n), expected: n - 1},
		{name: "remove a sponsor near the bottom", line: fanned, later: later, request: streamLeave(n - fan), expected: n - 1},
		{name: "rebuild from a snapshot", limit: 3 * time.Second, line: line, expected: n},
		{name: "rebuild from a snapshot and later removals", limit: 10 * time.Second, line: topped, later: later, expected: n - later},
		{name: "replay every join", limit: time.Minute, line: line, noSnap: true, expected: n},
		{name: "replay the square case", limit: time.Minute, line: square, noSnap: true, expected: n - n/2},
		{name: "rebuild the tables", line: line, noSnap: true, rebuild: true, expected: n},
		{name: "rebuild the tables after removals", line: square, noSnap: true, rebuild: true, expected: n - n/2},
	}
}

// measured is what one run of a case took.
type measured struct {
	command, comparison time.Duration
	stored              bool // whether the command stored a snapshot
}

// run prepares the case, times its command in a fresh worker, and then times the
// comparison that command made on its own.
func (c streamlineCase) run(t *testing.T, worker string) measured {
	t.Helper()
	ctx := context.Background()
	env := newStreamlineEnv(t)
	env.worker = worker
	res, err := env.writer(t).Create(ctx, createStreamline(streamlineSettings()))
	requireWritten(t, res, err)
	snapshotAt := c.line.version() - int64(c.later)
	if c.noSnap {
		snapshotAt = 0
	}
	c.line.seed(t, env, snapshotAt)
	if c.rebuild {
		env.emptyTables(t)
	}

	var command time.Duration
	start := time.Now()
	w := env.writer(t)
	switch {
	case c.rebuild:
		var tables []TableDifferences
		rebuilt, err := w.RebuildTables(ctx, historyStructure, func(found []TableDifferences) error {
			tables = found
			return nil
		})
		command = time.Since(start)
		require.NoError(t, err)
		require.Equal(t, RebuildResult{Version: c.line.version(), Replaced: true}, rebuilt)
		people := [3]int{c.line.people, 0, 0}
		require.Equal(t, map[string][3]int{"streamlines": {1, 0, 0}, "streamline_streams": {1, 0, 0},
			"streamline_seats": people, "streamline_members": people}, counts(tables))
	case c.request.op == "":
		loaded, err := w.Load(ctx, historyStructure)
		command = time.Since(start)
		require.NoError(t, err)
		require.Equal(t, LoadResult{TreeID: historyStructure, Nodes: c.expected}, loaded)
	default:
		res, err := ask(w, c.request)
		command = time.Since(start)
		requireWritten(t, res, err)
	}
	snapshot, _, err := env.snapshots.Get(ctx, historyStructure)
	require.NoError(t, err)

	start = time.Now()
	_, rows, err := env.store.ProjectedRows(ctx, historyStructure)
	require.NoError(t, err)
	kind := streamlineKind{engine: w.engine}
	require.NoError(t, kind.checkRows(historyStructure, streamlineSettings(), rows))
	diff, err := kind.compareRestored(ctx, historyStructure, rows)
	comparison := time.Since(start)
	require.NoError(t, err)
	require.Empty(t, diff)
	require.Len(t, rows.Members, c.expected)
	return measured{command, comparison, snapshot.Version > snapshotAt}
}

// chooseTimes returns how long rounds round-robin choices take a sponsor of many
// streams, when longest people join the first of them and when few do.
func chooseTimes(t *testing.T, engine *EngineClient, longest, rounds int) (long, short time.Duration) {
	t.Helper()
	const streams, others = 100, 10
	ctx, sponsor := context.Background(), testUserUUID(1)
	settings := streamlineSettings()
	settings.AssignmentMode = config.AssignmentModeRoundRobin
	policy, err := resolveStreamlinePolicy(settings)
	require.NoError(t, err)
	choose := func(structure, first int, want uint32) time.Duration {
		id, next := testTreeUUID(structure), 2
		require.NoError(t, engine.CreateEmptyStreamline(ctx, id))
		steps := []StreamStep{openStreams(sponsor, 1, streams, 1)}
		for stream := 1; stream <= streams; stream++ {
			people := others
			if stream == 1 {
				people = first
			}
			for range people {
				steps = append(steps, StreamStep{Kind: StreamStepJoin, UserID: testUserUUID(next), StreamID: uint32(stream), SponsorID: &sponsor, EnrolledAt: 1})
				next++
			}
		}
		for part := range slices.Chunk(steps, measuredBatch) {
			require.NoError(t, engine.ApplyStreamChange(ctx, id, part, nextEventUUID()))
		}
		view, err := engine.GetStreamlineView(ctx, id, []string{sponsor}, false)
		require.NoError(t, err)
		require.Len(t, view.People[0].Streams, streams)
		require.Equal(t, first+1, view.People[0].Streams[0].MemberCount)
		start := time.Now()
		for range rounds {
			view, err := engine.GetStreamlineView(ctx, id, []string{sponsor}, false)
			require.NoError(t, err)
			chosen, err := policy.Streams.ChooseStream(view.People[0], nil, nil)
			require.NoError(t, err)
			require.Equal(t, want, chosen)
		}
		return time.Since(start)
	}
	return choose(1, longest, 2), choose(2, others, 1)
}

type namedTime struct {
	name string
	took time.Duration
}

// ownerTimes returns how long the engine takes to check one owner's streams
// being closed and being released, in one step and in a step each.
func ownerTimes(t *testing.T, engine *EngineClient, streams int) []namedTime {
	t.Helper()
	ctx, owner, id := context.Background(), testUserUUID(1), testTreeUUID(3)
	require.NoError(t, engine.CreateEmptyStreamline(ctx, id))
	require.NoError(t, engine.ApplyStreamChange(ctx, id, []StreamStep{openStreams(owner, 1, uint32(streams), 1)}, nextEventUUID()))
	all := make([]uint32, streams)
	for i := range all {
		all[i] = uint32(i + 1)
	}
	var times []namedTime
	for _, tc := range []struct {
		name  string
		first []StreamStep
		kind  string
	}{
		{"closing", []StreamStep{{Kind: StreamStepLeave, UserID: owner}}, StreamStepCloseStreams},
		{"releasing", nil, StreamStepSetOwner},
	} {
		together := append(slices.Clone(tc.first), StreamStep{Kind: tc.kind, StreamIDs: all})
		apart := slices.Clone(tc.first)
		for i := range all {
			apart = append(apart, StreamStep{Kind: tc.kind, StreamIDs: all[i : i+1]})
		}
		for _, how := range []struct {
			name  string
			steps []StreamStep
		}{{"in one step", together}, {"in a step each", apart}} {
			start := time.Now()
			require.NoError(t, engine.CheckStreamChange(ctx, id, how.steps))
			times = append(times, namedTime{fmt.Sprintf("check %s %d streams %s", tc.name, streams, how.name), time.Since(start)})
		}
	}
	return times
}

// timedStore records how long a change took to store, and how long it had.
type timedStore struct {
	StreamlineStore
	took, limit time.Duration
}

func (s *timedStore) ProjectChange(ctx context.Context, structureID string, steps []StreamStep, version int64) error {
	start := time.Now()
	if deadline, ok := ctx.Deadline(); ok {
		s.limit = deadline.Sub(start)
	}
	err := s.StreamlineStore.ProjectChange(ctx, structureID, steps, version)
	s.took = time.Since(start)
	return err
}

// ownerLeaveTime returns how long storing the leave of a person alone in
// streams streams takes, and how long the writer gives it.
func ownerLeaveTime(t *testing.T, worker string, streams int) (took, limit time.Duration) {
	t.Helper()
	env := newStreamlineEnv(t)
	env.worker = worker
	res, err := env.writer(t).Create(context.Background(), createStreamline(streamlineSettings()))
	requireWritten(t, res, err)
	env.run(t, streamJoin(1, 0, 10), streamTotal(1, uint32(streams)))
	_, err = env.pool.Exec(context.Background(), `ANALYZE streamline_streams, streamline_seats, streamline_members`)
	require.NoError(t, err)
	store := &timedStore{StreamlineStore: env.store}
	env.store = store
	env.run(t, streamLeave(1))
	return store.took, store.limit
}

func TestStreamlineMeasurements_HoldTheHistoryTheySayTheyDo(t *testing.T) {
	const people = minMeasuredPeople
	for _, c := range streamlineCases(people) {
		t.Run(c.name, func(t *testing.T) {
			planned := newPlannedStreamline(t, streamlineSettings())
			for v := int64(2); v <= c.line.version(); v++ {
				var steps []StreamStep
				var err error
				if person := int(v) - 1; person <= people {
					join := streamlineJoin{UserID: testUserUUID(person), EnrolledAt: c.line.enrolled(person)}
					if person > 1 {
						join.SponsorID = testUserUUID(c.line.sponsor(person))
					}
					steps, err = planned.join(join)
				} else {
					steps, err = planned.remove(testUserUUID(person - people))
				}
				require.NoError(t, err)
				require.Equal(t, steps, c.line.steps(v), "version %d", v)
				planned.seed(steps...)
			}

			c.run(t, findWorkerBinary(t))
		})
	}
	engine := startWorker(t)
	chooseTimes(t, engine, people, 1)
	assert.Len(t, ownerTimes(t, engine, people), 4)
	took, limit := ownerLeaveTime(t, findWorkerBinary(t), people)
	assert.Positive(t, took)
	assert.Greater(t, limit, took)
}

func TestStreamlineMeasurements_SeedTheRowsTheirEventsWrite(t *testing.T) {
	ctx := context.Background()
	for name, line := range map[string]measuredLine{
		"a sponsor of many": {people: 12, fan: 5},
		"people who left":   {people: 12, fan: 1, removed: 5},
	} {
		t.Run(name, func(t *testing.T) {
			env := newCreatedStreamline(t, streamlineSettings())
			kind := streamlineKind{events: env.events, store: env.store, engine: env.engine(t)}
			require.NoError(t, kind.engine.CreateEmptyStreamline(ctx, historyStructure))
			stream := StreamlineStreamName(historyStructure)
			for v := int64(2); v <= line.version(); v++ {
				require.NoError(t, env.events.Append(ctx, stream, v-1, []platform.NewEvent{line.event(t, v)}))
				require.NoError(t, kind.project(ctx, streamlineSettings(), lastEvent(t, env.events, stream)))
			}
			projected := env.rowText(t)

			env = newCreatedStreamline(t, streamlineSettings())
			line.seed(t, env, 0)

			assert.Equal(t, projected, env.rowText(t))
		})
	}
}

// durablePostgres gives the test a server of its own that waits for the disk on
// each commit.
func durablePostgres(t *testing.T) {
	t.Helper()
	durable, err := testutil.StartPostgres("fsync=on")
	require.NoError(t, err)
	shared := pgContainer
	pgContainer = durable
	t.Cleanup(func() {
		pgContainer = shared
		durable.Terminate()
	})
	var fsync, commit string
	pool := durable.NewPool(t)
	require.NoError(t, pool.QueryRow(context.Background(), `SELECT current_setting('fsync'), current_setting('synchronous_commit')`).Scan(&fsync, &commit))
	require.Equal(t, []string{"on", "on"}, []string{fsync, commit}, "fsync and synchronous_commit")
}

// TestMeasureStreamline times joins, removals, loads, rebuilds and engine calls on a long streamline.
func TestMeasureStreamline(t *testing.T) {
	setting := os.Getenv("MLMFORGE_MEASURE_STREAMLINE")
	if setting == "" {
		t.Skip("set MLMFORGE_MEASURE_STREAMLINE to a number of people to time a streamline of that length")
	}
	people, err := strconv.Atoi(setting)
	require.NoError(t, err)
	require.GreaterOrEqual(t, people, minMeasuredPeople)
	newer, err := staleWorkerBinary(releaseWorkerPath, engineSourceRoot)
	require.NoError(t, err, "check whether %s is older than its source; 'cargo build --release --package network-engine-worker' in engine/ builds it", releaseWorkerPath)
	require.Empty(t, newer, "this source is newer than %s", releaseWorkerPath)
	findWorkerBinary(t)
	durablePostgres(t)

	report := func(name string, took, limit time.Duration, more string) {
		verdict := "no limit"
		switch limited := limit.Round(time.Millisecond).String(); {
		case limit != 0 && people != limitPeople:
			verdict = "not judged at this length"
		case limit != 0 && took > limit:
			verdict = "OVER " + limited
		case limit != 0:
			verdict = "within " + limited
		}
		t.Logf("MEASURED %d people | %s | %s | %s%s", people, name, took.Round(time.Millisecond), verdict, more)
	}
	for _, c := range streamlineCases(people) {
		t.Run(c.name, func(t *testing.T) {
			m := c.run(t, releaseWorkerPath)
			more := fmt.Sprintf(" | comparison alone %s", m.comparison.Round(time.Millisecond))
			if !c.noSnap {
				more += fmt.Sprintf(" | %d events after the snapshot, stored a new one: %t", c.later, m.stored)
			}
			report(c.name, m.command, c.limit, more)
		})
	}
	t.Run("engine only", func(t *testing.T) {
		engine, err := NewEngineClient(context.Background(), releaseWorkerPath)
		require.NoError(t, err)
		t.Cleanup(func() { _ = engine.Stop() })
		long, short := chooseTimes(t, engine, people, 2000)
		report("2000 round_robin choices, long stream", long, 2*short, fmt.Sprintf(" | short stream %s", short.Round(time.Millisecond)))
		for _, o := range ownerTimes(t, engine, min(people, maxStreamAllowance)) {
			report(o.name, o.took, 0, "")
		}
	})
	t.Run("an owner's leave", func(t *testing.T) {
		streams := min(people, maxStreamAllowance)
		took, limit := ownerLeaveTime(t, releaseWorkerPath, streams)
		report(fmt.Sprintf("store the leave of an owner alone in %d streams", streams), took, limit/3,
			fmt.Sprintf(" | its deadline %s", limit.Round(time.Millisecond)))
	})
}
