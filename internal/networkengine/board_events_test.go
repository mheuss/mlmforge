package networkengine

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// cyclingChange is a join that fills board 0, whose top person returns to board 1.
func cyclingChange() BoardChange {
	seat := func(board, person int, at uint32) BoardStep {
		return BoardStep{Kind: BoardStepSeat, BoardID: numberedBoard(board), UserID: testUserUUID(person), Position: &at}
	}
	return BoardChange{
		Steps: []BoardStep{
			seat(0, 3, 2),
			{Kind: BoardStepSplit, BoardID: numberedBoard(0), CycledUserID: testUserUUID(1), NewBoards: []NewBoard{
				{BoardID: numberedBoard(1), Seq: 1, UserIDs: users(2)}, {BoardID: numberedBoard(2), Seq: 2, UserIDs: users(3)}}},
			seat(1, 1, 1),
		},
		Cycles: []BoardCycle{{BoardID: numberedBoard(0), UserID: testUserUUID(1), Outcome: CycledMemberReentered, ReEntryBoardID: ptr(numberedBoard(1))}},
		Joined: &BoardJoined{UserID: testUserUUID(3), SponsorID: ptr(testUserUUID(1))},
	}
}

func TestCheckBoardChangeRecord(t *testing.T) {
	require.NoError(t, checkBoardChangeRecord(BoardOperationJoin, cyclingChange()))

	for name, tc := range map[string]struct {
		edit func(c *BoardChange)
		want string
	}{
		"a split with no entry":       {func(c *BoardChange) { c.Cycles = nil }, "the steps split 1 boards; cycles has 0 entries"},
		"an entry with no split":      {func(c *BoardChange) { c.Cycles = append(c.Cycles, c.Cycles[0]) }, "the steps split 1 boards; cycles has 2 entries"},
		"another board":               {func(c *BoardChange) { c.Cycles[0].BoardID = numberedBoard(9) }, "cycles entry 0 names board"},
		"another person":              {func(c *BoardChange) { c.Cycles[0].UserID = testUserUUID(2) }, "cycles entry 0 names board"},
		"an unknown outcome":          {func(c *BoardChange) { c.Cycles[0].Outcome = "left" }, `cycles entry 0 has outcome "left"`},
		"a return to another board":   {func(c *BoardChange) { c.Cycles[0].ReEntryBoardID = ptr(numberedBoard(2)) }, "cycles entry 0 says"},
		"a return to no board":        {func(c *BoardChange) { c.Cycles[0].ReEntryBoardID = nil }, "cycles entry 0 says"},
		"a finish that is seated":     {func(c *BoardChange) { c.Cycles[0].Outcome, c.Cycles[0].ReEntryBoardID = CycledMemberFinished, nil }, "cycles entry 0 says"},
		"a finish that names a board": {func(c *BoardChange) { c.Steps, c.Cycles[0].Outcome = c.Steps[:2], CycledMemberFinished }, "cycles entry 0 says"},
		"another person seated next":  {func(c *BoardChange) { c.Steps[2].UserID = testUserUUID(4) }, "no step right after the split seats them"},
		"no step after the split":     {func(c *BoardChange) { c.Steps, c.Cycles[0].ReEntryBoardID = c.Steps[:2], ptr("") }, "no step right after the split seats them"},
		"an unseat in a join": {func(c *BoardChange) {
			c.Steps = append(c.Steps, BoardStep{Kind: BoardStepUnseat, BoardID: numberedBoard(2), UserID: testUserUUID(3)})
		}, `step 3 (unseat) is not one that operation "join" makes`},
		"a join with no joiner": {func(c *BoardChange) { c.Joined = nil }, `operation "join"; joined is set: false`},
		"a joiner with no seat": {func(c *BoardChange) { c.Joined.UserID = testUserUUID(8) }, "has no seat step"},
	} {
		t.Run(name, func(t *testing.T) {
			change := cyclingChange()
			tc.edit(&change)
			assert.ErrorContains(t, checkBoardChangeRecord(BoardOperationJoin, change), tc.want)
		})
	}
	assert.ErrorContains(t, checkBoardChangeRecord(BoardOperationLeave, cyclingChange()), `operation "leave"; joined is set: true`)
	assert.ErrorContains(t, checkBoardChangeRecord("swap", cyclingChange()), `operation "swap" is unknown`)

	for kind, allowed := range map[string][]string{
		BoardStepUnseat:   {BoardOperationLeave, BoardOperationCompress},
		BoardStepDissolve: {BoardOperationDissolve},
	} {
		for operation := range boardOperations {
			err := checkBoardChangeRecord(operation, BoardChange{Steps: []BoardStep{{Kind: kind, BoardID: numberedBoard(1)}}})
			refusal := fmt.Sprintf("step 0 (%s) is not one that operation %q makes", kind, operation)
			if slices.Contains(allowed, operation) {
				assert.NoError(t, err, "%s in %s", kind, operation)
			} else {
				assert.ErrorContains(t, err, refusal)
			}
		}
	}

	unseatedNext := cyclingChange()
	unseatedNext.Joined = nil
	unseatedNext.Steps[2] = BoardStep{Kind: BoardStepUnseat, BoardID: numberedBoard(1), UserID: testUserUUID(1)}
	assert.ErrorContains(t, checkBoardChangeRecord(BoardOperationLeave, unseatedNext), "no step right after the split seats them")
}

func TestCheckBoardChangeRecord_AcceptsAFinishAfterASeat(t *testing.T) {
	c := cyclingChange()
	c.Joined, c.Steps = nil, c.Steps[:2]
	c.Steps[0].UserID = testUserUUID(1)
	c.Cycles[0].Outcome, c.Cycles[0].ReEntryBoardID = CycledMemberFinished, nil

	require.NoError(t, checkBoardChangeRecord(BoardOperationCycleOne, c))
}

func TestReadBoardRejection(t *testing.T) {
	want := BoardEventRejectedPayload{StructureID: boardStructure, RejectedEventID: writerTree, RejectedVersion: 2,
		RejectedType: EventTypeBoardChanged, Reason: "r"}

	got, err := readBoardRejection(boardEvent(t, EventTypeBoardEventRejected, 3, want, nil))

	require.NoError(t, err)
	require.Equal(t, want, got)
	require.Equal(t, rejectedEvent{id: writerTree, version: 2, eventType: EventTypeBoardChanged}, got.rejected())

	_, err = readBoardRejection(boardEvent(t, EventTypeBoardEventRejected, 3, want, set("structure_id", writerTree)))
	require.ErrorContains(t, err, `names structure_id "`+writerTree+`"`)
}

// boardEvent returns payload as the event at version of boardStructure's stream. edit, when set, changes its JSON.
func boardEvent(t *testing.T, eventType string, version int64, payload any, edit func(map[string]any)) platform.Event {
	t.Helper()
	raw, err := json.Marshal(payload)
	require.NoError(t, err)
	if edit != nil {
		var fields map[string]any
		require.NoError(t, json.Unmarshal(raw, &fields))
		edit(fields)
		raw, err = json.Marshal(fields)
		require.NoError(t, err)
	}
	return platform.Event{ID: nextEventUUID(), Stream: BoardStreamName(boardStructure), Type: eventType, Version: version, Payload: raw}
}

func createdBoardPayload() BoardPlanCreatedPayload {
	return newBoardPlanCreated(boardStructure, savedBoardSettings())
}

// savedBoardSettings are the settings of a 2x1 board plan.
func savedBoardSettings() boardPlanSettings {
	return boardPlanSettings{Width: 2, Height: 1, Rules: bottomBoards(), MaxSeatsPerPerson: 1,
		SponsorTreeID: writerTree, FirstBoardID: numberedBoard(0), CreatedAt: writeTime.Unix()}
}

func changedBoardPayload() BoardPlanChangedPayload {
	c := cyclingChange()
	return BoardPlanChangedPayload{Schema: boardSchema, StructureID: boardStructure, ChangedAt: writeTime, Policy: policyNameV1,
		Operation: BoardOperationJoin, Steps: c.Steps, Cycles: c.Cycles, Joined: c.Joined, Request: BoardChangeRequest{UserID: testUserUUID(3)}}
}

// loose is a UUID that is not in canonical form.
var loose = "{" + testUserUUID(1) + "}"

func TestReadBoardPlanCreated(t *testing.T) {
	got, err := readBoardPlanCreated(boardEvent(t, EventTypeBoardCreated, 1, createdBoardPayload(), nil))
	require.NoError(t, err)
	require.Equal(t, savedBoardSettings(), got.settings())
	got, err = readBoardPlanCreated(boardEvent(t, EventTypeBoardCreated, 1, createdBoardPayload(), set("max_cascade_depth", 1000)))
	require.NoError(t, err)
	require.Equal(t, uint32(1000), got.MaxCascadeDepth)

	for want, edit := range map[string]func(map[string]any){
		`names structure_id "` + writerTree + `"`:                               set("structure_id", writerTree),
		"unmarshal the payload":                                                 set("schema", "one"),
		"has schema 0, not 1":                                                   without("schema"),
		"has schema 2, not 1":                                                   set("schema", 2),
		"has no re_entry_enabled":                                               without("re_entry_enabled"),
		"has no created_at":                                                     without("created_at"),
		"max_seats_per_person is 0; only 1 is allowed":                          without("max_seats_per_person"),
		"max_seats_per_person is 2; only 1 is allowed":                          set("max_seats_per_person", 2),
		"max_cascade_depth is 1001; the limit is 1000":                          set("max_cascade_depth", 1001),
		"width is 1; it can be 2 to 5":                                          set("width", 1),
		"width is 6; it can be 2 to 5":                                          set("width", 6),
		"height is 0; it can be 1 to 4":                                         without("height"),
		"height is 5; it can be 1 to 4":                                         set("height", 5),
		`names sponsor_tree_id "` + nilUserID + `", which is nil`:               set("sponsor_tree_id", nilUserID),
		`names sponsor_tree_id "tree", which is nil or not a canonical`:         set("sponsor_tree_id", "tree"),
		`names first_board_id "", which is nil or not a canonical`:              without("first_board_id"),
		`names first_board_id "` + loose + `", which is nil or not a canonical`: set("first_board_id", loose),
		`names first_board_id "board", which is nil or not a canonical`:         set("first_board_id", "board"),
	} {
		_, err := readBoardPlanCreated(boardEvent(t, EventTypeBoardCreated, 1, createdBoardPayload(), edit))
		assert.ErrorContains(t, err, want)
	}
	for name, edit := range map[string]func(map[string]any){
		"no cascade depth":     without("max_cascade_depth"),
		"no re-entry position": without("re_entry_position"),
	} {
		_, err := readBoardPlanCreated(boardEvent(t, EventTypeBoardCreated, 1, createdBoardPayload(), edit))
		assert.ErrorContains(t, err, "has settings a board plan cannot have", name)
	}
	_, err = readBoardPlanCreated(boardEvent(t, EventTypeBoardCreated, 2, createdBoardPayload(), nil))
	assert.ErrorContains(t, err, "is at version 2, not 1")
}

func TestReadBoardPlanChanged(t *testing.T) {
	want := changedBoardPayload()
	want.Policy, want.Request = "", BoardChangeRequest{}
	got, err := readBoardPlanChanged(boardEvent(t, EventTypeBoardChanged, 2, changedBoardPayload(), func(f map[string]any) {
		f["policy"], f["request"] = 7, "anything"
	}))
	require.NoError(t, err)
	require.Equal(t, want, got)

	got, err = readBoardPlanChanged(boardEvent(t, EventTypeBoardChanged, 2, changedBoardPayload(), func(f map[string]any) {
		f["joined"].(map[string]any)["sponsor_id"] = nil
	}))
	require.NoError(t, err)
	require.Nil(t, got.Joined.SponsorID)

	withStep := func(n int, key string, value any) func(map[string]any) {
		return func(f map[string]any) { f["steps"].([]any)[n].(map[string]any)[key] = value }
	}
	withOutcome := func(value any) func(map[string]any) {
		return func(f map[string]any) { f["cycles"].([]any)[0].(map[string]any)["outcome"] = value }
	}
	for want, edit := range map[string]func(map[string]any){
		`names structure_id "` + writerTree + `"`:                                   set("structure_id", writerTree),
		"has schema 0, not 1":                                                       without("schema"),
		"has schema 2, not 1":                                                       set("schema", 2),
		"has no changed_at":                                                         without("changed_at"),
		"unmarshal the payload":                                                     set("steps", 7),
		"has no steps":                                                              set("steps", []any{}),
		"the steps split 1 boards; cycles has 0 entries":                            without("cycles"),
		`operation "" is unknown`:                                                   without("operation"),
		`step 2: board step kind "swap" is unknown`:                                 withStep(2, "kind", "swap"),
		`step 0: board step kind "swap" is unknown`:                                 withStep(0, "kind", "swap"),
		`step 0 (seat) names "U", which is nil or not a canonical UUID`:             withStep(0, "user_id", "U"),
		`step 0 (seat) names "` + nilUserID + `", which is nil`:                     withStep(0, "user_id", nilUserID),
		`step 0 (seat) names "B", which is nil or not a canonical UUID`:             withStep(0, "board_id", "B"),
		`step 1 (split) names "C", which is nil or not a canonical UUID`:            withStep(1, "cycled_user_id", "C"),
		"step 1 (split) has no new boards":                                          withStep(1, "new_boards", []any{}),
		`step 1 (split) names "N", which is nil or not a canonical UUID`:            withStep(1, "new_boards", []any{map[string]any{"board_id": "N", "seq": 1, "user_ids": []any{}}}),
		`step 1 (split) names "P", which is nil or not a canonical UUID`:            withStep(1, "new_boards", []any{map[string]any{"board_id": numberedBoard(1), "seq": 1, "user_ids": []any{"P"}}}),
		`step 0 (seat) names "` + loose + `", which is nil or not a canonical UUID`: withStep(0, "user_id", loose),
		`step 0 (unseat) names "X", which is nil or not a canonical UUID`: func(f map[string]any) {
			f["steps"] = []any{map[string]any{"kind": "unseat", "board_id": numberedBoard(1), "user_id": "X"}}
		},
		`joined names sponsor_id "` + loose + `", which is nil or not a canonical UUID`: func(f map[string]any) {
			f["joined"].(map[string]any)["sponsor_id"] = loose
		},
		`joined names sponsor_id "` + nilUserID + `", which is nil`: func(f map[string]any) {
			f["joined"].(map[string]any)["sponsor_id"] = nilUserID
		},
		`cycles entry 0 has outcome ""`: func(f map[string]any) {
			delete(f["cycles"].([]any)[0].(map[string]any), "outcome")
		},
		`cycles entry 0 has outcome "waiting"`:                             withOutcome("waiting"),
		`cycle outcome is "left"; expected reentered, waiting or finished`: withOutcome("left"),
		"joined has no sponsor_id":                                         func(f map[string]any) { delete(f["joined"].(map[string]any), "sponsor_id") },
		`step 0 (dissolve) names "D", which is nil or not a canonical UUID`: func(f map[string]any) {
			f["steps"] = []any{map[string]any{"kind": "dissolve", "board_id": numberedBoard(1), "user_ids": []any{"D"}}}
		},
	} {
		_, err := readBoardPlanChanged(boardEvent(t, EventTypeBoardChanged, 2, changedBoardPayload(), edit))
		assert.ErrorContains(t, err, want)
	}
}
