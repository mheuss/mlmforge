package config

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mlmforge/mlmforge/internal/dec"
)

// A key holding "/" and "~". RFC 6901 writes it as "a~1b~0c" in a JSON Pointer.
const (
	slashTildeKey     = "a/b~c"
	slashTildeEscaped = "a~1b~0c"
)

// tooLongNumber is longer than dec.Parse reads, so YAML conversion refuses it.
var tooLongNumber = strings.Repeat("1", 70)

func pathsWithCode(errs []ValidationError, code string) []string {
	var paths []string
	for _, e := range errs {
		if e.Code == code {
			paths = append(paths, e.Path)
		}
	}
	return paths
}

func TestSchemaPathEscapesAMapKey(t *testing.T) {
	minimal := readFixture(t, "valid/minimal-unilevel.yaml")
	doc := replaceInYAML(t, minimal, "      rate_table:\n", "      rate_table:\n        \""+slashTildeKey+"\":\n          \"1\": not-a-number\n")

	_, errs := loadPlan(t, doc)

	assert.Contains(t, pathsWithCode(errs, "schema_violation"), "/structures/0/commission/rate_table/"+slashTildeEscaped+"/1")
}

func TestSchemaMessageEscapesAMapKeyOnce(t *testing.T) {
	minimal := readFixture(t, "valid/minimal-unilevel.yaml")
	doc := replaceInYAML(t, minimal, "      rate_table:\n", "      rate_table:\n        \""+slashTildeKey+"\":\n          \"1\": not-a-number\n")

	_, errs := loadPlan(t, doc)

	var messages []string
	for _, e := range errs {
		if strings.Contains(e.Message, slashTildeEscaped) {
			messages = append(messages, e.Message)
		}
		assert.NotContains(t, e.Message, "~01", "a key escaped twice")
		assert.NotContains(t, e.Message, "~00", "a key escaped twice")
	}
	assert.NotEmpty(t, messages, "no message names the escaped key: %v", errs)
}

func TestYAMLPathEscapesAMapKey(t *testing.T) {
	minimal := readFixture(t, "valid/minimal-unilevel.yaml")
	doc := replaceInYAML(t, minimal, "      rate_table:\n", "      rate_table:\n        \""+slashTildeKey+"\":\n          \"1\": "+tooLongNumber+"\n")

	_, errs := loadPlan(t, doc)

	assert.Contains(t, pathsWithCode(errs, "invalid_number"), "/structures/0/commission/rate_table/"+slashTildeEscaped+"/1")
}

func TestYAMLPathEscapesWholeAtTheCut(t *testing.T) {
	// The cut falls on the "~", so cutting after escaping would split "~0".
	key := strings.Repeat("k", maxPathKey-1) + "~tail"
	minimal := readFixture(t, "valid/minimal-unilevel.yaml")
	doc := replaceInYAML(t, minimal, "      rate_table:\n", "      rate_table:\n        \""+key+"\":\n          \"1\": "+tooLongNumber+"\n")

	_, errs := loadPlan(t, doc)

	want := "/structures/0/commission/rate_table/" + strings.Repeat("k", maxPathKey-1) + "~0.../1"
	assert.Contains(t, pathsWithCode(errs, "invalid_number"), want)
}

func TestRulePathsEscapeLevelAndRankKeys(t *testing.T) {
	levels := validateU8MapKeys(map[string]dec.Amount{slashTildeKey: dec.MustParse("0.01")}, "/bonuses/matching/rates")
	require.Len(t, levels, 1)
	assert.Equal(t, "/bonuses/matching/rates/"+slashTildeEscaped, levels[0].Path)

	ranks := validateRateTableU8Keys(map[string]map[string]dec.Amount{slashTildeKey: {"x": dec.MustParse("0.01")}}, "/bonuses/fast_start/rate_table")
	require.Len(t, ranks, 1)
	assert.Equal(t, "/bonuses/fast_start/rate_table/"+slashTildeEscaped+"/x", ranks[0].Path)
}

func TestRulePathsEscapeADynamicCompressionLevel(t *testing.T) {
	plan := minimalPlan()
	plan.Structures[0].Type = "streamline"
	plan.Structures[0].resolvedCommission = &StreamlineCommission{
		DynamicCompression: map[string]StreamlineLevel{slashTildeKey: {MinRank: "Nobody", Percent: dec.MustParse("2")}},
	}

	errs := validateBusinessRules(plan)

	base := "/structures/0/commission/dynamic_compression/" + slashTildeEscaped
	assert.Contains(t, pathsWithCode(errs, "invalid_level_key"), base)
	assert.Contains(t, pathsWithCode(errs, "percent_out_of_range"), base+"/percent")
	assert.Contains(t, pathsWithCode(errs, "undefined_reference"), base+"/min_rank")
}

func TestEnvelopePathEscapesAMapKey(t *testing.T) {
	plan := minimalPlanWithCommission()
	plan.Structures[0].resolvedCommission.(*UnilevelCommission).RateTable[slashTildeKey] = map[string]dec.Amount{"1": dec.MustParse("0.00000000001")}

	assert.Contains(t, pathsWithCode(envelopeErrors(plan), "out_of_envelope"), "/structures/0/commission/rate_table/"+slashTildeEscaped+"/1")
}

func TestMinorUnitPathsEscapeMapKeys(t *testing.T) {
	half := dec.MustParse("2.005")
	plan := minimalPlan()
	plan.Bonuses.RankAdvancement = &RankAdvancementBonusConfig{Amounts: map[string]dec.Amount{slashTildeKey: half}}
	plan.Bonuses.MatrixCompletion = &MatrixCompletionBonusConfig{PerLevel: map[string]dec.Amount{slashTildeKey: half}}

	var paths []string
	for _, e := range validateMinorUnits(plan) {
		paths = append(paths, e.Path)
	}

	assert.Contains(t, paths, "/bonuses/rank_advancement/amounts/"+slashTildeEscaped)
	assert.Contains(t, paths, "/bonuses/matrix_completion/per_level/"+slashTildeEscaped)
}
