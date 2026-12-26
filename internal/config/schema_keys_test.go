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

func TestABadKeyInATableReachedWithoutARefNamesIt(t *testing.T) {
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
		return newKeyLocator(refused).locate(p.schema, doc).visits
	}

	one, many := visitsFor(1), visitsFor(2000)

	// A walk per key would cost about 2000 times one walk. One walk for all
	// keys adds only the visits to the table's own 2000 new entries.
	assert.Less(t, many, one+uint64(20*2000), "one walk: %d visits; 2000 keys: %d visits", one, many)
	assert.Less(t, many, 20*one, "one walk: %d visits; 2000 keys: %d visits", one, many)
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
