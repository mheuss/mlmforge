package main

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/mlmforge/mlmforge/internal/networkengine"
)

// reportWrite prints a write's outcome and returns the error to report.
func reportWrite(ctx context.Context, kind structureKind, out, warn io.Writer, res networkengine.WriteResult, err error) error {
	printRedelivered(out, res.CaughtUp, "")
	var notCurrent error
	if err == nil {
		_, _ = fmt.Fprintln(out, writeLine(res))
		printPlacement(out, res)
		if res.ProjectionErr != nil {
			notCurrent = warnProjection(kind, warn, res)
		}
	}
	printWarnings(warn, res.Warnings)
	printReleaseWarning(kind, warn, res.ReleaseErr)
	if err == nil {
		return notCurrent
	}
	var unrecorded *networkengine.RefusalNotRecordedError
	if errors.As(err, &unrecorded) {
		return &exitCodeError{code: exitRefusalNotRecorded, err: err}
	}
	if res.Refusal != nil {
		_, _ = fmt.Fprintf(out, "recorded the refusal as event %s in stream %s\n", res.Refusal.EventID, res.Refusal.Stream)
		return err
	}
	var unknown *networkengine.AppendOutcomeUnknownError
	var saved *networkengine.SavedEventError
	if errors.As(err, &unknown) || errors.As(err, &saved) || ctx.Err() == nil {
		return err
	}
	return fmt.Errorf("the command's context ended (%v) and no append was confirmed: %w", context.Cause(ctx), err)
}

// writeLine says what a write that returned no error did.
func writeLine(res networkengine.WriteResult) string {
	switch {
	case res.Unchanged:
		return fmt.Sprintf("nothing had to change; no event was appended to stream %s", res.Stream)
	case res.AlreadySaved:
		return fmt.Sprintf("this request was already saved, as event %s at version %d of stream %s; nothing was appended",
			res.EventID, res.Version, res.Stream)
	}
	projected := "projected"
	if res.ProjectionErr != nil {
		projected = "projection returned an error"
	}
	return fmt.Sprintf("appended event %s at version %d to stream %s; %s", res.EventID, res.Version, res.Stream, projected)
}

// printPlacement prints the place an appended event records, when it records one.
func printPlacement(out io.Writer, res networkengine.WriteResult) {
	if res.Placed == nil {
		return
	}
	if res.ProjectionErr != nil {
		_, _ = fmt.Fprintln(out, "the event records this place:")
	}
	_, _ = fmt.Fprintf(out, "parent: %s\n", res.Placed.ParentID)
	if res.Placed.Slot != nil {
		_, _ = fmt.Fprintf(out, "slot: %d\n", *res.Placed.Slot)
	}
}

// warnProjection prints what a write observed after its projection returned an
// error, and returns the error to report.
func warnProjection(kind structureKind, warn io.Writer, res networkengine.WriteResult) error {
	did, failed := "was appended", "its projection returned an error"
	if res.AlreadySaved {
		did, failed = "was already saved", "checking that the store holds it returned an error"
	}
	head := fmt.Sprintf("warning: event %s at version %d %s and %s: %s.", res.EventID, res.Version, did, failed, res.ProjectionErr)
	notCurrent := &exitCodeError{code: exitNotCurrent, err: fmt.Errorf(
		"event %s at version %d %s and the store was not observed current", res.EventID, res.Version, did)}
	obs := res.Observed
	switch {
	case obs == nil:
		_, _ = fmt.Fprintf(warn, "%s The %s's projected version was not read.\n", head, kind)
		return notCurrent
	case obs.Err != nil:
		_, _ = fmt.Fprintf(warn, "%s The %s's projected version could not be read: %s.\n", head, kind, obs.Err)
		return notCurrent
	}
	seen := fmt.Sprintf("The %s's projected version is %d.", kind, obs.Version)
	if !obs.Found {
		seen = fmt.Sprintf("The %s has no projection row.", kind)
	}
	if obs.Found && obs.Version >= res.Version {
		_, _ = fmt.Fprintf(warn, "%s %s\n", head, seen)
		var mismatch *networkengine.RemovalMismatchError
		if errors.As(res.ProjectionErr, &mismatch) {
			return &exitCodeError{code: exitNotCurrent, err: fmt.Errorf(
				"event %s at version %d was appended and its removal's tombstone matched %d of the %d users the event removes",
				res.EventID, res.Version, mismatch.Matched, len(mismatch.Users))}
		}
		return nil
	}
	// Events after one that was already saved may also be missing from the store.
	if obs.Version == res.Version-1 && !res.AlreadySaved {
		seen += fmt.Sprintf(" The next write or %[1]s load of this %[1]s redelivers it.", kind)
	}
	_, _ = fmt.Fprintf(warn, "%s %s\n", head, seen)
	return notCurrent
}

// printRedelivered prints the redelivered-event line, when there was one.
func printRedelivered(out io.Writer, ev *networkengine.CaughtUpEvent, suffix string) {
	if ev == nil {
		return
	}
	_, _ = fmt.Fprintf(out, "redelivered event %s at version %d%s\n", ev.EventID, ev.Version, suffix)
}

// printReleaseWarning prints a failed lock release, when there was one.
func printReleaseWarning(kind structureKind, warn io.Writer, err error) {
	if err == nil {
		return
	}
	_, _ = fmt.Fprintf(warn, "warning: releasing the %s lock reported: %s\n", kind, err)
}

// printWarnings writes each warning a result carries.
func printWarnings(warn io.Writer, warnings []string) {
	for _, w := range warnings {
		_, _ = fmt.Fprintf(warn, "warning: %s\n", w)
	}
}

// reportLoad prints one load attempt. loaded is the line for a load that worked.
func reportLoad(kind structureKind, out, warn io.Writer, res networkengine.LoadResult, err error, loaded string) {
	printRedelivered(out, res.CaughtUp, stillBehind(kind, res))
	if err == nil {
		_, _ = fmt.Fprintln(out, loaded)
	}
	printWarnings(warn, res.Warnings)
	printReleaseWarning(kind, warn, res.ReleaseErr)
}

// stillBehind names a projected version a redelivery did not advance.
func stillBehind(kind structureKind, res networkengine.LoadResult) string {
	after := res.ProjectedAfter
	switch {
	case res.CaughtUp == nil || after == nil:
		return ""
	case !after.Found:
		return fmt.Sprintf("; the %s has no projection row", kind)
	case after.Version < res.CaughtUp.Version:
		return fmt.Sprintf("; the projected version is still %d", after.Version)
	}
	return ""
}

// loadFailure carries the operator message while keeping the cause
// reachable through errors.Is and errors.As.
type loadFailure struct {
	msg string
	err error
}

func newLoadFailure(kind structureKind, err error) *loadFailure {
	return &loadFailure{msg: loadFailureMessage(kind, err), err: err}
}

func (e *loadFailure) Error() string { return e.msg }
func (e *loadFailure) Unwrap() error { return e.err }

// loadFailureMessage describes a failed load for the operator.
func loadFailureMessage(kind structureKind, err error) string {
	// Checked first, so the load error is not printed alone.
	var pending *networkengine.RejectionPendingError
	if errors.As(err, &pending) {
		return fmt.Sprintf("load stopped: %s%s", pending, interrupted(err))
	}
	// Checked before the replay error. A chain holding both must not be
	// reported as the build failure alone.
	var refused *networkengine.RefusedAfterFailedBuildError
	if errors.As(err, &refused) {
		return fmt.Sprintf("load failed: %s%s", err, interrupted(err))
	}
	var replay *networkengine.TreeReplayError
	if errors.As(err, &replay) {
		return fmt.Sprintf("load stopped at the %s stage while building the %s from its stream: %s%s%s",
			replay.Stage, kind, replay, rebuildAdvice(err), interrupted(err))
	}
	var rejected *networkengine.TreeLoadRejectedError
	if errors.As(err, &rejected) {
		return fmt.Sprintf("load refused before any engine call (%s); the engine is unchanged: %s%s",
			rejected.Kind, rejected, interrupted(err))
	}
	var failed *networkengine.CatchUpFailedError
	if errors.As(err, &failed) {
		return fmt.Sprintf("load stopped at redelivery: %s%s", failed, interrupted(err))
	}
	return fmt.Sprintf("load failed: %s", err)
}

// rebuildAdvice returns the advice err carries, led by a period, or an empty string.
func rebuildAdvice(err error) string {
	var advised *networkengine.RebuildAdvisedError
	if !errors.As(err, &advised) {
		return ""
	}
	return ". " + advised.Advice
}

// interrupted names a cancellation that errors.As would otherwise drop.
func interrupted(err error) string {
	// errors.As pulls one member out of a join, so a cancellation joined
	// beside a typed error is invisible to the branches above.
	switch {
	case errors.Is(err, context.Canceled):
		return " (the run was cancelled)"
	case errors.Is(err, context.DeadlineExceeded):
		return " (the run exceeded its deadline)"
	default:
		return ""
	}
}

// reportReject prints a Reject's outcome and returns the error to report.
func reportReject(ctx context.Context, kind structureKind, out, warn io.Writer, res networkengine.RejectResult, err error) error {
	if err != nil {
		if res.RetryErr != nil && !errors.Is(err, res.RetryErr) {
			_, _ = fmt.Fprintf(warn, "retrying event %s at version %d returned: %s\n", res.RejectedEventID, res.RejectedVersion, res.RetryErr)
		}
		printWarnings(warn, res.Warnings)
		printReleaseWarning(kind, warn, res.ReleaseErr)
		var unknown *networkengine.AppendOutcomeUnknownError
		if errors.As(err, &unknown) || ctx.Err() == nil {
			return err
		}
		return fmt.Errorf("the command's context ended (%v) and no append was confirmed: %w", context.Cause(ctx), err)
	}
	if res.RetryErr != nil {
		_, _ = fmt.Fprintf(warn, "retrying event %s at version %d returned: %s\n", res.RejectedEventID, res.RejectedVersion, res.RetryErr)
	}
	projected := "projected"
	if res.ProjectionErr != nil {
		projected = "projection returned an error"
	}
	switch res.Outcome {
	case networkengine.RejectOutcomeRejected:
		_, _ = fmt.Fprintf(out, "appended rejection %s at version %d to stream %s for event %s; %s\n",
			res.EventID, res.Version, res.Stream, res.RejectedEventID, projected)
	case networkengine.RejectOutcomeResumed:
		_, _ = fmt.Fprintf(out, "rejection %s at version %d for event %s was pending; %s; nothing was appended\n",
			res.EventID, res.Version, res.RejectedEventID, projected)
	case networkengine.RejectOutcomeAlreadyApplied:
		_, _ = fmt.Fprintf(out, "rejection %s at version %d for event %s is already projected; nothing was appended\n",
			res.EventID, res.Version, res.RejectedEventID)
	default:
		printWarnings(warn, res.Warnings)
		printReleaseWarning(kind, warn, res.ReleaseErr)
		return fmt.Errorf("reject returned no error and outcome %q, which this command does not report", res.Outcome)
	}
	var notCurrent error
	if res.ProjectionErr != nil {
		notCurrent = warnRejectionProjection(kind, warn, res)
	}
	printWarnings(warn, res.Warnings)
	printReleaseWarning(kind, warn, res.ReleaseErr)
	return notCurrent
}

// warnRejectionProjection prints what was observed after a rejection's
// projection returned an error. It returns an exit-3 error unless the store was
// observed current.
func warnRejectionProjection(kind structureKind, warn io.Writer, res networkengine.RejectResult) error {
	head := fmt.Sprintf("warning: rejection %s at version %d is in the stream and its projection returned an error: %s.",
		res.EventID, res.Version, res.ProjectionErr)
	notCurrent := &exitCodeError{code: exitNotCurrent, err: fmt.Errorf(
		"rejection %s at version %d is in the stream and the store was not observed current; run %s reject-event again to project it",
		res.EventID, res.Version, kind)}
	obs := res.Observed
	switch {
	case obs == nil:
		_, _ = fmt.Fprintf(warn, "%s The %s's projected version was not read.\n", head, kind)
		return notCurrent
	case obs.Err != nil:
		_, _ = fmt.Fprintf(warn, "%s The %s's projected version could not be read: %s.\n", head, kind, obs.Err)
		return notCurrent
	}
	seen := fmt.Sprintf("The %s's projected version is %d.", kind, obs.Version)
	if !obs.Found {
		seen = fmt.Sprintf("The %s has no projection row.", kind)
	}
	_, _ = fmt.Fprintf(warn, "%s %s\n", head, seen)
	if obs.Found && obs.Version >= res.Version {
		return nil
	}
	return notCurrent
}
