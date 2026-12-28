package main

import (
	"context"
	"fmt"
	"io"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/mlmforge/mlmforge/internal/platform"
)

// structureDeps is what one command needs for one invocation. S is the store
// and E the engine of its kind of structure.
type structureDeps[S, E any] struct {
	events    platform.EventStore
	store     S
	snapshots networkengine.SnapshotStore
	engine    E
	locker    networkengine.TreeLocker
	timeouts  *timeoutRecord
	warn      io.Writer
	release   func() error
}

// structureOpener builds the dependencies for one invocation. Non-nil
// dependencies must carry a non-nil release.
type structureOpener[S, E any] func(ctx context.Context, dbURL, workerPath string) (*structureDeps[S, E], error)

// structureRunner is one operation.
type structureRunner[S, E any] func(ctx context.Context, deps *structureDeps[S, E]) error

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

// openStructureDeps opens a pool and starts the worker. newStore makes the
// kind's store, and asEngine returns the worker as the kind's engine.
func openStructureDeps[S, E any](ctx context.Context, dbURL, workerPath string,
	newStore func(*pgxpool.Pool) S, asEngine func(*networkengine.EngineClient) E) (*structureDeps[S, E], error) {
	rec := &timeoutRecord{}
	pool, err := openTreePool(ctx, dbURL, rec)
	if err != nil {
		return nil, err
	}
	engine, err := startEngine(ctx, dbURL, workerPath, pool)
	if err != nil {
		return nil, err
	}
	return &structureDeps[S, E]{
		events:    platform.NewPostgresEventStore(pool),
		store:     newStore(pool),
		snapshots: networkengine.NewPostgresSnapshotStore(pool),
		engine:    asEngine(engine),
		locker:    unrecordedLocker{networkengine.NewPostgresTreeLocker(dbURL)},
		timeouts:  rec,
		release:   func() error { return releaseDeps(engine, pool) },
	}, nil
}

// openStructureReadDeps opens a pool and the stores over it. It starts no worker.
func openStructureReadDeps[S, E any](ctx context.Context, dbURL string, newStore func(*pgxpool.Pool) S) (*structureDeps[S, E], error) {
	rec := &timeoutRecord{}
	pool, err := openTreePool(ctx, dbURL, rec)
	if err != nil {
		return nil, err
	}
	if err := reachDatabase(ctx, dbURL, pool); err != nil {
		return nil, err
	}
	return &structureDeps[S, E]{
		events:   platform.NewPostgresEventStore(pool),
		store:    newStore(pool),
		timeouts: rec,
		release:  func() error { pool.Close(); return nil },
	}, nil
}

// progressPrinter returns what prints the progress of a long replay to warn.
func progressPrinter(warn io.Writer) func(networkengine.ReplayProgress) {
	return func(p networkengine.ReplayProgress) { _, _ = fmt.Fprintln(warn, p) }
}

// withStructureDeps runs one operation and releases the dependencies
// afterwards. A release failure is written to warn and does not change the
// returned error.
func withStructureDeps[S, E any](ctx context.Context, warn io.Writer, open structureOpener[S, E], dbURL, workerPath string,
	run structureRunner[S, E]) (err error) {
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
