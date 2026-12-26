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
// object here has "type": "object" or a properties block.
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
		isObject := obj["type"] == "object" || hasProperties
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
	} {
		t.Run(name, func(t *testing.T) {
			schema := readSchema(t)
			schema["$defs"].(map[string]any)["Planted"] = tc.planted

			open, _ := schemaObjects(schema)

			assert.Equal(t, []string{tc.want}, open)
		})
	}
}
