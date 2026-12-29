package main

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/spf13/cobra"
)

func newStreamlineRebuildTablesCmd(resolve flagResolver, open streamlineOpener, writer streamlineWriterFor) *cobra.Command {
	var id string

	cmd := &cobra.Command{
		Use:   "rebuild-tables",
		Short: "Replace a saved streamline's stored rows with the ones its saved events give",
		Long: "Builds one streamline in the engine worker from all its saved events, and writes its rows again from the same events. " +
			"It then compares the new rows with the worker's streamline and with the stored rows. " +
			"It prints what differs before it replaces any row: how many rows of each table were missing, extra or different, and up to 20 of those rows for each table. " +
			"Extra rows come first, then different ones, then missing ones. The events cannot give the old values of the first two again.\n\n" +
			"Use it when streamline load says that the stored rows differ from the events, are missing, or are more than one event behind. " +
			"When streamline show prints a version higher than the one the saved events end at, find out why before you use it. Events may have been lost, and this deletes what is left of those changes. " +
			"Back up the tables streamlines, streamline_streams, streamline_seats and streamline_members first. Keep the output too. It lists at most 20 rows for each table. " +
			"The worker holds only the people and streams there are now, so it cannot check the rows of people who left or streams that closed. Read those differences yourself.\n\n" +
			"All rows are replaced or none are. The command appends nothing and records no admin. " +
			"Other changes to the streamline wait while it runs, and fail when they have waited too long. Run it when the streamline is quiet. " +
			"A long run prints its progress on stderr as it goes, first for the worker and then for the rows.\n\n" +
			"Exits 0 when the rows were replaced, and when nothing differed and no row was changed, with any warnings on stderr. Stdout says which. " +
			"Exits 1 on any failure, with the cause on stderr. When the rebuild itself fails, the error says that no row was changed. " +
			"If it says instead that the outcome is unknown, run the command again.",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := checkIDFlags(cmd); err != nil {
				return err
			}
			id = strings.ToLower(id)
			return runStructureCommand(cmd, resolve, open, func(ctx context.Context, deps *streamlineDeps) error {
				out := cmd.OutOrStdout()
				res, err := writer(deps).RebuildTables(ctx, id, func(tables []networkengine.TableDifferences) error {
					return printDifferences(out, id, tables)
				})
				if err == nil {
					_, _ = fmt.Fprintln(out, rebuildLine(id, res))
				}
				printReleaseWarning(streamlineKind, cmd.ErrOrStderr(), res.ReleaseErr)
				return err
			})
		},
	}
	addStreamlineFlag(cmd, &id, "Streamline whose stored rows to rebuild")
	return cmd
}

// rebuildLine says what a rebuild that returned no error did.
func rebuildLine(id string, res networkengine.RebuildResult) string {
	if res.Replaced {
		return fmt.Sprintf("replaced the stored rows of streamline %s with the rows its events through version %d give", id, res.Version)
	}
	return fmt.Sprintf("nothing differed and no row was changed; the stored rows of streamline %s match its events through version %d", id, res.Version)
}

// printDifferences prints how each table's stored rows differ from the rebuilt ones.
func printDifferences(out io.Writer, id string, tables []networkengine.TableDifferences) error {
	var b strings.Builder
	fmt.Fprintf(&b, "the stored rows of streamline %s differ from the rows its events give\n", id)
	for _, t := range tables {
		fmt.Fprintf(&b, "%s: %d missing, %d extra, %d different\n", t.Table, t.Missing, t.Extra, t.Different)
		for _, r := range t.Listed {
			switch {
			case r.Stored == "":
				fmt.Fprintf(&b, "  missing: %s\n", r.Rebuilt)
			case r.Rebuilt == "":
				fmt.Fprintf(&b, "  extra: %s\n", r.Stored)
			default:
				fmt.Fprintf(&b, "  stored: %s\n  events: %s\n", r.Stored, r.Rebuilt)
			}
		}
		if more := t.Total() - len(t.Listed); more > 0 {
			fmt.Fprintf(&b, "  and %d more\n", more)
		}
	}
	_, err := io.WriteString(out, b.String())
	return err
}
