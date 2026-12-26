package config

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSchemaErrorsFollowListOrder(t *testing.T) {
	doc := replaceInYAML(t, readFixture(t, "valid/minimal-unilevel.yaml"), "    id: "+firstStructureID+"\n", "")

	_, errs := loadPlan(t, repeatFirstStructure(t, doc, 149))

	require.Len(t, errs, 101)
	for i, e := range errs[:100] {
		assert.Equal(t, fmt.Sprintf("/structures/%d", i), e.Path)
	}
}

func TestAViolationWithTwoMessagesIsNeverSplitByTheLimit(t *testing.T) {
	doc := replaceInYAML(t, readFixture(t, "valid/minimal-unilevel.yaml"),
		"  - name: Primary\n    id: "+firstStructureID+"\n    type: unilevel\n", "  - &first\n    type: unilevel\n")
	doc = replaceInYAML(t, doc, "\nbonuses:", "\n"+strings.Repeat("  - *first\n", 59)+"\nbonuses:")
	doc = replaceInYAML(t, doc, "  payout_lag_days: 14\n", "  payout_lag_days: -1\n")

	_, errs := loadPlan(t, doc)

	require.Len(t, errs, 100)
	assert.Equal(t, "/structures/48", errs[98].Path)
	assert.Equal(t, "only 99 entries are listed; left out: 11 schema violations", errs[99].Message)
}

func TestSchemaErrorsAreTheSameEveryRun(t *testing.T) {
	minimal := readFixture(t, "valid/minimal-unilevel.yaml")
	var ranks, levels, unknown string
	for i := range 150 {
		ranks += fmt.Sprintf("        R%d: {\"1\": 5}\n", i)
		levels += fmt.Sprintf("          x%d: 0.01\n", i)
		unknown += fmt.Sprintf("          y%d: 1\n", i)
	}
	docs := map[string][]byte{
		"rates out of range":  replaceInYAML(t, minimal, "      rate_table:\n", "      rate_table:\n"+ranks),
		"level keys":          replaceInYAML(t, minimal, "        Associate:\n", "        Associate:\n"+levels),
		"unknown fields":      replaceInYAML(t, minimal, "          group_volume: 0\n", "          group_volume: 0\n"+unknown),
		"errors in each part": []byte("name: 1\nversion: x\nperiod: 1\nvolume: 1\nranks: 1\nstructures: 1\npayout: 1\ncaps: 1\nplacement: 1\n"),
	}
	for name, doc := range docs {
		t.Run(name, func(t *testing.T) {
			_, first := loadPlan(t, doc)
			require.NotEmpty(t, first)
			for range 10 {
				_, again := loadPlan(t, doc)
				require.Equal(t, first, again)
			}
		})
	}
}

func TestSchemaMessagesCutLongText(t *testing.T) {
	minimal := readFixture(t, "valid/minimal-unilevel.yaml")
	streamline := readFixture(t, "valid/streamline-plan.yaml")
	long := strings.Repeat("a", 1000)
	cut := `"` + strings.Repeat("a", 64) + `"... (1000 bytes)`
	const patternEnd = " does not match pattern ^[A-Z]{3}$"
	var unknown string
	for i := range 12 {
		unknown += fmt.Sprintf("          y%02d: 1\n", i)
	}
	cases := []struct {
		name    string
		doc     []byte
		path    string
		message string
	}{
		{"a refused value", replaceInYAML(t, minimal, "base_currency: USD", "base_currency: "+long),
			"/volume/base_currency", cut + patternEnd},
		{"a short refused value", replaceInYAML(t, minimal, "base_currency: USD", "base_currency: usd"),
			"/volume/base_currency", `"usd"` + patternEnd},
		{"an unknown field", replaceInYAML(t, minimal, "          group_volume: 0\n", "          group_volume: 0\n          "+long+": 1\n"),
			"/ranks/0/qualification/structures/0", "additional properties " + cut + " not allowed"},
		{"many unknown fields", replaceInYAML(t, minimal, "          group_volume: 0\n", "          group_volume: 0\n"+unknown),
			"/ranks/0/qualification/structures/0", `additional properties "y00", "y01", "y02", "y03", "y04", "y05", "y06", "y07", "y08", "y09" and 2 more not allowed`},
		{"a long map key", replaceInYAML(t, minimal, "      rate_table:\n", "      rate_table:\n        "+long+": {\"1\": 5}\n"),
			"/structures/0/commission/rate_table/" + long + "/1",
			"at '/structures/0/commission/rate_table/" + strings.Repeat("a", 64) + ".../1': maximum: got 5, want 1"},
		{"a refused map key", replaceInYAML(t, minimal, "        Associate:\n", "        Associate:\n          "+long+": 0.01\n"),
			"/structures/0/commission/rate_table/Associate", cut + ` does not match pattern ^0*(25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])$`},
		{"an unknown freeze_on_demotion", replaceInYAML(t, streamline, "freeze_on_demotion: ", "freeze_on_demotion: "+long+" #"),
			"/structures/1/commission/streams/freeze_on_demotion", "freeze_on_demotion is " + cut + `; it takes "freeze_owner" or "no_effect"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, errs := loadPlan(t, tc.doc)

			assert.Contains(t, errs, ValidationError{Path: tc.path, Code: "schema_violation", Message: tc.message, Severity: SeverityError})
			for _, e := range errs {
				assert.NotContains(t, e.Message, strings.Repeat("a", 65))
			}
		})
	}
}

func TestAYAMLParseErrorIsCut(t *testing.T) {
	doc := "m:\n  - &first {a: 1, a: 2}\n" + strings.Repeat("  - *first\n", 999)

	_, errs := loadPlan(t, []byte(doc))

	require.Len(t, errs, 1)
	assert.Equal(t, "yaml_parse_error", errs[0].Code)
	assert.True(t, strings.HasPrefix(errs[0].Message, "yaml: unmarshal errors:\n  line 2: mapping key \"a\" already defined at line 2\n"), errs[0].Message)
	assert.Regexp(t, `\.\.\. \(\d+ bytes\)$`, errs[0].Message)
	assert.Less(t, len(errs[0].Message), 1100)
}

func TestTextTheYAMLLibraryCannotDecodeIsCut(t *testing.T) {
	cases := []struct{ name, doc, code, end string }{
		{"a value", "m: {k: 1, <<: {k: !!bool " + strings.Repeat("a", 100_000) + "}}\n", "yaml_parse_error", "... (100040 bytes)"},
		{"a key", "m: {k: 1, <<: {k: {? !!bool " + strings.Repeat("a", 1024) + " : 1}}}\n", "invalid_key", "... (1064 bytes)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, errs := loadPlan(t, []byte(tc.doc))

			require.Len(t, errs, 1)
			assert.Equal(t, "/m/k", errs[0].Path)
			assert.Equal(t, tc.code, errs[0].Code)
			assert.Len(t, errs[0].Message, 1000+len(tc.end))
			assert.True(t, strings.HasSuffix(errs[0].Message, tc.end))
		})
	}
}
