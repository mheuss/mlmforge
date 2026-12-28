package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recordingWriter captures the request each write command sends.
type recordingWriter struct {
	addRoot       networkengine.AddRootRequest
	place         networkengine.PlaceRequest
	placeFromTank networkengine.PlaceFromTankRequest
	dropFromTank  networkengine.TankDropRequest
	remove        networkengine.RemoveRequest
	move          networkengine.MoveRequest
	result        networkengine.WriteResult
	err           error
	reject        networkengine.RejectRequest
	rejectResult  networkengine.RejectResult
}

func (w *recordingWriter) AddRoot(_ context.Context, r networkengine.AddRootRequest) (networkengine.WriteResult, error) {
	w.addRoot = r
	return w.result, w.err
}

func (w *recordingWriter) Place(_ context.Context, r networkengine.PlaceRequest) (networkengine.WriteResult, error) {
	w.place = r
	return w.result, w.err
}

func (w *recordingWriter) PlaceFromTank(_ context.Context, r networkengine.PlaceFromTankRequest) (networkengine.WriteResult, error) {
	w.placeFromTank = r
	return w.result, w.err
}

func (w *recordingWriter) DropFromTank(_ context.Context, r networkengine.TankDropRequest) (networkengine.WriteResult, error) {
	w.dropFromTank = r
	return w.result, w.err
}

func (w *recordingWriter) Remove(_ context.Context, r networkengine.RemoveRequest) (networkengine.WriteResult, error) {
	w.remove = r
	return w.result, w.err
}

func (w *recordingWriter) Move(_ context.Context, r networkengine.MoveRequest) (networkengine.WriteResult, error) {
	w.move = r
	return w.result, w.err
}

func (w *recordingWriter) Reject(_ context.Context, r networkengine.RejectRequest) (networkengine.RejectResult, error) {
	w.reject = r
	return w.rejectResult, w.err
}

// runWriteCmd executes one write subcommand against w.
func runWriteCmd(t *testing.T, w treeWriter, args ...string) (*cmdOutput, error) {
	t.Helper()
	return runWriteCmdContext(t, context.Background(), w, args...)
}

// runWriteCmdContext executes one write subcommand against w under ctx, as testAdmin.
func runWriteCmdContext(t *testing.T, ctx context.Context, w treeWriter, args ...string) (*cmdOutput, error) {
	t.Helper()
	return runWriteCmdAsTyped(t, ctx, w, asAdmin(args)...)
}

// runWriteCmdAsTyped executes one write subcommand against w under ctx, with only the flags args names.
func runWriteCmdAsTyped(t *testing.T, ctx context.Context, w treeWriter, args ...string) (*cmdOutput, error) {
	t.Helper()
	cmd := newTreeCmdWith(
		func(context.Context, string, string) (*treeDeps, error) {
			return &treeDeps{release: func() error { return nil }}, nil
		},
		nil,
		func(*treeDeps) treeWriter { return w },
	)
	out := &cmdOutput{}
	cmd.SetOut(&out.stdout)
	cmd.SetErr(&out.stderr)
	cmd.SetArgs(append(args, "--db-url", "postgres://x", "--worker", workerStub(t)))
	return out, cmd.ExecuteContext(ctx)
}

func TestNewTreeCmd_RegistersTheWriteSubcommands(t *testing.T) {
	writes := []string{"add-root", "place", "place-from-tank", "drop-from-tank", "remove", "move", "reject-event"}
	requireNamesEveryTreeLeaf(t, writes, map[string]string{
		"load":        "load appends no event",
		"show-person": "show-person appends no event",
	})
	names := map[string]bool{}
	for _, c := range newTreeCmd().Commands() {
		names[c.Name()] = true
	}

	for _, want := range writes {
		assert.True(t, names[want], "missing subcommand %s", want)
	}
}

func TestTreeAddRootCmd_PassesItsFlagsToTheWriter(t *testing.T) {
	w := &recordingWriter{}

	_, err := runWriteCmd(t, w, "add-root", "--tree-id", "t", "--user-id", "u", "--sponsor-id", "s",
		"--tree-type", "matrix", "--matrix-width", "3", "--matrix-spillover", "breadth_first",
		"--enrolled-at", "2026-09-23T08:00:00-04:00")

	require.NoError(t, err)
	width, spillover := 3, "breadth_first"
	assert.Equal(t, networkengine.AddRootRequest{
		TreeID: "t", UserID: "u", SponsorID: "s", TreeType: "matrix",
		MatrixWidth: &width, MatrixSpillover: &spillover,
		EnrolledAt: time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC),
		Actor:      w.addRoot.Actor, Reason: testReason,
	}, w.addRoot)
}

func TestTreeAddRootCmd_LeavesMatrixParametersUnsetWhenAbsent(t *testing.T) {
	w := &recordingWriter{}

	_, err := runWriteCmd(t, w, "add-root", "--tree-id", "t", "--user-id", "u", "--sponsor-id", "s",
		"--tree-type", "unilevel")

	require.NoError(t, err)
	assert.Nil(t, w.addRoot.MatrixWidth)
	assert.Nil(t, w.addRoot.MatrixSpillover)
}

func TestTreePlaceCmd_PassesItsFlagsToTheWriter(t *testing.T) {
	w := &recordingWriter{}

	_, err := runWriteCmd(t, w, "place", "--tree-id", "t", "--user-id", "u", "--parent-id", "p",
		"--sponsor-id", "s", "--position", "0", "--enrolled-at", "2026-09-23T12:00:00Z")

	require.NoError(t, err)
	zero := 0
	assert.Equal(t, networkengine.PlaceRequest{
		TreeID: "t", UserID: "u", ParentID: "p", SponsorID: "s", Position: &zero,
		EnrolledAt: time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC),
		Actor:      w.place.Actor, Reason: testReason,
	}, w.place)
}

func TestTreePlaceCmd_SendsNoPositionWhenTheFlagIsAbsent(t *testing.T) {
	w := &recordingWriter{}

	_, err := runWriteCmd(t, w, "place", "--tree-id", "t", "--user-id", "u", "--parent-id", "p", "--sponsor-id", "s")

	require.NoError(t, err)
	assert.Nil(t, w.place.Position)
}

func TestTreePlaceCmd_SendsNoParentWhenTheFlagIsAbsent(t *testing.T) {
	w := &recordingWriter{}

	_, err := runWriteCmd(t, w, "place", "--tree-id", "t", "--user-id", "u", "--sponsor-id", "s")

	require.NoError(t, err)
	assert.Equal(t, "u", w.place.UserID)
	assert.Empty(t, w.place.ParentID)
	assert.Nil(t, w.place.Position)
}

func TestTreePlaceCmd_RefusesAPositionWithNoParent(t *testing.T) {
	w := &recordingWriter{}

	_, err := runWriteCmd(t, w, "place", "--tree-id", "t", "--user-id", "u", "--sponsor-id", "s", "--position", "0")

	require.EqualError(t, err, "--position was given with no --parent-id")
	assert.Equal(t, networkengine.PlaceRequest{}, w.place, "the writer was called")
}

func TestTreePlaceCmd_RefusesAnEmptyParent(t *testing.T) {
	for name, args := range map[string][]string{
		"with a position":  {"--parent-id", "", "--position", "0"},
		"with no position": {"--parent-id", ""},
	} {
		t.Run(name, func(t *testing.T) {
			w := &recordingWriter{}

			_, err := runWriteCmd(t, w, append([]string{"place", "--tree-id", "t", "--user-id", "u", "--sponsor-id", "s"}, args...)...)

			require.EqualError(t, err, "--parent-id was given an empty value")
			assert.Equal(t, networkengine.PlaceRequest{}, w.place, "the writer was called")
		})
	}
}

func TestTreePlaceCmd_HelpNamesAMatrixPlacementWithNeitherFlag(t *testing.T) {
	cmd := newTreePlaceCmd(nil, nil, nil)

	assert.Equal(t, "Append a placement and try to project it", cmd.Short)
	assert.Contains(t, cmd.Long, "A matrix tree takes both or neither.")
	assert.Contains(t, cmd.Long, "Slots count from 0.")
	assert.Contains(t, cmd.Long, "With neither, the user takes the first open slot below --sponsor-id, searched breadth-first.")
	assert.Contains(t, cmd.Long, "It prints the parent and the slot the event records. A unilevel tree has no slot.")
	flag := cmd.Flags().Lookup("parent-id")
	require.NotNil(t, flag)
	assert.Contains(t, flag.Usage, "Leave out both --parent-id and --position to let a matrix tree choose the slot")
}

func TestTreePlaceFromTankCmd_PassesItsFlagsToTheWriter(t *testing.T) {
	w := &recordingWriter{}

	_, err := runWriteCmd(t, w, "place-from-tank", "--tree-id", "t", "--user-id", "u", "--parent-id", "p",
		"--position", "2")

	require.NoError(t, err)
	two := 2
	assert.Equal(t, networkengine.PlaceFromTankRequest{TreeID: "t", UserID: "u", ParentID: "p", Position: &two,
		Actor: w.placeFromTank.Actor, Reason: testReason},
		w.placeFromTank)
}

func TestTreePlaceFromTankCmd_PassesSkipWaitingSponsorToTheWriter(t *testing.T) {
	w := &recordingWriter{}

	_, err := runWriteCmd(t, w, "place-from-tank", "--tree-id", "t", "--user-id", "u", "--skip-waiting-sponsor")

	require.NoError(t, err)
	assert.Equal(t, networkengine.PlaceFromTankRequest{TreeID: "t", UserID: "u", SkipWaitingSponsor: true,
		Actor: w.placeFromTank.Actor, Reason: testReason}, w.placeFromTank)
}

func TestTreePlaceFromTankCmd_SendsNeitherParentNorPositionWhenBothAreAbsent(t *testing.T) {
	w := &recordingWriter{}

	_, err := runWriteCmd(t, w, "place-from-tank", "--tree-id", "t", "--user-id", "u")

	require.NoError(t, err)
	assert.Equal(t, networkengine.PlaceFromTankRequest{TreeID: "t", UserID: "u",
		Actor: w.placeFromTank.Actor, Reason: testReason}, w.placeFromTank)
}

func TestTreePlaceFromTankCmd_SendsNoPositionWhenTheFlagIsAbsent(t *testing.T) {
	w := &recordingWriter{}

	_, err := runWriteCmd(t, w, "place-from-tank", "--tree-id", "t", "--user-id", "u", "--parent-id", "p")

	require.NoError(t, err)
	assert.Equal(t, networkengine.PlaceFromTankRequest{TreeID: "t", UserID: "u", ParentID: "p",
		Actor: w.placeFromTank.Actor, Reason: testReason}, w.placeFromTank)
}

func TestTreePlaceFromTankCmd_RefusesAPositionWithNoParent(t *testing.T) {
	w := &recordingWriter{}

	_, err := runWriteCmd(t, w, "place-from-tank", "--tree-id", "t", "--user-id", "u", "--position", "0")

	require.EqualError(t, err, "--position was given with no --parent-id")
	assert.Equal(t, networkengine.PlaceFromTankRequest{}, w.placeFromTank, "request the writer recorded")
}

func TestTreePlaceFromTankCmd_RefusesAnEmptyParent(t *testing.T) {
	w := &recordingWriter{}

	_, err := runWriteCmd(t, w, "place-from-tank", "--tree-id", "t", "--user-id", "u", "--parent-id", "")

	require.EqualError(t, err, "--parent-id was given an empty value")
	assert.Equal(t, networkengine.PlaceFromTankRequest{}, w.placeFromTank, "request the writer recorded")
}

func TestTreePlaceFromTankCmd_HelpNamesTheSponsorRule(t *testing.T) {
	cmd := newTreePlaceFromTankCmd(nil, nil, nil)

	assert.Equal(t, "Append a placement of a user in the holding tank and try to project it", cmd.Short)
	assert.Contains(t, cmd.Long, "The user's sponsor is the first sponsor up their recorded sponsor history who is still in the tree.")
	assert.Contains(t, cmd.Long, "When the search up that history reaches a sponsor who is waiting in the tank before one who is in the tree, it refuses with SPONSOR_IN_HOLDING_TANK and names them.")
	assert.Contains(t, cmd.Long, "--skip-waiting-sponsor skips every waiting sponsor up the line, not only the direct one.")
	flag := cmd.Flags().Lookup("skip-waiting-sponsor")
	require.NotNil(t, flag, "flag --skip-waiting-sponsor")
	assert.Equal(t, "Skip every sponsor up the line who is in the holding tank, not only the direct one", flag.Usage)
	assert.Equal(t, "false", flag.DefValue)
	assert.Contains(t, cmd.Long, "When the search runs out of recorded sponsors, it refuses with NO_SURVIVING_SPONSOR. A refused user stays in the tank.")
	assert.Contains(t, cmd.Long, "The NO_SURVIVING_SPONSOR refusal is recorded as a placement.refused event. The SPONSOR_IN_HOLDING_TANK refusal is not.")
	assert.Contains(t, cmd.Long, "The user keeps the enrollment time their tank entry holds.")
	assert.Contains(t, cmd.Long, "The tree must be a matrix. Give --parent-id and --position together, or neither. Slots count from 0.")
	assert.Contains(t, cmd.Long, "With neither, the user takes the first open slot below their new sponsor, searched breadth-first.")
	assert.Contains(t, cmd.Long, "It prints the parent and the slot the event records.")
	assert.Nil(t, cmd.Flags().Lookup("sponsor-id"), "flag --sponsor-id")
	assert.Nil(t, cmd.Flags().Lookup("enrolled-at"), "flag --enrolled-at")
}

func TestTreeRemoveCmd_PassesItsFlagsToTheWriter(t *testing.T) {
	w := &recordingWriter{}

	_, err := runWriteCmd(t, w, "remove", "--tree-id", "t", "--user-id", "u")

	require.NoError(t, err)
	assert.Equal(t, networkengine.RemoveRequest{
		TreeID: "t", UserID: "u", Actor: w.remove.Actor, Reason: testReason,
	}, w.remove)
}

func TestTreePlaceCmd_ReportsTheAppendOnStdout(t *testing.T) {
	w := &recordingWriter{result: networkengine.WriteResult{
		Stream: "tree-t", EventID: "e2", Version: 2,
		CaughtUp: &networkengine.CaughtUpEvent{EventID: "e1", Version: 1, Type: networkengine.EventTypeRootAdded},
	}}

	out, err := runWriteCmd(t, w, "place", "--tree-id", "t", "--user-id", "u", "--parent-id", "p", "--sponsor-id", "p")

	require.NoError(t, err)
	assert.Equal(t, "redelivered event e1 at version 1\nappended event e2 at version 2 to stream tree-t; projected\n",
		out.stdout.String())
	assert.Empty(t, out.stderr.String())
}

func TestTreePlaceCmd_ReportsARedeliveryAheadOfARefusal(t *testing.T) {
	refusal := errors.New("check_change in tree t returned: engine error [USER_NOT_FOUND]; nothing was appended")
	w := &recordingWriter{
		result: networkengine.WriteResult{
			Stream:   "tree-t",
			CaughtUp: &networkengine.CaughtUpEvent{EventID: "e1", Version: 1, Type: networkengine.EventTypeRootAdded},
		},
		err: refusal,
	}

	out, err := runWriteCmd(t, w, "place", "--tree-id", "t", "--user-id", "u", "--parent-id", "p", "--sponsor-id", "p")

	require.ErrorIs(t, err, refusal)
	assert.Equal(t, "redelivered event e1 at version 1\n", out.stdout.String())
}

// projectionFailure is a confirmed append at version 2 whose projection
// failed, with the version the writer read afterwards.
func projectionFailure(observed *networkengine.ProjectionObservation) networkengine.WriteResult {
	return networkengine.WriteResult{
		Stream: "tree-t", EventID: "e2", Version: 2,
		ProjectionErr: errors.New("engine apply_change failed after 2 retries"),
		Observed:      observed,
	}
}

const projectionWarning = "warning: event e2 at version 2 was appended and its projection returned an error: " +
	"engine apply_change failed after 2 retries."

func TestTreePlaceCmd_ReportsAProjectionFailureByWhatItObserved(t *testing.T) {
	notCurrent := "Error: event e2 at version 2 was appended and the store was not observed current\n"
	cases := []struct {
		name     string
		observed *networkengine.ProjectionObservation
		stderr   string
		exit     int
	}{
		{
			name:     "one behind",
			observed: &networkengine.ProjectionObservation{Version: 1, Found: true},
			stderr:   projectionWarning + " The tree's projected version is 1. The next write or tree load of this tree redelivers it.\n" + notCurrent,
			exit:     3,
		},
		{
			name:     "current",
			observed: &networkengine.ProjectionObservation{Version: 2, Found: true},
			stderr:   projectionWarning + " The tree's projected version is 2.\n",
			exit:     0,
		},
		{
			name:     "two behind",
			observed: &networkengine.ProjectionObservation{Version: 0, Found: true},
			stderr:   projectionWarning + " The tree's projected version is 0.\n" + notCurrent,
			exit:     3,
		},
		{
			name:     "no projection row",
			observed: &networkengine.ProjectionObservation{},
			stderr:   projectionWarning + " The tree has no projection row.\n" + notCurrent,
			exit:     3,
		},
		{
			name:     "the read failed",
			observed: &networkengine.ProjectionObservation{Err: errors.New("connection reset")},
			stderr:   projectionWarning + " The tree's projected version could not be read: connection reset.\n" + notCurrent,
			exit:     3,
		},
		{
			name:   "not read",
			stderr: projectionWarning + " The tree's projected version was not read.\n" + notCurrent,
			exit:   3,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := &recordingWriter{result: projectionFailure(tc.observed)}

			out, err := runWriteCmd(t, w, "place", "--tree-id", "t", "--user-id", "u", "--parent-id", "p", "--sponsor-id", "p")

			assert.Equal(t, tc.exit, exitCode(err))
			assert.Equal(t, "appended event e2 at version 2 to stream tree-t; projection returned an error\n", out.stdout.String())
			assert.Equal(t, tc.stderr, out.stderr.String())
		})
	}
}

func TestTreePlaceCmds_PrintThePlaceTheEventRecords(t *testing.T) {
	slot := 0
	for _, command := range []string{"place", "place-from-tank"} {
		for name, tc := range map[string]struct {
			slot          *int
			projectionErr error
			want          string
			exit          int
		}{
			"with a slot": {
				slot: &slot,
				want: "appended event e2 at version 2 to stream tree-t; projected\nparent: p\nslot: 0\n",
			},
			"with no slot": {
				want: "appended event e2 at version 2 to stream tree-t; projected\nparent: p\n",
			},
			"after a projection error": {
				slot: &slot, projectionErr: errors.New("engine apply_change failed after 2 retries"), exit: 3,
				want: "appended event e2 at version 2 to stream tree-t; projection returned an error\n" +
					"the event records this place:\nparent: p\nslot: 0\n",
			},
		} {
			t.Run(command+" "+name, func(t *testing.T) {
				w := &recordingWriter{result: networkengine.WriteResult{
					Stream: "tree-t", EventID: "e2", Version: 2, ProjectionErr: tc.projectionErr,
					Placed: &networkengine.Placement{ParentID: "p", Slot: tc.slot},
				}}
				args := []string{command, "--tree-id", "t", "--user-id", "u"}
				if command == "place" {
					args = append(args, "--sponsor-id", "s")
				}

				out, err := runWriteCmd(t, w, args...)

				assert.Equal(t, tc.exit, exitCode(err))
				assert.Equal(t, tc.want, out.stdout.String())
			})
		}
	}
}

func TestReportWrite_PrintsNoPlaceWhenNoAppendWasConfirmed(t *testing.T) {
	var out, warn bytes.Buffer
	unknown := &networkengine.AppendOutcomeUnknownError{
		Stream: "tree-t", Version: 2, EventID: "e2",
		AppendErr: errors.New("connection reset"), ReadErr: errors.New("read timed out"),
	}
	res := networkengine.WriteResult{Stream: "tree-t", Placed: &networkengine.Placement{ParentID: "p"}}

	err := reportWrite(t.Context(), treeKind, &out, &warn, res, unknown)

	require.ErrorIs(t, err, unknown)
	assert.Empty(t, out.String())
}

func TestTreeAddRootCmd_PromisesARedeliveryWhenTheRootLeftNoProjectionRow(t *testing.T) {
	w := &recordingWriter{result: networkengine.WriteResult{
		Stream: "tree-t", EventID: "e1", Version: 1,
		ProjectionErr: errors.New("store root node: connection reset"),
		Observed:      &networkengine.ProjectionObservation{},
	}}

	out, err := runWriteCmd(t, w, "add-root", "--tree-id", "t", "--user-id", "u", "--sponsor-id", "u", "--tree-type", "unilevel")

	assert.Equal(t, 3, exitCode(err))
	assert.Equal(t, "warning: event e1 at version 1 was appended and its projection returned an error: store root node: connection reset. "+
		"The tree has no projection row. The next write or tree load of this tree redelivers it.\n"+
		"Error: event e1 at version 1 was appended and the store was not observed current\n", out.stderr.String())
}

func TestTreePlaceCmd_ExitsZeroForAStoreObservedPastARefusedEvent(t *testing.T) {
	refused := &networkengine.ProjectionRefusedError{TreeID: "t", EventVersion: 2, ProjectedVersion: 3}
	w := &recordingWriter{result: networkengine.WriteResult{
		Stream: "tree-t", EventID: "e2", Version: 2,
		ProjectionErr: fmt.Errorf("project event e2 at version 2 in stream tree-t: %w", refused),
		Observed:      &networkengine.ProjectionObservation{Version: 3, Found: true},
	}}

	out, err := runWriteCmd(t, w, "place", "--tree-id", "t", "--user-id", "u", "--parent-id", "p", "--sponsor-id", "p")

	require.NoError(t, err, "a store observed past the event exits 0")
	assert.Equal(t, "appended event e2 at version 2 to stream tree-t; projection returned an error\n", out.stdout.String())
	assert.Equal(t, "warning: event e2 at version 2 was appended and its projection returned an error: "+
		"project event e2 at version 2 in stream tree-t: tree t has projected version 3; "+
		"the event at version 2 was not projected. The tree's projected version is 3.\n", out.stderr.String())
}

func TestTreeRemoveCmd_ExitsNonZeroForAStampMismatchAtTheEventsVersion(t *testing.T) {
	mismatch := &networkengine.RemovalMismatchError{TreeID: "t", Users: []string{"u"}, Matched: 0}
	w := &recordingWriter{result: networkengine.WriteResult{
		Stream: "tree-t", EventID: "e5", Version: 5,
		ProjectionErr: fmt.Errorf("project event e5 at version 5 in stream tree-t: remove node and re-sponsor recruits: %w", mismatch),
		Observed:      &networkengine.ProjectionObservation{Version: 5, Found: true},
	}}

	out, err := runWriteCmd(t, w, "remove", "--tree-id", "t", "--user-id", "u")

	assert.Equal(t, 3, exitCode(err))
	assert.Equal(t, "appended event e5 at version 5 to stream tree-t; projection returned an error\n", out.stdout.String())
	assert.Equal(t, "warning: event e5 at version 5 was appended and its projection returned an error: "+
		"project event e5 at version 5 in stream tree-t: remove node and re-sponsor recruits: "+
		"tombstoning removed users [u] in tree t matched 0 of 1 active rows. The tree's projected version is 5.\n"+
		"Error: event e5 at version 5 was appended and its removal's tombstone matched 0 of the 1 users the event removes\n",
		out.stderr.String())
	assert.NotContains(t, out.stderr.String(), "redelivers")
}

func TestTreeRemoveCmd_ExitsNonZeroForAPartialStampMismatchPastTheEventsVersion(t *testing.T) {
	mismatch := &networkengine.RemovalMismatchError{TreeID: "t", Users: []string{"u", "v"}, Matched: 1}
	w := &recordingWriter{result: networkengine.WriteResult{
		Stream: "tree-t", EventID: "e5", Version: 5,
		ProjectionErr: fmt.Errorf("project event e5 at version 5 in stream tree-t: %w", mismatch),
		Observed:      &networkengine.ProjectionObservation{Version: 6, Found: true},
	}}

	out, err := runWriteCmd(t, w, "remove", "--tree-id", "t", "--user-id", "u")

	assert.Equal(t, 3, exitCode(err))
	assert.Contains(t, out.stderr.String(),
		"Error: event e5 at version 5 was appended and its removal's tombstone matched 1 of the 2 users the event removes\n")
}

func TestTreeRemoveCmd_ExitsZeroForAnotherProjectionErrorAtTheEventsVersion(t *testing.T) {
	w := &recordingWriter{result: networkengine.WriteResult{
		Stream: "tree-t", EventID: "e5", Version: 5,
		ProjectionErr: errors.New("project event e5 at version 5 in stream tree-t: remove node and re-sponsor recruits: " +
			"tombstoning removed users [u] in tree t matched 0 of 1 active rows"),
		Observed: &networkengine.ProjectionObservation{Version: 5, Found: true},
	}}

	out, err := runWriteCmd(t, w, "remove", "--tree-id", "t", "--user-id", "u")

	require.NoError(t, err, "an error of no mismatch type, with the store observed at the event's version, exits 0")
	assert.Equal(t, "appended event e5 at version 5 to stream tree-t; projection returned an error\n", out.stdout.String())
	assert.Equal(t, "warning: event e5 at version 5 was appended and its projection returned an error: "+
		"project event e5 at version 5 in stream tree-t: remove node and re-sponsor recruits: "+
		"tombstoning removed users [u] in tree t matched 0 of 1 active rows. The tree's projected version is 5.\n",
		out.stderr.String())
}

func TestTreeRemoveCmd_NamesTheStampMismatchExitInItsHelp(t *testing.T) {
	const sentence = "with any warnings on stderr. " +
		"The exception is a removal whose tombstone matched fewer active rows than the users the event removes. " +
		"That case exits 3 even when the store was observed current."
	for _, c := range newTreeCmd().Commands() {
		switch c.Name() {
		case "remove":
			assert.Contains(t, c.Long, sentence)
		default:
			assert.NotContains(t, c.Long, sentence, "%s help", c.Name())
		}
	}
}

func TestTreeRemoveCmd_ExitsZeroForAProjectionThatReturnedNoError(t *testing.T) {
	w := &recordingWriter{result: networkengine.WriteResult{Stream: "tree-t", EventID: "e5", Version: 5}}

	out, err := runWriteCmd(t, w, "remove", "--tree-id", "t", "--user-id", "u")

	require.NoError(t, err)
	assert.Equal(t, "appended event e5 at version 5 to stream tree-t; projected\n", out.stdout.String())
	assert.Empty(t, out.stderr.String())
}

func TestTreeWriteCmds_NameTheirExitCodesInTheirHelp(t *testing.T) {
	var named []string
	for _, c := range newTreeCmd().Commands() {
		if slices.Contains([]string{"place", "place-from-tank", "remove"}, c.Name()) {
			assert.Contains(t, c.Long, "refusal is recorded as a placement.refused event.", "%s help", c.Name())
			assert.Contains(t, c.Long, "The exception is a placement.refused event that was not confirmed as recorded. "+
				"That case exits 4. A refusal that was recorded exits 1.", "%s help", c.Name())
		} else {
			assert.NotContains(t, c.Long, "placement.refused", "%s help", c.Name())
			assert.NotContains(t, strings.ToLower(c.Long), "exits 4", "%s help", c.Name())
		}
		switch c.Name() {
		case "add-root", "place", "place-from-tank", "drop-from-tank", "remove", "move":
			named = append(named, c.Name())
			assert.Contains(t, c.Long, "Exits 0 when the event was appended and the store was observed current, "+
				"with any warnings on stderr.", "%s help", c.Name())
			assert.Contains(t, c.Long, "Exits 3 when the event was appended and the store was not observed current.",
				"%s help", c.Name())
			assert.Contains(t, c.Long, "Exits 1 when no append was confirmed.", "%s help", c.Name())
		case "load":
			named = append(named, c.Name())
			assert.NotContains(t, c.Long, "Exits 3", "load never appends")
			assert.Contains(t, c.Long, "Exits 0 when the load finished, including after a redelivery, "+
				"with any warnings on stderr.", "load help")
			assert.Contains(t, c.Long, "Exits 1 on any other failure, including when", "load help")
			assert.Contains(t, c.Long, "When the stream ends with a rejection one or two events past the store, it refuses instead and names tree reject-event.", "load help")
		}
	}
	covered := []string{"add-root", "place", "place-from-tank", "drop-from-tank", "remove", "move", "load"}
	assert.ElementsMatch(t, covered, named)
	requireNamesEveryTreeLeaf(t, covered, map[string]string{
		"reject-event": "reject-event states its own exit codes",
		"show-person":  "show-person states its own exit codes",
	})
}

func TestTreePlaceCmd_WarnsOnAReleaseFailureAfterAProjectionFailure(t *testing.T) {
	res := projectionFailure(&networkengine.ProjectionObservation{Version: 1, Found: true})
	res.ReleaseErr = errors.New("pg_advisory_unlock for structure t returned false")
	w := &recordingWriter{result: res}

	out, err := runWriteCmd(t, w, "place", "--tree-id", "t", "--user-id", "u", "--parent-id", "p", "--sponsor-id", "p")

	assert.Equal(t, 3, exitCode(err))
	assert.Equal(t, projectionWarning+" The tree's projected version is 1. The next write or tree load of this tree redelivers it.\n"+
		"warning: releasing the tree lock reported: pg_advisory_unlock for structure t returned false\n"+
		"Error: event e2 at version 2 was appended and the store was not observed current\n", out.stderr.String())
}

func TestTreePlaceCmd_ExitsNonZeroWhenTheOutcomeIsUnknown(t *testing.T) {
	w := &recordingWriter{
		result: networkengine.WriteResult{Stream: "tree-t"},
		err: &networkengine.AppendOutcomeUnknownError{
			Stream: "tree-t", Version: 2, EventID: "e2",
			AppendErr: errors.New("connection reset"), ReadErr: errors.New("read timed out"),
		},
	}

	out, err := runWriteCmd(t, w, "place", "--tree-id", "t", "--user-id", "u", "--parent-id", "p", "--sponsor-id", "p")

	var unknown *networkengine.AppendOutcomeUnknownError
	require.ErrorAs(t, err, &unknown)
	assert.Empty(t, out.stdout.String())
	assert.Contains(t, out.stderr.String(), "reading version 2 to confirm it returned: read timed out")
	assert.NotContains(t, out.stderr.String(), "Usage:")
}

func TestTreeRemoveCmd_WarnsWhenTheLockReleaseFails(t *testing.T) {
	w := &recordingWriter{result: networkengine.WriteResult{
		Stream: "tree-t", EventID: "e3", Version: 3,
		ReleaseErr: errors.New("pg_advisory_unlock for structure t returned false"),
	}}

	out, err := runWriteCmd(t, w, "remove", "--tree-id", "t", "--user-id", "u")

	require.NoError(t, err)
	assert.Equal(t, "warning: releasing the tree lock reported: pg_advisory_unlock for structure t returned false\n",
		out.stderr.String())
}

// sigWriter raises one signal at this process and reports whether the
// context it was handed saw the cancellation.
type sigWriter struct {
	recordingWriter
	sig     syscall.Signal
	sawDone bool
}

func (w *sigWriter) Place(ctx context.Context, _ networkengine.PlaceRequest) (networkengine.WriteResult, error) {
	if err := syscall.Kill(syscall.Getpid(), w.sig); err != nil {
		return networkengine.WriteResult{}, err
	}
	select {
	case <-ctx.Done():
		w.sawDone = true
	case <-time.After(2 * time.Second):
	}
	return networkengine.WriteResult{}, ctx.Err()
}

func TestTreePlaceCmd_SignalsCancelTheWrite(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			keepAlive := make(chan os.Signal, 1)
			signal.Notify(keepAlive, sig)
			defer signal.Stop(keepAlive)
			w := &sigWriter{sig: sig}

			_, err := runWriteCmd(t, w, "place", "--tree-id", "t", "--user-id", "u", "--parent-id", "p", "--sponsor-id", "p")

			require.True(t, w.sawDone, "%s must reach the writer's context", sig)
			require.ErrorContains(t, err, "signal received) and no append was confirmed")
		})
	}
}

func TestTreePlaceCmd_ReportsAnUnknownOutcomeAheadOfItsCancellation(t *testing.T) {
	w := &recordingWriter{
		result: networkengine.WriteResult{Stream: "tree-t"},
		err: &networkengine.AppendOutcomeUnknownError{
			Stream: "tree-t", Version: 2, EventID: "e2",
			AppendErr: context.Canceled, ReadErr: errors.New("read timed out"),
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	out, err := runWriteCmdContext(t, ctx, w, "place", "--tree-id", "t", "--user-id", "u", "--parent-id", "p", "--sponsor-id", "p")

	var unknown *networkengine.AppendOutcomeUnknownError
	require.ErrorAs(t, err, &unknown)
	assert.Contains(t, out.stderr.String(), "whether the event was appended is unknown")
	assert.NotContains(t, out.stderr.String(), "context ended")
}

func TestTreePlaceCmd_ReportsARefusalByWhetherItWasRecorded(t *testing.T) {
	refusal := &networkengine.PolicyRefusal{Code: "SPONSOR_NOT_IN_TREE", Message: "sponsor s is not in the tree"}
	for name, tc := range map[string]struct {
		result networkengine.WriteResult
		err    error
		exit   int
		stdout string
	}{
		"recorded": {
			result: networkengine.WriteResult{Stream: "tree-t", Refusal: &networkengine.RecordedRefusal{Stream: "refusal-t", EventID: "e9"}},
			err:    refusal, exit: 1, stdout: "recorded the refusal as event e9 in stream refusal-t\n",
		},
		"not recorded": {
			result: networkengine.WriteResult{Stream: "tree-t"},
			err: &networkengine.RefusalNotRecordedError{Stream: "refusal-t", EventID: "e9", Refusal: refusal,
				SaveErr: errors.New("connection reset")},
			exit: 4,
		},
	} {
		for _, ended := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, context ended %t", name, ended), func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				if ended {
					cancel()
				}
				w := &recordingWriter{result: tc.result, err: tc.err}

				out, err := runWriteCmdContext(t, ctx, w, "place", "--tree-id", "t", "--user-id", "u", "--sponsor-id", "s")

				require.EqualError(t, err, tc.err.Error())
				assert.Equal(t, tc.exit, exitCode(err))
				assert.Equal(t, tc.stdout, out.stdout.String())
				assert.Equal(t, "Error: "+tc.err.Error()+"\n", out.stderr.String())
			})
		}
	}
}

func TestTreePlaceCmd_ReportsAWriteWhoseContextEnded(t *testing.T) {
	w := &recordingWriter{result: networkengine.WriteResult{Stream: "tree-t"}, err: context.Canceled}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	out, err := runWriteCmdContext(t, ctx, w, "place", "--tree-id", "t", "--user-id", "u", "--parent-id", "p", "--sponsor-id", "p")

	require.ErrorIs(t, err, context.Canceled)
	assert.Contains(t, out.stderr.String(),
		"the command's context ended (context canceled) and no append was confirmed: context canceled")
}

func TestTreePlaceCmd_ReportsAnInternalDeadlineUnchanged(t *testing.T) {
	inner := fmt.Errorf("store write: %w", context.DeadlineExceeded)
	w := &recordingWriter{result: networkengine.WriteResult{Stream: "tree-t"}, err: inner}

	out, err := runWriteCmd(t, w, "place", "--tree-id", "t", "--user-id", "u", "--parent-id", "p", "--sponsor-id", "p")

	require.Equal(t, inner, err)
	assert.NotContains(t, out.stderr.String(), "context ended")
}

func TestTreePlaceCmd_WarnsOnAReleaseFailureAlongsideAnError(t *testing.T) {
	unknown := &networkengine.AppendOutcomeUnknownError{
		Stream: "tree-t", Version: 2, EventID: "e2",
		AppendErr: errors.New("connection reset"), ReadErr: errors.New("read timed out"),
	}
	w := &recordingWriter{
		result: networkengine.WriteResult{Stream: "tree-t", ReleaseErr: errors.New("pg_advisory_unlock for structure t returned false")},
		err:    unknown,
	}

	out, err := runWriteCmd(t, w, "place", "--tree-id", "t", "--user-id", "u", "--parent-id", "p", "--sponsor-id", "p")

	require.ErrorIs(t, err, unknown)
	assert.Contains(t, out.stderr.String(), "warning: releasing the tree lock reported: pg_advisory_unlock for structure t returned false\n")
}

func TestTreeWriteCmds_RequireTheirFlags(t *testing.T) {
	cases := map[string][]string{
		"add-root":        {"--tree-id", "t", "--user-id", "u", "--sponsor-id", "s", "--tree-type", "unilevel", "--admin-id", "a"},
		"place":           {"--tree-id", "t", "--user-id", "u", "--sponsor-id", "s", "--admin-id", "a"},
		"remove":          {"--tree-id", "t", "--user-id", "u", "--admin-id", "a", "--reason", "r"},
		"place-from-tank": {"--tree-id", "t", "--user-id", "u", "--admin-id", "a"},
		"drop-from-tank":  {"--tree-id", "t", "--user-id", "u", "--admin-id", "a", "--reason", "r"},
		"move":            {"--tree-id", "t", "--user-id", "u", "--parent-id", "p", "--admin-id", "a", "--reason", "r"},
		"reject-event":    {"--tree-id", "t", "--event-id", "e", "--admin-id", "a", "--reason", "r"},
		"load":            {"--tree-id", "t", "--tree-type", "unilevel"},
		"show-person":     {"--tree-id", "t", "--user-id", "u"},
	}
	requireNamesEveryTreeLeaf(t, slices.Collect(maps.Keys(cases)), nil)
	for command, flags := range cases {
		for i := 0; i < len(flags); i += 2 {
			omitted := flags[i]
			t.Run(command+" without "+omitted, func(t *testing.T) {
				args := append([]string{command}, flags[:i]...)
				args = append(args, flags[i+2:]...)
				w := &recordingWriter{}

				_, err := runWriteCmdAsTyped(t, context.Background(), w, args...)

				require.ErrorContains(t, err, `required flag(s) "`+omitted[2:]+`" not set`)
				assert.Equal(t, &recordingWriter{}, w, "requests the writer recorded")
			})
		}
	}
}

func TestReportWrite_PrintsEachWarning(t *testing.T) {
	var out, warn bytes.Buffer
	res := networkengine.WriteResult{Stream: "tree-t", EventID: "e", Version: 2, Warnings: []string{"first", "second"}}

	require.NoError(t, reportWrite(t.Context(), treeKind, &out, &warn, res, nil))

	assert.Contains(t, warn.String(), "warning: first\nwarning: second\n")
}

func TestReportWrite_AFailedSnapshotPutExitsZeroAndNamesTheTreeAndVersion(t *testing.T) {
	var out, warn bytes.Buffer
	res := networkengine.WriteResult{Stream: "tree-t", EventID: "e", Version: 1000,
		Warnings: []string{"storing the snapshot of tree t at version 1000 returned: disk full"}}

	err := reportWrite(t.Context(), treeKind, &out, &warn, res, nil)

	require.NoError(t, err)
	assert.Contains(t, warn.String(), "warning: storing the snapshot of tree t at version 1000 returned: disk full\n")
}

func TestReportWrite_PrintsWarningsAfterItsOutputAndBeforeTheReleaseWarning(t *testing.T) {
	var both bytes.Buffer
	res := networkengine.WriteResult{Stream: "tree-t", EventID: "e", Version: 2, Warnings: []string{"first"},
		ReleaseErr: errors.New("unlock failed")}

	require.NoError(t, reportWrite(t.Context(), treeKind, &both, &both, res, nil))

	assert.Equal(t, "appended event e at version 2 to stream tree-t; projected\nwarning: first\n"+
		"warning: releasing the tree lock reported: unlock failed\n", both.String())
}

func TestTreeRemoveCmd_PassesThePruningModeToTheWriter(t *testing.T) {
	for _, mode := range []networkengine.PruningMode{networkengine.PruningAttach, networkengine.PruningPromoteEarliest, networkengine.PruningHoldingTank} {
		t.Run(string(mode), func(t *testing.T) {
			w := &recordingWriter{}

			_, err := runWriteCmd(t, w, "remove", "--tree-id", "t", "--user-id", "u", "--pruning-mode", string(mode))

			require.NoError(t, err)
			assert.Equal(t, mode, w.remove.PruningMode)
		})
	}
}

func TestTreeRemoveCmd_PassesNoPruningModeWhenTheFlagIsOmitted(t *testing.T) {
	w := &recordingWriter{}

	_, err := runWriteCmd(t, w, "remove", "--tree-id", "t", "--user-id", "u")

	require.NoError(t, err)
	assert.Equal(t, networkengine.PruningMode(""), w.remove.PruningMode)
}

func TestTreeRemoveCmd_HelpNamesThePruningMode(t *testing.T) {
	cmd := newTreeRemoveCmd(nil, nil, nil)

	assert.NotContains(t, cmd.Short, "Append a leaf's removal")
	assert.NotContains(t, cmd.Long, "A matrix tree needs --pruning-mode")
	assert.Contains(t, cmd.Long, "--pruning-mode is optional. With none, or with attach, the removed member's children move to its placement parent.")
	assert.Contains(t, cmd.Long, "An attach removal from a binary or matrix tree is refused when more than one child would need the freed slot.")
	assert.NotContains(t, cmd.Long, "MLM-1255")
	assert.Contains(t, cmd.Long, "To make room, move children elsewhere with `mlmforge tree move` first.")
	assert.Contains(t, cmd.Long, "A matrix tree also takes promote_earliest or holding_tank.")
	flag := cmd.Flags().Lookup("pruning-mode")
	require.NotNil(t, flag)
	assert.Equal(t, "Removal mode: attach, the default, or for a matrix tree promote_earliest or holding_tank", flag.Usage)
}

func TestTreeDropFromTankCmd_PassesItsFlagsToTheWriter(t *testing.T) {
	w := &recordingWriter{}

	_, err := runWriteCmd(t, w, "drop-from-tank", "--tree-id", "t", "--user-id", "u")

	require.NoError(t, err)
	assert.Equal(t, networkengine.TankDropRequest{TreeID: "t", UserID: "u",
		Actor: w.dropFromTank.Actor, Reason: testReason}, w.dropFromTank)
}

func TestTreeDropFromTankCmd_HelpNamesTheMatrixRuleAndThePathBack(t *testing.T) {
	cmd := newTreeDropFromTankCmd(nil, nil, nil)

	assert.Equal(t, "Append a drop of a user from the holding tank and try to project it", cmd.Short)
	assert.Contains(t, cmd.Long, "A user with no active tank entry is refused with USER_NOT_IN_HOLDING_TANK.")
	assert.Contains(t, cmd.Long, "The tree must be a matrix.")
	assert.Contains(t, cmd.Long, "A dropped user can enroll again with tree place.")
}

func TestTreeMoveCmd_PassesItsFlagsToTheWriter(t *testing.T) {
	w, one := &recordingWriter{}, 1

	_, err := runWriteCmd(t, w, "move", "--tree-id", "t", "--user-id", "u", "--parent-id", "p", "--position", "1")

	require.NoError(t, err)
	assert.Equal(t, networkengine.MoveRequest{
		TreeID: "t", UserID: "u", ParentID: "p", Position: &one, Actor: w.move.Actor, Reason: testReason,
	}, w.move)
}

func TestTreeMoveCmd_PassesSlotZeroWhenTheFlagNamesIt(t *testing.T) {
	w := &recordingWriter{}

	_, err := runWriteCmd(t, w, "move", "--tree-id", "t", "--user-id", "u", "--parent-id", "p", "--position", "0")

	require.NoError(t, err)
	require.NotNil(t, w.move.Position)
	assert.Equal(t, 0, *w.move.Position)
}

func TestTreeMoveCmd_PassesNoPositionWhenTheFlagIsOmitted(t *testing.T) {
	w := &recordingWriter{}

	_, err := runWriteCmd(t, w, "move", "--tree-id", "t", "--user-id", "u", "--parent-id", "p")

	require.NoError(t, err)
	assert.Nil(t, w.move.Position)
}

func TestTreeMoveCmd_RequiresTheTreeUserAndParent(t *testing.T) {
	for _, missing := range []string{"tree-id", "user-id", "parent-id"} {
		t.Run(missing, func(t *testing.T) {
			args := []string{"move"}
			for _, name := range []string{"tree-id", "user-id", "parent-id"} {
				if name != missing {
					args = append(args, "--"+name, "x")
				}
			}

			_, err := runWriteCmd(t, &recordingWriter{}, args...)

			require.ErrorContains(t, err, `required flag(s) "`+missing+`" not set`)
		})
	}
}

func TestTreeMoveCmd_HelpStatesThePositionRulePerTreeType(t *testing.T) {
	cmd := newTreeMoveCmd(nil, nil, nil)

	assert.Contains(t, cmd.Long, "A unilevel tree takes no --position. The member goes after the new parent's existing children.")
	assert.Contains(t, cmd.Long, "Binary and matrix trees need --position. Slots count from 0. A matrix move takes the named slot and no spillover.")
	assert.Contains(t, cmd.Long, "The member's sponsor does not change.")
	assert.Contains(t, cmd.Long, "A move that changes neither the parent nor the slot is refused. Unilevel has no slot, so only the parent counts.")
	assert.Contains(t, cmd.Long, "Exits 1 when no append was confirmed.")
}
