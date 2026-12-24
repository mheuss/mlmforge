package config

import (
	"fmt"
	"strings"
	"testing"

	"github.com/mlmforge/mlmforge/internal/dec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRuleErrorsStopAtTheLimit(t *testing.T) {
	cases := []struct {
		errors, warnings         int
		keptErrors, keptWarnings int
		message, severity        string
	}{
		{0, 0, 0, 0, "", ""},
		{100, 0, 100, 0, "", ""},
		{0, 100, 0, 100, "", ""},
		{101, 0, 100, 0, "only 100 entries are listed; left out: 1 errors, 0 warnings", SeverityError},
		{0, 101, 0, 100, "only 100 entries are listed; left out: 0 errors, 1 warnings", SeverityWarning},
		{100, 1, 100, 0, "only 100 entries are listed; left out: 0 errors, 1 warnings", SeverityWarning},
		{60, 60, 60, 40, "only 100 entries are listed; left out: 0 errors, 20 warnings", SeverityWarning},
		{150, 150, 100, 0, "only 100 entries are listed; left out: 50 errors, 150 warnings", SeverityError},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("%d errors %d warnings", tc.errors, tc.warnings), func(t *testing.T) {
			one := dec.MustParse("1")
			plan := minimalPlan()
			silver := &plan.Ranks[1].Qualification
			silver.Structures = nil
			for range tc.warnings {
				silver.Structures = append(silver.Structures, StructureQualification{Structure: "Primary", GroupVolume: one, MaxGroupVolumePerLeg: one})
			}
			tank := &HoldingTankConfig{}
			plan.Placement.HoldingTank = tank
			for i := range tc.errors {
				tank.ApplicableStructures = append(tank.ApplicableStructures, fmt.Sprintf("x%d", i))
			}
			var want []string
			for i := range tc.keptWarnings {
				want = append(want, fmt.Sprintf("/ranks/1/qualification/structures/%d/max_group_volume_per_leg", i))
			}
			for i := range tc.keptErrors {
				want = append(want, fmt.Sprintf(`applicable_structures references unknown structure "x%d"`, i))
			}

			errs := validateBusinessRules(plan)

			if tc.message != "" {
				require.NotEmpty(t, errs)
				assert.Equal(t, ValidationError{Code: "too_many_errors", Message: tc.message, Severity: tc.severity}, errs[len(errs)-1])
				errs = errs[:len(errs)-1]
			}
			var got []string
			for _, e := range errs {
				if e.Severity == SeverityWarning {
					got = append(got, e.Path)
				} else {
					got = append(got, e.Message)
				}
			}
			assert.Equal(t, want, got)
		})
	}
}

func TestTheLimitKeepsMixedEntriesInOrder(t *testing.T) {
	var all, want []ValidationError
	for i := range 60 {
		warning := ValidationError{Path: fmt.Sprintf("/warning/%d", i), Severity: SeverityWarning}
		failure := ValidationError{Path: fmt.Sprintf("/error/%d", i), Severity: SeverityError}
		all = append(all, warning, failure)
		if i < 40 {
			want = append(want, warning)
		}
		want = append(want, failure)
	}

	got := limitErrors(all)

	require.Len(t, got, 101)
	assert.Equal(t, want, got[:100])
	assert.Equal(t, "only 100 entries are listed; left out: 0 errors, 20 warnings", got[100].Message)
}

// warningPlan returns a valid plan that gives the wanted number of warnings.
func warningPlan(t *testing.T, warnings int) []byte {
	t.Helper()
	rank := "  - name: Silver\n    ordinal: 2\n    qualification:\n      structures:\n" +
		"        - &capped {structure: Primary, personal_volume: 0, group_volume: 100, max_group_volume_per_leg: 100}\n" +
		strings.Repeat("        - *capped\n", warnings-1)
	doc := replaceInYAML(t, readFixture(t, "valid/minimal-unilevel.yaml"), "\nrank_tracking:", rank+"\nrank_tracking:")
	return replaceInYAML(t, doc, "        Associate:\n", "        Silver: {\"1\": 0.05}\n        Associate:\n")
}

func TestAPlanWithOnlyWarningsLoadsPastTheLimit(t *testing.T) {
	engineJSON, errs := loadPlan(t, warningPlan(t, 150))

	assert.NotNil(t, engineJSON)
	require.Len(t, errs, 101)
	for _, e := range errs {
		assert.Equal(t, SeverityWarning, e.Severity)
	}
	assert.Equal(t, "only 100 entries are listed; left out: 0 errors, 50 warnings", errs[100].Message)
}

func TestAnErrorAfterManyWarningsStillRefusesThePlan(t *testing.T) {
	doc := replaceInYAML(t, warningPlan(t, 150), "payout:\n  base_currency: USD", "payout:\n  base_currency: EUR")

	engineJSON, errs := loadPlan(t, doc)

	assert.Nil(t, engineJSON)
	require.Len(t, errs, 101)
	assert.Equal(t, "currency_mismatch", errs[99].Code)
	assert.Equal(t, "only 100 entries are listed; left out: 0 errors, 51 warnings", errs[100].Message)
}

// repeatFirstStructure adds copies of the plan's first structure through a YAML alias.
func repeatFirstStructure(t *testing.T, doc []byte, copies int) []byte {
	t.Helper()
	doc = replaceInYAML(t, doc, "\nstructures:\n  - name:", "\nstructures:\n  - &first\n    name:")
	return replaceInYAML(t, doc, "\nbonuses:", "\n"+strings.Repeat("  - *first\n", copies)+"\nbonuses:")
}

func TestARepeatedMistakeGivesALimitedList(t *testing.T) {
	minimal := readFixture(t, "valid/minimal-unilevel.yaml")
	longName := strings.Repeat("a", 100_000)
	longRanks := ""
	for i := range 200 {
		longRanks += fmt.Sprintf("        ? %s%03d\n        : {\"1\": 5}\n", strings.Repeat("r", 1000), i)
	}
	cases := []struct {
		name    string
		doc     []byte
		entries int
		last    string
		maxText int
	}{
		{
			"a structure with no id",
			repeatFirstStructure(t, replaceInYAML(t, minimal, "    id: "+firstStructureID+"\n", ""), 9_999),
			101, "only 100 entries are listed; left out: 9900 schema violations", 32 << 10,
		},
		{
			"a very long structure name",
			repeatFirstStructure(t, []byte(strings.ReplaceAll(string(minimal), "Primary", longName)), 500),
			101, "only 100 entries are listed; left out: 900 errors, 0 warnings", 32 << 10,
		},
		{
			"a very long key given twice",
			[]byte("m:\n  - &first {? " + longName + " : 1, ? " + longName + " : 2}\n" + strings.Repeat("  - *first\n", 499)),
			1, "", 2 << 10,
		},
		{
			"rank names near the key limit",
			replaceInYAML(t, minimal, "      rate_table:\n", "      rate_table:\n"+longRanks),
			101, "only 100 entries are listed; left out: 100 schema violations", 256 << 10,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			engineJSON, errs := loadPlan(t, tc.doc)

			assert.Nil(t, engineJSON)
			require.Len(t, errs, tc.entries)
			assert.Less(t, errorTextSize(errs), tc.maxText)
			if tc.last != "" {
				assert.Equal(t, ValidationError{Code: "too_many_errors", Message: tc.last, Severity: SeverityError}, errs[len(errs)-1])
			}
		})
	}
}
