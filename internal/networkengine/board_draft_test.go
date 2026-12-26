package networkengine

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// draftOf holds empty boards, each given as its created time and number.
func draftOf(boards ...[2]int64) (*boardDraft, []*draftBoard) {
	d := &boardDraft{seated: map[string][]*draftBoard{}}
	var made []*draftBoard
	for _, b := range boards {
		made = append(made, &draftBoard{id: numberedBoard(int(b[1])), createdAt: b[0], seq: b[1]})
		d.add(made[len(made)-1])
	}
	return d, made
}

func numbersOf(d *boardDraft) []int64 {
	numbers := []int64{}
	for _, b := range d.boards {
		numbers = append(numbers, b.seq)
	}
	return numbers
}

func TestBoardDraft_RemovesTheBoardItIsGiven(t *testing.T) {
	for name, tc := range map[string]struct {
		boards [][2]int64
		order  []int64
	}{
		"boards in order":              {[][2]int64{{10, 0}, {20, 1}, {30, 2}, {40, 3}}, []int64{0, 1, 2, 3}},
		"a clock that stepped back":    {[][2]int64{{30, 0}, {30, 1}, {10, 2}, {20, 3}}, []int64{2, 3, 0, 1}},
		"boards of the same second":    {[][2]int64{{10, 0}, {10, 1}, {10, 2}, {10, 3}}, []int64{0, 1, 2, 3}},
		"numbers added out of order":   {[][2]int64{{10, 3}, {10, 1}, {10, 0}, {10, 2}}, []int64{0, 1, 2, 3}},
		"a new board before old ones":  {[][2]int64{{20, 0}, {20, 1}, {20, 2}, {10, 3}}, []int64{3, 0, 1, 2}},
		"one board, and none after it": {[][2]int64{{10, 0}}, []int64{0}},
	} {
		for i, given := range tc.boards {
			t.Run(fmt.Sprintf("%s, number %d", name, given[1]), func(t *testing.T) {
				d, boards := draftOf(tc.boards...)
				require.Equal(t, tc.order, numbersOf(d))

				require.NoError(t, d.remove(boards[i]))

				left := []int64{}
				for _, number := range tc.order {
					if number != given[1] {
						left = append(left, number)
					}
				}
				require.Equal(t, left, numbersOf(d))
				require.True(t, boards[i].gone)
			})
		}
	}
}

func TestBoardDraft_RefusesToRemoveABoardItDoesNotHold(t *testing.T) {
	for name, stranger := range map[string]*draftBoard{
		"no board has its place":         {id: numberedBoard(9), createdAt: 15, seq: 9},
		"it sorts after every board":     {id: numberedBoard(9), createdAt: 90, seq: 9},
		"another board has its place":    {id: numberedBoard(9), createdAt: 20, seq: 1},
		"a copy of a board it does hold": {id: numberedBoard(1), createdAt: 20, seq: 1},
	} {
		t.Run(name, func(t *testing.T) {
			d, boards := draftOf([2]int64{10, 0}, [2]int64{20, 1})
			boards[1].people = users(1)
			d.seated[testUserUUID(1)] = []*draftBoard{boards[1]}
			stranger.people = users(1)

			err := d.remove(stranger)

			require.ErrorContains(t, err, fmt.Sprintf("a search by created time %d and number %d did not find board %s", stranger.createdAt, stranger.seq, stranger.id))
			require.Equal(t, []int64{0, 1}, numbersOf(d))
			require.False(t, stranger.gone)
			require.Equal(t, []*draftBoard{boards[1]}, d.seated[testUserUUID(1)])
		})
	}
}

func TestBoardDraft_ASplitOrDissolveStopsWhenTheBoardIsNotHeld(t *testing.T) {
	ctx := context.Background()
	for name, change := range map[string]func(d *boardDraft, b *draftBoard) error{
		"a split":    func(d *boardDraft, b *draftBoard) error { _, err := d.split(b); return err },
		"a dissolve": func(d *boardDraft, b *draftBoard) error { return d.dissolve(ctx, b) },
	} {
		t.Run(name, func(t *testing.T) {
			d, _ := draftOf([2]int64{10, 0}, [2]int64{20, 1})
			d.policy, d.width, d.seats, d.nextSeq, d.newID, d.maxBytes = boardPolicyFor(t, bottomBoards()), 2, 3, 2, uuid.NewString, maxBoardChangeBytes

			err := change(d, &draftBoard{id: numberedBoard(9), createdAt: 20, seq: 1, people: users(1, 2, 3)})

			require.ErrorContains(t, err, "did not find board "+numberedBoard(9))
			require.Empty(t, d.change.Steps)
			require.Equal(t, []int64{0, 1}, numbersOf(d))
		})
	}
}
