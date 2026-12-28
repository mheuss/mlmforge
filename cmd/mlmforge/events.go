package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/spf13/cobra"
)

// deliveryStoppingText is the delivery notice for the first SIGINT or SIGTERM.
const deliveryStoppingText = "Stopping. Press Ctrl-C again or send SIGTERM to stop now. The next run delivers again any event whose result was not saved."

// subscriberFor builds one subscriber over the command's pool. It must not keep a connection.
type subscriberFor func(pool *pgxpool.Pool) platform.Subscriber

// newEventsCmd builds the events command group with every subscriber this binary delivers to.
func newEventsCmd() *cobra.Command {
	return newEventsCmdWith([]subscriberFor{newCaseSubscriber})
}

// newEventsCmdWith builds the events command group over a list of subscribers.
func newEventsCmdWith(subscribers []subscriberFor) *cobra.Command {
	eventsCmd := &cobra.Command{
		Use:   "events",
		Short: "Event delivery commands",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	dbURL := eventsCmd.PersistentFlags().String(dbURLFlag, "", "PostgreSQL connection URL (or set DATABASE_URL env var)")
	eventsCmd.AddCommand(newEventsDeliverCmd(dbURL, subscribers))
	return eventsCmd
}

func newEventsDeliverCmd(dbURL *string, subscribers []subscriberFor) *cobra.Command {
	return &cobra.Command{
		Use:   "deliver",
		Short: "Run one delivery of saved events for each subscriber, then exit",
		Long: "The subscriber is " + caseSubscriberName + ". It opens and closes the cases that mlmforge cases lists.\n\n" +
			"The command retries each subscriber's parked events, hands it the saved events it has not reached yet, and exits. Run it from cron.\n\n" +
			"An event a subscriber cannot handle is parked, and later events for the same tree are parked behind it. " +
			"Other trees continue. For each subscriber whose run finishes, it prints every event still parked, with the first line of its last error. A skipped subscriber prints none. " +
			"The whole error is in event_deliveries_parked.last_error. After a panic it holds the stack trace.\n\n" +
			"Exits 1 when a subscriber it ran has a parked event in the failed state, when that subscriber's run could not finish, or on any other error. " +
			"Exits 0 otherwise. A subscriber that another run is working on is skipped, which does not change the exit code.\n\n" +
			"The first SIGINT or SIGTERM asks the run to stop and prints a notice on stderr. The next run continues from the saved position. " +
			"A signal sent after the notice ends the process at once, even when a subscriber has not returned. One sent before it can be lost. " +
			"When a script runs the command in the background, use SIGTERM both times. A second SIGINT can do nothing there.\n\n" +
			"For each subscriber, it waits at most 2 seconds for saves in progress. " +
			"If one is still in progress then, it delivers no new events to that subscriber, goes on to the next, and exits 1 at the end.\n\n" +
			"A subscriber that does not release a database connection ends the whole command. " +
			"The error names the subscriber and the event, the event's result is not saved, and the next run delivers the event again.\n\n" +
			"Each session in the command's pool gets its statement_timeout and lock_timeout by the same rules as the tree commands. " +
			"See mlmforge tree --help.",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			target, err := resolveDBURL(*dbURL)
			if err != nil {
				return err
			}
			ctx, stop := stopOnSignal(cmd.Context(), cmd.ErrOrStderr(), deliveryStoppingText)
			defer stop()
			return deliverEvents(ctx, cmd.OutOrStdout(), cmd.ErrOrStderr(), target, subscribers)
		},
	}
}

// deliverEvents runs one delivery per subscriber until ctx ends, and prints what each run did.
func deliverEvents(ctx context.Context, stdout, stderr io.Writer, target dbTarget, subscribers []subscriberFor) error {
	pool, err := connectPool(ctx, target, platform.CountPoolConns)
	if err != nil {
		return err
	}
	var unreleased *platform.UnreleasedConnError
	defer func() {
		// Close waits for every connection to be released.
		if unreleased == nil {
			pool.Close()
		}
	}()
	deliverer := platform.NewDeliverer(platform.NewPostgresEventStore(pool), pool, target.url)
	subs := make([]platform.Subscriber, 0, len(subscribers))
	names := make(map[string]bool, len(subscribers))
	for _, build := range subscribers {
		sub := build(pool)
		if names[sub.Name] {
			return fmt.Errorf("more than one subscriber is named %q; no subscriber was run", sub.Name)
		}
		names[sub.Name] = true
		subs = append(subs, sub)
	}
	var errs []error
	for _, sub := range subs {
		if err := ctx.Err(); err != nil {
			errs = append(errs, fmt.Errorf("%s was not run: %w", sub.Name, err))
			continue
		}
		if unreleased != nil {
			errs = append(errs, fmt.Errorf("%s was not run: an earlier subscriber's run ended with connections not released", sub.Name))
			continue
		}
		report, err := deliverer.Run(ctx, sub)
		errors.As(err, &unreleased)
		printDelivery(stdout, stderr, report, err)
		if err != nil {
			errs = append(errs, connectError(fmt.Errorf("deliver events to %s: %w", sub.Name, err), target))
		}
		if failed := countFailed(report.Open); failed > 0 {
			errs = append(errs, fmt.Errorf("%s has %d parked event(s) in the failed state", sub.Name, failed))
		}
	}
	return errors.Join(errs...)
}

// connectPool opens a pool to target and checks that it can reach the database.
// configure can change the pool's settings.
func connectPool(ctx context.Context, target dbTarget, configure ...func(*pgxpool.Config)) (*pgxpool.Pool, error) {
	pool, err := openTreePool(ctx, target.url, nil, configure...)
	if err != nil {
		return nil, err
	}
	if err := platform.TimeConnect(ctx, target.url, func() error { return pool.Ping(ctx) }); err != nil {
		pool.Close()
		return nil, connectError(fmt.Errorf("connect to the database: %w", err), target)
	}
	return pool, nil
}

// printDelivery prints what one run reported.
func printDelivery(stdout, stderr io.Writer, report platform.DeliveryReport, runErr error) {
	if report.LockHeld {
		_, _ = fmt.Fprintf(stdout, "%s: another session holds this subscriber's lock. Nothing was delivered.\n", report.Subscriber)
		return
	}
	_, _ = fmt.Fprintf(stdout, "%s: %d new event(s) handled, %d parked, %d parked earlier and handled now.",
		report.Subscriber, report.Handled, report.Parked, report.Resolved)
	if runErr != nil {
		_, _ = fmt.Fprint(stdout, " The run did not finish.")
	}
	_, _ = fmt.Fprintln(stdout)
	for _, p := range report.Open {
		_, _ = fmt.Fprintf(stdout, "  %s event %s, key %q, position %d", p.State, p.EventID, p.Key, p.Position)
		if p.LastError != "" {
			first, rest, more := strings.Cut(strings.TrimRight(p.LastError, "\n"), "\n")
			_, _ = fmt.Fprintf(stdout, ", last error %q", first)
			if more {
				_, _ = fmt.Fprintf(stdout, " (%d more line(s) in table event_deliveries_parked, column last_error, event_id %s)",
					strings.Count(rest, "\n")+1, p.EventID)
			}
		}
		_, _ = fmt.Fprintln(stdout)
	}
	if report.ReleaseErr != nil {
		_, _ = fmt.Fprintf(stderr, "warning: releasing the lock for %s returned: %v\n", report.Subscriber, report.ReleaseErr)
	}
}

// countFailed counts the parked events in the failed state.
func countFailed(open []platform.ParkedEvent) int {
	failed := 0
	for _, p := range open {
		if p.State == platform.ParkedFailed {
			failed++
		}
	}
	return failed
}
