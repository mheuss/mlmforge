package main

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/spf13/cobra"
)

const streamlineKind structureKind = "streamline"

// The shared command types, for streamlines.
type (
	streamlineDeps   = structureDeps[networkengine.StreamlineStore, networkengine.StreamlineEngine]
	streamlineOpener = structureOpener[networkengine.StreamlineStore, networkengine.StreamlineEngine]
)

// streamlineWriter is the surface the streamline commands drive.
type streamlineWriter interface {
	Create(ctx context.Context, r networkengine.CreateStreamlineRequest) (networkengine.WriteResult, error)
	Join(ctx context.Context, r networkengine.StreamlineJoinRequest) (networkengine.WriteResult, error)
	Remove(ctx context.Context, r networkengine.StreamlineRemoveRequest) (networkengine.WriteResult, error)
	SetAllowance(ctx context.Context, r networkengine.StreamlineAllowanceRequest) (networkengine.WriteResult, error)
	Load(ctx context.Context, structureID string) (networkengine.LoadResult, error)
	Reject(ctx context.Context, r networkengine.StreamlineRejectRequest) (networkengine.RejectResult, error)
	RebuildTables(ctx context.Context, structureID string, report func([]networkengine.TableDifferences) error) (networkengine.RebuildResult, error)
}

// streamlineWriterFor builds the writer one command drives.
type streamlineWriterFor func(deps *streamlineDeps) streamlineWriter

func newStreamlineStore(pool *pgxpool.Pool) networkengine.StreamlineStore {
	return networkengine.NewPostgresStreamlineStore(pool)
}

// openStreamlineDeps opens a pool and starts the worker.
func openStreamlineDeps(ctx context.Context, dbURL, workerPath string) (*streamlineDeps, error) {
	return openStructureDeps(ctx, dbURL, workerPath, newStreamlineStore,
		func(engine *networkengine.EngineClient) networkengine.StreamlineEngine { return engine })
}

// openStreamlineReadDeps opens a pool and the stores over it. It starts no worker.
func openStreamlineReadDeps(ctx context.Context, dbURL, _ string) (*streamlineDeps, error) {
	return openStructureReadDeps[networkengine.StreamlineStore, networkengine.StreamlineEngine](ctx, dbURL, newStreamlineStore)
}

// newStreamlineWriter builds a writer over d that prints a long replay's progress.
func newStreamlineWriter(d *streamlineDeps) streamlineWriter {
	w := networkengine.NewStreamlineWriter(d.events, d.store, d.snapshots, d.engine, d.locker)
	w.OnReplayProgress(progressPrinter(d.warn))
	return w
}

// newStreamlineCmd builds the streamline command group against the real
// dependencies.
func newStreamlineCmd() *cobra.Command {
	return newStreamlineCmdWith(openStreamlineDeps, newStreamlineWriter)
}

// newStreamlineCmdWith builds the group over injectable seams.
func newStreamlineCmdWith(open streamlineOpener, writer streamlineWriterFor) *cobra.Command {
	group := &cobra.Command{
		Use:   string(streamlineKind),
		Short: "Saved streamlines and the people in them",
		Long: "Commands that read and change saved streamlines.\n\n" +
			"Each session in these commands' pool gets its statement_timeout and lock_timeout by the same rules as the tree commands. See mlmforge tree --help.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	resolve, resolveDB := addConnectionFlags(group)
	group.AddCommand(
		newStreamlineShowCmd(resolveDB, openStreamlineReadDeps),
		newStreamlineLoadCmd(resolve, open, writer),
		newStreamlineCreateCmd(resolve, open, writer),
		newStreamlineJoinCmd(resolve, open, writer),
		newStreamlineRemoveCmd(resolve, open, writer),
		newStreamlineSetAllowanceCmd(resolve, open, writer),
		newStreamlineRejectEventCmd(resolve, open, writer),
		newStreamlineRebuildTablesCmd(resolve, open, writer),
	)
	return group
}

// addStreamlineFlag adds the required --streamline-id flag to cmd.
func addStreamlineFlag(cmd *cobra.Command, id *string, usage string) {
	cmd.Flags().StringVar(id, "streamline-id", "", usage+" (UUID)")
	_ = cmd.MarkFlagRequired("streamline-id")
}

var streamlineIDFlags = []string{"streamline-id", "user-id", "admin-id", "plan-structure-id", "sponsor-id", "event-id"}

// checkIDFlags refuses a value that is not a UUID in the ID flags given to cmd.
func checkIDFlags(cmd *cobra.Command) error {
	for _, name := range streamlineIDFlags {
		if !cmd.Flags().Changed(name) {
			continue
		}
		if _, err := uuidFlag(name, cmd.Flags().Lookup(name).Value.String()); err != nil {
			return err
		}
	}
	return nil
}

func newStreamlineLoadCmd(resolve flagResolver, open streamlineOpener, writer streamlineWriterFor) *cobra.Command {
	var id string

	cmd := &cobra.Command{
		Use:   "load",
		Short: "Check a saved streamline, and apply an event its rows are missing",
		Long: "Builds one streamline in the engine worker from its last snapshot and its saved events, and compares it with the stored rows. " +
			"When the stored rows are one event behind, it applies that event to them and prints a redelivered line. " +
			"When the stream ends with a rejection one or two events past the stored rows, it refuses instead and names streamline reject-event. " +
			"When a rebuild can put the stored rows right, the error names streamline rebuild-tables.\n\n" +
			"It appends nothing. The worker is started and stopped per invocation.\n\n" +
			"Exits 0 when the load finished, including after a redelivery, with any warnings on stderr. " +
			"Exits 1 on any failure, including a streamline that does not exist, and stored rows that differ from the events " +
			"or are more than one event behind them.",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := checkIDFlags(cmd); err != nil {
				return err
			}
			return runStructureCommand(cmd, resolve, open, func(ctx context.Context, deps *streamlineDeps) error {
				res, err := writer(deps).Load(ctx, id)
				reportLoad(streamlineKind, cmd.OutOrStdout(), cmd.ErrOrStderr(), res, err,
					fmt.Sprintf("loaded streamline %s (%d people)", res.TreeID, res.Nodes))
				if err != nil {
					return newLoadFailure(streamlineKind, err)
				}
				return nil
			})
		},
	}
	addStreamlineFlag(cmd, &id, "Streamline to load")
	return cmd
}
