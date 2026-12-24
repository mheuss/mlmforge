package config

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/mlmforge/mlmforge/internal/dec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// longNameSize is the length of each name longNamed returns.
const longNameSize = 1000

// longNamed returns a long name that starts with tag.
func longNamed(tag string) string {
	return tag + strings.Repeat("z", longNameSize-len(tag))
}

func TestEveryRuleMessageCutsLongNames(t *testing.T) {
	one := dec.MustParse("1")
	two := dec.MustParse("2")
	negative := dec.MustParse("-1")
	depth := uint8(0)
	missing := longNamed("missing")
	base, silver, structure := longNamed("base"), longNamed("silver"), longNamed("structure")
	rates := map[string]dec.Amount{missing: one}

	ranks := minimalPlan()
	ranks.Structures[0].Name = structure
	ranks.Period.StartDate = &missing
	ranks.Volume.BaseCurrency = longNamed("volume")
	ranks.Payout.BaseCurrency = longNamed("payout")
	ranks.Ranks = []RankDefinition{
		{Name: base, Ordinal: 0, Qualification: RankQualification{
			RequiredProducts: []string{longNamed("product")},
			Window:           &RankQualificationWindow{ThresholdRank: missing},
			Tenure:           &TenureRequirement{ThresholdRank: missing},
			Structures: []StructureQualification{{
				Structure: structure, PersonalVolume: one,
				DistributorCount: &DistributorCountRequirement{},
				LegQuality:       []LegQualityRequirement{{Predicate: LegPredicate{Type: "contains_personal_volume"}}},
			}},
		}},
		{Name: silver, Ordinal: 2, QualifiedStructures: []string{missing}, Qualification: RankQualification{
			Window: &RankQualificationWindow{ThresholdRank: base, QualifyingPeriods: 2, WindowPeriods: 1},
			Structures: []StructureQualification{
				{Structure: missing, MaxGroupVolumePerLeg: negative, MaxGroupVolumePerLegFraction: two, PersonalVolume: negative},
				{Structure: structure, GroupVolume: one, MaxGroupVolumePerLeg: one, MaxGroupVolumePerLegFraction: one,
					DistributorCount: &DistributorCountRequirement{MinRank: missing, SearchMode: "first_levels", SearchDepth: &depth},
					LegQuality: []LegQualityRequirement{
						{Predicate: LegPredicate{Type: "contains_rank", MinRank: missing}},
						{Predicate: LegPredicate{Type: "contains_rank", MinRank: silver}},
					}},
				{Structure: structure, DistributorCount: &DistributorCountRequirement{MinRank: silver}},
			},
		}},
		{Name: silver, Ordinal: 2},
		{Name: longNamed("late"), Ordinal: 5},
		{Name: longNamed("early"), Ordinal: 4},
	}

	add := func(plan *CompensationPlan, kind string, commission Commission) {
		plan.Structures = append(plan.Structures, StructureConfig{
			ID: PlanStructureID(fmt.Sprintf("5a000000-0000-4000-8000-%012d", len(plan.Structures)+1)), Name: longNamed(fmt.Sprintf("s%d", len(plan.Structures))),
			Type: kind, resolvedCommission: commission,
		})
	}
	others := minimalPlan()
	others.Structures[0].Name = structure
	others.Structures[0].Structure = &MatrixStructureParams{Width: 200, Height: 200, SpilloverDirection: missing}
	others.Structures = append(others.Structures, others.Structures[0])
	add(others, "unilevel", &UnilevelCommission{
		RateTable:   map[string]map[string]dec.Amount{missing: {missing: one, "1": one, strings.Repeat("0", longNameSize-1) + "1": one}},
		Compression: &CompressionConfig{Mode: "skip_below_rank", RankThreshold: &missing},
	})
	add(others, "matrix", &MatrixCommission{Compression: &CompressionConfig{Mode: "skip_below_rank"}})
	add(others, "generation", &GenerationCommission{Generation: GenerationCommissionConfig{
		MaxGenerations: 1, BoundaryRank: missing, MaxGenerationsPerRank: map[string]uint8{missing: 1}}})
	add(others, "stairstep", &StairstepCommission{Breakaway: &BreakawayConfig{ThresholdRank: missing, Overrides: OverrideStrategy{
		Type: "multi_tier", Differential: &DifferentialConfig{RankRates: rates, MinOverride: MinOverride{Type: missing}},
		FixedOverride: &FixedOverrideConfig{RankRates: rates}, Generation: &BreakawayGenerationConfig{MaxGenerations: 1, BoundaryRank: missing}}}})
	add(others, "stairstep", &StairstepCommission{Breakaway: &BreakawayConfig{Overrides: OverrideStrategy{
		Type: "multi_tier", Tiers: make([]BreakawayTier, 256), Differential: &DifferentialConfig{MinOverride: MinOverride{Type: "rate", Value: two}}}}})
	add(others, "stairstep", &StairstepCommission{Breakaway: &BreakawayConfig{Overrides: OverrideStrategy{
		Type: "multi_tier", Tiers: []BreakawayTier{{Rate: two}}, Differential: &DifferentialConfig{MinOverride: MinOverride{Type: "currency", Value: negative}}}}})
	add(others, "streamline", &StreamlineCommission{
		DynamicCompression: map[string]StreamlineLevel{missing: {MinRank: missing}}, Streams: &StreamConfig{}})
	add(others, "streamline", &StreamlineCommission{Streams: &StreamConfig{AdditionalPerRank: map[string]uint8{missing: 1}}})
	add(others, "binary", &BinaryCommission{Pairing: &PairingConfig{CarryForwardCap: &one, VolumeAfterPayout: missing}})
	others.Bonuses = BonusConfig{
		Matching:        &MatchingBonusConfig{MatchedCommissionTypes: []string{missing}},
		RankAdvancement: &RankAdvancementBonusConfig{Amounts: rates},
		Lifestyle:       &LifestyleBonusConfig{Tiers: []LifestyleTier{{MinRank: missing}}},
		Pool:            []PoolBonusConfig{{Name: missing, Qualification: PoolQualification{MinRank: &missing}}},
	}
	others.Placement.HoldingTank = &HoldingTankConfig{ApplicableStructures: []string{missing}}

	uncut := strings.Repeat("z", 65)
	cut := fmt.Sprintf("(%d bytes)", longNameSize)
	reached := 0
	for _, plan := range []*CompensationPlan{ranks, others} {
		for _, e := range validateBusinessRules(plan) {
			require.NotEqual(t, "too_many_errors", e.Code)
			assert.NotContains(t, e.Message, uncut, "%s at %.80s", e.Code, e.Path)
			assert.Less(t, len(e.Message), 1000, "%s at %.80s", e.Code, e.Path)
			if strings.Contains(e.Message, cut) {
				reached++
			}
		}
	}
	// Fewer means the plans above stopped reaching some rules.
	assert.GreaterOrEqual(t, reached, 66, "messages that name a long name")
}

func TestNoMessageQuotesPlanTextWithoutCuttingIt(t *testing.T) {
	for _, file := range []string{"rules.go", "rules_money.go", "translate.go", "types.go"} {
		source, err := os.ReadFile(file)
		require.NoError(t, err)
		assert.NotContains(t, string(source), "%q", "%s contains %%q; quote plan text with quoteKey", file)
	}
}

func TestALoadErrorCutsALongStructureName(t *testing.T) {
	const size = 100_000
	name := strings.Repeat("a", size)
	var table strings.Builder
	table.WriteString("      rate_table:\n        Associate: &row {")
	for level := range 256 {
		fmt.Fprintf(&table, "\"%d\": 0.0001, ", level)
	}
	table.WriteString("}\n")
	// Share one row enough times to make the decode fail.
	for rank := range 175 {
		fmt.Fprintf(&table, "        R%d: *row\n", rank)
	}
	plan := replaceInYAML(t, readFixture(t, "valid/minimal-unilevel.yaml"),
		"      rate_table:\n        Associate:\n", table.String()+"        Unused:\n")
	plan = []byte(strings.ReplaceAll(string(plan), "Primary", name))
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)

	engineJSON, errs, err := p.LoadAndValidate(plan)

	require.Error(t, err, "expected the shared row to make the load fail")
	assert.Nil(t, engineJSON)
	assert.Empty(t, errs)
	require.Less(t, len(err.Error()), 1000)
	assert.Contains(t, err.Error(), `structure "`+name[:64]+`"... (100000 bytes) commission: `)
}

func TestAMissingCommissionErrorCutsALongStructureName(t *testing.T) {
	name := longNamed("Primary")

	err := resolveCommissions(&CompensationPlan{Structures: []StructureConfig{{Name: name}}})

	require.EqualError(t, err, `structure "`+name[:64]+`"... (1000 bytes) has no commission block`)
}

func TestAMissingRanksWarningLimitsItsList(t *testing.T) {
	const ten = `"Rank00", "Rank01", "Rank02", "Rank03", "Rank04", "Rank05", "Rank06", "Rank07", "Rank08", "Rank09"`
	cases := []struct {
		missing int
		list    string
	}{
		{1, `"Rank00"`},
		{10, ten},
		{11, ten + " and 1 more"},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprint(tc.missing), func(t *testing.T) {
			plan := minimalPlanWithCommission()
			plan.Ranks = plan.Ranks[:1]
			for i := range tc.missing {
				plan.Ranks = append(plan.Ranks, RankDefinition{Name: fmt.Sprintf("Rank%02d", i), Ordinal: uint16(i + 2)})
			}

			errs := validateBusinessRules(plan)

			require.Len(t, errs, 1, "errors: %v", errs)
			assert.Equal(t, "incomplete_rate_table", errs[0].Code)
			assert.Equal(t, `structure "Primary" rate_table is missing ranks: `+tc.list, errs[0].Message)
		})
	}
}

func TestAGapInStreamlineLevelsIsNamed(t *testing.T) {
	plan := minimalPlan()
	levels := map[string]StreamlineLevel{}
	for i := 1; i <= 200; i++ {
		if i != 150 {
			levels[fmt.Sprint(i)] = StreamlineLevel{}
		}
	}
	plan.Structures[0].Type = "streamline"
	plan.Structures[0].resolvedCommission = &StreamlineCommission{CommissionableDepth: 200, DynamicCompression: levels}

	errs := validateStreamlineCommission(plan)

	require.Len(t, errs, 1, "errors: %v", errs)
	assert.Equal(t, "non_sequential_levels", errs[0].Code)
	assert.Equal(t, "levels must be sequential starting from 1, got level 151 where level 150 belongs", errs[0].Message)
}

func TestARepeatedStreamlineLevelIsNamed(t *testing.T) {
	const second = "        \"2\":\n          min_rank: Affiliate\n"
	doc := replaceInYAML(t, readFixture(t, "valid/streamline-plan.yaml"), second,
		"        \"01\": {min_rank: Affiliate, percent: 0.10}\n"+second)

	engineJSON, errs := loadPlan(t, doc)

	assert.Nil(t, engineJSON)
	require.Equal(t, []ValidationError{{
		Path:     "/structures/1/commission/dynamic_compression",
		Code:     "non_sequential_levels",
		Message:  "levels must be sequential starting from 1, but level 1 is given more than once",
		Severity: SeverityError,
	}}, errs)
}

func TestRuleErrorsAreTheSameEveryRun(t *testing.T) {
	const entries = 20
	amounts := map[string]dec.Amount{}
	counts := map[string]uint8{}
	badLevels := map[string]StreamlineLevel{}
	badPercents := map[string]StreamlineLevel{}
	table := map[string]map[string]dec.Amount{}
	for i := range entries {
		name := fmt.Sprintf("Unknown%02d", i)
		amounts[name] = dec.MustParse("1")
		counts[name] = 1
		badLevels[name] = StreamlineLevel{}
		badPercents[fmt.Sprint(i+1)] = StreamlineLevel{MinRank: name, Percent: dec.MustParse("2")}
		table[name] = map[string]dec.Amount{"x": dec.MustParse("0")}
	}
	stairstep := func(overrides OverrideStrategy) *CompensationPlan {
		plan := minimalPlan()
		plan.Structures[0].resolvedCommission = &StairstepCommission{Breakaway: &BreakawayConfig{Overrides: overrides}}
		return plan
	}
	streamline := func(c StreamlineCommission) *CompensationPlan {
		plan := minimalPlan()
		plan.Structures[0].Type = "streamline"
		plan.Structures[0].resolvedCommission = &c
		return plan
	}
	generation := minimalPlanWithGenerationStructure()
	generation.Structures[0].resolvedCommission.(*GenerationCommission).Generation.MaxGenerationsPerRank = counts
	advancement := minimalPlan()
	advancement.Bonuses.RankAdvancement = &RankAdvancementBonusConfig{Amounts: amounts}
	fastStart := minimalPlan()
	fastStart.Bonuses.FastStart = &FastStartBonusConfig{RateTable: table}

	cases := []struct {
		name string
		path string
		plan *CompensationPlan
	}{
		{"max_generations_per_rank", "/max_generations_per_rank", generation},
		{"differential rank_rates", "/differential/rank_rates", stairstep(OverrideStrategy{Differential: &DifferentialConfig{RankRates: amounts}})},
		{"fixed_override rank_rates", "/fixed_override/rank_rates", stairstep(OverrideStrategy{FixedOverride: &FixedOverrideConfig{RankRates: amounts}})},
		{"dynamic_compression ranks", "/min_rank", streamline(StreamlineCommission{DynamicCompression: badPercents})},
		{"dynamic_compression percents", "/percent", streamline(StreamlineCommission{DynamicCompression: badPercents})},
		{"dynamic_compression levels", "/dynamic_compression/Unknown", streamline(StreamlineCommission{DynamicCompression: badLevels})},
		{"additional_per_rank", "/additional_per_rank", streamline(StreamlineCommission{Streams: &StreamConfig{AdditionalPerRank: counts}})},
		{"rank_advancement amounts", "/rank_advancement/amounts", advancement},
		{"rate table keys", "/fast_start/rate_table", fastStart},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			first := validateBusinessRules(tc.plan)
			at := 0
			for _, e := range first {
				if strings.Contains(e.Path, tc.path) {
					at++
				}
			}
			require.Equal(t, entries, at, "errors at %s: %v", tc.path, first)
			for range 10 {
				require.Equal(t, first, validateBusinessRules(tc.plan))
			}
		})
	}
}
