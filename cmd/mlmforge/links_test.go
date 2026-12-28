package main

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/config"
	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/mlmforge/mlmforge/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	hybridPlan     = "../../internal/config/testdata/valid/hybrid-plan.yaml"
	boardPlan      = "../../internal/config/testdata/valid/board-plan.yaml"
	streamlinePlan = "../../internal/config/testdata/valid/streamline-plan.yaml"
	planFirstID    = "5a000000-0000-4000-8000-000000000001"
	planSecondID   = "5a000000-0000-4000-8000-000000000002"
)

// linkArgs returns a complete links create or replace command line, with each
// flag that set names changed. An empty value in set leaves the flag out.
func linkArgs(command string, set map[string]string) []string {
	flags := map[string]string{"plan": hybridPlan, "plan-structure-id": planFirstID, "saved-id": testTreeID(1), "admin-id": testAdmin, "reason": testReason}
	if command == "replace" {
		flags["current-saved-id"] = testTreeID(2)
	}
	for name, value := range set {
		flags[name] = value
	}
	args := []string{"links", command}
	for name, value := range flags {
		if value != "" {
			args = append(args, "--"+name, value)
		}
	}
	return args
}

func TestLinksCommands_ARefusedConnStringPrintsNoPassword(t *testing.T) {
	ran := 0
	for _, args := range [][]string{linkArgs("create", nil), linkArgs("replace", nil), {"links", "list", "--plan", hybridPlan},
		{"links", "history", "--plan-structure-id", planFirstID}} {
		for _, tc := range testutil.ConnStringCases() {
			if tc.PgxStage == "" || tc.ResolveStage != "" {
				continue
			}
			ran++
			t.Run(args[1]+"/"+tc.Name, func(t *testing.T) {
				testutil.IsolatePgxEnv(t)
				want := "open database pool: " + testutil.RefusalText(t, "pgx", tc.PgxStage)

				stdout, stderr, err := executeRootCaptured(append(slices.Clone(args), "--db-url", tc.ConnString)...)

				requireRefusalPrinted(t, tc, want, stdout, stderr, err)
			})
		}
	}
	assert.Positive(t, ran, "connection strings tried")
}

func TestLinksCreateAndReplace_RefuseABadRequestBeforeTheDatabase(t *testing.T) {
	invalid := filepath.Join(t.TempDir(), "plan.yaml")
	require.NoError(t, os.WriteFile(invalid, []byte("name: Broken\n"), 0o600))
	absent := filepath.Join(t.TempDir(), "absent.yaml")
	for _, command := range []string{"create", "replace"} {
		for name, tc := range map[string]struct {
			set  map[string]string
			want string
		}{
			"no plan":                    {map[string]string{"plan": ""}, `required flag(s) "plan" not set`},
			"no plan structure":          {map[string]string{"plan-structure-id": ""}, `required flag(s) "plan-structure-id" not set`},
			"no saved ID":                {map[string]string{"saved-id": ""}, `required flag(s) "saved-id" not set`},
			"no admin":                   {map[string]string{"admin-id": ""}, `required flag(s) "admin-id" not set`},
			"no reason":                  {map[string]string{"reason": ""}, `required flag(s) "reason" not set`},
			"a blank reason":             {map[string]string{"reason": " "}, `--reason " " is blank`},
			"a saved ID that is no UUID": {map[string]string{"saved-id": "tree"}, `--saved-id "tree" is not a UUID`},
			"an admin ID of all zeros":   {map[string]string{"admin-id": uuid.Nil.String()}, `--admin-id "` + uuid.Nil.String() + `" is all zeros`},
			"an admin that is no UUID":   {map[string]string{"admin-id": "mike"}, `--admin-id "mike" is not a UUID`},
			"a saved ID in stray characters": {map[string]string{"saved-id": "1" + testTreeID(1) + "2"},
				`--saved-id "1` + testTreeID(1) + `2" is not a UUID`},
			"a structure's name": {map[string]string{"plan-structure-id": "UniTeam"},
				`plan "Hybrid Unilevel-Binary" has no structure with the ID "UniTeam"`},
			"a plan file that is not there": {map[string]string{"plan": absent}, "read the plan: open " + absent + ": no such file or directory"},
			"a plan with errors":            {map[string]string{"plan": invalid}, "plan \"" + invalid + "\" has errors:\n  /: at '': missing properties 'version', "},
		} {
			t.Run(command+"/"+name, func(t *testing.T) {
				stdout, _, err := executeRootCaptured(append(linkArgs(command, tc.set), "--db-url", "postgres://x")...)

				require.ErrorContains(t, err, tc.want)
				assert.Equal(t, 1, exitCode(err))
				assert.Empty(t, stdout)
			})
		}
	}
	_, _, err := executeRootCaptured(append(linkArgs("replace", map[string]string{"current-saved-id": "tree"}), "--db-url", "postgres://x")...)
	require.EqualError(t, err, `--current-saved-id "tree" is not a UUID`)
}

func TestLinksCommands_RefuseABlankRequiredFlag(t *testing.T) {
	for _, command := range []string{"create", "replace"} {
		wants := map[string]string{
			"admin-id": `--admin-id "" is not a UUID`,
			"plan":     "read the plan: open : no such file or directory", "plan-structure-id": `plan "Hybrid Unilevel-Binary" has no structure with the ID ""`,
			"saved-id": `--saved-id "" is not a UUID`, "reason": `--reason "" is blank`,
		}
		if command == "replace" {
			wants["current-saved-id"] = `--current-saved-id "" is not a UUID`
		}
		for flag, want := range wants {
			t.Run(command+"/"+flag, func(t *testing.T) {
				_, _, err := executeRootCaptured(append(linkArgs(command, nil), "--"+flag, "", "--db-url", "postgres://x")...)

				require.EqualError(t, err, want)
			})
		}
	}
	_, _, err := executeRootCaptured("links", "list", "--plan", "", "--db-url", "postgres://x")
	require.EqualError(t, err, "read the plan: open : no such file or directory")
	for _, id := range []string{"", "UniTeam"} {
		_, _, err := executeRootCaptured("links", "history", "--plan-structure-id", id, "--db-url", "postgres://x")
		require.EqualError(t, err, `--plan-structure-id "`+id+`" is not a UUID`)
	}
}

// longLagWarning is what a links command prints for the plan that longLagPlan writes.
const longLagWarning = "warning: /period/payout_lag_days: payout_lag_days is 45, which exceeds 30 days\n"

// longLagPlan writes a plan that has one warning and returns its path.
func longLagPlan(t *testing.T) string {
	t.Helper()
	plan, err := os.ReadFile(hybridPlan)
	require.NoError(t, err)
	changed := strings.Replace(string(plan), "payout_lag_days: 14", "payout_lag_days: 45", 1)
	require.NotEqual(t, string(plan), changed)
	path := filepath.Join(t.TempDir(), "plan.yaml")
	require.NoError(t, os.WriteFile(path, []byte(changed), 0o600))
	return path
}

func TestReadPlan(t *testing.T) {
	minimal, err := os.ReadFile("../../internal/config/testdata/valid/minimal-unilevel.yaml")
	require.NoError(t, err)
	planWith := func(old, changed string) string {
		require.Contains(t, string(minimal), old)
		path := filepath.Join(t.TempDir(), "plan.yaml")
		require.NoError(t, os.WriteFile(path, []byte(strings.Replace(string(minimal), old, changed, 1)), 0o600))
		return path
	}

	const firstRank = "  - name: Associate\n    ordinal: 1\n"
	t.Run("a plan with only warnings is accepted", func(t *testing.T) {
		var warn strings.Builder
		plan, err := readPlan(planWith("payout_lag_days: 14", "payout_lag_days: 45"), &warn)
		require.NoError(t, err)
		assert.NotNil(t, plan)
		assert.Equal(t, longLagWarning, warn.String())
	})
	t.Run("a plan with no warnings prints nothing", func(t *testing.T) {
		var warn strings.Builder
		_, err := readPlan(planWith("", ""), &warn)
		require.NoError(t, err)
		assert.Empty(t, warn.String())
	})
	t.Run("a plan with errors and warnings prints only its errors", func(t *testing.T) {
		var warn strings.Builder
		_, err := readPlan(planWith(firstRank, "  - name: Other\n    ordinal: 2\n    qualification: {structures: []}\n"+firstRank), &warn)
		require.ErrorContains(t, err, "has errors:")
		assert.NotContains(t, err.Error(), "is missing ranks")
		assert.Empty(t, warn.String())
	})
	t.Run("a warning cannot forge a line", func(t *testing.T) {
		var warn strings.Builder
		_, err := readPlan(planWith(firstRank,
			"  - name: \"x\\n\\e[31m\"\n    ordinal: 1\n    qualification: {structures: []}\n  - name: Associate\n    ordinal: 2\n"), &warn)
		require.NoError(t, err)
		assert.Equal(t, 1, strings.Count(warn.String(), "\n"))
		assert.Contains(t, warn.String(), "is missing ranks")
		assert.NotContains(t, warn.String(), "\x1b")
	})
	const forged = `x\n  /ranks: forged\e[31m`
	rateTable := "      rate_table:\n"
	for name, tc := range map[string]struct{ old, changed, want string }{
		"a key in a problem's path": {rateTable, rateTable + `        "` + forged + "\":\n          \"1\": not-a-number\n",
			`  /structures/0/commission/rate_table/x\n  ~1ranks: forged\x1b[31m/1: at `},
		"a value in a problem's message": {"version: 2\n", `version: !!int "` + forged + "\"\n",
			"  /: yaml: cannot decode !!str `x\\n  /ranks: forged\\x1b[31m` as a !!int"},
		"a key in a problem's message": {"version: 2\n", "version: 2\n? !!float \"" + forged + "\"\n: 1\n",
			"  /: yaml: cannot decode !!str `x\\n  /ranks: forged\\x1b[31m` as a !!float"},
	} {
		t.Run(name+" cannot forge a line", func(t *testing.T) {
			path := planWith(tc.old, tc.changed)
			_, err := readPlan(path, io.Discard)
			require.Error(t, err)
			lines := strings.Split(err.Error(), "\n")
			require.Len(t, lines, 2)
			assert.Equal(t, `plan "`+path+`" has errors:`, lines[0])
			assert.Contains(t, lines[1], tc.want)
			assert.NotContains(t, lines[1], "\x1b")
		})
	}
	t.Run("a path that cannot be read cannot forge a line", func(t *testing.T) {
		_, err := readPlan("absent\n  forged\x1b[31m", io.Discard)
		require.EqualError(t, err, `read the plan: open absent\n  forged\x1b[31m: no such file or directory`)
	})
}

func TestPrintPlanLinks_ANameCannotForgeALine(t *testing.T) {
	plan := &config.CompensationPlan{Name: "Plan\nstructures: 9\x1b[31m", Version: 3,
		Structures: []config.StructureConfig{{ID: planFirstID, Name: "Team\nproblem: x\x1b[31m", Type: "unilevel"}}}
	var out strings.Builder

	require.NoError(t, printPlanLinks(&out, plan, networkengine.PlanResolution{}))

	assert.Contains(t, out.String(), `plan: "Plan\nstructures: 9\x1b[31m", version 3`+"\n")
	assert.Contains(t, out.String(), `name: "Team\nproblem: x\x1b[31m"`+"\n")
	assert.NotContains(t, out.String(), "\x1b")
}

func TestPrintLinkHistory(t *testing.T) {
	at := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	ended := at.Add(time.Hour)
	links := []networkengine.StructureLink{
		{SavedID: uuid.MustParse(testTreeID(1)), SavedKind: networkengine.SavedUnilevelTree, LinkedAt: at, EndedAt: &ended,
			Actor: networkengine.Actor{Type: "admin", ID: "a-1"}, Reason: "launch"},
		{SavedID: uuid.MustParse(testTreeID(2)), SavedKind: networkengine.SavedUnilevelTree, LinkedAt: ended,
			Actor: networkengine.Actor{Type: "admin\nstate: ended", ID: "a-2", Verified: true}, Reason: "one\ntwo\x1b[31m"},
	}
	var out strings.Builder

	require.NoError(t, printLinkHistory(&out, planFirstID, links))

	assert.Equal(t, `plan structure: `+planFirstID+`
links: 2

saved structure: `+testTreeID(1)+` (unilevel_tree)
linked: 2026-09-01T12:00:00Z, by admin a-1 (unverified), reason "launch"
state: ended 2026-09-01T13:00:00Z
replaced by: "admin\nstate: ended" a-2 (verified), reason "one\ntwo\x1b[31m"

saved structure: `+testTreeID(2)+` (unilevel_tree)
linked: 2026-09-01T13:00:00Z, by "admin\nstate: ended" a-2 (verified), reason "one\ntwo\x1b[31m"
state: active
`, out.String())
}

func TestCreatedText_ALinkOfAnotherRequestIsNotReportedAsMade(t *testing.T) {
	s := config.StructureConfig{ID: planFirstID, Name: "Team\nstate: x", Type: "unilevel"}
	link := networkengine.StructureLink{SavedID: uuid.MustParse(testTreeID(1)), SavedKind: networkengine.SavedUnilevelTree,
		LinkedAt: time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC), Actor: networkengine.Actor{Type: "admin", ID: "a-1", RequestID: "first"}, Reason: "launch"}
	named := planFirstID + ` ("Team\nstate: x", unilevel)`

	assert.Equal(t, "linked plan structure "+named+" to saved structure "+testTreeID(1)+" (unilevel_tree)\n", createdText(s, link, "first"))
	assert.Equal(t, "plan structure "+named+" was already linked to saved structure "+testTreeID(1)+" (unilevel_tree)\n"+
		"linked: 2026-09-01T12:00:00Z, by admin a-1 (unverified), reason \"launch\"\n"+
		"Nothing was saved. The admin ID and reason of this command were not recorded.\n", createdText(s, link, "second"))
}

func TestLinksCommands_PrintAPlansWarningsOnStderrOnly(t *testing.T) {
	for _, command := range []string{"create", "replace", "list"} {
		for name, tc := range map[string]struct{ plan, want string }{
			"no warnings": {hybridPlan, ""},
			"a warning":   {longLagPlan(t), longLagWarning},
		} {
			t.Run(command+"/"+name, func(t *testing.T) {
				testutil.IsolatePgxEnv(t)
				args := []string{"links", "list", "--plan", tc.plan}
				if command != "list" {
					args = linkArgs(command, map[string]string{"plan": tc.plan})
				}

				stdout, stderr, err := executeRootCaptured(append(args, "--db-url", "postgres://u@127.0.0.1:1/db")...)

				require.ErrorContains(t, err, "connection refused")
				assert.Equal(t, tc.want+"Error: "+err.Error()+"\n", stderr)
				assert.Empty(t, stdout)
			})
		}
	}
}
