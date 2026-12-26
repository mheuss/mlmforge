package config

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// schemaObjects walks a JSON Schema and returns two lists of JSON Pointers.
// open holds each object that owns a plan's settings and takes any key. An
// object here has a properties block, or a type of "object" or a list that
// holds it.
// keyedMaps holds each object whose additionalProperties is a schema, so it
// takes keys the plan author names.
//
// An object owns settings when it is the root, a $defs entry, or reached
// through properties, items or additionalProperties. A oneOf, anyOf or allOf
// branch owns them too when its parent is no object itself. Every if, then,
// else and not only adds rules to the object it sits in.
func schemaObjects(schema map[string]any) (open, keyedMaps []string) {
	var visit func(node any, ptr string, owning bool)
	visit = func(node any, ptr string, owning bool) {
		obj, ok := node.(map[string]any)
		if !ok {
			return
		}
		_, hasProperties := obj["properties"]
		isObject := hasProperties
		switch typ := obj["type"].(type) {
		case string:
			isObject = isObject || typ == "object"
		case []any:
			isObject = isObject || slices.Contains(typ, any("object"))
		}
		if owning && isObject {
			switch extra := obj["additionalProperties"].(type) {
			case bool:
				if extra {
					open = append(open, "#"+ptr)
				}
			case map[string]any:
				keyedMaps = append(keyedMaps, "#"+ptr)
			default:
				open = append(open, "#"+ptr)
			}
		}
		for _, key := range slices.Sorted(maps.Keys(obj)) {
			switch child := obj[key].(type) {
			case map[string]any:
				switch key {
				case "properties", "$defs":
					for _, name := range slices.Sorted(maps.Keys(child)) {
						visit(child[name], ptr+"/"+key+"/"+name, true)
					}
				case "items", "additionalProperties":
					visit(child, ptr+"/"+key, true)
				case "if", "then", "else", "not":
					visit(child, ptr+"/"+key, false)
				}
			case []any:
				if key == "oneOf" || key == "anyOf" || key == "allOf" {
					for i, branch := range child {
						visit(branch, fmt.Sprintf("%s/%s/%d", ptr, key, i), !isObject)
					}
				}
			}
		}
	}
	visit(schema, "", true)
	return open, keyedMaps
}

// readSchema parses the plan schema file.
func readSchema(t *testing.T) map[string]any {
	t.Helper()
	data, err := os.ReadFile(schemaPath(t))
	require.NoError(t, err)
	var schema map[string]any
	require.NoError(t, json.Unmarshal(data, &schema))
	return schema
}

func TestEveryPlanObjectRefusesUnknownSettings(t *testing.T) {
	open, _ := schemaObjects(readSchema(t))

	assert.Empty(t, open, "each of these objects takes any setting; give it \"additionalProperties\": false")
}

func TestOnlyMapsKeyedByAuthorNamesTakeAnyKey(t *testing.T) {
	_, keyedMaps := schemaObjects(readSchema(t))

	assert.Equal(t, []string{
		"#/$defs/BreakawayGenerationConfig/properties/generation_rates",
		"#/$defs/DifferentialConfig/properties/rank_rates",
		"#/$defs/FixedOverrideConfig/properties/rank_rates",
		"#/$defs/GenerationCommissionConfig/properties/generation_rates",
		"#/$defs/GenerationCommissionConfig/properties/max_generations_per_rank",
		"#/$defs/InfinityBonusConfig/allOf/1/then/properties/decreasing_rates",
		"#/$defs/InfinityBonusConfig/properties/decreasing_rates/oneOf/0",
		"#/$defs/LeadershipDevelopmentBonusConfig/properties/rates",
		"#/$defs/MatchingBonusConfig/properties/rates",
		"#/$defs/MatrixCompletionBonusConfig/properties/per_level",
		"#/$defs/RankAdvancementBonusConfig/properties/amounts",
		"#/$defs/RateTable",
		"#/$defs/RateTable/additionalProperties",
		"#/$defs/StreamConfig/properties/additional_per_rank",
		"#/$defs/StreamlineCommission/properties/dynamic_compression",
	}, keyedMaps)
}

func TestSchemaObjectsFindsAPlantedOpenObject(t *testing.T) {
	for name, tc := range map[string]struct {
		planted any
		want    string
	}{
		"at the top of a definition": {
			map[string]any{"type": "object", "properties": map[string]any{"a": true}},
			"#/$defs/Planted",
		},
		"inside a then branch": {
			map[string]any{
				"type": "object", "properties": map[string]any{"a": true, "inner": true}, "additionalProperties": false,
				"allOf": []any{map[string]any{
					"if":   map[string]any{"required": []any{"a"}},
					"then": map[string]any{"properties": map[string]any{"inner": map[string]any{"type": "object", "properties": map[string]any{"b": true}}}},
				}},
			},
			"#/$defs/Planted/allOf/0/then/properties/inner",
		},
		"in a branch of an object or null": {
			map[string]any{"oneOf": []any{map[string]any{"type": "object", "properties": map[string]any{"c": true}}, map[string]any{"type": "null"}}},
			"#/$defs/Planted/oneOf/0",
		},
		"in an allOf branch of a definition that is no object": {
			map[string]any{"allOf": []any{map[string]any{"type": "object", "properties": map[string]any{"d": true}}}},
			"#/$defs/Planted/allOf/0",
		},
		"typed as object or null": {
			map[string]any{"type": []any{"object", "null"}},
			"#/$defs/Planted",
		},
	} {
		t.Run(name, func(t *testing.T) {
			schema := readSchema(t)
			schema["$defs"].(map[string]any)["Planted"] = tc.planted

			open, _ := schemaObjects(schema)

			assert.Equal(t, []string{tc.want}, open)
		})
	}
}

const fullPlan = "valid/full-unilevel.yaml"

// withLineAfter returns the fixture with line added after the first match of after.
func withLineAfter(t *testing.T, fixture, after, line string) []byte {
	t.Helper()
	return replaceInYAML(t, readFixture(t, fixture), after, after+line)
}

// refusedSetting is the error for the unknown setting key in the object at path.
func refusedSetting(path, key string) ValidationError {
	return ValidationError{Path: path, Code: "schema_violation", Message: fmt.Sprintf("additional properties %q not allowed", key), Severity: SeverityError}
}

func TestAnUnknownSettingIsRefusedWhereItIs(t *testing.T) {
	for _, tc := range []struct{ name, fixture, after, line, path string }{
		{"the top level", fullPlan, "name: Premium Unilevel\n", "typo_setting: 1\n", ""},
		{"period", fullPlan, "  payout_lag_days: 7\n", "  typo_setting: 1\n", "/period"},
		{"volume", fullPlan, "  deduct_qualifying_volume: true\n", "  typo_setting: 1\n", "/volume"},
		{"a rank", fullPlan, "    demotion_policy: promotion_only\n", "    typo_setting: 1\n", "/ranks/0"},
		{"a rank's qualification", fullPlan, "        - starter-pack\n", "      typo_setting: 1\n", "/ranks/2/qualification"},
		{"rank tracking", fullPlan, "  track_achieved_rank: true\n", "  typo_setting: 1\n", "/rank_tracking"},
		{"rank features", fullPlan, "  overrides_enabled: true\n", "  typo_setting: 1\n", "/rank_features"},
		{"commission eligibility", fullPlan, "  require_order_in_period: true\n", "  typo_setting: 1\n", "/commission_eligibility"},
		{"an active leg tier", fullPlan, "      max_commission_depth: 3\n", "      typo_setting: 1\n", "/commission_eligibility/active_leg_tiers/0"},
		{"a structure", fullPlan, "    type: unilevel\n", "    typo_setting: 1\n", "/structures/0"},
		{"bonuses", fullPlan, "  board_cycling: null\n", "  typo_setting: 1\n", "/bonuses"},
		{"payout", fullPlan, "  split_payouts_enabled: true\n", "  typo_setting: 1\n", "/payout"},
		{"a payout method", fullPlan, "      fee: 2.50\n", "      typo_setting: 1\n", "/payout/methods/0"},
		{"caps", fullPlan, "  clawback_on_refund: true\n", "  typo_setting: 1\n", "/caps"},
		{"placement", fullPlan, "  donated_placement_restriction: own_downline\n", "  typo_setting: 1\n", "/placement"},
		{"a leg predicate", "valid/leg-quality-plan.yaml", "                min_personal_volume: 200\n", "                typo_setting: 1\n", "/ranks/1/qualification/structures/0/leg_quality/0/predicate"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engineJSON, errs := loadPlan(t, withLineAfter(t, tc.fixture, tc.after, tc.line))

			assert.Nil(t, engineJSON)
			require.Equal(t, []ValidationError{refusedSetting(tc.path, "typo_setting")}, errs)
		})
	}
}

// Each block here is one branch of a oneOf, or sits in one. The other branch,
// most often null, adds its own errors. MLM-1356 tracks them, so these cases
// check only the refusal.
func TestAnUnknownSettingInAnOptionalBlockIsRefusedWhereItIs(t *testing.T) {
	for _, tc := range []struct{ name, fixture, after, line, path string }{
		{"a demotion grace period", fullPlan, "        count: 2\n        unit: months\n", "        typo_setting: 1\n", "/ranks/1/demotion_policy/grace"},
		{"a distributor count", fullPlan, "            min_leg_group_volume: 300\n", "            typo_setting: 1\n", "/ranks/2/qualification/structures/0/distributor_count"},
		{"compression", fullPlan, "        rank_threshold: null\n", "        typo_setting: 1\n", "/structures/0/commission/compression"},
		{"pass-up", fullPlan, "        includes_commissions: false\n", "        typo_setting: 1\n", "/structures/0/commission/pass_up"},
		{"a matching bonus", fullPlan, "      - unilevel\n", "    typo_setting: 1\n", "/bonuses/matching"},
		{"a rank advancement bonus", fullPlan, "    pay_once_only: true\n", "    typo_setting: 1\n", "/bonuses/rank_advancement"},
		{"a lifestyle tier", fullPlan, "        grace_periods: 2\n", "        typo_setting: 1\n", "/bonuses/lifestyle/tiers/0"},
		{"a pool", fullPlan, "        equal_share_cap: 5000.00\n      require_admin_confirmation: true\n", "      typo_setting: 1\n", "/bonuses/pool/0"},
		{"a pool's qualification", fullPlan, "        velocity: null\n", "        typo_setting: 1\n", "/bonuses/pool/0/qualification"},
		{"a pool's velocity", fullPlan, "          timeframe_days: 30\n", "          typo_setting: 1\n", "/bonuses/pool/1/qualification/velocity"},
		{"a pool's shares", fullPlan, "        equal_share_cap: 5000.00\n", "        typo_setting: 1\n", "/bonuses/pool/0/shares"},
		{"a holding tank", fullPlan, "    allow_sponsor_change: true\n", "    typo_setting: 1\n", "/placement/holding_tank"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engineJSON, errs := loadPlan(t, withLineAfter(t, tc.fixture, tc.after, tc.line))

			assert.Nil(t, engineJSON)
			assert.Contains(t, errs, refusedSetting(tc.path, "typo_setting"))
		})
	}
}

func TestAMergedBlockIsCheckedAfterTheMerge(t *testing.T) {
	const payout = "\npayout:\n  base_currency: USD\n"
	t.Run("known settings", func(t *testing.T) {
		doc := replaceInYAML(t, readFixture(t, "valid/binary-plan.yaml"), payout, "\npayout:\n  <<: {base_currency: USD}\n")

		engineJSON, errs := loadPlan(t, doc)

		assert.Empty(t, errs)
		assert.NotNil(t, engineJSON)
	})
	t.Run("an unknown setting", func(t *testing.T) {
		doc := replaceInYAML(t, readFixture(t, "valid/binary-plan.yaml"), payout, "\npayout:\n  <<: {base_currency: USD, typo_setting: 1}\n")

		engineJSON, errs := loadPlan(t, doc)

		assert.Nil(t, engineJSON)
		require.Equal(t, []ValidationError{refusedSetting("/payout", "typo_setting")}, errs)
	})
}

func TestAnUnknownSettingInAStreamlineLevelIsRefusedThere(t *testing.T) {
	doc := withLineAfter(t, "valid/streamline-plan.yaml", "        \"1\":\n          min_rank: Affiliate\n", "          typo_setting: 1\n")

	engineJSON, errs := loadPlan(t, doc)

	assert.Nil(t, engineJSON)
	level := fmt.Sprintf("/structures/%d/commission/dynamic_compression/1", structureIndex(t, doc, "StreamlineTree"))
	require.Equal(t, []ValidationError{refusedSetting(level, "typo_setting")}, errs)
}

// The second error comes from the block's null branch. MLM-1356 tracks it.
func TestAnUnknownSettingInANullableBlockGetsTwoErrors(t *testing.T) {
	doc := replaceInYAML(t, readFixture(t, "valid/binary-plan.yaml"), "        cap_per_period: 5000.00\n", "        cap_per_perod: 5000.00\n")

	engineJSON, errs := loadPlan(t, doc)

	assert.Nil(t, engineJSON)
	pairing := fmt.Sprintf("/structures/%d/commission/pairing", structureIndex(t, doc, "BinaryTree"))
	require.Equal(t, []ValidationError{
		refusedSetting(pairing, "cap_per_perod"),
		{Path: pairing, Code: "schema_violation", Message: fmt.Sprintf("at '%s': got object, want null", pairing), Severity: SeverityError},
	}, errs)
}
