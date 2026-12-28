package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mlmforge/mlmforge/internal/platform"
)

// stoppingEvents fails each append before it reaches the store.
type stoppingEvents struct{ platform.EventStore }

func (stoppingEvents) Append(context.Context, string, int64, []platform.NewEvent) error {
	return errStopped
}

// stoppingEngine fails every change applied after a check.
type stoppingEngine struct {
	StreamlineEngine
	checked bool
}

func (e *stoppingEngine) CheckStreamChange(ctx context.Context, structure string, steps []StreamStep) error {
	e.checked = true
	return e.StreamlineEngine.CheckStreamChange(ctx, structure, steps)
}

func (e *stoppingEngine) ApplyStreamChange(ctx context.Context, structure string, steps []StreamStep, eventID string) error {
	if e.checked {
		return errStopped
	}
	return e.StreamlineEngine.ApplyStreamChange(ctx, structure, steps, eventID)
}

// stoppingStore fails each change before it is stored.
type stoppingStore struct{ StreamlineStore }

func (stoppingStore) ProjectChange(context.Context, string, []StreamStep, int64) error {
	return errStopped
}

func TestStreamlineWriter_AStopBeforeTheAppendSavesNothing(t *testing.T) {
	env := newCreatedStreamline(t, streamlineSettings())
	env.run(t, streamJoin(1, 0, 10))
	env.eventStore = stoppingEvents{env.events}

	_, err := ask(env.writer(t), streamJoin(2, 1, 20))

	require.ErrorIs(t, err, errStopped)
	env.eventStore = env.events
	loaded, _ := env.load(t)
	assert.Equal(t, LoadResult{TreeID: historyStructure, Nodes: 1}, loaded)
	env.run(t, streamJoin(2, 1, 20))
}

func TestStreamlineWriter_AStopAfterTheAppendIsCaughtUp(t *testing.T) {
	stops := map[string]func(*streamlineEnv){
		"before the engine applied it": func(env *streamlineEnv) {
			env.engineOf = func(e StreamlineEngine) StreamlineEngine { return &stoppingEngine{StreamlineEngine: e} }
		},
		"after the engine applied it": func(env *streamlineEnv) { env.store = stoppingStore{env.store} },
	}
	recoveries := map[string]func(t *testing.T, env *streamlineEnv) *CaughtUpEvent{
		"a load": func(t *testing.T, env *streamlineEnv) *CaughtUpEvent {
			res, state := env.load(t)
			assert.Equal(t, 2, res.Nodes)
			assert.Len(t, state.Streams[0].People, 2)
			return res.CaughtUp
		},
		"the next write": func(t *testing.T, env *streamlineEnv) *CaughtUpEvent {
			res, err := ask(env.writer(t), streamJoin(3, 2, 30))
			requireWritten(t, res, err)
			return res.CaughtUp
		},
	}
	for stopped, stop := range stops {
		for recovered, recovery := range recoveries {
			t.Run(stopped+", then "+recovered, func(t *testing.T) {
				env := newCreatedStreamline(t, streamlineSettings())
				env.run(t, streamJoin(1, 0, 10))
				store := env.store
				stop(env)

				res, err := ask(env.writer(t), streamJoin(2, 1, 20))

				require.NoError(t, err)
				require.ErrorIs(t, res.ProjectionErr, errStopped)
				assert.Equal(t, int64(3), res.Version)
				assert.Equal(t, &ProjectionObservation{Version: 2, Found: true}, res.Observed)
				env.engineOf, env.store = nil, store
				assert.Equal(t, &CaughtUpEvent{EventID: res.EventID, Version: 3, Type: EventTypeStreamlineChanged}, recovery(t, env))
				loaded, _ := env.load(t)
				assert.Nil(t, loaded.CaughtUp)
			})
		}
	}
}

func TestStreamlineWriter_ACreatedEventThatWasNotProjectedIsCaughtUp(t *testing.T) {
	env := newStreamlineEnv(t)
	saved := env.saveStreamlineEvent(t, EventTypeStreamlineCreated, createdPayload())

	res, err := ask(env.writer(t), streamJoin(1, 0, 10))

	requireWritten(t, res, err)
	assert.Equal(t, &CaughtUpEvent{EventID: saved.ID, Version: 1, Type: EventTypeStreamlineCreated}, res.CaughtUp)
	loaded, _ := env.load(t)
	assert.Equal(t, LoadResult{TreeID: historyStructure, Nodes: 1}, loaded)
}

func reject(t *testing.T, env *streamlineEnv, eventID string) (RejectResult, error) {
	t.Helper()
	return env.writer(t).Reject(context.Background(),
		StreamlineRejectRequest{StructureID: historyStructure, EventID: eventID, Actor: testActor, Reason: testReason})
}

func TestStreamlineWriter_AnEventThatCannotApplyStopsTheStreamlineUntilItIsRejected(t *testing.T) {
	owner, someoneElse := testUserUUID(1), testUserUUID(9)
	for name, tc := range map[string]struct {
		payload any
		want    string
	}{
		"a step the engine refuses": {changeOf(StreamStep{Kind: StreamStepLeave, UserID: someoneElse}), "USER_NOT_FOUND"},
		"a final state the engine refuses": {
			changeOf(StreamStep{Kind: StreamStepSetOwner, StreamIDs: []uint32{1}, OwnerID: &someoneElse}), engineCodeChangeFinalStateRefused},
		"new streams and a step the engine refuses": {changeOf(
			StreamStep{Kind: StreamStepOpenStreams, FirstStreamID: 2, Count: 1, OwnerID: &owner, CreatedAt: 15},
			StreamStep{Kind: StreamStepLeave, UserID: someoneElse}), "USER_NOT_FOUND"},
		"a time the tables cannot hold": {
			changeOf(StreamStep{Kind: StreamStepOpenStreams, FirstStreamID: 2, Count: 1, OwnerID: &owner, CreatedAt: 1 << 60}), "holds time"},
		"an unknown step kind": {map[string]any{"schema": 1, "structure_id": historyStructure, "steps": []any{map[string]any{"kind": "swap"}}}, "swap"},
	} {
		t.Run(name, func(t *testing.T) {
			env := newCreatedStreamline(t, streamlineSettings())
			env.run(t, streamJoin(1, 0, 10))
			bad := env.saveStreamlineEvent(t, EventTypeStreamlineChanged, tc.payload)

			_, err := ask(env.writer(t), streamJoin(2, 1, 20))

			var failed *CatchUpFailedError
			require.ErrorAs(t, err, &failed)
			require.ErrorContains(t, err, tc.want)
			_, err = env.writer(t).Load(context.Background(), historyStructure)
			require.ErrorAs(t, err, &failed)

			rejected, err := reject(t, env, bad.ID)

			require.NoError(t, errors.Join(err, rejected.ProjectionErr, rejected.ReleaseErr))
			assert.Equal(t, RejectOutcomeRejected, rejected.Outcome)
			assert.Equal(t, int64(4), rejected.Version)
			saved := lastEvent(t, env.events, bad.Stream)
			assert.JSONEq(t, `{"structure_id": "`+historyStructure+`", "rejected_event_id": "`+bad.ID+`", "rejected_version": 3,
				"rejected_type": "streamline.changed", "reason": "`+testReason+`"}`, string(saved.Payload))
			var meta treeEventMetadata
			require.NoError(t, json.Unmarshal(saved.Metadata, &meta))
			assert.Equal(t, testActor, meta.actor())
			again, err := reject(t, env, bad.ID)
			require.NoError(t, err)
			assert.Equal(t, RejectOutcomeAlreadyApplied, again.Outcome)
			env.run(t, streamJoin(2, 1, 20), streamTotal(1, 2))
			loaded, state := env.load(t)
			assert.Equal(t, LoadResult{TreeID: historyStructure, Nodes: 2}, loaded)
			assert.Equal(t, uint32(3), state.NextStreamID)
		})
	}
}

func TestStreamlineWriter_ARejectionThatWasNotProjectedNamesTheCommand(t *testing.T) {
	env := newCreatedStreamline(t, streamlineSettings())
	bad := env.saveStreamlineEvent(t, EventTypeStreamlineChanged, changeOf(StreamStep{Kind: StreamStepLeave, UserID: testUserUUID(9)}))
	rejection := env.saveStreamlineEvent(t, EventTypeStreamlineEventRejected, streamlineRejectionOf(bad))

	_, err := ask(env.writer(t), streamJoin(1, 0, 10))

	require.EqualError(t, err, "stream "+rejection.Stream+" ends with rejection "+rejection.ID+" at version 3 of event "+bad.ID+
		", and streamline "+historyStructure+" has projected version 1; nothing was appended. "+
		"Run mlmforge streamline reject-event --streamline-id "+historyStructure+" --event-id "+bad.ID+" --admin-id <uuid> --reason <text> again to project it")
	resumed, err := reject(t, env, bad.ID)
	require.NoError(t, errors.Join(err, resumed.ProjectionErr))
	assert.Equal(t, RejectOutcomeResumed, resumed.Outcome)
	env.run(t, streamJoin(1, 0, 10))
}

func TestStreamlineWriter_AnEventThatCanApplyIsNotRejected(t *testing.T) {
	env := newCreatedStreamline(t, streamlineSettings())
	created := lastEvent(t, env.events, StreamlineStreamName(historyStructure))

	_, err := reject(t, env, created.ID)

	require.ErrorContains(t, err, `of type "streamline.created", which reject-event does not reject; nothing was appended`)
	env.run(t, streamJoin(1, 0, 10))
	joined := lastEvent(t, env.events, created.Stream)
	_, err = reject(t, env, joined.ID)
	require.ErrorContains(t, err, "returned no error; nothing was appended")
	env.store = unreadableStreamlines{env.store}
	_, err = reject(t, env, joined.ID)
	require.ErrorContains(t, err, "is not one reject-event accepts as evidence; nothing was appended")
	assert.Equal(t, joined, lastEvent(t, env.events, created.Stream))
}

func TestStreamlineWriter_ASavedEventThatCanApplyIsProjectedNotRejected(t *testing.T) {
	env := newCreatedStreamline(t, streamlineSettings())
	env.run(t, streamJoin(1, 0, 10))
	owner := testUserUUID(1)
	saved := env.saveStreamlineEvent(t, EventTypeStreamlineChanged,
		changeOf(StreamStep{Kind: StreamStepOpenStreams, FirstStreamID: 2, Count: 1, OwnerID: &owner, CreatedAt: 15}))

	_, err := reject(t, env, saved.ID)

	require.ErrorContains(t, err, "returned no error; nothing was appended")
	assert.Equal(t, saved, lastEvent(t, env.events, saved.Stream))
	loaded, state := env.load(t)
	assert.Nil(t, loaded.CaughtUp)
	assert.Equal(t, uint32(3), state.NextStreamID)
}

// unreadableStreamlines cannot read a streamline's rows.
type unreadableStreamlines struct{ StreamlineStore }

func (unreadableStreamlines) ProjectedRows(context.Context, string) (int64, *StreamlineRows, error) {
	return 0, nil, errStopped
}

func TestStreamlineWriter_AProjectedEventDeliveredAgainChangesNothing(t *testing.T) {
	ctx := context.Background()
	env := newCreatedStreamline(t, streamlineSettings())
	env.run(t, streamJoin(1, 0, 10), streamJoin(2, 1, 20))
	version, rows, err := env.store.ProjectedRows(ctx, historyStructure)
	require.NoError(t, err)
	for _, ev := range streamEvents(t, env.events, StreamlineStreamName(historyStructure)) {
		engine := startWorker(t)
		kind := streamlineKind{events: env.events, store: env.store, engine: engine}
		require.NoError(t, engine.CreateEmptyStreamline(ctx, historyStructure))
		_, err := kind.replay(ctx, historyStructure, streamlineSettings(), 1, ev.Version-1, nil)
		require.NoError(t, err)

		require.NoError(t, kind.redeliver(ctx, streamlineSettings(), ev), "version %d", ev.Version)

		versionAfter, rowsAfter, err := env.store.ProjectedRows(ctx, historyStructure)
		require.NoError(t, err)
		assert.Equal(t, version, versionAfter)
		assert.Equal(t, rows, rowsAfter)
	}
}

// cancelingEngine cancels its caller's context once a checked change is applied.
type cancelingEngine struct {
	StreamlineEngine
	cancel  context.CancelFunc
	checked bool
}

func (e *cancelingEngine) CheckStreamChange(ctx context.Context, structure string, steps []StreamStep) error {
	e.checked = true
	return e.StreamlineEngine.CheckStreamChange(ctx, structure, steps)
}

func (e *cancelingEngine) ApplyStreamChange(ctx context.Context, structure string, steps []StreamStep, eventID string) error {
	err := e.StreamlineEngine.ApplyStreamChange(ctx, structure, steps, eventID)
	if e.checked {
		e.cancel()
	}
	return err
}

func TestStreamlineWriter_AChangeTheEngineConfirmedIsProjectedAfterTheCallerGivesUp(t *testing.T) {
	env := newCreatedStreamline(t, streamlineSettings())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env.engineOf = func(e StreamlineEngine) StreamlineEngine {
		return &cancelingEngine{StreamlineEngine: e, cancel: cancel}
	}

	res, err := env.writer(t).Join(ctx, StreamlineJoinRequest{StructureID: historyStructure, UserID: testUserUUID(1), Actor: testActor})

	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	require.Error(t, ctx.Err())
	env.engineOf = nil
	loaded, _ := env.load(t)
	assert.Equal(t, LoadResult{TreeID: historyStructure, Nodes: 1}, loaded)
}

func TestStreamlineRejections_AreRefusedWhenTheyNameTheWrongThing(t *testing.T) {
	ctx := context.Background()
	bad := changeOf(StreamStep{Kind: StreamStepLeave, UserID: testUserUUID(9)})
	for name, tc := range map[string]struct {
		payload            func(created, changed platform.Event) StreamlineEventRejectedPayload
		replay, projection string
	}{
		"another streamline's rejection": {func(_, changed platform.Event) StreamlineEventRejectedPayload {
			p := streamlineRejectionOf(changed)
			p.StructureID = writerTree
			return p
		}, `names structure_id "` + writerTree + `"`, `names structure_id "` + writerTree + `"`},
		"a rejection of created": {func(created, _ platform.Event) StreamlineEventRejectedPayload {
			return streamlineRejectionOf(created)
		}, `observed event `, `of type "streamline.created", which cannot be rejected; nothing was projected`},
	} {
		t.Run(name, func(t *testing.T) {
			env := newCreatedStreamline(t, streamlineSettings())
			created := lastEvent(t, env.events, StreamlineStreamName(historyStructure))
			changed := env.saveStreamlineEvent(t, EventTypeStreamlineChanged, bad)
			rejection := env.saveStreamlineEvent(t, EventTypeStreamlineEventRejected, tc.payload(created, changed))
			engine := env.engine(t)
			require.NoError(t, engine.CreateEmptyStreamline(ctx, historyStructure))
			kind := streamlineKind{events: env.events, store: env.store, engine: engine}

			_, err := kind.replay(ctx, historyStructure, streamlineSettings(), 1, 3, nil)
			assert.ErrorContains(t, err, tc.replay)

			assert.ErrorContains(t, kind.project(ctx, streamlineSettings(), rejection), tc.projection)
			version, _, err := env.store.ProjectedVersion(ctx, historyStructure)
			require.NoError(t, err)
			assert.Equal(t, int64(1), version)
		})
	}
}
