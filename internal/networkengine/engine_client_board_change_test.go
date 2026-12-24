package networkengine

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testBoard1 = "00000000-0000-0000-0000-000000000101"
	testBoard2 = "00000000-0000-0000-0000-000000000102"
	testBoard3 = "00000000-0000-0000-0000-000000000103"
)

func seatStep(board string, user int, position uint32) BoardStep {
	return BoardStep{Kind: BoardStepSeat, BoardID: board, UserID: testUserUUID(user), Position: &position}
}

// splitBoard1 replaces board 1 with board 2, holding person 2, and board 3, holding person 3.
func splitBoard1() BoardStep {
	return BoardStep{Kind: BoardStepSplit, BoardID: testBoard1, CycledUserID: testUserUUID(1), NewBoards: []NewBoard{
		{BoardID: testBoard2, Seq: 1, UserIDs: []string{testUserUUID(2)}},
		{BoardID: testBoard3, Seq: 2, UserIDs: []string{testUserUUID(3)}},
	}}
}

func TestEngineClient_CreateChangeSetBoardPlan_SendsNoSettings(t *testing.T) {
	mock := &mockTransport{response: json.RawMessage(`{"created":true}`)}
	client := newEngineClientWithTransport(mock)

	require.NoError(t, client.CreateChangeSetBoardPlan(context.Background(), "b", 2, 1, testBoard1, 0))

	assert.Equal(t, "create_board_plan", mock.lastOp)
	assert.JSONEq(t, `{"structure":"b","width":2,"height":1,"first_board_id":"`+testBoard1+`","timestamp":0}`, string(mock.lastParams))
}

func TestBoardStep_SendsTheFieldsItsKindHas(t *testing.T) {
	for _, tc := range []struct {
		step BoardStep
		want string
	}{
		{seatStep(testBoard1, 1, 0),
			`{"kind":"seat","board_id":"` + testBoard1 + `","user_id":"` + testUserUUID(1) + `","position":0}`},
		{BoardStep{Kind: BoardStepUnseat, BoardID: testBoard1, UserID: testUserUUID(1)},
			`{"kind":"unseat","board_id":"` + testBoard1 + `","user_id":"` + testUserUUID(1) + `"}`},
		{BoardStep{Kind: BoardStepSplit, BoardID: testBoard1, CycledUserID: testUserUUID(1), NewBoards: []NewBoard{{BoardID: testBoard2, Seq: 0, UserIDs: []string{}}}},
			`{"kind":"split","board_id":"` + testBoard1 + `","cycled_user_id":"` + testUserUUID(1) + `","new_boards":[{"board_id":"` + testBoard2 + `","seq":0,"user_ids":[]}]}`},
		{BoardStep{Kind: BoardStepSplit, BoardID: testBoard1, CycledUserID: testUserUUID(1), NewBoards: []NewBoard{}},
			`{"kind":"split","board_id":"` + testBoard1 + `","cycled_user_id":"` + testUserUUID(1) + `","new_boards":[]}`},
		{BoardStep{Kind: BoardStepDissolve, BoardID: testBoard1, UserIDs: []string{}},
			`{"kind":"dissolve","board_id":"` + testBoard1 + `","user_ids":[]}`},
		{BoardStep{Kind: BoardStepSplit, BoardID: testBoard1, CycledUserID: testUserUUID(1), NewBoards: []NewBoard{{BoardID: testBoard2, Seq: 1}}},
			`{"kind":"split","board_id":"` + testBoard1 + `","cycled_user_id":"` + testUserUUID(1) + `","new_boards":[{"board_id":"` + testBoard2 + `","seq":1,"user_ids":[]}]}`},
		{BoardStep{Kind: BoardStepSplit, BoardID: testBoard1, CycledUserID: testUserUUID(1)},
			`{"kind":"split","board_id":"` + testBoard1 + `","cycled_user_id":"` + testUserUUID(1) + `","new_boards":[]}`},
		{BoardStep{Kind: BoardStepDissolve, BoardID: testBoard1},
			`{"kind":"dissolve","board_id":"` + testBoard1 + `","user_ids":[]}`},
	} {
		t.Run(tc.step.Kind, func(t *testing.T) {
			got, err := json.Marshal(tc.step)
			require.NoError(t, err)
			assert.JSONEq(t, tc.want, string(got))

			var read BoardStep
			require.NoError(t, json.Unmarshal(got, &read))
			again, err := json.Marshal(read)
			require.NoError(t, err)
			assert.JSONEq(t, tc.want, string(again))
		})
	}
}

func TestBoardStep_LeavesOutTheFieldsOfOtherKinds(t *testing.T) {
	position := uint32(2)
	every := BoardStep{BoardID: testBoard1, UserID: testUserUUID(1), Position: &position, CycledUserID: testUserUUID(2),
		NewBoards: []NewBoard{{BoardID: testBoard2, UserIDs: []string{testUserUUID(3)}}}, UserIDs: []string{testUserUUID(4)}}
	for kind, want := range map[string][]string{
		BoardStepSeat:     {"kind", "board_id", "user_id", "position"},
		BoardStepUnseat:   {"kind", "board_id", "user_id"},
		BoardStepSplit:    {"kind", "board_id", "cycled_user_id", "new_boards"},
		BoardStepDissolve: {"kind", "board_id", "user_ids"},
	} {
		t.Run(kind, func(t *testing.T) {
			step := every
			step.Kind = kind
			raw, err := json.Marshal(step)
			require.NoError(t, err)
			var sent map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(raw, &sent))
			assert.ElementsMatch(t, want, slices.Collect(maps.Keys(sent)))
		})
	}
}

func TestEngineClient_BoardChangeCalls_SendNothingForABadStep(t *testing.T) {
	good := BoardStep{Kind: BoardStepUnseat, BoardID: testBoard1, UserID: testUserUUID(1)}
	for _, tc := range []struct {
		bad  BoardStep
		want string
	}{
		{BoardStep{Kind: "teleport", BoardID: testBoard1}, `board step kind "teleport" is unknown`},
		{BoardStep{Kind: BoardStepSeat, BoardID: testBoard1, UserID: testUserUUID(1)}, `board step "seat" has no value for "position"`},
	} {
		t.Run(tc.bad.Kind, func(t *testing.T) {
			mock := &mockTransport{response: json.RawMessage(`{"checked":true,"applied":true}`)}
			client := newEngineClientWithTransport(mock)
			steps := []BoardStep{good, tc.bad}
			require.ErrorContains(t, client.CheckBoardChange(context.Background(), "b", steps, 7), tc.want)
			require.ErrorContains(t, client.ApplyBoardChange(context.Background(), "b", steps, 7, "e-1"), tc.want)
			assert.Empty(t, mock.lastOp)
		})
	}
}

func TestEngineClient_BoardChangeCalls_SendTheChangeTimeAndEvent(t *testing.T) {
	mock := &mockTransport{response: json.RawMessage(`{"checked":true}`)}
	client := newEngineClientWithTransport(mock)
	steps := []BoardStep{{Kind: BoardStepDissolve, BoardID: testBoard1, UserIDs: []string{}}}
	sent := `[{"kind":"dissolve","board_id":"` + testBoard1 + `","user_ids":[]}]`

	require.NoError(t, client.CheckBoardChange(context.Background(), "b", steps, 7))
	assert.Equal(t, "check_board_change", mock.lastOp)
	assert.JSONEq(t, `{"structure":"b","steps":`+sent+`,"changed_at":7}`, string(mock.lastParams))
	require.NoError(t, client.CheckBoardChange(context.Background(), "b", nil, 0))
	assert.JSONEq(t, `{"structure":"b","steps":[],"changed_at":0}`, string(mock.lastParams))
	require.ErrorContains(t, client.ApplyBoardChange(context.Background(), "b", steps, 7, "e-1"), `response "applied" is not true`)

	mock.response = json.RawMessage(`{"applied":true}`)
	require.NoError(t, client.ApplyBoardChange(context.Background(), "b", steps, 7, "e-1"))
	assert.Equal(t, "apply_board_change", mock.lastOp)
	assert.JSONEq(t, `{"structure":"b","steps":`+sent+`,"changed_at":7,"event_id":"e-1"}`, string(mock.lastParams))

	require.NoError(t, client.ApplyBoardChange(context.Background(), "b", nil, 0, "e-1"))
	assert.JSONEq(t, `{"structure":"b","steps":[],"changed_at":0,"event_id":"e-1"}`, string(mock.lastParams))
}

func TestEngineClient_GetBoardPlan_RefusesAnIncompleteAnswer(t *testing.T) {
	const board = `{"board_id":"x","seq":0,"parent_board_id":null,"created_at":0,"last_activity_at":0,"user_ids":[]}`
	plan := func(boards string) string {
		return `{"width":2,"height":1,"next_board_seq":1,"boards":[` + boards + `]}`
	}
	for _, tc := range []struct{ response, want string }{
		{`null`, `response has no value for "width"`},
		{`{"height":1,"next_board_seq":1,"boards":[]}`, `response has no value for "width"`},
		{`{"width":2,"next_board_seq":1,"boards":[]}`, `response has no value for "height"`},
		{`{"width":2,"height":1,"boards":[]}`, `response has no value for "next_board_seq"`},
		{`{"width":2,"height":1,"next_board_seq":1,"boards":null}`, `response has no value for "boards"`},
		{plan(board + `,{}`), `boards entry 1 has no value for "board_id"`},
		{plan(`{"board_id":""}`), `boards entry 0 has no value for "board_id"`},
		{plan(`{"board_id":"x"}`), `boards entry 0 has no value for "seq"`},
		{plan(`{"board_id":"x","seq":0,"created_at":0,"last_activity_at":0,"user_ids":[]}`), `boards entry 0 has no value for "parent_board_id"`},
		{plan(`{"board_id":"x","seq":0,"parent_board_id":""}`), `boards entry 0 has no value for "parent_board_id"`},
		{plan(`{"board_id":"x","seq":0,"parent_board_id":null}`), `boards entry 0 has no value for "created_at"`},
		{plan(`{"board_id":"x","seq":0,"parent_board_id":null,"created_at":0}`), `boards entry 0 has no value for "last_activity_at"`},
		{plan(`{"board_id":"x","seq":0,"parent_board_id":null,"created_at":0,"last_activity_at":0}`), `boards entry 0 has no value for "user_ids"`},
		{plan(`{"board_id":"x","seq":0,"parent_board_id":null,"created_at":0,"last_activity_at":0,"user_ids":["u",null]}`), `boards entry 0 user_ids entry 1 is empty or null`},
	} {
		t.Run(tc.response, func(t *testing.T) {
			client := newEngineClientWithTransport(&mockTransport{response: json.RawMessage(tc.response)})
			got, err := client.GetBoardPlan(context.Background(), "b")
			assert.Nil(t, got)
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestBoardChange_OverARealWorker(t *testing.T) {
	ctx := context.Background()
	client := startWorker(t)
	require.NoError(t, client.CreateChangeSetBoardPlan(ctx, "b", 2, 1, testBoard1, 10))
	require.NoError(t, client.ApplyBoardChange(ctx, "b", []BoardStep{
		seatStep(testBoard1, 1, 0), seatStep(testBoard1, 2, 1), seatStep(testBoard1, 3, 2),
	}, 11, "e-1"))
	full, err := client.GetBoardPlan(ctx, "b")
	require.NoError(t, err)
	assert.Equal(t, &BoardPlanState{Width: 2, Height: 1, NextBoardSeq: 1, Boards: []BoardState{
		{BoardID: testBoard1, CreatedAt: 10, LastActivityAt: 11, UserIDs: []string{testUserUUID(1), testUserUUID(2), testUserUUID(3)}},
	}}, full)

	cycle := []BoardStep{splitBoard1(), seatStep(testBoard2, 1, 1), seatStep(testBoard3, 1, 1)}
	require.NoError(t, client.CheckBoardChange(ctx, "b", cycle, 20))
	unchanged, err := client.GetBoardPlan(ctx, "b")
	require.NoError(t, err)
	assert.Equal(t, full, unchanged)

	require.NoError(t, client.ApplyBoardChange(ctx, "b", cycle, 20, "e-2"))
	parent := testBoard1
	want := &BoardPlanState{Width: 2, Height: 1, NextBoardSeq: 3, Boards: []BoardState{
		{BoardID: testBoard2, Seq: 1, ParentBoardID: &parent, CreatedAt: 20, LastActivityAt: 20, UserIDs: []string{testUserUUID(2), testUserUUID(1)}},
		{BoardID: testBoard3, Seq: 2, ParentBoardID: &parent, CreatedAt: 20, LastActivityAt: 20, UserIDs: []string{testUserUUID(3), testUserUUID(1)}},
	}}
	got, err := client.GetBoardPlan(ctx, "b")
	require.NoError(t, err)
	assert.Equal(t, want, got)

	err = client.ApplyBoardChange(ctx, "b", []BoardStep{
		{Kind: BoardStepUnseat, BoardID: testBoard2, UserID: testUserUUID(2)},
		{Kind: BoardStepDissolve, BoardID: testBoard3, UserIDs: []string{}},
	}, 21, "e-3")
	var refused *EngineError
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, engineCodeChangeStepRefused, refused.Code)
	assert.Contains(t, refused.Message, "step 1 (dissolve) refused: USER_IDS_MISMATCH: ")

	snap, err := client.TakeSnapshot(ctx, "b")
	require.NoError(t, err)
	require.NoError(t, client.RestoreSnapshot(ctx, "b2", snap.Format, snap.TreeType, snap.Data))
	restored, err := client.GetBoardPlan(ctx, "b2")
	require.NoError(t, err)
	assert.Equal(t, want, restored)
}
