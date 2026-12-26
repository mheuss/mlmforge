package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/require"
)

func TestBoardWriter_SavesEachChange(t *testing.T) {
	noReturn := bottomBoards()
	noReturn.ReEntryEnabled = false
	for name, tc := range map[string]struct {
		rules  BoardSettings
		before []boardRequest
		ask    func(t *testing.T, env *boardEnv) boardRequest
		boards []string
		cycles int
	}{
		"a join": {bottomBoards(), joining(1), asks(boardRequest{op: boardJoin, people: users(2)}), []string{"#0[1 2]"}, 0},
		"a join that cycles": {bottomBoards(), joining(1, 2), asks(boardRequest{op: boardJoin, people: users(3)}),
			[]string{"#1[2 1]", "#2[3]"}, 1},
		"a join that cycles two boards": {sponsorBoards(), joining(1, 2, 3, 4), asks(boardRequest{op: boardJoin, people: users(5)}),
			[]string{"#3[4]", "#4[5]", "#5[1 2]", "#6[3]"}, 2},
		"a leave": {bottomBoards(), joining(1, 2), asks(boardRequest{op: boardLeave, people: users(1)}), []string{"#0[2]"}, 0},
		"a compression": {bottomBoards(), joining(1, 2, 3), asks(boardRequest{op: boardCompress, people: users(1, 3, 9)}),
			[]string{"#1[2]", "#2[]"}, 0},
		"a dissolve": {bottomBoards(), joining(1, 2, 3), func(t *testing.T, env *boardEnv) boardRequest {
			return boardRequest{op: boardDissolve, boardID: env.boardNumbered(t, 2)}
		}, []string{"#3[1 2]", "#4[3]"}, 1},
		"a finish": {noReturn, joining(1, 2), asks(boardRequest{op: boardJoin, people: users(3)}), []string{"#1[2]", "#2[3]"}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			env := newCreatedBoards(t, tc.rules)
			env.run(t, tc.before...)
			r, stream := tc.ask(t, env), BoardStreamName(boardStructure)
			before := len(streamEvents(t, env.events, stream))

			res := env.run(t, r)

			loaded, state := env.load(t)
			require.Equal(t, tc.boards, boardLists(state))
			require.Len(t, res.Cycles, tc.cycles)
			require.Len(t, streamEvents(t, env.events, stream), before+1)
			saved, err := readBoardPlanChanged(lastEvent(t, env.events, stream))
			require.NoError(t, err)
			require.Equal(t, slices.Concat([]BoardCycle{}, saved.Cycles), slices.Concat([]BoardCycle{}, res.Cycles))
			require.Nil(t, loaded.CaughtUp)
		})
	}
}

// asks returns a fixed request.
func asks(r boardRequest) func(*testing.T, *boardEnv) boardRequest {
	return func(*testing.T, *boardEnv) boardRequest { return r }
}

func TestBoardWriter_ADissolveSeatsItsPeopleInOneEvent(t *testing.T) {
	env := newCreatedBoards(t, bottomBoards())
	env.run(t, joining(1, 2, 3)...)
	board, stream := env.boardNumbered(t, 1), BoardStreamName(boardStructure)
	before := len(streamEvents(t, env.events, stream))

	env.run(t, boardRequest{op: boardDissolve, boardID: board})

	require.Len(t, streamEvents(t, env.events, stream), before+1)
	saved, err := readBoardPlanChanged(lastEvent(t, env.events, stream))
	require.NoError(t, err)
	require.Equal(t, BoardStepDissolve, saved.Steps[0].Kind)
	require.Equal(t, board, saved.Steps[0].BoardID)
	var seated []string
	for _, s := range saved.Steps {
		if s.Kind == BoardStepSeat {
			seated = append(seated, s.UserID)
		}
	}
	require.Subset(t, seated, users(1, 2), "the people on the dissolved board")
}

func TestBoardWriter_AJoinFromOutsideTheSponsorTreeSavesNothing(t *testing.T) {
	env := newCreatedBoards(t, bottomBoards())
	stream := BoardStreamName(boardStructure)
	before := streamEvents(t, env.events, stream)

	_, err := askBoards(env.writer(t), joining(77)[0])

	requireCode(t, err, RefusalPersonNotInSponsorTree)
	require.Equal(t, before, streamEvents(t, env.events, stream))
}

func TestBoardWriter_ALeaverCanFinishFirst(t *testing.T) {
	for name, tc := range map[string]struct {
		reEntry  bool
		leaver   int
		finished bool
		reasons  map[string]string
	}{
		"the leaver finishes":        {false, 1, true, map[string]string{testUserUUID(1): "finished"}},
		"somebody else finishes":     {false, 3, false, map[string]string{testUserUUID(1): "finished", testUserUUID(3): "removed"}},
		"the leaver cycles and goes": {true, 1, false, map[string]string{testUserUUID(1): "removed"}},
	} {
		t.Run(name, func(t *testing.T) {
			rules := bottomBoards()
			rules.ReEntryEnabled = tc.reEntry
			env := newCreatedBoards(t, rules)
			env.run(t, joining(1, 2)...)
			// This event leaves a board full.
			third, position := testUserUUID(3), uint32(2)
			env.saveBoardEvent(t, EventTypeBoardChanged, BoardPlanChangedPayload{Schema: boardSchema, StructureID: boardStructure, ChangedAt: writeTime,
				Operation: BoardOperationJoin, Cycles: []BoardCycle{}, Joined: &BoardJoined{UserID: third, SponsorID: ptr(testUserUUID(1))},
				Steps: []BoardStep{{Kind: BoardStepSeat, BoardID: env.boardNumbered(t, 0), UserID: third, Position: &position}}})
			env.load(t)

			res := env.run(t, boardRequest{op: boardLeave, people: users(tc.leaver)})

			require.NotEmpty(t, res.EventID)
			require.Len(t, res.Cycles, 1)
			require.Equal(t, tc.finished, res.LeaverFinished)
			require.Equal(t, tc.reasons, leaveReasons(t, env.store.(*PostgresBoardStore)))
		})
	}
}

func TestBoardWriter_AChangeRecordsWhatWasAskedAndWhen(t *testing.T) {
	ctx := context.Background()
	policy, err := resolveBoardPolicy(bottomBoards())
	require.NoError(t, err)
	for operation, tc := range map[string]struct {
		ask     func(w *BoardWriter, board string) (BoardWriteResult, error)
		request func(board string) BoardChangeRequest
	}{
		BoardOperationJoin: {func(w *BoardWriter, _ string) (BoardWriteResult, error) {
			return w.Join(ctx, BoardJoinRequest{StructureID: boardStructure, UserID: testUserUUID(4), Actor: testActor})
		}, func(string) BoardChangeRequest { return BoardChangeRequest{UserID: testUserUUID(4)} }},
		BoardOperationLeave: {func(w *BoardWriter, _ string) (BoardWriteResult, error) {
			return w.Leave(ctx, BoardLeaveRequest{StructureID: boardStructure, UserID: testUserUUID(3), Actor: testActor, Reason: testReason})
		}, func(string) BoardChangeRequest { return BoardChangeRequest{UserID: testUserUUID(3)} }},
		BoardOperationCompress: {func(w *BoardWriter, _ string) (BoardWriteResult, error) {
			return w.Compress(ctx, BoardCompressRequest{StructureID: boardStructure, UserIDs: users(3, 9), Actor: testActor, Reason: testReason})
		}, func(string) BoardChangeRequest { return BoardChangeRequest{UserIDs: users(3, 9)} }},
		BoardOperationDissolve: {func(w *BoardWriter, board string) (BoardWriteResult, error) {
			return w.Dissolve(ctx, BoardDissolveRequest{StructureID: boardStructure, BoardID: board, Actor: testActor, Reason: testReason})
		}, func(board string) BoardChangeRequest { return BoardChangeRequest{BoardID: board} }},
	} {
		t.Run(operation, func(t *testing.T) {
			env := newCreatedBoards(t, bottomBoards())
			env.run(t, joining(1, 2, 3)...)
			board := env.boardNumbered(t, 1)
			clock := writeTime
			env.locker = lockAfter{env.locker, func() { clock = writeTime.Add(time.Hour + 500*time.Millisecond) }}
			w := env.writer(t)
			w.now = func() time.Time { return clock }

			res, err := tc.ask(w, board)

			requireWritten(t, res.WriteResult, err)
			event := lastEvent(t, env.events, BoardStreamName(boardStructure))
			saved, err := readBoardPlanChanged(event)
			require.NoError(t, err)
			require.Equal(t, writeTime.Add(time.Hour), saved.ChangedAt)
			require.Equal(t, operation, saved.Operation)
			var asked struct {
				Policy  string
				Request BoardChangeRequest
				Cycles  []BoardCycle
			}
			require.NoError(t, json.Unmarshal(event.Payload, &asked))
			require.NotNil(t, asked.Cycles, "cycles in %s", event.Payload)
			require.Equal(t, policy.Name, asked.Policy)
			require.Equal(t, tc.request(board), asked.Request)
		})
	}
}

func TestBoardWriter_AChangeThatWasNotAppendedNamesNoCycles(t *testing.T) {
	env := newCreatedBoards(t, bottomBoards())
	env.run(t, joining(1, 2)...)
	env.eventStore = stoppingEvents{env.events}

	res, err := askBoards(env.writer(t), joining(3)[0])

	require.ErrorIs(t, err, errStopped)
	require.Empty(t, res.Cycles)
}

func TestBoardWriter_APlanThatDoesNotFitItsOperationIsNotSaved(t *testing.T) {
	env := newCreatedBoards(t, bottomBoards())

	_, err := env.writer(t).change(context.Background(), plannedBoardRequest{structureID: boardStructure, actor: testActor, reason: testReason,
		operation: BoardOperationJoin, plan: func(context.Context, boardPlanner, int64) (BoardChange, error) {
			return BoardChange{Steps: []BoardStep{{Kind: BoardStepDissolve, BoardID: numberedBoard(1)}}}, nil
		}})

	require.ErrorContains(t, err, "the planned change to board plan "+boardStructure)
	require.Len(t, streamEvents(t, env.events, BoardStreamName(boardStructure)), 1)
}

func TestBoardWriter_AChangeRefusesANilID(t *testing.T) {
	ctx := context.Background()
	w := unusedBoardWriter(t, platform.NewMemoryEventStore())
	for operation, tc := range map[string]struct {
		ask  func() (BoardWriteResult, error)
		want string
	}{
		BoardOperationJoin: {func() (BoardWriteResult, error) {
			return w.Join(ctx, BoardJoinRequest{StructureID: boardStructure, UserID: nilUserID, Actor: testActor})
		}, "user_id is the nil UUID"},
		BoardOperationLeave: {func() (BoardWriteResult, error) {
			return w.Leave(ctx, BoardLeaveRequest{StructureID: boardStructure, UserID: nilUserID, Actor: testActor, Reason: testReason})
		}, "user_id is the nil UUID"},
		BoardOperationCompress: {func() (BoardWriteResult, error) {
			return w.Compress(ctx, BoardCompressRequest{StructureID: boardStructure, UserIDs: []string{testUserUUID(1), nilUserID}, Actor: testActor, Reason: testReason})
		}, "user_ids entry 1 is the nil UUID"},
		BoardOperationDissolve: {func() (BoardWriteResult, error) {
			return w.Dissolve(ctx, BoardDissolveRequest{StructureID: boardStructure, BoardID: nilUserID, Actor: testActor, Reason: testReason})
		}, "board_id is the nil UUID"},
	} {
		t.Run(operation, func(t *testing.T) {
			_, err := tc.ask()
			requireCode(t, err, RefusalInvalidRequest)
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestBoardWriter_ACompressionThatChangesNothingSavesNothing(t *testing.T) {
	env := newCreatedBoards(t, bottomBoards())
	env.run(t, joining(1)...)

	res, err := askBoards(env.writer(t), boardRequest{op: boardCompress, people: users(9)})

	require.NoError(t, err)
	require.True(t, res.Unchanged)
	require.Empty(t, res.EventID)
	require.Len(t, streamEvents(t, env.events, BoardStreamName(boardStructure)), 2)
}

func TestBoardWriter_ACompressionOfPeopleWithNoSeatStillCyclesAFullBoard(t *testing.T) {
	env := newCreatedBoards(t, limitedBoards())
	fillABoardAtTheLimit(t, env)

	res := env.run(t, boardRequest{op: boardCompress, people: users(9)})

	require.Len(t, res.Cycles, 1)
}

func TestBoardWriter_ACompressionThatNamesNobodyIsRefused(t *testing.T) {
	env := newCreatedBoards(t, limitedBoards())
	fillABoardAtTheLimit(t, env)
	stream := BoardStreamName(boardStructure)
	before := lastEvent(t, env.events, stream)

	_, err := env.writer(t).Compress(context.Background(),
		BoardCompressRequest{StructureID: boardStructure, Actor: testActor, Reason: testReason})

	requireCode(t, err, RefusalInvalidRequest)
	require.ErrorContains(t, err, "user_ids is empty; nothing was appended")
	require.Equal(t, before, lastEvent(t, env.events, stream))
}

func TestBoardWriter_DissolvingTheLastBoardIsRefused(t *testing.T) {
	env := newCreatedBoards(t, bottomBoards())

	_, err := askBoards(env.writer(t), boardRequest{op: boardDissolve, boardID: env.boardNumbered(t, 0)})

	requireCode(t, err, RefusalLastBoard)
	require.ErrorContains(t, err, "; nothing was appended")
	require.Len(t, streamEvents(t, env.events, BoardStreamName(boardStructure)), 1)
	_, state := env.load(t)
	require.Equal(t, []string{"#0[]"}, boardLists(state))
}

func TestBoardWriter_AChangeThatNeedsAReasonRefusesABlankOne(t *testing.T) {
	ctx := context.Background()
	for name, ask := range map[string]func(w *BoardWriter) (BoardWriteResult, error){
		BoardOperationLeave: func(w *BoardWriter) (BoardWriteResult, error) {
			return w.Leave(ctx, BoardLeaveRequest{StructureID: boardStructure, UserID: testUserUUID(1), Actor: testActor, Reason: "  "})
		},
		BoardOperationCompress: func(w *BoardWriter) (BoardWriteResult, error) {
			return w.Compress(ctx, BoardCompressRequest{StructureID: boardStructure, UserIDs: users(1), Actor: testActor, Reason: "  "})
		},
		BoardOperationDissolve: func(w *BoardWriter) (BoardWriteResult, error) {
			return w.Dissolve(ctx, BoardDissolveRequest{StructureID: boardStructure, BoardID: numberedBoard(1), Actor: testActor, Reason: "  "})
		},
		BoardOperationCycleOne: func(w *BoardWriter) (BoardWriteResult, error) {
			return w.CycleOne(ctx, BoardCycleOneRequest{StructureID: boardStructure, Actor: testActor, Reason: "  "})
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ask(unusedBoardWriter(t, platform.NewMemoryEventStore()))

			requireCode(t, err, RefusalInvalidRequest)
			require.ErrorContains(t, err, name+" in board plan "+boardStructure+": the reason is empty after trimming whitespace; nothing was appended")
		})
	}
}

func TestBoardWriter_CycleOneNamesWhoRanIt(t *testing.T) {
	env := newCreatedBoards(t, limitedBoards())
	fillABoardAtTheLimit(t, env)

	res, err := env.writer(t).CycleOne(context.Background(),
		BoardCycleOneRequest{StructureID: boardStructure, Actor: testActor, Reason: testReason})

	requireWritten(t, res.WriteResult, err)
	require.Len(t, res.Cycles, 1)
	event := lastEvent(t, env.events, BoardStreamName(boardStructure))
	saved, err := readBoardPlanChanged(event)
	require.NoError(t, err)
	require.Equal(t, BoardOperationCycleOne, saved.Operation)
	require.Equal(t, writeTime, saved.ChangedAt)
	var asked struct{ Request json.RawMessage }
	require.NoError(t, json.Unmarshal(event.Payload, &asked))
	require.JSONEq(t, `{}`, string(asked.Request))
	var meta treeEventMetadata
	require.NoError(t, json.Unmarshal(event.Metadata, &meta))
	require.Equal(t, testActor, meta.actor())
	require.Equal(t, testReason, meta.Reason)
}

// limitedBoards stop a chain after one cycle.
func limitedBoards() BoardSettings {
	rules := sponsorBoards()
	rules.MaxCascadeDepth = 1
	return rules
}

// fillABoardAtTheLimit saves joins that leave board 1 full, because the cascade limit stopped its cycle.
func fillABoardAtTheLimit(t *testing.T, env *boardEnv) {
	t.Helper()
	env.run(t, joining(1, 2, 3, 4, 5)...)
	_, state := env.load(t)
	require.NotEmpty(t, fullBoardsIn(state), "full boards in %v", boardLists(state))
}

func TestBoardWriter_PersonIDsAreStoredInOneForm(t *testing.T) {
	upper := strings.ToUpper(letteredUser)
	env := newCreatedBoards(t, bottomBoards())
	env.run(t, joining(1)...)
	stream := BoardStreamName(boardStructure)
	for _, r := range []boardRequest{
		{op: boardJoin, people: []string{upper}}, {op: boardLeave, people: []string{upper}},
		{op: boardJoin, people: []string{upper}}, {op: boardCompress, people: []string{upper}},
	} {
		env.run(t, r)
		saved := string(lastEvent(t, env.events, stream).Payload)
		require.Contains(t, saved, letteredUser, r.op)
		require.NotContains(t, saved, upper, r.op)
	}
	_, err := askBoards(env.writer(t), boardRequest{op: boardJoin, people: []string{"nope"}})
	requireCode(t, err, RefusalInvalidRequest)
	require.ErrorContains(t, err, `user_id "nope" is not a UUID`)
}

func TestBoardWriter_AMissingSponsorIsAWarning(t *testing.T) {
	ctx := context.Background()
	want := "person " + testUserUUID(3) + " has sponsor " + absentSponsor + ", who has no row in sponsor tree " + writerTree + "; their sponsor line is empty"
	newEnv := func(t *testing.T) *boardEnv {
		env := newCreatedBoards(t, sponsorBoards())
		env.run(t, joining(1, 2, 3, 4)...)
		_, err := env.pool.Exec(ctx, `UPDATE board_members SET sponsor_id = $1 WHERE user_id = $2`, absentSponsor, testUserUUID(3))
		require.NoError(t, err)
		return env
	}
	t.Run("on a saved change", func(t *testing.T) {
		res, err := askBoards(newEnv(t).writer(t), joining(5)[0])

		require.NoError(t, errors.Join(err, res.ProjectionErr))
		require.Equal(t, []string{want}, res.Warnings)
	})
	t.Run("on a change that was not appended", func(t *testing.T) {
		env := newEnv(t)
		env.eventStore = stoppingEvents{env.events}

		res, err := askBoards(env.writer(t), joining(5)[0])

		require.ErrorIs(t, err, errStopped)
		require.Equal(t, []string{want}, res.Warnings)
	})
	t.Run("after a warning from the load", func(t *testing.T) {
		env := newEnv(t)
		env.takeSnapshot(t)
		snap, _, err := env.snapshots.Get(ctx, boardStructure)
		require.NoError(t, err)
		snap.Format += 100
		env.snapshots = NewMemorySnapshotStore()
		requireStored(t, ctx, env.snapshots, snap)

		res, err := askBoards(env.writer(t), joining(5)[0])

		require.NoError(t, errors.Join(err, res.ProjectionErr))
		require.Len(t, res.Warnings, 2)
		require.Contains(t, res.Warnings[0], "could not be used")
		require.Equal(t, want, res.Warnings[1])
	})
}

func TestBoardWriter_AChangeNeedsOnePoolConnection(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	env := newCreatedBoards(t, sponsorBoards())
	env.run(t, joining(1, 2, 3, 4)...)
	settings, err := pgxpool.ParseConfig(env.dsn)
	require.NoError(t, err)
	settings.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(ctx, settings)
	require.NoError(t, err)
	defer pool.Close()
	w := NewBoardWriter(platform.NewPostgresEventStore(pool), NewPostgresBoardStore(pool), NewPostgresSnapshotStore(pool),
		env.engine(t), NewPostgresTreeLocker(env.dsn))

	res, err := w.Join(ctx, BoardJoinRequest{StructureID: boardStructure, UserID: testUserUUID(5), Actor: testActor})

	requireWritten(t, res.WriteResult, err)
	require.Len(t, res.Cycles, 2, "cycles in the join's result")
}

// countingBoards counts the calls that read and check boards.
type countingBoards struct {
	BoardPlanEngine
	reads, checks int
	checkedAt     int64
}

func (c *countingBoards) GetBoardPlan(ctx context.Context, structure string) (*BoardPlanState, error) {
	c.reads++
	return c.BoardPlanEngine.GetBoardPlan(ctx, structure)
}

func (c *countingBoards) CheckBoardChange(ctx context.Context, structure string, steps []BoardStep, at int64) error {
	c.checks++
	c.checkedAt = at
	return c.BoardPlanEngine.CheckBoardChange(ctx, structure, steps, at)
}

func TestBoardWriter_AChangeMakesOnePlanningReadAndOneCheck(t *testing.T) {
	env := newCreatedBoards(t, sponsorBoards())
	env.run(t, joining(1, 2, 3, 4)...)
	for _, r := range []boardRequest{joining(5)[0], {op: boardLeave, people: users(5)}, {op: boardCompress, people: users(4, 3)}} {
		var counted *countingBoards
		env.engineOf = func(e BoardPlanEngine) BoardPlanEngine {
			counted = &countingBoards{BoardPlanEngine: e}
			return counted
		}
		env.run(t, r)
		require.Equal(t, 2, counted.reads, "board plan reads during %s", r)
		require.Equal(t, 1, counted.checks, r)
		saved, err := readBoardPlanChanged(lastEvent(t, env.events, BoardStreamName(boardStructure)))
		require.NoError(t, err)
		require.Equal(t, saved.ChangedAt.Unix(), counted.checkedAt, r)
	}
}

// sizedEvents records the size of the last payload appended.
type sizedEvents struct {
	platform.EventStore
	size *int
}

func (s sizedEvents) Append(ctx context.Context, stream string, expected int64, events []platform.NewEvent) error {
	*s.size = len(events[len(events)-1].Payload)
	return s.EventStore.Append(ctx, stream, expected, events)
}

func TestBoardWriter_RefusesAPayloadThatIsTooLarge(t *testing.T) {
	env := newCreatedBoards(t, bottomBoards())
	size := 0
	env.eventStore = sizedEvents{env.events, &size}
	env.run(t, joining(1, 2)...)
	whole := size
	env.run(t, boardRequest{op: boardLeave, people: users(2)})
	stream := BoardStreamName(boardStructure)
	before := streamEvents(t, env.events, stream)

	w := env.writer(t)
	w.maxPayloadBytes = whole - 1
	_, err := askBoards(w, joining(2)[0])

	requireCode(t, err, RefusalChangeTooLarge)
	require.ErrorContains(t, err, fmt.Sprintf("the event takes %d bytes, over the limit of %d; nothing was appended", whole, whole-1))
	require.Equal(t, before, streamEvents(t, env.events, stream))
	w = env.writer(t)
	w.maxPayloadBytes = whole
	res, err := askBoards(w, joining(2)[0])
	requireWritten(t, res.WriteResult, err)
}

func TestBoardWriter_CycleOneClearsAStructureWhoseJoinsAreTooLarge(t *testing.T) {
	env := newCreatedBoards(t, limitedBoards())
	fillABoardAtTheLimit(t, env)
	w := env.writer(t)
	_, err := w.Load(context.Background(), boardStructure)
	require.NoError(t, err)
	policy, err := resolveBoardPolicy(limitedBoards())
	require.NoError(t, err)
	one, err := newBoardPlanner(w.engine, boardStructure, policy,
		func() SponsorLines { return env.store.SponsorLines(boardStructure, writerTree) }).PlanCycleOne(context.Background(), writeTime.Unix())
	require.NoError(t, err)
	limit := changeBytes(t, one)
	ask := func(r boardRequest) (BoardWriteResult, error) {
		w := env.writer(t)
		w.maxChangeBytes = limit
		return askBoards(w, r)
	}

	_, err = ask(joining(6)[0])
	requireCode(t, err, RefusalChangeTooLarge)
	res, err := ask(boardRequest{op: boardCycleOne})
	requireWritten(t, res.WriteResult, err)
	_, err = ask(boardRequest{op: boardCycleOne})
	requireCode(t, err, RefusalNoFullBoard)
	res, err = ask(joining(6)[0])
	requireWritten(t, res.WriteResult, err)
}

// changeBytes is how much JSON a change's steps and cycles take.
func changeBytes(t *testing.T, c BoardChange) int {
	t.Helper()
	total := 0
	for _, s := range c.Steps {
		raw, err := json.Marshal(s)
		require.NoError(t, err)
		total += len(raw)
	}
	for _, cycle := range c.Cycles {
		raw, err := json.Marshal(cycle)
		require.NoError(t, err)
		total += len(raw)
	}
	return total
}

func TestBoardWriter_AChangedPlanLeavesAnExistingStructureAlone(t *testing.T) {
	env := newCreatedBoards(t, bottomBoards())
	changed := bottomBoards()
	changed.ReEntryEnabled = false

	_, err := env.writer(t).Create(context.Background(), createBoards(t, changed, boardShape{2, 1}))
	requireCode(t, err, RefusalBoardPlanAlreadyExists)

	res := env.run(t, joining(1, 2, 3)...)
	require.Equal(t, CycledMemberReentered, res.Cycles[0].Outcome)
}
