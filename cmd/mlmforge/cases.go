package main

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/mlmforge/mlmforge/internal/operations"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/spf13/cobra"
)

// notRecorded is printed for a value the saved event does not hold.
const notRecorded = "not recorded"

// newCasesCmd builds the cases command group.
func newCasesCmd() *cobra.Command {
	casesCmd := &cobra.Command{
		Use:   "cases",
		Short: "People waiting for a place in a tree",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	dbURL := casesCmd.PersistentFlags().String("db-url", "", "PostgreSQL connection URL (or set DATABASE_URL env var)")
	casesCmd.AddCommand(newCasesListCmd(dbURL), newCasesShowCmd(dbURL), newCasesWithdrawCmd(dbURL))
	return casesCmd
}

func newCasesListCmd(dbURL *string) *cobra.Command {
	var filter operations.CaseFilter

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the open cases, oldest first",
		Long: "Lists the open cases of every tree, oldest first. A tank case is for a person who waits in a tree's holding tank. " +
			"A refused_placement case is for a person whose placement was refused because their sponsor is not in the tree.\n\n" +
			"Cases are made by mlmforge events deliver. The list starts with when a delivery last finished, or never. " +
			"A change saved after that delivery started may be missing. So may a change in a tree with parked events, which mlmforge events deliver prints.\n\n" +
			"The list marks a person whose sponsor also has an open case in the same tree. " +
			"Place the sponsor first, so the person keeps them.\n\n" +
			"Each session gets its statement_timeout and lock_timeout by the same rules as the tree commands. See mlmforge tree --help.\n\n" +
			"It writes nothing. Exits 0 when it printed the list, including an empty one. Exits 1 on any failure.",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			for _, name := range []string{"tree-id", "event-id"} {
				if cmd.Flags().Changed(name) && strings.TrimSpace(cmd.Flag(name).Value.String()) == "" {
					return fmt.Errorf("--%s was given an empty value", name)
				}
			}
			return withPool(cmd.Context(), *dbURL, func(pool *pgxpool.Pool) error {
				// Read before the list, so the time shown is never newer than the cases.
				delivered, err := platform.LastDelivery(cmd.Context(), pool, caseSubscriberName)
				if err != nil {
					return err
				}
				cases, err := operations.NewPostgresCases(pool).ListOpen(cmd.Context(), filter)
				if err != nil {
					return err
				}
				return printCases(cmd.OutOrStdout(), cases, delivered)
			})
		},
	}
	cmd.Flags().StringVar(&filter.TreeID, "tree-id", "", "List only this tree's cases (UUID)")
	cmd.Flags().StringVar(&filter.OpenedByEventID, "event-id", "", "List only the cases this event opened (UUID)")
	return cmd
}

func newCasesShowCmd(dbURL *string) *cobra.Command {
	var caseID string

	cmd := &cobra.Command{
		Use:   "show",
		Short: "Show one case and its history",
		Long: "Shows one case, open or closed. It prints the tree, the person, their sponsor and their enrollment date. " +
			"Then it prints the case's history, oldest first, with who asked for each change. " +
			"A placement in a unilevel or binary tree also needs a parent, which a case does not hold.\n\n" +
			"An admin is marked as unverified, because no command checks who runs it. " +
			"An event saved before events recorded who asked prints \"" + notRecorded + "\".\n\n" +
			"Each session gets its statement_timeout and lock_timeout by the same rules as the tree commands. See mlmforge tree --help.\n\n" +
			"It writes nothing. Exits 0 when it showed the case. Exits 1 on any failure, including a case that does not exist.",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return withPool(cmd.Context(), *dbURL, func(pool *pgxpool.Pool) error {
				c, entries, err := operations.NewPostgresCases(pool).Get(cmd.Context(), caseID)
				if err != nil {
					return err
				}
				return printCase(cmd.OutOrStdout(), c, entries)
			})
		},
	}
	cmd.Flags().StringVar(&caseID, "case-id", "", "Case to show (UUID)")
	_ = cmd.MarkFlagRequired("case-id")
	return cmd
}

func newCasesWithdrawCmd(dbURL *string) *cobra.Command {
	var caseID, adminID, reason string

	cmd := &cobra.Command{
		Use:   "withdraw",
		Short: "Close a case that a refused placement opened",
		Long: "Closes an open refused_placement case, such as one for a placement typed for the wrong person. " +
			"The case's history records the admin, as unverified, and the reason. A later refusal for the same person opens a new case.\n\n" +
			"It refuses a tank case. That person stays in the holding tank until they are placed or dropped.\n\n" +
			"Each session gets its statement_timeout and lock_timeout by the same rules as the tree commands. See mlmforge tree --help.\n\n" +
			"Exits 0 when it closed the case. Exits 1 on any failure, including a case that is already closed. " +
			"If the connection is lost during the save, the case may be closed even though the command failed. If the command's output pipe is closed, a signal can end the command after the case is closed. Check with mlmforge cases show.",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := checkReasonFlag(cmd, reason); err != nil {
				return err
			}
			by := operations.CaseActor(adminActor(adminID, operations.CasePermissionWithdraw))
			return withPool(cmd.Context(), *dbURL, func(pool *pgxpool.Pool) error {
				c, err := operations.NewPostgresCases(pool).Withdraw(cmd.Context(), caseID, by, reason)
				if err != nil {
					return err
				}
				// The case is closed by now, so a failed print must not say otherwise.
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "withdrew case %s, for person %s in tree %s\n", c.ID, c.UserID, c.TreeID)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&caseID, "case-id", "", "Case to close (UUID)")
	addAdminFlag(cmd, &adminID)
	addReasonFlag(cmd, &reason, "Why the case is withdrawn. The case's history records it")
	_ = cmd.MarkFlagRequired("case-id")
	_ = cmd.MarkFlagRequired("reason")
	return cmd
}

// withPool runs use over a pool to the database that dbURL or the environment names.
func withPool(ctx context.Context, dbURL string, use func(pool *pgxpool.Pool) error) error {
	target, err := resolveDBURL(dbURL)
	if err != nil {
		return err
	}
	pool, err := connectPool(ctx, target)
	if err != nil {
		return err
	}
	defer pool.Close()
	return use(pool)
}

// printCases writes when events were last delivered, and then each case.
func printCases(out io.Writer, cases []operations.Case, delivered *time.Time) error {
	var b strings.Builder
	last := "never"
	if delivered != nil {
		last = delivered.Format(time.RFC3339)
	}
	fmt.Fprintf(&b, "events last delivered: %s\nopen cases: %d\n", last, len(cases))
	for _, c := range cases {
		b.WriteString("\n")
		writeCase(&b, c)
	}
	_, err := io.WriteString(out, b.String())
	return err
}

// printCase writes one case and its history.
func printCase(out io.Writer, c operations.Case, entries []operations.CaseEntry) error {
	var b strings.Builder
	writeCase(&b, c)
	if c.Outcome == "" {
		b.WriteString("state: open\n")
	} else {
		fmt.Fprintf(&b, "state: closed as %s\nclosed: %s\n", c.Outcome, c.ClosedAt.Format(time.RFC3339))
	}
	if c.ClosedByEventID != "" {
		fmt.Fprintf(&b, "closed by event: %s\n", c.ClosedByEventID)
	}
	b.WriteString("history:\n")
	for _, e := range entries {
		writeEntry(&b, e)
	}
	_, err := io.WriteString(out, b.String())
	return err
}

// writeCase writes the lines that describe one case.
func writeCase(b *strings.Builder, c operations.Case) {
	line := func(label, value string) { fmt.Fprintf(b, "%s: %s\n", label, value) }
	line("case", c.ID)
	line("kind", string(c.Kind))
	line("tree", c.TreeID)
	line("person", c.UserID)
	sponsor := orText(c.SponsorID, notRecorded)
	if c.SponsorWaiting {
		sponsor += " (waiting in this tree)"
	}
	line("sponsor", sponsor)
	line("enrolled", c.EnrolledAt.Format(time.RFC3339))
	line("refusal code", orText(printable(c.Code), "none"))
	line("waiting since", c.OpenedAt.Format(time.RFC3339))
	line("opened by event", c.OpenedByEventID)
}

// writeEntry writes one line of a case's history.
func writeEntry(b *strings.Builder, e operations.CaseEntry) {
	fmt.Fprintf(b, "  %s %s", e.HappenedAt.Format(time.RFC3339), e.Kind)
	if e.Code != "" {
		fmt.Fprintf(b, " with %s", printable(e.Code))
	}
	if e.SponsorID != "" {
		fmt.Fprintf(b, ", sponsor %s", e.SponsorID)
	}
	if a := e.Actor; a == nil {
		b.WriteString(", by " + notRecorded)
	} else {
		b.WriteString(", by " + actorText(networkengine.Actor(*a)))
	}
	if e.Reason != "" {
		fmt.Fprintf(b, ", reason %q", e.Reason)
	}
	if e.EventID != "" {
		fmt.Fprintf(b, ", event %s", e.EventID)
	}
	b.WriteString("\n")
}

// actorText returns who asked for a change, and whether anything checked it.
func actorText(a networkengine.Actor) string {
	checked := "unverified"
	if a.Verified {
		checked = "verified"
	}
	return fmt.Sprintf("%s %s (%s)", printable(a.Type), printable(a.ID), checked)
}

// printable returns text, quoted when quoting would escape any of it.
func printable(text string) string {
	if quoted := strconv.Quote(text); quoted != `"`+text+`"` {
		return quoted
	}
	return text
}

// orText returns value, or fallback when it is empty.
func orText(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}
