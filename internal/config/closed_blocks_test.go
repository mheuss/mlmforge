package config

import (
	"fmt"
	"strings"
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

func TestAStructureRefusesABlockItsTypeDoesNotHave(t *testing.T) {
	boardPlan := struct{ fixture, structure, block string }{
		"valid/board-plan.yaml", "Sales Board", "      max_seats_per_person: 1\n    commission:\n",
	}
	cases := map[string]struct {
		plan   struct{ fixture, structure, block string }
		blocks []string
	}{"board_plan": {boardPlan, []string{"pruning"}}}
	for kind, plan := range commissionBlocks {
		if kind != "matrix" {
			cases[kind] = struct {
				plan   struct{ fixture, structure, block string }
				blocks []string
			}{plan, []string{"structure", "pruning"}}
		}
	}
	for kind, tc := range cases {
		for _, block := range tc.blocks {
			t.Run(kind+" "+block, func(t *testing.T) {
				anchor := tc.plan.block
				at := strings.LastIndex(anchor, "    commission:\n")
				doc := replaceInYAML(t, readFixture(t, tc.plan.fixture), anchor, anchor[:at]+"    "+block+": {}\n"+anchor[at:])

				engineJSON, errs := loadPlan(t, doc)

				assert.Nil(t, engineJSON)
				require.Equal(t, []ValidationError{{
					Path:     fmt.Sprintf("/structures/%d/%s", structureIndex(t, doc, tc.plan.structure), block),
					Code:     "schema_violation",
					Message:  fmt.Sprintf("a structure of this type takes no %q block", block),
					Severity: SeverityError,
				}}, errs)
			})
		}
	}
}

func TestABoardPlanStillTakesMaxSeatsPerPerson(t *testing.T) {
	doc := readFixture(t, "valid/board-plan.yaml")
	require.Contains(t, string(doc), "max_seats_per_person:")

	engineJSON, errs := loadPlan(t, doc)

	assert.Empty(t, errs)
	assert.NotNil(t, engineJSON)
}

func TestAStructureWithNoTypeGetsOneError(t *testing.T) {
	doc := replaceInYAML(t, readFixture(t, "valid/matrix-plan.yaml"), "    type: matrix\n", "")

	engineJSON, errs := loadPlan(t, doc)

	assert.Nil(t, engineJSON)
	require.Equal(t, []ValidationError{{
		Path:     "/structures/0",
		Code:     "schema_violation",
		Message:  "at '/structures/0': missing property 'type'",
		Severity: SeverityError,
	}}, errs)
}
