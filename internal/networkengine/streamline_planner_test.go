package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// countedStreamline counts the reads and checks a plan makes.
type countedStreamline struct {
	StreamlineEngine
	views, checks int
}

func (c *countedStreamline) GetStreamlineView(ctx context.Context, structure string, userIDs []string, includeRecruits bool) (*StreamlineView, error) {
	c.views++
	return c.StreamlineEngine.GetStreamlineView(ctx, structure, userIDs, includeRecruits)
}

func (c *countedStreamline) CheckStreamChange(ctx context.Context, structure string, steps []StreamStep) error {
	c.checks++
	return c.StreamlineEngine.CheckStreamChange(ctx, structure, steps)
}

// plannedStreamline is an empty structure "s" in a worker, and a planner for it.
type plannedStreamline struct {
	t       *testing.T
	engine  *countedStreamline
	planner streamlinePlanner
}

func newPlannedStreamline(t *testing.T, settings StreamlineSettings) *plannedStreamline {
	t.Helper()
	engine := &countedStreamline{StreamlineEngine: startWorker(t)}
	require.NoError(t, engine.CreateEmptyStreamline(context.Background(), "s"))
	return &plannedStreamline{t: t, engine: engine,
		planner: streamlinePlanner{engine: engine, structure: "s", policy: streamlinePolicyFor(t, settings)}}
}

// seed applies steps.
func (p *plannedStreamline) seed(steps ...StreamStep) {
	p.t.Helper()
	require.NoError(p.t, p.engine.ApplyStreamChange(context.Background(), "s", steps, "seed"))
}

// plan runs one planner call, and requires at most one view and one check. A plan
// with steps needs exactly one of each.
func (p *plannedStreamline) plan(call func(streamlinePlanner) ([]StreamStep, error)) ([]StreamStep, error) {
	p.t.Helper()
	p.engine.views, p.engine.checks = 0, 0
	steps, err := call(p.planner)
	require.LessOrEqual(p.t, p.engine.views, 1, "views")
	require.LessOrEqual(p.t, p.engine.checks, 1, "checks")
	if len(steps) > 0 {
		require.Equal(p.t, []int{1, 1}, []int{p.engine.views, p.engine.checks}, "views and checks behind a plan")
	}
	return steps, err
}

func (p *plannedStreamline) join(req streamlineJoin) ([]StreamStep, error) {
	p.t.Helper()
	return p.plan(func(planner streamlinePlanner) ([]StreamStep, error) {
		return planner.PlanJoin(context.Background(), req)
	})
}

func (p *plannedStreamline) remove(user string) ([]StreamStep, error) {
	p.t.Helper()
	return p.plan(func(planner streamlinePlanner) ([]StreamStep, error) {
		return planner.PlanRemove(context.Background(), user)
	})
}

func (p *plannedStreamline) allow(user string, total uint32, at int64) ([]StreamStep, error) {
	p.t.Helper()
	return p.plan(func(planner streamlinePlanner) ([]StreamStep, error) {
		return planner.PlanAllowance(context.Background(), user, total, at)
	})
}

func TestStreamlinePlanner_PlansEveryStepOfEachRequest(t *testing.T) {
	one, two, three := "0000000a-0000-0000-0000-000000000001", "0000000b-0000-0000-0000-000000000002", testUserUUID(3)
	p := newPlannedStreamline(t, streamlineSettings())

	first, err := p.join(streamlineJoin{UserID: strings.ToUpper(one), EnrolledAt: 1000})
	require.NoError(t, err)
	require.Equal(t, []StreamStep{{Kind: StreamStepOpenStreams, FirstStreamID: 1, Count: 1, OwnerID: &one, CreatedAt: 1000}}, first)
	p.seed(first...)

	second, err := p.join(streamlineJoin{UserID: two, SponsorID: strings.ToUpper(one), EnrolledAt: 2000})
	require.NoError(t, err)
	require.Equal(t, []StreamStep{{Kind: StreamStepJoin, UserID: two, StreamID: 1, SponsorID: &one, EnrolledAt: 2000}}, second)
	p.seed(second...)

	raised, err := p.allow(strings.ToUpper(two), 4, 3000)
	require.NoError(t, err)
	require.Equal(t, []StreamStep{{Kind: StreamStepOpenStreams, FirstStreamID: 2, Count: 3, OwnerID: &two, CreatedAt: 3000}}, raised)
	p.seed(raised...)

	chosen := uint32(3)
	third, err := p.join(streamlineJoin{UserID: three, SponsorID: two, StreamID: &chosen, EnrolledAt: 4000})
	require.NoError(t, err)
	require.Equal(t, []StreamStep{{Kind: StreamStepJoin, UserID: three, StreamID: 3, SponsorID: &two, EnrolledAt: 4000}}, third)
	p.seed(third...)

	lowered, err := p.allow(two, 2, 5000)
	require.NoError(t, err)
	require.Equal(t, []StreamStep{{Kind: StreamStepFreeze, StreamIDs: []uint32{4, 3}}}, lowered)
	p.seed(lowered...)

	unchanged, err := p.allow(two, 2, 6000)
	require.NoError(t, err)
	require.Empty(t, unchanged)
	require.Equal(t, []int{1, 0}, []int{p.engine.views, p.engine.checks}, "views and checks when nothing changes")

	thawed, err := p.allow(two, 5, 7000)
	require.NoError(t, err)
	require.Equal(t, []StreamStep{
		{Kind: StreamStepUnfreeze, StreamIDs: []uint32{3, 4}},
		{Kind: StreamStepOpenStreams, FirstStreamID: 5, Count: 1, OwnerID: &two, CreatedAt: 7000},
	}, thawed)

	left, err := p.remove(strings.ToUpper(two))
	require.NoError(t, err)
	require.Equal(t, []StreamStep{
		{Kind: StreamStepSetSponsor, UserIDs: []string{three}, SponsorID: &one},
		{Kind: StreamStepLeave, UserID: two},
		{Kind: StreamStepCloseStreams, StreamIDs: []uint32{2, 4}},
		{Kind: StreamStepSetOwner, StreamIDs: []uint32{3}},
		{Kind: StreamStepUnfreeze, StreamIDs: []uint32{3}},
	}, left)

	top, err := p.remove(one)
	require.NoError(t, err)
	require.Equal(t, []StreamStep{
		{Kind: StreamStepSetSponsor, UserIDs: []string{two}},
		{Kind: StreamStepLeave, UserID: one},
		{Kind: StreamStepSetOwner, StreamIDs: []uint32{1}},
	}, top)

	alone, err := p.remove(three)
	require.NoError(t, err)
	require.Equal(t, []StreamStep{{Kind: StreamStepLeave, UserID: three}}, alone)
}

func TestStreamlinePlanner_RefusesWithACode(t *testing.T) {
	one, two, three, absent, zero := testUserUUID(1), testUserUUID(2), testUserUUID(3), testUserUUID(9), uuid.Nil.String()
	stream := func(id uint32) *uint32 { return &id }
	p := newPlannedStreamline(t, streamlineSettings())

	_, err := p.join(streamlineJoin{UserID: one, SponsorID: absent, EnrolledAt: 1})
	requireCode(t, err, "sponsor_not_in_streamline")
	_, err = p.join(streamlineJoin{UserID: one, SponsorID: absent, StreamID: stream(1), EnrolledAt: 1})
	requireCode(t, err, "sponsor_not_in_streamline")
	_, err = p.join(streamlineJoin{UserID: one, StreamID: stream(1), EnrolledAt: 1})
	requireCode(t, err, "stream_not_found")
	_, err = p.remove(one)
	requireCode(t, err, "person_not_in_streamline")

	// Stream 4 has closed. Person three owns stream 3 alone, and it is frozen.
	p.seed(
		StreamStep{Kind: StreamStepOpenStreams, FirstStreamID: 1, Count: 2, OwnerID: &one, CreatedAt: 10},
		StreamStep{Kind: StreamStepJoin, UserID: two, StreamID: 1, SponsorID: &one, EnrolledAt: 20},
		StreamStep{Kind: StreamStepOpenStreams, FirstStreamID: 3, Count: 1, OwnerID: &three, CreatedAt: 30},
		StreamStep{Kind: StreamStepOpenStreams, FirstStreamID: 4, Count: 1, OwnerID: &absent, CreatedAt: 40},
		StreamStep{Kind: StreamStepLeave, UserID: absent},
		StreamStep{Kind: StreamStepCloseStreams, StreamIDs: []uint32{4}},
		StreamStep{Kind: StreamStepFreeze, StreamIDs: []uint32{2, 3}},
	)
	before, err := p.engine.GetStreamline(context.Background(), "s")
	require.NoError(t, err)

	for name, tc := range map[string]struct {
		req    streamlineJoin
		code   RefusalCode
		checks int
	}{
		"a malformed person":                              {streamlineJoin{UserID: "x", SponsorID: one}, "invalid_request", 0},
		"the all-zero person":                             {streamlineJoin{UserID: zero, SponsorID: one}, "invalid_request", 0},
		"a malformed sponsor":                             {streamlineJoin{UserID: absent, SponsorID: "x"}, "invalid_request", 0},
		"a person already in":                             {streamlineJoin{UserID: two, SponsorID: one}, "person_already_in_streamline", 0},
		"a person already in, with no sponsor":            {streamlineJoin{UserID: two}, "person_already_in_streamline", 0},
		"a person already in, under a sponsor who is not": {streamlineJoin{UserID: two, SponsorID: testUserUUID(8)}, "person_already_in_streamline", 0},
		"no sponsor":                                      {streamlineJoin{UserID: absent}, "sponsor_required", 0},
		"a sponsor who is not in":                         {streamlineJoin{UserID: absent, SponsorID: testUserUUID(8)}, "sponsor_not_in_streamline", 0},
		"their own sponsor":                               {streamlineJoin{UserID: absent, SponsorID: absent}, "sponsor_not_in_streamline", 0},
		"a sponsor with no open stream":                   {streamlineJoin{UserID: absent, SponsorID: three}, "no_stream_available", 0},
		"stream 0":                                        {streamlineJoin{UserID: absent, SponsorID: one, StreamID: stream(0)}, "stream_not_found", 0},
		"a stream that never opened":                      {streamlineJoin{UserID: absent, SponsorID: one, StreamID: stream(5)}, "stream_not_found", 0},
		"a stream that has closed":                        {streamlineJoin{UserID: absent, SponsorID: one, StreamID: stream(4)}, "stream_not_found", 1},
		"a stream frozen for the sponsor":                 {streamlineJoin{UserID: absent, SponsorID: one, StreamID: stream(2)}, "stream_frozen_for_sponsor", 0},
		"an open stream the sponsor is not in":            {streamlineJoin{UserID: absent, SponsorID: two, StreamID: stream(2)}, "sponsor_not_in_stream", 1},
	} {
		t.Run(name, func(t *testing.T) {
			tc.req.EnrolledAt = 50

			steps, err := p.join(tc.req)

			require.Empty(t, steps)
			requireCode(t, err, tc.code)
			require.Equal(t, tc.checks, p.engine.checks, "checks")
		})
	}

	_, err = p.remove("x")
	requireCode(t, err, "invalid_request")
	_, err = p.remove(zero)
	requireCode(t, err, "person_not_in_streamline")
	_, err = p.allow("x", 1, 50)
	requireCode(t, err, "invalid_request")
	_, err = p.allow(zero, 1, 50)
	requireCode(t, err, "person_not_in_streamline")
	_, err = p.allow(absent, 1, 50)
	requireCode(t, err, "person_not_in_streamline")
	_, err = p.allow("x", 65_537, 50)
	requireCode(t, err, "allowance_above_limit")
	_, err = p.allow(one, 65_537, 50)
	requireCode(t, err, "allowance_above_limit")
	require.Zero(t, p.engine.views+p.engine.checks, "engine calls for a total above the limit")

	after, err := p.engine.GetStreamline(context.Background(), "s")
	require.NoError(t, err)
	require.Equal(t, before, after)
}

func TestStreamlinePlanner_PlansTheHighestAllowanceInOneChange(t *testing.T) {
	one := testUserUUID(1)
	p := newPlannedStreamline(t, streamlineSettings())
	p.seed(StreamStep{Kind: StreamStepOpenStreams, FirstStreamID: 1, Count: 1, OwnerID: &one, CreatedAt: 10})

	steps, err := p.allow(one, 65_536, 30)
	require.NoError(t, err)
	p.seed(steps...)

	held, err := p.engine.GetStreamline(context.Background(), "s")
	require.NoError(t, err)
	require.Len(t, held.Streams, 65_536)
}

func TestStreamlinePlanner_RefusesAChoiceTheSettingsDoNotAllow(t *testing.T) {
	one, two, chosen := testUserUUID(1), testUserUUID(2), uint32(1)
	settings := streamlineSettings()
	settings.EnrollmentStreamChoice = false
	p := newPlannedStreamline(t, settings)

	_, err := p.join(streamlineJoin{UserID: one, SponsorID: two, StreamID: &chosen, EnrolledAt: 10})
	requireCode(t, err, "sponsor_not_in_streamline")
	_, err = p.join(streamlineJoin{UserID: one, StreamID: &chosen, EnrolledAt: 10})
	requireCode(t, err, "stream_choice_not_allowed")

	p.seed(StreamStep{Kind: StreamStepOpenStreams, FirstStreamID: 1, Count: 1, OwnerID: &one, CreatedAt: 10})
	_, err = p.join(streamlineJoin{UserID: two, SponsorID: one, StreamID: &chosen, EnrolledAt: 20})

	requireCode(t, err, "stream_choice_not_allowed")
}

func TestStreamlinePlanner_RefusesAClosedStreamOnceEveryoneHasLeft(t *testing.T) {
	one, closed := testUserUUID(1), uint32(1)
	p := newPlannedStreamline(t, streamlineSettings())
	p.seed(
		StreamStep{Kind: StreamStepOpenStreams, FirstStreamID: 1, Count: 1, OwnerID: &one, CreatedAt: 10},
		StreamStep{Kind: StreamStepLeave, UserID: one},
		StreamStep{Kind: StreamStepCloseStreams, StreamIDs: []uint32{1}},
	)

	_, err := p.join(streamlineJoin{UserID: one, StreamID: &closed, EnrolledAt: 20})

	requireCode(t, err, "stream_not_found")
	require.Zero(t, p.engine.checks, "checks")
}

func TestStreamlinePlanner_RefusesWhenNoStreamIDsAreLeft(t *testing.T) {
	one, two := testUserUUID(1), testUserUUID(2)
	p := newPlannedStreamline(t, streamlineSettings())
	setNextStreamID(t, p.engine, "s", math.MaxUint32-1)
	_, err := p.join(streamlineJoin{UserID: one, EnrolledAt: 10})
	requireCode(t, err, "stream_ids_exhausted")

	setNextStreamID(t, p.engine, "s", math.MaxUint32-3)
	first, err := p.join(streamlineJoin{UserID: one, EnrolledAt: 10})
	require.NoError(t, err)
	p.seed(first...)
	_, err = p.allow(one, 3, 20)
	requireCode(t, err, "stream_ids_exhausted")
	raised, err := p.allow(one, 2, 20)
	require.NoError(t, err)
	p.seed(raised...)
	joined, err := p.join(streamlineJoin{UserID: two, SponsorID: one, EnrolledAt: 30})
	require.NoError(t, err)
	require.Len(t, joined, 1)
}

// setNextStreamID replaces structure with a copy whose next stream ID is next.
func setNextStreamID(t *testing.T, engine StreamlineEngine, structure string, next uint32) {
	t.Helper()
	ctx := context.Background()
	snap, err := engine.TakeSnapshot(ctx, structure)
	require.NoError(t, err)
	var data map[string]any
	require.NoError(t, json.Unmarshal(snap.Data, &data))
	require.Contains(t, data, "next_stream_id")
	data["next_stream_id"] = next
	edited, err := json.Marshal(data)
	require.NoError(t, err)
	dropped, err := engine.DropStructure(ctx, structure)
	require.NoError(t, err)
	require.True(t, dropped)
	require.NoError(t, engine.RestoreSnapshot(ctx, structure, snap.Format, snap.TreeType, edited))
}

func TestStreamlinePlanner_GivesAFaultNoCode(t *testing.T) {
	one, two, three, chosen := testUserUUID(1), testUserUUID(2), testUserUUID(3), uint32(2)
	p := newPlannedStreamline(t, streamlineSettings())
	missing := p.planner
	missing.structure = "nowhere"

	_, err := missing.PlanJoin(context.Background(), streamlineJoin{UserID: one, EnrolledAt: 1})
	requireCode(t, err, "")
	_, err = missing.PlanRemove(context.Background(), one)
	requireCode(t, err, "")

	p.seed(
		StreamStep{Kind: StreamStepOpenStreams, FirstStreamID: 1, Count: 1, OwnerID: &one, CreatedAt: 10},
		StreamStep{Kind: StreamStepOpenStreams, FirstStreamID: 2, Count: 1, OwnerID: &three, CreatedAt: 10},
	)
	empty := newPlannedStreamline(t, streamlineSettings())
	faults := map[string]error{"no answer": errors.New("the engine did not answer")}
	for rule := range streamStepRuleCodes {
		faults[rule] = stepRefused(rule)
	}
	for name, fault := range faults {
		t.Run(name, func(t *testing.T) {
			planner, unjoined := p.planner, empty.planner
			planner.engine, unjoined.engine = refusingStreamline{p.engine, fault}, refusingStreamline{empty.engine, fault}
			var first, choice, allowance RefusalCode
			switch name {
			case "STREAM_IDS_EXHAUSTED":
				first, allowance = "stream_ids_exhausted", "stream_ids_exhausted"
			case "STREAM_NOT_FOUND":
				choice = "stream_not_found"
			case "TOO_MANY_STREAMS_OPENED":
				allowance = "allowance_above_limit"
			}

			_, err := unjoined.PlanJoin(context.Background(), streamlineJoin{UserID: one, EnrolledAt: 20})
			requireCode(t, err, first)
			_, err = planner.PlanJoin(context.Background(), streamlineJoin{UserID: two, SponsorID: one, EnrolledAt: 20})
			requireCode(t, err, "")
			_, err = planner.PlanJoin(context.Background(), streamlineJoin{UserID: two, SponsorID: one, StreamID: &chosen, EnrolledAt: 20})
			requireCode(t, err, choice)
			_, err = planner.PlanRemove(context.Background(), one)
			requireCode(t, err, "")
			_, err = planner.PlanAllowance(context.Background(), one, 2, 20)
			requireCode(t, err, allowance)
		})
	}
}

// refusingStreamline answers every check with err.
type refusingStreamline struct {
	StreamlineEngine
	err error
}

func (r refusingStreamline) CheckStreamChange(context.Context, string, []StreamStep) error {
	return r.err
}

// The calls MLM-694 reported.
func TestStreamlinePlanner_SeatsARecruitInAStreamTheirSponsorOwns(t *testing.T) {
	m1, root2, last, chosen := testUserUUID(1), testUserUUID(2), testUserUUID(3), uint32(2)
	p := newPlannedStreamline(t, streamlineSettings())
	for _, call := range []func() ([]StreamStep, error){
		func() ([]StreamStep, error) { return p.join(streamlineJoin{UserID: m1, EnrolledAt: 10}) },
		func() ([]StreamStep, error) { return p.allow(m1, 2, 20) },
		func() ([]StreamStep, error) {
			return p.join(streamlineJoin{UserID: root2, SponsorID: m1, StreamID: &chosen, EnrolledAt: 30})
		},
		func() ([]StreamStep, error) {
			return p.join(streamlineJoin{UserID: last, SponsorID: m1, StreamID: &chosen, EnrolledAt: 40})
		},
	} {
		steps, err := call()
		require.NoError(t, err)
		p.seed(steps...)
	}

	state, err := p.engine.GetStreamline(context.Background(), "s")

	require.NoError(t, err)
	require.Equal(t, &StreamlineState{
		NextStreamID: 3,
		Streams: []StreamState{
			{ID: 1, OwnerID: &m1, CreatedAt: 10, People: []StreamPerson{{UserID: m1, EnrolledAt: 10}}},
			{ID: 2, OwnerID: &m1, CreatedAt: 20, People: []StreamPerson{
				{UserID: m1, EnrolledAt: 20}, {UserID: root2, EnrolledAt: 30}, {UserID: last, EnrolledAt: 40},
			}},
		},
		Sponsors: []StreamlineSponsor{{UserID: root2, SponsorID: m1}, {UserID: last, SponsorID: m1}},
	}, state)
}
