package networkengine

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recordingBoards records what it is asked to create and apply, and returns err for each apply.
type recordingBoards struct {
	BoardPlanEngine
	created string
	applied [][]BoardStep
	times   []int64
	held    *BoardPlanState
	err     error
}

func (e *recordingBoards) CreateChangeSetBoardPlan(_ context.Context, _ string, width, height uint8, firstBoardID string, createdAt int64) error {
	e.created = fmt.Sprintf("%dx%d %s at %d", width, height, firstBoardID, createdAt)
	return nil
}

func (e *recordingBoards) ApplyBoardChange(_ context.Context, _ string, steps []BoardStep, changedAt int64, _ string) error {
	e.applied, e.times = append(e.applied, steps), append(e.times, changedAt)
	return e.err
}

func (e *recordingBoards) GetBoardPlan(context.Context, string) (*BoardPlanState, error) {
	return e.held, nil
}

// slowBoardStore records what it is asked to store. A change uses all the time it is given.
type slowBoardStore struct {
	BoardStore
	limit    time.Duration
	changes  []storedBoardChange
	rejected int64
}

func (s *slowBoardStore) ProjectChange(ctx context.Context, _ string, c storedBoardChange) error {
	s.changes = append(s.changes, c)
	if deadline, ok := ctx.Deadline(); ok {
		s.limit = time.Until(deadline)
		<-ctx.Done()
	}
	return errStopped
}

func (s *slowBoardStore) ProjectRejection(_ context.Context, _ string, version int64) error {
	s.rejected = version
	return nil
}

func TestBoardKind_AProjectionHasADeadlineThatGrowsWithTheChange(t *testing.T) {
	join := storedJoin(2, 1, nil, 0).change
	dissolve := BoardChange{Steps: []BoardStep{{Kind: BoardStepDissolve, BoardID: numberedBoard(1), UserIDs: users(1, 2)}}}
	for name, tc := range map[string]struct {
		operation string
		change    BoardChange
		rows      int
	}{
		"a seat":     {BoardOperationJoin, join, 3},
		"a cycle":    {BoardOperationJoin, cyclingChange(), 17},
		"a dissolve": {BoardOperationDissolve, dissolve, 5},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				payload := changedBoardPayload()
				payload.Operation, payload.Steps, payload.Cycles, payload.Joined = tc.operation, tc.change.Steps, tc.change.Cycles, tc.change.Joined
				event := boardEvent(t, EventTypeBoardChanged, 2, payload, nil)
				store := &slowBoardStore{}
				ctx, cancel := context.WithCancel(context.Background())
				cancel()

				err := boardKind{store: store, engine: &recordingBoards{}}.project(ctx, savedBoardSettings(), event)

				limit := 5*time.Second + time.Duration(tc.rows)*100*time.Microsecond
				assert.Equal(t, limit, store.limit)
				assert.Equal(t, []storedBoardChange{{version: 2, eventID: event.ID, at: writeTime, operation: tc.operation, change: tc.change}}, store.changes)
				require.ErrorContains(t, err, fmt.Sprintf("the projection's %s deadline, for about %d rows, ended", limit, tc.rows))
				require.ErrorIs(t, err, context.DeadlineExceeded)
				require.ErrorIs(t, err, errStopped)
			})
		})
	}
}

func TestBoardKind_ProjectStoresNothingTheEngineRefused(t *testing.T) {
	store := &slowBoardStore{}
	refusal := &EngineError{Code: engineCodeChangeStepRefused}

	err := boardKind{store: store, engine: &recordingBoards{err: refusal}}.project(context.Background(), savedBoardSettings(),
		boardEvent(t, EventTypeBoardChanged, 2, changedBoardPayload(), nil))

	require.ErrorIs(t, err, refusal)
	require.Empty(t, store.changes)
}

func TestBoardKind_ProjectMarksAnEventItCannotRead(t *testing.T) {
	for _, event := range []platform.Event{
		boardEvent(t, EventTypeBoardCreated, 1, createdBoardPayload(), set("schema", 2)),
		boardEvent(t, EventTypeBoardChanged, 2, changedBoardPayload(), set("schema", 2)),
	} {
		err := boardKind{}.project(context.Background(), savedBoardSettings(), event)
		assert.ErrorIs(t, err, ErrUnprojectableEvent, event.Type)
	}
}

func TestBoardKind_ProjectStoresARejectionsVersion(t *testing.T) {
	store := &slowBoardStore{}

	err := boardKind{store: store}.project(context.Background(), savedBoardSettings(), boardEvent(t, EventTypeBoardEventRejected, 3,
		BoardEventRejectedPayload{StructureID: boardStructure, RejectedEventID: testTreeUUID(3), RejectedVersion: 2, RejectedType: EventTypeBoardChanged}, nil))

	require.NoError(t, err)
	require.Equal(t, int64(3), store.rejected)
}

func TestBoardKind_CreateSendsTheSettings(t *testing.T) {
	engine := &recordingBoards{}
	settings := savedBoardSettings()
	settings.Width, settings.Height = 3, 1

	require.NoError(t, boardKind{engine: engine}.create(context.Background(), boardStructure, settings))

	require.Equal(t, fmt.Sprintf("3x1 %s at %d", numberedBoard(0), writeTime.Unix()), engine.created)
}

func TestBoardKind_ComparesTheEnginesBoardsWithTheRows(t *testing.T) {
	state := func(next int64, people ...int) *BoardPlanState {
		return &BoardPlanState{Width: 2, Height: 1, NextBoardSeq: next, Boards: []BoardState{{BoardID: numberedBoard(0), UserIDs: users(people...)}}}
	}
	rows := func(s *BoardPlanState) *BoardPlanRows {
		return &BoardPlanRows{Settings: boardPlanSettings{Width: s.Width, Height: s.Height}, NextBoardSeq: s.NextBoardSeq, Boards: s.Boards}
	}
	twoBoards := state(1)
	twoBoards.Boards = append(twoBoards.Boards, BoardState{BoardID: numberedBoard(1), Seq: 1})
	for name, tc := range map[string]struct {
		held *BoardPlanState
		rows *BoardPlanRows
		want string
	}{
		"the same rows":             {state(1, 1, 2), rows(state(1, 1, 2)), ""},
		"another person":            {state(1, 1, 2), rows(state(1, 1, 3)), "the engine seats " + testUserUUID(2)},
		"no rows, one empty board":  {state(1), nil, ""},
		"no rows, a person":         {state(1, 1), nil, "the engine holds 1 boards with 1 people and next board number 1; the store holds no board plan"},
		"no rows, two boards":       {twoBoards, nil, "the engine holds 2 boards with 0 people"},
		"no rows, a board was made": {state(2), nil, "next board number 2"},
	} {
		k := boardKind{engine: &recordingBoards{held: tc.held}}
		restored, err := k.compareRestored(context.Background(), boardStructure, tc.rows)
		require.NoError(t, err, name)
		replayed, err := k.compareReplayed(context.Background(), boardStructure, replayResult{}, tc.rows)
		require.NoError(t, err, name)
		assert.Equal(t, restored, replayed, name)
		if tc.want == "" {
			assert.Empty(t, restored, name)
		} else {
			assert.Contains(t, restored, tc.want, name)
		}
	}
}

func TestBoardReplay_StopsAtAnEventItCannotApply(t *testing.T) {
	ctx := context.Background()
	unreadable := createdBoardPayload()
	unreadable.Schema = 2
	refusal := &EngineError{Code: engineCodeChangeStepRefused}
	for name, tc := range map[string]struct {
		created BoardPlanCreatedPayload
		want    string
	}{
		"a created event it cannot read": {unreadable, "has schema 2, not 1"},
		"a change the engine refuses":    {createdBoardPayload(), engineCodeChangeStepRefused},
	} {
		events := platform.NewMemoryEventStore()
		created, err := newTreeEvent(EventTypeBoardCreated, tc.created, nil)
		require.NoError(t, err)
		changed, err := newTreeEvent(EventTypeBoardChanged, changedBoardPayload(), nil)
		require.NoError(t, err)
		require.NoError(t, events.Append(ctx, BoardStreamName(boardStructure), 0, []platform.NewEvent{created, changed}))

		_, err = boardKind{events: events, engine: &recordingBoards{err: refusal}}.replay(ctx, boardStructure, savedBoardSettings(), 1, 2, nil)

		assert.ErrorContains(t, err, tc.want, name)
	}
}

func TestBoardReplay_AppliesOnlyTheSteps(t *testing.T) {
	ctx := context.Background()
	events := platform.NewMemoryEventStore()
	created, err := newTreeEvent(EventTypeBoardCreated, createdBoardPayload(), nil)
	require.NoError(t, err)
	changed, err := newTreeEvent(EventTypeBoardChanged, changedBoardPayload(), nil)
	require.NoError(t, err)
	require.NoError(t, events.Append(ctx, BoardStreamName(boardStructure), 0, []platform.NewEvent{created, changed}))
	engine := &recordingBoards{}

	got, err := boardKind{events: events, engine: engine}.replay(ctx, boardStructure, savedBoardSettings(), 1, 2, nil)

	require.NoError(t, err)
	assert.Equal(t, int64(2), got.reached)
	assert.Equal(t, [][]BoardStep{cyclingChange().Steps}, engine.applied)
	assert.Equal(t, []int64{writeTime.Unix()}, engine.times)
	assert.Empty(t, engine.created)
}

func TestBoardKind_ReportsTheProgressOfAReplay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		events := platform.NewMemoryEventStore()
		created, err := newTreeEvent(EventTypeBoardCreated, createdBoardPayload(), nil)
		require.NoError(t, err)
		require.NoError(t, events.Append(context.Background(), BoardStreamName(boardStructure), 0, []platform.NewEvent{created}))
		var got []string
		report := func(p ReplayProgress) { got = append(got, p.String()) }

		_, err = boardKind{events: slowReadEvents{events}}.replay(context.Background(), boardStructure, savedBoardSettings(), 1, 1, report)

		require.NoError(t, err)
		assert.Equal(t, []string{"replaying board " + boardStructure + ": reached version 0, target version 1"}, got)
	})
}

func TestBoardKind_CheckRowsRefusesRowsThatDisagree(t *testing.T) {
	good := func() *BoardPlanRows {
		s := savedBoardSettings()
		s.FirstBoardID = ""
		return &BoardPlanRows{Settings: s, NextBoardSeq: 2,
			Boards:  []BoardState{{BoardID: numberedBoard(1), Seq: 1, UserIDs: users(1, 2)}},
			Members: []BoardMember{{UserID: testUserUUID(1)}, {UserID: testUserUUID(2)}}}
	}
	require.NoError(t, boardKind{}.checkRows(boardStructure, savedBoardSettings(), nil))
	require.NoError(t, boardKind{}.checkRows(boardStructure, savedBoardSettings(), good()))

	for want, edit := range map[string]func(*BoardPlanRows){
		"the settings expected": func(r *BoardPlanRows) { r.Settings.Rules.MaxCascadeDepth = 3 },
		"no active member row":  func(r *BoardPlanRows) { r.Members = r.Members[:1] },
		"active seat for " + testUserUUID(1) + ", and no active member row": func(r *BoardPlanRows) { r.Members = nil },
		"no active seat for them": func(r *BoardPlanRows) { r.Boards[0].UserIDs = users(1) },
		"has active seats on 2 boards": func(r *BoardPlanRows) {
			r.Boards = append(r.Boards, BoardState{BoardID: numberedBoard(2), Seq: 2, UserIDs: users(1)})
		},
	} {
		rows := good()
		edit(rows)
		assert.ErrorContains(t, boardKind{}.checkRows(boardStructure, savedBoardSettings(), rows), want)
	}
}

func TestBoardDifference_CatchesEveryField(t *testing.T) {
	state := func() *BoardPlanState {
		return &BoardPlanState{Width: 2, Height: 1, NextBoardSeq: 4, Boards: []BoardState{
			{BoardID: numberedBoard(2), Seq: 2, ParentBoardID: ptr(numberedBoard(1)), CreatedAt: 10, LastActivityAt: 20, UserIDs: users(2, 1)}}}
	}
	require.Empty(t, boardDifference(state(), state()))

	for name, edit := range map[string]func(*BoardPlanState){
		"width":         func(s *BoardPlanState) { s.Width = 3 },
		"height":        func(s *BoardPlanState) { s.Height = 2 },
		"next number":   func(s *BoardPlanState) { s.NextBoardSeq = 5 },
		"board count":   func(s *BoardPlanState) { s.Boards = nil },
		"board ID":      func(s *BoardPlanState) { s.Boards[0].BoardID = numberedBoard(7) },
		"number":        func(s *BoardPlanState) { s.Boards[0].Seq = 3 },
		"parent":        func(s *BoardPlanState) { s.Boards[0].ParentBoardID = nil },
		"created time":  func(s *BoardPlanState) { s.Boards[0].CreatedAt = 11 },
		"activity time": func(s *BoardPlanState) { s.Boards[0].LastActivityAt = 21 },
		"people":        func(s *BoardPlanState) { s.Boards[0].UserIDs = users(2) },
		"seat order":    func(s *BoardPlanState) { s.Boards[0].UserIDs = users(1, 2) },
	} {
		stored := state()
		edit(stored)
		assert.NotEmpty(t, boardDifference(state(), stored), name)
	}
}

func TestBoardKind_CannotApply(t *testing.T) {
	last := platform.Event{ID: testTreeUUID(3), Type: EventTypeBoardChanged}
	failed := func(id string, err error) error { return &CatchUpFailedError{EventID: id, Err: err} }
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"the engine refused a step": {failed(last.ID, &EngineError{Code: engineCodeChangeStepRefused}), true},
		"the event cannot be read":  {failed(last.ID, unprojectable(errors.New("bad"))), true},
		"another event was refused": {failed(testTreeUUID(4), &EngineError{Code: engineCodeChangeStepRefused}), false},
		"another engine error":      {failed(last.ID, &EngineError{Code: engineCodeTreeUnusable}), false},
		"the store failed":          {failed(last.ID, errors.New("connection lost")), false},
		"the load failed before it": {errors.New("connection lost"), false},
	} {
		got, err := boardKind{}.cannotApply(context.Background(), boardStructure, savedBoardSettings(), last, tc.err)
		require.NoError(t, err)
		assert.Equal(t, tc.want, got, name)
	}
}

func TestBoardKind_ProjectRefusesARejectionOfACreatedEvent(t *testing.T) {
	rejection := boardEvent(t, EventTypeBoardEventRejected, 2, BoardEventRejectedPayload{StructureID: boardStructure,
		RejectedEventID: testTreeUUID(3), RejectedVersion: 1, RejectedType: EventTypeBoardCreated}, nil)

	err := boardKind{}.project(context.Background(), savedBoardSettings(), rejection)

	require.ErrorContains(t, err, `of type "board.created", which cannot be rejected; nothing was projected`)
}
