package networkengine

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStreamlineWriter_AStreamlineSurvivesARestart(t *testing.T) {
	into := func(r historyRequest, stream uint32) historyRequest {
		r.stream = &stream
		return r
	}
	for name, tc := range map[string]struct {
		requests []historyRequest
		people   int
	}{
		"created":               {},
		"the first join":        {[]historyRequest{streamJoin(1, 0, 10)}, 1},
		"a join":                {[]historyRequest{streamJoin(1, 0, 10), streamJoin(2, 1, 20), streamJoin(3, 2, 30)}, 3},
		"a remove":              {[]historyRequest{streamJoin(1, 0, 10), streamJoin(2, 1, 20), streamJoin(3, 2, 30), streamLeave(2)}, 2},
		"a raise":               {[]historyRequest{streamJoin(1, 0, 10), streamJoin(2, 1, 20), streamTotal(2, 4)}, 2},
		"a lower":               {[]historyRequest{streamJoin(1, 0, 10), streamTotal(1, 3), streamJoin(2, 1, 20), streamTotal(1, 1)}, 2},
		"a raise after a lower": {[]historyRequest{streamJoin(1, 0, 10), streamTotal(1, 3), streamJoin(2, 1, 20), streamTotal(1, 1), streamTotal(1, 4)}, 2},
		"emptied":               {[]historyRequest{streamJoin(1, 0, 10), streamTotal(1, 3), streamJoin(2, 1, 20), streamLeave(1), streamLeave(2)}, 0},
		"a person who joins again": {
			[]historyRequest{streamJoin(1, 0, 10), streamJoin(2, 1, 20), streamLeave(2), streamJoin(2, 1, 40)}, 2},
		"the calls MLM-694 reported": {
			[]historyRequest{streamJoin(1, 0, 10), streamTotal(1, 2), into(streamJoin(2, 1, 30), 2), into(streamJoin(3, 1, 40), 2)}, 3},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			env := newStreamlineEnv(t)
			live := env.writer(t)
			res, err := live.Create(ctx, createStreamline(streamlineSettings()))
			requireWritten(t, res, err)
			postgres, beforeLast := env.snapshots, NewMemorySnapshotStore()
			for i, r := range tc.requests {
				if i == len(tc.requests)-1 {
					env.snapshots = beforeLast
					env.takeSnapshot(t)
					env.snapshots = postgres
				}
				live = env.writer(t)
				res, err = ask(live, r)
				requireWritten(t, res, err)
			}
			want := requireStreamline(t, live.engine)
			taken, err := live.engine.TakeSnapshot(ctx, historyStructure)
			require.NoError(t, err)

			restores := 0
			env.engineOf = func(e StreamlineEngine) StreamlineEngine {
				return &watchedStreamline{StreamlineEngine: e, restores: &restores}
			}
			for _, start := range []struct {
				from     string
				prepare  func()
				restores int
			}{
				{"its events", func() {}, 0},
				{"a snapshot of everything", func() { env.takeSnapshot(t) }, 1},
				{"a snapshot and the last change", func() { env.snapshots = beforeLast }, min(1, len(tc.requests))},
			} {
				start.prepare()
				restores = 0
				w := env.writer(t)
				loaded, err := w.Load(ctx, historyStructure)
				require.NoError(t, err, start.from)
				assert.Equal(t, start.restores, restores, start.from)
				assert.Equal(t, LoadResult{TreeID: historyStructure, Nodes: tc.people}, loaded, start.from)
				assert.Equal(t, want, requireStreamline(t, w.engine), start.from)
				again, err := w.engine.TakeSnapshot(ctx, historyStructure)
				require.NoError(t, err)
				assert.JSONEq(t, string(taken.Data), string(again.Data), start.from)
			}
		})
	}
}

func TestStreamlineWriter_AJoinTimeIsCheckedAsItIsStored(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		at      time.Time
		refused bool
	}{
		"a fraction after the zero time":  {time.Date(1, 1, 1, 0, 0, 0, 500_000_000, time.UTC), true},
		"the year 10000 in UTC":           {time.Date(9999, 12, 31, 23, 30, 0, 0, time.FixedZone("", -3600)), true},
		"a fraction of an ordinary time":  {time.Date(2026, 3, 1, 12, 0, 0, 900_000_000, time.UTC), false},
		"the year 10000 in its zone only": {time.Date(10_000, 1, 1, 0, 30, 0, 0, time.FixedZone("", 3600)), false},
	} {
		t.Run(name, func(t *testing.T) {
			env := newCreatedStreamline(t, streamlineSettings())

			res, err := env.writer(t).Join(ctx, StreamlineJoinRequest{StructureID: historyStructure, UserID: testUserUUID(1),
				EnrolledAt: tc.at, Actor: testActor, Reason: testReason})

			if tc.refused {
				requireCode(t, err, RefusalInvalidRequest)
				require.ErrorContains(t, err, "enrolled_at "+tc.at.Format(time.RFC3339Nano)+" cannot be stored; nothing was appended")
				assert.Len(t, streamEvents(t, env.events, StreamlineStreamName(historyStructure)), 1)
				return
			}
			requireWritten(t, res, err)
			_, state := env.load(t)
			assert.Equal(t, tc.at.Unix(), state.Streams[0].People[0].EnrolledAt)
		})
	}
}

func TestStreamlineWriter_ALoadUsesTheSnapshotItFinds(t *testing.T) {
	env := newCreatedStreamline(t, streamlineSettings())
	env.takeSnapshot(t)
	restores := 0
	env.engineOf = func(e StreamlineEngine) StreamlineEngine {
		return &watchedStreamline{StreamlineEngine: e, restores: &restores}
	}

	loaded, state := env.load(t)

	assert.Equal(t, 1, restores)
	assert.Empty(t, loaded.Warnings)
	assert.Equal(t, uint32(1), state.NextStreamID)
}

func TestStreamlineWriter_RandomHistoriesAreSavedAsTheEngineHoldsThem(t *testing.T) {
	const requests = 100
	savedKinds := map[string]int{}
	for i, settings := range everyStreamlineSettings() {
		t.Run(fmt.Sprintf("%s, choice %t, %s", settings.AssignmentMode, settings.EnrollmentStreamChoice, settings.FreezeOnDemotion), func(t *testing.T) {
			ctx := context.Background()
			env := newCreatedStreamline(t, settings)
			engine := env.engine(t)
			history := newHistoryGenerator(1, uint64(i))
			state := &StreamlineState{NextStreamID: 1}
			for range requests {
				_, err := engine.DropStructure(ctx, historyStructure)
				require.NoError(t, err)
				r := history.next(state)

				res, err := ask(NewStreamlineWriter(env.events, env.store, env.snapshots, engine, env.locker), r)

				_, fault := codeOf(err)
				require.NoError(t, fault, "%s", r)
				require.NoError(t, res.ProjectionErr, "%s", r)
				state = requireStreamline(t, engine)
				_, rows, err := env.store.ProjectedRows(ctx, historyStructure)
				require.NoError(t, err)
				require.Empty(t, streamlineDifference(state, rows.state()), "%s", r)
				require.NoError(t, streamlineKind{}.checkRows(historyStructure, settings, rows), "%s", r)
			}
			stored := env.rowText(t)
			env.emptyTables(t)
			env.rebuild(t)
			require.Equal(t, stored, env.rowText(t), "rows rebuilt from the events")
			for _, ev := range streamEvents(t, env.events, StreamlineStreamName(historyStructure))[1:] {
				changed, err := readStreamlineChanged(ev)
				require.NoError(t, err)
				for _, step := range changed.Steps {
					savedKinds[step.Kind]++
				}
			}
		})
	}
	for _, kind := range []string{StreamStepOpenStreams, StreamStepJoin, StreamStepLeave, StreamStepSetSponsor, StreamStepSetOwner,
		StreamStepFreeze, StreamStepUnfreeze, StreamStepCloseStreams} {
		assert.GreaterOrEqual(t, savedKinds[kind], 5, "saved %s steps", kind)
	}
}

// watchedStreamline counts the snapshots restored into an engine.
type watchedStreamline struct {
	StreamlineEngine
	restores *int
}

func (w *watchedStreamline) RestoreSnapshot(ctx context.Context, structure string, format int, treeType string, data json.RawMessage) error {
	*w.restores++
	return w.StreamlineEngine.RestoreSnapshot(ctx, structure, format, treeType, data)
}

func TestStreamlineReplay_ReadsOnlyTheStepsOfAChange(t *testing.T) {
	for name, tc := range map[string]struct{ policy, request any }{
		"names nobody knows": {"v99", map[string]any{"operation": "swap", "user_id": "nope"}},
		"other JSON types":   {2, "swap"},
	} {
		t.Run(name, func(t *testing.T) {
			env := newCreatedStreamline(t, streamlineSettings())
			one := testUserUUID(1)
			env.saveStreamlineEvent(t, EventTypeStreamlineChanged, map[string]any{
				"schema": 1, "structure_id": historyStructure, "changed_at": writeTime, "policy": tc.policy, "request": tc.request,
				"steps": []StreamStep{{Kind: StreamStepOpenStreams, FirstStreamID: 1, Count: 1, OwnerID: &one, CreatedAt: 10}},
			})

			caughtUp, want := env.load(t)
			replayed, state := env.load(t)

			assert.NotNil(t, caughtUp.CaughtUp)
			assert.Nil(t, replayed.CaughtUp)
			assert.Equal(t, 1, replayed.Nodes)
			assert.Equal(t, want, state)
		})
	}
}
