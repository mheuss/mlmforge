package networkengine

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/mlmforge/mlmforge/internal/config"
	"github.com/mlmforge/mlmforge/internal/platform"
)

// Streamline event types.
const (
	EventTypeStreamlineCreated       = "streamline.created"
	EventTypeStreamlineChanged       = "streamline.changed"
	EventTypeStreamlineEventRejected = "streamline.event_rejected"
	EventTypeStreamlineJoinRefused   = "streamline.join_refused"
)

// streamlineNoun is the word messages use for a streamline.
const streamlineNoun structureNoun = "streamline"

// streamlineSnapshotType is the type a streamline's snapshots record.
const streamlineSnapshotType = "streamline"

// StreamlineStreamName returns the name of a streamline's event stream.
func StreamlineStreamName(structureID string) string { return streamlineNoun.stream(structureID) }

// StreamlineRefusalStreamName returns the name of the stream a streamline's refusals are stored on.
func StreamlineRefusalStreamName(structureID string) string {
	return "streamline_refusal-" + structureID
}

// streamlineSchema is the schema number created and changed payloads carry.
const streamlineSchema = 1

// Operations a streamline payload names.
const (
	StreamlineOperationJoin         = "join"
	StreamlineOperationRemove       = "remove"
	StreamlineOperationSetAllowance = "set_allowance"
)

// StreamlineCreatedPayload is the payload of a streamline.created event.
type StreamlineCreatedPayload struct {
	Schema                 int                     `json:"schema"`
	StructureID            string                  `json:"structure_id"`
	AssignmentMode         config.AssignmentMode   `json:"assignment_mode"`
	EnrollmentStreamChoice *bool                   `json:"enrollment_stream_choice"` // nil when the event leaves it out
	FreezeOnDemotion       config.FreezeOnDemotion `json:"freeze_on_demotion"`
	CreatedAt              time.Time               `json:"created_at"`
}

// StreamlineChangedPayload is the payload of a streamline.changed event.
type StreamlineChangedPayload struct {
	Schema      int                     `json:"schema"`
	StructureID string                  `json:"structure_id"`
	ChangedAt   time.Time               `json:"changed_at"` // when the change takes effect; for a join, its enrollment time
	Policy      string                  `json:"policy"`
	Steps       []StreamStep            `json:"steps"`
	Request     StreamlineChangeRequest `json:"request"`
}

// StreamlineChangeRequest is what the caller asked for.
type StreamlineChangeRequest struct {
	Operation string  `json:"operation"`
	UserID    string  `json:"user_id"`
	SponsorID string  `json:"sponsor_id,omitempty"` // the sponsor a join names
	StreamID  *uint32 `json:"stream_id,omitempty"`  // the stream a join chooses
	Total     *uint32 `json:"total,omitempty"`      // the total an allowance asks for
}

// StreamlineEventRejectedPayload is the payload of a streamline.event_rejected
// event. It names the event before it in the stream.
type StreamlineEventRejectedPayload struct {
	StructureID     string `json:"structure_id"`
	RejectedEventID string `json:"rejected_event_id"`
	RejectedVersion int64  `json:"rejected_version"`
	RejectedType    string `json:"rejected_type"`
	Reason          string `json:"reason"`
}

// StreamlineJoinRefusedPayload is the payload of a streamline.join_refused event.
type StreamlineJoinRefusedPayload struct {
	StructureID string    `json:"structure_id"`
	UserID      string    `json:"user_id"`
	SponsorID   string    `json:"sponsor_id"`
	EnrolledAt  time.Time `json:"enrolled_at"`
	Operation   string    `json:"operation"`
	Code        string    `json:"code"`
	Message     string    `json:"message"`
}

// settings returns the settings the event records.
func (p StreamlineCreatedPayload) settings() StreamlineSettings {
	return StreamlineSettings{AssignmentMode: p.AssignmentMode, EnrollmentStreamChoice: *p.EnrollmentStreamChoice,
		FreezeOnDemotion: p.FreezeOnDemotion}
}

// readStreamlineCreated decodes a created event, and refuses one that is not
// version 1 of its own stream or does not record settings this code knows.
func readStreamlineCreated(ev platform.Event) (StreamlineCreatedPayload, error) {
	var p StreamlineCreatedPayload
	if err := decodeStreamlineEvent(ev, &p, &p.StructureID); err != nil {
		return p, err
	}
	var problem error
	switch {
	case ev.Version != 1:
		problem = fmt.Errorf("is at version %d, not 1", ev.Version)
	case p.Schema != streamlineSchema:
		problem = fmt.Errorf("has schema %d, not %d", p.Schema, streamlineSchema)
	case p.EnrollmentStreamChoice == nil:
		problem = errors.New("has no enrollment_stream_choice")
	case p.CreatedAt.IsZero():
		problem = errors.New("has no created_at")
	default:
		_, problem = resolveStreamlinePolicy(p.settings())
	}
	if problem != nil {
		return p, fmt.Errorf("event %s (%s) %w", ev.ID, ev.Type, problem)
	}
	return p, nil
}

// readStreamlineChanged decodes a changed event, and refuses a malformed one.
// It leaves Policy and Request empty.
func readStreamlineChanged(ev platform.Event) (StreamlineChangedPayload, error) {
	var p StreamlineChangedPayload
	// Policy and Request stay undecoded, so no value of theirs can stop a replay.
	stored := struct {
		*StreamlineChangedPayload
		Policy  json.RawMessage `json:"policy"`
		Request json.RawMessage `json:"request"`
	}{StreamlineChangedPayload: &p}
	if err := decodeStreamlineEvent(ev, &stored, &p.StructureID); err != nil {
		return p, err
	}
	switch {
	case p.Schema != streamlineSchema:
		return p, fmt.Errorf("event %s (%s) has schema %d, not %d", ev.ID, ev.Type, p.Schema, streamlineSchema)
	case p.ChangedAt.IsZero():
		return p, fmt.Errorf("event %s (%s) has no changed_at", ev.ID, ev.Type)
	case len(p.Steps) == 0:
		return p, fmt.Errorf("event %s (%s) has no steps", ev.ID, ev.Type)
	}
	for i, step := range p.Steps {
		if id, bad := malformedStepID(step); bad {
			return p, fmt.Errorf("event %s (%s) step %d (%s) names %q, which is not a canonical UUID", ev.ID, ev.Type, i, step.Kind, id)
		}
		if at, bad := stepTimeOutOfRange(step); bad {
			return p, fmt.Errorf("event %s (%s) step %d (%s) holds time %d, which is outside the years 0 to 9999", ev.ID, ev.Type, i, step.Kind, at)
		}
	}
	return p, nil
}

// readStreamlineRequest decodes a changed event with what its caller asked for.
func readStreamlineRequest(ev platform.Event) (StreamlineChangedPayload, error) {
	var p StreamlineChangedPayload
	if err := decodeStreamlineEvent(ev, &p, &p.StructureID); err != nil {
		return p, err
	}
	if p.Schema != streamlineSchema {
		return p, fmt.Errorf("event %s (%s) has schema %d, not %d", ev.ID, ev.Type, p.Schema, streamlineSchema)
	}
	return p, nil
}

// malformedStepID returns the first ID in step that is not a canonical UUID.
func malformedStepID(step StreamStep) (string, bool) {
	ids := slices.Clone(step.UserIDs)
	if step.Kind == StreamStepJoin || step.Kind == StreamStepLeave {
		ids = append(ids, step.UserID)
	}
	for _, id := range []*string{step.SponsorID, step.OwnerID} {
		if id != nil {
			ids = append(ids, *id)
		}
	}
	for _, id := range ids {
		if canonical, ok := platform.CanonicalUUID(id); !ok || canonical != id {
			return id, true
		}
	}
	return "", false
}

// The first and last seconds of the years 0 to 9999.
var (
	firstStepTime = time.Date(0, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	lastStepTime  = time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC).Unix()
)

// stepTimeOutOfRange returns the step's time when it is outside the years 0 to 9999.
func stepTimeOutOfRange(step StreamStep) (int64, bool) {
	for _, at := range []int64{step.EnrolledAt, step.CreatedAt} {
		if at < firstStepTime || at > lastStepTime {
			return at, true
		}
	}
	return 0, false
}

// rejected returns the event the rejection names.
func (p StreamlineEventRejectedPayload) rejected() rejectedEvent {
	return rejectedEvent{id: p.RejectedEventID, version: p.RejectedVersion, eventType: p.RejectedType}
}

// readStreamlineRejection decodes a rejection, and refuses one that names another streamline.
func readStreamlineRejection(ev platform.Event) (StreamlineEventRejectedPayload, error) {
	var p StreamlineEventRejectedPayload
	err := decodeStreamlineEvent(ev, &p, &p.StructureID)
	return p, err
}

// readStreamlineJoinRefused decodes a refused join. It refuses an event of
// another type, one that names another streamline than its stream does, and one
// with no person or no sponsor.
func readStreamlineJoinRefused(ev platform.Event) (StreamlineJoinRefusedPayload, error) {
	var p StreamlineJoinRefusedPayload
	if ev.Type != EventTypeStreamlineJoinRefused {
		return p, fmt.Errorf("event %s has type %s, not %s", ev.ID, ev.Type, EventTypeStreamlineJoinRefused)
	}
	if err := json.Unmarshal(ev.Payload, &p); err != nil {
		return p, fmt.Errorf("unmarshal the payload of event %s (%s): %w", ev.ID, ev.Type, err)
	}
	if StreamlineRefusalStreamName(p.StructureID) != ev.Stream {
		return p, fmt.Errorf("event %s (%s) in stream %s names structure_id %q", ev.ID, ev.Type, ev.Stream, p.StructureID)
	}
	if p.UserID == "" || p.SponsorID == "" {
		return p, fmt.Errorf("event %s (%s) has user_id %q and sponsor_id %q", ev.ID, ev.Type, p.UserID, p.SponsorID)
	}
	return p, nil
}

// decodeStreamlineEvent decodes ev into payload, and refuses it when structureID
// then names a streamline other than the one whose stream holds ev.
func decodeStreamlineEvent(ev platform.Event, payload any, structureID *string) error {
	if err := json.Unmarshal(ev.Payload, payload); err != nil {
		return fmt.Errorf("unmarshal the payload of event %s (%s): %w", ev.ID, ev.Type, err)
	}
	if StreamlineStreamName(*structureID) != ev.Stream {
		return fmt.Errorf("event %s (%s) in stream %s names structure_id %q", ev.ID, ev.Type, ev.Stream, *structureID)
	}
	return nil
}
