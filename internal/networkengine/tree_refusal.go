package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/mlmforge/mlmforge/internal/platform"
)

// EventTypePlacementRefused is the type of the event that records a refusal.
const EventTypePlacementRefused = "placement.refused"

// Operations a PlacementRefusedPayload names.
const (
	RefusedPlace         = "place"
	RefusedPlaceFromTank = "place_from_tank"
	RefusedRemove        = "remove"
)

// RefusalStreamName returns the EventStore stream name for a tree's refusals.
func RefusalStreamName(treeID string) string {
	return "refusal-" + treeID
}

// PlacementRefusedPayload is the event payload when a placement or a removal is
// refused. SponsorID and EnrolledAt are the refused user's own.
type PlacementRefusedPayload struct {
	TreeID     string    `json:"tree_id"`
	UserID     string    `json:"user_id"`
	SponsorID  string    `json:"sponsor_id,omitempty"` // absent when no sponsor is recorded
	EnrolledAt time.Time `json:"enrolled_at"`
	Operation  string    `json:"operation"`
	Code       string    `json:"code"`
	Message    string    `json:"message"`
}

// RecordedRefusal names the stored event that records a refusal.
type RecordedRefusal struct {
	Stream  string
	EventID string
}

// recordedRefusalCodes are the policy codes whose refusals are stored.
var recordedRefusalCodes = map[string]bool{
	policyCodeNoSurvivingSponsor:        true,
	policyCodeSponsorNotInTree:          true,
	policyCodeRemovalDownlineDoesNotFit: true,
}

// refusalRecord is what a write's refusal event says besides the refusal.
type refusalRecord struct {
	operation string
	user      string
	requestID string
	meta      json.RawMessage
	// enrollment returns user's sponsor, or "" when none is recorded, and
	// user's enrollment time.
	enrollment func(ctx context.Context) (sponsor string, at time.Time, err error)
}

// recordRefusal stores the refusal err carries when its code is one that is
// stored. It returns where the refusal is, and the error to report.
func (w *TreeWriter) recordRefusal(ctx context.Context, tree string, record *refusalRecord, err error) (*RecordedRefusal, error) {
	var refusal *PolicyRefusal
	if record == nil || !errors.As(err, &refusal) || !recordedRefusalCodes[refusal.Code] {
		return nil, err
	}
	stream := RefusalStreamName(tree)
	// The refusal is already decided, so its record must not end with the
	// caller's context.
	saveCtx, cancel := detachedWrite(ctx)
	defer cancel()
	event, eventErr := newRefusalEvent(saveCtx, tree, record, refusal)
	if eventErr != nil {
		return nil, &RefusalNotRecordedError{Stream: stream, Refusal: err, SaveErr: eventErr}
	}
	recorded := &RecordedRefusal{Stream: stream, EventID: event.ID}
	appendErr := w.events.Append(saveCtx, stream, -1, []platform.NewEvent{event})
	if appendErr == nil {
		return recorded, err
	}
	readCtx, cancelRead := detachedRead(ctx)
	defer cancelRead()
	stored, readErr := w.events.ReadStream(readCtx, stream, 1, 0)
	if readErr == nil {
		for _, ev := range stored {
			if sameUUID(ev.ID, event.ID) {
				return recorded, err
			}
		}
	}
	return nil, &RefusalNotRecordedError{Stream: stream, EventID: event.ID, Refusal: err, SaveErr: appendErr, ReadErr: readErr}
}

// newRefusalEvent builds the event that records refusal, with the request's ID
// as its own.
func newRefusalEvent(ctx context.Context, tree string, record *refusalRecord, refusal *PolicyRefusal) (platform.NewEvent, error) {
	id, err := parseActorUUID("request_id", record.requestID)
	if err != nil {
		return platform.NewEvent{}, err
	}
	sponsor, at, err := record.enrollment(ctx)
	if err != nil {
		return platform.NewEvent{}, err
	}
	event, err := newTreeEvent(EventTypePlacementRefused, PlacementRefusedPayload{
		TreeID: tree, UserID: record.user, SponsorID: sponsor, EnrolledAt: at,
		Operation: record.operation, Code: refusal.Code, Message: refusal.Message,
	}, record.meta)
	event.ID = id
	return event, err
}

// placedEnrollment returns the sponsor and enrollment time of user's place in tree.
func (w *TreeWriter) placedEnrollment(ctx context.Context, tree, user string) (string, time.Time, error) {
	row, err := w.store.GetNode(ctx, tree, user)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("read the place of %s in tree %s: %w", user, tree, err)
	}
	if row == nil {
		return "", time.Time{}, fmt.Errorf("read the place of %s in tree %s: found none", user, tree)
	}
	var sponsor string
	if row.SponsorID != nil {
		sponsor = *row.SponsorID
	}
	return sponsor, row.EnrolledAt.UTC(), nil
}

// tankedEnrollment returns the recorded sponsor of user, and the enrollment
// time of user's holding-tank entry in tree.
func (w *TreeWriter) tankedEnrollment(ctx context.Context, tree, user string) (string, time.Time, error) {
	at, held, err := w.store.TankEnrollment(ctx, tree, user)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("read the holding-tank entry of %s in tree %s: %w", user, tree, err)
	}
	if !held {
		return "", time.Time{}, fmt.Errorf("read the holding-tank entry of %s in tree %s: found none", user, tree)
	}
	sponsor, _, err := w.store.SponsorOf(ctx, tree, user)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("read the recorded sponsor of %s in tree %s: %w", user, tree, err)
	}
	return sponsor, at, nil
}

// RefusalNotRecordedError reports a refusal whose record was not confirmed.
// EventID is empty when no append was tried. ReadErr is set when the read that
// looked for the record also failed.
type RefusalNotRecordedError struct {
	Stream  string
	EventID string
	Refusal error
	SaveErr error
	ReadErr error
}

func (e *RefusalNotRecordedError) Error() string {
	outcome := "was not confirmed as recorded"
	var taken *platform.DuplicateEventIDError
	if errors.As(e.SaveErr, &taken) {
		outcome = "was not recorded"
	}
	switch {
	case e.EventID == "":
		return fmt.Sprintf("%v; the refusal was not recorded: %v", e.Refusal, e.SaveErr)
	case e.ReadErr != nil:
		return fmt.Sprintf("%v; append of event %s to stream %s returned: %v; reading the stream to confirm it returned: %v; whether the refusal was recorded is unknown",
			e.Refusal, e.EventID, e.Stream, e.SaveErr, e.ReadErr)
	default:
		return fmt.Sprintf("%v; the refusal %s: append of event %s to stream %s returned: %v; a read of the stream found no such event",
			e.Refusal, outcome, e.EventID, e.Stream, e.SaveErr)
	}
}

func (e *RefusalNotRecordedError) Unwrap() []error {
	errs := []error{e.Refusal, e.SaveErr}
	if e.ReadErr != nil {
		errs = append(errs, e.ReadErr)
	}
	return errs
}
