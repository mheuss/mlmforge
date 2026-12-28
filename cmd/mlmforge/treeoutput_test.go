package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// treeAnswer is what the writer behind one pinned command returns.
type treeAnswer struct {
	write   networkengine.WriteResult
	load    networkengine.LoadResult
	reject  networkengine.RejectResult
	err     error
	openErr error
	release error
}

func (a treeAnswer) AddRoot(context.Context, networkengine.AddRootRequest) (networkengine.WriteResult, error) {
	return a.write, a.err
}

func (a treeAnswer) Place(context.Context, networkengine.PlaceRequest) (networkengine.WriteResult, error) {
	return a.write, a.err
}

func (a treeAnswer) PlaceFromTank(context.Context, networkengine.PlaceFromTankRequest) (networkengine.WriteResult, error) {
	return a.write, a.err
}

func (a treeAnswer) DropFromTank(context.Context, networkengine.TankDropRequest) (networkengine.WriteResult, error) {
	return a.write, a.err
}

func (a treeAnswer) Remove(context.Context, networkengine.RemoveRequest) (networkengine.WriteResult, error) {
	return a.write, a.err
}

func (a treeAnswer) Move(context.Context, networkengine.MoveRequest) (networkengine.WriteResult, error) {
	return a.write, a.err
}

func (a treeAnswer) Reject(context.Context, networkengine.RejectRequest) (networkengine.RejectResult, error) {
	return a.reject, a.err
}

func (a treeAnswer) Load(context.Context, networkengine.LoadRequest) (networkengine.LoadResult, error) {
	return a.load, a.err
}

// pinnedRun is one command line and what stands behind it.
type pinnedRun struct {
	name   string
	args   string // words split at spaces, with _ for a space inside a word
	answer treeAnswer
	ended  bool // the command's context has already ended
}

// pinnedStore holds one tree whose stream ends one event past its rows.
func pinnedStore(t *testing.T) *treeDeps {
	t.Helper()
	at := time.Date(2026, 9, 23, 13, 0, 0, 0, time.UTC)
	events, store := platform.NewMemoryEventStore(), networkengine.NewMemoryTreeStore()
	tree, root := testTreeID(1), testUserID(1)
	added := appendUnprojected(t, events, tree, 0, networkengine.EventTypeRootAdded, networkengine.RootAddedPayload{
		TreeID: tree, UserID: root, SponsorID: root, TreeType: "unilevel", EnrolledAt: at})
	require.NoError(t, store.ProjectInsert(t.Context(), networkengine.TreeNodeRow{
		ID: added.ID, TreeID: tree, UserID: root, SponsorID: &root, EnrolledAt: at}, 1))
	appendUnprojected(t, events, tree, 1, networkengine.EventTypeNodePlaced, networkengine.NodePlacedPayload{
		TreeID: tree, UserID: testUserID(2), ParentID: root, SponsorID: root, TreeType: "unilevel", EnrolledAt: at})
	return &treeDeps{events: events, store: store, release: func() error { return nil }}
}

// run returns the exit code, stdout and stderr of r as one text.
func (r pinnedRun) run(t *testing.T, worker string) string {
	t.Helper()
	root := &cobra.Command{Use: "mlmforge"}
	if strings.HasPrefix(r.args, "show-person") && !strings.Contains(r.args, "--help") {
		show := newTreeShowPersonCmd(
			func() (dbTarget, string, error) { return dbTarget{}, "", nil },
			func(context.Context, string, string) (*treeDeps, error) { return pinnedStore(t), nil })
		root.AddCommand(show)
	} else {
		root.AddCommand(newTreeCmdWith(
			func(context.Context, string, string) (*treeDeps, error) {
				if r.answer.openErr != nil {
					return nil, r.answer.openErr
				}
				return &treeDeps{release: func() error { return r.answer.release }}, nil
			},
			func(*treeDeps) treeLoadWriter { return r.answer },
			func(*treeDeps) treeWriter { return r.answer },
		))
	}
	args := strings.Fields(r.args)
	for i := range args {
		args[i] = strings.ReplaceAll(args[i], "_", " ")
	}
	if root.Commands()[0].Name() == "tree" {
		args = append([]string{"tree"}, args...)
		if !strings.Contains(r.args, "--help") {
			args = append(args, "--db-url", "postgres://x", "--worker", worker)
		}
	}
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	if r.ended {
		cancel(errors.New("the test ended it"))
	}
	root.SetContext(ctx)
	stdout, stderr, err := executeCaptured(root, args...)
	return fmt.Sprintf("exit %d\n-- stdout\n%s-- stderr\n%s", exitCode(err), stdout, stderr)
}

const (
	pinAdmin  = " --admin-id a --reason why"
	pinPlace  = "place --tree-id t --user-id u --sponsor-id s --admin-id a"
	pinLoad   = "load --tree-id t --tree-type unilevel"
	pinRemove = "remove --tree-id t --user-id u" + pinAdmin
	pinReject = "reject-event --tree-id t --event-id e1" + pinAdmin
)

// pinnedRuns returns the command lines whose output is pinned.
func pinnedRuns() []pinnedRun {
	failed := errors.New("it failed")
	slot := 1
	saved := networkengine.WriteResult{Stream: "tree-t", EventID: "e2", Version: 2}
	with := func(change func(r *networkengine.WriteResult)) treeAnswer {
		r := saved
		change(&r)
		return treeAnswer{write: r}
	}
	unprojected := func(cause error, seen *networkengine.ProjectionObservation) treeAnswer {
		return with(func(r *networkengine.WriteResult) { r.ProjectionErr, r.Observed = cause, seen })
	}
	at := func(version int64) *networkengine.ProjectionObservation {
		return &networkengine.ProjectionObservation{Version: version, Found: true}
	}
	unreadable, noRow := &networkengine.ProjectionObservation{Err: errors.New("no read")}, &networkengine.ProjectionObservation{}
	caughtUp := &networkengine.CaughtUpEvent{EventID: "e1", Version: 1}
	refused := treeAnswer{write: networkengine.WriteResult{Stream: "tree-t"}, err: failed}
	recorded := refused
	recorded.write.Refusal = &networkengine.RecordedRefusal{EventID: "e9", Stream: "refusal-t"}
	recordedLate := recorded
	recordedLate.write.CaughtUp, recordedLate.write.Warnings, recordedLate.write.ReleaseErr = caughtUp, []string{"careful"}, errors.New("lock lost")
	warned := recordedLate.write
	warned.Refusal = nil
	loaded := func(change func(r *networkengine.LoadResult)) treeAnswer {
		r := networkengine.LoadResult{TreeID: "t", Nodes: 3}
		change(&r)
		return treeAnswer{load: r}
	}
	rejected := func(outcome networkengine.RejectOutcome, cause error, seen *networkengine.ProjectionObservation) treeAnswer {
		return treeAnswer{reject: networkengine.RejectResult{Stream: "tree-t", Outcome: outcome, RejectedEventID: "e1", RejectedVersion: 1,
			EventID: "e2", Version: 2, ProjectionErr: cause, Observed: seen}}
	}
	retried := rejected(networkengine.RejectOutcomeRejected, nil, nil)
	retried.reject.RetryErr, retried.reject.Warnings, retried.reject.ReleaseErr = failed, []string{"careful"}, errors.New("lock lost")
	refusedReject := retried
	refusedReject.err = errors.New("not evidence")
	odd, late, stopped := retried, retried, refusedReject
	odd.reject.Outcome, late.reject.ProjectionErr, late.reject.Observed, stopped.err = "other", failed, at(1), failed
	pending := &networkengine.RejectionPendingError{TreeID: "t", RejectionID: "r1", Version: 3, RejectedEventID: "e2", Projected: 1, Found: true}
	replay := &networkengine.TreeReplayError{TreeID: "t", Stage: networkengine.TreeReplayStageReplay, ReachedVersion: 1, ProjectedVersion: 2, Err: failed}
	refusedBuild := &networkengine.RefusedAfterFailedBuildError{Refusal: errors.New("stream moved"), Build: replay}
	unknown := &networkengine.AppendOutcomeUnknownError{Stream: "tree-t", Version: 2, EventID: "e2", AppendErr: failed, ReadErr: context.Canceled}

	return []pinnedRun{
		{name: "add-root", args: "add-root --tree-id t --user-id u --sponsor-id u --tree-type unilevel --admin-id a", answer: treeAnswer{write: saved}},
		{name: "place", args: pinPlace, answer: treeAnswer{write: saved}},
		{name: "place-from-tank", args: "place-from-tank --tree-id t --user-id u --admin-id a", answer: treeAnswer{write: saved}},
		{name: "drop-from-tank", args: "drop-from-tank --tree-id t --user-id u" + pinAdmin, answer: treeAnswer{write: saved}},
		{name: "remove", args: pinRemove, answer: treeAnswer{write: saved}},
		{name: "move", args: "move --tree-id t --user-id u --parent-id p" + pinAdmin, answer: treeAnswer{write: saved}},

		{name: "a write that prints everything", args: pinPlace, answer: with(func(r *networkengine.WriteResult) {
			r.CaughtUp, r.Placed = caughtUp, &networkengine.Placement{ParentID: "p", Slot: &slot}
			r.Warnings, r.ReleaseErr = []string{"careful"}, errors.New("lock lost")
		})},
		{name: "a placement that was not projected", args: pinPlace, answer: with(func(r *networkengine.WriteResult) {
			r.Placed, r.ProjectionErr, r.Observed = &networkengine.Placement{ParentID: "p", Slot: &slot}, failed, at(1)
		})},
		{name: "a write whose version was not read", args: pinRemove, answer: unprojected(failed, nil)},
		{name: "a write whose version could not be read", args: pinRemove, answer: unprojected(failed, unreadable)},
		{name: "a write with no projection row", args: pinRemove, answer: unprojected(failed, noRow)},
		{name: "a write that was projected after all", args: pinRemove, answer: unprojected(failed, at(2))},
		{name: "a write with the store two behind", args: pinRemove, answer: unprojected(failed, at(0))},
		{name: "a write that was not projected and has warnings", args: pinRemove, answer: with(func(r *networkengine.WriteResult) {
			r.ProjectionErr, r.Observed, r.Warnings, r.ReleaseErr = failed, at(1), []string{"careful"}, errors.New("lock lost")
		})},
		{name: "a removal that matched too few rows", args: pinRemove,
			answer: unprojected(&networkengine.RemovalMismatchError{TreeID: "t", Users: []string{"u", "v"}, Matched: 1}, at(2))},
		{name: "a refused write", args: pinPlace, answer: refused},
		{name: "a refused write that was recorded", args: pinPlace, answer: recorded},
		{name: "a refused write that prints everything", args: pinPlace, answer: recordedLate},
		{name: "a refused write that was not recorded", args: pinPlace, answer: treeAnswer{write: warned,
			err: &networkengine.RefusalNotRecordedError{Stream: "refusal-t", EventID: "e9", Refusal: failed, SaveErr: errors.New("no save"), ReadErr: errors.New("no read")}}},
		{name: "a write that may have been appended", args: pinPlace, answer: treeAnswer{err: unknown}, ended: true},
		{name: "a write whose context ended", args: pinPlace, answer: refused, ended: true},
		{name: "a write with a pending rejection", args: pinPlace, answer: treeAnswer{err: pending}},
		{name: "a write with a blank reason", args: pinPlace + " --reason _"},
		{name: "a write with a bad time", args: pinPlace + " --enrolled-at noon"},
		{name: "a write with a slot and no parent", args: pinPlace + " --position 1"},
		{name: "a write with a missing flag", args: "place --tree-id t"},
		{name: "a failed release", args: pinPlace, answer: treeAnswer{write: saved, release: errors.New("still there")}},
		{name: "a failed open", args: pinPlace, answer: treeAnswer{openErr: failed}},

		{name: "load", args: pinLoad, answer: loaded(func(*networkengine.LoadResult) {})},
		{name: "a load of no rows", args: pinLoad, answer: loaded(func(r *networkengine.LoadResult) { r.Nodes = 0 })},
		{name: "a load that prints everything", args: pinLoad, answer: loaded(func(r *networkengine.LoadResult) {
			r.CaughtUp, r.ProjectedAfter, r.Warnings, r.ReleaseErr = caughtUp, at(1), []string{"careful"}, errors.New("lock lost")
		})},
		{name: "a load that left the store behind", args: pinLoad, answer: loaded(func(r *networkengine.LoadResult) {
			r.CaughtUp, r.ProjectedAfter = caughtUp, at(0)
		})},
		{name: "a load that left no projection row", args: pinLoad, answer: loaded(func(r *networkengine.LoadResult) {
			r.CaughtUp, r.ProjectedAfter = caughtUp, noRow
		})},
		{name: "a load with a pending rejection", args: pinLoad, answer: treeAnswer{err: pending}},
		{name: "a cancelled load with a pending rejection", args: pinLoad, answer: treeAnswer{err: errors.Join(pending, context.Canceled)}},
		{name: "a load refused after a failed build", args: pinLoad, answer: treeAnswer{err: refusedBuild}},
		{name: "a cancelled load refused after a failed build", args: pinLoad, answer: treeAnswer{err: errors.Join(refusedBuild, context.Canceled)}},
		{name: "a load that could not replay", args: pinLoad, answer: treeAnswer{err: replay}},
		{name: "a load refused before the engine", args: pinLoad,
			answer: treeAnswer{err: &networkengine.TreeLoadRejectedError{TreeID: "t", Kind: networkengine.TreeLoadDataInvalid}}},
		{name: "a load that could not redeliver", args: pinLoad,
			answer: treeAnswer{err: &networkengine.CatchUpFailedError{TreeID: "t", EventID: "e1", Version: 1, Type: "tree.node_placed", Err: context.DeadlineExceeded}}},
		{name: "a load that was cancelled", args: pinLoad, answer: treeAnswer{err: errors.Join(replay, context.Canceled)}},
		{name: "a load that failed", args: pinLoad, answer: treeAnswer{err: failed}},

		{name: "reject-event", args: pinReject, answer: retried},
		{name: "a rejection that was pending", args: pinReject, answer: rejected(networkengine.RejectOutcomeResumed, nil, nil)},
		{name: "a rejection already projected", args: pinReject, answer: rejected(networkengine.RejectOutcomeAlreadyApplied, nil, nil)},
		{name: "a rejection with an unknown outcome", args: pinReject, answer: odd},
		{name: "a rejection whose version was not read", args: pinReject, answer: rejected(networkengine.RejectOutcomeRejected, failed, nil)},
		{name: "a rejection whose version could not be read", args: pinReject, answer: rejected(networkengine.RejectOutcomeRejected, failed, unreadable)},
		{name: "a rejection with no projection row", args: pinReject, answer: rejected(networkengine.RejectOutcomeRejected, failed, noRow)},
		{name: "a rejection with the store behind", args: pinReject, answer: rejected(networkengine.RejectOutcomeResumed, failed, at(1))},
		{name: "a rejection that was projected after all", args: pinReject, answer: rejected(networkengine.RejectOutcomeRejected, failed, at(2))},
		{name: "a rejection with the store past it", args: pinReject, answer: rejected(networkengine.RejectOutcomeRejected, failed, at(3))},
		{name: "a rejection that was not projected and has warnings", args: pinReject, answer: late},
		{name: "a refused rejection", args: pinReject, answer: refusedReject},
		{name: "a rejection whose context ended", args: pinReject, answer: stopped, ended: true},
		{name: "a rejection that may have been appended", args: pinReject, answer: treeAnswer{err: unknown}, ended: true},

		{name: "show-person", args: "show-person --tree-id " + testTreeID(1) + " --user-id " + testUserID(1)},
		{name: "show-person for a person who is not in the tree", args: "show-person --tree-id " + testTreeID(1) + " --user-id " + testUserID(3)},
		{name: "show-person in a tree that does not exist", args: "show-person --tree-id " + testTreeID(2) + " --user-id " + testUserID(1)},
	}
}

func TestTreeCommands_PrintWhatIsPinned(t *testing.T) {
	want, err := os.ReadFile("testdata/tree-output.txt")
	require.NoError(t, err)
	pinned := map[string]string{}
	for _, block := range strings.Split(string(want), "=== ")[1:] {
		name, text, _ := strings.Cut(block, "\n")
		pinned[name] = text
	}
	runs := pinnedRuns()
	leaves := leafPaths(newTreeCmd(), nil)
	require.NotEmpty(t, leaves)
	covered := map[string]bool{}
	for _, r := range runs {
		covered[strings.Fields(r.args)[0]] = true
	}
	runs = append(runs, pinnedRun{name: "help", args: "--help"})
	for _, leaf := range leaves {
		assert.True(t, covered[leaf[0]], "no pinned run of %s", leaf[0])
		runs = append(runs, pinnedRun{name: "help for " + leaf[0], args: leaf[0] + " --help"})
	}
	names := make([]string, len(runs))
	for i, r := range runs {
		names[i] = r.name
	}
	assert.ElementsMatch(t, names, slices.Collect(maps.Keys(pinned)), "pinned outputs")
	worker := workerStub(t)
	for _, r := range runs {
		t.Run(r.name, func(t *testing.T) {
			assert.Equal(t, pinned[r.name], r.run(t, worker))
		})
	}
}
