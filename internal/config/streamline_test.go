package config

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const streamlineTree PlanStructureID = "5a000000-0000-4000-8000-000000000002"

// loadStreamlinePlan loads the streamline plan fixture with each old text replaced by the new one after it.
func loadStreamlinePlan(t *testing.T, oldNew ...string) *CompensationPlan {
	t.Helper()
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)
	yaml := loadAuthoringFixture(t, "streamline-plan")
	for i := 0; i < len(oldNew); i += 2 {
		yaml = replaceInYAML(t, yaml, oldNew[i], oldNew[i+1])
	}
	plan, errs, err := p.Load(yaml)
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
		oldNew []string
		want   StreamlineSettings
	}{
		"as the fixture has them": {nil,
			StreamlineSettings{AssignmentMode: AssignmentModeSponsorStream, FreezeOnDemotion: FreezeOnDemotionFreezeOwner}},
		"each one changed": {[]string{streamsBlock, `      streams:
        assignment_mode: round_robin
        per_enrollment_choice: true
        freeze_on_demotion: no_effect
        additional_per_rank: {}
`}, StreamlineSettings{AssignmentMode: AssignmentModeRoundRobin, PerEnrollmentChoice: true, FreezeOnDemotion: FreezeOnDemotionNoEffect}},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := loadStreamlinePlan(t, tc.oldNew...).StreamlineSettings(streamlineTree)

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
	plan := loadStreamlinePlan(t)

	_, err := plan.StreamlineSettings("5a000000-0000-4000-8000-000000000001")
	require.ErrorContains(t, err, `has type "unilevel", not "streamline"`)
	_, err = plan.StreamlineSettings("5a000000-0000-4000-8000-000000000009")
	require.ErrorContains(t, err, "the plan has no structure 5a000000-0000-4000-8000-000000000009")
}

func TestStreamlineSettings_OfAPlanBuiltByHand(t *testing.T) {
	plan := &CompensationPlan{Structures: []StructureConfig{{ID: streamlineTree, Type: "streamline", Name: strings.Repeat("n", 100)}}}

	_, err := plan.StreamlineSettings(streamlineTree)
	require.ErrorContains(t, err, "holds commission settings of type <nil>")

	plan.Structures[0].resolvedCommission = &StreamlineCommission{}
	_, err = plan.StreamlineSettings(streamlineTree)
	require.ErrorContains(t, err, `("`+strings.Repeat("n", 64)+`"... (100 bytes)) has no streams block`)
}
