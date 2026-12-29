package networkengine

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/platform"
)

// CreateStreamlineRequest asks for a new streamline with nobody in it.
type CreateStreamlineRequest struct {
	StructureID string
	Settings    StreamlineSettings
	Actor       Actor
	Reason      string
}

// StreamlineJoinRequest asks for a person to join. SponsorID is empty only for
// the first person. A nil StreamID lets the streamline choose.
type StreamlineJoinRequest struct {
	StructureID string
	UserID      string
	SponsorID   string
	StreamID    *uint32
	EnrolledAt  time.Time // stored to the whole second; zero means the writer's current time
	Actor       Actor
	Reason      string // required with EnrolledAt
}

// StreamlineRemoveRequest asks for a person to leave every stream.
type StreamlineRemoveRequest struct {
	StructureID string
	UserID      string
	Actor       Actor
	Reason      string // required
}

// StreamlineAllowanceRequest asks for a person to hold Total streams.
type StreamlineAllowanceRequest struct {
	StructureID string
	UserID      string
	Total       uint32
	Actor       Actor
	Reason      string
}

// StreamlineRejectRequest names the streamline event to reject and why.
type StreamlineRejectRequest struct {
	StructureID string
	EventID     string
	Actor       Actor
	Reason      string // required
}

// StreamlineWriter appends streamline events and projects them, one streamline
// at a time.
type StreamlineWriter struct {
	*writerCore[StreamlineSettings, *StreamlineRows]
	store  StreamlineStore
	engine StreamlineEngine
	now    func() time.Time
}

// NewStreamlineWriter creates a writer over one event store, streamline store,
// snapshot store, engine and locker.
func NewStreamlineWriter(events platform.EventStore, store StreamlineStore, snapshots SnapshotStore, engine StreamlineEngine,
	locker TreeLocker) *StreamlineWriter {
	// A panic rather than an error: a nil store is a wiring mistake, not a
	// runtime condition.
	if snapshots == nil {
		panic("NewStreamlineWriter was given a nil SnapshotStore")
	}
	return &StreamlineWriter{
		writerCore: &writerCore[StreamlineSettings, *StreamlineRows]{
			events:    events,
			versions:  store,
			snapshots: snapshots,
			engine:    engine,
			locker:    locker,
			lockWait:  defaultTreeLockWait,
			kind:      streamlineKind{events: events, store: store, engine: engine},
		},
		store:  store,
		engine: engine,
		now:    time.Now,
	}
}

// Create appends a streamline.created event and projects it. A repeat of a
// saved request appends nothing.
func (w *StreamlineWriter) Create(ctx context.Context, r CreateStreamlineRequest) (WriteResult, error) {
	meta, err := newTreeEventMetadata(r.Actor, r.Reason)
	if err != nil {
		return WriteResult{}, err
	}
	structureID, err := nonNilRequestID("structure_id", r.StructureID)
	if err != nil {
		return WriteResult{}, err
	}
	if _, err := resolveStreamlinePolicy(r.Settings); err != nil {
		return WriteResult{}, refusedAs(RefusalInvalidRequest, err)
	}
	repeat, err := newRepeatCheck(r.Actor.RequestID, func(saved platform.Event) (string, error) {
		return createDifference(saved, r.Settings)
	})
	if err != nil {
		return WriteResult{}, err
	}
	id := structureID.String()
	return w.write(ctx, structureWrite[StreamlineSettings]{
		id:     structureID,
		shape:  r.Settings,
		repeat: repeat,
		underLock: func(ctx context.Context) (StreamlineSettings, error) {
			if err := refuseIDInUse(ctx, w.events, id, StreamlineStreamName(id), RefusalStreamlineAlreadyExists); err != nil {
				return StreamlineSettings{}, err
			}
			if err := refuseIDInUse(ctx, w.events, id, TreeStreamName(id), RefusalStructureIDInUse); err != nil {
				return StreamlineSettings{}, err
			}
			return r.Settings, refuseIDInUse(ctx, w.events, id, BoardStreamName(id), RefusalStructureIDInUse)
		},
		build: func(settings StreamlineSettings) (platform.NewEvent, writeCheck, error) {
			event, err := newTreeEvent(EventTypeStreamlineCreated, StreamlineCreatedPayload{
				Schema: streamlineSchema, StructureID: id, AssignmentMode: settings.AssignmentMode,
				EnrollmentStreamChoice: &settings.EnrollmentStreamChoice, FreezeOnDemotion: settings.FreezeOnDemotion,
				CreatedAt: w.wholeSecond(),
			}, meta)
			// underLock has already refused an ID in use.
			return event, func(context.Context) error { return nil }, err
		},
	})
}

// Join appends a streamline.changed event that seats a person, and projects it.
// A repeat of a saved request appends nothing.
func (w *StreamlineWriter) Join(ctx context.Context, r StreamlineJoinRequest) (WriteResult, error) {
	meta, err := newTreeEventMetadata(r.Actor, r.Reason)
	if err != nil {
		return WriteResult{}, err
	}
	target, err := w.target(ctx, r.StructureID, r.UserID)
	if err != nil {
		return WriteResult{}, err
	}
	sponsor := ""
	if r.SponsorID != "" {
		sponsorID, err := requestID("sponsor_id", r.SponsorID)
		if err != nil {
			return WriteResult{}, err
		}
		sponsor = sponsorID.String()
	}
	at, err := enrollmentTime(fmt.Sprintf("join %s to streamline %s", target.user, target.id), w.now(), r.EnrolledAt, r.Reason)
	if err != nil {
		return WriteResult{}, err
	}
	// The stored value is what has to fit. Either conversion can move a time out of range.
	at = at.UTC().Truncate(time.Second)
	if at.IsZero() || enrollmentDateCode(at) != "" {
		return WriteResult{}, refusedAs(RefusalInvalidRequest,
			fmt.Errorf("enrolled_at %s cannot be stored; nothing was appended", r.EnrolledAt.Format(time.RFC3339Nano)))
	}
	return w.change(ctx, target, r.Actor.RequestID, meta, streamlineChange{
		at:      at,
		atNamed: !r.EnrolledAt.IsZero(),
		request: StreamlineChangeRequest{Operation: StreamlineOperationJoin, UserID: target.user, SponsorID: sponsor, StreamID: r.StreamID},
		plan: func(ctx context.Context, p streamlinePlanner) ([]StreamStep, error) {
			return p.PlanJoin(ctx, streamlineJoin{UserID: target.user, SponsorID: sponsor, StreamID: r.StreamID, EnrolledAt: at.Unix()})
		},
		refusal: joinRefusal{user: target.user, sponsor: sponsor, enrolledAt: at, requestID: r.Actor.RequestID, meta: meta},
	})
}

// Remove appends a streamline.changed event that takes a person out of every
// stream, and projects it. A repeat of a saved request appends nothing.
func (w *StreamlineWriter) Remove(ctx context.Context, r StreamlineRemoveRequest) (WriteResult, error) {
	meta, err := newTreeEventMetadata(r.Actor, r.Reason)
	if err != nil {
		return WriteResult{}, err
	}
	if _, err := requiredReason(fmt.Sprintf("remove %s from streamline %s", r.UserID, r.StructureID), r.Reason); err != nil {
		return WriteResult{}, err
	}
	target, err := w.target(ctx, r.StructureID, r.UserID)
	if err != nil {
		return WriteResult{}, err
	}
	return w.change(ctx, target, r.Actor.RequestID, meta, streamlineChange{
		at:      w.wholeSecond(),
		request: StreamlineChangeRequest{Operation: StreamlineOperationRemove, UserID: target.user},
		plan: func(ctx context.Context, p streamlinePlanner) ([]StreamStep, error) {
			return p.PlanRemove(ctx, target.user)
		},
	})
}

// SetAllowance appends a streamline.changed event that moves a person to a total
// number of streams, and projects it. It appends nothing when nothing has to change,
// or for a repeat of a saved request.
func (w *StreamlineWriter) SetAllowance(ctx context.Context, r StreamlineAllowanceRequest) (WriteResult, error) {
	meta, err := newTreeEventMetadata(r.Actor, r.Reason)
	if err != nil {
		return WriteResult{}, err
	}
	target, err := w.target(ctx, r.StructureID, r.UserID)
	if err != nil {
		return WriteResult{}, err
	}
	at := w.wholeSecond()
	return w.change(ctx, target, r.Actor.RequestID, meta, streamlineChange{
		at:      at,
		request: StreamlineChangeRequest{Operation: StreamlineOperationSetAllowance, UserID: target.user, Total: &r.Total},
		plan: func(ctx context.Context, p streamlinePlanner) ([]StreamStep, error) {
			return p.PlanAllowance(ctx, target.user, r.Total, at.Unix())
		},
	})
}

// Load builds the streamline in the engine, and brings its store level with its
// stream when the store is one event behind.
func (w *StreamlineWriter) Load(ctx context.Context, structureID string) (LoadResult, error) {
	id, settings, err := w.existing(ctx, structureID)
	if err != nil {
		return LoadResult{}, err
	}
	result, err := w.load(ctx, structureLoad[StreamlineSettings]{id: id, shape: settings})
	result.TreeID = id.String()
	return result, err
}

// Reject appends a rejection of the stream's last event, or projects one
// already there, under the streamline's lock.
func (w *StreamlineWriter) Reject(ctx context.Context, r StreamlineRejectRequest) (RejectResult, error) {
	meta, err := newTreeEventMetadata(r.Actor, "")
	if err != nil {
		return RejectResult{}, err
	}
	eventID, err := requestID("event_id", r.EventID)
	if err != nil {
		return RejectResult{}, err
	}
	reason, err := requiredReason(fmt.Sprintf("reject event %s in streamline %s", eventID, r.StructureID), r.Reason)
	if err != nil {
		return RejectResult{}, err
	}
	id, settings, err := w.existing(ctx, r.StructureID)
	if err != nil {
		return RejectResult{}, err
	}
	return w.reject(ctx, structureReject[StreamlineSettings]{
		id: id, eventID: eventID, shape: settings,
		build: func(last platform.Event) (platform.NewEvent, error) {
			return newTreeEvent(EventTypeStreamlineEventRejected, StreamlineEventRejectedPayload{
				StructureID: id.String(), RejectedEventID: last.ID, RejectedVersion: last.Version, RejectedType: last.Type, Reason: reason,
			}, meta)
		},
	})
}

// streamlineTarget is the streamline and the person a request changes.
type streamlineTarget struct {
	id       uuid.UUID
	user     string
	settings StreamlineSettings
}

// target reads the streamline and person a request names. It refuses a
// streamline that has no events.
func (w *StreamlineWriter) target(ctx context.Context, structureID, userID string) (streamlineTarget, error) {
	user, err := requestID("user_id", userID)
	if err != nil {
		return streamlineTarget{}, err
	}
	id, settings, err := w.existing(ctx, structureID)
	return streamlineTarget{id: id, user: user.String(), settings: settings}, err
}

// existing parses a requested streamline ID and reads the settings its stream
// records. It refuses a streamline that has no events.
func (w *StreamlineWriter) existing(ctx context.Context, structureID string) (uuid.UUID, StreamlineSettings, error) {
	id, created, err := w.creation(ctx, structureID)
	if err != nil {
		return id, StreamlineSettings{}, err
	}
	return id, created.settings(), nil
}

// creation reads the event that created the streamline, and refuses one that
// has no events.
func (w *StreamlineWriter) creation(ctx context.Context, structureID string) (uuid.UUID, StreamlineCreatedPayload, error) {
	id, err := nonNilRequestID("structure_id", structureID)
	if err != nil {
		return id, StreamlineCreatedPayload{}, err
	}
	created, found, err := readStreamlineCreation(ctx, w.events, id.String())
	if err == nil && !found {
		err = refusedAs(RefusalStreamlineNotFound, fmt.Errorf("streamline %s: stream %s has no events", id, StreamlineStreamName(id.String())))
	}
	return id, created, err
}

// readStreamlineSettings reads the settings version 1 of a streamline's stream
// records. found is false for an empty stream.
func readStreamlineSettings(ctx context.Context, events platform.EventStore, id string) (settings StreamlineSettings, found bool, err error) {
	created, found, err := readStreamlineCreation(ctx, events, id)
	if err != nil || !found {
		return StreamlineSettings{}, false, err
	}
	return created.settings(), true, nil
}

// readStreamlineCreation reads version 1 of a streamline's stream. found is
// false for an empty stream.
func readStreamlineCreation(ctx context.Context, events platform.EventStore, id string) (created StreamlineCreatedPayload, found bool, err error) {
	stream := StreamlineStreamName(id)
	first, err := events.ReadStream(ctx, stream, 1, 1)
	if err != nil {
		return created, false, fmt.Errorf("read version 1 of stream %s: %w", stream, err)
	}
	if len(first) == 0 {
		return created, false, nil
	}
	if first[0].Type != EventTypeStreamlineCreated {
		return created, false, fmt.Errorf("stream %s holds %q at version 1, not %s", stream, first[0].Type, EventTypeStreamlineCreated)
	}
	created, err = readStreamlineCreated(first[0])
	return created, err == nil, err
}

// streamlineChange is one request, ready to plan.
type streamlineChange struct {
	at      time.Time // a whole second
	atNamed bool      // the request gave the time in at
	request StreamlineChangeRequest
	// plan returns the checked steps, or none when nothing has to change.
	plan    func(ctx context.Context, p streamlinePlanner) ([]StreamStep, error)
	refusal refusalSource // nil when no refusal of the request is stored
}

// difference returns how the request that saved an event differs from c, or ""
// when they are the same.
func (c streamlineChange) difference(saved platform.Event) (string, error) {
	if saved.Type != EventTypeStreamlineChanged {
		return firstDifference(requestField{"event type", saved.Type, EventTypeStreamlineChanged}), nil
	}
	p, err := readStreamlineRequest(saved)
	if err != nil {
		return "", err
	}
	fields := []requestField{
		{"operation", p.Request.Operation, c.request.Operation},
		{"user_id", p.Request.UserID, c.request.UserID},
		{"sponsor_id", p.Request.SponsorID, c.request.SponsorID},
		{"stream_id", optionalNumber(p.Request.StreamID), optionalNumber(c.request.StreamID)},
		{"total", optionalNumber(p.Request.Total), optionalNumber(c.request.Total)},
	}
	if c.atNamed {
		fields = append(fields, requestField{"change time", p.ChangedAt.UTC().Format(time.RFC3339), c.at.Format(time.RFC3339)})
	}
	return firstDifference(fields...), nil
}

// createDifference returns how the request that saved an event differs from a
// create with settings, or "" when they are the same.
func createDifference(saved platform.Event, settings StreamlineSettings) (string, error) {
	if saved.Type != EventTypeStreamlineCreated {
		return firstDifference(requestField{"event type", saved.Type, EventTypeStreamlineCreated}), nil
	}
	created, err := readStreamlineCreated(saved)
	if err != nil {
		return "", err
	}
	was := created.settings()
	return firstDifference(
		requestField{"assignment_mode", string(was.AssignmentMode), string(settings.AssignmentMode)},
		requestField{"enrollment_stream_choice", strconv.FormatBool(was.EnrollmentStreamChoice), strconv.FormatBool(settings.EnrollmentStreamChoice)},
		requestField{"freeze_on_demotion", string(was.FreezeOnDemotion), string(settings.FreezeOnDemotion)},
	), nil
}

// change plans a request from the loaded streamline, and appends and projects
// the steps.
func (w *StreamlineWriter) change(ctx context.Context, target streamlineTarget, rawRequestID string, meta json.RawMessage,
	c streamlineChange) (WriteResult, error) {
	repeat, err := newRepeatCheck(rawRequestID, c.difference)
	if err != nil {
		return WriteResult{}, err
	}
	id := target.id.String()
	return w.write(ctx, structureWrite[StreamlineSettings]{
		id:     target.id,
		shape:  target.settings,
		repeat: repeat,
		plan: func(ctx context.Context, settings StreamlineSettings) (platform.NewEvent, writeCheck, error) {
			policy, err := resolveStreamlinePolicy(settings)
			if err != nil {
				return platform.NewEvent{}, nil, err
			}
			steps, err := c.plan(ctx, streamlinePlanner{engine: w.engine, structure: id, policy: policy})
			if err != nil {
				return platform.NewEvent{}, nil, err
			}
			if len(steps) == 0 {
				return platform.NewEvent{}, nil, errNothingToChange
			}
			event, err := newTreeEvent(EventTypeStreamlineChanged, StreamlineChangedPayload{
				Schema: streamlineSchema, StructureID: id, ChangedAt: c.at, Policy: policy.Name, Steps: steps, Request: c.request,
			}, meta)
			return event, nil, err
		},
		refusal: c.refusal,
	})
}

// wholeSecond returns the writer's current time without its fraction of a second.
func (w *StreamlineWriter) wholeSecond() time.Time { return w.now().UTC().Truncate(time.Second) }

// joinRefusal is what a refused join's event says besides the refusal.
type joinRefusal struct {
	user       string
	sponsor    string
	enrolledAt time.Time
	requestID  string
	meta       json.RawMessage
}

// refusalEvent builds the event that records refusal, with the request's ID as
// its own.
func (r joinRefusal) refusalEvent(_ context.Context, id string, refusal storedRefusal) (platform.NewEvent, error) {
	eventID, err := parseActorUUID("request_id", r.requestID)
	if err != nil {
		return platform.NewEvent{}, err
	}
	event, err := newTreeEvent(EventTypeStreamlineJoinRefused, StreamlineJoinRefusedPayload{
		StructureID: id, UserID: r.user, SponsorID: r.sponsor, EnrolledAt: r.enrolledAt,
		Operation: StreamlineOperationJoin, Code: refusal.code, Message: refusal.message,
	}, r.meta)
	event.ID = eventID
	return event, err
}

// checkStored refuses a stored event that records the refusal of another person
// or sponsor, or that cannot be read.
func (r joinRefusal) checkStored(stored platform.Event) error {
	seen := fmt.Sprintf("event %s in stream %s already has this request's ID", stored.ID, stored.Stream)
	saved, err := readStreamlineJoinRefused(stored)
	if err != nil {
		return fmt.Errorf("%s, and reading it returned: %w; whether this refusal was recorded is unknown", seen, err)
	}
	// Comparing enrollment times here could refuse a repeat of the same join.
	if saved.UserID != r.user || saved.SponsorID != r.sponsor {
		return fmt.Errorf("%s and records the refusal of person %s with sponsor %s; this refusal was not recorded",
			seen, saved.UserID, saved.SponsorID)
	}
	return nil
}
