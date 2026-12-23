package config

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

const (
	firstStructureID  = "5a000000-0000-4000-8000-000000000001"
	secondStructureID = "5a000000-0000-4000-8000-000000000002"
)

// plansByType names one valid plan for each structure type, and the name of
// the structure of that type.
var plansByType = map[string]struct{ fixture, structure string }{
	"unilevel":   {"valid/minimal-unilevel.yaml", "Primary"},
	"binary":     {"valid/binary-plan.yaml", "BinaryTree"},
	"matrix":     {"valid/matrix-plan.yaml", "Matrix"},
	"stairstep":  {"valid/stairstep-plan.yaml", "StairstepTree"},
	"generation": {"valid/generation-plan.yaml", "GenTree"},
	"streamline": {"valid/streamline-plan.yaml", "StreamlineTree"},
	"board_plan": {"valid/board-plan.yaml", "Sales Board"},
}

// loadPlan runs the pipeline on yamlBytes.
func loadPlan(t *testing.T, yamlBytes []byte) (json.RawMessage, []ValidationError) {
	t.Helper()
	p, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)
	engineJSON, errs, err := p.LoadAndValidate(yamlBytes)
	require.NoError(t, err)
	return engineJSON, errs
}

// structureIndex finds the named structure's position in an authored plan.
func structureIndex(t *testing.T, yamlBytes []byte, name string) int {
	t.Helper()
	var plan struct {
		Structures []struct{ Name string }
	}
	require.NoError(t, yaml.Unmarshal(yamlBytes, &plan))
	for i, s := range plan.Structures {
		if s.Name == name {
			return i
		}
	}
	t.Fatalf("no structure named %q in the plan", name)
	return -1
}

func TestEachStructureTypeRequiresAnID(t *testing.T) {
	for kind, plan := range plansByType {
		t.Run(kind, func(t *testing.T) {
			whole := readFixture(t, plan.fixture)
			at := structureIndex(t, whole, plan.structure)
			line := regexp.MustCompile(`(?m)^(  - name: ` + plan.structure + `\n)    id: \S+\n`)
			without := line.ReplaceAll(whole, []byte("$1"))
			require.NotEqual(t, string(whole), string(without))

			_, errs := loadPlan(t, without)

			require.Equal(t, []ValidationError{{
				Path: fmt.Sprintf("/structures/%d", at),
				Code: "schema_violation",
				Message: `structure "` + plan.structure + "\" has no `id`. If an earlier version of this plan has this structure, " +
					"copy its `id`. If the structure is new, give it a new UUID.",
				Severity: SeverityError,
			}}, errs)
		})
	}
}

func TestAStructureWithNoNameAndNoIDIsReportedByPosition(t *testing.T) {
	doc := replaceInYAML(t, readFixture(t, "valid/hybrid-plan.yaml"),
		"  - name: PowerLeg\n    id: "+secondStructureID+"\n    type: binary", "  - type: binary")

	_, errs := loadPlan(t, doc)

	require.Len(t, errs, 2, "errors: %v", errs)
	for _, e := range errs {
		assert.Equal(t, "/structures/1", e.Path)
		assert.Equal(t, "schema_violation", e.Code)
	}
	assert.True(t, strings.HasPrefix(errs[0].Message, "structures[1] has no `id`. "), errs[0].Message)
	assert.Contains(t, errs[1].Message, "missing property 'name'")
}

func TestAStructureIDHasToBeACanonicalUUID(t *testing.T) {
	const accepted = "; it takes a lowercase hyphenated UUID that is not all zeros"
	cases := []struct{ name, id, want string }{
		{"uppercase", "5A000000-0000-4000-8000-00000000000B", "has `id` \"5A000000-0000-4000-8000-00000000000B\"" + accepted},
		{"no hyphens", "5a00000000004000800000000000000b", "has `id` \"5a00000000004000800000000000000b\"" + accepted},
		{"braces", `"{5a000000-0000-4000-8000-000000000001}"`, "has `id` \"{5a000000-0000-4000-8000-000000000001}\"" + accepted},
		{"urn", "urn:uuid:5a000000-0000-4000-8000-000000000001", "has `id` \"urn:uuid:5a000000-0000-4000-8000-000000000001\"" + accepted},
		{"a trailing newline", `"5a000000-0000-4000-8000-000000000001\n"`, "has `id` \"5a000000-0000-4000-8000-000000000001\\n\"" + accepted},
		{"all zeros", "00000000-0000-0000-0000-000000000000", "has `id` \"00000000-0000-0000-0000-000000000000\"" + accepted},
		{"empty text", `""`, "has `id` \"\"" + accepted},
		{"a number", "7", "has `id` 7" + accepted},
		{"a boolean", "true", "has `id` true" + accepted},
		{"text longer than an error quotes", strings.Repeat("a", 100), "has `id` \"" + strings.Repeat("a", 64) + "\"... (100 bytes)" + accepted},
		{"a list", "[a]", "has a list as its `id`" + accepted},
		{"a list that repeats a long value", "[&a " + strings.Repeat("a", 1000) + strings.Repeat(", *a", 1000) + "]", "has a list as its `id`" + accepted},
		{"a mapping", "{a: b}", "has a mapping as its `id`" + accepted},
		{"a date", "2026-01-01", "has a date as its `id`" + accepted},
		{"a date with an offset JSON cannot hold", "2001-12-14T21:59:43+24:00", "has a date as its `id`" + accepted},
		{"null", "null", "has no `id`. If an earlier version of this plan has this structure, copy its `id`. If the structure is new, give it a new UUID."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc := replaceInYAML(t, readFixture(t, "valid/minimal-unilevel.yaml"), "id: "+firstStructureID, "id: "+tc.id)

			_, errs := loadPlan(t, doc)

			require.Equal(t, []ValidationError{{
				Path:     "/structures/0/id",
				Code:     "schema_violation",
				Message:  `structure "Primary" ` + tc.want,
				Severity: SeverityError,
			}}, errs)
		})
	}
}

func TestAStructureCannotHoldTheIDKeyTwice(t *testing.T) {
	line := "    id: " + firstStructureID + "\n"
	doc := replaceInYAML(t, readFixture(t, "valid/minimal-unilevel.yaml"), line, line+"    id: "+secondStructureID+"\n")

	_, errs := loadPlan(t, doc)

	require.NotEmpty(t, errs)
	for _, e := range errs {
		assert.Equal(t, SeverityError, e.Severity)
		assert.Contains(t, e.Message, "already defined")
	}
}

func TestAStructureWhoseNameIsNotTextIsReportedByPosition(t *testing.T) {
	doc := replaceInYAML(t, readFixture(t, "valid/minimal-unilevel.yaml"),
		"  - name: Primary\n    id: "+firstStructureID+"\n", "  - name: 7\n")

	_, errs := loadPlan(t, doc)

	require.Len(t, errs, 2, "errors: %v", errs)
	var messages []string
	for _, e := range errs {
		messages = append(messages, e.Message)
	}
	assert.Contains(t, strings.Join(messages, "\n"), "structures[0] has no `id`. ")
}

func TestAStructureThatIsNotAMappingGetsNoIDMessage(t *testing.T) {
	doc := replaceInYAML(t, readFixture(t, "valid/hybrid-plan.yaml"), "\nstructures:\n", "\nstructures:\n  - 5\n")

	_, errs := loadPlan(t, doc)

	require.Len(t, errs, 1, "errors: %v", errs)
	assert.Equal(t, "/structures/0", errs[0].Path)
	assert.NotContains(t, errs[0].Message, "`id`")
}

func TestTwoStructuresCannotShareAnID(t *testing.T) {
	doc := replaceInYAML(t, readFixture(t, "valid/hybrid-plan.yaml"), secondStructureID, firstStructureID)

	_, errs := loadPlan(t, doc)

	require.Equal(t, []ValidationError{{
		Path: "/structures/1/id",
		Code: "duplicate_structure_id",
		Message: "structures \"UniTeam\" and \"PowerLeg\" have the same `id`, " + firstStructureID +
			"; each structure needs its own. If one of them is new, give it a new UUID.",
		Severity: SeverityError,
	}}, errs)
}

func TestTheSharedIDErrorCutsLongNames(t *testing.T) {
	plan := minimalPlan()
	plan.Structures[0].Name = strings.Repeat("a", 1000)
	plan.Structures = append(plan.Structures, plan.Structures[0])

	errs := validateStructureIDs(plan)

	require.Len(t, errs, 1)
	cut := `"` + strings.Repeat("a", 64) + `"... (1000 bytes)`
	assert.Equal(t, "structures "+cut+" and "+cut+" have the same `id`, "+firstStructureID+
		"; each structure needs its own. If one of them is new, give it a new UUID.", errs[0].Message)
}

func TestEachRepeatOfASharedIDIsReportedAgainstTheFirstStructure(t *testing.T) {
	plan := minimalPlan()
	first := plan.Structures[0]
	second, third := first, first
	second.Name, third.Name = "Second", "Third"
	plan.Structures = append(plan.Structures, second, third)

	errs := validateStructureIDs(plan)

	require.Len(t, errs, 2)
	assert.Equal(t, "/structures/1/id", errs[0].Path)
	assert.Contains(t, errs[0].Message, `structures "Primary" and "Second" `)
	assert.Equal(t, "/structures/2/id", errs[1].Path)
	assert.Contains(t, errs[1].Message, `structures "Primary" and "Third" `)
}

func TestEachStructureTypeSendsItsIDToTheEngine(t *testing.T) {
	const id = "0b7e1c52-93d4-4f0a-8a6b-2f1de0c9a774"
	for kind, plan := range plansByType {
		t.Run(kind, func(t *testing.T) {
			whole := readFixture(t, plan.fixture)
			at := structureIndex(t, whole, plan.structure)
			line := regexp.MustCompile(`(?m)^(  - name: ` + plan.structure + `\n    id: )\S+`)
			changed := line.ReplaceAll(whole, []byte("${1}"+id))

			engineJSON, errs := loadPlan(t, changed)

			require.False(t, hasErrors(errs), "errors: %v", errs)
			var sent struct {
				Structures []struct {
					Type   string
					Config struct{ ID, Name string }
				}
			}
			require.NoError(t, json.Unmarshal(engineJSON, &sent))
			assert.Equal(t, kind, sent.Structures[at].Type)
			assert.Equal(t, plan.structure, sent.Structures[at].Config.Name)
			assert.Equal(t, id, sent.Structures[at].Config.ID)
		})
	}
}

func TestAnUnquotedStructureIDOfOnlyDigitsLoads(t *testing.T) {
	const id = "12345678-1234-4234-8234-123456789012"
	doc := replaceInYAML(t, readFixture(t, "valid/minimal-unilevel.yaml"), "id: "+firstStructureID, "id: "+id)

	engineJSON, errs := loadPlan(t, doc)

	require.False(t, hasErrors(errs), "errors: %v", errs)
	assert.Contains(t, string(engineJSON), `"id":"`+id+`"`)
}

// renamePrimary renames the only structure of full-unilevel.yaml, and every
// reference to it.
func renamePrimary(t *testing.T) string {
	t.Helper()
	whole := string(readFixture(t, "valid/full-unilevel.yaml"))
	renamed := regexp.MustCompile(`(?m)((?:name|structure): |- )Primary$`).ReplaceAllString(whole, "${1}Renamed")
	require.NotContains(t, renamed, "Primary\n")
	return renamed
}

func TestARenamedStructureKeepsItsID(t *testing.T) {
	before, errs := loadPlan(t, readFixture(t, "valid/full-unilevel.yaml"))
	require.False(t, hasErrors(errs), "errors: %v", errs)

	after, errs := loadPlan(t, []byte(renamePrimary(t)))

	require.False(t, hasErrors(errs), "errors: %v", errs)
	assert.Contains(t, string(after), `"id":"`+firstStructureID+`"`)
	assert.Equal(t, strings.ReplaceAll(string(before), `"Primary"`, `"Renamed"`), string(after))
}

func TestARenameThatForgetsOneReferenceIsRefused(t *testing.T) {
	cases := []struct{ name, renamed, forgotten, path string }{
		{
			"a rank requirement", "        - structure: Renamed\n", "        - structure: Primary\n",
			"/ranks/0/qualification/structures/0/structure",
		},
		{
			"a rank's qualified structures", "    qualified_structures:\n      - Renamed\n", "    qualified_structures:\n      - Primary\n",
			"/ranks/1/qualified_structures/0",
		},
		{
			"the holding tank", "    applicable_structures:\n      - Renamed\n", "    applicable_structures:\n      - Primary\n",
			"/placement/holding_tank/applicable_structures",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc := replaceInYAML(t, []byte(renamePrimary(t)), tc.renamed, tc.forgotten)

			engineJSON, errs := loadPlan(t, doc)

			assert.Nil(t, engineJSON)
			require.Len(t, errs, 1, "errors: %v", errs)
			assert.Equal(t, "undefined_reference", errs[0].Code)
			assert.Equal(t, tc.path, errs[0].Path)
			assert.Contains(t, errs[0].Message, "Primary")
		})
	}
}
