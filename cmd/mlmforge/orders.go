package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mlmforge/mlmforge/internal/commerce"
	"github.com/spf13/cobra"
)

// loadStoppingText is the load notice for the first SIGINT or SIGTERM.
const loadStoppingText = "Stopping after the order in hand. Press Ctrl-C again or send SIGTERM to stop now. The counts are not printed then."

// maxListedRefusals is how many refused orders a load prints.
const maxListedRefusals = 100

// newOrdersCmd builds the orders command group.
func newOrdersCmd() *cobra.Command {
	ordersCmd := &cobra.Command{
		Use:   "orders",
		Short: "Completed orders from shops",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	dbURL := ordersCmd.PersistentFlags().String(dbURLFlag, "", "PostgreSQL connection URL (or set DATABASE_URL env var)")
	ordersCmd.AddCommand(newOrdersLoadCmd(dbURL))
	return ordersCmd
}

func newOrdersLoadCmd(dbURL *string) *cobra.Command {
	var path onceValue
	var dryRun bool

	cmd := &cobra.Command{
		Use:   "load",
		Short: "Save the orders of a file",
		Long: "NO REAL ORDERS MAY BE LOADED until MLM-1380 is settled. No command can correct or remove one saved order yet.\n\n" +
			"Reads a file with one JSON order on each line, and saves each order. docs/order-file.md describes the file. " +
			"Loading a file again is safe. An order that is already saved with the same content is counted and not changed.\n\n" +
			"An order that can't be saved is refused, and the load goes on with the next line. " +
			"Each refused order is printed with its line and the reason, up to the first 100. " +
			"The counts follow, with the earliest and latest payment time and the number of orders from each of the first 20 shops. " +
			"A listed shop with no order saved before is marked. Its name may be spelled another way than before. " +
			"After the first 20 shops, the command lists up to 20 more that have no order saved before. " +
			"The orders of other shops are counted together. The output says when one of those shops had no order saved before. " +
			"Refused orders are left out of the times and the shops.\n\n" +
			"With --dry-run, the command makes the checks and saves nothing. " +
			"A dry run does not compare two orders in the same file with each other. " +
			"It also can't find a refusal that only the database makes.\n\n" +
			"The load stops at the first database failure. If a save failed, the order in hand may or may not be saved. " +
			"The first SIGINT or SIGTERM finishes the order in hand and stops the load. A second one ends the command at once, without the counts. " +
			"In each case, load the same file again.\n\n" +
			sessionTimeoutsHelp +
			"Exits 0 when it read the whole file and refused no order. Exits 1 when it refused an order, stopped early or could not start. " +
			"With a pipe in place of a regular file, a load that is stopped can exit 0 before the whole file was read. " +
			"If the command's output pipe is closed, a signal can end the command after some orders are saved.",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if path.uses > 1 {
				return errors.New("--file was given more than once")
			}
			file, err := openOrderFile(path.text)
			if err != nil {
				return err
			}
			defer func() { _ = file.Close() }()
			ctx, stop := stopOnSignal(cmd.Context(), cmd.ErrOrStderr(), loadStoppingText)
			defer stop()
			return withPool(ctx, *dbURL, func(pool *pgxpool.Pool) error {
				return loadOrders(ctx, cmd.OutOrStdout(), commerce.NewPostgresOrders(pool), file, dryRun)
			})
		},
	}
	cmd.Flags().Var(&path, "file", "File with one JSON order on each line")
	markFlag(cmd.Flags(), "file", fileFlag)
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Check the orders and save nothing")
	_ = cmd.MarkFlagRequired("file")
	return cmd
}

// onceValue holds the value of a flag and counts its uses.
type onceValue struct {
	text string
	uses int
}

func (v *onceValue) String() string { return v.text }
func (v *onceValue) Type() string   { return "string" }

func (v *onceValue) Set(text string) error {
	if v.uses++; v.uses > 1 {
		text = ""
	}
	v.text = text
	// An error for a repeat breaks shell completion.
	return nil
}

// openOrderFile opens the file at path and refuses a directory.
func openOrderFile(path string) (*os.File, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("read the orders: %s", escaped(err.Error()))
	}
	info, err := file.Stat()
	if err == nil && info.IsDir() {
		err = fmt.Errorf("%s is a directory", path)
	}
	if err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("read the orders: %s", escaped(err.Error()))
	}
	return file, nil
}

// loadOrders loads a file into a store and prints what it did.
func loadOrders(ctx context.Context, out io.Writer, orders commerce.OrderStore, file io.Reader, dryRun bool) error {
	// Orders may be saved by the time it prints, so no failed print is an error.
	if dryRun {
		_, _ = fmt.Fprintln(out, "dry run: nothing was saved")
	}
	listed := 0
	loader := commerce.OrderLoader{Orders: orders, Now: time.Now, DryRun: dryRun, Refused: func(line int, reason string) {
		if listed++; listed <= maxListedRefusals {
			_, _ = fmt.Fprintf(out, "line %d refused: %s\n", line, reason)
		}
	}}
	load, err := loader.Load(ctx, commerce.NewOrderFile(file))
	_, _ = io.WriteString(out, loadText(load, dryRun, err != nil))
	if load.Refused > 0 {
		err = errors.Join(err, fmt.Errorf("%d of %s refused", load.Refused, countOrders(load.Read)))
	}
	return err
}

// loadText returns the counts of a load.
func loadText(load commerce.OrderLoad, dryRun, stopped bool) string {
	saved, noneSaved, otherNew := "saved", "none saved before this load", "had no order saved before this load"
	again := "The load stopped early. Load the same file again. It counts an order that is already saved as already saved.\n"
	if dryRun {
		saved, noneSaved, otherNew = "would be saved", "none saved yet", "has no order saved yet"
		again = "The dry run stopped early. Run it again with the same file.\n"
	}
	var b strings.Builder
	if more := load.Refused - maxListedRefusals; more > 0 {
		fmt.Fprintf(&b, "%d more were refused and are not listed\n", more)
	}
	if load.Refused > 0 {
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "orders read: %d\n%s: %d\nalready saved: %d\nrefused: %d\n", load.Read, saved, load.Saved, load.AlreadySaved, load.Refused)
	if load.Unknown > 0 {
		fmt.Fprintf(&b, "result unknown: %d\n", load.Unknown)
	}
	if load.Saved+load.AlreadySaved > 0 {
		fmt.Fprintf(&b, "paid from %s to %s\n", load.FirstPaid.Format(time.RFC3339Nano), load.LastPaid.Format(time.RFC3339Nano))
	}
	for _, shop := range load.Shops {
		mark := ""
		if shop.New {
			mark = ", " + noneSaved
		}
		fmt.Fprintf(&b, "shop %q: %s%s\n", shop.ShopID, countOrders(shop.Orders), mark)
	}
	if load.OtherShops > 0 {
		fmt.Fprintf(&b, "other shops: %s\n", countOrders(load.OtherShops))
	}
	if load.OtherNew {
		fmt.Fprintf(&b, "At least one of the other shops %s.\n", otherNew)
	}
	if stopped {
		b.WriteString(again)
	}
	return b.String()
}

// countOrders returns n with the word that fits it.
func countOrders(n int) string {
	if n == 1 {
		return "1 order"
	}
	return fmt.Sprintf("%d orders", n)
}
