package networkengine

import (
	"context"
	"errors"
	"testing"

	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recordingBoards records the steps applied to it, and returns err for each apply.
type recordingBoards struct {
	BoardPlanEngine
	applied [][]BoardStep
	err     error
}

func (e *recordingBoards) ApplyBoardChange(_ context.Context, _ string, steps []BoardStep, _ int64, _ string) error {
	e.applied = append(e.applied, steps)
	return e.err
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

	got, err := boardKind{events: events, engine: engine}.replay(ctx, boardStructure, savedBoardSettings(), 1, 2)

	require.NoError(t, err)
	assert.Equal(t, int64(2), got.reached)
	assert.Equal(t, [][]BoardStep{cyclingChange().Steps}, engine.applied)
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
		"the settings expected":   func(r *BoardPlanRows) { r.Settings.Rules.MaxCascadeDepth = 3 },
		"no active member row":    func(r *BoardPlanRows) { r.Members = r.Members[:1] },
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
