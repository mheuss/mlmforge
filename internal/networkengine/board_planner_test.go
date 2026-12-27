package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBoardPlanner_OrdersEachOperation(t *testing.T) {
	limit := func(s BoardSettings, depth uint32) BoardSettings {
		s.MaxCascadeDepth = depth
		return s
	}
	finishing := BoardSettings{ReEntryPosition: ReEntryBottom, MaxCascadeDepth: 10}
	for name, tc := range map[string]struct {
		settings BoardSettings
		boards   []testBoard
		request  boardRequest
		steps    []string
		cycles   []string
		after    []string
	}{
		"a join that fills no board": {bottomBoards(),
			[]testBoard{{0, 10, []int{1}}}, boardRequest{op: boardJoin, people: users(2)},
			[]string{"seat 2 on #0"}, nil, []string{"#0[1 2]"}},
		"a join that starts a chain of two": {bottomBoards(),
			[]testBoard{{0, 10, []int{1, 2}}, {1, 20, []int{4, 5}}}, boardRequest{op: boardJoin, people: users(3)},
			[]string{"seat 3 on #0", "split #0 without 1 into #2[2] #3[3]", "seat 1 on #1", "split #1 without 4 into #4[5] #5[1]", "seat 4 on #2"},
			[]string{"#0 1 reentered #1", "#1 4 reentered #2"},
			[]string{"#2[2 4]", "#3[3]", "#4[5]", "#5[1]"}},
		"a join whose chain stops at the limit": {limit(bottomBoards(), 1),
			[]testBoard{{0, 10, []int{1, 2}}, {1, 20, []int{4, 5}}}, boardRequest{op: boardJoin, people: users(3)},
			[]string{"seat 3 on #0", "split #0 without 1 into #2[2] #3[3]", "seat 1 on #1"},
			[]string{"#0 1 reentered #1"},
			[]string{"#1[4 5 1]", "#2[2]", "#3[3]"}},
		"a join cycles the full boards before it seats anyone": {limit(bottomBoards(), 1),
			[]testBoard{{1, 20, []int{4, 5, 1}}, {2, 30, []int{2}}, {3, 30, []int{3}}}, boardRequest{op: boardJoin, people: users(6)},
			[]string{"split #1 without 4 into #4[5] #5[1]", "seat 4 on #2", "seat 6 on #2", "split #2 without 2 into #6[4] #7[6]", "seat 2 on #3"},
			[]string{"#1 4 reentered #2", "#2 2 reentered #3"},
			[]string{"#3[3 2]", "#4[5]", "#5[1]", "#6[4]", "#7[6]"}},
		"cycle one can seat the cycled person on a new board": {bottomBoards(),
			[]testBoard{{0, 10, []int{1, 2, 3}}, {1, 20, []int{4, 5, 6}}}, boardRequest{op: boardCycleOne},
			[]string{"split #0 without 1 into #2[2] #3[3]", "seat 1 on #2"},
			[]string{"#0 1 reentered #2"},
			[]string{"#1[4 5 6]", "#2[2 1]", "#3[3]"}},

		"a leave from a board that is not full": {bottomBoards(),
			[]testBoard{{0, 10, []int{1, 2}}}, boardRequest{op: boardLeave, people: users(1)},
			[]string{"take 1 off #0"}, nil, []string{"#0[2]"}},
		"a leave cycles the full boards, oldest first, each as a new chain": {limit(bottomBoards(), 1),
			[]testBoard{{5, 10, []int{1, 2, 3}}, {4, 20, []int{4, 5, 6}}}, boardRequest{op: boardLeave, people: users(6)},
			[]string{"split #5 without 1 into #6[2] #7[3]", "seat 1 on #6", "split #4 without 4 into #8[5] #9[6]", "seat 4 on #6", "take 6 off #9"},
			[]string{"#5 1 reentered #6", "#4 4 reentered #6"},
			[]string{"#6[2 1 4]", "#7[3]", "#8[5]", "#9[]"}},
		"a leaver whose board is full after that cycles once more": {limit(bottomBoards(), 1),
			[]testBoard{{5, 10, []int{1, 2, 3}}, {4, 20, []int{4, 5, 6}}}, boardRequest{op: boardLeave, people: users(4)},
			[]string{"split #5 without 1 into #6[2] #7[3]", "seat 1 on #6", "split #4 without 4 into #8[5] #9[6]", "seat 4 on #6",
				"split #6 without 2 into #10[1] #11[4]", "seat 2 on #7", "take 4 off #11"},
			[]string{"#5 1 reentered #6", "#4 4 reentered #6", "#6 2 reentered #7"},
			[]string{"#7[3 2]", "#8[5]", "#9[6]", "#10[1]", "#11[]"}},
		"a leaver comes off a board left full at the limit, and it does not cycle": {limit(bottomBoards(), 1),
			[]testBoard{{0, 10, []int{9, 2, 3}}, {1, 20, []int{1, 5}}, {2, 30, []int{7, 8}}}, boardRequest{op: boardLeave, people: users(1)},
			[]string{"split #0 without 9 into #3[2] #4[3]", "seat 9 on #1", "split #1 without 1 into #5[5] #6[9]", "seat 1 on #2", "take 1 off #2"},
			[]string{"#0 9 reentered #1", "#1 1 reentered #2"},
			[]string{"#2[7 8]", "#3[2]", "#4[3]", "#5[5]", "#6[9]"}},
		"a leaver who finishes first is not taken off": {finishing,
			[]testBoard{{0, 10, []int{1, 2, 3}}}, boardRequest{op: boardLeave, people: users(1)},
			[]string{"split #0 without 1 into #1[2] #2[3]"}, []string{"#0 1 finished"}, []string{"#1[2]", "#2[3]"}},

		"a compression takes people in the order given and skips the rest": {bottomBoards(),
			[]testBoard{{0, 10, []int{1, 2, 3}}}, boardRequest{op: boardCompress, people: users(3, 8, 2, 3)},
			[]string{"split #0 without 1 into #1[2] #2[3]", "seat 1 on #1", "take 3 off #2", "take 2 off #1"},
			[]string{"#0 1 reentered #1"}, []string{"#1[1]", "#2[]"}},
		"a compression at the limit cycles a leaver's full board once": {limit(bottomBoards(), 1),
			[]testBoard{{5, 10, []int{1, 2, 3}}, {4, 20, []int{4, 5, 6}}}, boardRequest{op: boardCompress, people: users(6, 4)},
			[]string{"split #5 without 1 into #6[2] #7[3]", "seat 1 on #6", "split #4 without 4 into #8[5] #9[6]", "seat 4 on #6", "take 6 off #9",
				"split #6 without 2 into #10[1] #11[4]", "seat 2 on #7", "take 4 off #11"},
			[]string{"#5 1 reentered #6", "#4 4 reentered #6", "#6 2 reentered #7"},
			[]string{"#7[3 2]", "#8[5]", "#9[]", "#10[1]", "#11[]"}},
		"a compression of nobody still cycles a full board": {finishing,
			[]testBoard{{0, 10, []int{1, 2, 3}}}, boardRequest{op: boardCompress, people: users(8)},
			[]string{"split #0 without 1 into #1[2] #2[3]"}, []string{"#0 1 finished"}, []string{"#1[2]", "#2[3]"}},

		"cycle one cycles only the oldest full board": {limit(bottomBoards(), 1),
			[]testBoard{{5, 10, []int{1, 2, 3}}, {4, 20, []int{4, 5, 6}}}, boardRequest{op: boardCycleOne},
			[]string{"split #5 without 1 into #6[2] #7[3]", "seat 1 on #6"},
			[]string{"#5 1 reentered #6"}, []string{"#4[4 5 6]", "#6[2 1]", "#7[3]"}},
		"cycle one stops at the limit": {limit(bottomBoards(), 1),
			[]testBoard{{0, 10, []int{1, 2, 3}}, {1, 20, []int{4, 5}}}, boardRequest{op: boardCycleOne},
			[]string{"split #0 without 1 into #2[2] #3[3]", "seat 1 on #1"},
			[]string{"#0 1 reentered #1"}, []string{"#1[4 5 1]", "#2[2]", "#3[3]"}},

		"a dissolve seats its people in seat order": {bottomBoards(),
			[]testBoard{{0, 10, []int{1, 2}}, {1, 20, []int{3}}}, boardRequest{op: boardDissolve, boardID: numberedBoard(0)},
			[]string{"dissolve #0 of [1 2]", "seat 1 on #1", "seat 2 on #1", "split #1 without 3 into #2[1] #3[2]", "seat 3 on #2"},
			[]string{"#1 3 reentered #2"}, []string{"#2[1 3]", "#3[2]"}},
		"a dissolve cycles the full boards before it seats anyone": {bottomBoards(),
			[]testBoard{{0, 10, []int{1, 2}}, {1, 20, []int{3, 4, 5}}}, boardRequest{op: boardDissolve, boardID: numberedBoard(0)},
			[]string{"dissolve #0 of [1 2]", "split #1 without 3 into #2[4] #3[5]", "seat 3 on #2",
				"seat 1 on #2", "split #2 without 4 into #4[3] #5[1]", "seat 4 on #3",
				"seat 2 on #3", "split #3 without 5 into #6[4] #7[2]", "seat 5 on #4"},
			[]string{"#1 3 reentered #2", "#2 4 reentered #3", "#3 5 reentered #4"},
			[]string{"#4[3 5]", "#5[1]", "#6[4]", "#7[2]"}},
		"a dissolve stops at the limit": {limit(bottomBoards(), 1),
			[]testBoard{{0, 10, []int{1}}, {1, 20, []int{3, 4}}, {2, 30, []int{5, 6}}}, boardRequest{op: boardDissolve, boardID: numberedBoard(0)},
			[]string{"dissolve #0 of [1]", "seat 1 on #1", "split #1 without 3 into #3[4] #4[1]", "seat 3 on #2"},
			[]string{"#1 3 reentered #2"}, []string{"#2[5 6 3]", "#3[4]", "#4[1]"}},
		"a dissolve with re-entry off": {finishing,
			[]testBoard{{0, 10, []int{1, 2}}, {1, 20, []int{3, 4}}}, boardRequest{op: boardDissolve, boardID: numberedBoard(0)},
			[]string{"dissolve #0 of [1 2]", "seat 1 on #1", "split #1 without 3 into #2[4] #3[1]", "seat 2 on #2"},
			[]string{"#1 3 finished"}, []string{"#2[4 2]", "#3[1]"}},
		"a dissolve of an empty board": {bottomBoards(),
			[]testBoard{{0, 10, nil}, {1, 20, []int{3}}}, boardRequest{op: boardDissolve, boardID: numberedBoard(0)},
			[]string{"dissolve #0 of []"}, nil, []string{"#1[3]"}},
	} {
		t.Run(name, func(t *testing.T) {
			company := map[int]int{1: 0}
			for p := 2; p < 10; p++ {
				company[p] = 1
			}
			r := newBoardRig(t, tc.settings, boardState(2, 1, tc.boards...), sponsoredBy(company))
			tc.request.at = r.at
			change, err := planBoardRequest(context.Background(), r.planner, tc.request)
			require.NoError(t, err)
			steps, cycles := inNumbers(t, r.boards.state, change)
			require.Equal(t, tc.steps, steps)
			require.Equal(t, tc.cycles, cycles)
			require.NoError(t, applyBoardSteps(r.boards.state, change.Steps, r.at))
			require.Equal(t, tc.after, boardLists(r.boards.state))
		})
	}
}

func TestBoardPlanner_SeatsPeopleByTheirSponsorLine(t *testing.T) {
	for name, tc := range map[string]struct {
		company map[string]sponsorRow
		boards  []testBoard
		request boardRequest
		steps   []string
	}{
		"the climb passes a sponsor who left the company and still has a seat": {
			leaveCompany(sponsoredBy(map[int]int{1: 0, 2: 1, 3: 2}), 2),
			[]testBoard{{0, 10, nil}, {1, 20, []int{2}}, {2, 30, []int{1}}}, boardRequest{op: boardJoin, people: users(3)},
			[]string{"seat 3 on #2"}},
		"the climb passes a sponsor who never joined": {
			sponsoredBy(map[int]int{1: 0, 2: 1, 3: 2}),
			[]testBoard{{0, 10, nil}, {2, 30, []int{1}}}, boardRequest{op: boardJoin, people: users(3)},
			[]string{"seat 3 on #2"}},
		"a returning member climbs past a sponsor with no seat": {
			sponsoredBy(map[int]int{1: 0, 2: 1, 3: 2, 4: 1, 5: 1}),
			[]testBoard{{0, 10, nil}, {1, 20, []int{3, 4, 5}}, {2, 30, []int{1}}}, boardRequest{op: boardCycleOne},
			[]string{"split #1 without 3 into #3[4] #4[5]", "seat 3 on #2"}},
		"dissolved members climb past each other until they are seated": {
			sponsoredBy(map[int]int{7: 0, 5: 7, 1: 5, 2: 1}),
			[]testBoard{{0, 10, []int{2, 1}}, {1, 20, []int{7}}, {2, 30, []int{5}}}, boardRequest{op: boardDissolve, boardID: numberedBoard(0)},
			[]string{"dissolve #0 of [2 1]", "seat 2 on #2", "seat 1 on #2", "split #2 without 5 into #3[2] #4[1]", "seat 5 on #1"}},
		"the root joins with no sponsor": {
			sponsoredBy(map[int]int{1: 0, 2: 1}),
			[]testBoard{{0, 30, nil}, {1, 20, []int{2}}}, boardRequest{op: boardJoin, people: users(1)},
			[]string{"seat 1 on #1"}},
		"someone who left the company still cycles and returns": {
			leaveCompany(sponsoredBy(map[int]int{1: 0, 2: 1, 3: 2, 4: 1, 5: 1}), 3),
			[]testBoard{{0, 10, nil}, {1, 20, []int{3, 4, 5}}, {2, 30, []int{2}}}, boardRequest{op: boardCycleOne},
			[]string{"split #1 without 3 into #3[4] #4[5]", "seat 3 on #2"}},
		"someone who left the company can leave the boards": {
			leaveCompany(sponsoredBy(map[int]int{1: 0, 3: 1}), 3),
			[]testBoard{{0, 10, []int{3}}}, boardRequest{op: boardLeave, people: users(3)},
			[]string{"take 3 off #0"}},
		"someone the tree never held returns to the oldest board": {
			sponsoredBy(map[int]int{1: 0}),
			[]testBoard{{0, 10, nil}, {1, 20, []int{3, 4, 5}}, {2, 30, []int{1}}}, boardRequest{op: boardCycleOne},
			[]string{"split #1 without 3 into #3[4] #4[5]", "seat 3 on #0"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newBoardRig(t, sponsorBoards(), boardState(2, 1, tc.boards...), tc.company)
			tc.request.at = r.at
			change, err := planBoardRequest(context.Background(), r.planner, tc.request)
			require.NoError(t, err)
			steps, _ := inNumbers(t, r.boards.state, change)
			require.Equal(t, tc.steps, steps)
		})
	}
}

func TestBoardPlanner_OnePositionGivesOneBoardHoweverAPersonGotThere(t *testing.T) {
	company := sponsoredBy(map[int]int{1: 0, 2: 1, 3: 2, 6: 1, 7: 1, 8: 1})
	others := []testBoard{{0, 10, []int{8}}, {1, 50, []int{1}}}
	// Person 3 is the sponsor's recruit. The sponsor, person 2, has no seat. Person 1 has one, on #1.
	for name, tc := range map[string]struct {
		boards  []testBoard
		request boardRequest
	}{
		"a joiner":           {others, boardRequest{op: boardJoin, people: users(3)}},
		"a returning member": {append(slices.Clone(others), testBoard{2, 60, []int{3, 6, 7}}), boardRequest{op: boardCycleOne}},
		"a dissolved member": {append(slices.Clone(others), testBoard{2, 60, []int{3}}), boardRequest{op: boardDissolve, boardID: numberedBoard(2)}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newBoardRig(t, sponsorBoards(), boardState(2, 1, tc.boards...), company)
			change, err := planBoardRequest(context.Background(), r.planner, tc.request)
			require.NoError(t, err)
			steps, _ := inNumbers(t, r.boards.state, change)
			require.Equal(t, "seat 3 on #1", steps[len(steps)-1])
		})
	}
}

func TestBoardPlanner_ASeatedPersonKeepsTheirRecordedSponsor(t *testing.T) {
	// The company now has person 2 above person 3. Person 1 was their sponsor when they joined.
	company := sponsoredBy(map[int]int{1: 0, 2: 1, 3: 2, 4: 1, 5: 1})
	for name, tc := range map[string]struct {
		people  []int
		request boardRequest
		steps   []string
	}{
		"after a cycle":    {[]int{3, 4, 5}, boardRequest{op: boardCycleOne}, []string{"split #1 without 3 into #4[4] #5[5]", "seat 3 on #2"}},
		"after a dissolve": {[]int{3}, boardRequest{op: boardDissolve, boardID: numberedBoard(1)}, []string{"dissolve #1 of [3]", "seat 3 on #2"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newBoardRig(t, sponsorBoards(), boardState(2, 1,
				testBoard{0, 10, nil}, testBoard{1, 20, tc.people}, testBoard{2, 30, []int{1}}, testBoard{3, 40, []int{2}}), company)
			r.recorded[testUserUUID(3)] = testUserUUID(1)
			tc.request.at = r.at
			change, err := planBoardRequest(context.Background(), r.planner, tc.request)
			require.NoError(t, err)
			steps, _ := inNumbers(t, r.boards.state, change)
			require.Equal(t, tc.steps, steps)
		})
	}
}

func TestBoardPlanner_AJoinerClimbsPastASponsorWhoFinished(t *testing.T) {
	settings := sponsorBoards()
	settings.ReEntryEnabled = false
	r := newBoardRig(t, settings, boardState(2, 1, testBoard{0, 10, []int{2, 4, 5}}, testBoard{1, 20, []int{1}}, testBoard{2, 5, nil}),
		sponsoredBy(map[int]int{1: 0, 2: 1, 3: 2, 4: 1, 5: 1}))
	for _, request := range []boardRequest{{op: boardCycleOne, at: 30}, {op: boardJoin, people: users(3), at: 40}} {
		change, err := planBoardRequest(context.Background(), r.planner, request)
		require.NoError(t, err)
		require.NoError(t, applyBoardSteps(r.boards.state, change.Steps, request.at))
	}
	require.Equal(t, []string{"#2[]", "#1[1 3]", "#3[4]", "#4[5]"}, boardLists(r.boards.state))
}

func TestBoardPlanner_RefusesARequest(t *testing.T) {
	const nobody = "00000000-0000-0000-0000-000000000000"
	company := leaveCompany(sponsoredBy(map[int]int{1: 0, 2: 1, 3: 1, 4: 1, 6: 1}), 6)
	open := []testBoard{{0, 10, []int{1}}, {1, 20, []int{2, 3, 4}}}
	for name, tc := range map[string]struct {
		boards  []testBoard
		request boardRequest
		want    RefusalCode
	}{
		"a joiner with a seat":                          {open, boardRequest{op: boardJoin, people: users(1)}, "person_already_on_board"},
		"a joiner the sponsor tree never held":          {open, boardRequest{op: boardJoin, people: users(5)}, "person_not_in_sponsor_tree"},
		"a joiner who left the sponsor tree":            {open, boardRequest{op: boardJoin, people: users(6)}, "person_not_in_sponsor_tree"},
		"a joiner with a malformed ID":                  {open, boardRequest{op: boardJoin, people: []string{"5"}}, "invalid_request"},
		"a nil joiner":                                  {open, boardRequest{op: boardJoin, people: []string{nobody}}, "invalid_request"},
		"a leaver with no seat":                         {open, boardRequest{op: boardLeave, people: users(5)}, "person_not_on_board"},
		"a nil leaver":                                  {open, boardRequest{op: boardLeave, people: []string{nobody}}, "invalid_request"},
		"a malformed ID in a compression":               {open, boardRequest{op: boardCompress, people: []string{testUserUUID(1), "x"}}, "invalid_request"},
		"a nil person in a compression":                 {open, boardRequest{op: boardCompress, people: []string{testUserUUID(1), nobody}}, "invalid_request"},
		"cycle one with no full board":                  {open[:1], boardRequest{op: boardCycleOne}, "no_full_board"},
		"a dissolve of a board that is not there":       {open, boardRequest{op: boardDissolve, boardID: numberedBoard(7)}, "board_not_found"},
		"a dissolve of a full board":                    {open, boardRequest{op: boardDissolve, boardID: numberedBoard(1)}, "board_full"},
		"a dissolve of the only board, when it is full": {open[1:], boardRequest{op: boardDissolve, boardID: numberedBoard(1)}, "board_full"},
		"a dissolve of the last board":                  {open[:1], boardRequest{op: boardDissolve, boardID: numberedBoard(0)}, "last_board"},
		"a dissolve of a nil board":                     {open, boardRequest{op: boardDissolve, boardID: nobody}, "invalid_request"},
	} {
		for _, settings := range []BoardSettings{bottomBoards(), sponsorBoards()} {
			t.Run(name+", "+settings.ReEntryPosition, func(t *testing.T) {
				r := newBoardRig(t, settings, boardState(2, 1, tc.boards...), company)
				change, err := planBoardRequest(context.Background(), r.planner, tc.request)
				requireCode(t, err, tc.want)
				require.Empty(t, change)
				require.NotContains(t, r.calls, "check")
				if len(r.calls) > 0 {
					require.Equal(t, "close the sponsors", r.calls[len(r.calls)-1])
				}
			})
		}
	}
}

func TestBoardPlanner_ReadsOnceAndClosesTheSponsorsBeforeItChecks(t *testing.T) {
	company := sponsoredBy(map[int]int{1: 0, 2: 1, 3: 2, 4: 3, 5: 4, 6: 5, 7: 1})
	boards := []testBoard{{0, 10, []int{2, 3, 4}}, {1, 20, []int{5, 7}}}
	const read, sponsors, closed, check = "read the boards", "read the sponsors", "close the sponsors", "check"
	for name, tc := range map[string]struct {
		settings BoardSettings
		request  boardRequest
		calls    []string
	}{
		"a join in bottom mode":        {bottomBoards(), boardRequest{op: boardJoin, people: users(6)}, []string{read, sponsors, closed, check}},
		"a leave in bottom mode":       {bottomBoards(), boardRequest{op: boardLeave, people: users(4)}, []string{read, closed, check}},
		"a compression in bottom mode": {bottomBoards(), boardRequest{op: boardCompress, people: users(4)}, []string{read, closed, check}},
		"cycle one in bottom mode":     {bottomBoards(), boardRequest{op: boardCycleOne}, []string{read, closed, check}},
		"a dissolve in bottom mode":    {bottomBoards(), boardRequest{op: boardDissolve, boardID: numberedBoard(1)}, []string{read, closed, check}},
		// The joiner's line holds everyone the chain asks for later.
		"a join by sponsor board": {sponsorBoards(), boardRequest{op: boardJoin, people: users(6)}, []string{read, sponsors, closed, check}},
		// Person 2 cycles first. The two dissolved members have different sponsors and share the second read.
		"a dissolve by sponsor board": {sponsorBoards(), boardRequest{op: boardDissolve, boardID: numberedBoard(1)}, []string{read, sponsors, sponsors, closed, check}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newBoardRig(t, tc.settings, boardState(2, 1, boards...), company)
			tc.request.at = r.at
			_, err := planBoardRequest(context.Background(), r.planner, tc.request)
			require.NoError(t, err)
			require.Equal(t, tc.calls, r.calls)
			require.Equal(t, r.at, r.boards.checkedAt)
			for person, times := range r.sponsors.reads {
				require.Equal(t, 1, times, "reads of %s", person)
			}
		})
	}
}

// oneByOne is a chooser that prepares for nobody.
type oneByOne struct{ seatChooser }

func (oneByOne) Prepare(context.Context, []string, SponsorLines) error { return nil }

func TestBoardPlanner_ALargeChangeReadsSponsorsInBatches(t *testing.T) {
	const boards = 3 * returnsBeforeBatch
	for name, tc := range map[string]struct {
		shape  boardShape
		seated int // on each board
		// How many times the sponsor tree is read, with batches and without.
		batched, oneByOne int
	}{
		// The reads are the joiner's, one for each return before the first batch, and the batch.
		"a chain": {boardShape{2, 1}, 2, 102, 301},
		// Some returns before the first batch are of people who returned before.
		"full boards": {boardShape{2, 1}, 3, 78, 451},
		// The second batch reads people who were too far down for the first.
		"full boards of two rows": {boardShape{2, 2}, 7, 102, 395},
	} {
		t.Run(name, func(t *testing.T) {
			// Everyone has a sponsor of their own, who is on no board. The tree never held every seventh one.
			company, given := map[int]int{}, make([]testBoard, boards)
			joiner := boards*tc.seated + 1
			for person := 1; person <= joiner; person++ {
				company[person] = person + joiner
				if person%7 != 0 {
					company[person+joiner] = 0
				}
			}
			for b := range given {
				given[b] = testBoard{seq: b, createdAt: 10}
				for seat := range tc.seated {
					given[b].people = append(given[b].people, b*tc.seated+seat+1)
				}
			}
			plan := func(edit func(p *BoardPolicy)) (steps, cycles []string, missing []MissingSponsor, reads int) {
				rules := sponsorBoards()
				rules.MaxCascadeDepth = maxBoardCascadeDepth
				state := boardState(tc.shape.width, tc.shape.height, given...)
				r := newBoardRig(t, rules, state, sponsoredBy(company))
				edit(&r.planner.policy)
				lines := r.planner.openLines()
				r.planner.openLines = func() SponsorLines { return lines }
				request := boardRequest{op: boardCompress, at: r.at}
				if tc.seated == 2 {
					request = boardRequest{op: boardJoin, people: users(joiner), at: r.at}
				}
				change, err := planBoardRequest(context.Background(), r.planner, request)
				require.NoError(t, err)
				steps, cycles = inNumbers(t, state, change)
				return steps, cycles, lines.MissingSponsors(), sponsorReads(r)
			}

			steps, cycles, missing, reads := plan(func(*BoardPolicy) {})
			wantSteps, wantCycles, wantMissing, oneByOneReads := plan(func(p *BoardPolicy) { p.Seats = oneByOne{p.Seats} })

			require.GreaterOrEqual(t, len(cycles), boards)
			require.Equal(t, tc.batched, reads, "reads with batches")
			require.Equal(t, tc.oneByOne, oneByOneReads, "reads without batches")
			require.Equal(t, wantSteps, steps)
			require.Equal(t, wantCycles, cycles)
			require.NotEmpty(t, wantMissing)
			require.Equal(t, wantMissing, missing)
		})
	}
}

func TestBoardPlanner_ALargeCompressionThatSeatsNobodyBySponsorReadsNoSponsors(t *testing.T) {
	const boards = 3 * returnsBeforeBatch
	noReturns := sponsorBoards()
	noReturns.ReEntryEnabled = false
	for name, rules := range map[string]BoardSettings{"nobody returns": noReturns, "people return to the oldest board": bottomBoards()} {
		t.Run(name, func(t *testing.T) {
			company, given := map[int]int{}, make([]testBoard, boards)
			for b := range given {
				given[b] = testBoard{b, 10, []int{3*b + 1, 3*b + 2, 3*b + 3}}
				for _, person := range given[b].people {
					company[person] = 0
				}
			}
			rules.MaxCascadeDepth = maxBoardCascadeDepth
			r := newBoardRig(t, rules, boardState(2, 1, given...), sponsoredBy(company))
			change, err := r.planner.PlanCompress(context.Background(), nil, r.at)
			require.NoError(t, err)
			require.GreaterOrEqual(t, len(change.Cycles), boards)
			require.Zero(t, sponsorReads(r))
		})
	}
}

// sponsorReads is how many times the sponsor tree was read.
func sponsorReads(r *boardRig) int {
	reads := 0
	for _, call := range r.calls {
		if call == "read the sponsors" {
			reads++
		}
	}
	return reads
}

func TestBoardPlanner_ACompressionThatChangesNothingHasNoSteps(t *testing.T) {
	r := newBoardRig(t, bottomBoards(), boardState(2, 1, testBoard{0, 10, []int{1}}), nil)
	change, err := r.planner.PlanCompress(context.Background(), users(8, 9), 50)
	require.NoError(t, err)
	require.Empty(t, change)
	require.NotContains(t, r.calls, "check")
}

func TestBoardPlanner_AJoinNamesTheRecordedSponsor(t *testing.T) {
	r := newBoardRig(t, bottomBoards(), boardState(2, 1, testBoard{0, 10, nil}), sponsoredBy(map[int]int{1: 0, 2: 1}))
	sponsor := testUserUUID(1)
	for person, want := range map[int]*string{1: nil, 2: &sponsor} {
		change, err := r.planner.PlanJoin(context.Background(), testUserUUID(person), 50)
		require.NoError(t, err)
		require.Equal(t, &BoardJoined{UserID: testUserUUID(person), SponsorID: want}, change.Joined)
	}
	change, err := r.planner.PlanCompress(context.Background(), nil, 50)
	require.NoError(t, err)
	require.Nil(t, change.Joined)
}

func TestBoardPlanner_TakesIDsInUpperCase(t *testing.T) {
	const root, member, board = "abcdef00-0000-4000-8000-00000000000a", "abcdef00-0000-4000-8000-00000000000b", "abcdef00-0000-4000-8000-0000000000b0"
	state := boardState(2, 1, testBoard{0, 10, nil}, testBoard{1, 20, nil})
	state.Boards[1].BoardID, state.Boards[1].UserIDs = board, []string{root}
	r := newBoardRig(t, sponsorBoards(), state, map[string]sponsorRow{
		root: {userID: root, inTree: true}, member: {userID: member, sponsorID: root, inTree: true},
	})
	ctx := context.Background()

	change, err := r.planner.PlanJoin(ctx, strings.ToUpper(member), 50)
	require.NoError(t, err)
	position := uint32(1)
	require.Equal(t, []BoardStep{{Kind: BoardStepSeat, BoardID: board, UserID: member, Position: &position}}, change.Steps)
	require.Equal(t, member, change.Joined.UserID)
	_, err = r.planner.PlanJoin(ctx, strings.ToUpper(root), 50)
	requireCode(t, err, "person_already_on_board")
	for _, plan := range []func() (BoardChange, error){
		func() (BoardChange, error) { return r.planner.PlanLeave(ctx, strings.ToUpper(root), 50) },
		func() (BoardChange, error) { return r.planner.PlanCompress(ctx, []string{strings.ToUpper(root)}, 50) },
	} {
		change, err := plan()
		require.NoError(t, err)
		require.Equal(t, []BoardStep{{Kind: BoardStepUnseat, BoardID: board, UserID: root}}, change.Steps)
	}
	change, err = r.planner.PlanDissolve(ctx, strings.ToUpper(board), 50)
	require.NoError(t, err)
	require.Equal(t, board, change.Steps[0].BoardID)
}

func TestBoardPlanner_StopsAChangeThatGrowsTooLarge(t *testing.T) {
	boards := boardState(2, 1, testBoard{0, 10, []int{1, 2}}, testBoard{1, 20, []int{4, 5}})
	r := newBoardRig(t, bottomBoards(), boards, sponsoredBy(map[int]int{1: 0, 3: 1}))
	change, err := r.planner.PlanJoin(context.Background(), testUserUUID(3), 50)
	require.NoError(t, err)
	require.Len(t, change.Cycles, 2)
	size := 0
	for _, s := range change.Steps {
		raw, err := json.Marshal(s)
		require.NoError(t, err)
		size += len(raw)
	}
	for _, c := range change.Cycles {
		raw, err := json.Marshal(c)
		require.NoError(t, err)
		size += len(raw)
	}
	require.Equal(t, 33_554_432, r.planner.maxBytes)

	r.planner.maxBytes = size
	_, err = r.planner.PlanJoin(context.Background(), testUserUUID(3), 50)
	require.NoError(t, err)

	r.planner.maxBytes, r.calls = size-1, nil
	change, err = r.planner.PlanJoin(context.Background(), testUserUUID(3), 50)
	requireCode(t, err, "change_too_large")
	require.Empty(t, change)
	require.NotContains(t, r.calls, "check")
}

func TestBoardPlanner_AFaultCarriesNoCode(t *testing.T) {
	company := sponsoredBy(map[int]int{1: 0, 2: 1})
	t.Run("the engine refuses the plan", func(t *testing.T) {
		r := newBoardRig(t, bottomBoards(), boardState(2, 1, testBoard{0, 10, nil}), company)
		r.boards.refuse = stepRefused("BOARD_ID_IN_USE")
		change, err := r.planner.PlanJoin(context.Background(), testUserUUID(1), 50)
		require.ErrorIs(t, err, r.boards.refuse)
		requireCode(t, err, "")
		require.Empty(t, change)
	})
	t.Run("no board has an open seat", func(t *testing.T) {
		r := newBoardRig(t, bottomBoards(), boardState(2, 1, testBoard{0, 10, []int{3, 4, 5}}), company)
		r.planner.policy.MaxCascadeDepth = 0
		_, err := r.planner.PlanJoin(context.Background(), testUserUUID(1), 50)
		require.EqualError(t, err, "no board has an open seat for person "+testUserUUID(1))
		requireCode(t, err, "")
	})
	t.Run("the sponsors cannot be read", func(t *testing.T) {
		r := newBoardRig(t, bottomBoards(), boardState(2, 1, testBoard{0, 10, nil}), company)
		broken := errors.New("the connection dropped")
		r.planner.openLines = func() SponsorLines { return newCachedSponsorLines(brokenSponsors{broken}, recordedIn(nil)) }
		_, err := r.planner.PlanJoin(context.Background(), testUserUUID(1), 50)
		require.ErrorIs(t, err, broken)
		requireCode(t, err, "")
		require.NotContains(t, r.calls, "check")
	})
}

// brokenSponsors fails every read.
type brokenSponsors struct{ err error }

func (b brokenSponsors) readUp(context.Context, []string, []string) ([]sponsorRow, error) {
	return nil, b.err
}

func (brokenSponsors) close(context.Context) {}
