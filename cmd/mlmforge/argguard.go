package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// dbURLFlag names the flag that takes a database URL.
const dbURLFlag = "db-url"

// notPrintedReason says why a refusal leaves out what was typed.
const notPrintedReason = `holds "://", "@" or "=", and is not printed because it can hold a password: a database URL goes in --` + dbURLFlag

// flagKind is the annotation that says what an unusual flag's value is.
const flagKind = "mlmforge_flag_kind"

const (
	fileFlag = "file"
	textFlag = "text"
)

// markFlag records that the flag called name in flags takes a value of kind.
func markFlag(flags *pflag.FlagSet, name, kind string) {
	_ = flags.SetAnnotation(name, flagKind, []string{kind})
}

// isMarked reports whether flag takes a value of kind.
func isMarked(flag *pflag.Flag, kind string) bool {
	return slices.Contains(flag.Annotations[flagKind], kind)
}

// mayHoldDatabaseURL reports whether text can hold a database URL or a
// keyword connection string.
func mayHoldDatabaseURL(text string) bool {
	return strings.Contains(text, "://") || strings.ContainsAny(text, "@=")
}

// databaseURLArgError refuses an argument of cmd without printing it.
func databaseURLArgError(cmd *cobra.Command) error {
	return fmt.Errorf("an argument of %q %s", cmd.CommandPath(), notPrintedReason)
}

// flagValueError refuses the value of a flag without printing it.
func flagValueError(flag *pflag.Flag) error {
	return fmt.Errorf("--%s: the value %s", flag.Name, notPrintedReason)
}

// checkFlagValue refuses a flag's value that can hold a database URL, unless
// the flag takes such a value.
func checkFlagValue(flag *pflag.Flag) error {
	value := flag.Value.String()
	switch {
	case !mayHoldDatabaseURL(value) || flag.Name == dbURLFlag:
		return nil
	case isMarked(flag, textFlag):
		if problem := platform.TextProblem(value); problem != "" {
			return fmt.Errorf("--%s: the value %s: it %s", flag.Name, problem, notPrintedReason)
		}
		return nil
	case isMarked(flag, fileFlag):
		_, err := os.Stat(value)
		if err == nil {
			return nil
		}
		// The whole error holds the path.
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) {
			return fmt.Errorf("--%s: %w: the value %s", flag.Name, pathErr.Err, notPrintedReason)
		}
	}
	return flagValueError(flag)
}

// checkFlagValues checks each flag that was given to cmd.
func checkFlagValues(cmd *cobra.Command) error {
	var refused error
	cmd.Flags().Visit(func(flag *pflag.Flag) {
		if refused == nil {
			refused = checkFlagValue(flag)
		}
	})
	return refused
}

// guardFlagError replaces a flag error that can hold a database URL.
func guardFlagError(cmd *cobra.Command, err error) error {
	if !mayHoldDatabaseURL(err.Error()) {
		var unknown *pflag.NotExistError
		if errors.As(err, &unknown) && strings.Contains(unknown.GetSpecifiedName(), ":") {
			return fmt.Errorf("unknown flag for %q: its name holds \":\", and is not printed because it can hold a password", cmd.CommandPath())
		}
		return err
	}
	var invalid *pflag.InvalidValueError
	if errors.As(err, &invalid) {
		return flagValueError(invalid.GetFlag())
	}
	return databaseURLArgError(cmd)
}

// guardArgs adds a check to every command under parent. It refuses an argument
// that can hold a database URL, without printing it. It does the same for a
// flag's value, unless the command is a group.
func guardArgs(parent *cobra.Command) {
	for _, cmd := range parent.Commands() {
		check := cmd.Args
		if check == nil {
			check = cobra.ArbitraryArgs
		}
		cmd.Args = func(cmd *cobra.Command, args []string) error {
			for _, arg := range args {
				if mayHoldDatabaseURL(arg) {
					return databaseURLArgError(cmd)
				}
			}
			if !cmd.HasSubCommands() {
				if err := checkFlagValues(cmd); err != nil {
					cmd.SilenceUsage = true
					return err
				}
			}
			return check(cmd, args)
		}
		guardArgs(cmd)
	}
}

// notPrinted stands in for a word of a completion request.
const notPrinted = "<not printed>"

// isCompletionRequest reports whether root runs args as a shell completion
// request.
func isCompletionRequest(root *cobra.Command, args []string) bool {
	request := &cobra.Command{Use: cobra.ShellCompRequestCmd, Aliases: []string{cobra.ShellCompNoDescRequestCmd}}
	// Added so Find can resolve a request, and removed so it is never listed.
	root.AddCommand(request)
	defer root.RemoveCommand(request)
	found, _, _ := root.Find(args)
	return found == request
}

// guardCompletion returns args with each database URL replaced, when args are a
// shell completion request.
func guardCompletion(root *cobra.Command, args []string) []string {
	if !isCompletionRequest(root, args) {
		return args
	}
	guarded := make([]string, len(args))
	for i, arg := range args {
		guarded[i] = guardCompletionWord(arg)
	}
	return guarded
}

// guardCompletionWord replaces word when it can hold a database URL. It keeps a
// flag's name and "=".
func guardCompletionWord(word string) string {
	name, value, assigned := strings.Cut(word, "=")
	switch {
	case !mayHoldDatabaseURL(word):
		return word
	case !assigned || !strings.HasPrefix(name, "-") || mayHoldDatabaseURL(name) || strings.Contains(name, ":"):
		return notPrinted
	case strings.HasPrefix(name, "--") && !mayHoldDatabaseURL(value):
		return word
	}
	// A keyword connection string can follow one dash, as in -password=x.
	if _, err := strconv.ParseBool(value); err == nil {
		return word
	}
	return name + "=" + notPrinted
}

// execute runs root with args. It keeps a database URL out of the error for an
// unknown command and out of a shell completion request.
func execute(root *cobra.Command, args []string) error {
	args = guardCompletion(root, args)
	root.SetArgs(args)
	if _, _, err := root.Find(args); err != nil && mayHoldDatabaseURL(err.Error()) {
		err = databaseURLArgError(root)
		root.PrintErrln(root.ErrPrefix(), err)
		return err
	}
	return root.Execute()
}
