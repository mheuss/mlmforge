package main

import (
	"context"
	"fmt"
	"io"

	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/mlmforge/mlmforge/internal/platform"
)

// treeDeps is what one tree subcommand needs for one invocation.
type treeDeps struct {
	events    platform.EventStore
	store     networkengine.TreeStore
	snapshots networkengine.SnapshotStore
	engine    networkengine.TreeRebuilder
	locker    networkengine.TreeLocker
	timeouts  *timeoutRecord
	warn      io.Writer // gets the progress of a long replay
	release   func() error
}

// depsOpener builds the dependencies for one invocation. A non-nil treeDeps
// must carry a non-nil release.
type depsOpener func(ctx context.Context, dbURL, workerPath string) (*treeDeps, error)

// poolCloser is narrowed to the one method releaseDeps calls.
type poolCloser interface{ Close() }

// reachablePool is a pool that can be pinged and closed.
type reachablePool interface {
	poolCloser
	Ping(ctx context.Context) error
}

// engineStopper is narrowed to the one method releaseDeps calls.
type engineStopper interface{ Stop() error }

// releaseDeps stops the engine and closes the pool.
func releaseDeps(engine engineStopper, pool poolCloser) error {
	stopErr := engine.Stop()
	pool.Close()
	if stopErr != nil {
		return fmt.Errorf("stop worker: %w", stopErr)
	}
	return nil
}

// reachDatabase pings the database, closing pool if that fails.
func reachDatabase(ctx context.Context, dbURL string, pool reachablePool) error {
	if err := platform.TimeConnect(ctx, dbURL, func() error { return pool.Ping(ctx) }); err != nil {
		pool.Close()
		return fmt.Errorf("reach database: %w", err)
	}
	return nil
}

// startEngine reaches the database and then starts the worker, releasing pool
// if either fails.
func startEngine(ctx context.Context, dbURL, workerPath string, pool reachablePool) (*networkengine.EngineClient, error) {
	if err := reachDatabase(ctx, dbURL, pool); err != nil {
		return nil, err
	}
	engine, err := networkengine.NewEngineClient(ctx, workerPath)
	if err != nil {
		pool.Close()
		return nil, fmt.Errorf("start worker at %s: %w", workerPath, err)
	}
	return engine, nil
}

// treeRunner is one tree operation.
type treeRunner func(ctx context.Context, deps *treeDeps) error

// openTreeDeps opens a pool and starts the worker.
func openTreeDeps(ctx context.Context, dbURL, workerPath string) (*treeDeps, error) {
	rec := &timeoutRecord{}
	pool, err := openTreePool(ctx, dbURL, rec)
	if err != nil {
		return nil, err
	}
	engine, err := startEngine(ctx, dbURL, workerPath, pool)
	if err != nil {
		return nil, err
	}
	return &treeDeps{
		events:    platform.NewPostgresEventStore(pool),
		store:     networkengine.NewPostgresTreeStore(pool),
		snapshots: networkengine.NewPostgresSnapshotStore(pool),
		engine:    engine,
		locker:    unrecordedLocker{networkengine.NewPostgresTreeLocker(dbURL)},
		timeouts:  rec,
		release:   func() error { return releaseDeps(engine, pool) },
	}, nil
}

// openTreeReadDeps opens a pool and the stores over it. It starts no worker
// and ignores the worker path.
func openTreeReadDeps(ctx context.Context, dbURL, _ string) (*treeDeps, error) {
	rec := &timeoutRecord{}
	pool, err := openTreePool(ctx, dbURL, rec)
	if err != nil {
		return nil, err
	}
	if err := reachDatabase(ctx, dbURL, pool); err != nil {
		return nil, err
	}
	return &treeDeps{
		events:   platform.NewPostgresEventStore(pool),
		store:    networkengine.NewPostgresTreeStore(pool),
		timeouts: rec,
		release:  func() error { pool.Close(); return nil },
	}, nil
}

// writer builds the writer a tree command runs. It prints the progress of a long
// replay to warn.
func (d *treeDeps) writer() *networkengine.TreeWriter {
	w := networkengine.NewTreeWriter(d.events, d.store, d.snapshots, d.engine, d.locker)
	w.OnReplayProgress(func(p networkengine.ReplayProgress) { _, _ = fmt.Fprintln(d.warn, p) })
	return w
}

// withTreeDeps runs one operation and releases the dependencies afterwards. A
// release failure is written to warn and does not change the returned error.
func withTreeDeps(ctx context.Context, warn io.Writer, open depsOpener, dbURL, workerPath string, run treeRunner) (err error) {
	deps, err := open(ctx, dbURL, workerPath)
	if err != nil {
		return err
	}
	deps.warn = warn
	// Deferred rather than called after run, so a panic releases too.
	defer func() {
		if relErr := deps.release(); relErr != nil {
			// What was observed, and nothing about what it means. Why the
			// release failed is not known here, so neither is whether
			// anything is still running.
			_, _ = fmt.Fprintf(warn, "warning: the run finished; releasing its worker and pool reported: %s\n", relErr)
		}
	}()
	return deps.timeouts.annotate(run(ctx, deps))
}
