package networkengine

import (
	"context"
	"errors"
	"fmt"

	"github.com/mlmforge/mlmforge/internal/platform"
)

// recordRefusal stores the refusal err carries when its code is one that is
// stored. It returns where the refusal is, and the error to report.
func (c *writerCore[S, R]) recordRefusal(ctx context.Context, id string, record refusalSource, err error) (*RecordedRefusal, error) {
	facts := c.kind.facts()
	var refusal *PolicyRefusal
	if record == nil || !errors.As(err, &refusal) || !facts.stored[refusal.Code] {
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
			if sameUUID(ev.ID, event.ID) {
				return recorded, err
			}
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
