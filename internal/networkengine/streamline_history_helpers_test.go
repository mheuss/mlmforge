package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mlmforge/mlmforge/internal/config"
)

const historyStructure = savedTree

var absentSponsor = testUserUUID(9999)

type historyOp string

const (
	historyJoin   historyOp = "join"
	historyRemove historyOp = "remove"
	historyAllow  historyOp = "allow"
)

// historyRequest is one request of a random history.
type historyRequest struct {
	op      historyOp
	user    string
	sponsor string
	stream  *uint32
	total   uint32
	at      int64
}

func (r historyRequest) String() string {
	switch r.op {
	case historyRemove:
		return "remove " + r.user
	case historyAllow:
		return fmt.Sprintf("allow %s %d at %d", r.user, r.total, r.at)
	}
	stream := "none"
	if r.stream != nil {
		stream = fmt.Sprint(*r.stream)
	}
	return fmt.Sprintf("join %s sponsor=%q stream=%s at %d", r.user, r.sponsor, stream, r.at)
}

// everyStreamlineSettings lists each combination of the settings.
func everyStreamlineSettings() []StreamlineSettings {
	var all []StreamlineSettings
	for _, mode := range []config.AssignmentMode{config.AssignmentModeSponsorStream, config.AssignmentModeRoundRobin} {
		for _, choice := range []bool{false, true} {
			for _, freeze := range []config.FreezeOnDemotion{config.FreezeOnDemotionFreezeOwner, config.FreezeOnDemotionNoEffect} {
				all = append(all, StreamlineSettings{AssignmentMode: mode, EnrollmentStreamChoice: choice, FreezeOnDemotion: freeze})
			}
		}
	}
	return all
}

// historyGenerator makes requests from what the structure holds.
type historyGenerator struct {
	rng      *rand.Rand
	people   []string
	now      int64
	emptying bool
}

func newHistoryGenerator(seed, variant uint64) *historyGenerator {
	g := &historyGenerator{rng: rand.New(rand.NewPCG(seed, variant)), now: 1000}
	for i := range 12 {
		g.people = append(g.people, testUserUUID(i+1))
	}
	return g
}

// chance is true n times in 100.
func (g *historyGenerator) chance(n int) bool { return g.rng.IntN(100) < n }

func pickOne[T any](g *historyGenerator, from []T) T { return from[g.rng.IntN(len(from))] }

// next makes the request that follows state. Its time can be the same as the last one, or earlier.
func (g *historyGenerator) next(state *StreamlineState) historyRequest {
	g.now += int64(g.rng.IntN(21)) - 9
	seats := seatsByPerson(state)
	in := slices.Sorted(maps.Keys(seats))
	out := slices.DeleteFunc(slices.Clone(g.people), func(p string) bool { _, seated := seats[p]; return seated })
	if len(in) == 0 {
		g.emptying = false
	} else if g.chance(2) {
		g.emptying = true
	}
	switch roll := g.rng.IntN(100); {
	case g.emptying && roll < 80:
		return historyRequest{op: historyRemove, user: pickOne(g, in), at: g.now}
	case len(in) == 0 && roll < 70, roll < 45:
		return g.join(state, seats, in, out)
	case roll < 60:
		return historyRequest{op: historyRemove, user: g.person(state, in), at: g.now}
	default:
		return g.allow(state, seats, in)
	}
}

// person picks someone in the structure, often a stream's top person, and now and then someone who is not in it.
func (g *historyGenerator) person(state *StreamlineState, in []string) string {
	if len(in) == 0 || g.chance(4) {
		return pickOne(g, g.people)
	}
	if g.chance(40) {
		return pickOne(g, state.Streams).People[0].UserID
	}
	return pickOne(g, in)
}

func (g *historyGenerator) join(state *StreamlineState, seats map[string][]uint32, in, out []string) historyRequest {
	r := historyRequest{op: historyJoin, user: pickOne(g, g.people), at: g.now}
	if len(out) > 0 && !g.chance(5) {
		r.user = pickOne(g, out)
	}
	switch {
	case len(in) == 0 && g.chance(75), g.chance(3):
	case len(in) == 0 || g.chance(3):
		r.sponsor = pickOne(g, g.people)
	default:
		r.sponsor = pickOne(g, in)
		if under := underAFrozenOwner(state); under != "" && g.chance(60) {
			r.sponsor = under
			return r
		}
	}
	if g.chance(40) {
		stream := uint32(g.rng.IntN(int(state.NextStreamID) + 2))
		if held := seats[r.sponsor]; len(held) > 0 && g.chance(60) {
			stream = pickOne(g, held)
		}
		r.stream = &stream
	}
	return r
}

func (g *historyGenerator) allow(state *StreamlineState, seats map[string][]uint32, in []string) historyRequest {
	r := historyRequest{op: historyAllow, user: g.person(state, in), total: uint32(g.rng.IntN(5)), at: g.now}
	switch {
	case g.chance(3):
		r.total = 65_537
	case g.chance(35):
		r.total = uint32(max(0, len(seats[r.user])+g.rng.IntN(4)-1))
	}
	if under := underAFrozenOwner(state); len(seats[under]) == 1 && g.chance(50) {
		r.user, r.total = under, 2
	}
	return r
}

// underAFrozenOwner returns someone other than the owner in the smallest frozen stream
// that holds such a person, or "" when none does.
func underAFrozenOwner(state *StreamlineState) string {
	found, size := "", 0
	for _, s := range state.Streams {
		if !s.Frozen || s.OwnerID == nil || found != "" && len(s.People) >= size {
			continue
		}
		if i := slices.IndexFunc(s.People, func(p StreamPerson) bool { return p.UserID != *s.OwnerID }); i >= 0 {
			found, size = s.People[i].UserID, len(s.People)
		}
	}
	return found
}

// seatsByPerson lists the streams each person sits in, in ID order.
func seatsByPerson(state *StreamlineState) map[string][]uint32 {
	seats := map[string][]uint32{}
	for _, s := range state.Streams {
		for _, p := range s.People {
			seats[p.UserID] = append(seats[p.UserID], s.ID)
		}
	}
	return seats
}

// plannedHistory runs requests through a planner, and applies each plan.
type plannedHistory struct {
	engine  *EngineClient
	planner streamlinePlanner
	events  [][]byte
}

// newPlannedHistory creates the structure, empty, on engine.
func newPlannedHistory(engine *EngineClient, policy StreamlinePolicy) (*plannedHistory, error) {
	h := &plannedHistory{engine: engine, planner: streamlinePlanner{engine: engine, structure: historyStructure, policy: policy}}
	return h, engine.CreateEmptyStreamline(context.Background(), historyStructure)
}

// run plans r and applies the plan.
func (h *plannedHistory) run(r historyRequest) ([]StreamStep, error) {
	ctx := context.Background()
	var steps []StreamStep
	var err error
	switch r.op {
	case historyJoin:
		steps, err = h.planner.PlanJoin(ctx, streamlineJoin{UserID: r.user, SponsorID: r.sponsor, StreamID: r.stream, EnrolledAt: r.at})
	case historyRemove:
		steps, err = h.planner.PlanRemove(ctx, r.user)
	case historyAllow:
		steps, err = h.planner.PlanAllowance(ctx, r.user, r.total, r.at)
	}
	if err != nil || len(steps) == 0 {
		return nil, err
	}
	event, err := json.Marshal(steps)
	if err != nil {
		return nil, err
	}
	h.events = append(h.events, event)
	return steps, h.apply(len(h.events) - 1)
}

// apply applies the recorded event i.
func (h *plannedHistory) apply(i int) error {
	var steps []StreamStep
	if err := json.Unmarshal(h.events[i], &steps); err != nil {
		return err
	}
	return h.engine.ApplyStreamChange(context.Background(), historyStructure, steps, fmt.Sprintf("e-%d", i+1))
}

// person reads the request's sponsor on a join, and its person otherwise.
func (h *plannedHistory) person(r historyRequest) (StreamlinePerson, error) {
	id := r.user
	if r.op == historyJoin {
		id = r.sponsor
	}
	if id == "" {
		return StreamlinePerson{}, nil
	}
	view, err := h.engine.GetStreamlineView(context.Background(), historyStructure, []string{id}, true)
	if err != nil {
		return StreamlinePerson{}, err
	}
	person, _ := view.person(id)
	return person, nil
}

// codeOf returns the code err carries, or an error when err is a fault.
func codeOf(err error) (RefusalCode, error) {
	var refused *RefusedError
	if err == nil {
		return "", nil
	}
	if !errors.As(err, &refused) {
		return "", err
	}
	return refused.Code, nil
}

// reachedSituations counts how often each situation was reached.
type reachedSituations struct {
	mu     sync.Mutex
	counts map[string]int
}

func (s *reachedSituations) add(names ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.counts == nil {
		s.counts = map[string]int{}
	}
	for _, n := range names {
		s.counts[n]++
	}
}

// missing lists each of names that was reached fewer than least times.
func (s *reachedSituations) missing(least int, names ...string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var short []string
	for _, n := range names {
		if s.counts[n] < least {
			short = append(short, fmt.Sprintf("%s: reached %d times, want at least %d", n, s.counts[n], least))
		}
	}
	return short
}

var policySituations = []string{
	"the first person joins", "a person joins after everyone left", "a person rejoins",
	"a chosen stream is accepted", "round_robin passes over the first open seat", "round_robin breaks a tie",
	"round_robin picks a stream another owner froze over an unfrozen one",
	"an owner leaves a frozen stream with people left", "an owner leaves an open stream with people left",
	"the only person leaves a stream they own", "the only person leaves a stream with no owner",
	"a person with recruits and no sponsor leaves", "a person with recruits and a sponsor leaves", "the last person leaves",
	"a raise only unfreezes", "a raise only opens", "a raise unfreezes and opens",
	"a lower freezes some owned streams", "a lower freezes every owned stream and a joined seat stays",
	"a lower under no_effect", "a lower for a person who owns nothing", "a total equal to the count",
	"a lower freezes by created time, not by ID", "a raise unfreezes by created time, not by ID",
}

var policyCodes = []string{
	"allowance_above_limit", "no_stream_available", "person_already_in_streamline", "person_not_in_streamline",
	"sponsor_not_in_stream", "sponsor_not_in_streamline", "sponsor_required", "stream_choice_not_allowed",
	"stream_frozen_for_sponsor", "stream_not_found",
}

// situationsOf names the cases an accepted request met. person is the sponsor on a
// join and the request's person otherwise, read before the request ran.
func situationsOf(s StreamlineSettings, before *StreamlineState, left map[string]bool, r historyRequest, person StreamlinePerson, steps []StreamStep) []string {
	var met []string
	note := func(name string, is bool) {
		if is {
			met = append(met, name)
		}
	}
	switch r.op {
	case historyJoin:
		first := len(before.Streams) == 0
		note("the first person joins", first && before.NextStreamID == 1)
		note("a person joins after everyone left", first && before.NextStreamID > 1)
		note("a person rejoins", left[r.user])
		note("a chosen stream is accepted", !first && r.stream != nil)
		if !first && r.stream == nil && s.AssignmentMode == config.AssignmentModeRoundRobin {
			open := slices.DeleteFunc(slices.Clone(person.Streams), StreamSeat.withheld)
			same := 0
			for _, seat := range open {
				if seat.MemberCount == smallestStream(open).MemberCount {
					same++
				}
			}
			note("round_robin passes over the first open seat", steps[0].StreamID != open[0].ID)
			note("round_robin breaks a tie", same > 1)
			note("round_robin picks a stream another owner froze over an unfrozen one",
				smallestStream(open).Frozen && slices.ContainsFunc(open, func(s StreamSeat) bool { return !s.Frozen }))
		}
	case historyRemove:
		for _, seat := range person.Streams {
			alone := seat.MemberCount == 1
			note("an owner leaves a frozen stream with people left", seat.Owned && seat.Frozen && !alone)
			note("an owner leaves an open stream with people left", seat.Owned && !seat.Frozen && !alone)
			note("the only person leaves a stream they own", seat.Owned && alone)
			note("the only person leaves a stream with no owner", !seat.Owned && alone)
		}
		note("a person with recruits and no sponsor leaves", len(person.Recruits) > 0 && person.SponsorID == nil)
		note("a person with recruits and a sponsor leaves", len(person.Recruits) > 0 && person.SponsorID != nil)
		note("the last person leaves", len(seatsByPerson(before)) == 1)
	case historyAllow:
		var owned, frozen int
		for _, seat := range person.Streams {
			if seat.Owned {
				owned++
			}
			if seat.withheld() {
				frozen++
			}
		}
		counted, joined := len(person.Streams)-frozen, len(person.Streams)-owned
		kinds := make([]string, 0, len(steps))
		for _, step := range steps {
			kinds = append(kinds, step.Kind)
		}
		note("a raise only unfreezes", slices.Equal(kinds, []string{StreamStepUnfreeze}))
		note("a raise only opens", slices.Equal(kinds, []string{StreamStepOpenStreams}))
		note("a raise unfreezes and opens", slices.Equal(kinds, []string{StreamStepUnfreeze, StreamStepOpenStreams}))
		if slices.Equal(kinds, []string{StreamStepFreeze}) {
			now := frozen + len(steps[0].StreamIDs)
			note("a lower freezes some owned streams", now < owned)
			note("a lower freezes every owned stream and a joined seat stays", now == owned && joined > 0)
		}
		for _, step := range steps {
			switch step.Kind {
			case StreamStepFreeze:
				open := ownedStreams(person, false)
				note("a lower freezes by created time, not by ID", !sameStreams(step.StreamIDs, open[len(open)-len(step.StreamIDs):]))
			case StreamStepUnfreeze:
				note("a raise unfreezes by created time, not by ID", !sameStreams(step.StreamIDs, ownedStreams(person, true)[:len(step.StreamIDs)]))
			}
		}
		lower := int(r.total) < counted
		note("a lower under no_effect", lower && owned > frozen && s.FreezeOnDemotion == config.FreezeOnDemotionNoEffect)
		note("a lower for a person who owns nothing", lower && owned == 0)
		note("a total equal to the count", int(r.total) == counted)
	}
	return met
}

// ownedStreams lists the streams person owns that are frozen, or that are not, in ID order.
func ownedStreams(person StreamlinePerson, frozen bool) []uint32 {
	var ids []uint32
	for _, seat := range person.Streams {
		if seat.Owned && seat.Frozen == frozen {
			ids = append(ids, seat.ID)
		}
	}
	slices.Sort(ids)
	return ids
}

// sameStreams reports whether a and b hold the same streams in any order.
func sameStreams(a, b []uint32) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

func requireStreamline(t *testing.T, engine StreamlineEngine) *StreamlineState {
	t.Helper()
	state, err := engine.GetStreamline(context.Background(), historyStructure)
	require.NoError(t, err)
	return state
}
