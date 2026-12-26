package config

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const salesBoard PlanStructureID = "5a000000-0000-4000-8000-000000000002"

func loadBoardPlan(t *testing.T, edit func(string) string) *CompensationPlan {
	t.Helper()
	p, err := NewPipeline("../../schemas/compensation-plan.schema.json")
	require.NoError(t, err)
	plan, errs, err := p.Load([]byte(edit(string(loadAuthoringFixture(t, "board-plan")))))
	require.NoError(t, err)
	require.NotNil(t, plan, "validation errors: %v", errs)
	return plan
}

func TestBoardPlanSettings_ReadsAPlan(t *testing.T) {
	plan := loadBoardPlan(t, func(yaml string) string { return yaml })

	got, err := plan.BoardPlanSettings(salesBoard)

	require.NoError(t, err)
	require.Equal(t, BoardPlanSettings{Width: 2, Height: 2, ReEntryEnabled: true, ReEntryPosition: "bottom",
		MaxCascadeDepth: 10, MaxSeatsPerPerson: 1}, got)
}

func TestBoardPlanSettings_FillsInTheSchemaDefaults(t *testing.T) {
	plan := loadBoardPlan(t, func(yaml string) string {
		yaml = strings.ReplaceAll(yaml, "        max_cascade_depth: 10\n", "")
		return strings.ReplaceAll(yaml, "      max_seats_per_person: 1\n", "")
	})
	schema := loadSchemaJSON(t)
	defaultOf := func(pointer string) int64 { return toInt(t, resolveJSONPointer(t, schema, pointer)["default"]) }

	got, err := plan.BoardPlanSettings(salesBoard)

	require.NoError(t, err)
	require.EqualValues(t, defaultOf("#/$defs/BoardCyclingConfig/properties/max_cascade_depth"), got.MaxCascadeDepth)
	require.EqualValues(t, defaultOf("#/$defs/BoardPlanStructureParams/properties/max_seats_per_person"), got.MaxSeatsPerPerson)
}

func TestBoardPlanSettings_RefusesAnotherStructure(t *testing.T) {
	plan := loadBoardPlan(t, func(yaml string) string { return yaml })

	_, err := plan.BoardPlanSettings("5a000000-0000-4000-8000-000000000001")
	require.ErrorContains(t, err, `has type "unilevel", not "board_plan"`)
	_, err = plan.BoardPlanSettings("5a000000-0000-4000-8000-000000000009")
	require.ErrorContains(t, err, "the plan has no structure 5a000000-0000-4000-8000-000000000009")
}
