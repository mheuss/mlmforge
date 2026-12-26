package config

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// matrixStructureBlock is the start of the structure block in valid/matrix-plan.yaml.
const matrixStructureBlock = "    structure:\n      width: 3\n"

func TestAMatrixStructureRefusesASettingItDoesNotHave(t *testing.T) {
	for _, tc := range []struct{ name, key, value string }{
		{"a typo", "widht", "3"},
		{"a board plan setting", "max_seats_per_person", "1"},
		{"a board plan setting with a bad value", "max_seats_per_person", "-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			line := fmt.Sprintf("      %s: %s\n", tc.key, tc.value)
			doc := replaceInYAML(t, readFixture(t, "valid/matrix-plan.yaml"), matrixStructureBlock, matrixStructureBlock+line)

			engineJSON, errs := loadPlan(t, doc)

			assert.Nil(t, engineJSON)
			require.Equal(t, []ValidationError{{
				Path:     fmt.Sprintf("/structures/%d/structure", structureIndex(t, doc, "Matrix")),
				Code:     "schema_violation",
				Message:  fmt.Sprintf("additional properties %q not allowed", tc.key),
				Severity: SeverityError,
			}}, errs)
		})
	}
}

// commissionBlocks maps each structure type with an open commission block
// before MLM-248 to a fixture, the structure's name, and the text that starts
// its commission block.
var commissionBlocks = map[string]struct{ fixture, structure, block string }{
	"unilevel":   {"valid/minimal-unilevel.yaml", "Primary", "    commission:\n"},
	"binary":     {"valid/binary-plan.yaml", "BinaryTree", "    commission:\n"},
	"matrix":     {"valid/matrix-plan.yaml", "Matrix", "    commission:\n"},
	"stairstep":  {"valid/stairstep-plan.yaml", "StairstepTree", "    commission:\n"},
	"generation": {"valid/generation-plan.yaml", "GenTree", "    commission:\n"},
	"streamline": {"valid/streamline-plan.yaml", "StreamlineTree", "    commission:\n      commissionable_depth: 10\n"},
}

func TestACommissionBlockRefusesASettingItDoesNotHave(t *testing.T) {
	for kind, plan := range commissionBlocks {
		t.Run(kind, func(t *testing.T) {
			doc := replaceInYAML(t, readFixture(t, plan.fixture), plan.block, plan.block+"      typo_setting: 1\n")

			engineJSON, errs := loadPlan(t, doc)

			assert.Nil(t, engineJSON)
			require.Equal(t, []ValidationError{{
				Path:     fmt.Sprintf("/structures/%d/commission", structureIndex(t, doc, plan.structure)),
				Code:     "schema_violation",
				Message:  `additional properties "typo_setting" not allowed`,
				Severity: SeverityError,
			}}, errs)
		})
	}
}

func TestEveryCommissionFixtureStillLoads(t *testing.T) {
	for kind, plan := range commissionBlocks {
		t.Run(kind, func(t *testing.T) {
			engineJSON, errs := loadPlan(t, readFixture(t, plan.fixture))

			assert.Empty(t, errs)
			assert.NotNil(t, engineJSON)
		})
	}
}

func TestABoardPlanStillTakesMaxSeatsPerPerson(t *testing.T) {
	doc := readFixture(t, "valid/board-plan.yaml")
	require.Contains(t, string(doc), "max_seats_per_person:")

	engineJSON, errs := loadPlan(t, doc)

	assert.Empty(t, errs)
	assert.NotNil(t, engineJSON)
}
