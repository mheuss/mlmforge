package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

const streamlineTree PlanStructureID = "5a000000-0000-4000-8000-000000000002"

// loadStreamlinePlan loads the streamline plan fixture with old replaced by new.
func loadStreamlinePlan(t *testing.T, old, new string) *CompensationPlan {
	t.Helper()
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)
	plan, errs, err := p.Load(replaceInYAML(t, loadAuthoringFixture(t, "streamline-plan"), old, new))
	require.NoError(t, err)
	require.NotNil(t, plan, "validation errors: %v", errs)
	return plan
}

const streamsBlock = `      streams:
        assignment_mode: sponsor_stream
        per_enrollment_choice: false
        freeze_on_demotion: freeze_owner
        additional_per_rank:
          Team Lead: 1
          Director: 2
`

func TestStreamlineSettings_ReadsAPlan(t *testing.T) {
	for name, tc := range map[string]struct {
		streams string
		want    StreamlineSettings
	}{
		"as the fixture has them": {streamsBlock,
			StreamlineSettings{AssignmentMode: AssignmentModeSponsorStream, FreezeOnDemotion: FreezeOnDemotionFreezeOwner}},
		"each one changed": {`      streams:
        assignment_mode: round_robin
        per_enrollment_choice: true
        freeze_on_demotion: no_effect
        additional_per_rank: {}
`, StreamlineSettings{AssignmentMode: AssignmentModeRoundRobin, PerEnrollmentChoice: true, FreezeOnDemotion: FreezeOnDemotionNoEffect}},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := loadStreamlinePlan(t, streamsBlock, tc.streams+"\n").StreamlineSettings(streamlineTree)

			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestStreamlineSettings_RefusesAPlanThatDoesNotStateThem(t *testing.T) {
	for name, streams := range map[string]string{"no block": "", "null": "      streams: null\n"} {
		t.Run(name, func(t *testing.T) {
			_, err := loadStreamlinePlan(t, streamsBlock, streams).StreamlineSettings(streamlineTree)

			require.EqualError(t, err, "plan structure "+string(streamlineTree)+` ("StreamlineTree") has no streams block; `+
				"it has to state assignment_mode, per_enrollment_choice and freeze_on_demotion")
		})
	}
}

func TestStreamlineSettings_RefusesAnotherStructure(t *testing.T) {
	plan := loadStreamlinePlan(t, streamsBlock, "")

	_, err := plan.StreamlineSettings("5a000000-0000-4000-8000-000000000001")
	require.ErrorContains(t, err, `has type "unilevel", not "streamline"`)
	_, err = plan.StreamlineSettings("5a000000-0000-4000-8000-000000000009")
	require.ErrorContains(t, err, "the plan has no structure 5a000000-0000-4000-8000-000000000009")

	plan.Structures[1].resolvedCommission = nil
	_, err = plan.StreamlineSettings(streamlineTree)
	require.ErrorContains(t, err, "holds commission settings of type <nil>")
}
