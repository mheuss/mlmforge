package networkengine

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mlmforge/mlmforge/internal/config"
)

// sponsorBelowRecruit names a stream where a true sponsor sits below their recruit, or returns "".
func sponsorBelowRecruit(state *StreamlineState) string {
	for _, stream := range state.Streams {
		place := map[string]int{}
		for i, p := range stream.People {
			place[p.UserID] = i
		}
		for _, s := range state.Sponsors {
			recruit, in := place[s.UserID]
			if sponsor, both := place[s.SponsorID]; in && both && sponsor > recruit {
				return fmt.Sprintf("stream %d: sponsor %s is at place %d, recruit %s at place %d", stream.ID, s.SponsorID, sponsor, s.UserID, recruit)
			}
		}
	}
	return ""
}

// outsideAJoinOrder lists the people no single join order can place, when each
// person follows their sponsor and whoever sits directly above them.
func outsideAJoinOrder(state *StreamlineState) []string {
	later, waiting := map[string][]string{}, map[string]int{}
	follow := func(person, earlier string) {
		later[earlier] = append(later[earlier], person)
		waiting[person]++
	}
	for _, stream := range state.Streams {
		for i, p := range stream.People {
			waiting[p.UserID] += 0
			if i > 0 {
				follow(p.UserID, stream.People[i-1].UserID)
			}
		}
	}
	for _, s := range state.Sponsors {
		follow(s.UserID, s.SponsorID)
	}
	var ready []string
	for person, n := range waiting {
		if n == 0 {
			ready = append(ready, person)
		}
	}
	for len(ready) > 0 {
		person := ready[0]
		ready = ready[1:]
		delete(waiting, person)
		for _, next := range later[person] {
			if waiting[next]--; waiting[next] == 0 {
				ready = append(ready, next)
			}
		}
	}
	var stuck []string
	for person := range waiting {
		stuck = append(stuck, person)
	}
	slices.Sort(stuck)
	return stuck
}

func TestStreamlineHistories_KeepTheRulesTheEngineDoesNotCheck(t *testing.T) {
	findWorkerBinary(t)
	const seeds, requests = 25, 60
	reached := &reachedSituations{}
	t.Run("histories", func(t *testing.T) {
		for variant, settings := range everyStreamlineSettings() {
			t.Run(fmt.Sprintf("%+v", settings), func(t *testing.T) {
				t.Parallel()
				engine := startWorker(t)
				for seed := range uint64(seeds) {
					h, err := newPlannedHistory(engine, streamlinePolicyFor(t, settings))
					require.NoError(t, err)
					g := newHistoryGenerator(seed, uint64(variant))
					state, left := requireStreamline(t, engine), map[string]bool{}
					for i := range requests {
						r := g.next(state)
						at := fmt.Sprintf("seed %d, request %d (%s)", seed, i, r)
						person, err := h.person(r)
						require.NoError(t, err, at)
						steps, err := h.run(r)
						code, fault := codeOf(err)
						require.NoError(t, fault, at)
						after := requireStreamline(t, engine)
						if code != "" {
							reached.add(string(code))
							require.Equal(t, state, after, "after a refusal: %s", at)
							continue
						}
						reached.add(situationsOf(settings, state, left, r, person, steps)...)
						if r.op == historyRemove {
							left[r.user] = true
						}
						state = after
						require.Empty(t, sponsorBelowRecruit(state), at)
						require.Empty(t, outsideAJoinOrder(state), at)
						if settings.FreezeOnDemotion == config.FreezeOnDemotionNoEffect {
							for _, step := range steps {
								require.NotEqual(t, StreamStepFreeze, step.Kind, at)
							}
							require.False(t, slices.ContainsFunc(state.Streams, func(s StreamState) bool { return s.Frozen }), "a frozen stream: %s", at)
						}
					}
					_, err = engine.DropStructure(context.Background(), historyStructure)
					require.NoError(t, err)
				}
			})
		}
	})
	if !t.Failed() {
		require.Empty(t, reached.missing(5, slices.Concat(policySituations, policyCodes)...), "counted over every settings combination")
	}
}

func TestReachedSituations_ListsWhatWasReachedTooRarely(t *testing.T) {
	reached := &reachedSituations{}
	reached.add("a", "b", "a")

	require.Empty(t, reached.missing(2, "a"))
	require.Equal(t, []string{"b: reached 1 times, want at least 2", "c: reached 0 times, want at least 2"}, reached.missing(2, "a", "b", "c"))
}

// fixedSponsor gives a leaver's recruits one fixed sponsor.
type fixedSponsor struct{ sponsor string }

func (s fixedSponsor) ChooseSponsor(StreamlinePerson) (*string, error) { return &s.sponsor, nil }

func TestStreamlineHistoryChecks_CatchAPlanThatBreaksARule(t *testing.T) {
	a, l, r, m, s := testUserUUID(1), testUserUUID(2), testUserUUID(3), testUserUUID(4), testUserUUID(5)
	two := uint32(2)
	start := []historyRequest{
		{op: historyJoin, user: a, at: 1},
		{op: historyJoin, user: l, sponsor: a, at: 2},
		{op: historyJoin, user: r, sponsor: l, at: 3},
	}
	run := func(t *testing.T, sponsors RecruitSponsors, more ...historyRequest) *StreamlineState {
		t.Helper()
		policy := streamlinePolicyFor(t, streamlineSettings())
		if sponsors != nil {
			policy.Sponsors = sponsors
		}
		engine := startWorker(t)
		h, err := newPlannedHistory(engine, policy)
		require.NoError(t, err)
		for _, req := range append(slices.Clone(start), more...) {
			_, err := h.run(req)
			require.NoError(t, err, req.String())
		}
		return requireStreamline(t, engine)
	}

	t.Run("a sponsor below their recruit", func(t *testing.T) {
		more := []historyRequest{{op: historyJoin, user: s, sponsor: a, at: 4}, {op: historyRemove, user: l}}

		right, wrong := run(t, nil, more...), run(t, fixedSponsor{s}, more...)

		require.Empty(t, sponsorBelowRecruit(right))
		require.Empty(t, outsideAJoinOrder(right))
		require.Equal(t, fmt.Sprintf("stream 1: sponsor %s is at place 2, recruit %s at place 1", s, r), sponsorBelowRecruit(wrong))
	})
	t.Run("no join order across two streams", func(t *testing.T) {
		more := []historyRequest{
			{op: historyJoin, user: m, sponsor: a, at: 4},
			{op: historyAllow, user: m, total: 2, at: 5},
			{op: historyJoin, user: s, sponsor: m, stream: &two, at: 6},
			{op: historyRemove, user: l},
		}

		right, wrong := run(t, nil, more...), run(t, fixedSponsor{s}, more...)

		require.Empty(t, sponsorBelowRecruit(right))
		require.Empty(t, outsideAJoinOrder(right))
		require.Empty(t, sponsorBelowRecruit(wrong))
		require.Equal(t, []string{r, m, s}, outsideAJoinOrder(wrong))
	})
}
