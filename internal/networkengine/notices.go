package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mlmforge/mlmforge/internal/platform"
)

// NoticeKind says what a Notice reports.
type NoticeKind string

const (
	// NoticeTanked means a removal sent the person to the holding tank.
	NoticeTanked NoticeKind = "tanked"
	// NoticeRefused means a request to place the person was refused.
	NoticeRefused NoticeKind = "refused"
	// NoticePlaced means the person was placed in the tree, or added as its root.
	NoticePlaced NoticeKind = "placed"
	// NoticeDropped means the person was dropped from the holding tank.
	NoticeDropped NoticeKind = "dropped"
	// NoticeUndone means an earlier event was rejected.
	NoticeUndone NoticeKind = "undone"
)

// Notice is one thing a stored event says about a person's wait for a place in
// a tree.
type Notice struct {
	Kind          NoticeKind
	TreeID        string
	UserID        string    // empty on NoticeUndone
	SponsorID     string    // the sponsor of the person, empty when none is recorded and on NoticeDropped and NoticeUndone
	Code          string    // why the placement was refused, on NoticeRefused
	EnrolledAt    time.Time // set on NoticeTanked and NoticeRefused
	Since         time.Time // when the wait started, on NoticeTanked and NoticeRefused
	Actor         *Actor    // who asked for the change, nil when the event records nobody
	Reason        string    // the actor's reason, empty when none is recorded
	EventID       string
	EventPosition int64
	EventAt       time.Time
	UndoneEventID string // the rejected event, on NoticeUndone
}

// NoticeCategories returns the stream categories whose events can give notices.
func NoticeCategories() []string { return []string{"tree", "refusal"} }

// noticeCodes are the stored refusal codes that leave a person waiting for a place.
var noticeCodes = map[string]bool{
	policyCodeNoSurvivingSponsor: true,
	policyCodeSponsorNotInTree:   true,
}

type streamReader interface {
	ReadStream(ctx context.Context, stream string, fromVersion int64, limit int64) ([]platform.Event, error)
}

type tankReader interface {
	ProjectedVersion(ctx context.Context, treeID string) (version int64, found bool, err error)
	TankedBy(ctx context.Context, treeID, eventID string) ([]TankedUser, error)
}

// NoticeReader works out the notices a stored event gives.
type NoticeReader struct {
	events streamReader
	store  tankReader
}

// NewNoticeReader creates a reader over the event store and the stored trees.
func NewNoticeReader(events streamReader, store tankReader) *NoticeReader {
	return &NoticeReader{events: events, store: store}
}

// Notices returns the notices e gives, or none. It returns an error wrapping
// platform.ErrNotReady when the stored tree has not reached e. An unknown event
// type is an error too, except in a tree's stream when the next event rejects e.
func (r *NoticeReader) Notices(ctx context.Context, e platform.Event) ([]Notice, error) {
	var notices []Notice
	var err error
	switch tree, isTree := strings.CutPrefix(e.Stream, TreeStreamName("")); {
	case isTree:
		notices, err = r.fromTree(ctx, tree, e)
	case strings.HasPrefix(e.Stream, StreamlineStreamName("")):
		err = knownEventType(e, EventTypeStreamlineCreated, EventTypeStreamlineChanged, EventTypeStreamlineEventRejected)
	case strings.HasPrefix(e.Stream, StreamlineRefusalStreamName("")):
		err = knownEventType(e, EventTypeStreamlineJoinRefused)
	case strings.HasPrefix(e.Stream, BoardStreamName("")):
		err = knownEventType(e, EventTypeBoardCreated, EventTypeBoardChanged, EventTypeBoardEventRejected)
	default:
		notices, err = fromRefusal(e)
	}
	if err != nil {
		return nil, fmt.Errorf("work out the notices of event %s (%s) in stream %s: %w", e.ID, e.Type, e.Stream, err)
	}
	return notices, nil
}

// knownEventType refuses e unless its type is one of known.
func knownEventType(e platform.Event, known ...string) error {
	if slices.Contains(known, e.Type) {
		return nil
	}
	return unknownEventType(e)
}

func fromRefusal(e platform.Event) ([]Notice, error) {
	if e.Type != EventTypePlacementRefused {
		return nil, unknownEventType(e)
	}
	var p PlacementRefusedPayload
	if err := json.Unmarshal(e.Payload, &p); err != nil {
		return nil, fmt.Errorf("unmarshal the payload: %w", err)
	}
	if !noticeCodes[p.Code] {
		return nil, nil
	}
	n, err := newNotice(NoticeRefused, p.TreeID, p.UserID, e)
	if err != nil {
		return nil, err
	}
	n.SponsorID, n.Code, n.EnrolledAt, n.Since = p.SponsorID, p.Code, p.EnrolledAt, e.Timestamp
	return []Notice{n}, nil
}

func (r *NoticeReader) fromTree(ctx context.Context, tree string, e platform.Event) ([]Notice, error) {
	version, _, err := r.store.ProjectedVersion(ctx, tree)
	if err != nil {
		return nil, fmt.Errorf("read the tree's stored version: %w", err)
	}
	if version < e.Version {
		return nil, fmt.Errorf("the stored tree is at version %d and the event is at version %d: %w", version, e.Version, platform.ErrNotReady)
	}
	rejected, err := r.rejected(ctx, e)
	if err != nil || rejected {
		return nil, err
	}

	switch e.Type {
	case EventTypeRootAdded:
		var p RootAddedPayload
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			return nil, fmt.Errorf("unmarshal the payload: %w", err)
		}
		n, err := newNotice(NoticePlaced, tree, p.UserID, e)
		if err != nil {
			return nil, err
		}
		n.SponsorID = p.SponsorID
		return []Notice{n}, nil
	case EventTypeNodePlaced:
		var p NodePlacedPayload
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			return nil, fmt.Errorf("unmarshal the payload: %w", err)
		}
		n, err := newNotice(NoticePlaced, tree, p.UserID, e)
		if err != nil {
			return nil, err
		}
		n.SponsorID = p.SponsorID
		return []Notice{n}, nil
	case EventTypeTankEntryDropped:
		var p TankEntryDroppedPayload
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			return nil, fmt.Errorf("unmarshal the payload: %w", err)
		}
		n, err := newNotice(NoticeDropped, tree, p.UserID, e)
		if err != nil {
			return nil, err
		}
		return []Notice{n}, nil
	case EventTypeEventRejected:
		p, err := rejectionPayload(e)
		if err != nil {
			return nil, err
		}
		n, err := newNotice(NoticeUndone, tree, "", e)
		if err != nil {
			return nil, err
		}
		n.UndoneEventID, n.Reason = p.RejectedEventID, p.Reason
		return []Notice{n}, nil
	case EventTypeNodesChanged:
		return r.fromChange(ctx, tree, e)
	case EventTypeNodeRemoved:
		return nil, nil
	}
	return nil, unknownEventType(e)
}

// unknownEventType returns the error for an event whose type has no rule here.
func unknownEventType(e platform.Event) error {
	return fmt.Errorf("the notice reader knows no event type %q in this stream", e.Type)
}

// rejected reports whether the event after e in its stream rejects e.
func (r *NoticeReader) rejected(ctx context.Context, e platform.Event) (bool, error) {
	next, err := r.events.ReadStream(ctx, e.Stream, e.Version+1, 1)
	if err != nil {
		return false, fmt.Errorf("read the event after version %d: %w", e.Version, err)
	}
	if len(next) == 0 || next[0].Type != EventTypeEventRejected {
		return false, nil
	}
	p, err := rejectionPayload(next[0])
	return err == nil && sameUUID(p.RejectedEventID, e.ID), err
}

// fromChange returns one notice for each person e sent to the holding tank.
func (r *NoticeReader) fromChange(ctx context.Context, tree string, e platform.Event) ([]Notice, error) {
	var p NodesChangedPayload
	if err := json.Unmarshal(e.Payload, &p); err != nil {
		return nil, fmt.Errorf("unmarshal the payload: %w", err)
	}
	if !slices.ContainsFunc(p.Steps, func(s ChangeStep) bool { return s.ToTank != nil && *s.ToTank }) {
		return nil, nil
	}
	tanked, err := r.store.TankedBy(ctx, tree, e.ID)
	if err != nil {
		return nil, fmt.Errorf("read who the event sent to the holding tank: %w", err)
	}
	if len(tanked) == 0 {
		return nil, errors.New("the event sends people to the holding tank, and a read of the tank found no entry it made")
	}
	notices := make([]Notice, 0, len(tanked))
	for _, u := range tanked {
		n, err := newNotice(NoticeTanked, tree, u.UserID, e)
		if err != nil {
			return nil, err
		}
		if u.SponsorID != nil {
			n.SponsorID = *u.SponsorID
		}
		n.EnrolledAt, n.Since = u.EnrolledAt, p.ChangedAt
		notices = append(notices, n)
	}
	return notices, nil
}

// newNotice returns a notice of e with the fields every kind sets.
func newNotice(kind NoticeKind, tree, user string, e platform.Event) (Notice, error) {
	n := Notice{Kind: kind, TreeID: tree, UserID: user, EventID: e.ID, EventPosition: e.GlobalPosition, EventAt: e.Timestamp}
	if len(e.Metadata) == 0 {
		return n, nil
	}
	var m treeEventMetadata
	if err := json.Unmarshal(e.Metadata, &m); err != nil {
		return Notice{}, fmt.Errorf("unmarshal the metadata: %w", err)
	}
	if m.ActorID != "" {
		actor := m.actor()
		n.Actor = &actor
	}
	n.Reason = m.Reason
	return n, nil
}
