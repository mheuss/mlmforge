package main

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"
)

// mayHoldDatabaseURL reports whether text can hold a database URL or a
// keyword connection string.
func mayHoldDatabaseURL(text string) bool {
	return strings.Contains(text, "://") || strings.ContainsAny(text, "@=")
}

// databaseURLArgError refuses an argument of cmd without printing it.
func databaseURLArgError(cmd *cobra.Command) error {
	return fmt.Errorf("an argument of %q holds \"://\", \"@\" or \"=\", and is not printed because it can hold a password: a database URL goes in --db-url", cmd.CommandPath())
}

// guardFlagError replaces a flag error that can hold a database URL.
func guardFlagError(cmd *cobra.Command, err error) error {
	if mayHoldDatabaseURL(err.Error()) {
		return databaseURLArgError(cmd)
	}
	return err
}

// guardArgs adds a check to every command under parent. It refuses an argument
// that can hold a database URL, without printing it.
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
			return check(cmd, args)
		}
		guardArgs(cmd)
	}
}

// execute runs root with args. It keeps a database URL out of the error for an
// unknown command.
func execute(root *cobra.Command, args []string) error {
	root.SetArgs(args)
	if _, _, err := root.Find(args); err != nil && mayHoldDatabaseURL(err.Error()) {
		err = databaseURLArgError(root)
		root.PrintErrln(root.ErrPrefix(), err)
		return err
	}
	return root.Execute()
}
