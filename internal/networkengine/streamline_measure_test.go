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
			event, err := newTreeEvent(EventTypeStreamlineChanged, changeOf(l.steps(v)...), nil)
			require.NoError(t, err)
			batch = append(batch, event)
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
		[]string{"structure_id", "stream_id", "seated_version", "seated_step", "user_id", "enrolled_at"},
		pgx.CopyFromSlice(len(stream.People), func(i int) ([]any, error) {
			p := stream.People[i]
			return []any{historyStructure, int64(1), int64(l.removed + i + 2), int32(0), p.UserID, time.Unix(p.EnrolledAt, 0)}, nil
		}))
	require.NoError(t, err)
	_, err = env.pool.CopyFrom(ctx, pgx.Identifier{"streamline_members"},
		[]string{"structure_id", "user_id", "joined_version", "sponsor_id", "joined_at"},
		pgx.CopyFromSlice(len(stream.People), func(i int) ([]any, error) {
			p := stream.People[i]
			return []any{historyStructure, p.UserID, int64(l.removed + i + 2), sponsors[p.UserID], time.Unix(p.EnrolledAt, 0)}, nil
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
	request  historyRequest // the write to time; a load when it names no operation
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
	}
}

// run seeds the case, times its command in a fresh worker, and then times the
// comparison that command made on its own.
func (c streamlineCase) run(t *testing.T, worker string) (command, comparison time.Duration) {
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

	start := time.Now()
	w := env.writer(t)
	if c.request.op == "" {
		loaded, err := w.Load(ctx, historyStructure)
		command = time.Since(start)
		require.NoError(t, err)
		require.Equal(t, LoadResult{TreeID: historyStructure, Nodes: c.expected}, loaded)
	} else {
		res, err := ask(w, c.request)
		command = time.Since(start)
		requireWritten(t, res, err)
	}

	start = time.Now()
	_, rows, err := env.store.ProjectedRows(ctx, historyStructure)
	require.NoError(t, err)
	kind := streamlineKind{engine: w.engine}
	require.NoError(t, kind.checkRows(historyStructure, streamlineSettings(), rows))
	diff, err := kind.compareRestored(ctx, historyStructure, rows)
	comparison = time.Since(start)
	require.NoError(t, err)
	require.Empty(t, diff)
	require.Len(t, rows.Members, c.expected)
	return command, comparison
}

// chooseTimes returns how long rounds round-robin choices take a sponsor of 100
// streams, when the first of them holds longest people and when it holds 10.
func chooseTimes(t *testing.T, engine *EngineClient, longest, rounds int) (long, short time.Duration) {
	t.Helper()
	const streams, others = 100, 10
	ctx, sponsor := context.Background(), testUserUUID(1)
	settings := streamlineSettings()
	settings.AssignmentMode = config.AssignmentModeRoundRobin
	policy, err := resolveStreamlinePolicy(settings)
	require.NoError(t, err)
	choose := func(structure, first int) time.Duration {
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
		start := time.Now()
		for range rounds {
			view, err := engine.GetStreamlineView(ctx, id, []string{sponsor}, false)
			require.NoError(t, err)
			_, err = policy.Streams.ChooseStream(view.People[0], nil, nil)
			require.NoError(t, err)
		}
		return time.Since(start)
	}
	return choose(1, longest), choose(2, others)
}

// ownerTimes returns how long the engine takes to check one owner's streams
// being closed and being released, in one step and in a step each.
func ownerTimes(t *testing.T, engine *EngineClient, streams int) map[string]time.Duration {
	t.Helper()
	ctx, owner, id := context.Background(), testUserUUID(1), testTreeUUID(3)
	require.NoError(t, engine.CreateEmptyStreamline(ctx, id))
	require.NoError(t, engine.ApplyStreamChange(ctx, id, []StreamStep{openStreams(owner, 1, uint32(streams), 1)}, nextEventUUID()))
	all := make([]uint32, streams)
	for i := range all {
		all[i] = uint32(i + 1)
	}
	times := map[string]time.Duration{}
	for name, tc := range map[string]struct {
		first []StreamStep
		kind  string
	}{
		"close":   {[]StreamStep{{Kind: StreamStepLeave, UserID: owner}}, StreamStepCloseStreams},
		"release": {nil, StreamStepSetOwner},
	} {
		together := append(slices.Clone(tc.first), StreamStep{Kind: tc.kind, StreamIDs: all})
		apart := slices.Clone(tc.first)
		for i := range all {
			apart = append(apart, StreamStep{Kind: tc.kind, StreamIDs: all[i : i+1]})
		}
		for how, steps := range map[string][]StreamStep{" in one step": together, " in a step each": apart} {
			start := time.Now()
			require.NoError(t, engine.CheckStreamChange(ctx, id, steps))
			times[name+how] = time.Since(start)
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

// TestMeasureStreamline times the commands whose cost grows with a streamline.
// Set MLMFORGE_MEASURE_STREAMLINE to a number of people to run it.
func TestMeasureStreamline(t *testing.T) {
	setting := os.Getenv("MLMFORGE_MEASURE_STREAMLINE")
	if setting == "" {
		t.Skip("set MLMFORGE_MEASURE_STREAMLINE to a number of people to time a streamline of that length")
	}
	people, err := strconv.Atoi(setting)
	require.NoError(t, err)
	require.GreaterOrEqual(t, people, minMeasuredPeople)
	newer, err := staleWorkerBinary(releaseWorkerPath, engineSourceRoot)
	require.NoError(t, err, "run 'cargo build --release --package network-engine-worker' in engine/")
	require.Empty(t, newer, "this source is newer than %s", releaseWorkerPath)

	report := func(name string, took, limit time.Duration, more string) {
		verdict := "no limit"
		if limit != 0 && people == limitPeople {
			if verdict = "within " + limit.String(); took > limit {
				verdict = "OVER " + limit.String()
			}
		}
		t.Logf("MEASURED %d people | %s | %s | %s%s", people, name, took.Round(time.Millisecond), verdict, more)
	}
	for _, c := range streamlineCases(people) {
		t.Run(c.name, func(t *testing.T) {
			command, comparison := c.run(t, releaseWorkerPath)
			report(c.name, command, c.limit, fmt.Sprintf(" | comparison alone %s", comparison.Round(time.Millisecond)))
		})
	}
	t.Run("engine only", func(t *testing.T) {
		engine, err := NewEngineClient(context.Background(), releaseWorkerPath)
		require.NoError(t, err)
		t.Cleanup(func() { _ = engine.Stop() })
		long, short := chooseTimes(t, engine, people, 2000)
		report("2000 round_robin choices, long stream", long, 2*short, fmt.Sprintf(" | short stream %s", short.Round(time.Millisecond)))
		for name, took := range ownerTimes(t, engine, min(people, maxStreamAllowance)) {
			report(name, took, 0, "")
		}
	})
	t.Run("an owner's leave", func(t *testing.T) {
		streams := min(people, maxStreamAllowance)
		took, limit := ownerLeaveTime(t, releaseWorkerPath, streams)
		report(fmt.Sprintf("store the leave of an owner alone in %d streams", streams), took, limit/3,
			fmt.Sprintf(" | its deadline %s", limit.Round(time.Millisecond)))
	})
}
