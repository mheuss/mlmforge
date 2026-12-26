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

func TestABoardPlanStillTakesMaxSeatsPerPerson(t *testing.T) {
	doc := readFixture(t, "valid/board-plan.yaml")
	require.Contains(t, string(doc), "max_seats_per_person:")

	engineJSON, errs := loadPlan(t, doc)

	assert.Empty(t, errs)
	assert.NotNil(t, engineJSON)
}
