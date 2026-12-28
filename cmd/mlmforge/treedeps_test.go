package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/require"
)

// recordingDeps counts release calls so a double release is distinguishable
// from a single one, and a refused release from one that never ran.
type recordingDeps struct {
	releases int
	err      error
}

func (r *recordingDeps) open(context.Context, string, string) (*treeDeps, error) {
	return &treeDeps{release: func() error {
		r.releases++
		return r.err
	}}, nil
}

// fakeEngine counts stops so a release that ran is distinguishable from one
// that was refused.
type fakeEngine struct {
	stops int
	err   error
}

func (f *fakeEngine) Stop() error { f.stops++; return f.err }

func TestReleaseDeps_StopsTheEngineAndClosesThePool(t *testing.T) {
	engine, pool := &fakeEngine{}, &fakePool{}

	require.NoError(t, releaseDeps(engine, pool))

	require.Equal(t, 1, engine.stops, "stop was not called exactly once")
	require.Equal(t, 1, pool.closes, "close was not called exactly once")
}

func TestReleaseDeps_ClosesThePoolWhenTheEngineWillNotStop(t *testing.T) {
	stopErr := errors.New("worker wedged")
	engine, pool := &fakeEngine{err: stopErr}, &fakePool{}

	err := releaseDeps(engine, pool)

	require.ErrorIs(t, err, stopErr)
	require.Equal(t, 1, pool.closes, "close was not called exactly once")
}

func TestWithTreeDeps_ReleasesWhenTheOperationFails(t *testing.T) {
	rec := &recordingDeps{}
	boom := errors.New("operation failed")

	err := withStructureDeps(t.Context(), io.Discard, rec.open, "db", "worker",
		func(context.Context, *treeDeps) error { return boom })

	require.ErrorIs(t, err, boom)
	require.Equal(t, 1, rec.releases, "release was not called exactly once")
}

func TestWithTreeDeps_ReleasesWhenTheOperationSucceeds(t *testing.T) {
	rec := &recordingDeps{}

	err := withStructureDeps(t.Context(), io.Discard, rec.open, "db", "worker",
		func(context.Context, *treeDeps) error { return nil })

	require.NoError(t, err)
	require.Equal(t, 1, rec.releases)
}

func TestWithTreeDeps_ReleasesWhenTheOperationPanics(t *testing.T) {
	rec := &recordingDeps{}

	require.Panics(t, func() {
		_ = withStructureDeps(t.Context(), io.Discard, rec.open, "db", "worker",
			func(context.Context, *treeDeps) error { panic("worker wedged") })
	})

	require.Equal(t, 1, rec.releases, "release was not called exactly once")
}

func TestWithTreeDeps_SucceedsWhenOnlyTheReleaseFailed(t *testing.T) {
	stopErr := errors.New("stop failed")
	rec := &recordingDeps{err: stopErr}
	var warn bytes.Buffer

	err := withStructureDeps(t.Context(), &warn, rec.open, "db", "worker",
		func(context.Context, *treeDeps) error { return nil })

	require.NoError(t, err, "a run that completed must not report failure")
	require.Contains(t, warn.String(), "stop failed", "the release failure must still be visible")
}

func TestWithTreeDeps_ReturnsTheRunErrorAndWarnsAboutRelease(t *testing.T) {
	boom := errors.New("operation failed")
	stopErr := errors.New("stop failed")
	rec := &recordingDeps{err: stopErr}
	var warn bytes.Buffer

	err := withStructureDeps(t.Context(), &warn, rec.open, "db", "worker",
		func(context.Context, *treeDeps) error { return boom })

	require.ErrorIs(t, err, boom, "the operation failure must survive")
	require.NotErrorIs(t, err, stopErr, "the release error must not change what the run reported")
	require.Contains(t, warn.String(), "stop failed")
}

// The warning says what was observed. It must not claim the worker is still
// running, because the release error does not say why it failed.
func TestWithTreeDeps_WarningDoesNotInferACause(t *testing.T) {
	rec := &recordingDeps{err: errors.New("stop failed")}
	var warn bytes.Buffer

	_ = withStructureDeps(t.Context(), &warn, rec.open, "db", "worker",
		func(context.Context, *treeDeps) error { return nil })

	for _, banned := range []string{"leaked", "still running", "kill"} {
		require.NotContains(t, warn.String(), banned)
	}
}

func TestWithTreeDeps_ReturnsTheOpenErrorAndRunsNothing(t *testing.T) {
	openErr := errors.New("open failed")
	ran := false

	err := withStructureDeps(t.Context(), io.Discard,
		func(context.Context, string, string) (*treeDeps, error) { return nil, openErr },
		"db", "worker",
		func(context.Context, *treeDeps) error { ran = true; return nil })

	require.ErrorIs(t, err, openErr)
	require.False(t, ran)
}

// fakePool stands in for the pool. It counts closes rather than flagging
// them, so a second close is distinguishable from the one the code owes.
type fakePool struct {
	closes  int
	pingErr error
}

func (f *fakePool) Ping(context.Context) error { return f.pingErr }
func (f *fakePool) Close()                     { f.closes++ }

func TestStartEngine_ClosesThePoolWhenTheDatabaseIsUnreachable(t *testing.T) {
	unreachable := errors.New("connection refused")
	pool := &fakePool{pingErr: unreachable}
	worker := filepath.Join(t.TempDir(), "network-engine-worker")

	engine, err := startEngine(t.Context(), "postgres://u@127.0.0.1:1/db", worker, pool)

	require.Error(t, err)
	require.Nil(t, engine)
	require.Equal(t, 1, pool.closes, "close was not called exactly once")
	require.ErrorIs(t, err, unreachable, "the cause must survive the wrapper")
	require.NotContains(t, err.Error(), worker, "the error message names the worker path")
}

func TestStartEngine_ClosesThePoolWhenTheWorkerWillNotStart(t *testing.T) {
	pool := &fakePool{}
	missing := filepath.Join(t.TempDir(), "network-engine-worker")

	engine, err := startEngine(t.Context(), "postgres://u@127.0.0.1:1/db", missing, pool)

	require.Error(t, err)
	require.Nil(t, engine)
	require.Equal(t, 1, pool.closes, "close was not called exactly once")
	require.ErrorIs(t, err, fs.ErrNotExist, "the cause must survive the wrapper")
	require.Contains(t, err.Error(), missing, "the message must name the worker it tried")
}

func TestStartEngine_ReportsAConnectTimeout(t *testing.T) {
	pool := &fakePool{pingErr: fmt.Errorf("failed to connect: %w", context.DeadlineExceeded)}
	worker := filepath.Join(t.TempDir(), "network-engine-worker")

	engine, err := startEngine(t.Context(), "postgres://u:s3cret@db:5432/app", worker, pool)

	require.Nil(t, engine)
	require.Equal(t, 1, pool.closes, "close was not called exactly once")
	var cte *platform.ConnectTimeoutError
	require.ErrorAs(t, err, &cte)
	require.Equal(t, "db:5432", cte.Hosts)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.ErrorContains(t, err, "reach database: the connection to db:5432 did not complete")
	require.NotContains(t, err.Error(), "s3cret")
}

// An unreachable URL reaches the ping rather than failing earlier, which is
// what makes this path testable without a container.
func TestOpenTreeDeps_ReportsAnUnreachableDatabase(t *testing.T) {
	worker := filepath.Join(t.TempDir(), "network-engine-worker")

	deps, err := openTreeDeps(t.Context(), "postgres://user@localhost:1/db", worker)

	require.Error(t, err)
	require.Nil(t, deps)
	require.Contains(t, err.Error(), "reach database")
	require.NotContains(t, err.Error(), worker, "the error message names the worker path")
}

func TestWithTreeDeps_PassesTheResolvedArgumentsToTheOpener(t *testing.T) {
	var gotURL, gotWorker string
	open := func(_ context.Context, dbURL, workerPath string) (*treeDeps, error) {
		gotURL, gotWorker = dbURL, workerPath
		return &treeDeps{release: func() error { return nil }}, nil
	}

	err := withStructureDeps(t.Context(), io.Discard, open, "postgres://x", "/bin/worker",
		func(context.Context, *treeDeps) error { return nil })

	require.NoError(t, err)
	require.Equal(t, "postgres://x", gotURL)
	require.Equal(t, "/bin/worker", gotWorker)
}

// slowReadEvents takes ten seconds to read a page of a stream.
type slowReadEvents struct{ platform.EventStore }

func (e slowReadEvents) ReadStream(ctx context.Context, stream string, from, limit int64) ([]platform.Event, error) {
	time.Sleep(10 * time.Second)
	return e.EventStore.ReadStream(ctx, stream, from, limit)
}

// refusingEngine refuses every change.
type refusingEngine struct{ createOnlyEngine }

func (refusingEngine) ApplyChange(context.Context, string, []networkengine.ChangeStep, string) (networkengine.ApplyChangeResult, error) {
	return networkengine.ApplyChangeResult{}, errors.New("no change today")
}

func TestTreeCmd_PrintsTheProgressOfALongReplay(t *testing.T) {
	// The process's first signal registration must happen outside a synctest bubble.
	_, stop := signal.NotifyContext(t.Context(), os.Interrupt)
	defer stop()

	tree, root, worker := testTreeID(861), testUserID(1), workerStub(t)
	for name, args := range map[string][]string{
		"load":  {"load", "--tree-id", tree, "--tree-type", "unilevel"},
		"place": {"place", "--admin-id", testAdmin, "--tree-id", tree, "--user-id", testUserID(2), "--sponsor-id", root, "--parent-id", root},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				at := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
				events := platform.NewMemoryEventStore()
				store := networkengine.NewMemoryTreeStore()
				rootAdded := appendUnprojected(t, events, tree, 0, networkengine.EventTypeRootAdded, networkengine.RootAddedPayload{
					TreeID: tree, UserID: root, SponsorID: root, TreeType: "unilevel", EnrolledAt: at,
				})
				require.NoError(t, store.ProjectInsert(t.Context(), networkengine.TreeNodeRow{
					ID: rootAdded.ID, TreeID: tree, UserID: root, SponsorID: &root, EnrolledAt: at,
				}, 1))
				cmd := newTreeCmdOver(func(context.Context, string, string) (*treeDeps, error) {
					return &treeDeps{events: slowReadEvents{events}, store: store, snapshots: networkengine.NewMemorySnapshotStore(),
						engine: refusingEngine{}, locker: networkengine.NewMemoryTreeLocker(), release: func() error { return nil }}, nil
				})
				var stderr bytes.Buffer
				cmd.SetOut(io.Discard)
				cmd.SetErr(&stderr)
				cmd.SilenceErrors = true
				cmd.SetArgs(append(args, "--db-url", "postgres://x", "--worker", worker))

				err := cmd.ExecuteContext(t.Context())

				require.ErrorContains(t, err, "no change today")
				require.Equal(t, "replaying tree "+tree+": reached version 0, target version 1\n", stderr.String())
			})
		})
	}
}
