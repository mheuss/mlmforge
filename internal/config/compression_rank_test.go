package config

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// compressedPlans maps each structure type that takes compression to a valid
// plan whose first structure has that type, and one of the plan's ranks.
var compressedPlans = map[string]struct{ fixture, structure, rank string }{
	"unilevel":   {"valid/minimal-unilevel.yaml", "Primary", "Associate"},
	"matrix":     {"valid/matrix-plan.yaml", "Matrix", "Builder"},
	"stairstep":  {"valid/stairstep-plan.yaml", "StairstepTree", "Manager"},
	"generation": {"valid/generation-plan.yaml", "GenTree", "Executive"},
}

// withCompression sets the compression block of the plan's first structure.
func withCompression(t *testing.T, fixture string, enabled bool, mode, rank string) []byte {
	t.Helper()
	const commission = "\n    commission:\n"
	block := fmt.Sprintf("      compression: {enabled: %t, mode: %s, rank_threshold: %s}\n", enabled, mode, rank)
	return replaceInYAML(t, readFixture(t, fixture), commission, commission+block)
}

func TestAnUnknownCompressionRankIsRefused(t *testing.T) {
	for kind, plan := range compressedPlans {
		for _, enabled := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s enabled=%t", kind, enabled), func(t *testing.T) {
				engineJSON, errs := loadPlan(t, withCompression(t, plan.fixture, enabled, "skip_below_rank", "Nobody"))

				assert.Nil(t, engineJSON)
				require.Equal(t, []ValidationError{{
					Path:     "/structures/0/commission/compression/rank_threshold",
					Code:     "undefined_reference",
					Message:  `structure "` + plan.structure + `" compression rank_threshold references undefined rank "Nobody"`,
					Severity: SeverityError,
				}}, errs)
			})
		}
	}
}

func TestAnUnknownCompressionRankIsFoundOnALaterStructure(t *testing.T) {
	unknown := "Nobody"
	plan := minimalPlanWithCommission()
	plan.Structures = append(plan.Structures, StructureConfig{
		Name: "Second",
		resolvedCommission: &UnilevelCommission{
			Compression: &CompressionConfig{Mode: "skip_below_rank", RankThreshold: &unknown},
		},
	})

	errs := validateCompression(plan, map[string]bool{"Associate": true})

	require.Len(t, errs, 1)
	assert.Equal(t, "/structures/1/commission/compression/rank_threshold", errs[0].Path)
	assert.Equal(t, `structure "Second" compression rank_threshold references undefined rank "Nobody"`, errs[0].Message)
}

func TestADefinedCompressionRankLoads(t *testing.T) {
	for kind, plan := range compressedPlans {
		t.Run(kind, func(t *testing.T) {
			engineJSON, errs := loadPlan(t, withCompression(t, plan.fixture, true, "skip_below_rank", plan.rank))

			assert.Empty(t, errs)
			assert.NotNil(t, engineJSON)
		})
	}
}

func TestSkipInactiveDoesNotCheckTheCompressionRank(t *testing.T) {
	engineJSON, errs := loadPlan(t, withCompression(t, "valid/minimal-unilevel.yaml", true, "skip_inactive", "Nobody"))

	assert.Empty(t, errs)
	assert.NotNil(t, engineJSON)
}

func TestSkipBelowRankNeedsARankWithoutTheSchema(t *testing.T) {
	empty := ""
	cases := []struct {
		name      string
		threshold *string
		code      string
		message   string
	}{
		{"no rank", nil, "missing_required_field", `structure "Primary" compression rank_threshold is required when mode is skip_below_rank`},
		{"empty rank", &empty, "undefined_reference", `structure "Primary" compression rank_threshold references undefined rank ""`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan := minimalPlanWithCommission()
			plan.Ranks = plan.Ranks[:1]
			plan.Structures[0].resolvedCommission.(*UnilevelCommission).Compression = &CompressionConfig{
				Enabled: true, Mode: "skip_below_rank", RankThreshold: tc.threshold,
			}

			errs := validateBusinessRules(plan)

			require.Equal(t, []ValidationError{{
				Path:     "/structures/0/commission/compression/rank_threshold",
				Code:     tc.code,
				Message:  tc.message,
				Severity: SeverityError,
			}}, errs)
		})
	}
}
