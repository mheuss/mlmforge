package networkengine

import (
	"encoding/json"
	"testing"

	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBoardStep_ReadsBackWhatItWrote(t *testing.T) {
	steps := []BoardStep{
		{Kind: BoardStepSeat, BoardID: numberedBoard(1), UserID: testUserUUID(1), Position: ptrTo(uint32(0))},
		{Kind: BoardStepUnseat, BoardID: numberedBoard(1), UserID: testUserUUID(1)},
		{Kind: BoardStepSplit, BoardID: numberedBoard(1), CycledUserID: testUserUUID(1),
			NewBoards: []NewBoard{{BoardID: numberedBoard(2), Seq: 2, UserIDs: []string{testUserUUID(2)}}}},
		{Kind: BoardStepDissolve, BoardID: numberedBoard(1), UserIDs: []string{testUserUUID(1)}},
	}
	raw, err := json.Marshal(steps)
	require.NoError(t, err)

	var got []BoardStep
	require.NoError(t, json.Unmarshal(raw, &got))

	require.Equal(t, steps, got)
}

func TestBoardStep_RefusesABadStep(t *testing.T) {
	for name, tc := range map[string]struct{ step, want string }{
		"no kind":                 {`{}`, `board step kind "" is unknown`},
		"a kind that is a number": {`{"kind":7}`, `board step "kind": json: cannot unmarshal number`},
		"a negative seq":          {`{"kind":"split","board_id":"b","cycled_user_id":"u","new_boards":[{"board_id":"n","seq":-1,"user_ids":[]}]}`, `new board has seq -1`},
		"an unknown kind":         {`{"kind":"swap"}`, `board step kind "swap" is unknown`},
		"a missing key":           {`{"kind":"unseat","board_id":"b"}`, `board step "unseat" has no value for "user_id"`},
		"a null":                  {`{"kind":"seat","board_id":"b","user_id":"u","position":null}`, `board step "seat" has no value for "position"`},
		"an extra key":            {`{"kind":"unseat","board_id":"b","user_id":"u","position":1}`, `board step "unseat" does not take "position"`},
		"a null in a list":        {`{"kind":"dissolve","board_id":"b","user_ids":[null]}`, `board step "dissolve" "user_ids" entry 0 is null`},
		"a null new board":        {`{"kind":"split","board_id":"b","cycled_user_id":"u","new_boards":[null]}`, `board step "split" "new_boards" entry 0 is null`},
		"a new board's key":       {`{"kind":"split","board_id":"b","cycled_user_id":"u","new_boards":[{"board_id":"n","seq":2}]}`, `new board has no value for "user_ids"`},
		"the second new board":    {`{"kind":"split","board_id":"b","cycled_user_id":"u","new_boards":[{"board_id":"n","seq":2,"user_ids":[]},{"board_id":"n"}]}`, `board step "split" "new_boards" entry 1: new board has no value for "seq"`},
		"a new board's extra":     {`{"kind":"split","board_id":"b","cycled_user_id":"u","new_boards":[{"board_id":"n","seq":2,"user_ids":[],"x":1}]}`, `new board does not take "x"`},
		"a new board's person":    {`{"kind":"split","board_id":"b","cycled_user_id":"u","new_boards":[{"board_id":"n","seq":2,"user_ids":[null]}]}`, `new board "user_ids" entry 0 is null`},
	} {
		t.Run(name, func(t *testing.T) {
			var step BoardStep
			assert.ErrorContains(t, json.Unmarshal([]byte(tc.step), &step), tc.want)
			assert.Empty(t, step)
		})
	}
}

func TestBoardChangeLimit_IsTheEventStores(t *testing.T) {
	require.Equal(t, platform.MaxJSONFieldBytes, maxBoardChangeBytes)
	w := NewBoardWriter(nil, nil, NewMemorySnapshotStore(), nil, nil)
	require.Equal(t, maxBoardChangeBytes, w.maxChangeBytes)
	require.Equal(t, platform.MaxJSONFieldBytes, w.maxPayloadBytes)
}
