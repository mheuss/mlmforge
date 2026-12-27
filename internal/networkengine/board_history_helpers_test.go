package networkengine

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const firstHistoryBoardAt = 990

// boardShape is a board's width and height.
type boardShape struct{ width, height uint8 }

var boardShapes = []boardShape{{2, 1}, {3, 1}, {2, 2}, {3, 2}}

// everyBoardSettings lists each combination of the settings, over a few cascade limits.
func everyBoardSettings() []BoardSettings {
	var all []BoardSettings
	for _, position := range []string{ReEntryBottom, ReEntrySponsorBoard} {
		for _, returns := range []bool{false, true} {
			for _, limit := range []uint32{1, 2, 3, 10} {
				all = append(all, BoardSettings{ReEntryEnabled: returns, ReEntryPosition: position, MaxCascadeDepth: limit})
			}
		}
	}
	return all
}

// boardGenerator makes requests from what the boards hold.
type boardGenerator struct {
	*historyGenerator
	company map[string]sponsorRow
}

// newBoardGenerator returns a generator over a new company. Person 1 is the root.
func newBoardGenerator(seed, variant uint64) *boardGenerator {
	g := &boardGenerator{historyGenerator: newHistoryGenerator(seed, variant), company: map[string]sponsorRow{}}
	g.rng = rand.New(rand.NewPCG(seed, variant+1000))
	g.people = nil
	for i := range 30 {
		row := sponsorRow{userID: fmt.Sprintf("abcdef00-0000-4000-8000-%012x", i+1), inTree: true}
		if i > 0 {
			row.sponsorID = pickOne(g.historyGenerator, g.people)
		}
		g.company[row.userID] = row
		g.people = append(g.people, row.userID)
	}
	return g
}

// next makes the request that follows state. It can change someone's sponsor first. The request's time can be the same as the last one, or much earlier.
func (g *boardGenerator) next(state *BoardPlanState) boardRequest {
	if !g.chance(20) {
		g.now = 1000 + int64(g.rng.IntN(300))
	}
	var in []string
	for _, b := range state.Boards {
		in = append(in, b.UserIDs...)
	}
	out := slices.DeleteFunc(slices.Clone(g.people), func(p string) bool { return slices.Contains(in, p) })
	if g.chance(20) {
		// An earlier person can never be below a later one, so the company stays a tree.
		i := 1 + g.rng.IntN(len(g.people)-1)
		row := g.company[g.people[i]]
		row.sponsorID = pickOne(g.historyGenerator, g.people[:i])
		g.company[row.userID] = row
	}
	r := boardRequest{at: g.now}
	full := fullBoardsIn(state)
	switch roll := g.rng.IntN(100); {
	case len(full) > 0 && roll < 30:
		r.op, r.people = boardLeave, []string{pickOne(g.historyGenerator, pickOne(g.historyGenerator, full).UserIDs)}
	case len(full) > 0 && roll < 45:
		r.op, r.boardID = boardDissolve, pickOne(g.historyGenerator, full).BoardID
	case len(in) == 0, len(out) > 0 && roll < 72:
		r.op, r.people = boardJoin, []string{g.pick(out, 4)}
	case roll < 86:
		r.op, r.people = boardLeave, []string{g.pick(in, 6)}
	case roll < 94:
		r.op = boardCompress
		for range 1 + g.rng.IntN(4) {
			r.people = append(r.people, g.pick(in, 15))
		}
	default:
		r.op, r.boardID = boardDissolve, g.refusedDissolve(state)
	}
	if g.chance(20) {
		r.boardID = strings.ToUpper(r.boardID)
		for i := range r.people {
			r.people[i] = strings.ToUpper(r.people[i])
		}
	}
	return r
}

// crowdedBoards returns a few boards. Most are full or nearly full while people last, and some can be empty.
func (g *boardGenerator) crowdedBoards(shape boardShape) *BoardPlanState {
	seats := boardSeats(int(shape.width), int(shape.height))
	people := slices.Clone(g.people)
	g.rng.Shuffle(len(people), func(i, j int) { people[i], people[j] = people[j], people[i] })
	state := &BoardPlanState{Width: shape.width, Height: shape.height}
	for i := range 2 + g.rng.IntN(4) {
		count := min(seats-pickOne(g.historyGenerator, []int{0, 1, 1, 1, 2, seats}), len(people)-5)
		at := 900 + int64(g.rng.IntN(300))
		state.Boards = append(state.Boards, BoardState{BoardID: numberedBoard(i), Seq: int64(i), CreatedAt: at, LastActivityAt: at, UserIDs: people[:count:count]})
		people = people[count:]
	}
	state.NextBoardSeq = int64(len(state.Boards))
	return state
}

// startOf returns the shape of a seed's history, the boards it starts from, and how many requests it runs.
// The boards are nil for a history that starts from one empty board.
func (g *boardGenerator) startOf(seed uint64) (boardShape, *BoardPlanState, int) {
	shape := boardShapes[seed%4]
	if seed/4%4 == 0 {
		return shape, nil, 10 + 3*boardSeats(int(shape.width), int(shape.height))
	}
	return shape, g.crowdedBoards(shape), 8
}

// pick returns someone from the list, or anyone n times in 100.
func (g *boardGenerator) pick(from []string, n int) string {
	if len(from) == 0 || g.chance(n) {
		return pickOne(g.historyGenerator, g.people)
	}
	return pickOne(g.historyGenerator, from)
}

// refusedDissolve returns the only board, or one that is not there.
func (g *boardGenerator) refusedDissolve(state *BoardPlanState) string {
	if len(state.Boards) == 1 {
		return state.Boards[0].BoardID
	}
	return numberedBoard(900)
}

// openBoard returns a board that is not full, or any board when all of them are.
func (g *boardGenerator) openBoard(state *BoardPlanState) string {
	open := slices.DeleteFunc(slices.Clone(state.Boards), func(b BoardState) bool { return boardIsFull(state, b) })
	if len(open) == 0 {
		open = state.Boards
	}
	return pickOne(g.historyGenerator, open).BoardID
}

func boardIsFull(state *BoardPlanState, b BoardState) bool {
	return len(b.UserIDs) == boardSeats(int(state.Width), int(state.Height))
}

func fullBoardsIn(state *BoardPlanState) []BoardState {
	return slices.DeleteFunc(slices.Clone(state.Boards), func(b BoardState) bool { return !boardIsFull(state, b) })
}

// plannedBoards runs requests through a planner, and applies each plan to a worker.
type plannedBoards struct {
	engine   *EngineClient
	planner  boardPlanner
	sponsors *heldSponsors
	recorded map[string]string // the sponsor each seated person joined with
	calls    []string
	changes  int
}

func newPlannedBoards(engine *EngineClient, policy BoardPolicy) *plannedBoards {
	h := &plannedBoards{engine: engine}
	h.planner = newBoardPlanner(engine, boardStructure, policy, func() SponsorLines {
		h.sponsors.reads = map[string]int{}
		return newCachedSponsorLines(h.sponsors, recordedIn(h.recorded))
	})
	return h
}

// start creates the structure with the boards given, or with one empty board when boards is nil.
func (h *plannedBoards) start(shape boardShape, company map[string]sponsorRow, boards *BoardPlanState) error {
	ctx := context.Background()
	if _, err := h.engine.DropStructure(ctx, boardStructure); err != nil {
		return err
	}
	h.sponsors, h.recorded, h.changes = &heldSponsors{rows: company, calls: &h.calls}, map[string]string{}, 0
	if boards != nil {
		for _, person := range seatedPeople(boards) {
			h.recorded[person] = company[person].sponsorID
		}
	}
	if err := h.engine.CreateChangeSetBoardPlan(ctx, boardStructure, shape.width, shape.height, h.planner.newID(), firstHistoryBoardAt); err != nil || boards == nil {
		return err
	}
	return restoreBoards(ctx, h.engine, boards, company)
}

// restoreBoards replaces the boards engine holds, through an edited snapshot.
func restoreBoards(ctx context.Context, engine *EngineClient, state *BoardPlanState, company map[string]sponsorRow) error {
	snap, err := engine.TakeSnapshot(ctx, boardStructure)
	if err != nil {
		return err
	}
	var data map[string]any
	if err := json.Unmarshal(snap.Data, &data); err != nil {
		return err
	}
	_, old := data["sponsor_map"]
	boards, seated, sponsors := map[string]any{}, map[string]any{}, map[string]string{}
	for _, b := range state.Boards {
		positions := make([]*string, boardSeats(int(state.Width), int(state.Height)))
		for i, person := range b.UserIDs {
			positions[i], seated[person] = &person, []string{b.BoardID}
			if old {
				seated[person] = b.BoardID
			}
			sponsors[person] = cmp.Or(company[person].sponsorID, person)
		}
		boards[b.BoardID] = map[string]any{"id": b.BoardID, "positions": positions, "created_at": b.CreatedAt,
			"seq": b.Seq, "last_activity_at": b.LastActivityAt, "parent_board_id": b.ParentBoardID}
	}
	data["boards"], data["member_boards"], data["next_board_seq"] = boards, seated, state.NextBoardSeq
	if old {
		data["sponsor_map"] = sponsors
	}
	edited, err := json.Marshal(data)
	if err != nil {
		return err
	}
	if _, err := engine.DropStructure(ctx, boardStructure); err != nil {
		return err
	}
	return engine.RestoreSnapshot(ctx, boardStructure, snap.Format, snap.TreeType, edited)
}

// run plans r and applies the plan, after a trip through JSON.
func (h *plannedBoards) run(r boardRequest) (BoardChange, error) {
	ctx := context.Background()
	h.calls = h.calls[:0]
	change, err := planBoardRequest(ctx, h.planner, r)
	if err != nil || len(change.Steps) == 0 {
		return BoardChange{}, err
	}
	saved, err := json.Marshal(change.Steps)
	if err != nil {
		return BoardChange{}, err
	}
	var steps []BoardStep
	if err := json.Unmarshal(saved, &steps); err != nil {
		return BoardChange{}, err
	}
	h.changes++
	h.record(change)
	return change, h.engine.ApplyBoardChange(ctx, boardStructure, steps, r.at, fmt.Sprintf("e-%d", h.changes))
}

// record keeps the sponsor of a joiner, and forgets whoever change leaves with no seat.
func (h *plannedBoards) record(change BoardChange) {
	if joined := change.Joined; joined != nil {
		h.recorded[joined.UserID] = ""
		if joined.SponsorID != nil {
			h.recorded[joined.UserID] = *joined.SponsorID
		}
	}
	for _, s := range change.Steps {
		if s.Kind == BoardStepUnseat {
			delete(h.recorded, s.UserID)
		}
	}
	for _, c := range change.Cycles {
		if c.Outcome == CycledMemberFinished {
			delete(h.recorded, c.UserID)
		}
	}
}

func (h *plannedBoards) state() (*BoardPlanState, error) {
	return h.engine.GetBoardPlan(context.Background(), boardStructure)
}

// fixedBoardHistory is a list of requests and the boards they have to end with.
type fixedBoardHistory struct {
	settings BoardSettings
	shape    boardShape
	company  map[int]int // each person's sponsor
	moved    map[int]int // the sponsors that change after the start
	start    []testBoard // or none, for one empty board
	requests []boardRequest
	boards   []string
	cycles   []string
}

func joins(at int64, people ...int) []boardRequest {
	var all []boardRequest
	for i, p := range people {
		all = append(all, boardRequest{op: boardJoin, people: users(p), at: at + int64(i)})
	}
	return all
}

// startBoards returns the boards the history starts from, or nil for one empty board.
func (h fixedBoardHistory) startBoards() *BoardPlanState {
	if h.start == nil {
		return nil
	}
	return boardState(h.shape.width, h.shape.height, h.start...)
}

const fullSponsorBoard = "a full sponsor board sends people to the oldest board with room"

// underOne is a company where person 1 sponsors everyone else.
func underOne() map[int]int {
	company := map[int]int{1: 0}
	for p := 2; p <= 20; p++ {
		company[p] = 1
	}
	return company
}

func fixedBoardHistories() map[string]fixedBoardHistory {
	limited := func(s BoardSettings, limit uint32) BoardSettings {
		s.MaxCascadeDepth = limit
		return s
	}
	chain := []testBoard{{0, 10, []int{1, 2}}, {1, 20, []int{4, 5}}, {2, 30, []int{6, 7}}, {3, 40, []int{8, 9}}, {4, 50, []int{10, 11}}}
	finishing := bottomBoards()
	finishing.ReEntryEnabled = false
	return map[string]fixedBoardHistory{
		"the first board fills and its top person returns": {
			bottomBoards(), boardShape{2, 1}, underOne(), nil, nil, joins(1000, 1, 2, 3),
			[]string{"#1[2 1]", "#2[3]"}, []string{"#0 1 reentered #1"}},
		"seven people on a board of two rows": {
			bottomBoards(), boardShape{2, 2}, underOne(), nil, nil, joins(1000, 1, 2, 3, 4, 5, 6, 7),
			[]string{"#1[2 4 5 1]", "#2[3 6 7]"}, []string{"#0 1 reentered #1"}},
		"four people on a board three wide": {
			bottomBoards(), boardShape{3, 1}, underOne(), nil, nil, joins(1000, 1, 2, 3, 4),
			[]string{"#1[2 1]", "#2[3]", "#3[4]"}, []string{"#0 1 reentered #1"}},
		"people finish when re-entry is off": {
			finishing, boardShape{2, 1}, underOne(), nil, nil, joins(1000, 1, 2, 3, 4, 5),
			[]string{"#2[3]", "#3[4]", "#4[5]"}, []string{"#0 1 finished", "#1 2 finished"}},
		"a joiner sits with the nearest person above who has a seat": {
			sponsorBoards(), boardShape{2, 1}, map[int]int{1: 0, 2: 1, 3: 1, 9: 3, 4: 9}, nil, nil,
			joins(1000, 1, 2, 3, 4),
			[]string{"#1[2 1]", "#2[3 4]"}, []string{"#0 1 reentered #1"}},
		"boards made later can be older": {
			bottomBoards(), boardShape{2, 1}, underOne(), nil, nil,
			slices.Concat(joins(1000, 1, 2), joins(980, 3), joins(970, 4), joins(960, 5)),
			[]string{"#5[2 1]", "#6[5]", "#4[4]", "#2[3]"}, []string{"#0 1 reentered #1", "#1 2 reentered #3", "#3 1 reentered #5"}},
		"a chain stops at a limit of one, and the next request goes on": {
			limited(bottomBoards(), 1), boardShape{2, 1}, underOne(), nil, []testBoard{{0, 10, []int{1, 2}}, {1, 20, []int{4, 5}}},
			append(joins(100, 3), boardRequest{op: boardLeave, people: users(5), at: 110}),
			[]string{"#2[2 4]", "#3[3]", "#4[]", "#5[1]"}, []string{"#0 1 reentered #1", "#1 4 reentered #2"}},
		fullSponsorBoard: {
			limited(sponsorBoards(), 1), boardShape{2, 1}, map[int]int{1: 0, 3: 1, 7: 1, 2: 7, 4: 3, 8: 3, 5: 1, 6: 1, 9: 1}, nil,
			[]testBoard{{0, 10, []int{2, 5, 6}}, {1, 20, []int{3, 7}}, {2, 30, []int{1}}, {3, 5, []int{8, 9}}}, joins(100, 4),
			[]string{"#1[3 7 2]", "#2[1 8]", "#4[5]", "#5[6]", "#6[9]", "#7[4]"},
			[]string{"#0 2 reentered #1", "#3 8 reentered #2"}},
		"a compression goes through people in the order given": {
			limited(bottomBoards(), 1), boardShape{2, 1}, underOne(), nil,
			[]testBoard{{0, 10, []int{1, 2, 3}}, {1, 20, []int{4, 5, 6}}, {2, 1, []int{7, 8}}, {3, 2, []int{10, 11}}},
			[]boardRequest{{op: boardCompress, people: users(10, 7), at: 100}},
			[]string{"#4[2]", "#5[3]", "#6[5]", "#7[6]", "#8[11]", "#9[4]", "#10[8]", "#11[1]"},
			[]string{"#0 1 reentered #2", "#1 4 reentered #3", "#3 10 reentered #4", "#2 7 reentered #4"}},
		"a chain stops at a limit of two": {
			limited(bottomBoards(), 2), boardShape{2, 1}, underOne(), nil, chain, joins(100, 3),
			[]string{"#2[6 7 4]", "#3[8 9]", "#4[10 11]", "#5[2]", "#6[3]", "#7[5]", "#8[1]"},
			[]string{"#0 1 reentered #1", "#1 4 reentered #2"}},
		"a chain stops at a limit of three": {
			limited(bottomBoards(), 3), boardShape{2, 1}, underOne(), nil, chain, joins(100, 3),
			[]string{"#3[8 9 6]", "#4[10 11]", "#5[2]", "#6[3]", "#7[5]", "#8[1]", "#9[7]", "#10[4]"},
			[]string{"#0 1 reentered #1", "#1 4 reentered #2", "#2 6 reentered #3"}},
		"a chain of five ends under a limit of ten": {
			limited(bottomBoards(), 10), boardShape{2, 1}, underOne(), nil, chain, joins(100, 3),
			[]string{"#5[2 10]", "#6[3]", "#7[5]", "#8[1]", "#9[7]", "#10[4]", "#11[9]", "#12[6]", "#13[11]", "#14[8]"},
			[]string{"#0 1 reentered #1", "#1 4 reentered #2", "#2 6 reentered #3", "#3 8 reentered #4", "#4 10 reentered #5"}},
		"a compression takes several people off": {
			bottomBoards(), boardShape{2, 1}, underOne(), nil, nil,
			append(joins(1000, 1, 2, 3), boardRequest{op: boardCompress, people: users(1, 7, 3, 1), at: 1010}),
			[]string{"#1[2]", "#2[]"}, []string{"#0 1 reentered #1"}},
	}
}

// goOnlyBoardHistories lists fixed histories for cycle one, dissolves and returning people.
func goOnlyBoardHistories() map[string]fixedBoardHistory {
	cycleOne := []boardRequest{{op: boardCycleOne, at: 100}}
	return map[string]fixedBoardHistory{
		"cycle one leaves the other full board alone": {
			settings: bottomBoards(), shape: boardShape{2, 1}, company: underOne(),
			start:    []testBoard{{0, 10, []int{1, 2, 3}}, {1, 20, []int{4, 5, 6}}},
			requests: cycleOne,
			boards:   []string{"#1[4 5 6]", "#2[2 1]", "#3[3]"}, cycles: []string{"#0 1 reentered #2"}},
		"dissolved people are seated in the same change": {
			settings: bottomBoards(), shape: boardShape{2, 1}, company: underOne(),
			start:    []testBoard{{0, 10, []int{1, 2}}, {1, 20, []int{3}}},
			requests: []boardRequest{{op: boardDissolve, boardID: numberedBoard(0), at: 100}},
			boards:   []string{"#2[1 3]", "#3[2]"}, cycles: []string{"#1 3 reentered #2"}},
		"a returning person climbs past a sponsor with no seat": {
			settings: sponsorBoards(), shape: boardShape{2, 1}, company: map[int]int{1: 0, 2: 1, 3: 2, 4: 1, 5: 1},
			start:    []testBoard{{0, 10, nil}, {1, 20, []int{3, 4, 5}}, {2, 30, []int{1}}},
			requests: cycleOne,
			boards:   []string{"#0[]", "#2[1 3]", "#3[4]", "#4[5]"}, cycles: []string{"#1 3 reentered #2"}},
		"a returning person whose sponsor changed goes to the one they joined with": {
			settings: sponsorBoards(), shape: boardShape{2, 1}, company: map[int]int{1: 0, 2: 1, 3: 1, 4: 1, 5: 1}, moved: map[int]int{3: 2},
			start:    []testBoard{{0, 10, nil}, {1, 20, []int{3, 4, 5}}, {2, 30, []int{1}}, {3, 40, []int{2}}},
			requests: cycleOne,
			boards:   []string{"#0[]", "#2[1 3]", "#3[2]", "#4[4]", "#5[5]"}, cycles: []string{"#1 3 reentered #2"}},
	}
}

// requireFixedEnd checks what a history ended with against what it has to end with.
func requireFixedEnd(t *testing.T, want fixedBoardHistory, state *BoardPlanState, cycles []string) {
	t.Helper()
	require.Equal(t, want.boards, boardLists(state))
	require.Equal(t, want.cycles, cycles)
}
