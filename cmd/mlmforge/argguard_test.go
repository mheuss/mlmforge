package main

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEveryCommandRefusesADatabaseURLWithoutPrintingIt(t *testing.T) {
	var commands []*cobra.Command
	var walk func(cmd *cobra.Command)
	walk = func(cmd *cobra.Command) {
		commands = append(commands, cmd)
		for _, child := range cmd.Commands() {
			walk(child)
		}
	}
	walk(newRootCmd())
	// Without this the test passes when the walk finds nothing.
	require.Greater(t, len(commands), 8)

	for _, cmd := range commands {
		path := strings.Fields(cmd.CommandPath())[1:]
		for _, typed := range [][]string{
			{"postgres://u:sekret@h/db"},
			{"PostgreSQL://u:sekret@h/db"},
			{"stray", "postgres://u:sekret@h/db"},
			{"u:sekret@h/db"},
			{"host=h password=sekret"},
			{"password=sekret", "host=h"},
			{"-db-url=postgres://u:sekret@h/db"},
			{"--db-urlpostgres://u:sekret@h/db"},
			{"--help=postgres://u:sekret@h/db"},
		} {
			t.Run(strings.Join(append(path[:len(path):len(path)], typed...), " "), func(t *testing.T) {
				t.Setenv("DATABASE_URL", "")
				t.Setenv(workerPathEnv, "")
				stdout, stderr, err := executeRootCaptured(append(path[:len(path):len(path)], typed...)...)
				assert.NotContains(t, stdout+stderr, "sekret")
				if err != nil {
					assert.NotContains(t, err.Error(), "sekret")
				}
				// A command that runs nothing prints its help. The root reports "stray" as an unknown command.
				if cmd.Runnable() || strings.HasPrefix(typed[0], "-") || (!cmd.HasParent() && typed[0] != "stray") {
					require.ErrorContains(t, err, "a database URL goes in --db-url")
				}
			})
		}
	}
}

func TestHelpNamesAnUnknownTopic(t *testing.T) {
	stdout, stderr, err := executeRootCaptured("help", "stray")
	require.NoError(t, err)
	assert.Contains(t, stdout+stderr, "Unknown help topic [`stray`]")
}

func TestRootNamesAnUnknownCommand(t *testing.T) {
	for typed, want := range map[string]string{
		"stray": "Error: unknown command \"stray\" for \"mlmforge\"\nRun 'mlmforge --help' for usage.\n",
		"lnks":  "Error: unknown command \"lnks\" for \"mlmforge\"\n\nDid you mean this?\n\tlinks\n\nRun 'mlmforge --help' for usage.\n",
	} {
		stdout, stderr, err := executeRootCaptured(typed)
		require.Error(t, err)
		assert.Empty(t, stdout)
		assert.Equal(t, want, stderr)
	}
}
