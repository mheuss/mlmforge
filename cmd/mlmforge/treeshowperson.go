package main

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/spf13/cobra"
)

func newTreeShowPersonCmd(resolve flagResolver, open depsOpener) *cobra.Command {
	var treeID, userID string

	cmd := &cobra.Command{
		Use:   "show-person",
		Short: "Show where one person sits in a tree",
		Long: "Shows one person's parent, slot, sponsor and enrollment date, and the people directly below them. " +
			"A person in the holding tank is shown as waiting, with their sponsor and the time they entered. " +
			"Slots count from 0. A root and a person in a unilevel tree have none.\n\n" +
			"It reads the stored tree and prints the tree version it read. " +
			"When the saved events end at another version, it prints a note that says so.\n\n" +
			"It writes nothing and starts no engine worker, so it needs no --worker. " +
			"Exits 0 when it showed the person, including when the stored tree is behind. " +
			"Exits 1 on any failure, including a tree that does not exist and a person who is not in the tree.",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runStructureCommand(cmd, resolve, open, func(ctx context.Context, deps *treeDeps) error {
				place, err := networkengine.LookUpPerson(ctx, deps.events, deps.store, treeID, userID)
				if err != nil {
					return err
				}
				return printPersonPlace(cmd.OutOrStdout(), place)
			})
		},
	}
	cmd.Flags().StringVar(&treeID, "tree-id", "", "Tree to read (UUID)")
	cmd.Flags().StringVar(&userID, "user-id", "", "Person to show (UUID)")
	_ = cmd.MarkFlagRequired("tree-id")
	_ = cmd.MarkFlagRequired("user-id")
	return cmd
}

// printPersonPlace writes one person's place to out.
func printPersonPlace(out io.Writer, p networkengine.PersonPlace) error {
	var b strings.Builder
	line := func(label, value string) { fmt.Fprintf(&b, "%s: %s\n", label, value) }

	line("person", p.UserID)
	line("tree", p.TreeID)
	line("tree version", fmt.Sprint(p.Versions.Stored))
	if note := p.Versions.Note(); note != "" {
		line("note", note)
	}
	if at := p.Placed; at != nil {
		line("state", "in the tree")
		line("parent", orNone(at.ParentID))
		if at.Slot != nil {
			line("slot", fmt.Sprint(*at.Slot))
		}
		line("sponsor", orNone(at.SponsorID))
		line("enrolled", at.EnrolledAt.Format(time.RFC3339))
		line("directly below", fmt.Sprint(len(at.Below)))
		for _, below := range at.Below {
			b.WriteString("  " + below.UserID)
			if below.Slot != nil {
				fmt.Fprintf(&b, " slot %d", *below.Slot)
			}
			b.WriteString("\n")
		}
	}
	if wait := p.Waiting; wait != nil {
		line("state", "waiting in the holding tank")
		line("sponsor", orNone(wait.SponsorID))
		line("entered", wait.EnteredAt.Format(time.RFC3339))
	}
	_, err := io.WriteString(out, b.String())
	return err
}

// orNone returns *id, or "none" for nil.
func orNone(id *string) string {
	if id == nil {
		return "none"
	}
	return *id
}
