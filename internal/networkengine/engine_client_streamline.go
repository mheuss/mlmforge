package networkengine

import (
	"context"
	"encoding/json"
	"fmt"
)

// Step kinds for StreamStep.Kind.
const (
	StreamStepOpenStreams  = "open_streams"
	StreamStepJoin         = "join"
	StreamStepLeave        = "leave"
	StreamStepSetSponsor   = "set_sponsor"
	StreamStepSetOwner     = "set_owner"
	StreamStepFreeze       = "freeze"
	StreamStepUnfreeze     = "unfreeze"
	StreamStepCloseStreams = "close_streams"
)

// StreamStep is one step of a streamline change set. Kind decides which fields are sent.
type StreamStep struct {
	Kind          string
	UserID        string
	UserIDs       []string
	SponsorID     *string // nil means no sponsor
	OwnerID       *string // set_owner: nil means no owner. open_streams needs one.
	StreamID      uint32
	StreamIDs     []uint32
	FirstStreamID uint32
	Count         uint32
	EnrolledAt    int64
	CreatedAt     int64
}

// MarshalJSON writes the fields the step's kind takes, null ones included.
func (s StreamStep) MarshalJSON() ([]byte, error) {
	fields := map[string]any{"kind": s.Kind}
	switch s.Kind {
	case StreamStepOpenStreams:
		fields["first_stream_id"] = s.FirstStreamID
		fields["count"] = s.Count
		fields["owner_id"] = s.OwnerID
		fields["created_at"] = s.CreatedAt
	case StreamStepJoin:
		fields["user_id"] = s.UserID
		fields["stream_id"] = s.StreamID
		fields["sponsor_id"] = s.SponsorID
		fields["enrolled_at"] = s.EnrolledAt
	case StreamStepLeave:
		fields["user_id"] = s.UserID
	case StreamStepSetSponsor:
		fields["user_ids"] = nonNilList(s.UserIDs)
		fields["sponsor_id"] = s.SponsorID
	case StreamStepSetOwner:
		fields["stream_ids"] = nonNilList(s.StreamIDs)
		fields["owner_id"] = s.OwnerID
	case StreamStepFreeze, StreamStepUnfreeze, StreamStepCloseStreams:
		fields["stream_ids"] = nonNilList(s.StreamIDs)
	default:
		return nil, fmt.Errorf("stream step kind %q is unknown", s.Kind)
	}
	return json.Marshal(fields)
}

// nonNilList returns list, or an empty slice when list is nil.
func nonNilList[T any](list []T) []T {
	if list == nil {
		return []T{}
	}
	return list
}

// StreamlineView describes some of a streamline's people.
type StreamlineView struct {
	NextStreamID uint32
	MemberCount  int
	People       []StreamlinePerson
}

// StreamlinePerson is one person in a StreamlineView.
type StreamlinePerson struct {
	UserID    string
	SponsorID *string
	Recruits  []string // nil when the caller did not ask for recruits
	Streams   []StreamSeat
}

// StreamSeat is one stream a person sits in.
type StreamSeat struct {
	ID          uint32
	Owned       bool
	Frozen      bool
	CreatedAt   int64
	MemberCount int
}

// StreamlineState is a whole streamline.
type StreamlineState struct {
	NextStreamID uint32
	Streams      []StreamState
	Sponsors     []StreamlineSponsor
}

// StreamState is one stream, with its people from the top down.
type StreamState struct {
	ID        uint32
	OwnerID   *string
	Frozen    bool
	CreatedAt int64
	People    []StreamPerson
}

// StreamPerson is one person's seat in a stream.
type StreamPerson struct {
	UserID     string
	EnrolledAt int64
}

// StreamlineSponsor is one person's true sponsor.
type StreamlineSponsor struct {
	UserID    string
	SponsorID string
}

// StreamlineEngine is what builds, changes and reads a streamline made without settings.
type StreamlineEngine interface {
	CreateEmptyStreamline(ctx context.Context, structure string) error
	CheckStreamChange(ctx context.Context, structure string, steps []StreamStep) error
	ApplyStreamChange(ctx context.Context, structure string, steps []StreamStep, eventID string) error
	GetStreamlineView(ctx context.Context, structure string, userIDs []string, includeRecruits bool) (*StreamlineView, error)
	GetStreamline(ctx context.Context, structure string) (*StreamlineState, error)
	DropStructure(ctx context.Context, structure string) (bool, error)
	TakeSnapshot(ctx context.Context, structure string) (*SnapshotResultDTO, error)
	RestoreSnapshot(ctx context.Context, structure string, format int, treeType string, data json.RawMessage) error
}

var _ StreamlineEngine = (*EngineClient)(nil)

// nullableKey is a response key that may be null and may not be absent.
type nullableKey[T any] struct {
	sent  bool
	value *T
}

// UnmarshalJSON records that the key was sent, and its value unless that is null.
func (k *nullableKey[T]) UnmarshalJSON(data []byte) error {
	k.sent = true
	return json.Unmarshal(data, &k.value)
}

// A nil pointer in these wire types is an absent or null key.
type streamlineViewWire struct {
	NextStreamID *uint32                 `json:"next_stream_id"`
	MemberCount  *int                    `json:"member_count"`
	People       *[]streamlinePersonWire `json:"people"`
}

type streamlinePersonWire struct {
	UserID    *string               `json:"user_id"`
	SponsorID nullableKey[string]   `json:"sponsor_id"`
	Recruits  nullableKey[[]string] `json:"recruits"`
	Streams   *[]streamSeatWire     `json:"streams"`
}

type streamSeatWire struct {
	ID          *uint32 `json:"id"`
	Owned       *bool   `json:"owned"`
	Frozen      *bool   `json:"frozen"`
	CreatedAt   *int64  `json:"created_at"`
	MemberCount *int    `json:"member_count"`
}

type streamlineStateWire struct {
	NextStreamID *uint32                  `json:"next_stream_id"`
	Streams      *[]streamStateWire       `json:"streams"`
	Sponsors     *[]streamlineSponsorWire `json:"sponsors"`
}

type streamStateWire struct {
	ID        *uint32             `json:"id"`
	OwnerID   nullableKey[string] `json:"owner_id"`
	Frozen    *bool               `json:"frozen"`
	CreatedAt *int64              `json:"created_at"`
	People    *[]streamPersonWire `json:"people"`
}

type streamPersonWire struct {
	UserID     *string `json:"user_id"`
	EnrolledAt *int64  `json:"enrolled_at"`
}

type streamlineSponsorWire struct {
	UserID    *string `json:"user_id"`
	SponsorID *string `json:"sponsor_id"`
}

// wireKey is one response key, and whether it arrived with a value the caller can use.
type wireKey struct {
	name string
	sent bool
}

// requireKeys refuses the first key that is absent, or null where a value is needed.
func requireKeys(where string, keys ...wireKey) error {
	for _, k := range keys {
		if !k.sent {
			return fmt.Errorf("%s has no value for %q", where, k.name)
		}
	}
	return nil
}

// CreateEmptyStreamline creates a streamline with no streams and no settings.
func (c *EngineClient) CreateEmptyStreamline(ctx context.Context, structure string) error {
	_, err := c.call(ctx, "create_streamline", map[string]string{"structure": structure})
	return err
}

// CheckStreamChange asks whether ApplyStreamChange would accept steps, changing nothing.
func (c *EngineClient) CheckStreamChange(ctx context.Context, structure string, steps []StreamStep) error {
	return c.streamChange(ctx, "check_stream_change", "checked", map[string]any{
		"structure": structure,
		"steps":     nonNilList(steps),
	})
}

// ApplyStreamChange applies steps whole, or returns the engine's refusal.
func (c *EngineClient) ApplyStreamChange(ctx context.Context, structure string, steps []StreamStep, eventID string) error {
	return c.streamChange(ctx, "apply_stream_change", "applied", map[string]any{
		"structure": structure,
		"steps":     nonNilList(steps),
		"event_id":  eventID,
	})
}

// streamChange sends one change op and requires a true answer.
func (c *EngineClient) streamChange(ctx context.Context, op, answer string, params map[string]any) error {
	got, err := callInto[map[string]any](c, ctx, op, params)
	if err != nil {
		return err
	}
	if got[answer] != true {
		return fmt.Errorf("%s: response %q is not true", op, answer)
	}
	return nil
}

// GetStreamlineView describes each of userIDs who is in the structure, in the order given.
func (c *EngineClient) GetStreamlineView(ctx context.Context, structure string, userIDs []string, includeRecruits bool) (*StreamlineView, error) {
	const op = "get_streamline_view"
	w, err := callInto[streamlineViewWire](c, ctx, op, map[string]any{
		"structure":        structure,
		"user_ids":         nonNilList(userIDs),
		"include_recruits": includeRecruits,
	})
	if err != nil {
		return nil, err
	}
	if err := requireKeys(op+": response",
		wireKey{"next_stream_id", w.NextStreamID != nil},
		wireKey{"member_count", w.MemberCount != nil},
		wireKey{"people", w.People != nil},
	); err != nil {
		return nil, err
	}
	out := &StreamlineView{NextStreamID: *w.NextStreamID, MemberCount: *w.MemberCount, People: make([]StreamlinePerson, 0, len(*w.People))}
	for i, p := range *w.People {
		person, err := p.person(fmt.Sprintf("%s: people entry %d", op, i), includeRecruits)
		if err != nil {
			return nil, err
		}
		out.People = append(out.People, person)
	}
	return out, nil
}

// person checks one decoded people entry and returns it.
func (p streamlinePersonWire) person(where string, includeRecruits bool) (StreamlinePerson, error) {
	if err := requireKeys(where,
		wireKey{"user_id", p.UserID != nil},
		wireKey{"sponsor_id", p.SponsorID.sent},
		wireKey{"recruits", p.Recruits.sent && (p.Recruits.value != nil || !includeRecruits)},
		wireKey{"streams", p.Streams != nil},
	); err != nil {
		return StreamlinePerson{}, err
	}
	out := StreamlinePerson{UserID: *p.UserID, SponsorID: p.SponsorID.value, Streams: make([]StreamSeat, 0, len(*p.Streams))}
	if includeRecruits {
		out.Recruits = *p.Recruits.value
	}
	for i, s := range *p.Streams {
		if err := requireKeys(fmt.Sprintf("%s stream %d", where, i),
			wireKey{"id", s.ID != nil},
			wireKey{"owned", s.Owned != nil},
			wireKey{"frozen", s.Frozen != nil},
			wireKey{"created_at", s.CreatedAt != nil},
			wireKey{"member_count", s.MemberCount != nil},
		); err != nil {
			return StreamlinePerson{}, err
		}
		out.Streams = append(out.Streams, StreamSeat{ID: *s.ID, Owned: *s.Owned, Frozen: *s.Frozen, CreatedAt: *s.CreatedAt, MemberCount: *s.MemberCount})
	}
	return out, nil
}

// GetStreamline reads the whole structure.
func (c *EngineClient) GetStreamline(ctx context.Context, structure string) (*StreamlineState, error) {
	const op = "get_streamline"
	w, err := callInto[streamlineStateWire](c, ctx, op, map[string]string{"structure": structure})
	if err != nil {
		return nil, err
	}
	if err := requireKeys(op+": response",
		wireKey{"next_stream_id", w.NextStreamID != nil},
		wireKey{"streams", w.Streams != nil},
		wireKey{"sponsors", w.Sponsors != nil},
	); err != nil {
		return nil, err
	}
	out := &StreamlineState{
		NextStreamID: *w.NextStreamID,
		Streams:      make([]StreamState, 0, len(*w.Streams)),
		Sponsors:     make([]StreamlineSponsor, 0, len(*w.Sponsors)),
	}
	for i, s := range *w.Streams {
		stream, err := s.stream(fmt.Sprintf("%s: streams entry %d", op, i))
		if err != nil {
			return nil, err
		}
		out.Streams = append(out.Streams, stream)
	}
	for i, s := range *w.Sponsors {
		if err := requireKeys(fmt.Sprintf("%s: sponsors entry %d", op, i),
			wireKey{"user_id", s.UserID != nil},
			wireKey{"sponsor_id", s.SponsorID != nil},
		); err != nil {
			return nil, err
		}
		out.Sponsors = append(out.Sponsors, StreamlineSponsor{UserID: *s.UserID, SponsorID: *s.SponsorID})
	}
	return out, nil
}

// stream checks one decoded streams entry and returns it.
func (s streamStateWire) stream(where string) (StreamState, error) {
	if err := requireKeys(where,
		wireKey{"id", s.ID != nil},
		wireKey{"owner_id", s.OwnerID.sent},
		wireKey{"frozen", s.Frozen != nil},
		wireKey{"created_at", s.CreatedAt != nil},
		wireKey{"people", s.People != nil},
	); err != nil {
		return StreamState{}, err
	}
	out := StreamState{ID: *s.ID, OwnerID: s.OwnerID.value, Frozen: *s.Frozen, CreatedAt: *s.CreatedAt, People: make([]StreamPerson, 0, len(*s.People))}
	for i, p := range *s.People {
		if err := requireKeys(fmt.Sprintf("%s person %d", where, i),
			wireKey{"user_id", p.UserID != nil},
			wireKey{"enrolled_at", p.EnrolledAt != nil},
		); err != nil {
			return StreamState{}, err
		}
		out.People = append(out.People, StreamPerson{UserID: *p.UserID, EnrolledAt: *p.EnrolledAt})
	}
	return out, nil
}
