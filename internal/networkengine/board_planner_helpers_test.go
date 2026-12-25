package networkengine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

const boardStructure = savedTree

// leaveCompany marks people as no longer in the sponsor tree.
func leaveCompany(rows map[string]sponsorRow, people ...int) map[string]sponsorRow {
	for _, p := range people {
		row := rows[testUserUUID(p)]
		row.inTree = false
		rows[row.userID] = row
	}
	return rows
}

// heldBoards is a board engine over a state a test can set. It notes its calls in calls.
type heldBoards struct {
	state     *BoardPlanState
	calls     *[]string
	refuse    error
	checkedAt int64 // the time the last check was given
}

func (h *heldBoards) GetBoardPlan(_ context.Context, structure string) (*BoardPlanState, error) {
	if structure != boardStructure {
		return nil, fmt.Errorf("no board plan %q", structure)
	}
	*h.calls = append(*h.calls, "read the boards")
	return copyBoards(h.state), nil
}

func (h *heldBoards) CheckBoardChange(_ context.Context, structure string, steps []BoardStep, at int64) error {
	if structure != boardStructure {
		return fmt.Errorf("no board plan %q", structure)
	}
	h.checkedAt = at
	*h.calls = append(*h.calls, "check")
	return errors.Join(h.refuse, applyBoardSteps(copyBoards(h.state), steps, at))
}

// boardRig is a planner over boards and a company a test can set.
type boardRig struct {
	planner  boardPlanner
	boards   *heldBoards
	sponsors *heldSponsors
	recorded map[string]string // the sponsor each person joined with
	calls    []string
	at       int64
}

func newBoardRig(t *testing.T, settings BoardSettings, state *BoardPlanState, company map[string]sponsorRow) *boardRig {
	t.Helper()
	r := &boardRig{at: 100, recorded: map[string]string{}}
	for person, row := range company {
		r.recorded[person] = row.sponsorID
	}
	for _, person := range seatedPeople(state) {
		r.recorded[person] = company[person].sponsorID
	}
	r.boards = &heldBoards{state: state, calls: &r.calls}
	r.sponsors = &heldSponsors{rows: company, calls: &r.calls, reads: map[string]int{}}
	r.planner = newBoardPlanner(r.boards, boardStructure, boardPolicyFor(t, settings), func() SponsorLines {
		return newCachedSponsorLines(r.sponsors, recordedIn(r.recorded))
	})
	return r
}

// boardRequest is one request to a board planner.
type boardRequest struct {
	op      string // join, leave, compress, dissolve or cycle one
	people  []string
	boardID string
	at      int64
}

func (r boardRequest) String() string {
	return fmt.Sprintf("%s %v %s at %d", r.op, r.people, r.boardID, r.at)
}

const (
	boardJoin     = "join"
	boardLeave    = "leave"
	boardCompress = "compress"
	boardDissolve = "dissolve"
	boardCycleOne = "cycle one"
)

func planBoardRequest(ctx context.Context, p boardPlanner, r boardRequest) (BoardChange, error) {
	switch r.op {
	case boardJoin:
		return p.PlanJoin(ctx, r.people[0], r.at)
	case boardLeave:
		return p.PlanLeave(ctx, r.people[0], r.at)
	case boardCompress:
		return p.PlanCompress(ctx, r.people, r.at)
	case boardDissolve:
		return p.PlanDissolve(ctx, r.boardID, r.at)
	case boardCycleOne:
		return p.PlanCycleOne(ctx, r.at)
	}
	return BoardChange{}, fmt.Errorf("unknown request %q", r.op)
}

// inNumbers writes a change against state with numbers for its boards and people.
func inNumbers(t *testing.T, state *BoardPlanState, change BoardChange) (steps, cycles []string) {
	t.Helper()
	boards := map[string]string{}
	for _, b := range state.Boards {
		boards[b.BoardID] = fmt.Sprintf("#%d", b.Seq)
	}
	for _, s := range change.Steps {
		board := boards[s.BoardID]
		switch s.Kind {
		case BoardStepSeat:
			steps = append(steps, fmt.Sprintf("seat %s on %s", person(s.UserID), board))
		case BoardStepUnseat:
			steps = append(steps, fmt.Sprintf("take %s off %s", person(s.UserID), board))
		case BoardStepDissolve:
			steps = append(steps, fmt.Sprintf("dissolve %s of %s", board, persons(s.UserIDs)))
		case BoardStepSplit:
			var made []string
			for _, n := range s.NewBoards {
				boards[n.BoardID] = fmt.Sprintf("#%d", n.Seq)
				made = append(made, boards[n.BoardID]+persons(n.UserIDs))
			}
			steps = append(steps, fmt.Sprintf("split %s without %s into %s", board, person(s.CycledUserID), strings.Join(made, " ")))
		}
	}
	for _, c := range change.Cycles {
		text := fmt.Sprintf("%s %s %s", boards[c.BoardID], person(c.UserID), c.Outcome)
		if c.ReEntryBoardID != nil {
			text += " " + boards[*c.ReEntryBoardID]
		}
		cycles = append(cycles, text)
	}
	return steps, cycles
}

func person(id string) string { return strings.TrimLeft(id[len(id)-12:], "0") }

func persons(ids []string) string {
	numbers := make([]string, 0, len(ids))
	for _, id := range ids {
		numbers = append(numbers, person(id))
	}
	return "[" + strings.Join(numbers, " ") + "]"
}

// boardLists writes each board as its number and its people, oldest first.
func boardLists(state *BoardPlanState) []string {
	var out []string
	for _, b := range state.Boards {
		out = append(out, fmt.Sprintf("#%d%s", b.Seq, persons(b.UserIDs)))
	}
	return out
}
