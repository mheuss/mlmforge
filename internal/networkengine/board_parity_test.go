package networkengine

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBoardParity_ThePolicyMatchesTheOldOps(t *testing.T) {
	findWorkerBinary(t)
	const seeds = 320
	reached := &reachedSituations{}
	t.Run("histories", func(t *testing.T) {
		for variant, settings := range everyBoardSettings() {
			t.Run(fmt.Sprintf("%+v", settings), func(t *testing.T) {
				t.Parallel()
				p := newBoardParityRun(t, settings, reached, nil)
				for seed := range uint64(seeds) {
					d, err := p.history(seed, uint64(variant))
					require.NoError(t, err)
					require.Empty(t, d)
				}
			})
		}
	})
	if !t.Failed() {
		require.Empty(t, reached.missing(5, boardParitySituations...), "counted over every settings combination")
	}
}

func TestBoardParity_CatchesAWrongPolicy(t *testing.T) {
	limited := func(s BoardSettings) BoardSettings {
		s.MaxCascadeDepth = 1
		return s
	}
	finishing := bottomBoards()
	finishing.ReEntryEnabled = false
	for name, tc := range map[string]struct {
		part     string // what the first difference is in
		settings BoardSettings
		change   func(*BoardPolicy)
	}{
		"the newest board": {"boards", bottomBoards(), func(p *BoardPolicy) { p.Seats = boardBy(func(a, b *draftBoard) int { return byAge(b, a) }) }},
		"the lowest number, not the oldest": {"boards", bottomBoards(), func(p *BoardPolicy) {
			p.Seats = boardBy(func(a, b *draftBoard) int { return cmp.Compare(a.seq, b.seq) })
		}},
		"a tie on created time goes to the ID": {"boards", bottomBoards(), func(p *BoardPolicy) {
			p.Seats = boardBy(func(a, b *draftBoard) int {
				return cmp.Or(cmp.Compare(a.createdAt, b.createdAt), cmp.Compare(a.id, b.id))
			})
		}},
		"bottom mode sits people with their sponsor":   {"boards", bottomBoards(), func(p *BoardPolicy) { p.Seats = sponsorBoard{} }},
		"sponsor mode uses the oldest board":           {"boards", sponsorBoards(), func(p *BoardPolicy) { p.Seats = oldestBoard{} }},
		"a joiner looks no further than their sponsor": {"boards", sponsorBoards(), func(p *BoardPolicy) { p.Seats = neverClimbs{p.Seats} }},
		"a split deals people out in turn":             {"boards", bottomBoards(), func(p *BoardPolicy) { p.Split = dealtOut }},
		"a split numbers its boards the other way": {"boards", bottomBoards(), func(p *BoardPolicy) {
			p.Split = func(people []string, width int) [][]string {
				boards := splitUnderTheTop(people, width)
				slices.Reverse(boards)
				return boards
			}
		}},
		"people finish when they should return": {"boards", bottomBoards(), func(p *BoardPolicy) { p.ReturnAfterCycle = false }},
		"people return when they should finish": {"boards", finishing, func(p *BoardPolicy) { p.ReturnAfterCycle = true }},
		"a chain goes one deeper":               {"boards", limited(bottomBoards()), func(p *BoardPolicy) { p.MaxCascadeDepth = 2 }},
		"the last board can be dissolved":       {"code", bottomBoards(), func(p *BoardPolicy) { p.CheckDissolve = func(int) error { return nil } }},
		"one of two boards cannot be dissolved": {"code", bottomBoards(), func(p *BoardPolicy) {
			p.CheckDissolve = func(boards int) error { return keepTheLastBoard(boards - 1) }
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newBoardParityRun(t, tc.settings, &reachedSituations{}, tc.change)
			for seed := range uint64(200) {
				d, err := p.history(seed, 0)
				require.NoError(t, err)
				if d != "" {
					require.Contains(t, d, ": "+tc.part+":\n")
					return
				}
			}
			t.Error("200 histories showed no difference")
		})
	}
}

func TestBoardParity_CatchesAClimbPastAFullSponsorBoard(t *testing.T) {
	tc := fixedBoardHistories()[fullSponsorBoard]
	p := newBoardParityRun(t, tc.settings, &reachedSituations{}, func(p *BoardPolicy) { p.Seats = climbsPastFullBoards{} })
	require.NoError(t, p.start(tc.shape, sponsoredBy(tc.company), tc.startBoards()))
	d, err := p.step(tc.requests[0])
	require.NoError(t, err)
	require.Contains(t, d, "boards:\n")
}

// boardBy seats people on the first board with room in some order.
type boardBy func(a, b *draftBoard) int

func (boardBy) Prepare(context.Context, []string, SponsorLines) error { return nil }

func (by boardBy) ChooseBoard(_ context.Context, person string, boards *boardDraft, _ SponsorLines) (*draftBoard, error) {
	for _, b := range slices.SortedFunc(slices.Values(boards.boards), by) {
		if boards.hasRoomFor(b, person) {
			return b, nil
		}
	}
	return nil, nil
}

// neverClimbs looks no further than the recorded sponsor.
type neverClimbs struct{ seatChooser }

func (c neverClimbs) ChooseBoard(ctx context.Context, person string, boards *boardDraft, lines SponsorLines) (*draftBoard, error) {
	return c.seatChooser.ChooseBoard(ctx, person, boards, recordedSponsorOnly{lines})
}

// climbsPastFullBoards looks for the nearest person above with a board that has room.
type climbsPastFullBoards struct{ sponsorBoard }

func (climbsPastFullBoards) ChooseBoard(ctx context.Context, person string, boards *boardDraft, lines SponsorLines) (*draftBoard, error) {
	found, err := lines.LinesOf(ctx, person)
	if err != nil {
		return nil, err
	}
	for sponsor, err := range found[0].Above {
		if err != nil {
			return nil, err
		}
		for _, b := range boards.boardsOf(sponsor) {
			if boards.hasRoomFor(b, person) {
				return b, nil
			}
		}
	}
	return boards.oldestWithRoom(person), nil
}

// dealtOut gives each new board the next person in turn.
func dealtOut(people []string, width int) [][]string {
	boards := make([][]string, width)
	for i, person := range people[1:] {
		boards[i%width] = append(boards[i%width], person)
	}
	return boards
}

func TestBoardTurnDifference_CatchesEveryChange(t *testing.T) {
	p := newBoardParityRun(t, bottomBoards(), &reachedSituations{}, nil)
	require.NoError(t, p.start(boardShape{2, 1}, sponsoredBy(underOne()), nil))
	var event []CycleEventDTO
	for _, r := range joins(1000, 1, 2, 3) {
		before, err := p.planned.state()
		require.NoError(t, err)
		_, err = p.oracleTurn(before, r)
		require.NoError(t, err)
		event = p.oracle.cycles
	}
	require.Len(t, event, 1)
	turn := func() boardTurn {
		turn := boardTurn{Waiting: users(9)}
		require.NoError(t, p.oracle.readBoards(&turn))
		pay, err := p.oracle.pay()
		require.NoError(t, err)
		turn.Pay = pay
		turn.Cycles = []numberedCycle{{Board: 0, Person: event[0].CycledMember, Outcome: event[0].CycledMemberOutcome,
			NewBoards: []int64{1, 2}, ReEntry: p.oracle.numberOf(event[0].ReEntryBoard)}}
		return turn
	}
	require.Empty(t, boardTurnDifference(turn(), turn()))
	require.NotEmpty(t, turn().Pay.Earnings)
	require.Len(t, turn().Boards, 2)

	seven := int64(7)
	for name, tc := range map[string]struct {
		change func(*boardTurn)
		want   string
	}{
		"the code":               {func(s *boardTurn) { s.Code = RefusalBoardFull }, "code:"},
		"a board's number":       {func(s *boardTurn) { s.Boards[0].Number = 7 }, "boards:"},
		"a created time":         {func(s *boardTurn) { s.Boards[0].CreatedAt++ }, "boards:"},
		"an activity time":       {func(s *boardTurn) { s.Boards[0].LastActivityAt++ }, "boards:"},
		"a parent":               {func(s *boardTurn) { s.Boards[0].Parent = &seven }, "boards:"},
		"a lost parent":          {func(s *boardTurn) { s.Boards[0].Parent = nil }, "boards:"},
		"the order of the seats": {func(s *boardTurn) { slices.Reverse(s.Boards[0].People) }, "boards:"},
		"a lost board":           {func(s *boardTurn) { s.Boards = s.Boards[:1] }, "boards:"},
		"the order of boards":    {func(s *boardTurn) { slices.Reverse(s.Boards) }, "boards:"},
		"the next number":        {func(s *boardTurn) { s.NextBoard++ }, "next board:"},
		"who waits":              {func(s *boardTurn) { s.Waiting = nil }, "waiting:"},
		"a cycle's board":        {func(s *boardTurn) { s.Cycles[0].Board = 7 }, "cycles:"},
		"a cycle's person":       {func(s *boardTurn) { s.Cycles[0].Person = testUserUUID(9) }, "cycles:"},
		"a cycle's outcome":      {func(s *boardTurn) { s.Cycles[0].Outcome = CycledMemberFinished }, "cycles:"},
		"a cycle's new boards":   {func(s *boardTurn) { slices.Reverse(s.Cycles[0].NewBoards) }, "cycles:"},
		"a cycle's return":       {func(s *boardTurn) { s.Cycles[0].ReEntry = &seven }, "cycles:"},
		"a lost cycle":           {func(s *boardTurn) { s.Cycles = nil }, "cycles:"},
		"an earner":              {func(s *boardTurn) { s.Pay.Earnings[0].EarnerID = testUserUUID(9) }, "pay:"},
		"an earning's board":     {func(s *boardTurn) { s.Pay.Earnings[0].BoardID = "#7" }, "pay:"},
		"a lost earning":         {func(s *boardTurn) { s.Pay.Earnings = nil }, "pay:"},
		"a cycle count":          {func(s *boardTurn) { s.Pay.UpdatedCycleCounts[testUserUUID(1)]++ }, "pay:"},
	} {
		t.Run(name, func(t *testing.T) {
			changed := turn()
			tc.change(&changed)
			require.Contains(t, boardTurnDifference(turn(), changed), tc.want)
			require.Contains(t, boardTurnDifference(changed, turn()), tc.want)
		})
	}
}

func TestBoardParity_ForFixedHistories(t *testing.T) {
	findWorkerBinary(t)
	for name, tc := range fixedBoardHistories() {
		t.Run(name, func(t *testing.T) {
			p := newBoardParityRun(t, tc.settings, &reachedSituations{}, nil)
			require.NoError(t, p.start(tc.shape, sponsoredBy(tc.company), tc.startBoards()))
			for _, r := range tc.requests {
				d, err := p.step(r)
				require.NoError(t, err)
				require.Empty(t, d, "%s", r)
			}
			if name == fullSponsorBoard {
				require.Equal(t, 1, p.reached.counts["a joiner's sponsor board is full"])
				require.Equal(t, 1, p.reached.counts["a returning person's sponsor board is full"])
			}
			for _, side := range []*boardParitySide{p.oracle, p.subject} {
				var end boardTurn
				require.NoError(t, side.readBoards(&end))
				var cycles []string
				for _, c := range side.cycles {
					text := fmt.Sprintf("#%d %s %s", side.numbers[c.BoardID], person(c.CycledMember), c.CycledMemberOutcome)
					if c.ReEntryBoard != nil {
						text += fmt.Sprintf(" #%d", side.numbers[*c.ReEntryBoard])
					}
					cycles = append(cycles, text)
				}
				state := &BoardPlanState{}
				for _, b := range end.Boards {
					state.Boards = append(state.Boards, BoardState{Seq: b.Number, UserIDs: b.People})
				}
				requireFixedEnd(t, tc, state, cycles)
			}
		})
	}
}
