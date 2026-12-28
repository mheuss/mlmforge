package networkengine

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/platform"
)

// recordRefusal stores the refusal err carries when it is one that is stored.
// It returns where the refusal is, and the error to report.
func (c *writerCore[S, R]) recordRefusal(ctx context.Context, id string, record refusalSource, err error) (*RecordedRefusal, error) {
	if record == nil {
		return nil, err
	}
	facts := c.kind.facts()
	refusal, ok := facts.refusalToStore(err)
	if !ok {
		return nil, err
	}
	stream := facts.refusalStream(id)
	// The refusal is already decided, so its record must not end with the
	// caller's context.
	saveCtx, cancel := detachedWrite(ctx)
	defer cancel()
	event, eventErr := record.refusalEvent(saveCtx, id, refusal)
	if eventErr != nil {
		return nil, &RefusalNotRecordedError{Stream: stream, Refusal: err, SaveErr: eventErr}
	}
	recorded := &RecordedRefusal{Stream: stream, EventID: event.ID}
	appendErr := c.events.Append(saveCtx, stream, -1, []platform.NewEvent{event})
	if appendErr == nil {
		return recorded, err
	}
	readCtx, cancelRead := detachedRead(ctx)
	defer cancelRead()
	stored, readErr := c.events.ReadStream(readCtx, stream, 1, 0)
	if readErr == nil {
		for _, ev := range stored {
			if !sameUUID(ev.ID, event.ID) {
				continue
			}
			if other := record.checkStored(ev); other != nil {
				return nil, &RefusalNotRecordedError{Stream: stream, EventID: event.ID, Refusal: err, SaveErr: appendErr, Stored: other}
			}
			return recorded, err
		}
	}
	return nil, &RefusalNotRecordedError{Stream: stream, EventID: event.ID, Refusal: err, SaveErr: appendErr, ReadErr: readErr}
}

// pendingRejection returns the refusal for a stream-ending rejection that
// projecting it can still bring the store level with, and nil otherwise.
func (c *writerCore[S, R]) pendingRejection(id string, last *platform.Event, projected int64, found bool, loadErr error) error {
	facts := c.kind.facts()
	if last == nil || last.Type != facts.rejection || last.Version <= projected || last.Version-2 > projected {
		return nil
	}
	p, err := c.kind.rejected(*last)
	if err != nil {
		seen := fmt.Sprintf("above projected version %d", projected)
		if !found {
			seen = fmt.Sprintf("and %s %s has no projection row", facts.noun, id)
		}
		refusal := fmt.Errorf("stream %s ends with rejection %s at version %d, %s; nothing was appended: %w",
			facts.noun.stream(id), last.ID, last.Version, seen, err)
		if loadErr == nil {
			return refusal
		}
		return &RefusedAfterFailedBuildError{Refusal: refusal, Build: loadErr}
	}
	return &RejectionPendingError{
		TreeID: id, RejectionID: last.ID, Version: last.Version,
		RejectedEventID: p.id, Projected: projected, Found: found, LoadErr: loadErr, noun: facts.noun,
	}
}

// checkRejectionTarget refuses a rejection that does not name the event
// directly before it in its stream.
func (c *writerCore[S, R]) checkRejectionTarget(ctx context.Context, stream string, rejection platform.Event) error {
	p, err := c.kind.rejected(rejection)
	if err != nil {
		return err
	}
	if rejection.Version < 2 {
		return fmt.Errorf("rejection %s is at version %d of stream %s, below 2", rejection.ID, rejection.Version, stream)
	}
	before := rejection.Version - 1
	prev, err := c.events.ReadStream(ctx, stream, before, 1)
	if err != nil {
		return fmt.Errorf("read version %d of stream %s, before rejection %s: %w", before, stream, rejection.ID, err)
	}
	if len(prev) == 0 {
		return fmt.Errorf("a read of version %d of stream %s, before rejection %s, returned no event",
			before, stream, rejection.ID)
	}
	if prev[0].Version != before {
		return fmt.Errorf("a read of version %d of stream %s, before rejection %s, returned event %s at version %d",
			before, stream, rejection.ID, prev[0].ID, prev[0].Version)
	}
	if p.version != before {
		return fmt.Errorf("rejection %s at version %d of stream %s names rejected version %d, not %d",
			rejection.ID, rejection.Version, stream, p.version, before)
	}
	if !sameUUID(prev[0].ID, p.id) || prev[0].Type != p.eventType {
		return fmt.Errorf("rejection %s at version %d of stream %s names event %s (%s), and version %d holds event %s (%s)",
			rejection.ID, rejection.Version, stream, p.id, p.eventType, before, prev[0].ID, prev[0].Type)
	}
	return nil
}

// rejectionEvidence reports whether a failed retry of last shows that last
// cannot apply.
func (c *writerCore[S, R]) rejectionEvidence(ctx context.Context, id string, shape S, last platform.Event, retryErr error) (bool, error) {
	if errors.Is(retryErr, context.Canceled) || errors.Is(retryErr, context.DeadlineExceeded) {
		return false, nil
	}
	// A stream refusal outranks the failed build it carries, so that build
	// failure is not evidence.
	var refused *RefusedAfterFailedBuildError
	if errors.As(retryErr, &refused) {
		return false, nil
	}
	var replay *TreeReplayError
	if errors.As(retryErr, &replay) && replay.Stage == TreeReplayStageDrop {
		return false, nil
	}
	return c.kind.cannotApply(ctx, id, shape, last, retryErr)
}

// structureReject is one rejection, ready for its locked part.
type structureReject[S any] struct {
	id      uuid.UUID
	eventID uuid.UUID
	shape   S
	// build returns the rejection of last.
	build func(last platform.Event) (platform.NewEvent, error)
}

// reject appends a rejection of the stream's last event, or projects one
// already there, under the structure's lock.
func (c *writerCore[S, R]) reject(ctx context.Context, op structureReject[S]) (result RejectResult, err error) {
	facts := c.kind.facts()
	id, eventID, noun := op.id.String(), op.eventID.String(), facts.noun
	stream := noun.stream(id)
	result.Stream = stream

	unlock, err := c.lock(ctx, op.id)
	if err != nil {
		return result, err
	}
	defer func() {
		result.ReleaseErr = unlock()
	}()
	defer func() {
		err = c.dropUnusable(ctx, id, err)
		result.ProjectionErr = c.dropUnusable(ctx, id, result.ProjectionErr)
	}()

	projected, projectedFound, err := c.versions.ProjectedVersion(ctx, id)
	if err != nil {
		return result, fmt.Errorf("read the projected version of %s %s; nothing was appended: %w", noun, id, err)
	}
	last, err := c.events.ReadLastEvent(ctx, stream)
	if err != nil {
		return result, fmt.Errorf("read the last event of stream %s; nothing was appended: %w", stream, err)
	}
	if last == nil {
		return result, fmt.Errorf("reject event %s in %s %s: a read of the last event of stream %s returned none", eventID, noun, id, stream)
	}
	if last.Type == facts.rejection {
		return c.resumeRejection(ctx, result, id, eventID, op.shape, *last, projected, projectedFound)
	}
	if !sameUUID(last.ID, eventID) {
		return result, fmt.Errorf("stream %s ends with event %s at version %d, not event %s; nothing was appended",
			stream, last.ID, last.Version, eventID)
	}
	if !facts.rejectable[last.Type] {
		return result, fmt.Errorf("stream %s ends with event %s at version %d of type %q, which reject-event does not reject; nothing was appended",
			stream, last.ID, last.Version, last.Type)
	}
	result.RejectedEventID, result.RejectedVersion = last.ID, last.Version

	warnings, retryErr := c.retry(ctx, id, stream, op.shape, *last)
	result.Warnings = warnings
	if retryErr == nil {
		return result, fmt.Errorf("retrying event %s at version %d in stream %s returned no error; nothing was appended",
			last.ID, last.Version, stream)
	}
	result.RetryErr = retryErr
	evidence, err := c.rejectionEvidence(ctx, id, op.shape, *last, retryErr)
	if err != nil {
		return result, fmt.Errorf("%w; nothing was appended", err)
	}
	if !evidence {
		return result, fmt.Errorf("retrying event %s at version %d in stream %s returned an error that is not one reject-event accepts as evidence; nothing was appended: %w",
			last.ID, last.Version, stream, retryErr)
	}

	event, err := op.build(*last)
	if err != nil {
		return result, err
	}
	version, err := c.append(ctx, stream, last.Version, event, nil)
	if err != nil {
		return result, err
	}
	result.Outcome, result.EventID, result.Version = RejectOutcomeRejected, event.ID, version
	result.ProjectionErr = c.project(ctx, stream, op.shape, event.ID, version)
	if result.ProjectionErr != nil {
		result.Observed = c.observe(ctx, id)
	}
	return result, nil
}

// retry loads the structure and redelivers expected, the stream's last event.
func (c *writerCore[S, R]) retry(ctx context.Context, id, stream string, shape S, expected platform.Event) ([]string, error) {
	prep, err := c.prepare(ctx, id, shape)
	if err != nil {
		return prep.warnings, err
	}
	last := prep.last
	if last == nil {
		return prep.warnings, fmt.Errorf("a read of stream %s for the retry returned no last event, where event %s was expected", stream, expected.ID)
	}
	if !sameUUID(last.ID, expected.ID) {
		return prep.warnings, fmt.Errorf("a read of stream %s for the retry returned last event %s, where event %s was expected", stream, last.ID, expected.ID)
	}
	_, err = c.catchUp(ctx, id, stream, shape, *last, prep.loaded, prep.found)
	return prep.warnings, err
}

// resumeRejection handles a stream that already ends with a rejection.
func (c *writerCore[S, R]) resumeRejection(ctx context.Context, result RejectResult, id, eventID string,
	shape S, last platform.Event, projected int64, projectedFound bool) (RejectResult, error) {
	noun := c.kind.facts().noun
	if !projectedFound {
		projected = 0
	}
	stream := result.Stream
	p, err := c.kind.rejected(last)
	if err != nil {
		return result, fmt.Errorf("%w; nothing was appended", err)
	}
	if !sameUUID(p.id, eventID) {
		return result, fmt.Errorf("stream %s ends with rejection %s of event %s, not event %s; nothing was appended",
			stream, last.ID, p.id, eventID)
	}
	result.RejectedEventID, result.RejectedVersion = p.id, p.version
	result.EventID, result.Version = last.ID, last.Version
	switch projected {
	case last.Version:
		result.Outcome = RejectOutcomeAlreadyApplied
		return result, nil
	case last.Version - 1, last.Version - 2:
		if err := c.checkRejectionTarget(ctx, stream, last); err != nil {
			return result, fmt.Errorf("%w; nothing was appended or projected", err)
		}
		result.Outcome = RejectOutcomeResumed
		result.ProjectionErr = c.project(ctx, stream, shape, last.ID, last.Version)
		if result.ProjectionErr != nil {
			result.Observed = c.observe(ctx, id)
		}
		return result, nil
	}
	if !projectedFound {
		return result, c.adviseRebuild(id, &ProjectionMissingError{TreeID: id, LastVersion: last.Version, noun: noun})
	}
	return result, c.adviseRebuild(id, &StreamMovedError{TreeID: id, LoadedVersion: projected, LastVersion: last.Version, NoLoad: true, noun: noun})
}
