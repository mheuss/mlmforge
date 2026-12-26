package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestPipelineAllValidFixtures(t *testing.T) {
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)

	tests := []struct {
		fixture        string
		name           string
		structureTypes []string
	}{
		{"valid/minimal-unilevel.yaml", "Starter Unilevel", []string{"unilevel"}},
		{"valid/full-unilevel.yaml", "Premium Unilevel", []string{"unilevel"}},
		{"valid/binary-plan.yaml", "Classic Binary", []string{"binary"}},
		{"valid/binary-cycle-step-plan.yaml", "Binary Cycle Step", []string{"binary"}},
		{"valid/hybrid-plan.yaml", "Hybrid Unilevel-Binary", []string{"unilevel", "binary"}},
		{"valid/matrix-plan.yaml", "Forced Matrix 3x7", []string{"matrix"}},
		{"valid/stairstep-plan.yaml", "Classic Stairstep Breakaway", []string{"stairstep"}},
		{"valid/multi-tier-stairstep-plan.yaml", "Multi-Tier Stairstep Breakaway", []string{"stairstep"}},
		{"valid/generation-plan.yaml", "Generation Override Plan", []string{"generation"}},
		{"valid/streamline-plan.yaml", "Streamline Direct", []string{"unilevel", "streamline"}},
		{"valid/board-plan.yaml", "Sales Board Plan", []string{"unilevel", "board_plan"}},
		{"valid/leg-quality-plan.yaml", "Leg Quality Plan", []string{"unilevel"}},
		{"valid/windowed-rank-plan.yaml", "Windowed Rank Plan", []string{"unilevel"}},
		{"valid/tenure-rank-plan.yaml", "Tenure Rank Plan", []string{"unilevel"}},
		{"valid/leg-cap-fraction-plan.yaml", "Leg Cap Fraction Plan", []string{"unilevel"}},
	}

	for _, tt := range tests {
		t.Run(tt.fixture, func(t *testing.T) {
			yamlBytes := readFixture(t, tt.fixture)
			jsonBytes, errs, err := p.LoadAndValidate(yamlBytes)

			require.NoError(t, err, "no infrastructure error expected")
			assert.False(t, hasErrors(errs), "no hard errors expected, got: %v", errs)
			require.NotNil(t, jsonBytes, "valid fixture should produce JSON output")

			var doc map[string]any
			require.NoError(t, json.Unmarshal(jsonBytes, &doc))

			assert.Equal(t, tt.name, doc["name"])

			structures, ok := doc["structures"].([]any)
			require.True(t, ok, "structures should be an array")
			require.Len(t, structures, len(tt.structureTypes))

			for i, expectedType := range tt.structureTypes {
				s := structures[i].(map[string]any)
				assert.Equal(t, expectedType, s["type"], "structure %d type", i)
				_, hasConfig := s["config"]
				assert.True(t, hasConfig, "structure %d should have a config object", i)
			}
		})
	}
}

func TestPipelineInvalidFixtureReturnsErrors(t *testing.T) {
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)

	yamlBytes := readFixture(t, "invalid/missing-name.yaml")
	jsonBytes, errs, err := p.LoadAndValidate(yamlBytes)

	require.NoError(t, err, "no infrastructure error expected")
	require.NotEmpty(t, errs, "missing-name fixture should produce errors")
	assert.Nil(t, jsonBytes, "invalid fixture should not produce JSON output")

	for _, e := range errs {
		assert.Equal(t, SeverityError, e.Severity)
	}
}

func TestPipelineSchemaErrorsBlockBusinessRules(t *testing.T) {
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)

	yamlBytes := readFixture(t, "invalid/missing-name.yaml")
	_, errs, err := p.LoadAndValidate(yamlBytes)

	require.NoError(t, err)
	require.NotEmpty(t, errs)

	// All errors should be schema violations. Business rules never ran.
	for _, e := range errs {
		assert.Equal(t, "schema_violation", e.Code,
			"expected only schema_violation errors, got %q: %s", e.Code, e.Message)
	}
}

func TestPipelineWarningsAllowJSON(t *testing.T) {
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)

	yamlBytes := readFixture(t, "valid/minimal-unilevel.yaml")
	// Set payout_lag_days to 45, which triggers a warning (>30).
	yamlBytes = replaceInYAML(t, yamlBytes, "payout_lag_days: 14", "payout_lag_days: 45")

	jsonBytes, errs, err := p.LoadAndValidate(yamlBytes)

	require.NoError(t, err, "no infrastructure error expected")
	require.NotNil(t, jsonBytes, "warnings should not block JSON output")

	// Verify at least one warning exists.
	var hasWarning bool
	for _, e := range errs {
		if e.Severity == SeverityWarning {
			hasWarning = true
			break
		}
	}
	assert.True(t, hasWarning, "errs should contain at least one warning")
}

// TestPipelineCommissionContentRoundTrip runs each valid fixture through the
// full pipeline and verifies that commission content values survive the
// YAML → unmarshal → resolveCommissions → translate → JSON round trip.
// This catches bugs where deserialization silently produces zero-value structs.
func TestPipelineCommissionContentRoundTrip(t *testing.T) {
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)

	tests := []struct {
		fixture string
		// verify is called with the parsed JSON output. It checks commission
		// content values specific to each fixture.
		verify func(t *testing.T, doc map[string]any)
	}{
		{
			fixture: "valid/minimal-unilevel.yaml",
			verify: func(t *testing.T, doc map[string]any) {
				cfg := structureConfig(t, doc, 0)
				lc := cfg["level_commission"].(map[string]any)
				assert.Equal(t, float64(5), lc["commissionable_depth"])
				rt := lc["rate_table"].(map[string]any)
				assoc := rt["Associate"].(map[string]any)
				assert.Equal(t, 0.05, assoc["1"])
				assert.Equal(t, 0.04, assoc["2"])
			},
		},
		{
			fixture: "valid/full-unilevel.yaml",
			verify: func(t *testing.T, doc map[string]any) {
				cfg := structureConfig(t, doc, 0)
				lc := cfg["level_commission"].(map[string]any)
				assert.Equal(t, float64(7), lc["commissionable_depth"])

				// Verify pass_up survives the round trip. pass_up is a sibling
				// of level_commission in the translated config, not nested inside it.
				pu, ok := cfg["pass_up"].(map[string]any)
				require.True(t, ok, "full-unilevel should have pass_up in config")
				assert.Equal(t, float64(2), pu["count"])
				assert.Equal(t, false, pu["includes_commissions"])
			},
		},
		{
			fixture: "valid/binary-plan.yaml",
			verify: func(t *testing.T, doc map[string]any) {
				cfg := structureConfig(t, doc, 0)
				bc := cfg["binary_commission"].(map[string]any)
				mode := bc["mode"].(map[string]any)
				pairing, ok := mode["pairing"].(map[string]any)
				require.True(t, ok, "binary mode should contain pairing key")
				assert.Equal(t, 0.10, pairing["percent"])
				assert.Equal(t, "weaker_leg", pairing["calculation"])
				assert.Equal(t, 5000.0, pairing["cap_per_period"])
				assert.Equal(t, "carry_forward", pairing["volume_after_payout"])
			},
		},
		{
			fixture: "valid/hybrid-plan.yaml",
			verify: func(t *testing.T, doc map[string]any) {
				// First structure: unilevel
				uniCfg := structureConfig(t, doc, 0)
				lc := uniCfg["level_commission"].(map[string]any)
				assert.Equal(t, float64(5), lc["commissionable_depth"])

				// Second structure: binary with pairing
				binCfg := structureConfig(t, doc, 1)
				bc := binCfg["binary_commission"].(map[string]any)
				mode := bc["mode"].(map[string]any)
				pairing := mode["pairing"].(map[string]any)
				assert.Equal(t, 0.10, pairing["percent"])
				assert.Equal(t, "weaker_leg", pairing["calculation"])
				assert.Equal(t, "net_off", pairing["volume_after_payout"])
			},
		},
		{
			fixture: "valid/matrix-plan.yaml",
			verify: func(t *testing.T, doc map[string]any) {
				cfg := structureConfig(t, doc, 0)
				lc := cfg["level_commission"].(map[string]any)
				assert.Equal(t, float64(7), lc["commissionable_depth"])
				mp := cfg["matrix_params"].(map[string]any)
				assert.Equal(t, float64(3), mp["width"])
				assert.Equal(t, float64(7), mp["height"])
				assert.Equal(t, "breadth_first", mp["spillover_direction"])
			},
		},
		{
			fixture: "valid/stairstep-plan.yaml",
			verify: func(t *testing.T, doc map[string]any) {
				cfg := structureConfig(t, doc, 0)
				lc := cfg["level_commission"].(map[string]any)
				assert.Equal(t, float64(6), lc["commissionable_depth"])
				bk := cfg["breakaway"].(map[string]any)
				assert.Equal(t, "Supervisor", bk["threshold_rank"])
				assert.Equal(t, true, bk["group_volume_excludes_breakaway"])
				ov := bk["overrides"].(map[string]any)
				assert.Equal(t, "single_walk", ov["type"])
				assert.Equal(t, "differential", ov["override_calculation"])
			},
		},
		{
			fixture: "valid/generation-plan.yaml",
			verify: func(t *testing.T, doc map[string]any) {
				cfg := structureConfig(t, doc, 0)
				assert.Equal(t, true, cfg["level_commissions_enabled"])
				lc := cfg["level_commission"].(map[string]any)
				assert.Equal(t, float64(5), lc["commissionable_depth"])
				gc := cfg["generation_commission"].(map[string]any)
				assert.Equal(t, float64(4), gc["max_generations"])
				assert.Equal(t, "threshold_rank", gc["boundary_mode"])
				assert.Equal(t, "Executive", gc["boundary_rank"])
			},
		},
		{
			fixture: "valid/streamline-plan.yaml",
			verify: func(t *testing.T, doc map[string]any) {
				// Streamline is at index 1 (companion unilevel is at index 0).
				cfg := structureConfig(t, doc, 1)
				sc := cfg["streamline_commission"].(map[string]any)
				assert.Equal(t, float64(10), sc["commissionable_depth"])
				levels := sc["dynamic_compression"].([]any)
				require.Len(t, levels, 6)
				// Levels should be sorted by level number ascending.
				l1 := levels[0].(map[string]any)
				assert.Equal(t, float64(1), l1["level"])
				assert.Equal(t, "Affiliate", l1["min_rank"])
				assert.Equal(t, 0.10, l1["percent"])
				l6 := levels[5].(map[string]any)
				assert.Equal(t, float64(6), l6["level"])
				assert.Equal(t, "Director", l6["min_rank"])
				assert.Equal(t, 0.02, l6["percent"])
			},
		},
		{
			fixture: "valid/board-plan.yaml",
			verify: func(t *testing.T, doc map[string]any) {
				// Board plan is the second structure (index 1).
				cfg := structureConfig(t, doc, 1)
				assert.Equal(t, "Sales Board", cfg["name"])
				assert.Equal(t, float64(2), cfg["width"])
				assert.Equal(t, float64(2), cfg["height"])
				bc := cfg["board_cycling"].(map[string]any)
				assert.Equal(t, 500.0, bc["cycle_commission"])
				assert.Equal(t, true, bc["re_entry_enabled"])
				assert.Equal(t, "bottom", bc["re_entry_position"])
				assert.Equal(t, float64(5), bc["max_cycles_per_period"])
				assert.Equal(t, float64(10), bc["max_cascade_depth"])
				assert.Equal(t, float64(3), bc["stall_threshold_periods"])
				assert.Equal(t, true, bc["inactive_compression"])
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.fixture, func(t *testing.T) {
			yamlBytes := readFixture(t, tt.fixture)
			jsonBytes, errs, err := p.LoadAndValidate(yamlBytes)

			require.NoError(t, err)
			assert.False(t, hasErrors(errs), "no hard errors expected, got: %v", errs)
			require.NotNil(t, jsonBytes)

			var doc map[string]any
			require.NoError(t, json.Unmarshal(jsonBytes, &doc))

			tt.verify(t, doc)
		})
	}
}

// structureConfig extracts the "config" object from the Nth structure in
// the translated JSON output.
func structureConfig(t *testing.T, doc map[string]any, index int) map[string]any {
	t.Helper()
	structures := doc["structures"].([]any)
	require.Greater(t, len(structures), index, "expected at least %d structures", index+1)
	s := structures[index].(map[string]any)
	cfg, ok := s["config"].(map[string]any)
	require.True(t, ok, "structure %d should have a config object", index)
	return cfg
}

func TestPipelinePassUpCountZeroRejected(t *testing.T) {
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)

	yamlBytes := readFixture(t, "invalid/pass-up-count-zero.yaml")
	jsonBytes, errs, err := p.LoadAndValidate(yamlBytes)

	require.NoError(t, err, "no infrastructure error expected")
	require.NotEmpty(t, errs, "pass_up count=0 should produce validation errors")
	assert.Nil(t, jsonBytes, "invalid fixture should not produce JSON output")

	// Schema catches this before business rules run.
	for _, e := range errs {
		assert.Equal(t, SeverityError, e.Severity)
	}
}

func TestPipelinePassUpOnBinaryRejected(t *testing.T) {
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)

	yamlBytes := readFixture(t, "invalid/pass-up-on-binary.yaml")
	jsonBytes, errs, err := p.LoadAndValidate(yamlBytes)

	require.NoError(t, err, "no infrastructure error expected")
	assert.True(t, hasErrors(errs), "pass_up on binary should produce a validation error")
	assert.Nil(t, jsonBytes, "invalid fixture should not produce JSON output")

	// The schema refuses it before the business rule that also does is reached.
	assert.Equal(t, []ValidationError{{
		Path:     "/structures/0/commission",
		Code:     "schema_violation",
		Message:  `additional properties "pass_up" not allowed`,
		Severity: SeverityError,
	}}, errs)
}

func TestPipelineBoardPlanNoUnilevelRejected(t *testing.T) {
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)

	yamlBytes := readFixture(t, "invalid/board-plan-no-unilevel.yaml")
	jsonBytes, errs, err := p.LoadAndValidate(yamlBytes)

	require.NoError(t, err, "no infrastructure error expected")
	assert.True(t, hasErrors(errs), "board_plan without unilevel should produce a validation error")
	assert.Nil(t, jsonBytes, "invalid fixture should not produce JSON output")

	var found bool
	for _, e := range errs {
		if e.Code == "missing_companion_structure" {
			found = true
			assert.Contains(t, e.Message, "companion unilevel")
			break
		}
	}
	assert.Truef(t, found, "expected missing_companion_structure error, got: %v", errs)
}

func TestNewPipelineInvalidSchemaPath(t *testing.T) {
	_, err := NewPipeline("/nonexistent/schema.json")
	require.Error(t, err)
}

func TestNewPipelineMalformedSchema(t *testing.T) {
	tmpFile := filepath.Join(t.TempDir(), "bad-schema.json")
	err := os.WriteFile(tmpFile, []byte(`{"type": "not-a-real-type"}`), 0644)
	require.NoError(t, err)

	_, err = NewPipeline(tmpFile)
	require.Error(t, err)
}

func TestPipelineBadYAMLReturnsParseError(t *testing.T) {
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)

	badYAML := []byte("not: [valid yaml\n  broken")
	jsonBytes, errs, err := p.LoadAndValidate(badYAML)

	require.NoError(t, err, "parse errors are validation errors, not infrastructure errors")
	require.NotEmpty(t, errs)
	assert.Nil(t, jsonBytes)
	assert.Equal(t, "yaml_parse_error", errs[0].Code)
}

// A version 1 document was written against a schema where min_override was a
// bare number. Nothing in the payload separates that reading from this one, so
// the version is what has to reject it. HEU-699.
func TestSchemaRejectsVersionOne(t *testing.T) {
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)
	base := readFixture(t, "valid/stairstep-plan.yaml")
	require.Empty(t, p.validateSchema(base), "base fixture should validate cleanly")
	old := replaceInYAML(t, base, "version: 2", "version: 1")
	errs := p.validateSchema(old)
	require.Len(t, errs, 1, "a version 1 document must be rejected")
	assert.Equal(t, "/version", errs[0].Path)
}

func TestPipelineRefusesANegativePerLegCapAtTheSchema(t *testing.T) {
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)
	base := readFixture(t, "valid/full-unilevel.yaml")
	negative := replaceInYAML(t, base, "max_group_volume_per_leg: 5000", "max_group_volume_per_leg: -1")

	_, errs, err := p.LoadAndValidate(negative)

	require.NoError(t, err)
	require.Len(t, errs, 1, "errors: %v", errs)
	assert.Equal(t, "schema_violation", errs[0].Code)
	assert.Equal(t, "/ranks/3/qualification/structures/0/max_group_volume_per_leg", errs[0].Path)
}

func TestPipelineRefusesAnUnknownStructureQualificationKey(t *testing.T) {
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)
	base := readFixture(t, "valid/full-unilevel.yaml")
	doc := replaceInYAML(t, base, "max_group_volume_per_leg: 5000", "max_group_volume_per_leg: 5000\n          bogus_key: 1")

	_, errs, err := p.LoadAndValidate(doc)

	require.NoError(t, err)
	require.Len(t, errs, 1, "errors: %v", errs)
	assert.Equal(t, "schema_violation", errs[0].Code)
	assert.Equal(t, "/ranks/3/qualification/structures/0", errs[0].Path)
	assert.Contains(t, errs[0].Message, "bogus_key")
}

func TestPipelineRefusesBothPerLegCapsAtTheSchema(t *testing.T) {
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)
	base := readFixture(t, "valid/full-unilevel.yaml")
	doc := replaceInYAML(t, base, "max_group_volume_per_leg: 5000", "max_group_volume_per_leg: 5000\n          max_group_volume_per_leg_fraction: 0.5")

	_, errs, err := p.LoadAndValidate(doc)

	require.NoError(t, err)
	require.Len(t, errs, 1, "errors: %v", errs)
	assert.Equal(t, "schema_violation", errs[0].Code)
	assert.Equal(t, "/ranks/3/qualification/structures/0", errs[0].Path)
	assert.Equal(t, "max_group_volume_per_leg and max_group_volume_per_leg_fraction must not both be above 0", errs[0].Message)
}

func TestPipelineRefusesAPerLegCapFractionAboveOneAtTheSchema(t *testing.T) {
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)
	base := readFixture(t, "valid/full-unilevel.yaml")
	doc := replaceInYAML(t, base, "max_group_volume_per_leg: 5000", "max_group_volume_per_leg_fraction: 1.5")

	_, errs, err := p.LoadAndValidate(doc)

	require.NoError(t, err)
	require.Len(t, errs, 1, "errors: %v", errs)
	assert.Equal(t, "schema_violation", errs[0].Code)
	assert.Equal(t, "/ranks/3/qualification/structures/0/max_group_volume_per_leg_fraction", errs[0].Path)
}

func TestPipelineCarriesAPerLegCapFractionToTheEngine(t *testing.T) {
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)
	base := readFixture(t, "valid/full-unilevel.yaml")
	doc := replaceInYAML(t, base, "max_group_volume_per_leg: 5000", "max_group_volume_per_leg_fraction: 0.5")

	jsonBytes, errs, err := p.LoadAndValidate(doc)

	require.NoError(t, err)
	require.Empty(t, errs)
	var out map[string]any
	require.NoError(t, json.Unmarshal(jsonBytes, &out))
	sq := out["ranks"].([]any)[3].(map[string]any)["qualification"].(map[string]any)["structures"].([]any)[0].(map[string]any)
	assert.Equal(t, 0.5, sq["max_group_volume_per_leg_fraction"])
	assert.Equal(t, 0.0, sq["max_group_volume_per_leg"])
}

func TestPipelineAcceptsBothPerLegCapsAtZero(t *testing.T) {
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)
	base := readFixture(t, "valid/full-unilevel.yaml")
	doc := replaceInYAML(t, base, "max_group_volume_per_leg: 5000", "max_group_volume_per_leg: 0\n          max_group_volume_per_leg_fraction: 0")

	jsonBytes, errs, err := p.LoadAndValidate(doc)

	require.NoError(t, err)
	require.Empty(t, errs)
	require.NotNil(t, jsonBytes)
}

func TestPipelineReportsOnlyATypeErrorForAMistypedCapBesideAFraction(t *testing.T) {
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)
	base := readFixture(t, "valid/full-unilevel.yaml")
	doc := replaceInYAML(t, base, "max_group_volume_per_leg: 5000", "max_group_volume_per_leg: abc\n          max_group_volume_per_leg_fraction: 0.5")

	_, errs, err := p.LoadAndValidate(doc)

	require.NoError(t, err)
	require.Len(t, errs, 1, "errors: %v", errs)
	assert.Equal(t, "schema_violation", errs[0].Code)
	assert.Equal(t, "/ranks/3/qualification/structures/0/max_group_volume_per_leg", errs[0].Path)
}

func TestPipelineReportsOnlyATypeErrorForAMistypedFractionBesideACap(t *testing.T) {
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)
	base := readFixture(t, "valid/full-unilevel.yaml")
	doc := replaceInYAML(t, base, "max_group_volume_per_leg: 5000", "max_group_volume_per_leg: 5000\n          max_group_volume_per_leg_fraction: half")

	_, errs, err := p.LoadAndValidate(doc)

	require.NoError(t, err)
	require.Len(t, errs, 1, "errors: %v", errs)
	assert.Equal(t, "schema_violation", errs[0].Code)
	assert.Equal(t, "/ranks/3/qualification/structures/0/max_group_volume_per_leg_fraction", errs[0].Path)
}

func TestPipelineAcceptsAZeroCapBesideAPositiveFraction(t *testing.T) {
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)
	base := readFixture(t, "valid/full-unilevel.yaml")
	doc := replaceInYAML(t, base, "max_group_volume_per_leg: 5000", "max_group_volume_per_leg: 0\n          max_group_volume_per_leg_fraction: 0.5")

	jsonBytes, errs, err := p.LoadAndValidate(doc)

	require.NoError(t, err)
	require.Empty(t, errs)
	require.NotNil(t, jsonBytes)
}

func TestPipelineAcceptsAZeroFractionBesideAPositiveCap(t *testing.T) {
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)
	base := readFixture(t, "valid/full-unilevel.yaml")
	doc := replaceInYAML(t, base, "max_group_volume_per_leg: 5000", "max_group_volume_per_leg: 5000\n          max_group_volume_per_leg_fraction: 0")

	jsonBytes, errs, err := p.LoadAndValidate(doc)

	require.NoError(t, err)
	require.Empty(t, errs)
	require.NotNil(t, jsonBytes)
}

func TestPipelineRefusesARankOrdinalAboveTheU16MaxAtTheSchema(t *testing.T) {
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)
	base := readFixture(t, "valid/full-unilevel.yaml")
	doc := replaceInYAML(t, base, "ordinal: 2", "ordinal: 65536")

	_, errs, err := p.LoadAndValidate(doc)

	require.NoError(t, err)
	require.Len(t, errs, 1, "errors: %v", errs)
	assert.Equal(t, "schema_violation", errs[0].Code)
	assert.Equal(t, "/ranks/1/ordinal", errs[0].Path)
	assert.Contains(t, errs[0].Message, "maximum")
}

func TestPipelineRefusesANegativeRankOrdinalAtTheSchema(t *testing.T) {
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)
	base := readFixture(t, "valid/full-unilevel.yaml")
	doc := replaceInYAML(t, base, "ordinal: 2", "ordinal: -1")

	_, errs, err := p.LoadAndValidate(doc)

	require.NoError(t, err)
	require.Len(t, errs, 1, "errors: %v", errs)
	assert.Equal(t, "schema_violation", errs[0].Code)
	assert.Equal(t, "/ranks/1/ordinal", errs[0].Path)
	assert.Contains(t, errs[0].Message, "minimum")
}

func TestPipelineRefusesANonFiniteRankThresholdWithoutPanicking(t *testing.T) {
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)
	base := readFixture(t, "valid/full-unilevel.yaml")
	for _, value := range []string{".nan", ".inf", "-.inf"} {
		t.Run(value, func(t *testing.T) {
			doc := replaceInYAML(t, base, "group_volume: 500", "group_volume: "+value)

			var errs []ValidationError
			var loadErr error
			require.NotPanics(t, func() {
				_, errs, loadErr = p.LoadAndValidate(doc)
			})

			require.NoError(t, loadErr)
			require.Len(t, errs, 1, "errors: %v", errs)
			assert.Equal(t, "invalid_number", errs[0].Code)
			assert.Equal(t, "/ranks/1/qualification/structures/0/group_volume", errs[0].Path)
		})
	}
}

func TestPipelineRefusesFirstLevelsWithNullSearchDepth(t *testing.T) {
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)
	doc := replaceInYAML(t, readFixture(t, "valid/full-unilevel.yaml"),
		"search_mode: first_levels\n            search_depth: 3\n",
		"search_mode: first_levels\n            search_depth: null\n")

	jsonBytes, errs, err := p.LoadAndValidate(doc)

	require.NoError(t, err)
	assert.Nil(t, jsonBytes)
	require.NotEmpty(t, errs)
	for _, e := range errs {
		assert.Equal(t, SeverityError, e.Severity, "errors: %v", errs)
		assert.Contains(t, e.Path, "/ranks/2/qualification/structures/0/distributor_count", "errors: %v", errs)
	}
}

func TestPipelineLoadsAnyLevelWithoutSearchDepth(t *testing.T) {
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)
	doc := replaceInYAML(t, readFixture(t, "valid/full-unilevel.yaml"),
		"search_mode: any_level\n            search_depth: 5\n",
		"search_mode: any_level\n")

	jsonBytes, errs, err := p.LoadAndValidate(doc)

	require.NoError(t, err)
	assert.False(t, hasErrors(errs), "errors: %v", errs)
	assert.NotNil(t, jsonBytes)
}

func TestPipelineRefusesAnEmptyDistributorCountAtTheSchema(t *testing.T) {
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)
	base := readFixture(t, "valid/full-unilevel.yaml")
	block := "distributor_count:\n            count: 2\n            min_rank: Builder\n            search_mode: first_levels\n            search_depth: 3\n            total_count: 4\n            min_leg_group_volume: 300\n"
	doc := replaceInYAML(t, base, block, "distributor_count: {}\n")

	jsonBytes, errs, err := p.LoadAndValidate(doc)

	require.NoError(t, err)
	assert.Nil(t, jsonBytes)
	require.NotEmpty(t, errs)
	for _, e := range errs {
		assert.NotContains(t, e.Message, "search_depth", "errors: %v", errs)
	}
	naming := 0
	for _, e := range errs {
		assert.Equal(t, "schema_violation", e.Code, "errors: %v", errs)
		assert.Equal(t, "/ranks/2/qualification/structures/0/distributor_count", e.Path, "errors: %v", errs)
		assert.Equal(t, SeverityError, e.Severity, "errors: %v", errs)
		if strings.Contains(e.Message, "min_rank") && strings.Contains(e.Message, "search_mode") {
			naming++
		}
	}
	assert.Equal(t, 1, naming, "errors: %v", errs)
}

func TestPipelineRefusesAnEmptyDistributorCountMinRankAtTheSchema(t *testing.T) {
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)
	base := readFixture(t, "valid/full-unilevel.yaml")
	doc := replaceInYAML(t, base, "min_rank: Builder\n", "min_rank: \"\"\n")

	jsonBytes, errs, err := p.LoadAndValidate(doc)

	require.NoError(t, err)
	assert.Nil(t, jsonBytes)
	require.NotEmpty(t, errs)
	atField := 0
	for _, e := range errs {
		assert.Equal(t, "schema_violation", e.Code, "errors: %v", errs)
		assert.Equal(t, SeverityError, e.Severity, "errors: %v", errs)
		if e.Path == "/ranks/2/qualification/structures/0/distributor_count/min_rank" {
			atField++
		}
	}
	assert.Equal(t, 1, atField, "errors: %v", errs)
}

func TestPipelineRefusesAnEmptyRequiredNameAtTheSchema(t *testing.T) {
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)

	tests := []struct {
		field   string
		fixture string
		pointer string
	}{
		{"StructureQualification.structure", "valid/full-unilevel.yaml", "/ranks/0/qualification/structures/0/structure"},
		{"RankQualificationWindow.threshold_rank", "valid/windowed-rank-plan.yaml", "/ranks/1/qualification/window/threshold_rank"},
		{"TenureRequirement.threshold_rank", "valid/tenure-rank-plan.yaml", "/ranks/1/qualification/tenure/threshold_rank"},
		{"BreakawayConfig.threshold_rank", "valid/stairstep-plan.yaml", "/structures/0/commission/breakaway/threshold_rank"},
		{"BreakawayGenerationConfig.boundary_rank", "valid/stairstep-plan.yaml", "/structures/0/commission/breakaway/overrides/generation/boundary_rank"},
		{"GenerationCommissionConfig.boundary_rank in threshold_rank mode", "valid/generation-plan.yaml", "/structures/0/commission/generation/boundary_rank"},
		{"LifestyleTier.min_rank", "valid/full-unilevel.yaml", "/bonuses/lifestyle/tiers/0/min_rank"},
		{"PoolBonusConfig.name", "valid/full-unilevel.yaml", "/bonuses/pool/0/name"},
		{"PoolQualification.min_rank in rank_based mode", "valid/full-unilevel.yaml", "/bonuses/pool/0/qualification/min_rank"},
		{"PoolQualification.min_rank in combined mode", "valid/full-unilevel.yaml", "/bonuses/pool/2/qualification/min_rank"},
		{"PaymentMethod.type", "valid/full-unilevel.yaml", "/payout/methods/0/type"},
	}

	for _, tt := range tests {
		t.Run(tt.field, func(t *testing.T) {
			requireEmptyRefusedAtSchema(t, p, tt.fixture, tt.pointer)
		})
	}
}

func TestPipelineRefusesAnEmptyArrayItemAtTheSchema(t *testing.T) {
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)

	tests := []struct {
		field   string
		fixture string
		pointer string
	}{
		{"RankDefinition.qualified_structures", "valid/full-unilevel.yaml", "/ranks/1/qualified_structures/0"},
		{"RankQualification.required_products", "valid/full-unilevel.yaml", "/ranks/2/qualification/required_products/0"},
		{"CommissionEligibility.eligible_statuses", "valid/binary-cycle-step-plan.yaml", "/commission_eligibility/eligible_statuses/0"},
		{"MatchingBonusConfig.matched_commission_types", "valid/full-unilevel.yaml", "/bonuses/matching/matched_commission_types/0"},
		{"SponsorBonusConfig.qualifying_products", "valid/full-unilevel.yaml", "/bonuses/sponsor/qualifying_products/0"},
		{"HoldingTankConfig.applicable_structures", "valid/full-unilevel.yaml", "/placement/holding_tank/applicable_structures/0"},
	}

	for _, tt := range tests {
		t.Run(tt.field, func(t *testing.T) {
			requireEmptyRefusedAtSchema(t, p, tt.fixture, tt.pointer)
		})
	}
}

// requireEmptyRefusedAtSchema empties the string at the pointer in a valid
// fixture and requires the pipeline to refuse it at the schema.
func requireEmptyRefusedAtSchema(t *testing.T, p *Pipeline, fixture, pointer string) {
	t.Helper()
	base := readFixture(t, fixture)
	original := requireStringAtPointer(t, base, pointer)

	baseline := setJSONPointer(t, base, pointer, original)
	_, errs, err := p.LoadAndValidate(baseline)
	require.NoError(t, err)
	require.Empty(t, errs, "fixture %s, written back unchanged through the YAML round trip, must validate before the field is emptied", fixture)

	doc := setJSONPointer(t, base, pointer, "")

	jsonBytes, errs, err := p.LoadAndValidate(doc)

	require.NoError(t, err)
	assert.Nil(t, jsonBytes)
	require.NotEmpty(t, errs)
	atField := 0
	for _, e := range errs {
		assert.Equal(t, "schema_violation", e.Code, "errors: %v", errs)
		if e.Path == pointer {
			atField++
		}
	}
	assert.Equal(t, 1, atField, "want one error at %s, errors: %v", pointer, errs)
}

func TestPipelineAcceptsAnEmptyNameWhereEmptyIsAValue(t *testing.T) {
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)

	type edit struct{ pointer, value string }
	tests := []struct {
		name    string
		fixture string
		edits   []edit
	}{
		{
			"GenerationCommissionConfig.boundary_rank in same_rank mode",
			"valid/generation-plan.yaml",
			[]edit{
				{"/structures/0/commission/generation/boundary_mode", "same_rank"},
				{"/structures/0/commission/generation/boundary_rank", ""},
			},
		},
		{
			"StreamlineLevel.min_rank on an ungated level",
			"valid/streamline-plan.yaml",
			[]edit{
				{"/structures/1/commission/dynamic_compression/1/min_rank", ""},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc := readFixture(t, tt.fixture)
			for _, e := range tt.edits {
				requireStringAtPointer(t, doc, e.pointer)
				doc = setJSONPointer(t, doc, e.pointer, e.value)
			}

			jsonBytes, errs, err := p.LoadAndValidate(doc)

			require.NoError(t, err)
			assert.Empty(t, errs)
			assert.NotNil(t, jsonBytes)
		})
	}
}

// requireStringAtPointer returns the string the YAML document holds at the
// JSON pointer, and fails the test when it holds anything else.
func requireStringAtPointer(t *testing.T, yamlBytes []byte, pointer string) string {
	t.Helper()
	var node any
	require.NoError(t, yaml.Unmarshal(yamlBytes, &node))
	for _, tok := range strings.Split(strings.TrimPrefix(pointer, "/"), "/") {
		node = pointerChild(t, node, tok, pointer)
	}
	s, isString := node.(string)
	require.True(t, isString, "pointer %s targets %v, not a string", pointer, node)
	return s
}

func TestPipelineAcceptsADistributorCountWithOnlyMinRankAndSearchMode(t *testing.T) {
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)
	base := readFixture(t, "valid/full-unilevel.yaml")
	block := "distributor_count:\n            count: 2\n            min_rank: Builder\n            search_mode: first_levels\n            search_depth: 3\n            total_count: 4\n            min_leg_group_volume: 300\n"
	doc := replaceInYAML(t, base, block, "distributor_count:\n            min_rank: Builder\n            search_mode: any_level\n")

	jsonBytes, errs, err := p.LoadAndValidate(doc)

	require.NoError(t, err)
	require.Empty(t, errs)
	require.NotNil(t, jsonBytes)
	var plan map[string]any
	require.NoError(t, json.Unmarshal(jsonBytes, &plan))
	ranks := plan["ranks"].([]any)
	structures := ranks[2].(map[string]any)["qualification"].(map[string]any)["structures"].([]any)
	dc := structures[0].(map[string]any)["distributor_count"].(map[string]any)
	for _, key := range []string{"count", "total_count", "min_leg_group_volume"} {
		v, ok := dc[key]
		require.True(t, ok, "distributor_count lacks %q: %v", key, dc)
		assert.Equal(t, float64(0), v, "distributor_count.%s", key)
	}
}
