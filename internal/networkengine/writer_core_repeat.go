package networkengine

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/platform"
)

// requestEventNamespace must never change. With another value, every request
// saved before the change looks new.
var requestEventNamespace = uuid.MustParse("6d1f3c52-8a0e-4b7d-9c35-2e7a41f0b986")

// repeatCheck tells a request that was saved before from a new one.
type repeatCheck struct {
	requestID string
	eventID   string // the ID of the event the request saves
	// differs returns how the request that saved event differs from this one, or
	// "" when they are the same.
	differs func(event platform.Event) (string, error)
}

// newRepeatCheck returns the check for a request ID. It refuses a version 5
// UUID.
func newRepeatCheck(requestID string, differs func(platform.Event) (string, error)) (*repeatCheck, error) {
	id, err := nonNilRequestID("request_id", requestID)
	if err != nil {
		return nil, err
	}
	// A version 5 UUID could be the ID of an event a request saved.
	if id.Version() == 5 {
		return nil, refusedAs(RefusalInvalidRequest,
			fmt.Errorf("request_id %s is a version 5 UUID, which looks like an event ID; nothing was appended", id))
	}
	return &repeatCheck{requestID: id.String(), eventID: requestEventID(id), differs: differs}, nil
}

// requestEventID returns the ID of the event a request saves. The rule must
// never change, or every request saved before the change looks new.
func requestEventID(requestID uuid.UUID) string {
	return uuid.NewSHA1(requestEventNamespace, []byte(requestID.String())).String()
}

// found says which event the request ID saved.
func (r *repeatCheck) found(saved platform.Event) string {
	return fmt.Sprintf("request ID %s saved event %s at version %d of stream %s", r.requestID, saved.ID, saved.Version, saved.Stream)
}

// requireSame refuses a saved event that another request saved.
func (r *repeatCheck) requireSame(saved platform.Event) error {
	difference, err := r.differs(saved)
	if err != nil {
		return fmt.Errorf("%s, and comparing the two requests returned: %w", r.found(saved), err)
	}
	if difference != "" {
		return refusedAs(RefusalRequestIDReused, fmt.Errorf("%s, and %s; nothing was appended", r.found(saved), difference))
	}
	return nil
}

// savedBefore returns the event an earlier try of the request saved, or nil when
// no event has its ID. It refuses an ID that another request used, and a request
// whose event was rejected.
func (c *writerCore[S, R]) savedBefore(ctx context.Context, stream string, repeat *repeatCheck) (*platform.Event, error) {
	saved, err := c.events.ReadEvent(ctx, repeat.eventID)
	if err != nil {
		return nil, fmt.Errorf("read event %s, which request %s would have saved: %w",
			repeat.eventID, repeat.requestID, err)
	}
	if saved == nil {
		return nil, nil
	}
	seen := repeat.found(*saved)
	if saved.Stream != stream {
		return nil, refusedAs(RefusalRequestIDReused, fmt.Errorf("%s, and this request is for stream %s; nothing was appended", seen, stream))
	}
	if err := repeat.requireSame(*saved); err != nil {
		return nil, err
	}
	rejection, err := c.rejectionOf(ctx, *saved)
	if err != nil {
		return nil, &SavedEventError{Err: fmt.Errorf("%s, and %w; whether that event was rejected is unknown", seen, err)}
	}
	if rejection == nil {
		return saved, nil
	}
	return nil, &SavedEventError{Err: refusedAs(RefusalRequestRejected, fmt.Errorf(
		"%s, and event %s rejected it; nothing was appended. Send the request with a new request ID to try again", seen, rejection.ID))}
}

// rejectionOf returns the event that rejects saved, or nil when the event after
// saved is not a rejection.
func (c *writerCore[S, R]) rejectionOf(ctx context.Context, saved platform.Event) (*platform.Event, error) {
	next, err := c.events.ReadStream(ctx, saved.Stream, saved.Version+1, 1)
	if err != nil {
		return nil, fmt.Errorf("reading the event after it returned: %w", err)
	}
	if len(next) == 0 || next[0].Type != c.kind.facts().rejection {
		return nil, nil
	}
	if err := c.checkRejectionTarget(ctx, saved.Stream, next[0]); err != nil {
		return nil, fmt.Errorf("checking the rejection after it returned: %w", err)
	}
	return &next[0], nil
}

// reportSaved fills result with the event a request saved. When repeat is set,
// it refuses an event that was rejected, and leaves result as it was.
func (c *writerCore[S, R]) reportSaved(ctx context.Context, repeat *repeatCheck, saved platform.Event,
	projectionErr error, observed *ProjectionObservation, result *WriteResult) error {
	if repeat != nil {
		if err := c.requireNotRejected(ctx, repeat, saved, projectionErr); err != nil {
			return err
		}
	}
	result.EventID, result.Version = saved.ID, saved.Version
	result.ProjectionErr, result.Observed = projectionErr, observed
	return nil
}

// SavedEventError reports that a request's event was saved, and that the event
// was rejected or may have been.
type SavedEventError struct{ Err error }

func (e *SavedEventError) Error() string { return e.Err.Error() }
func (e *SavedEventError) Unwrap() error { return e.Err }

// requireNotRejected refuses a request whose saved event was rejected.
func (c *writerCore[S, R]) requireNotRejected(ctx context.Context, repeat *repeatCheck, saved platform.Event, projectionErr error) error {
	readCtx, cancel := detachedRead(ctx)
	defer cancel()
	rejection, err := c.rejectionOf(readCtx, saved)
	switch {
	case err != nil:
		err = fmt.Errorf("%s, and %w; whether that event was rejected is unknown", repeat.found(saved), err)
	case rejection != nil:
		err = refusedAs(RefusalRequestRejected, fmt.Errorf(
			"%s, and event %s rejected it. Send the request with a new request ID to try again", repeat.found(saved), rejection.ID))
	default:
		return nil
	}
	if projectionErr != nil {
		err = fmt.Errorf("%w; the error before that check was: %w", err, projectionErr)
	}
	return &SavedEventError{Err: err}
}

// finishRepeat fills result for a request that saved an event before, and brings
// the store level with that event when it is behind. It refuses an event that
// was rejected.
func (c *writerCore[S, R]) finishRepeat(ctx context.Context, op structureWrite[S], saved platform.Event, result *WriteResult) error {
	var projectionErr error
	var observed *ProjectionObservation
	id := op.id.String()
	if version, found, err := c.versions.ProjectedVersion(ctx, id); err != nil || !found || version < saved.Version {
		prep, err := c.prepare(ctx, id, op.shape)
		result.Warnings = prep.warnings
		if err == nil && prep.last != nil {
			result.CaughtUp, err = c.catchUp(ctx, id, saved.Stream, op.shape, *prep.last, prep.loaded, prep.found)
		}
		if err != nil {
			projectionErr = fmt.Errorf("bring the store level with event %s at version %d of stream %s: %w",
				saved.ID, saved.Version, saved.Stream, err)
			observed = c.observe(ctx, id)
		}
	}
	// Must stay last. A rejection saved during the reads above can raise the
	// projected version, and the event would then look applied.
	if err := c.reportSaved(ctx, op.repeat, saved, projectionErr, observed, result); err != nil {
		return err
	}
	result.AlreadySaved = true
	return nil
}

// versionTakenError reports an append with a lost reply, when a read of its
// version found another event.
type versionTakenError struct{ err error }

func (e *versionTakenError) Error() string { return e.err.Error() }
func (e *versionTakenError) Unwrap() error { return e.err }

// lostRace reports whether an append's error shows that its version or its event
// ID was already taken.
func lostRace(err error) bool {
	var conflict *platform.ConcurrencyError
	var duplicate *platform.DuplicateEventIDError
	var taken *versionTakenError
	return errors.As(err, &conflict) || errors.As(err, &duplicate) || errors.As(err, &taken)
}

// answerLostRace answers a write whose append returned appendErr. It fills
// result when another try of the request saved an event that was not rejected.
func (c *writerCore[S, R]) answerLostRace(ctx context.Context, op structureWrite[S], appendErr error, result *WriteResult) error {
	// Only read here. This write may have lost its lock.
	// Read the version first. A rejection saved later can raise it, and the event
	// would then look applied.
	seen := c.observe(ctx, op.id.String())
	readCtx, cancel := detachedRead(ctx)
	defer cancel()
	saved, err := c.savedBefore(readCtx, result.Stream, op.repeat)
	if isRefusal(err) {
		return err
	}
	if err != nil {
		return fmt.Errorf("%w; then: %w; whether another try of the request was saved and not rejected is unknown", appendErr, err)
	}
	if saved == nil {
		return appendErr
	}
	result.AlreadySaved, result.EventID, result.Version = true, saved.ID, saved.Version
	if seen.Err != nil || !seen.Found || seen.Version < saved.Version {
		result.ProjectionErr = fmt.Errorf("event %s at version %d of stream %s was not seen in the store: %w; this write's append returned: %w",
			saved.ID, saved.Version, saved.Stream, seen.describe(), appendErr)
		result.Observed = seen
	}
	return nil
}

// describe says what the read returned.
func (o *ProjectionObservation) describe() error {
	switch {
	case o.Err != nil:
		return fmt.Errorf("reading the projected version returned: %w", o.Err)
	case !o.Found:
		return errors.New("it held no version")
	default:
		return fmt.Errorf("it was at version %d", o.Version)
	}
}

// requestField is one part of a request, as it was saved and as it is asked now.
type requestField struct{ name, saved, asked string }

// firstDifference names the first field that is not the same in both requests,
// or returns "" when all are.
func firstDifference(fields ...requestField) string {
	for _, f := range fields {
		if f.saved != f.asked {
			return fmt.Sprintf("that request has %s %q and this one has %q", f.name, f.saved, f.asked)
		}
	}
	return ""
}

// optionalNumber returns n as text, or "" when it is absent.
func optionalNumber(n *uint32) string {
	if n == nil {
		return ""
	}
	return strconv.FormatUint(uint64(*n), 10)
}
