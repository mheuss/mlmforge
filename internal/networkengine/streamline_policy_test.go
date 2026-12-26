package networkengine

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mlmforge/mlmforge/internal/config"
)

func streamlineSettings() StreamlineSettings {
	return StreamlineSettings{AssignmentMode: config.AssignmentModeSponsorStream, EnrollmentStreamChoice: true, FreezeOnDemotion: config.FreezeOnDemotionFreezeOwner}
}

// streamlinePolicyFor resolves the policy for s.
func streamlinePolicyFor(t *testing.T, s StreamlineSettings) StreamlinePolicy {
	t.Helper()
	policy, err := resolveStreamlinePolicy(s)
	require.NoError(t, err)
	return policy
}

func TestResolveStreamlinePolicy_RefusesASettingItDoesNotKnow(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*StreamlineSettings)
		want   string
	}{
		"no assignment mode":      {func(s *StreamlineSettings) { s.AssignmentMode = "" }, `assignment mode "" is unknown`},
		"a new assignment mode":   {func(s *StreamlineSettings) { s.AssignmentMode = "newest" }, `assignment mode "newest" is unknown`},
		"no freeze setting":       {func(s *StreamlineSettings) { s.FreezeOnDemotion = "" }, `freeze on demotion "" is unknown`},
		"a new freeze setting":    {func(s *StreamlineSettings) { s.FreezeOnDemotion = "close" }, `freeze on demotion "close" is unknown`},
		"a freeze setting's case": {func(s *StreamlineSettings) { s.FreezeOnDemotion = "Freeze_Owner" }, `freeze on demotion "Freeze_Owner" is unknown`},
	} {
		t.Run(name, func(t *testing.T) {
			settings := streamlineSettings()
			tc.change(&settings)

			_, err := resolveStreamlinePolicy(settings)

			require.ErrorContains(t, err, tc.want)
		})
	}
	require.Equal(t, "v1", streamlinePolicyFor(t, streamlineSettings()).Name)
}

func TestV1StreamChooser(t *testing.T) {
	id := func(n uint32) *uint32 { return &n }
	// Seated out of ID order, so a pick by ID gives another answer.
	seats := []StreamSeat{
		{ID: 4, Owned: true, Frozen: true, MemberCount: 1},
		{ID: 8, Frozen: true, MemberCount: 5},
		{ID: 9, Owned: true, MemberCount: 3},
		{ID: 7, Owned: true, MemberCount: 3},
	}
	for name, tc := range map[string]struct {
		mode     config.AssignmentMode
		noChoice bool
		seats    []StreamSeat
		chosen   *uint32
		want     uint32
		code     RefusalCode
	}{
		"sponsor_stream takes the first open seat":         {config.AssignmentModeSponsorStream, false, seats, nil, 8, ""},
		"round_robin takes the smallest, earlier on a tie": {config.AssignmentModeRoundRobin, false, seats, nil, 9, ""},
		"every seat is withheld":                           {config.AssignmentModeSponsorStream, false, seats[:1], nil, 0, "no_stream_available"},
		"a chosen stream the sponsor sits in":              {config.AssignmentModeSponsorStream, false, seats, id(7), 7, ""},
		"a chosen stream another owner has frozen":         {config.AssignmentModeRoundRobin, false, seats, id(8), 8, ""},
		"a chosen stream frozen for the sponsor":           {config.AssignmentModeSponsorStream, false, seats, id(4), 0, "stream_frozen_for_sponsor"},
		"a chosen stream the sponsor is not in":            {config.AssignmentModeSponsorStream, false, seats, id(3), 0, "sponsor_not_in_stream"},
		"a chosen stream the structure lacks":              {config.AssignmentModeSponsorStream, false, seats, id(50), 0, "stream_not_found"},
		"a choice when the settings allow none":            {config.AssignmentModeSponsorStream, true, seats, id(8), 0, "stream_choice_not_allowed"},
		"a frozen choice when the settings allow none":     {config.AssignmentModeSponsorStream, true, seats, id(4), 0, "stream_choice_not_allowed"},
		"an unknown choice when the settings allow none":   {config.AssignmentModeSponsorStream, true, seats, id(50), 0, "stream_choice_not_allowed"},
		"no choice when the settings allow none":           {config.AssignmentModeSponsorStream, true, seats, nil, 8, ""},
		"round_robin takes a smaller stream another owner has frozen": {config.AssignmentModeRoundRobin, false,
			[]StreamSeat{{ID: 9, Owned: true, MemberCount: 3}, {ID: 8, Frozen: true, MemberCount: 2}}, nil, 8, ""},
		"round_robin takes a stream of one over a stream of two": {config.AssignmentModeRoundRobin, false,
			[]StreamSeat{{ID: 9, Owned: true, MemberCount: 2}, {ID: 8, Owned: true, MemberCount: 1}}, nil, 8, ""},
		"round_robin breaks a tie toward an earlier stream another owner has frozen": {config.AssignmentModeRoundRobin, false,
			[]StreamSeat{{ID: 8, Frozen: true, MemberCount: 3}, {ID: 9, Owned: true, MemberCount: 3}}, nil, 8, ""},
	} {
		t.Run(name, func(t *testing.T) {
			settings := streamlineSettings()
			settings.AssignmentMode, settings.EnrollmentStreamChoice = tc.mode, !tc.noChoice
			held := streamLookupFunc(func(streamID uint32) (bool, error) { return streamID < 10, nil })

			got, err := streamlinePolicyFor(t, settings).Streams.ChooseStream(StreamlinePerson{UserID: "s", Streams: tc.seats}, tc.chosen, held)

			if tc.code != "" {
				requireCode(t, err, tc.code)
				require.Zero(t, got)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestV1StreamChooser_PassesOnAFailedLookup(t *testing.T) {
	lost, chosen := errors.New("the engine did not answer"), uint32(3)

	_, err := streamlinePolicyFor(t, streamlineSettings()).Streams.ChooseStream(StreamlinePerson{UserID: "s"}, &chosen,
		streamLookupFunc(func(uint32) (bool, error) { return false, lost }))

	require.Same(t, lost, err)
}

func TestV1StreamExit(t *testing.T) {
	for name, tc := range map[string]struct {
		seats []StreamSeat
		want  []StreamStep
	}{
		"a joined seat with people left": {[]StreamSeat{{ID: 1, MemberCount: 2}}, nil},
		"every kind at once": {[]StreamSeat{
			{ID: 5, Owned: true, MemberCount: 2},
			{ID: 1, MemberCount: 3},
			{ID: 2, MemberCount: 1},
			{ID: 3, Owned: true, MemberCount: 1},
			{ID: 4, Owned: true, Frozen: true, MemberCount: 1},
			{ID: 6, Owned: true, Frozen: true, MemberCount: 4},
			{ID: 7, Frozen: true, MemberCount: 4},
		}, []StreamStep{
			{Kind: StreamStepCloseStreams, StreamIDs: []uint32{2, 3, 4}},
			{Kind: StreamStepSetOwner, StreamIDs: []uint32{5, 6}},
			{Kind: StreamStepUnfreeze, StreamIDs: []uint32{6}},
		}},
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, tc.want, v1StreamExit{}.PlanExit(StreamlinePerson{UserID: "a", Streams: tc.seats}))
		})
	}
}

func TestV1RecruitSponsors(t *testing.T) {
	s, r := "s", "r"
	got, err := v1RecruitSponsors{}.ChooseSponsor(StreamlinePerson{UserID: "a", SponsorID: &s, Recruits: []string{r}})
	require.NoError(t, err)
	require.Equal(t, &s, got)

	got, err = v1RecruitSponsors{}.ChooseSponsor(StreamlinePerson{UserID: "a", Recruits: []string{r}})
	require.NoError(t, err)
	require.Nil(t, got)

	_, err = v1RecruitSponsors{}.ChooseSponsor(StreamlinePerson{UserID: "a", SponsorID: &r, Recruits: []string{r}})
	require.ErrorContains(t, err, "the sponsor chain from r reaches r twice")
}

func TestV1StreamAllowance_PlansTheMoveToATotal(t *testing.T) {
	joined := StreamSeat{ID: 1, MemberCount: 9}
	owned := func(id uint32, createdAt int64, frozen bool) StreamSeat {
		return StreamSeat{ID: id, Owned: true, Frozen: frozen, CreatedAt: createdAt, MemberCount: 1}
	}
	a := "a"
	freeze := func(ids ...uint32) StreamStep { return StreamStep{Kind: StreamStepFreeze, StreamIDs: ids} }
	thaw := func(ids ...uint32) StreamStep { return StreamStep{Kind: StreamStepUnfreeze, StreamIDs: ids} }
	open := func(count uint32) StreamStep {
		return StreamStep{Kind: StreamStepOpenStreams, FirstStreamID: 20, Count: count, OwnerID: &a, CreatedAt: 700}
	}
	// Created out of ID order, so an order by ID alone gives another answer.
	mixed := []StreamSeat{joined, owned(8, 30, false), owned(5, 40, false), owned(6, 40, false), owned(9, 10, true), owned(3, 20, true), owned(2, 20, true)}

	twenty := func(frozen bool) []StreamSeat {
		var seats []StreamSeat
		for id := uint32(1); id <= 20; id++ {
			seats = append(seats, owned(id, 10, frozen))
		}
		return seats
	}

	for name, tc := range map[string]struct {
		seats []StreamSeat
		total uint32
		want  []StreamStep
	}{
		"only a joined seat, total 0":              {[]StreamSeat{joined}, 0, nil},
		"only a joined seat, total 1":              {[]StreamSeat{joined}, 1, nil},
		"only a joined seat, total 3":              {[]StreamSeat{joined}, 3, []StreamStep{open(2)}},
		"the total is the count":                   {mixed, 4, nil},
		"one below freezes the newest":             {mixed, 3, []StreamStep{freeze(6)}},
		"a tie on created time goes by ID":         {mixed, 2, []StreamStep{freeze(6, 5)}},
		"below what can freeze":                    {mixed, 0, []StreamStep{freeze(6, 5, 8)}},
		"total 0 with two joined seats":            {[]StreamSeat{joined, {ID: 2, MemberCount: 4}, owned(3, 5, false)}, 0, []StreamStep{freeze(3)}},
		"one above unfreezes the oldest":           {mixed, 5, []StreamStep{thaw(9)}},
		"two above follow created time, then ID":   {mixed, 6, []StreamStep{thaw(9, 2)}},
		"every frozen stream":                      {mixed, 7, []StreamStep{thaw(9, 2, 3)}},
		"every stream is frozen, total 1":          {[]StreamSeat{owned(2, 10, true), owned(3, 20, true)}, 1, []StreamStep{thaw(2)}},
		"twenty down to five":                      {twenty(false), 5, []StreamStep{freeze(20, 19, 18, 17, 16, 15, 14, 13, 12, 11, 10, 9, 8, 7, 6)}},
		"twenty frozen up to twelve":               {twenty(true), 12, []StreamStep{thaw(1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12)}},
		"past the frozen ones opens the rest":      {mixed, 9, []StreamStep{thaw(9, 2, 3), open(2)}},
		"created times past 32 bits":               {[]StreamSeat{owned(2, 1<<32+10, false), owned(3, 50, false)}, 1, []StreamStep{freeze(2)}},
		"a stream another owner has frozen counts": {[]StreamSeat{{ID: 1, Frozen: true, MemberCount: 9}}, 1, nil},
	} {
		t.Run(name, func(t *testing.T) {
			person := StreamlinePerson{UserID: a, Streams: tc.seats}

			got := streamlinePolicyFor(t, streamlineSettings()).Allowance.PlanTotal(person, tc.total, 20, 700)

			require.Equal(t, tc.want, got)

			settings := streamlineSettings()
			settings.FreezeOnDemotion = config.FreezeOnDemotionNoEffect
			got = streamlinePolicyFor(t, settings).Allowance.PlanTotal(person, tc.total, 20, 700)
			if len(tc.want) > 0 && tc.want[0].Kind == StreamStepFreeze {
				tc.want = nil
			}
			require.Equal(t, tc.want, got, "under no_effect")
		})
	}
	require.Equal(t, uint32(8), mixed[1].ID, "the seats after planning")
}

func TestV1StreamAllowance_RefusesATotalAboveItsLimit(t *testing.T) {
	rule := streamlinePolicyFor(t, streamlineSettings()).Allowance
	require.NoError(t, rule.CheckTotal(65_536))
	requireCode(t, rule.CheckTotal(65_537), "allowance_above_limit")
	requireCode(t, rule.CheckTotal(65_538), "allowance_above_limit")

	low := v1StreamAllowance{limit: 3}
	require.NoError(t, low.CheckTotal(3))
	requireCode(t, low.CheckTotal(4), "allowance_above_limit")
}

func TestMaxStreamAllowance_FitsInOneChange(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(contractFixtureDir, "lists", "stream_change_limits.json"))
	require.NoError(t, err)
	var limits map[string]uint32
	require.NoError(t, json.Unmarshal(data, &limits))
	require.Contains(t, limits, "max_streams_opened_per_change")

	require.LessOrEqual(t, uint32(maxStreamAllowance), limits["max_streams_opened_per_change"])
}
