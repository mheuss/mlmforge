package main

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/mlmforge/mlmforge/internal/period"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/spf13/cobra"
)

// timezoneLimits is the help text on what a change of the zone does and does not do.
const timezoneLimits = "The first zone applies to all dates, so check it as soon as it is set. " +
	"A later change applies only from its own date, which is at least two days ahead. " +
	"A date that has already started keeps the zone it had, even if no pay run has used it.\n\n" +
	"The period that is running when the zone changes gets longer or shorter once, by the time difference.\n\n" +
	"One installation serves one company, and it has one time zone.\n\n" +
	"Rolling back migration 000024 deletes the history, and past periods can then move.\n\n"

// newTimezoneCmd builds the timezone command group.
func newTimezoneCmd() *cobra.Command {
	timezoneCmd := &cobra.Command{
		Use:   "timezone",
		Short: "The company's time zone, which decides when pay periods start and end",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	dbURL := timezoneCmd.PersistentFlags().String(dbURLFlag, "", "PostgreSQL connection URL (or set DATABASE_URL env var)")
	timezoneCmd.AddCommand(newTimezoneSetCmd(dbURL), newTimezoneShowCmd(dbURL))
	return timezoneCmd
}

func newTimezoneSetCmd(dbURL *string) *cobra.Command {
	var zone, from, adminID, reason string

	cmd := &cobra.Command{
		Use:   "set",
		Short: "Set the company's time zone, or change it from a date",
		Long: "Records the time zone that decides when each pay period starts and ends. " +
			"The history records the admin, as unverified, and the reason.\n\n" +
			timezoneLimits +
			"--from is the first date a change applies to. Leave it out for the first zone. Every later change needs it. " +
			"It must be at least two days after today's date in UTC. " +
			"The command refuses a date that would begin in the new zone before the day before it begins.\n\n" +
			"To replace a change that has not applied yet, set another one from the same date or an earlier one. " +
			"To cancel it, set the zone that applies on the day before that change, from the date of that change. " +
			"Both need that date to be at least two days away.\n\n" +
			"A new change also replaces every other pending change that starts on or after its date. " +
			"A replaced change stays replaced. Set it again if you still need it.\n\n" +
			"If the last recorded change already has this zone and date, the command saves nothing and says so.\n\n" +
			sessionTimeoutsHelp +
			"Exits 0 when it recorded the change or the change was already there. Exits 1 on any failure. " +
			"If the connection is lost during the save, the change may be saved even though the command failed. " +
			"If the command's output pipe is closed, a signal can end the command after the change is saved. Check with mlmforge timezone show.",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := checkReasonFlag(cmd, reason); err != nil {
				return err
			}
			if _, err := uuidFlag("admin-id", adminID); err != nil {
				return err
			}
			change := period.ZoneChange{Zone: zone}
			if cmd.Flags().Changed("from") {
				date, err := period.ParseDate(from)
				if err != nil {
					return fmt.Errorf("--from %w", err)
				}
				change.From = date
			}
			// Refuse a bad name before a database is needed.
			if _, err := period.NewZones([]period.ZoneChange{{Zone: zone}}); err != nil {
				return fmt.Errorf("--zone: %w", err)
			}
			req := platform.TimeZoneRequest{Change: change,
				Actor: platform.SettingActor(adminActor(adminID, platform.PermissionTimeZoneSet)), Reason: reason}
			return withPool(cmd.Context(), *dbURL, func(pool *pgxpool.Pool) error {
				result, err := platform.NewTimeZoneStore(pool).Set(cmd.Context(), req)
				if err != nil {
					return err
				}
				// The change is saved by now, so a failed print must not say otherwise.
				_, _ = io.WriteString(cmd.OutOrStdout(), timeZoneSetText(result))
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&zone, "zone", "", "Time zone, as UTC or an Area/Location name such as America/Denver. Names under Etc/ are refused")
	cmd.Flags().StringVar(&from, "from", "", "First date the change applies to (YYYY-MM-DD). Leave it out for the first zone")
	addAdminFlag(cmd, &adminID)
	addReasonFlag(cmd, &reason, "Why the zone is set. The history records it")
	_ = cmd.MarkFlagRequired("zone")
	_ = cmd.MarkFlagRequired("reason")
	return cmd
}

func newTimezoneShowCmd(dbURL *string) *cobra.Command {
	return &cobra.Command{
		Use:   "show",
		Short: "Show the company's time zone and every change to it",
		Long: "Shows every recorded change of the company's time zone, oldest first, with who made it and why. " +
			"It marks each change that a later one replaced before it applied.\n\n" +
			"An admin is marked as unverified, because no command checks who runs it.\n\n" +
			sessionTimeoutsHelp +
			"It writes nothing. Exits 0 when it printed the history, including when no zone is set. Exits 1 on any failure.",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return withPool(cmd.Context(), *dbURL, func(pool *pgxpool.Pool) error {
				records, err := platform.NewTimeZoneStore(pool).History(cmd.Context())
				if err != nil {
					return err
				}
				return printTimeZones(cmd.OutOrStdout(), records)
			})
		},
	}
}

// appliesText says which dates a change applies from.
func appliesText(c period.ZoneChange) string {
	if c.From.IsZero() {
		return "applies to: all dates"
	}
	return "applies from: " + c.From.String()
}

// recordedText says when a change was recorded, who asked for it and why.
func recordedText(r platform.TimeZoneRecord) string {
	return fmt.Sprintf("%s, by %s, reason %q", r.RecordedAt.Format(time.RFC3339), actorText(networkengine.Actor(r.Actor)), r.Reason)
}

// timeZoneSetText says what set did.
func timeZoneSetText(result platform.TimeZoneResult) string {
	var b strings.Builder
	change := result.Record.Change
	if result.Saved {
		fmt.Fprintf(&b, "set the company's time zone to %s\n", change.Zone)
	} else {
		fmt.Fprintf(&b, "time zone %s is already the last recorded change\nrecorded: %s\n"+
			"Nothing was saved. The admin ID and reason of this command were not recorded.\n", change.Zone, recordedText(result.Record))
	}
	fmt.Fprintln(&b, appliesText(change))
	date := change.From
	if date.IsZero() {
		date = result.Zones.DateOf(result.CheckedAt)
	}
	start, verb := result.Zones.Start(date), "began"
	if start.After(result.CheckedAt) {
		verb = "begins"
	}
	fmt.Fprintf(&b, "%s %s at %s, which is %s\n", date, verb, start.Format(time.RFC3339), start.UTC().Format(time.RFC3339))
	for _, r := range result.Replaced {
		fmt.Fprintf(&b, "replaced before it applied: %s from %s\n", printable(r.Change.Zone), r.Change.From)
	}
	if !change.From.IsZero() {
		fmt.Fprintf(&b, "The period that includes %s gets longer or shorter once, by any time difference between the zones.\n", change.From.AddDays(-1))
	}
	return b.String()
}

// printTimeZones writes the recorded changes, which are oldest first.
func printTimeZones(out io.Writer, records []platform.TimeZoneRecord) error {
	var b strings.Builder
	if len(records) == 0 {
		b.WriteString("No company time zone is set. Set one with mlmforge timezone set.\n")
	} else {
		fmt.Fprintf(&b, "time zone changes: %d\n", len(records))
	}
	for _, r := range records {
		fmt.Fprintf(&b, "\nchange: %d\nzone: %s\n%s\nrecorded: %s\n", r.ID, printable(r.Change.Zone), appliesText(r.Change), recordedText(r))
		if r.ReplacedBy != 0 {
			fmt.Fprintf(&b, "state: replaced by change %d before it applied\n", r.ReplacedBy)
		}
	}
	_, err := io.WriteString(out, b.String())
	return err
}
