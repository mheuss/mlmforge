package networkengine

import (
	"context"
	"fmt"
	"math"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mlmforge/mlmforge/internal/config"
)

func TestStreamlineParity_ThePolicyMatchesTheOldOps(t *testing.T) {
	findWorkerBinary(t)
	const seeds, requests = 40, 60
	reached := &reachedSituations{}
	t.Run("histories", func(t *testing.T) {
		for variant, settings := range everyStreamlineSettings() {
			t.Run(fmt.Sprintf("%+v", settings), func(t *testing.T) {
				t.Parallel()
				p := newParityRun(t, settings, reached, nil)
				for seed := range uint64(seeds) {
					d, err := p.history(seed, uint64(variant), requests)
					require.NoError(t, err)
					require.Empty(t, d)
					require.NoError(t, p.reset())
				}
			})
		}
	})
	if !t.Failed() {
		require.Empty(t, reached.missing(5, slices.Concat(policySituations, policyCodes, []string{
			parityPaid, parityFromSnapshot, parityFromSteps,
			firstJoinChose(false, RefusalStreamChoiceNotAllowed), firstJoinChose(false, RefusalStreamNotFound),
			firstJoinChose(true, RefusalSponsorNotInStreamline),
		})...), "counted over every settings combination")
	}
}

func TestStreamlineParity_CatchesAWrongPolicy(t *testing.T) {
	roundRobin := StreamlineSettings{AssignmentMode: config.AssignmentModeRoundRobin, FreezeOnDemotion: config.FreezeOnDemotionNoEffect}
	frozenRoundRobin := StreamlineSettings{AssignmentMode: config.AssignmentModeRoundRobin, FreezeOnDemotion: config.FreezeOnDemotionFreezeOwner}
	for name, tc := range map[string]struct {
		settings StreamlineSettings
		change   func(*StreamlinePolicy)
		want     string
	}{
		"the last open seat": {streamlineSettings(), func(p *StreamlinePolicy) {
			p.Streams = v1StreamChooser{choiceAllowed: true, pick: lastSeat}
		}, "structure:"},
		"a round_robin tie goes to the later seat": {roundRobin, func(p *StreamlinePolicy) {
			p.Streams = v1StreamChooser{pick: smallestStreamTakenLast}
		}, "structure:"},
		"round_robin avoids a stream another owner froze": {frozenRoundRobin, func(p *StreamlinePolicy) {
			p.Streams = v1StreamChooser{pick: smallestUnfrozenStream}
		}, "structure:"},
		"a stream chosen on the first join is ignored": {streamlineSettings(), func(p *StreamlinePolicy) {
			p.Streams = ignoredFirstChoice{p.Streams}
		}, `code: oracle "stream_not_found", subject ""`},
		"a stream chosen on the first join is ignored with the choice off": {roundRobin, func(p *StreamlinePolicy) {
			p.Streams = ignoredFirstChoice{p.Streams}
		}, `code: oracle "stream_choice_not_allowed", subject ""`},
		"a leaver's streams stay frozen": {streamlineSettings(), func(p *StreamlinePolicy) { p.Exit = frozenExit{} }, "frozen owner check"},
		"recruits lose their sponsor":    {streamlineSettings(), func(p *StreamlinePolicy) { p.Sponsors = noSponsors{} }, "structure:"},
		"a lower freezes nothing": {streamlineSettings(), func(p *StreamlinePolicy) {
			p.Allowance = v1StreamAllowance{limit: maxStreamAllowance}
		}, "changed: oracle true, subject false"},
		"streams freeze and unfreeze in ID order": {streamlineSettings(), func(p *StreamlinePolicy) {
			p.Allowance = inIDOrder{p.Allowance}
		}, "structure:"},
		"a lower limit": {streamlineSettings(), func(p *StreamlinePolicy) {
			p.Allowance = v1StreamAllowance{limit: 3, freezes: true}
		}, `code: oracle "", subject "allowance_above_limit"`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newParityRun(t, tc.settings, &reachedSituations{}, tc.change)
			for seed := range uint64(20) {
				d, err := p.history(seed, 0, 60)
				if err != nil {
					d = err.Error()
				}
				if d != "" {
					require.Contains(t, d, tc.want)
					return
				}
				require.NoError(t, p.reset())
			}
			t.Error("20 histories showed no difference")
		})
	}
}

// lastSeat returns the seat taken last.
func lastSeat(open []StreamSeat) StreamSeat { return open[len(open)-1] }

// smallestStreamTakenLast returns the seat in the stream with the fewest people. A tie goes to the seat taken last.
func smallestStreamTakenLast(open []StreamSeat) StreamSeat {
	open = slices.Clone(open)
	slices.Reverse(open)
	return smallestStream(open)
}

// smallestUnfrozenStream returns the smallest stream that is not frozen.
// When every stream is frozen, it returns the smallest of all.
func smallestUnfrozenStream(open []StreamSeat) StreamSeat {
	unfrozen := slices.DeleteFunc(slices.Clone(open), func(s StreamSeat) bool { return s.Frozen })
	if len(unfrozen) == 0 {
		return smallestStream(open)
	}
	return smallestStream(unfrozen)
}

// ignoredFirstChoice accepts any stream on a join that has no sponsor.
type ignoredFirstChoice struct{ StreamChooser }

func (c ignoredFirstChoice) ChooseStream(sponsor StreamlinePerson, chosen *uint32, held StreamLookup) (uint32, error) {
	if sponsor.UserID == "" {
		return 0, nil
	}
	return c.StreamChooser.ChooseStream(sponsor, chosen, held)
}

// frozenExit plans v1's exit without its unfreeze step.
type frozenExit struct{}

func (frozenExit) PlanExit(leaver StreamlinePerson) []StreamStep {
	return slices.DeleteFunc(v1StreamExit{}.PlanExit(leaver), func(s StreamStep) bool { return s.Kind == StreamStepUnfreeze })
}

// inIDOrder plans an allowance as if every stream had the same created time.
type inIDOrder struct{ StreamAllowance }

func (a inIDOrder) PlanTotal(person StreamlinePerson, total, nextStreamID uint32, at int64) []StreamStep {
	person.Streams = slices.Clone(person.Streams)
	for i := range person.Streams {
		person.Streams[i].CreatedAt = 0
	}
	return a.StreamAllowance.PlanTotal(person, total, nextStreamID, at)
}

// noSponsors leaves a leaver's recruits with no sponsor.
type noSponsors struct{}

func (noSponsors) ChooseSponsor(StreamlinePerson) (*string, error) { return nil, nil }

func TestTurnDifference_CatchesEveryChange(t *testing.T) {
	p := newParityRun(t, streamlineSettings(), &reachedSituations{}, nil)
	one, two := p.people[0], p.people[1]
	turn := func() parityTurn {
		state, pay, err := p.read(p.subject.engine)
		require.NoError(t, err)
		return parityTurn{changed: true, state: state, pay: pay}
	}
	for _, r := range []historyRequest{
		{op: historyJoin, user: one, at: 10},
		{op: historyJoin, user: two, sponsor: one, at: 20},
		{op: historyAllow, user: one, total: 2, at: 30},
	} {
		d, err := p.step(r)
		require.NoError(t, err)
		require.Empty(t, d)
	}
	require.Empty(t, turnDifference(turn(), turn()))
	require.NotEmpty(t, turn().pay.Earnings)

	for name, tc := range map[string]struct {
		change func(*parityTurn)
		want   string
	}{
		"the code":           {func(s *parityTurn) { s.code = RefusalStreamNotFound }, "code: "},
		"nothing changed":    {func(s *parityTurn) { s.changed = false }, "changed: "},
		"the next stream ID": {func(s *parityTurn) { s.state.NextStreamID++ }, "structure:"},
		"a stream's ID":      {func(s *parityTurn) { s.state.Streams[1].ID++ }, "structure:"},
		"a stream's owner":   {func(s *parityTurn) { s.state.Streams[1].OwnerID = &two }, "structure:"},
		"a lost owner":       {func(s *parityTurn) { s.state.Streams[0].OwnerID = nil }, "structure:"},
		"a frozen flag":      {func(s *parityTurn) { s.state.Streams[0].Frozen = true }, "structure:"},
		"a created time":     {func(s *parityTurn) { s.state.Streams[0].CreatedAt++ }, "structure:"},
		"a lost stream":      {func(s *parityTurn) { s.state.Streams = s.state.Streams[:1] }, "structure:"},
		"the order of a line": {func(s *parityTurn) {
			line := s.state.Streams[0].People
			line[0], line[1] = line[1], line[0]
		}, "structure:"},
		"an enrollment time": {func(s *parityTurn) { s.state.Streams[0].People[1].EnrolledAt++ }, "structure:"},
		"a sponsor":          {func(s *parityTurn) { s.state.Sponsors[0].SponsorID = two }, "structure:"},
		"a lost sponsor":     {func(s *parityTurn) { s.state.Sponsors = s.state.Sponsors[:0] }, "structure:"},
		"an earning's payee": {func(s *parityTurn) { s.pay.Earnings[0].EarnerID = two }, "pay:"},
		"an earning's level": {func(s *parityTurn) { s.pay.Earnings[0].Level++ }, "pay:"},
		"a lost earning":     {func(s *parityTurn) { s.pay.Earnings = s.pay.Earnings[:0] }, "pay:"},
		"a lost walk":        {func(s *parityTurn) { s.pay.Walks = s.pay.Walks[:0] }, "pay:"},
	} {
		t.Run(name, func(t *testing.T) {
			changed := turn()
			tc.change(&changed)
			require.Contains(t, turnDifference(turn(), changed), tc.want)
			require.Contains(t, turnDifference(changed, turn()), tc.want)
		})
	}
}

func TestStreamlineParity_CatchesAWrongKnownDifference(t *testing.T) {
	const at = 10
	var (
		ownsNothing = &EngineError{Code: "NO_OWNED_STREAMS"}
		noneLeft    = &EngineError{Code: "STREAM_IDS_EXHAUSTED"}
		aboveLimit  = &EngineError{Code: "INVALID_PARAMS", Message: "the limit is 65536"}
	)
	allowance := func(updated, expanded error, owns bool) func(*testing.T) (string, error) {
		return func(*testing.T) (string, error) {
			_, d, err := allowanceAnswer(updated, expanded, owns)
			return d, err
		}
	}
	// joinedOracle returns a run whose oracle holds its first person, and that person.
	joinedOracle := func(t *testing.T) (*parityRun, string) {
		p := newParityRun(t, streamlineSettings(), &reachedSituations{}, nil)
		_, err := p.startOracle(unjoinedSubject(), at)
		require.NoError(t, err)
		_, err = p.oracle.StreamlineAddMember(context.Background(), historyStructure, StreamlineAddMemberRequest{UserID: p.people[0], SponsorID: absentSponsor, Timestamp: at})
		require.NoError(t, err)
		return p, p.people[0]
	}
	for name, tc := range map[string]struct {
		run  func(*testing.T) (string, error)
		want string
	}{
		"the oracle starts with another stream ID": {func(*testing.T) (string, error) {
			oracle := unjoinedOracle(at)
			oracle.NextStreamID++
			return unjoinedDifference(oracle, unjoinedSubject(), at), nil
		}, "the oracle before the first join"},
		"the subject starts with a stream": {func(*testing.T) (string, error) {
			return unjoinedDifference(unjoinedOracle(at), unjoinedOracle(at), at), nil
		}, "the subject before the first join"},
		"a refusal leaves a person in an oracle nobody joined": {func(t *testing.T) (string, error) {
			p, one := joinedOracle(t)
			_, d, err := p.oracleTurn(unjoinedSubject(), historyRequest{op: historyJoin, user: one, at: at})
			return d, err
		}, "the oracle after a refusal with nobody in it"},
		"the oracle refuses a first join that names a sponsor": {func(t *testing.T) (string, error) {
			p, one := joinedOracle(t)
			_, d, err := p.oracleJoin(unjoinedSubject(), historyRequest{op: historyJoin, user: one, sponsor: p.people[1], at: at})
			return d, err
		}, `the oracle refused a first join that names a sponsor or a stream with "person_already_in_streamline"`},
		"the oracle refuses a first join that chooses a stream": {func(t *testing.T) (string, error) {
			p, one := joinedOracle(t)
			stream := uint32(1)
			_, d, err := p.oracleJoin(unjoinedSubject(), historyRequest{op: historyJoin, user: one, stream: &stream, at: at})
			return d, err
		}, `the oracle refused a first join that names a sponsor or a stream with "person_already_in_streamline"`},
		"the oracle accepts an absent sponsor later on": {func(t *testing.T) (string, error) {
			p := newParityRun(t, streamlineSettings(), &reachedSituations{}, nil)
			_, err := p.startOracle(unjoinedSubject(), at)
			require.NoError(t, err)
			_, d, err := p.oracleJoin(unjoinedOracle(at), historyRequest{op: historyJoin, user: p.people[0], at: at})
			return d, err
		}, "the oracle accepted a join under a sponsor who is not in it"},
		"an owner is told they own nothing":       {allowance(ownsNothing, nil, true), "for a person who owns a stream: true"},
		"a person who owns nothing is not told":   {allowance(nil, nil, false), "for a person who owns a stream: false"},
		"only expand runs out of stream IDs":      {allowance(nil, noneLeft, true), `update answered "" and its expand "stream_ids_exhausted"`},
		"only expand refuses a total over 65,536": {allowance(nil, aboveLimit, true), `update answered "" above the limit`},
	} {
		t.Run(name, func(t *testing.T) {
			d, err := tc.run(t)
			require.NoError(t, err)
			require.Contains(t, d, tc.want)
		})
	}
	require.Empty(t, unjoinedDifference(unjoinedOracle(at), unjoinedSubject(), at))
}

func TestStreamlineParity_ForFixedHistories(t *testing.T) {
	const past32Bits = 1 << 32
	people := newHistoryGenerator(0, 0).people
	a, b, c, d, e, two := people[0], people[1], people[2], people[3], people[4], uint32(2)
	for name, tc := range map[string]struct {
		mode     config.AssignmentMode
		requests []historyRequest
		reaches  string
	}{
		"round_robin ties with a stream another owner froze": {config.AssignmentModeRoundRobin, []historyRequest{
			{op: historyJoin, user: a, at: 10},
			{op: historyJoin, user: b, sponsor: a, at: 20},
			{op: historyAllow, user: a, total: 0, at: 30},
			{op: historyAllow, user: b, total: 2, at: 40},
			{op: historyJoin, user: c, sponsor: b, at: 50},
			{op: historyJoin, user: d, sponsor: b, at: 60},
		}, "round_robin picks a stream another owner froze over an unfrozen one"},
		"round_robin takes a smaller stream another owner froze": {config.AssignmentModeRoundRobin, []historyRequest{
			{op: historyJoin, user: a, at: 10},
			{op: historyJoin, user: b, sponsor: a, at: 20},
			{op: historyAllow, user: a, total: 0, at: 30},
			{op: historyAllow, user: b, total: 2, at: 40},
			{op: historyJoin, user: c, sponsor: b, stream: &two, at: 50},
			{op: historyJoin, user: d, sponsor: b, stream: &two, at: 60},
			{op: historyJoin, user: e, sponsor: b, at: 70},
		}, "round_robin picks a stream another owner froze over an unfrozen one"},
		"many streams opened at one time freeze and unfreeze by ID": {config.AssignmentModeSponsorStream, []historyRequest{
			{op: historyJoin, user: a, at: past32Bits + 50},
			{op: historyAllow, user: a, total: 20, at: past32Bits + 10},
			{op: historyAllow, user: a, total: 5, at: past32Bits + 60},
			{op: historyAllow, user: a, total: 12, at: past32Bits + 70},
			{op: historyJoin, user: b, sponsor: a, at: past32Bits + 80},
		}, "a lower freezes some owned streams"},
	} {
		t.Run(name, func(t *testing.T) {
			settings := streamlineSettings()
			settings.AssignmentMode = tc.mode
			p := newParityRun(t, settings, &reachedSituations{}, nil)
			for _, r := range tc.requests {
				d, err := p.step(r)
				require.NoError(t, err)
				require.Empty(t, d, "%s", r)
			}
			require.Equal(t, 1, p.reached.counts[tc.reaches], tc.reaches)
		})
	}
}

func TestStreamlineParity_ForANilPerson(t *testing.T) {
	p := newParityRun(t, streamlineSettings(), &reachedSituations{}, nil)
	const nobody = "00000000-0000-0000-0000-000000000000"
	for _, r := range []historyRequest{
		{op: historyJoin, user: p.people[0], at: 1000},
		{op: historyJoin, user: nobody, sponsor: p.people[0], at: 1001},
		{op: historyRemove, user: nobody, at: 1002},
		{op: historyAllow, user: nobody, total: 1, at: 1003},
	} {
		d, err := p.step(r)
		require.NoError(t, err)
		require.Empty(t, d, "%s", r)
	}
	require.Equal(t, 1, p.reached.counts["invalid_request"])
}

func TestStreamlineParity_OnlyStreamOnesCreatedTimeDiffersWhenTheOracleIsOlder(t *testing.T) {
	ctx := context.Background()
	p := newParityRun(t, streamlineSettings(), &reachedSituations{}, nil)
	one, two := p.people[0], p.people[1]
	require.NoError(t, p.oracle.CreateStreamline(ctx, historyStructure, config.AssignmentModeSponsorStream, true, config.FreezeOnDemotionFreezeOwner, 500))
	_, err := p.oracle.StreamlineAddMember(ctx, historyStructure, StreamlineAddMemberRequest{UserID: one, SponsorID: absentSponsor, Timestamp: 1000})
	require.NoError(t, err)
	_, err = p.oracle.StreamlineAddMember(ctx, historyStructure, StreamlineAddMemberRequest{UserID: two, SponsorID: one, Timestamp: 2000})
	require.NoError(t, err)
	for _, r := range []historyRequest{{op: historyJoin, user: one, at: 1000}, {op: historyJoin, user: two, sponsor: one, at: 2000}} {
		_, err := p.subject.run(r)
		require.NoError(t, err)
	}

	var oracle, subject parityTurn
	oracle.state, oracle.pay, err = p.read(p.oracle)
	require.NoError(t, err)
	subject.state, subject.pay, err = p.read(p.subject.engine)
	require.NoError(t, err)

	require.Equal(t, int64(500), oracle.state.Streams[0].CreatedAt)
	require.Equal(t, int64(1000), subject.state.Streams[0].CreatedAt)
	oracle.state.Streams[0].CreatedAt = 1000
	require.Empty(t, turnDifference(oracle, subject))
}

func TestStreamlineParity_AtTheLastStreamIDs(t *testing.T) {
	p := newParityRun(t, streamlineSettings(), &reachedSituations{}, nil)
	one := p.people[0]
	step := func(r historyRequest) {
		t.Helper()
		d, err := p.step(r)
		require.NoError(t, err)
		require.Empty(t, d, r.String())
	}
	step(historyRequest{op: historyJoin, user: one, at: 10})
	for _, engine := range []*EngineClient{p.oracle, p.subject.engine} {
		setNextStreamID(t, engine, historyStructure, math.MaxUint32-2)
	}
	step(historyRequest{op: historyAllow, user: one, total: 3, at: 20})
	step(historyRequest{op: historyAllow, user: one, total: 2, at: 30})
	step(historyRequest{op: historyRemove, user: one, at: 40})
	step(historyRequest{op: historyJoin, user: one, at: 50})

	require.Equal(t, map[string]int{
		"stream_ids_exhausted": 2, "the first person joins": 1, "a raise only opens": 1,
		"the only person leaves a stream they own": 2, "the last person leaves": 1,
	}, p.reached.counts)
}

func TestStreamlineParity_AtTheAllowanceLimit(t *testing.T) {
	p := newParityRun(t, streamlineSettings(), &reachedSituations{}, nil)
	one := p.people[0]
	for _, r := range []historyRequest{
		{op: historyJoin, user: one, at: 10},
		{op: historyAllow, user: one, total: 65_537, at: 20},
		{op: historyAllow, user: one, total: 65_536, at: 30},
	} {
		d, err := p.step(r)
		require.NoError(t, err)
		require.True(t, d == "", "%s: the two sides differ", r)
	}
	require.Len(t, requireStreamline(t, p.subject.engine).Streams, 65_536)
	require.Equal(t, 1, p.reached.counts["allowance_above_limit"])
}
