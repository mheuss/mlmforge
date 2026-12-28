package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mlmforge/mlmforge/internal/testutil"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const wantNotPrinted = `the value holds "://", "@" or "=", and is not printed because it can hold a password: a database URL goes in --db-url`

func TestNoFlagPrintsADatabaseURLGivenToIt(t *testing.T) {
	refused, allowed := 0, 0
	for _, cmd := range allCommands(newRootCmd()) {
		path := strings.Fields(cmd.CommandPath())[1:]
		cmd.InitDefaultHelpFlag()
		check := func(flag *pflag.Flag) {
			for _, value := range []string{
				"postgres://u:sekret@127.0.0.1:1/db",
				"postgres://u:sekret%zz@127.0.0.1:1/db",
				"postgres://u:se/sekret@127.0.0.1:1/db",
				"u:sekret@127.0.0.1:1/db",
				"host=127.0.0.1 port=1 password=sekret",
			} {
				args := slices.Concat(path, []string{"--" + flag.Name + "=" + value})
				t.Run(strings.Join(args, " "), func(t *testing.T) {
					testutil.IsolatePgxEnv(t)
					testutil.ClearLibPQEnv(t)
					t.Setenv("DATABASE_URL", "postgres://u@127.0.0.1:1/db")
					t.Setenv(workerPathEnv, testWorker(t))
					root := newRootCmd()
					// So a value that is not refused reaches the command itself.
					for _, cmd := range allCommands(root) {
						cmd.Flags().VisitAll(func(f *pflag.Flag) { delete(f.Annotations, cobra.BashCompOneRequiredFlag) })
					}

					stdout, stderr, err := executeCaptured(root, args...)

					assert.NotContains(t, stdout+stderr, "sekret")
					if err != nil {
						assert.NotContains(t, err.Error(), "sekret")
					}
					if cmd.HasSubCommands() && flag.Name != "help" {
						require.NoError(t, err)
						return
					}
					if flag.Name == dbURLFlag || isMarked(flag, textFlag) {
						if err != nil {
							assert.NotContains(t, err.Error(), wantNotPrinted)
						}
						allowed++
						return
					}
					refused++
					assert.ErrorContains(t, err, "--"+flag.Name+": ")
					assert.ErrorContains(t, err, wantNotPrinted)
					assert.Equal(t, 1, exitCode(err))
				})
			}
		}
		cmd.NonInheritedFlags().VisitAll(check)
		cmd.InheritedFlags().VisitAll(check)
	}
	// Without these the test passes when the walk finds nothing.
	assert.Positive(t, refused, "values refused")
	assert.Positive(t, allowed, "values allowed")
}

func TestANewStringFlagRefusesADatabaseURL(t *testing.T) {
	ran := false
	root := &cobra.Command{Use: "root"}
	leaf := &cobra.Command{Use: "leaf", Args: cobra.NoArgs, RunE: func(*cobra.Command, []string) error { ran = true; return nil }}
	leaf.Flags().String("new", "", "")
	root.AddCommand(leaf)
	guardArgs(root)

	stdout, stderr, err := executeCaptured(root, "leaf", "--new", "postgres://u:sekret@h/db")

	require.EqualError(t, err, "--new: "+wantNotPrinted)
	assert.Equal(t, "Error: "+err.Error()+"\n", stderr)
	assert.Empty(t, stdout)
	assert.False(t, ran, "the command ran")
}

func TestAReasonThatIsNotValidTextIsNotPrinted(t *testing.T) {
	for value, problem := range map[string]string{
		"postgres://u:sekret@h/db\xff": "is not valid UTF-8",
		"postgres://u:sekret@h/db\x00": "holds a NUL byte",
	} {
		_, stderr, err := executeRootCaptured(linkArgs("create", map[string]string{"reason": value})...)

		require.EqualError(t, err, "--reason: the value "+problem+": it "+strings.TrimPrefix(wantNotPrinted, "the value "))
		assert.NotContains(t, stderr, "sekret")
	}
}

func TestAMistypedFlagIsNotNamed(t *testing.T) {
	for _, typed := range []string{"-db-url=postgres://u:sekret@h/db", "--postgres://u:sekret@h/db"} {
		_, _, err := executeRootCaptured("links", "list", typed)

		require.EqualError(t, err, `an argument of "mlmforge links list" holds "://", "@" or "=", and is not printed because it can hold a password: a database URL goes in --db-url`)
	}
	_, _, err := executeRootCaptured("links", "list", "--u:sekret=x@h/db")
	require.EqualError(t, err, `unknown flag for "mlmforge links list": its name holds ":", and is not printed because it can hold a password`)
}

func TestAMistypedFlagWithASafeNameIsNamed(t *testing.T) {
	_, _, err := executeRootCaptured("links", "list", "--pln=postgres://u:sekret@h/db")

	require.EqualError(t, err, "unknown flag: --pln")
}

func TestAFileFlagTakesARealPathThatLooksLikeADatabaseURL(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	dir := filepath.Join(t.TempDir(), "a=b@c")
	require.NoError(t, os.Mkdir(dir, 0o700))
	file := filepath.Join(dir, "plan.yaml")
	require.NoError(t, os.WriteFile(file, []byte("name: Broken\n"), 0o600))

	_, _, err := executeRootCaptured("links", "list", "--plan", file)
	require.ErrorContains(t, err, `plan "`+file+`" has errors:`)
	_, _, err = executeRootCaptured("tree", "load", "--tree-id", testTreeID(1), "--tree-type", "unilevel", "--db-url", "postgres://x", "--worker", file)
	require.ErrorContains(t, err, "worker binary at "+file+", read from --worker, is not executable")
	_, _, err = executeRootCaptured("migrate", "version", "--migrations", dir)
	require.ErrorContains(t, err, "DATABASE_URL")
}

func TestAFileFlagLeavesOutAPathItCannotReach(t *testing.T) {
	for name, tc := range map[string]struct{ value, want string }{
		"a name that is too long":  {strings.Repeat("a", 300) + "=sekret", "file name too long"},
		"a file used as a folder":  {os.Args[0] + "/a=sekret", "not a directory"},
		"a path that is not there": {"a=sekret", "no such file or directory"},
	} {
		t.Run(name, func(t *testing.T) {
			_, stderr, err := executeRootCaptured("links", "list", "--plan", tc.value)

			require.EqualError(t, err, "--plan: "+tc.want+": "+wantNotPrinted)
			assert.Equal(t, "Error: "+err.Error()+"\n", stderr)
		})
	}
}

// complete runs args in a new process and returns what it printed.
func complete(t *testing.T, args ...string) (stdout, stderr string) {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), migrateHelperEnv+"="+strings.Join(args, "\n"))
	var out, errOut strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errOut
	require.NoError(t, cmd.Run())
	return out.String(), errOut.String()
}

func TestShellCompletionDoesNotPrintADatabaseURL(t *testing.T) {
	for _, request := range []string{cobra.ShellCompRequestCmd, cobra.ShellCompNoDescRequestCmd} {
		for _, words := range [][]string{
			{"postgres://u:sekret@h/db", ""},
			{"host=h password=sekret", ""},
			{"password=sekret", ""},
			{"stray", "--db-url", "postgres://u:sekret@h/db", ""},
			{"stray", "--db-url=postgres://u:sekret@h/db", ""},
			{"--postgres://u:sekret@h/db=", "x"},
			{"stray", "--u:sekret=x@h/db", ""},
			{"links", "list", "-password=sekret", ""},
			{"tree", "place", "--position=postgres://u:sekret@h/db", ""},
		} {
			for _, before := range [][]string{nil, {"--db-url", "postgres://u:sekret@h/db"}, {"--db-url=postgres://u:sekret@h/db"}} {
				typed := slices.Concat(before, []string{request}, words)
				t.Run(strings.Join(typed, " "), func(t *testing.T) {
					stdout, stderr := complete(t, typed...)

					assert.NotContains(t, stdout+stderr, "sekret")
					assert.Contains(t, stderr, "[Error]")
				})
			}
		}
	}
}

func TestShellCompletionStillWorksAroundADatabaseURL(t *testing.T) {
	for name, tc := range map[string]struct {
		words []string
		want  string
	}{
		"after --db-url=<url>":  {[]string{"links", "list", "--db-url=postgres://u:sekret@h/db", "--pl"}, "--plan\tPay plan file (YAML)\n:4\n"},
		"after --db-url <url>":  {[]string{"links", "list", "--db-url", "postgres://u:sekret@h/db", "--pl"}, "--plan\tPay plan file (YAML)\n:4\n"},
		"an empty flag value":   {[]string{"links", "list", "--plan="}, ":0\n"},
		"after -h=true":         {[]string{"links", "list", "-h=true", ""}, ":4\n"},
		"after a number":        {[]string{"tree", "place", "--position=3", "--use"}, "--user-id\tUser to place (UUID)\n:4\n"},
		"a value being written": {[]string{"links", "list", "--db-url=postgres://u:sekret@h/db"}, ":0\n"},
	} {
		t.Run(name, func(t *testing.T) {
			stdout, stderr := complete(t, append([]string{cobra.ShellCompRequestCmd}, tc.words...)...)

			assert.Equal(t, tc.want, stdout)
			assert.NotContains(t, stderr, "[Error]")
		})
	}
}

func TestACompletionWordInAFlagValueIsNotACompletionRequest(t *testing.T) {
	args := []string{"links", "list", "--plan", cobra.ShellCompRequestCmd, "--db-url", "postgres://h/db"}

	assert.Equal(t, args, guardCompletion(newRootCmd(), args))
}
