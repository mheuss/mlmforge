package networkengine

import (
	"cmp"
	"fmt"
	"slices"
)

// numberedBoard is the ID a test board with this number has. A higher number gives a lower ID.
func numberedBoard(seq int) string {
	return fmt.Sprintf("00000000-0000-4000-a000-%012d", 999_999-seq)
}

// testBoard is one board in a test's starting state. Its people are numbered.
type testBoard struct {
	seq       int
	createdAt int64
	people    []int
}

// boardState returns a plan that holds boards.
func boardState(width, height uint8, boards ...testBoard) *BoardPlanState {
	state := &BoardPlanState{Width: width, Height: height}
	for _, b := range boards {
		held := BoardState{BoardID: numberedBoard(b.seq), Seq: int64(b.seq), CreatedAt: b.createdAt, LastActivityAt: b.createdAt, UserIDs: []string{}}
		for _, p := range b.people {
			held.UserIDs = append(held.UserIDs, testUserUUID(p))
		}
		state.Boards = append(state.Boards, held)
		state.NextBoardSeq = max(state.NextBoardSeq, int64(b.seq)+1)
	}
	return state
}

func copyBoards(state *BoardPlanState) *BoardPlanState {
	out := *state
	out.Boards = slices.Clone(state.Boards)
	for i := range out.Boards {
		out.Boards[i].UserIDs = slices.Clone(out.Boards[i].UserIDs)
	}
	return &out
}

// applyBoardSteps applies steps to state, or says why one cannot be applied.
func applyBoardSteps(state *BoardPlanState, steps []BoardStep, at int64) error {
	seats := boardSeats(int(state.Width), int(state.Height))
	for i, step := range steps {
		found := slices.IndexFunc(state.Boards, func(b BoardState) bool { return b.BoardID == step.BoardID })
		if found < 0 {
			return fmt.Errorf("step %d: no board %s", i, step.BoardID)
		}
		b := &state.Boards[found]
		switch step.Kind {
		case BoardStepSeat:
			if int(*step.Position) != len(b.UserIDs) || len(b.UserIDs) == seats || slices.Contains(b.UserIDs, step.UserID) {
				return fmt.Errorf("step %d: seat %s at %d on a board that holds %v", i, step.UserID, *step.Position, b.UserIDs)
			}
			b.UserIDs, b.LastActivityAt = append(b.UserIDs, step.UserID), at
		case BoardStepUnseat:
			at0 := slices.Index(b.UserIDs, step.UserID)
			if at0 < 0 {
				return fmt.Errorf("step %d: %s is not on the board", i, step.UserID)
			}
			b.UserIDs, b.LastActivityAt = slices.Delete(b.UserIDs, at0, at0+1), at
		case BoardStepSplit:
			var moved []string
			parent := b.BoardID
			var made []BoardState
			for _, n := range step.NewBoards {
				if n.Seq != state.NextBoardSeq {
					return fmt.Errorf("step %d: new board number %d, want %d", i, n.Seq, state.NextBoardSeq)
				}
				used := func(b BoardState) bool { return b.BoardID == n.BoardID }
				if len(n.UserIDs) == 0 || slices.ContainsFunc(state.Boards, used) || slices.ContainsFunc(made, used) {
					return fmt.Errorf("step %d: new board %s holds %v, and its ID must be new", i, n.BoardID, n.UserIDs)
				}
				state.NextBoardSeq++
				moved = append(moved, n.UserIDs...)
				made = append(made, BoardState{BoardID: n.BoardID, Seq: n.Seq, ParentBoardID: &parent, CreatedAt: at, LastActivityAt: at, UserIDs: slices.Clone(n.UserIDs)})
			}
			if len(b.UserIDs) != seats || len(made) != int(state.Width) || !sameUsers(append(moved, step.CycledUserID), b.UserIDs) {
				return fmt.Errorf("step %d: split a board of %v into %v without %s", i, b.UserIDs, moved, step.CycledUserID)
			}
			state.Boards = append(slices.Delete(state.Boards, found, found+1), made...)
		case BoardStepDissolve:
			if !slices.Equal(step.UserIDs, b.UserIDs) {
				return fmt.Errorf("step %d: dissolve lists %v, the board holds %v", i, step.UserIDs, b.UserIDs)
			}
			state.Boards = slices.Delete(state.Boards, found, found+1)
		default:
			return fmt.Errorf("step %d: unknown kind %q", i, step.Kind)
		}
	}
	slices.SortFunc(state.Boards, func(a, b BoardState) int {
		return cmp.Or(cmp.Compare(a.CreatedAt, b.CreatedAt), cmp.Compare(a.Seq, b.Seq))
	})
	return nil
}

// seatedPeople lists each seat's person, in ID order.
func seatedPeople(state *BoardPlanState) []string {
	people := []string{}
	for _, b := range state.Boards {
		people = append(people, b.UserIDs...)
	}
	slices.Sort(people)
	return people
}
