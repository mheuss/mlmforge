package main

import (
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"
)

// structureKind is the word for one kind of saved structure. It is also the
// name of the kind's command group.
type structureKind string

// flagResolver returns the database target and the worker path.
type flagResolver func() (dbTarget, string, error)

// addConnectionFlags adds --db-url and --worker to a command group. The first
// resolver it returns reads both flags. The second reads only --db-url.
func addConnectionFlags(group *cobra.Command) (withWorker, dbOnly flagResolver) {
	dbURL := group.PersistentFlags().String(dbURLFlag, "", "PostgreSQL connection URL (or set DATABASE_URL env var)")
	worker := group.PersistentFlags().String("worker", "", "Path to the network-engine-worker binary (or set "+workerPathEnv+" env var)")
	markFlag(group.PersistentFlags(), "worker", fileFlag)

	withWorker = func() (dbTarget, string, error) {
		target, err := resolveDBURL(*dbURL)
		if err != nil {
			return dbTarget{}, "", err
		}
		path, err := resolveWorkerPath(*worker)
		if err != nil {
			return dbTarget{}, "", err
		}
		return target, path, nil
	}
	dbOnly = func() (dbTarget, string, error) {
		target, err := resolveDBURL(*dbURL)
		return target, "", err
	}
	return withWorker, dbOnly
}

// runStructureCommand resolves the connection flags and runs one command under
// the command's own signal context.
func runStructureCommand[S, E any](cmd *cobra.Command, resolve flagResolver, open structureOpener[S, E], run structureRunner[S, E]) error {
	target, workerPath, err := resolve()
	if err != nil {
		return err
	}
	// Established here rather than on the root command, which would disable the
	// default SIGINT kill for every command in the binary.
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return connectError(withStructureDeps(ctx, cmd.ErrOrStderr(), open, target.url, workerPath, run), target)
}
