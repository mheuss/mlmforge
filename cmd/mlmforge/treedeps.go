package main

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mlmforge/mlmforge/internal/networkengine"
)

// treeKind is the word for a tree.
const treeKind structureKind = "tree"

type (
	// treeDeps is what one tree subcommand needs for one invocation.
	treeDeps = structureDeps[networkengine.TreeStore, networkengine.TreeRebuilder]
	// depsOpener builds the dependencies of one tree subcommand.
	depsOpener = structureOpener[networkengine.TreeStore, networkengine.TreeRebuilder]
)

func newTreeStore(pool *pgxpool.Pool) networkengine.TreeStore {
	return networkengine.NewPostgresTreeStore(pool)
}

// openTreeDeps opens a pool and starts the worker.
func openTreeDeps(ctx context.Context, dbURL, workerPath string) (*treeDeps, error) {
	return openStructureDeps(ctx, dbURL, workerPath, newTreeStore,
		func(e *networkengine.EngineClient) networkengine.TreeRebuilder { return e })
}

// openTreeReadDeps opens a pool and the stores over it. It ignores the worker path.
func openTreeReadDeps(ctx context.Context, dbURL, _ string) (*treeDeps, error) {
	return openStructureReadDeps[networkengine.TreeStore, networkengine.TreeRebuilder](ctx, dbURL, newTreeStore)
}

// newTreeWriter returns a TreeWriter that prints the progress of a long replay to d.warn.
func newTreeWriter(d *treeDeps) *networkengine.TreeWriter {
	w := networkengine.NewTreeWriter(d.events, d.store, d.snapshots, d.engine, d.locker)
	w.OnReplayProgress(progressPrinter(d.warn))
	return w
}
