package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/require"
)

// stoppingBoards fails every change applied after a check.
type stoppingBoards struct {
	BoardPlanEngine
	checked bool
}

func (e *stoppingBoards) CheckBoardChange(ctx context.Context, structure string, steps []BoardStep, at int64) error {
	e.checked = true
	return e.BoardPlanEngine.CheckBoardChange(ctx, structure, steps, at)
}

func (e *stoppingBoards) ApplyBoardChange(ctx context.Context, structure string, steps []BoardStep, at int64, eventID string) error {
	if e.checked {
		return errStopped
	}
	return e.BoardPlanEngine.ApplyBoardChange(ctx, structure, steps, at, eventID)
}

// stoppingBoardStore fails each change before it is stored.
type stoppingBoardStore struct{ BoardStore }

func (stoppingBoardStore) ProjectChange(context.Context, string, storedBoardChange) error {
	return errStopped
}

func TestBoardWriter_AStopBeforeTheAppendSavesNothing(t *testing.T) {
	env := newCreatedBoards(t, bottomBoards())
	env.run(t, joining(1)...)
	env.eventStore = stoppingEvents{env.events}

	_, err := askBoards(env.writer(t), joining(2)[0])

	require.ErrorIs(t, err, errStopped)
	env.eventStore = env.events
	_, state := env.load(t)
	require.Equal(t, []string{"#0[1]"}, boardLists(state))
	env.run(t, joining(2)...)
}

// savedRows returns the board plan's saved rows. Board and event IDs are
// replaced by names that match across runs.
func (e *boardEnv) savedRows(t *testing.T) map[string][]string {
	t.Helper()
	ctx := context.Background()
	texts := func(sql string) []string {
		rows, err := e.pool.Query(ctx, sql, boardStructure)
		require.NoError(t, err)
		found, err := pgx.CollectRows(rows, pgx.RowTo[string])
		require.NoError(t, err)
		return found
	}
	var names []string
	for i, id := range texts(`SELECT board_id::text FROM boards WHERE structure_id = $1 ORDER BY seq`) {
		names = append(names, id, fmt.Sprintf("board %d", i))
	}
	for _, ev := range streamEvents(t, e.events, BoardStreamName(boardStructure)) {
		names = append(names, ev.ID, fmt.Sprintf("event %d", ev.Version))
	}
	shared, saved := strings.NewReplacer(names...), map[string][]string{}
	for table, order := range map[string]string{
		"board_plans":   "structure_id",
		"boards":        "seq",
		"board_seats":   "seated_version, seated_step, seated_index",
		"board_members": "joined_version, user_id",
		"board_cycles":  "version, cycle_index",
	} {
		for _, row := range texts("SELECT row_to_json(r)::text FROM " + table + " AS r WHERE structure_id = $1 ORDER BY " + order) {
			saved[table] = append(saved[table], shared.Replace(row))
		}
		// Rows can tie in the query's order.
		slices.Sort(saved[table])
	}
	return saved
}

func TestBoardWriter_AStopAfterTheAppendIsCaughtUp(t *testing.T) {
	stops := map[string]func(*boardEnv){
		"before the engine applied it": func(env *boardEnv) {
			env.engineOf = func(e BoardPlanEngine) BoardPlanEngine { return &stoppingBoards{BoardPlanEngine: e} }
		},
		"after the engine applied it": func(env *boardEnv) { env.store = stoppingBoardStore{env.store} },
	}
	requests := map[string]boardRequest{
		"a join that cycles": {op: boardJoin, people: users(3)},
		"a leave":            {op: boardLeave, people: users(2)},
		"a compression":      {op: boardCompress, people: users(2)},
	}
	for asked, r := range requests {
		// uninterrupted is what the same requests leave when nothing stops them.
		uninterrupted := newCreatedBoards(t, bottomBoards())
		uninterrupted.run(t, joining(1, 2)...)
		cycles := uninterrupted.run(t, r).Cycles
		want := uninterrupted.savedRows(t)
		require.NotEmpty(t, want["board_seats"], asked)
		_, wantState := uninterrupted.load(t)
		uninterrupted.run(t, joining(4)...)
		wantNext := uninterrupted.savedRows(t)
		for stopped, stop := range stops {
			for _, next := range []string{"a load", "the next write"} {
				t.Run(asked+", stopped "+stopped+", then "+next, func(t *testing.T) {
					env := newCreatedBoards(t, bottomBoards())
					env.run(t, joining(1, 2)...)
					store := env.store
					stop(env)

					res, err := askBoards(env.writer(t), r)

					require.NoError(t, err)
					require.ErrorIs(t, res.ProjectionErr, errStopped)
					require.Equal(t, &ProjectionObservation{Version: 3, Found: true}, res.Observed)
					require.Len(t, res.Cycles, len(cycles))
					env.engineOf, env.store = nil, store
					var caughtUp *CaughtUpEvent
					rows := want
					if next == "a load" {
						loaded, state := env.load(t)
						caughtUp = loaded.CaughtUp
						require.Equal(t, boardLists(wantState), boardLists(state))
					} else {
						caughtUp, rows = env.run(t, joining(4)...).CaughtUp, wantNext
					}
					require.Equal(t, &CaughtUpEvent{EventID: res.EventID, Version: 4, Type: EventTypeBoardChanged}, caughtUp)
					loaded, _ := env.load(t)
					require.Nil(t, loaded.CaughtUp)
					require.Equal(t, rows, env.savedRows(t))
				})
			}
		}
	}
}

func TestBoardWriter_ACreatedEventThatWasNotProjectedIsCaughtUp(t *testing.T) {
	env := newBoardEnv(t)
	saved := env.saveBoardEvent(t, EventTypeBoardCreated, createdBoardPayload())

	res, err := askBoards(env.writer(t), joining(1)[0])

	requireWritten(t, res.WriteResult, err)
	require.Equal(t, &CaughtUpEvent{EventID: saved.ID, Version: 1, Type: EventTypeBoardCreated}, res.CaughtUp)
}

func rejectBoardEvent(t *testing.T, env *boardEnv, eventID string) (RejectResult, error) {
	t.Helper()
	return env.writer(t).Reject(context.Background(),
		BoardRejectRequest{StructureID: boardStructure, EventID: eventID, Actor: testActor, Reason: testReason})
}

func TestBoardWriter_ARejectNeedsAReason(t *testing.T) {
	_, err := unusedBoardWriter(t, platform.NewMemoryEventStore()).Reject(context.Background(),
		BoardRejectRequest{StructureID: boardStructure, EventID: nextEventUUID(), Actor: testActor, Reason: "  "})

	requireCode(t, err, RefusalInvalidRequest)
	require.ErrorContains(t, err, "the reason is empty after trimming whitespace")
}

func TestBoardWriter_AnEventThatCannotApplyStopsTheBoardsUntilItIsRejected(t *testing.T) {
	leaver := func(person int) BoardPlanChangedPayload {
		return BoardPlanChangedPayload{Schema: boardSchema, StructureID: boardStructure, ChangedAt: writeTime, Operation: BoardOperationLeave,
			Steps:  []BoardStep{{Kind: BoardStepUnseat, BoardID: numberedBoard(7), UserID: testUserUUID(person)}},
			Cycles: []BoardCycle{}, Request: BoardChangeRequest{UserID: testUserUUID(person)}}
	}
	for name, tc := range map[string]struct {
		payload any
		want    string
	}{
		"a step the engine refuses": {leaver(9), engineCodeChangeStepRefused},
		"an unknown step kind": {map[string]any{"schema": 1, "structure_id": boardStructure, "changed_at": writeTime, "operation": "leave",
			"steps": []any{map[string]any{"kind": "swap"}}}, `board step kind "swap" is unknown`},
		"cycles that do not match": {func() any {
			p := changedBoardPayload()
			p.Cycles = nil
			return p
		}(), "cycles has 0 entries"},
	} {
		t.Run(name, func(t *testing.T) {
			env := newCreatedBoards(t, bottomBoards())
			env.run(t, joining(1)...)
			bad := env.saveBoardEvent(t, EventTypeBoardChanged, tc.payload)

			_, err := askBoards(env.writer(t), joining(2)[0])

			var failed *CatchUpFailedError
			require.ErrorAs(t, err, &failed)
			require.ErrorContains(t, err, tc.want)
			_, err = env.writer(t).Load(context.Background(), boardStructure)
			require.ErrorAs(t, err, &failed)

			rejected, err := rejectBoardEvent(t, env, bad.ID)
			require.NoError(t, errors.Join(err, rejected.ProjectionErr, rejected.ReleaseErr))
			require.Equal(t, RejectOutcomeRejected, rejected.Outcome)
			again, err := rejectBoardEvent(t, env, bad.ID)
			require.NoError(t, err)
			require.Equal(t, RejectOutcomeAlreadyApplied, again.Outcome)
			env.run(t, joining(2)...)
			_, state := env.load(t)
			require.Equal(t, []string{"#0[1 2]"}, boardLists(state))
		})
	}
}

func TestBoardWriter_ASnapshotFromBeforeARejectionStillLoads(t *testing.T) {
	env := newCreatedBoards(t, bottomBoards())
	env.run(t, joining(1)...)
	env.takeSnapshot(t)
	bad := env.saveBoardEvent(t, EventTypeBoardChanged, changedBoardPayload())
	rejected, err := rejectBoardEvent(t, env, bad.ID)
	require.NoError(t, errors.Join(err, rejected.ProjectionErr))
	env.run(t, joining(2)...)
	restores := 0
	env.engineOf = func(e BoardPlanEngine) BoardPlanEngine {
		return &watchedBoards{BoardPlanEngine: e, restores: &restores}
	}

	loaded, state := env.load(t)

	require.Equal(t, 1, restores)
	require.Empty(t, loaded.Warnings)
	require.Equal(t, []string{"#0[1 2]"}, boardLists(state))
}

func TestBoardWriter_ARejectionRecordsWhatItRejectsAndWhy(t *testing.T) {
	ctx := context.Background()
	env := newCreatedBoards(t, bottomBoards())
	bad := env.saveBoardEvent(t, EventTypeBoardChanged, changedBoardPayload())

	res, err := env.writer(t).Reject(ctx, BoardRejectRequest{StructureID: strings.ToUpper(boardStructure), EventID: strings.ToUpper(bad.ID),
		Actor: testActor, Reason: "  " + testReason + " "})

	require.NoError(t, errors.Join(err, res.ProjectionErr))
	event := lastEvent(t, env.events, BoardStreamName(boardStructure))
	require.Equal(t, EventTypeBoardEventRejected, event.Type)
	var saved BoardEventRejectedPayload
	require.NoError(t, json.Unmarshal(event.Payload, &saved))
	require.Equal(t, BoardEventRejectedPayload{StructureID: boardStructure, RejectedEventID: bad.ID, RejectedVersion: 2,
		RejectedType: EventTypeBoardChanged, Reason: testReason}, saved)
	var meta treeEventMetadata
	require.NoError(t, json.Unmarshal(event.Metadata, &meta))
	require.Equal(t, testActor, meta.actor())
}

func TestBoardWriter_ARejectionThatWasNotProjectedIsResumed(t *testing.T) {
	env := newCreatedBoards(t, bottomBoards())
	bad := env.saveBoardEvent(t, EventTypeBoardChanged, changedBoardPayload())
	env.saveBoardEvent(t, EventTypeBoardEventRejected, BoardEventRejectedPayload{StructureID: boardStructure,
		RejectedEventID: bad.ID, RejectedVersion: bad.Version, RejectedType: bad.Type, Reason: testReason})

	_, err := askBoards(env.writer(t), joining(1)[0])
	require.ErrorContains(t, err, "Reject event "+bad.ID+" again to project it")
	resumed, err := rejectBoardEvent(t, env, bad.ID)

	require.NoError(t, errors.Join(err, resumed.ProjectionErr))
	require.Equal(t, RejectOutcomeResumed, resumed.Outcome)
	env.run(t, joining(1)...)
}

func TestBoardWriter_AnEventThatCanApplyIsNotRejected(t *testing.T) {
	env := newCreatedBoards(t, bottomBoards())
	stream := BoardStreamName(boardStructure)

	_, err := rejectBoardEvent(t, env, lastEvent(t, env.events, stream).ID)
	require.ErrorContains(t, err, `of type "board.created", which reject-event does not reject; nothing was appended`)
	env.run(t, joining(1)...)
	before := lastEvent(t, env.events, stream)
	_, err = rejectBoardEvent(t, env, before.ID)
	require.ErrorContains(t, err, "returned no error; nothing was appended")
	require.Equal(t, before, lastEvent(t, env.events, stream))
}

func TestBoardWriter_ASavedEventThatCanApplyIsProjectedNotRejected(t *testing.T) {
	env := newCreatedBoards(t, bottomBoards())
	store := env.store
	env.store = stoppingBoardStore{store}
	res, err := askBoards(env.writer(t), joining(1)[0])
	require.NoError(t, err)
	require.ErrorIs(t, res.ProjectionErr, errStopped)
	saved := lastEvent(t, env.events, BoardStreamName(boardStructure))

	_, err = rejectBoardEvent(t, env, saved.ID)
	require.ErrorIs(t, err, errStopped)
	require.ErrorContains(t, err, "is not one reject-event accepts as evidence")
	require.Equal(t, saved, lastEvent(t, env.events, saved.Stream))

	env.store = store
	_, err = rejectBoardEvent(t, env, saved.ID)
	require.ErrorContains(t, err, "returned no error; nothing was appended")
	require.Equal(t, saved, lastEvent(t, env.events, saved.Stream))
	loaded, state := env.load(t)
	require.Nil(t, loaded.CaughtUp)
	require.Equal(t, []string{"#0[1]"}, boardLists(state))
}

func TestBoardWriter_RejectRefusesABadRequest(t *testing.T) {
	good := BoardRejectRequest{StructureID: boardStructure, EventID: nextEventUUID(), Actor: testActor, Reason: testReason}
	for name, tc := range map[string]struct {
		edit func(*BoardRejectRequest)
		want RefusalCode
	}{
		"a malformed event ID": {func(r *BoardRejectRequest) { r.EventID = "event-1" }, RefusalInvalidRequest},
		"no actor":             {func(r *BoardRejectRequest) { r.Actor = Actor{} }, RefusalInvalidRequest},
		"an unknown plan":      {func(*BoardRejectRequest) {}, RefusalBoardPlanNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			r := good
			tc.edit(&r)
			_, err := unusedBoardWriter(t, platform.NewMemoryEventStore()).Reject(context.Background(), r)
			requireCode(t, err, tc.want)
		})
	}
}
