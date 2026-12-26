package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

const salesBoard PlanStructureID = "5a000000-0000-4000-8000-000000000002"

// loadBoardPlan loads the board plan fixture with each old text replaced by the new one after it.
func loadBoardPlan(t *testing.T, oldNew ...string) *CompensationPlan {
	t.Helper()
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)
	yaml := loadAuthoringFixture(t, "board-plan")
	for i := 0; i < len(oldNew); i += 2 {
		yaml = replaceInYAML(t, yaml, oldNew[i], oldNew[i+1])
	}
	plan, errs, err := p.Load(yaml)
	require.NoError(t, err)
	require.NotNil(t, plan, "validation errors: %v", errs)
	return plan
}

func TestBoardPlanSettings_ReadsAPlan(t *testing.T) {
	plan := loadBoardPlan(t,
		"      width: 2\n      height: 2\n", "      width: 3\n      height: 1\n",
		"max_cascade_depth: 10", "max_cascade_depth: 7")

	got, err := plan.BoardPlanSettings(salesBoard)

	require.NoError(t, err)
	require.Equal(t, BoardPlanSettings{Width: 3, Height: 1, ReEntryEnabled: true, ReEntryPosition: "bottom",
		MaxCascadeDepth: 7, MaxSeatsPerPerson: 1}, got)

	plan = loadBoardPlan(t,
		"re_entry_enabled: true", "re_entry_enabled: false",
		"re_entry_position: bottom", "re_entry_position: sponsor_board")

	got, err = plan.BoardPlanSettings(salesBoard)

	require.NoError(t, err)
	require.False(t, got.ReEntryEnabled)
	require.Equal(t, "sponsor_board", got.ReEntryPosition)
}

func TestBoardPlanSettings_FillsInTheSchemaDefaults(t *testing.T) {
	plan := loadBoardPlan(t, "        max_cascade_depth: 10\n", "", "      max_seats_per_person: 1\n", "")
	schema := loadSchemaJSON(t)
	defaultOf := func(pointer string) int64 { return toInt(t, resolveJSONPointer(t, schema, pointer)["default"]) }

	got, err := plan.BoardPlanSettings(salesBoard)

	require.NoError(t, err)
	require.EqualValues(t, defaultOf("#/$defs/BoardCyclingConfig/properties/max_cascade_depth"), got.MaxCascadeDepth)
	require.EqualValues(t, defaultOf("#/$defs/BoardPlanStructureParams/properties/max_seats_per_person"), got.MaxSeatsPerPerson)
}

func TestBoardPlanSettings_OfAPlanBuiltByHand(t *testing.T) {
	plan := &CompensationPlan{Structures: []StructureConfig{{ID: salesBoard, Type: "board_plan",
		Structure: &MatrixStructureParams{Width: 2, Height: 2, MaxSeatsPerPerson: 2}, resolvedCommission: &BoardPlanCommission{}}}}

	got, err := plan.BoardPlanSettings(salesBoard)

	require.NoError(t, err)
	require.Equal(t, uint8(2), got.MaxSeatsPerPerson)

	plan.Structures[0].resolvedCommission = nil
	_, err = plan.BoardPlanSettings(salesBoard)
	require.ErrorContains(t, err, "holds commission settings of type <nil>")

	plan.Structures[0].resolvedCommission, plan.Structures[0].Structure = &BoardPlanCommission{}, nil
	_, err = plan.BoardPlanSettings(salesBoard)
	require.ErrorContains(t, err, "structure settings <nil>")
}

func TestBoardPlanSettings_RefusesAnotherStructure(t *testing.T) {
	plan := loadBoardPlan(t)

	_, err := plan.BoardPlanSettings("5a000000-0000-4000-8000-000000000001")
	require.ErrorContains(t, err, `has type "unilevel", not "board_plan"`)
	_, err = plan.BoardPlanSettings("5a000000-0000-4000-8000-000000000009")
	require.ErrorContains(t, err, "the plan has no structure 5a000000-0000-4000-8000-000000000009")
}
