package networkengine

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestResolveBoardPolicy(t *testing.T) {
	policy := boardPolicyFor(t, BoardSettings{ReEntryEnabled: true, ReEntryPosition: ReEntryBottom, MaxCascadeDepth: 7})
	require.Equal(t, "v1", policy.Name)
	require.Equal(t, oldestBoard{}, policy.Seats)
	require.True(t, policy.ReturnAfterCycle)
	require.Equal(t, uint32(7), policy.MaxCascadeDepth)

	policy = boardPolicyFor(t, BoardSettings{ReEntryPosition: ReEntrySponsorBoard, MaxCascadeDepth: 1})
	require.Equal(t, sponsorBoard{}, policy.Seats)
	require.False(t, policy.ReturnAfterCycle)

	_, err := resolveBoardPolicy(BoardSettings{ReEntryPosition: "top", MaxCascadeDepth: 1})
	require.EqualError(t, err, `board settings: re-entry position "top" is unknown`)
	_, err = resolveBoardPolicy(BoardSettings{ReEntryPosition: ReEntryBottom})
	require.EqualError(t, err, "board settings: the cascade limit is 0")
}

func TestSplitUnderTheTop(t *testing.T) {
	for name, tc := range map[string]struct {
		width, height int
		want          [][]int
	}{
		"2 wide, 1 high": {2, 1, [][]int{{2}, {3}}},
		"2 wide, 2 high": {2, 2, [][]int{{2, 4, 5}, {3, 6, 7}}},
		"2 wide, 3 high": {2, 3, [][]int{{2, 4, 5, 8, 9, 10, 11}, {3, 6, 7, 12, 13, 14, 15}}},
		"3 wide, 2 high": {3, 2, [][]int{{2, 5, 6, 7}, {3, 8, 9, 10}, {4, 11, 12, 13}}},
	} {
		t.Run(name, func(t *testing.T) {
			var people []string
			for i := range boardSeats(tc.width, tc.height) {
				people = append(people, testUserUUID(i+1))
			}
			var want [][]string
			for _, board := range tc.want {
				want = append(want, users(board...))
			}
			require.Equal(t, want, splitUnderTheTop(people, tc.width))
		})
	}
}

func TestSplitUnderTheTop_EveryShape(t *testing.T) {
	for width := 2; width <= 5; width++ {
		for height := 1; height <= 4; height++ {
			t.Run(fmt.Sprintf("%d wide, %d high", width, height), func(t *testing.T) {
				people := make([]string, boardSeats(width, height))
				for i := range people {
					people[i] = testUserUUID(i + 1)
				}
				var want [][]string
				for top := 1; top <= width; top++ {
					var board []string
					// Each pass takes the people in one row who are under this top.
					for first, count := top, 1; first < len(people); first, count = first*width+1, count*width {
						board = append(board, people[first:first+count]...)
					}
					want = append(want, board)
				}
				require.Equal(t, want, splitUnderTheTop(people, width))
			})
		}
	}
}

func TestBoardSeats(t *testing.T) {
	require.Equal(t, 3, boardSeats(2, 1))
	require.Equal(t, 13, boardSeats(3, 2))
	require.Equal(t, 781, boardSeats(5, 4))
}

func TestChooseBoard(t *testing.T) {
	company := sponsoredBy(map[int]int{1: 0, 2: 1, 3: 2, 4: 3})
	for name, tc := range map[string]struct {
		seats  seatChooser
		boards []testBoard
		want   string // "" for no board
	}{
		"the oldest board by created time, not by number": {oldestBoard{},
			[]testBoard{{0, 30, nil}, {1, 20, nil}, {2, 40, nil}}, numberedBoard(1)},
		"boards created at one time go by number": {oldestBoard{},
			[]testBoard{{2, 20, nil}, {1, 20, nil}, {3, 20, nil}}, numberedBoard(1)},
		"a full board is passed over": {oldestBoard{},
			[]testBoard{{0, 10, []int{5, 6, 7}}, {1, 20, nil}}, numberedBoard(1)},
		"no board has room": {oldestBoard{}, []testBoard{{0, 10, []int{5, 6, 7}}}, ""},
		"a board the person is on is passed over": {oldestBoard{},
			[]testBoard{{0, 10, []int{4}}, {1, 20, nil}}, numberedBoard(1)},
		"bottom does not look at the sponsor": {oldestBoard{},
			[]testBoard{{0, 10, nil}, {1, 20, []int{3}}}, numberedBoard(0)},

		"the sponsor's board": {sponsorBoard{},
			[]testBoard{{0, 10, nil}, {1, 20, []int{2}}, {2, 30, []int{3}}}, numberedBoard(2)},
		"the nearest person above who has a seat": {sponsorBoard{},
			[]testBoard{{0, 10, nil}, {1, 20, []int{1}}, {2, 30, []int{2}}}, numberedBoard(2)},
		"a full sponsor board sends them to the oldest board, not further up": {sponsorBoard{},
			[]testBoard{{0, 10, nil}, {1, 20, []int{2}}, {2, 30, []int{3, 5, 6}}}, numberedBoard(0)},
		"nobody above has a seat": {sponsorBoard{},
			[]testBoard{{0, 30, []int{5}}, {1, 20, []int{6}}}, numberedBoard(1)},
		"the sponsor's oldest board with room": {sponsorBoard{},
			[]testBoard{{0, 10, nil}, {1, 20, []int{3, 5, 6}}, {2, 40, []int{3}}, {3, 30, []int{3}}}, numberedBoard(3)},
		"the sponsor's board the person is already on is passed over": {sponsorBoard{},
			[]testBoard{{0, 10, nil}, {1, 20, []int{3, 4}}, {2, 30, []int{3}}}, numberedBoard(2)},
	} {
		t.Run(name, func(t *testing.T) {
			d := &boardDraft{}
			d.load(boardState(2, 1, tc.boards...))
			var calls []string
			lines := newCachedSponsorLines(&heldSponsors{rows: company, calls: &calls, reads: map[string]int{}}, recordedIn(map[string]string{testUserUUID(4): company[testUserUUID(4)].sponsorID}))
			got, err := tc.seats.ChooseBoard(context.Background(), testUserUUID(4), d, lines)
			require.NoError(t, err)
			if tc.want == "" {
				require.Nil(t, got)
				return
			}
			require.NotNil(t, got)
			require.Equal(t, tc.want, got.id)
		})
	}
}

func TestChooseBoard_ALineThatLoops(t *testing.T) {
	company := sponsoredBy(map[int]int{4: 5, 5: 6, 6: 5})
	choose := func(boards ...testBoard) (*draftBoard, error) {
		d := &boardDraft{}
		d.load(boardState(2, 1, boards...))
		var calls []string
		lines := newCachedSponsorLines(&heldSponsors{rows: company, calls: &calls, reads: map[string]int{}}, recordedIn(map[string]string{testUserUUID(4): testUserUUID(5)}))
		return sponsorBoard{}.ChooseBoard(context.Background(), testUserUUID(4), d, lines)
	}

	got, err := choose(testBoard{0, 10, nil})
	require.EqualError(t, err, "the sponsor line of "+testUserUUID(4)+" reaches "+testUserUUID(5)+" twice")
	require.Nil(t, got)

	got, err = choose(testBoard{0, 10, nil}, testBoard{1, 20, []int{6}})
	require.NoError(t, err, "expected the climb to stop at the person with a seat")
	require.Equal(t, numberedBoard(1), got.id)
}

func bottomBoards() BoardSettings {
	return BoardSettings{ReEntryEnabled: true, ReEntryPosition: ReEntryBottom, MaxCascadeDepth: 10}
}

func sponsorBoards() BoardSettings {
	return BoardSettings{ReEntryEnabled: true, ReEntryPosition: ReEntrySponsorBoard, MaxCascadeDepth: 10}
}

func boardPolicyFor(t *testing.T, s BoardSettings) BoardPolicy {
	t.Helper()
	policy, err := resolveBoardPolicy(s)
	require.NoError(t, err)
	return policy
}
