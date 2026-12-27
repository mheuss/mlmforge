package networkengine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/mlmforge/mlmforge/internal/config"
)

// boardTurn is what one side answered to a request, and what it held afterwards. Boards go by number.
type boardTurn struct {
	Code      RefusalCode
	Boards    []numberedBoardState
	NextBoard int64
	Waiting   []string // the people of a dissolved board, who have no seat yet
	Cycles    []numberedCycle
	Pay       BoardCommissionResultDTO
}

type numberedBoardState struct {
	Number, CreatedAt, LastActivityAt int64
	Parent                            *int64
	People                            []string
}

type numberedCycle struct {
	Board     int64
	Person    string
	Outcome   CycledMemberOutcome
	NewBoards []int64
	ReEntry   *int64
}

// boardTurnDifference says how the subject's turn differs from the oracle's, or returns "".
func boardTurnDifference(oracle, subject boardTurn) string {
	for _, part := range []struct {
		name            string
		oracle, subject any
	}{
		{"code", oracle.Code, subject.Code},
		{"boards", oracle.Boards, subject.Boards},
		{"next board", oracle.NextBoard, subject.NextBoard},
		{"waiting", oracle.Waiting, subject.Waiting},
		{"cycles", oracle.Cycles, subject.Cycles},
		{"pay", oracle.Pay, subject.Pay},
	} {
		if !reflect.DeepEqual(part.oracle, part.subject) {
			return fmt.Sprintf("%s:\noracle  %s\nsubject %s", part.name, inJSON(part.oracle), inJSON(part.subject))
		}
	}
	return ""
}

func inJSON(v any) string {
	out, err := json.Marshal(v)
	if err != nil {
		return err.Error()
	}
	return string(out)
}

// oracleBoardCodes gives the old ops' error codes the refusal codes the policy answers with.
var oracleBoardCodes = map[string]RefusalCode{
	"MEMBER_ALREADY_EXISTS": RefusalPersonAlreadyOnBoard,
	"MEMBER_NOT_FOUND":      RefusalPersonNotOnBoard,
	"BOARD_NOT_FOUND":       RefusalBoardNotFound,
	"BOARD_FULL":            RefusalBoardFull,
}

// boardParitySide is one worker, the cycles it has made, and the numbers of its boards.
type boardParitySide struct {
	engine    *EngineClient
	changeSet bool // whether the worker's structure takes change sets
	numbers   map[string]int64
	next      int64
	cycles    []CycleEventDTO
	paid      *BoardCommissionResultDTO // the pay for cycles, or nil when it has to be worked out
	held      *BoardPlanState           // the boards of a change-set structure, as last read
}

func (s *boardParitySide) forget() {
	s.numbers, s.next, s.cycles, s.paid, s.held = map[string]int64{}, 0, nil, nil, nil
}

// number gives a board the next number.
func (s *boardParitySide) number(boardID string) {
	s.numbers[boardID] = s.next
	s.next++
}

// boardParityRun runs one history on the old ops and on the policy.
type boardParityRun struct {
	settings        BoardSettings
	company         map[string]sponsorRow
	oracle, subject *boardParitySide
	planned         *plannedBoards
	joiner          string // the joiner of this request, until they are seated
	lastAt          int64
	ended           bool // whether a dissolve has ended the history
	reached         *reachedSituations
}

// returnsToSponsorOnly is a chooser that looks no further than the recorded
// sponsor, except for a joiner's own seat.
type returnsToSponsorOnly struct {
	seatChooser
	run *boardParityRun
}

func (c returnsToSponsorOnly) ChooseBoard(ctx context.Context, person string, boards *boardDraft, lines SponsorLines) (*draftBoard, error) {
	joining := person == c.run.joiner
	if joining {
		c.run.joiner = ""
	} else {
		lines = recordedSponsorOnly{lines}
	}
	if err := c.note(ctx, person, joining, boards, lines); err != nil {
		return nil, err
	}
	return c.seatChooser.ChooseBoard(ctx, person, boards, lines)
}

// note adds the cases this choice meets.
func (c returnsToSponsorOnly) note(ctx context.Context, person string, joining bool, boards *boardDraft, lines SponsorLines) error {
	if oldest := boards.oldestWithRoom(person); oldest != nil {
		for _, b := range boards.boards {
			if b == oldest || !boards.hasRoomFor(b, person) {
				continue
			}
			if b.seq < oldest.seq {
				c.run.reached.add("an older board has a higher number")
			}
			if b.createdAt == oldest.createdAt {
				c.run.reached.add("two boards with room share a created time")
			}
		}
	}
	if c.run.settings.ReEntryPosition != ReEntrySponsorBoard {
		return nil
	}
	found, err := lines.LinesOf(ctx, person)
	if err != nil {
		return err
	}
	who := "a returning person's"
	if joining {
		who = "a joiner's"
	}
	above, err := aboveOf(found[0])
	if err != nil {
		return err
	}
	i := slices.IndexFunc(above, func(p string) bool { return len(boards.boardsOf(p)) > 0 })
	switch {
	case i < 0:
		c.run.reached.add(who + " line holds no seat")
	case boards.full(boards.boardsOf(above[i])[0]):
		c.run.reached.add(who + " sponsor board is full")
	default:
		c.run.reached.add(who + " sponsor board has room")
	}
	if i > 0 {
		c.run.reached.add("a joiner climbs past their sponsor")
	}
	if !joining && found[0].SponsorID != c.run.company[person].sponsorID {
		c.run.reached.add("a returning person's sponsor has changed since they joined")
	}
	return nil
}

// recordedSponsorOnly is lines that end at the recorded sponsor.
type recordedSponsorOnly struct{ SponsorLines }

func (l recordedSponsorOnly) LinesOf(ctx context.Context, people ...string) ([]SponsorLine, error) {
	lines, err := l.SponsorLines.LinesOf(ctx, people...)
	for i, whole := range lines {
		lines[i].Above = func(yield func(string, error) bool) {
			for sponsor, err := range whole.Above {
				yield(sponsor, err)
				return
			}
		}
	}
	return lines, err
}

const parityBoardStructure config.PlanStructureID = "5a000000-0000-4000-8000-000000000002"

// boardParityPlan is the plan both sides pay on.
func boardParityPlan(t *testing.T) json.RawMessage {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(contractFixtureDir, "board_calculate_commissions.json"))
	require.NoError(t, err)
	var fixture struct {
		SetupRaw []string `json:"setup_raw"`
	}
	require.NoError(t, json.Unmarshal(data, &fixture))
	var load struct {
		Op     string          `json:"op"`
		Params json.RawMessage `json:"params"`
	}
	require.NoError(t, json.Unmarshal([]byte(fixture.SetupRaw[0]), &load))
	require.Equal(t, "load_plan", load.Op)
	return load.Params
}

// newBoardParityRun returns a run on two new workers. wrong replaces parts of the subject's policy when it is not nil.
func newBoardParityRun(t *testing.T, settings BoardSettings, reached *reachedSituations, wrong func(*BoardPolicy)) *boardParityRun {
	t.Helper()
	plan := boardParityPlan(t)
	worker := func() *EngineClient {
		engine := startWorker(t)
		require.NoError(t, engine.LoadPlan(context.Background(), plan))
		return engine
	}
	policy := boardPolicyFor(t, settings)
	if wrong != nil {
		wrong(&policy)
	}
	p := &boardParityRun{settings: settings, reached: reached, oracle: &boardParitySide{engine: worker()}, subject: &boardParitySide{engine: worker(), changeSet: true}}
	policy.Seats = returnsToSponsorOnly{policy.Seats, p}
	// Seat nobody, so that the comparison stops at the dissolve itself.
	policy.AfterDissolve = func([]string) []string { return nil }
	p.planned = newPlannedBoards(p.subject.engine, policy)
	return p
}

// start begins a history with the boards given on each side, or with one empty board when boards is nil.
func (p *boardParityRun) start(shape boardShape, company map[string]sponsorRow, boards *BoardPlanState) error {
	ctx := context.Background()
	if _, err := p.oracle.engine.DropStructure(ctx, boardStructure); err != nil {
		return err
	}
	if err := p.oracle.engine.callConfirmed(ctx, "create_board_plan", "created", map[string]any{
		"structure": boardStructure, "width": shape.width, "height": shape.height, "timestamp": firstHistoryBoardAt,
		"config": map[string]any{
			"cycle_commission": 500.0, "re_entry_enabled": p.settings.ReEntryEnabled, "re_entry_position": p.settings.ReEntryPosition,
			"max_cycles_per_period": 3, "max_cascade_depth": p.settings.MaxCascadeDepth, "stall_threshold_periods": 3, "inactive_compression": false,
		},
	}); err != nil {
		return err
	}
	if err := p.planned.start(shape, company, boards); err != nil {
		return err
	}
	p.company, p.ended, p.lastAt = company, false, firstHistoryBoardAt
	p.oracle.forget()
	p.subject.forget()
	state, err := p.planned.state()
	if err != nil {
		return err
	}
	p.subject.held = state
	if boards != nil {
		for _, b := range boards.Boards {
			p.oracle.number(b.BoardID)
			p.subject.number(b.BoardID)
		}
		return restoreBoards(ctx, p.oracle.engine, boards, company)
	}
	held, err := p.oracle.engine.BoardListBoards(ctx, boardStructure)
	if err != nil {
		return err
	}
	if len(held) != 1 || len(state.Boards) != 1 {
		return fmt.Errorf("a new structure holds %d boards on the oracle and %d on the subject", len(held), len(state.Boards))
	}
	p.oracle.number(held[0].ID)
	p.subject.number(state.Boards[0].BoardID)
	return nil
}

// step runs r on both sides, and returns how they differ, or "".
func (p *boardParityRun) step(r boardRequest) (string, error) {
	before := p.subject.held
	oracle, err := p.oracleTurn(before, r)
	if err != nil {
		return "", err
	}
	p.joiner = ""
	if r.op == boardJoin {
		p.joiner = uuidKey(r.people[0])
	}
	change, refused := p.planned.run(r)
	subject, err := p.subjectTurn(change, refused)
	if err != nil {
		return "", err
	}
	if d := boardTurnDifference(oracle, subject); d != "" {
		return d, nil
	}
	if subject.Code != "" {
		p.reached.add(string(subject.Code))
		return "", nil
	}
	p.reached.add(p.situations(before, r, change, subject)...)
	p.ended, p.lastAt = r.op == boardDissolve, r.at
	return "", nil
}

// oracleTurn runs r with the old ops.
func (p *boardParityRun) oracleTurn(before *BoardPlanState, r boardRequest) (boardTurn, error) {
	ctx := context.Background()
	engine := p.oracle.engine
	var events *[]CycleEventDTO
	var err error
	switch r.op {
	case boardJoin:
		sponsor, upline := p.sponsorLine(uuidKey(r.people[0]))
		var got *BoardAddMemberResultDTO
		if got, err = engine.BoardAddMember(ctx, boardStructure, r.people[0], sponsor, upline, r.at); err == nil {
			events = got.CycleEvents
		}
	case boardLeave:
		var got *BoardRemoveMemberResultDTO
		if got, err = engine.BoardRemoveMember(ctx, boardStructure, r.people[0], r.at); err == nil {
			events = got.CycleEvents
		}
	case boardCompress:
		var got *CompressionResultDTO
		if got, err = engine.BoardCompressInactive(ctx, boardStructure, r.people, r.at); err == nil {
			events = got.CycleEvents
		}
	case boardDissolve:
		if len(before.Boards) == 1 && len(fullBoardsIn(before)) == 0 && uuidKey(r.boardID) == before.Boards[0].BoardID {
			// Answer as the policy has to, without running the op.
			return p.oracle.turn(RefusalLastBoard, nil)
		}
		var got *DissolutionResultDTO
		if got, err = engine.BoardDissolve(ctx, boardStructure, p.oracleBoard(r.boardID), r.at); err == nil {
			events = got.CycleEvents
		}
	default:
		return boardTurn{}, fmt.Errorf("the old ops have no %q", r.op)
	}
	if err != nil {
		var refused *EngineError
		if errors.As(err, &refused) && oracleBoardCodes[refused.Code] != "" {
			return p.oracle.turn(oracleBoardCodes[refused.Code], nil)
		}
		return boardTurn{}, fmt.Errorf("the oracle failed: %w", err)
	}
	return p.oracle.turn("", *events)
}

// sponsorLine returns the recorded sponsor and everyone above them. The root is its own sponsor.
func (p *boardParityRun) sponsorLine(person string) (string, []string) {
	sponsor := p.company[person].sponsorID
	if sponsor == "" {
		return person, nil
	}
	var upline []string
	for above := p.company[sponsor].sponsorID; above != ""; above = p.company[above].sponsorID {
		upline = append(upline, above)
	}
	return sponsor, upline
}

// oracleBoard returns the oracle's ID for the subject's board.
func (p *boardParityRun) oracleBoard(subjectID string) string {
	number, known := p.subject.numbers[uuidKey(subjectID)]
	for id, n := range p.oracle.numbers {
		if known && n == number {
			return id
		}
	}
	return subjectID
}

// subjectTurn reads the subject's answer.
func (p *boardParityRun) subjectTurn(change BoardChange, refused error) (boardTurn, error) {
	code, err := codeOf(refused)
	if err != nil {
		return boardTurn{}, err
	}
	made := map[string][]string{}
	var waiting []string
	for _, s := range change.Steps {
		if s.Kind == BoardStepDissolve {
			waiting = s.UserIDs
		}
		for _, n := range s.NewBoards {
			made[s.BoardID] = append(made[s.BoardID], n.BoardID)
		}
	}
	var events []CycleEventDTO
	for _, c := range change.Cycles {
		events = append(events, CycleEventDTO{BoardID: c.BoardID, CycledMember: c.UserID, NewBoards: made[c.BoardID],
			ReEntryBoard: c.ReEntryBoardID, CycledMemberOutcome: c.Outcome})
	}
	turn, err := p.subject.turn(code, events)
	if len(waiting) > 0 {
		turn.Waiting = waiting
	}
	return turn, err
}

// turn returns what the side holds after a request, and the pay for every cycle so far.
func (s *boardParitySide) turn(code RefusalCode, events []CycleEventDTO) (boardTurn, error) {
	turn := boardTurn{Code: code}
	for _, e := range events {
		for _, id := range e.NewBoards {
			s.number(id)
		}
	}
	for _, e := range events {
		cycle := numberedCycle{Board: s.numbers[e.BoardID], Person: e.CycledMember, Outcome: e.CycledMemberOutcome, ReEntry: s.numberOf(e.ReEntryBoard)}
		for _, id := range e.NewBoards {
			cycle.NewBoards = append(cycle.NewBoards, s.numbers[id])
		}
		turn.Cycles = append(turn.Cycles, cycle)
	}
	if len(events) > 0 {
		s.cycles, s.paid = append(s.cycles, events...), nil
	}
	if err := s.readBoards(&turn); err != nil {
		return boardTurn{}, err
	}
	if s.paid == nil {
		pay, err := s.pay()
		if err != nil {
			return boardTurn{}, err
		}
		s.paid = &pay
	}
	if len(s.paid.Earnings) != len(s.cycles) {
		return boardTurn{}, fmt.Errorf("the pay has %d earnings for %d cycles", len(s.paid.Earnings), len(s.cycles))
	}
	turn.Pay = *s.paid
	return turn, nil
}

func (s *boardParitySide) numberOf(boardID *string) *int64 {
	if boardID == nil {
		return nil
	}
	n, known := s.numbers[*boardID]
	if !known {
		n = -1
	}
	return &n
}

func (s *boardParitySide) readBoards(turn *boardTurn) error {
	if s.changeSet {
		return s.readChangeSetBoards(turn)
	}
	snap, err := s.engine.TakeSnapshot(context.Background(), boardStructure)
	if err != nil {
		return err
	}
	var held struct {
		Boards map[string]struct {
			Positions      []*string `json:"positions"`
			CreatedAt      int64     `json:"created_at"`
			Seq            int64     `json:"seq"`
			LastActivityAt int64     `json:"last_activity_at"`
			ParentBoardID  *string   `json:"parent_board_id"`
		} `json:"boards"`
		Displaced []string `json:"displaced_members"`
		Next      int64    `json:"next_board_seq"`
	}
	if err := json.Unmarshal(snap.Data, &held); err != nil {
		return err
	}
	for id, b := range held.Boards {
		people := []string{}
		for i, p := range b.Positions {
			if p == nil {
				continue
			}
			if i != len(people) {
				return fmt.Errorf("board %s has a gap before seat %d", id, i)
			}
			people = append(people, *p)
		}
		if err := s.addBoard(turn, id, BoardState{Seq: b.Seq, ParentBoardID: b.ParentBoardID, CreatedAt: b.CreatedAt, LastActivityAt: b.LastActivityAt, UserIDs: people}); err != nil {
			return err
		}
	}
	slices.SortFunc(turn.Boards, func(a, b numberedBoardState) int {
		return cmp.Or(cmp.Compare(a.CreatedAt, b.CreatedAt), cmp.Compare(a.Number, b.Number))
	})
	if len(held.Displaced) > 0 {
		turn.Waiting = held.Displaced
	}
	return s.endBoards(turn, held.Next)
}

func (s *boardParitySide) readChangeSetBoards(turn *boardTurn) error {
	state, err := s.engine.GetBoardPlan(context.Background(), boardStructure)
	if err != nil {
		return err
	}
	for _, b := range state.Boards {
		if err := s.addBoard(turn, b.BoardID, b); err != nil {
			return err
		}
	}
	s.held = state
	return s.endBoards(turn, state.NextBoardSeq)
}

func (s *boardParitySide) addBoard(turn *boardTurn, id string, b BoardState) error {
	if n, known := s.numbers[id]; !known || n != b.Seq {
		return fmt.Errorf("board %s has number %d, and its cycles give it %d (known: %t)", id, b.Seq, n, known)
	}
	turn.Boards = append(turn.Boards, numberedBoardState{Number: b.Seq, CreatedAt: b.CreatedAt, LastActivityAt: b.LastActivityAt,
		Parent: s.numberOf(b.ParentBoardID), People: b.UserIDs})
	return nil
}

// endBoards keeps the next board number, and checks it against the cycles.
func (s *boardParitySide) endBoards(turn *boardTurn, next int64) error {
	turn.NextBoard = next
	if next != s.next {
		return fmt.Errorf("the next board number is %d, and the cycles give %d", next, s.next)
	}
	return nil
}

// pay pays for every cycle so far. Earnings name boards by number.
func (s *boardParitySide) pay() (BoardCommissionResultDTO, error) {
	structures, err := NewResolvedStructures(ResolvedStructure{PlanID: parityBoardStructure, Name: "BoardTest", SavedID: uuid.MustParse(boardStructure), SavedKind: SavedBoard})
	if err != nil {
		return BoardCommissionResultDTO{}, err
	}
	cycles := make([]SavedBoardCycle, 0, len(s.cycles))
	for _, c := range s.cycles {
		cycles = append(cycles, SavedBoardCycle{StructureID: uuid.MustParse(boardStructure), CycleEventDTO: c})
	}
	pay, err := s.engine.CalculateBoardCommissions(context.Background(), structures, parityBoardStructure, CalculateBoardCommissionsRequest{CycleEvents: cycles})
	if err != nil {
		return BoardCommissionResultDTO{}, err
	}
	for i := range pay.Earnings {
		pay.Earnings[i].BoardID = fmt.Sprintf("#%d", *s.numberOf(&pay.Earnings[i].BoardID))
	}
	return *pay, nil
}

// boardParitySituations are the cases the histories have to reach.
var boardParitySituations = []string{
	"the root joins", "a join cycles a board", "a full board cycles before a join",
	"a request leaves a board full at a limit of 1", "a request leaves a board full at a limit of 2",
	"a request leaves a board full at a limit of 3", "a chain goes past three cycles at a limit of 10",
	"one request cycles three boards", "a person returns to a board their own split made", "a person finishes",
	"a leaver's full board cycles", "a leaver finishes first", "a leaver's board cycles again after the full boards",
	"a compression skips someone", "a compression takes off two people", "a compression changes nothing",
	"a dissolve cycles a full board", "a dissolve cycles nothing", "an ID in upper case", "a time before the last one",
	"two boards with room share a created time", "an older board has a higher number",
	"a joiner's line holds no seat", "a joiner's sponsor board is full", "a joiner's sponsor board has room", "a joiner climbs past their sponsor",
	"a returning person's line holds no seat", "a returning person's sponsor board is full", "a returning person's sponsor board has room",
	"a returning person's sponsor has changed since they joined",
	"somebody is paid", "somebody reaches the pay cap",
	"person_already_on_board", "person_not_on_board", "board_not_found", "board_full", "last_board",
}

// longestChain counts the most cycles in a row where the person each one cycled fills the next board to cycle.
func longestChain(steps []BoardStep) int {
	longest, chain, cycled := 0, 0, ""
	for i, s := range steps {
		if s.Kind != BoardStepSplit {
			continue
		}
		if i > 0 && steps[i-1].Kind == BoardStepSeat && steps[i-1].UserID == cycled && steps[i-1].BoardID == s.BoardID {
			chain++
		} else {
			chain = 1
		}
		cycled = s.CycledUserID
		longest = max(longest, chain)
	}
	return longest
}

// situations names the cases an accepted request met.
func (p *boardParityRun) situations(before *BoardPlanState, r boardRequest, change BoardChange, after boardTurn) []string {
	var met []string
	note := func(name string, is bool) {
		if is {
			met = append(met, name)
		}
	}
	full := fullBoardsIn(before)
	cycles := len(change.Cycles)
	taken := 0
	for _, s := range change.Steps {
		if s.Kind == BoardStepUnseat {
			taken++
		}
	}
	seats := boardSeats(int(before.Width), int(before.Height))
	note(fmt.Sprintf("a request leaves a board full at a limit of %d", p.settings.MaxCascadeDepth), slices.ContainsFunc(after.Boards, func(b numberedBoardState) bool { return len(b.People) == seats }))
	note("one request cycles three boards", cycles >= 3)
	note(fmt.Sprintf("a chain goes past three cycles at a limit of %d", p.settings.MaxCascadeDepth), longestChain(change.Steps) > 3)
	for _, c := range after.Cycles {
		note("a person finishes", c.Outcome == CycledMemberFinished)
		note("a person returns to a board their own split made", c.ReEntry != nil && slices.Contains(c.NewBoards, *c.ReEntry))
	}
	note("an ID in upper case", slices.ContainsFunc(append(r.people, r.boardID), func(id string) bool { return id != "" && uuidKey(id) != id }))
	note("a time before the last one", r.at < p.lastAt)
	note("somebody is paid", len(after.Pay.Earnings) > 0)
	note("somebody reaches the pay cap", slices.ContainsFunc(after.Pay.Earnings, func(e BoardCycleEarningDTO) bool { return e.Capped }))
	seated := seatedPeople(before)
	switch r.op {
	case boardJoin:
		note("the root joins", p.company[uuidKey(r.people[0])].sponsorID == "")
		note("a join cycles a board", cycles > 0)
		note("a full board cycles before a join", len(full) > 0)
	case boardLeave:
		note("a leaver's full board cycles", slices.ContainsFunc(full, func(b BoardState) bool { return slices.Contains(b.UserIDs, uuidKey(r.people[0])) }))
		note("a leaver finishes first", taken == 0)
		note("a leaver's board cycles again after the full boards", p.settings.MaxCascadeDepth == 1 && cycles > len(full))
	case boardCompress:
		note("a compression skips someone", slices.ContainsFunc(r.people, func(id string) bool { return !slices.Contains(seated, uuidKey(id)) }))
		note("a compression takes off two people", taken >= 2)
		note("a compression changes nothing", len(change.Steps) == 0)
	case boardDissolve:
		note("a dissolve cycles a full board", cycles > 0)
		note("a dissolve cycles nothing", cycles == 0)
	}
	return met
}

// history runs one seeded history, whose last request is a dissolve, and returns the first difference, or "".
func (p *boardParityRun) history(seed, variant uint64) (string, error) {
	g := newBoardGenerator(seed, variant)
	shape, boards, requests := g.startOf(seed)
	if err := p.start(shape, g.company, boards); err != nil {
		return "", err
	}
	for i := 0; i <= requests && !p.ended; i++ {
		state := p.subject.held
		r := g.next(state)
		if i == requests || i > requests/2 && len(fullBoardsIn(state)) > 0 && g.chance(10) {
			r = boardRequest{op: boardDissolve, boardID: g.openBoard(state), at: r.at}
		}
		d, err := p.step(r)
		at := fmt.Sprintf("seed %d, request %d (%s)", seed, i, r)
		if err != nil {
			return "", fmt.Errorf("%s: %w", at, err)
		}
		if d != "" {
			return at + ": " + d, nil
		}
	}
	return "", nil
}
