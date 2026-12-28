package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/mlmforge/mlmforge/internal/testutil"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

// executeRootCaptured runs one command line through the real command tree and returns what it printed.
func executeRootCaptured(args ...string) (stdout, stderr string, err error) {
	return executeCaptured(newRootCmd(), args...)
}

// executeCaptured runs one command line through root and returns what it printed.
func executeCaptured(root *cobra.Command, args ...string) (stdout, stderr string, err error) {
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	err = execute(root, args)
	return out.String(), errOut.String(), err
}

// migrateSubcommands lists each migrate command line, as the arguments that follow "migrate".
var migrateSubcommands = [][]string{{"up"}, {"down"}, {"version"}, {"reset-dirty"}, {"reset-dirty", "--after-failed-down"}}

// migrateArgs returns the root arguments for one migrate command line followed by flags.
func migrateArgs(sub []string, flags ...string) []string {
	return append(append([]string{"migrate"}, sub...), flags...)
}

// requireRefusalPrinted checks the returned error, stdout and stderr of one refused run.
func requireRefusalPrinted(t *testing.T, tc testutil.ConnStringCase, want, stdout, stderr string, err error) {
	t.Helper()
	require.Error(t, err)
	testutil.RequireNoPasswordWindow(t, stdout+"\n"+stderr+"\n"+err.Error(), tc.Password, want, tc.WithoutPassword())
	testutil.RequireNoDriverParseError(t, err)
	require.EqualError(t, err, want)
	require.Equal(t, "Error: "+want+"\n", stderr)
	require.Empty(t, stdout)
}

func TestMigrateCommands_ARefusedConnStringPrintsNoPassword(t *testing.T) {
	selected := 0
	for _, args := range migrateSubcommands {
		sub := strings.Join(args, " ")
		for _, tc := range testutil.ConnStringCases() {
			if tc.MigrateStage == "" {
				continue
			}
			selected++
			t.Run(sub+"/"+tc.Name, func(t *testing.T) {
				testutil.ClearTimeoutEnv(t)
				testutil.ClearLibPQEnv(t)
				want := "open database: " + testutil.RefusalText(t, "golang-migrate", tc.MigrateStage)
				if tc.ResolveStage != "" {
					want = testutil.PreDriverText(t, tc.ResolveStage, tc.ResolvePart)
				}

				stdout, stderr, err := executeRootCaptured(migrateArgs(args,
					"--db-url", tc.ConnString, "--migrations", platform.FindMigrationsDir(t))...)

				requireRefusalPrinted(t, tc, want, stdout, stderr, err)
			})
		}
	}
	require.Equal(t, 45, selected, "migrate cases selected")
}

// treeRefusalCommands are the tree subcommands with the flags each needs to reach its database.
var treeRefusalCommands = []struct {
	name  string
	flags []string
}{
	{"load", []string{"--tree-id", "t9", "--tree-type", "unilevel"}},
	{"add-root", []string{"--tree-id", "t9", "--user-id", "u", "--sponsor-id", "u", "--tree-type", "unilevel", "--admin-id", "a"}},
	{"place", []string{"--tree-id", "t9", "--user-id", "u", "--parent-id", "p", "--sponsor-id", "u", "--admin-id", "a"}},
	{"remove", []string{"--tree-id", "t9", "--user-id", "u", "--admin-id", "a", "--reason", "r"}},
	{"place-from-tank", []string{"--tree-id", "t9", "--user-id", "u", "--admin-id", "a"}},
	{"drop-from-tank", []string{"--tree-id", "t9", "--user-id", "u", "--admin-id", "a", "--reason", "r"}},
	{"move", []string{"--tree-id", "t9", "--user-id", "u", "--parent-id", "p", "--admin-id", "a", "--reason", "r"}},
	{"reject-event", []string{"--tree-id", "t9", "--event-id", "e9", "--admin-id", "a", "--reason", "r"}},
	{"show-person", []string{"--tree-id", "t9", "--user-id", "u"}},
}

func TestTreeCommands_ARefusedConnStringPrintsNoPassword(t *testing.T) {
	var names []string
	for _, command := range treeRefusalCommands {
		names = append(names, command.name)
	}
	requireNamesEveryTreeLeaf(t, names, nil)
	selected := 0
	for _, command := range treeRefusalCommands {
		for _, tc := range testutil.ConnStringCases() {
			if tc.Name != "slash" && tc.Name != "bad-sslmode" {
				continue
			}
			selected++
			t.Run(command.name+"/"+tc.Name, func(t *testing.T) {
				testutil.IsolatePgxEnv(t)
				want := "open database pool: " + testutil.RefusalText(t, "pgx", tc.PgxStage)
				if tc.ResolveStage != "" {
					want = testutil.PreDriverText(t, tc.ResolveStage, tc.ResolvePart)
				}
				args := append([]string{"tree", command.name, "--db-url", tc.ConnString, "--worker", testWorker(t)}, command.flags...)

				stdout, stderr, err := executeRootCaptured(args...)

				requireRefusalPrinted(t, tc, want, stdout, stderr, err)
			})
		}
	}
	require.Equal(t, 2*len(treeRefusalCommands), selected, "tree cases selected")
}

// failingOpener returns an opener that fails the test when called.
func failingOpener(t *testing.T) depsOpener {
	return func(context.Context, string, string) (*treeDeps, error) {
		t.Errorf("the tree command opened its dependencies")
		return nil, errors.New("opener called")
	}
}

// executeTreeCaptured builds the tree group with open, runs one command line and returns what it printed.
func executeTreeCaptured(open depsOpener, args ...string) (stdout, stderr string, err error) {
	cmd := newTreeCmdWith(open, nil, nil)
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetArgs(args)
	err = cmd.Execute()
	return out.String(), errOut.String(), err
}

// requirePreDriverRefusal checks the returned error, stdout and stderr of one run refused before any driver.
func requirePreDriverRefusal(t *testing.T, tc testutil.ResolveRefusedCase, stdout, stderr string, err error) {
	t.Helper()
	want := testutil.PreDriverText(t, tc.Stage, tc.Part)
	require.Error(t, err)
	if tc.WiringPassword != "" {
		testutil.RequireNoPasswordWindow(t, stdout+"\n"+stderr+"\n"+err.Error(), tc.WiringPassword, want, tc.WiringWithoutPassword())
	}
	require.EqualError(t, err, want)
	require.Equal(t, "Error: "+want+"\n", stderr)
	require.Empty(t, stdout)
	testutil.RequireNoDriverParseError(t, err)
	var cse *platform.ConnStringError
	require.ErrorAs(t, err, &cse)
	require.Equal(t, "mlmforge", cse.Driver())
	require.Equal(t, tc.Stage, cse.Stage())
	require.Equal(t, tc.Part, cse.Part())
}

func TestMigrateCommands_RefuseBeforeTheDriver(t *testing.T) {
	selected := 0
	for _, args := range migrateSubcommands {
		sub := strings.Join(args, " ")
		for _, tc := range testutil.ResolveRefusedCases() {
			selected++
			t.Run(sub+"/"+tc.Name, func(t *testing.T) {
				testutil.ClearTimeoutEnv(t)
				testutil.ClearLibPQEnv(t)

				stdout, stderr, err := executeRootCaptured(migrateArgs(args,
					"--db-url", tc.Wiring, "--migrations", platform.FindMigrationsDir(t))...)

				requirePreDriverRefusal(t, tc, stdout, stderr, err)
			})
		}
	}
	require.Equal(t, 155, selected, "migrate runs")
}

func TestTreeCommands_RefuseBeforeTheDriver(t *testing.T) {
	selected := 0
	for _, command := range treeRefusalCommands {
		for _, tc := range testutil.ResolveRefusedCases() {
			selected++
			t.Run(command.name+"/"+tc.Name, func(t *testing.T) {
				testutil.IsolatePgxEnv(t)
				args := append([]string{command.name, "--db-url", tc.Wiring, "--worker", testWorker(t)}, command.flags...)

				stdout, stderr, err := executeTreeCaptured(failingOpener(t), args...)

				requirePreDriverRefusal(t, tc, stdout, stderr, err)
			})
		}
	}
	require.Equal(t, 31*len(treeRefusalCommands), selected, "tree runs")
}

func TestMigrateVersion_AStringThatReachesTheDriverPassesTheCLI(t *testing.T) {
	selected := 0
	for _, tc := range testutil.ReachesDriverCases() {
		selected++
		t.Run(tc.Name, func(t *testing.T) {
			testutil.ClearTimeoutEnv(t)
			testutil.ClearLibPQEnv(t)
			for name, value := range tc.Env {
				t.Setenv(name, value)
			}

			_, _, err := executeRootCaptured("migrate", "version",
				"--db-url", tc.ConnString, "--migrations", platform.FindMigrationsDir(t))

			require.ErrorContains(t, err, tc.Dial+":")
			var cse *platform.ConnStringError
			require.False(t, errors.As(err, &cse), "expected a dial error; the error chain holds a *ConnStringError: %v", err)
		})
	}
	require.Equal(t, 27, selected, "migrate rows")
}

func TestTreeLoad_AStringThatReachesTheDriverPassesTheCLI(t *testing.T) {
	selected := 0
	for _, tc := range testutil.ReachesDriverCases() {
		if !tc.Tree {
			continue
		}
		require.Empty(t, tc.Env, "%s: tree load does not apply a row's environment", tc.Name)
		selected++
		t.Run(tc.Name, func(t *testing.T) {
			testutil.IsolatePgxEnv(t)

			_, _, err := executeRootCaptured("tree", "load", "--db-url", tc.ConnString, "--worker", testWorker(t),
				"--tree-id", "t9", "--tree-type", "unilevel")

			require.ErrorContains(t, err, tc.Dial+":")
			var cse *platform.ConnStringError
			require.False(t, errors.As(err, &cse), "expected a dial error; the error chain holds a *ConnStringError: %v", err)
		})
	}
	require.Equal(t, 20, selected, "tree rows")
}
