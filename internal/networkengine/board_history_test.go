package networkengine

import (
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBoardHistories_EndWithTheExpectedBoards(t *testing.T) {
	findWorkerBinary(t)
	for name, tc := range fixedBoardHistories() {
		t.Run(name, func(t *testing.T) {
			h := newPlannedBoards(startWorker(t), boardPolicyFor(t, tc.settings))
			require.NoError(t, h.start(tc.shape, sponsoredBy(tc.company), tc.startBoards()))
			names := map[string]string{}
			var cycles []string
			for _, r := range tc.requests {
				before, err := h.state()
				require.NoError(t, err)
				for _, b := range before.Boards {
					names[b.BoardID] = fmt.Sprintf("#%d", b.Seq)
				}
				change, err := h.run(r)
				require.NoError(t, err, "%s", r)
				_, made := inNumbers(t, before, change)
				cycles = append(cycles, made...)
			}
			state, err := h.state()
			require.NoError(t, err)
			requireFixedEnd(t, tc, state, cycles)
		})
	}
}

// The rules a random history has to keep, whatever the settings.
func TestBoardHistories_KeepEveryoneSeatedOnce(t *testing.T) {
	findWorkerBinary(t)
	const seeds = 320
	reached := &reachedSituations{}
	t.Run("histories", func(t *testing.T) {
		for variant, settings := range everyBoardSettings() {
			t.Run(fmt.Sprintf("%+v", settings), func(t *testing.T) {
				t.Parallel()
				h := newPlannedBoards(startWorker(t), boardPolicyFor(t, settings))
				for seed := range uint64(seeds) {
					g := newBoardGenerator(seed, uint64(variant))
					shape, boards, requests := g.startOf(seed)
					require.NoError(t, h.start(shape, g.company, boards))
					state, err := h.state()
					require.NoError(t, err)
					ids := map[string]bool{}
					for i := range requests {
						r := g.next(state)
						switch {
						case len(state.Boards) > 1 && g.chance(8):
							r = boardRequest{op: boardDissolve, boardID: g.openBoard(state), at: r.at}
						case len(fullBoardsIn(state)) > 0 && g.chance(30), g.chance(2):
							r = boardRequest{op: boardCycleOne, at: r.at}
						}
						if g.chance(5) {
							leaver := g.company[pickOne(g.historyGenerator, g.people[1:])]
							leaver.inTree = !leaver.inTree
							g.company[leaver.userID] = leaver
						}
						at := fmt.Sprintf("seed %d, request %d (%s)", seed, i, r)
						change, err := h.run(r)
						code, fault := codeOf(err)
						require.NoError(t, fault, at)
						after, err := h.state()
						require.NoError(t, err, at)
						if code != "" {
							reached.add(r.op + " " + string(code))
							require.Equal(t, state, after, at)
							continue
						}
						reached.add(r.op)
						want := copyBoards(state)
						require.NoError(t, applyBoardSteps(want, change.Steps, r.at), at)
						require.Equal(t, want, after, at)
						require.Equal(t, seatedAfter(state, r, change), seatedPeople(after), at)
						require.Less(t, len(fullBoardsIn(after)), len(after.Boards), "no board has an open seat: %s", at)
						for _, s := range change.Steps {
							for _, n := range s.NewBoards {
								require.False(t, ids[n.BoardID], "board ID %s was used before: %s", n.BoardID, at)
								ids[n.BoardID] = true
							}
						}
						for person, times := range h.sponsors.reads {
							require.Equal(t, 1, times, "reads of %s: %s", person, at)
						}
						state = after
					}
				}
			})
		}
	})
	if !t.Failed() {
		require.Empty(t, reached.missing(5, boardJoin, boardLeave, boardCompress, boardDissolve, boardCycleOne,
			"join person_already_on_board", "join person_not_in_sponsor_tree", "leave person_not_on_board",
			"dissolve board_full", "dissolve board_not_found", "dissolve last_board", "cycle one no_full_board"))
	}
}

// seatedAfter lists who r has to leave seated.
func seatedAfter(before *BoardPlanState, r boardRequest, change BoardChange) []string {
	gone := map[string]bool{}
	for _, c := range change.Cycles {
		if c.Outcome == CycledMemberFinished {
			gone[c.UserID] = true
		}
	}
	people := seatedPeople(before)
	for _, id := range r.people {
		id = uuidKey(id)
		if r.op == boardJoin {
			people = append(people, id)
		} else {
			gone[id] = true
		}
	}
	people = slices.DeleteFunc(people, func(p string) bool { return gone[p] })
	slices.Sort(people)
	return people
}
