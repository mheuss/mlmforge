package config

import (
	"fmt"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

const levelPattern = `^0*(25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])$`

// badKeyErrors returns the schema errors for refused map keys.
func badKeyErrors(errs []ValidationError) []ValidationError {
	var keys []ValidationError
	for _, e := range errs {
		if e.Code == "schema_violation" && strings.Contains(e.Message, "does not match pattern") {
			keys = append(keys, e)
		}
	}
	return keys
}

// twoStructures is the minimal plan with a second unilevel structure.
// firstExtra and secondExtra go under each structure's Associate rate table.
func twoStructures(t *testing.T, firstExtra, secondExtra string) []byte {
	t.Helper()
	structure := func(name, id, extra string) string {
		return "  - name: " + name + "\n    id: " + id + "\n    type: unilevel\n    commission:\n" +
			"      commissionable_depth: 5\n      rate_table:\n        Associate:\n" + extra + "          \"1\": 0.05\n"
	}
	minimal := string(readFixture(t, "valid/minimal-unilevel.yaml"))
	start := strings.Index(minimal, "\nstructures:\n")
	end := strings.Index(minimal, "\nbonuses:")
	require.True(t, start >= 0 && end > start, "minimal-unilevel.yaml changed shape")
	structures := "\nstructures:\n" +
		structure("Primary", firstStructureID, firstExtra) +
		structure("Secondary", "5a000000-0000-4000-8000-000000000002", secondExtra)
	return []byte(minimal[:start] + structures + minimal[end:])
}

func TestABadLevelKeyNamesItsTableInTheSecondStructure(t *testing.T) {
	_, errs := loadPlan(t, twoStructures(t, "", "          x1: 0.01\n"))

	assert.Equal(t, []ValidationError{{
		Path:     "/structures/1/commission/rate_table/Associate",
		Code:     "schema_violation",
		Message:  `"x1" does not match pattern ` + levelPattern,
		Severity: SeverityError,
	}}, badKeyErrors(errs))
}

func TestTwoBadLevelKeysInOneTableBothNameIt(t *testing.T) {
	minimal := readFixture(t, "valid/minimal-unilevel.yaml")
	doc := replaceInYAML(t, minimal, "        Associate:\n", "        Associate:\n          x1: 0.01\n          y2: 0.01\n")

	_, errs := loadPlan(t, doc)

	keys := badKeyErrors(errs)
	require.Len(t, keys, 2)
	for _, e := range keys {
		assert.Equal(t, "/structures/0/commission/rate_table/Associate", e.Path)
	}
}

func TestTheSameBadLevelKeyInTwoStructuresGivesTwoPaths(t *testing.T) {
	_, errs := loadPlan(t, twoStructures(t, "          x1: 0.01\n", "          x1: 0.01\n"))

	var paths []string
	for _, e := range badKeyErrors(errs) {
		paths = append(paths, e.Path)
	}
	assert.Equal(t, []string{"/structures/0/commission/rate_table/Associate", "/structures/1/commission/rate_table/Associate"}, paths)
}

func TestABadKeyInAnInlineTableNamesIt(t *testing.T) {
	cases := []struct {
		name, file, old, new, path string
	}{
		{"dynamic_compression", "valid/streamline-plan.yaml",
			"      dynamic_compression:\n", "      dynamic_compression:\n        x1:\n          min_rank: Affiliate\n          percent: 0.10\n",
			"/structures/1/commission/dynamic_compression"},
		{"generation_rates", "valid/generation-plan.yaml",
			"        generation_rates:\n", "        generation_rates:\n          x1: 0.01\n",
			"/structures/0/commission/generation/generation_rates"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, errs := loadPlan(t, replaceInYAML(t, readFixture(t, tc.file), tc.old, tc.new))

			keys := badKeyErrors(errs)
			require.Len(t, keys, 1)
			assert.Equal(t, tc.path, keys[0].Path)
		})
	}
}

func TestManyBadLevelKeysCostOneWalk(t *testing.T) {
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)
	minimal := readFixture(t, "valid/minimal-unilevel.yaml")
	visitsFor := func(n int) uint64 {
		var keys strings.Builder
		for i := range n {
			fmt.Fprintf(&keys, "          x%d: 0.01\n", i)
		}
		doc, convErrs := yamlNodeToJSON(yamlRoot(t, replaceInYAML(t, minimal, "        Associate:\n", "        Associate:\n"+keys.String())))
		require.Empty(t, convErrs)
		verr, ok := p.schema.Validate(doc).(*jsonschema.ValidationError)
		require.True(t, ok)
		var findings []schemaFinding
		var refused []refusedKey
		collectLeafErrors(verr, doc, &findings, &refused)
		require.Len(t, refused, n)
		_, cost := keyFindings(refused, p.schema, doc)
		return cost.visits
	}

	one, many := visitsFor(1), visitsFor(2000)

	// A walk per key would cost about 2000 walks of the whole plan. One walk
	// for all keys adds at most two visits for each of the table's new entries.
	assert.LessOrEqual(t, many-one, uint64(2*2000), "one walk: %d visits; 2000 keys: %d visits", one, many)
}

func TestBadLevelKeysKeepTheErrorCap(t *testing.T) {
	var keys strings.Builder
	for i := range maxPlanErrors + 50 {
		fmt.Fprintf(&keys, "          x%03d: 0.01\n", i)
	}
	minimal := readFixture(t, "valid/minimal-unilevel.yaml")

	_, errs := loadPlan(t, replaceInYAML(t, minimal, "        Associate:\n", "        Associate:\n"+keys.String()))

	require.Len(t, errs, maxPlanErrors+1)
	assert.Equal(t, "too_many_errors", errs[maxPlanErrors].Code)
	for i, e := range errs[:maxPlanErrors] {
		assert.Equal(t, "/structures/0/commission/rate_table/Associate", e.Path)
		assert.Equal(t, fmt.Sprintf(`"x%03d" does not match pattern %s`, i, levelPattern), e.Message)
	}
}

func yamlRoot(t *testing.T, yamlBytes []byte) *yaml.Node {
	t.Helper()
	var root yaml.Node
	require.NoError(t, yaml.Unmarshal(yamlBytes, &root))
	return &root
}

// compileSchema compiles one schema document held in text.
func compileSchema(t *testing.T, text string) *jsonschema.Schema {
	t.Helper()
	doc, err := jsonschema.UnmarshalJSON(strings.NewReader(text))
	require.NoError(t, err)
	c := jsonschema.NewCompiler()
	require.NoError(t, c.AddResource("mem://test.json", doc))
	sch, err := c.Compile("mem://test.json")
	require.NoError(t, err)
	return sch
}

func schemaErrors(t *testing.T, sch *jsonschema.Schema, docText string) []ValidationError {
	t.Helper()
	doc, err := jsonschema.UnmarshalJSON(strings.NewReader(docText))
	require.NoError(t, err)
	verr, ok := sch.Validate(doc).(*jsonschema.ValidationError)
	require.True(t, ok)
	return flattenValidationErrors(verr, doc, sch)
}

func TestATableReachedThroughTwoBranchesGivesOneFinding(t *testing.T) {
	sch := compileSchema(t, `{
		"$defs": {"T": {"type": "object", "propertyNames": {"pattern": "^[0-9]+$"}}},
		"allOf": [
			{"properties": {"t": {"$ref": "#/$defs/T"}}},
			{"properties": {"t": {"$ref": "#/$defs/T"}}}
		]
	}`)

	errs := schemaErrors(t, sch, `{"t": {"x1": 1}}`)

	assert.Equal(t, []ValidationError{{
		Path:     "/t",
		Code:     "schema_violation",
		Message:  `"x1" does not match pattern ^[0-9]+$`,
		Severity: SeverityError,
	}}, errs)
}

func TestASchemaThatRefersToItselfEndsTheWalk(t *testing.T) {
	sch := compileSchema(t, `{
		"$defs": {"T": {"type": "object", "propertyNames": {"pattern": "^[0-9]+$"}, "allOf": [{"$ref": "#/$defs/T"}], "additionalProperties": {"$ref": "#/$defs/T"}}},
		"properties": {"t": {"$ref": "#/$defs/T"}}
	}`)

	// The library also reports the cycle. The walk must end and place the key.
	errs := badKeyErrors(schemaErrors(t, sch, `{"t": {"1": {"x1": {}}}}`))

	assert.Equal(t, []ValidationError{{
		Path:     "/t/1",
		Code:     "schema_violation",
		Message:  `"x1" does not match pattern ^[0-9]+$`,
		Severity: SeverityError,
	}}, errs)
}

// keyPaths returns the path of each refused-key error, in order.
func keyPaths(errs []ValidationError) []string {
	var paths []string
	for _, e := range badKeyErrors(errs) {
		paths = append(paths, e.Path)
	}
	return paths
}

func TestABinaryStructureHoldingARateTableGetsNoKeyError(t *testing.T) {
	// The schema applies UnilevelCommission only when type is unilevel. The
	// binary structure's rate_table is never checked against RateTable.
	doc := string(twoStructures(t, "          x1: 0.01\n", "          x1: 0.01\n"))
	i := strings.Index(doc, "name: Secondary")
	doc = doc[:i] + strings.Replace(doc[i:], "type: unilevel", "type: binary", 1)

	_, errs := loadPlan(t, []byte(doc))

	assert.Equal(t, []string{"/structures/0/commission/rate_table/Associate"}, keyPaths(errs))
}

func TestAnInfinityRateTableUnderTwoKeyRulesGivesOneFinding(t *testing.T) {
	// decreasing_rates carries a propertyNames rule in its oneOf and another in
	// the rate_mode then. Both refuse x1 with the same message.
	doc := replaceInYAML(t, readFixture(t, "valid/full-unilevel.yaml"),
		"    flat_rate: 0.02\n    decreasing_rates: null\n    rate_mode: flat\n",
		"    flat_rate: null\n    decreasing_rates:\n      \"1\": 0.01\n      x1: 0.01\n    rate_mode: decreasing\n")

	_, errs := loadPlan(t, doc)

	assert.Equal(t, []string{"/bonuses/infinity/decreasing_rates"}, keyPaths(errs))
}

// levelsOrRanks is a schema whose rate field takes a level map or a rank table.
// The level map refuses "Associate" as a key. The rank table accepts it.
const levelsOrRanks = `{
	"$defs": {
		"Levels": {"type": "object", "propertyNames": {"pattern": "^[0-9]+$"}},
		"Ranks": {"type": "object", "properties": {"Associate": {}}, "additionalProperties": false}
	},
	"properties": {
		"rate": {"%s": [{"$ref": "#/$defs/Levels"}, {"$ref": "#/$defs/Ranks"}]},
		"levels": {"$ref": "#/$defs/Levels"}
	}
}`

func TestABranchThatPassedPlacesNoKey(t *testing.T) {
	for _, keyword := range []string{"oneOf", "anyOf"} {
		t.Run(keyword, func(t *testing.T) {
			sch := compileSchema(t, fmt.Sprintf(levelsOrRanks, keyword))

			errs := schemaErrors(t, sch, `{"rate": {"Associate": 1}, "levels": {"Associate": 1}}`)

			assert.Equal(t, []string{"/levels"}, keyPaths(errs))
		})
	}
}

func TestABranchThatFailedStillPlacesItsKey(t *testing.T) {
	sch := compileSchema(t, fmt.Sprintf(levelsOrRanks, "oneOf"))

	errs := schemaErrors(t, sch, `{"rate": {"Associate": 1, "Builder": 1}}`)

	assert.Equal(t, []string{"/rate", "/rate"}, keyPaths(errs))
}

func TestTheWalkStopsWhereTheValidatorStops(t *testing.T) {
	cases := map[string]string{
		"a failed type":                 `{"type": "array", "allOf": [{"$ref": "#/$defs/Levels"}]}`,
		"a failed const":                `{"const": {"1": 1}, "allOf": [{"$ref": "#/$defs/Levels"}]}`,
		"a dependent schema not in use": `{"dependentSchemas": {"absent": {"$ref": "#/$defs/Levels"}}}`,
	}
	for name, held := range cases {
		t.Run(name, func(t *testing.T) {
			sch := compileSchema(t, `{
				"$defs": {"Levels": {"type": "object", "propertyNames": {"pattern": "^[0-9]+$"}}},
				"properties": {"held": `+held+`, "levels": {"$ref": "#/$defs/Levels"}}
			}`)

			errs := schemaErrors(t, sch, `{"held": {"x1": 1}, "levels": {"x1": 1}}`)

			assert.Equal(t, []string{"/levels"}, keyPaths(errs))
		})
	}
}

func TestManyTablesEachWithTheirOwnBadKeyCostLinearLookups(t *testing.T) {
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)
	costFor := func(n int) walkCost {
		var ranks strings.Builder
		for i := range n {
			fmt.Fprintf(&ranks, "        R%d:\n          x%d: 0.01\n", i, i)
		}
		doc, convErrs := yamlNodeToJSON(yamlRoot(t, replaceInYAML(t, readFixture(t, "valid/minimal-unilevel.yaml"), "      rate_table:\n", "      rate_table:\n"+ranks.String())))
		require.Empty(t, convErrs)
		verr, ok := p.schema.Validate(doc).(*jsonschema.ValidationError)
		require.True(t, ok)
		var findings []schemaFinding
		var refused []refusedKey
		collectLeafErrors(verr, doc, &findings, &refused)
		require.Len(t, refused, n)
		_, cost := keyFindings(refused, p.schema, doc)
		return cost
	}

	one, many := costFor(1), costFor(2000)

	// A lookup of every bad key in every table would cost 2000 * 2000.
	assert.Less(t, many.lookups, one.lookups+uint64(4*2000), "1 table: %d lookups; 2000 tables: %d lookups", one.lookups, many.lookups)
}

func TestNestedOneOfsValidateEachBranchOnce(t *testing.T) {
	// Each level is a oneOf of a level map that holds the next level and a
	// rank table. The bad key at the bottom fails every branch on the way down.
	const depth = 8
	inner := `{"$ref": "#/$defs/Levels"}`
	for range depth {
		inner = `{"oneOf": [{"type": "object", "properties": {"1": ` + inner + `}}, {"$ref": "#/$defs/Ranks"}]}`
	}
	sch := compileSchema(t, `{
		"$defs": {
			"Levels": {"type": "object", "propertyNames": {"pattern": "^[0-9]+$"}},
			"Ranks": {"type": "object", "properties": {"Associate": {}}, "additionalProperties": false}
		},
		"properties": {"t": `+inner+`}
	}`)
	docText := `{"x1": 1}`
	for range depth {
		docText = `{"1": ` + docText + `}`
	}
	doc, err := jsonschema.UnmarshalJSON(strings.NewReader(`{"t": ` + docText + `}`))
	require.NoError(t, err)
	verr, ok := sch.Validate(doc).(*jsonschema.ValidationError)
	require.True(t, ok)
	var findings []schemaFinding
	var refused []refusedKey
	collectLeafErrors(verr, doc, &findings, &refused)

	placed, cost := keyFindings(refused, sch, doc)

	require.Len(t, placed, 1)
	assert.Len(t, placed[0].location, depth+1)
	assert.Equal(t, uint64(2*depth), cost.validations, "one Validate call per oneOf branch")
}

func TestOneBadKeyInManyTablesCostsLinearPlacements(t *testing.T) {
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)
	costFor := func(n int) (int, walkCost) {
		var ranks strings.Builder
		for i := range n {
			fmt.Fprintf(&ranks, "        R%d:\n          x1: 0.01\n", i)
		}
		doc, convErrs := yamlNodeToJSON(yamlRoot(t, replaceInYAML(t, readFixture(t, "valid/minimal-unilevel.yaml"), "      rate_table:\n", "      rate_table:\n"+ranks.String())))
		require.Empty(t, convErrs)
		verr, ok := p.schema.Validate(doc).(*jsonschema.ValidationError)
		require.True(t, ok)
		var findings []schemaFinding
		var refused []refusedKey
		collectLeafErrors(verr, doc, &findings, &refused)
		require.Len(t, refused, n)
		placed, cost := keyFindings(refused, p.schema, doc)
		return len(placed), cost
	}

	placed, cost := costFor(2000)

	// Each table refuses x1 once. Placing every refusal in every table would
	// cost 2000 * 2000.
	assert.Equal(t, 2000, placed)
	assert.LessOrEqual(t, cost.placements, uint64(2*2000), "2000 tables: %d placements", cost.placements)
}

func TestTwoLongBadKeysCutToTheSameTextStayTwoFindings(t *testing.T) {
	sch := compileSchema(t, `{"properties": {"t": {"propertyNames": {"pattern": "^[0-9]+$"}}}}`)
	first, second := strings.Repeat("k", 64)+"aaaa", strings.Repeat("k", 64)+"bbbb"

	errs := schemaErrors(t, sch, `{"t": {"`+first+`": 1, "`+second+`": 1}}`)

	assert.Equal(t, []string{"/t", "/t"}, keyPaths(errs))
}
