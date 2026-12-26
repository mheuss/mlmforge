package networkengine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/bits"
	"slices"
)

// BoardChange is one planned change to a board plan.
type BoardChange struct {
	Steps  []BoardStep
	Cycles []BoardCycle
	// Joined is set for a join.
	Joined *BoardJoined
}

// BoardCycle is one cycle of a board, and what became of its top person.
type BoardCycle struct {
	BoardID        string              `json:"board_id"`
	UserID         string              `json:"user_id"`
	Outcome        CycledMemberOutcome `json:"outcome"`
	ReEntryBoardID *string             `json:"re_entry_board_id"`
}

// BoardJoined is a joiner and their recorded sponsor, or nil for the root.
type BoardJoined struct {
	UserID    string  `json:"user_id"`
	SponsorID *string `json:"sponsor_id"`
}

// UnmarshalJSON reads a joiner, and refuses one with no sponsor_id key.
func (j *BoardJoined) UnmarshalJSON(data []byte) error {
	var sent struct {
		UserID    string              `json:"user_id"`
		SponsorID nullableKey[string] `json:"sponsor_id"`
	}
	if err := json.Unmarshal(data, &sent); err != nil {
		return err
	}
	if !sent.SponsorID.sent {
		return errors.New("joined has no sponsor_id")
	}
	*j = BoardJoined{UserID: sent.UserID, SponsorID: sent.SponsorID.value}
	return nil
}

// returnsBeforeBatch is how many cycled people a change seats again before it
// prepares for more of them in one call.
const returnsBeforeBatch = 100

// draftBoard is one board while a change is planned.
type draftBoard struct {
	id        string
	seq       int64
	createdAt int64
	people    []string // in seat order
	gone      bool
}

// byAge orders boards by created time, then by number.
func byAge(a, b *draftBoard) int {
	return cmp.Or(cmp.Compare(a.createdAt, b.createdAt), cmp.Compare(a.seq, b.seq))
}

// boardDraft is a board plan as the steps planned so far leave it.
type boardDraft struct {
	policy   BoardPolicy
	lines    SponsorLines
	newID    func() string
	at       int64
	width    int
	seats    int // on each board
	nextSeq  int64
	boards   []*draftBoard // oldest first
	seated   map[string][]*draftBoard
	bytes    int
	maxBytes int
	change   BoardChange
}

// load fills the draft with the boards in state.
func (d *boardDraft) load(state *BoardPlanState) {
	d.width, d.seats, d.nextSeq = int(state.Width), boardSeats(int(state.Width), int(state.Height)), state.NextBoardSeq
	d.seated = map[string][]*draftBoard{}
	for _, b := range state.Boards {
		d.add(&draftBoard{id: b.BoardID, seq: b.Seq, createdAt: b.CreatedAt, people: slices.Clone(b.UserIDs)})
	}
}

// boardSeats counts the seats on a board.
func boardSeats(width, height int) int {
	seats, row := 1, 1
	for range height {
		row *= width
		seats += row
	}
	return seats
}

func (d *boardDraft) add(b *draftBoard) {
	at, _ := slices.BinarySearchFunc(d.boards, b, byAge)
	d.boards = slices.Insert(d.boards, at, b)
	for _, person := range b.people {
		d.seated[person] = append(d.seated[person], b)
	}
}

func (d *boardDraft) remove(b *draftBoard) error {
	at, found := slices.BinarySearchFunc(d.boards, b, byAge)
	if !found || d.boards[at] != b {
		return fmt.Errorf("a search by created time %d and number %d did not find board %s", b.createdAt, b.seq, b.id)
	}
	b.gone = true
	d.boards = slices.Delete(d.boards, at, at+1)
	for _, person := range b.people {
		d.leave(b, person)
	}
	return nil
}

func (d *boardDraft) leave(b *draftBoard, person string) {
	left := slices.DeleteFunc(d.seated[person], func(o *draftBoard) bool { return o == b })
	if len(left) == 0 {
		delete(d.seated, person)
		return
	}
	d.seated[person] = left
}

// board returns the board with this ID, or nil.
func (d *boardDraft) board(id string) *draftBoard {
	if i := slices.IndexFunc(d.boards, func(b *draftBoard) bool { return b.id == id }); i >= 0 {
		return d.boards[i]
	}
	return nil
}

// boardsOf returns the boards person sits on, oldest first.
func (d *boardDraft) boardsOf(person string) []*draftBoard {
	return slices.SortedFunc(slices.Values(d.seated[person]), byAge)
}

func (d *boardDraft) full(b *draftBoard) bool { return len(b.people) >= d.seats }

// hasRoomFor says whether person can sit on b.
func (d *boardDraft) hasRoomFor(b *draftBoard, person string) bool {
	return !d.full(b) && !slices.Contains(d.seated[person], b)
}

// oldestWithRoom returns the oldest board person can sit on, or nil.
func (d *boardDraft) oldestWithRoom(person string) *draftBoard {
	if i := slices.IndexFunc(d.boards, func(b *draftBoard) bool { return d.hasRoomFor(b, person) }); i >= 0 {
		return d.boards[i]
	}
	return nil
}

func (d *boardDraft) fullBoards() []*draftBoard {
	var full []*draftBoard
	for _, b := range d.boards {
		if d.full(b) {
			full = append(full, b)
		}
	}
	return full
}

// cycleFullBoards cycles every board that is full now, oldest first. Each starts a new chain.
func (d *boardDraft) cycleFullBoards(ctx context.Context) error {
	for _, b := range d.fullBoards() {
		if err := d.cycle(ctx, b, 0); err != nil {
			return err
		}
	}
	return nil
}

// cycle cycles b if it is still there, full and under the cascade limit, then the boards that fills.
// depth is b's place in its chain.
func (d *boardDraft) cycle(ctx context.Context, b *draftBoard, depth uint32) error {
	if b.gone || !d.full(b) || depth >= d.policy.MaxCascadeDepth {
		return nil
	}
	cycle := BoardCycle{BoardID: b.id, UserID: b.people[0], Outcome: CycledMemberFinished}
	made, err := d.split(b)
	if err != nil {
		return err
	}
	next := made
	if d.policy.ReturnAfterCycle {
		if err := d.prepareReturns(ctx, cycle.UserID); err != nil {
			return err
		}
		seat, err := d.seat(ctx, cycle.UserID)
		if err != nil {
			return err
		}
		cycle.Outcome, cycle.ReEntryBoardID = CycledMemberReentered, &seat.id
		next = append([]*draftBoard{seat}, made...)
	}
	if err := d.count(cycle); err != nil {
		return err
	}
	d.change.Cycles = append(d.change.Cycles, cycle)
	for _, b := range next {
		if err := d.cycle(ctx, b, depth+1); err != nil {
			return err
		}
	}
	return nil
}

// prepareReturns prepares for person and for whoever is in the top two rows of a board, since they
// come off next. It does so at returnsBeforeBatch cycles, and each time that count has doubled.
func (d *boardDraft) prepareReturns(ctx context.Context, person string) error {
	batches, rest := len(d.change.Cycles)/returnsBeforeBatch, len(d.change.Cycles)%returnsBeforeBatch
	if rest != 0 || bits.OnesCount(uint(batches)) != 1 {
		return nil
	}
	next := []string{person}
	for _, b := range d.boards {
		next = append(next, b.people[:min(len(b.people), d.width+1)]...)
	}
	return d.policy.Seats.Prepare(ctx, next, d.lines)
}

// split replaces b with new boards, and leaves its top person off all of them.
func (d *boardDraft) split(b *draftBoard) ([]*draftBoard, error) {
	if err := d.remove(b); err != nil {
		return nil, err
	}
	step := BoardStep{Kind: BoardStepSplit, BoardID: b.id, CycledUserID: b.people[0]}
	var made []*draftBoard
	for _, people := range d.policy.Split(b.people, d.width) {
		n := &draftBoard{id: d.newID(), seq: d.nextSeq, createdAt: d.at, people: people}
		d.nextSeq++
		d.add(n)
		made = append(made, n)
		step.NewBoards = append(step.NewBoards, NewBoard{BoardID: n.id, Seq: n.seq, UserIDs: slices.Clone(people)})
	}
	return made, d.record(step)
}

// seat puts person on the board the policy chooses.
func (d *boardDraft) seat(ctx context.Context, person string) (*draftBoard, error) {
	b, err := d.policy.Seats.ChooseBoard(ctx, person, d, d.lines)
	if err != nil {
		return nil, err
	}
	if b == nil {
		return nil, fmt.Errorf("no board has an open seat for person %s", person)
	}
	position := uint32(len(b.people))
	b.people = append(b.people, person)
	d.seated[person] = append(d.seated[person], b)
	return b, d.record(BoardStep{Kind: BoardStepSeat, BoardID: b.id, UserID: person, Position: &position})
}

// seatAndCycle seats person, and cycles their board if that fills it.
func (d *boardDraft) seatAndCycle(ctx context.Context, person string) error {
	b, err := d.seat(ctx, person)
	if err != nil {
		return err
	}
	return d.cycle(ctx, b, 0)
}

// takeOff cycles person's board once if it is full, then takes them off every board they are on.
func (d *boardDraft) takeOff(ctx context.Context, person string) error {
	for _, b := range d.boardsOf(person) {
		if err := d.cycle(ctx, b, 0); err != nil {
			return err
		}
	}
	for _, b := range d.boardsOf(person) {
		b.people = slices.DeleteFunc(b.people, func(p string) bool { return p == person })
		d.leave(b, person)
		if err := d.record(BoardStep{Kind: BoardStepUnseat, BoardID: b.id, UserID: person}); err != nil {
			return err
		}
	}
	return nil
}

// dissolve takes b away, cycles the full boards, then seats b's people as the policy says.
func (d *boardDraft) dissolve(ctx context.Context, b *draftBoard) error {
	former := slices.Clone(b.people)
	if err := d.remove(b); err != nil {
		return err
	}
	if err := d.record(BoardStep{Kind: BoardStepDissolve, BoardID: b.id, UserIDs: former}); err != nil {
		return err
	}
	if err := d.cycleFullBoards(ctx); err != nil {
		return err
	}
	returning := d.policy.AfterDissolve(former)
	if err := d.policy.Seats.Prepare(ctx, returning, d.lines); err != nil {
		return err
	}
	for _, person := range returning {
		if err := d.seatAndCycle(ctx, person); err != nil {
			return err
		}
	}
	return nil
}

func (d *boardDraft) record(step BoardStep) error {
	if err := d.count(step); err != nil {
		return err
	}
	d.change.Steps = append(d.change.Steps, step)
	return nil
}

// count adds the size of v in JSON, and refuses a change that has grown too large.
func (d *boardDraft) count(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	d.bytes += len(raw)
	if d.bytes > d.maxBytes {
		return refusedAs(RefusalChangeTooLarge, fmt.Errorf("the change's steps and cycles take more than %d bytes", d.maxBytes))
	}
	return nil
}
