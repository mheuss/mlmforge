package networkengine

import (
	"context"
	"fmt"
	"slices"
)

// StoredStreamline is what the store holds for one streamline.
type StoredStreamline struct {
	StructureID string
	Versions    TreeVersions
	Rows        *StreamlineRows // nil when the store holds none
}

// StreamlinePlace is where one person is in one streamline.
type StreamlinePlace struct {
	UserID    string
	SponsorID *string  // nil when the person has no sponsor
	SitsIn    []uint32 // stream IDs, lowest first
	Owns      []uint32 // stream IDs, lowest first
}

// StreamlineNotFoundError reports a streamline with no saved events and no
// stored rows.
type StreamlineNotFoundError struct {
	StructureID string
}

func (e *StreamlineNotFoundError) Error() string {
	return fmt.Sprintf("streamline %s does not exist: it has no saved events and no stored rows", e.StructureID)
}

// PersonNotInStreamlineError reports a person the stored streamline does not hold.
type PersonNotInStreamlineError struct {
	StructureID string
	UserID      string
	Versions    TreeVersions
}

func (e *PersonNotInStreamlineError) Error() string {
	msg := fmt.Sprintf("person %s is not in streamline %s at version %d", e.UserID, e.StructureID, e.Versions.Stored)
	if note := e.Versions.Note(); note != "" {
		msg += "; " + note
	}
	return msg
}

// StreamNotInStreamlineError reports a stream the stored streamline does not
// hold open.
type StreamNotInStreamlineError struct {
	StructureID string
	StreamID    uint32
	Versions    TreeVersions
}

func (e *StreamNotInStreamlineError) Error() string {
	msg := fmt.Sprintf("streamline %s has no open stream %d at version %d", e.StructureID, e.StreamID, e.Versions.Stored)
	if note := e.Versions.Note(); note != "" {
		msg += "; " + note
	}
	return msg
}

type streamlineReader interface {
	ProjectedRows(ctx context.Context, structureID string) (version int64, rows *StreamlineRows, err error)
}

// LookUpStreamline returns what the store holds for one streamline.
func LookUpStreamline(ctx context.Context, events lastEventReader, store streamlineReader, structureID string) (StoredStreamline, error) {
	structure, err := parseRequestID("structure_id", structureID)
	if err != nil {
		return StoredStreamline{}, err
	}
	id := structure.String()

	// The stored rows come first. In the other order, an event saved between
	// the two reads and not yet stored would go unseen.
	version, rows, err := store.ProjectedRows(ctx, id)
	if err != nil {
		return StoredStreamline{}, fmt.Errorf("read the stored rows of streamline %s: %w", id, err)
	}
	last, err := events.ReadLastEvent(ctx, StreamlineStreamName(id))
	if err != nil {
		return StoredStreamline{}, fmt.Errorf("read the last saved event of streamline %s: %w", id, err)
	}
	if rows == nil && last == nil {
		return StoredStreamline{}, &StreamlineNotFoundError{StructureID: id}
	}
	stored := StoredStreamline{StructureID: id, Versions: TreeVersions{Stored: version, noun: streamlineNoun}, Rows: rows}
	if last != nil {
		stored.Versions.Last = last.Version
	}
	return stored, nil
}

// Place returns where one person is in the stored streamline.
func (s StoredStreamline) Place(userID string) (StreamlinePlace, error) {
	user, err := parseRequestID("user_id", userID)
	if err != nil {
		return StreamlinePlace{}, err
	}
	place := StreamlinePlace{UserID: user.String()}
	absent := &PersonNotInStreamlineError{StructureID: s.StructureID, UserID: place.UserID, Versions: s.Versions}
	if s.Rows == nil {
		return StreamlinePlace{}, absent
	}
	for _, stream := range s.Rows.Streams {
		if slices.ContainsFunc(stream.People, func(p StreamPerson) bool { return p.UserID == place.UserID }) {
			place.SitsIn = append(place.SitsIn, stream.ID)
		}
		if stream.OwnerID != nil && *stream.OwnerID == place.UserID {
			place.Owns = append(place.Owns, stream.ID)
		}
	}
	at := slices.IndexFunc(s.Rows.Members, func(m StreamlineMember) bool { return m.UserID == place.UserID })
	switch {
	case at >= 0:
		place.SponsorID = s.Rows.Members[at].SponsorID
		return place, nil
	case len(place.SitsIn) > 0:
		return StreamlinePlace{}, s.seatWithNoMember(place.UserID, place.SitsIn[0])
	default:
		return StreamlinePlace{}, absent
	}
}

// seatWithNoMember reports a seat whose person has no member row.
func (s StoredStreamline) seatWithNoMember(userID string, streamID uint32) error {
	return fmt.Errorf("%s has a seat in stream %d of streamline %s, and the stored rows hold no member with that ID",
		userID, streamID, s.StructureID)
}

// Stream returns one open stream, and its people with their sponsors from the
// top down.
func (s StoredStreamline) Stream(id uint32) (StreamState, []StreamlineMember, error) {
	at := -1
	if s.Rows != nil {
		at = slices.IndexFunc(s.Rows.Streams, func(stream StreamState) bool { return stream.ID == id })
	}
	if at < 0 {
		return StreamState{}, nil, &StreamNotInStreamlineError{StructureID: s.StructureID, StreamID: id, Versions: s.Versions}
	}
	members := make(map[string]StreamlineMember, len(s.Rows.Members))
	for _, member := range s.Rows.Members {
		members[member.UserID] = member
	}
	stream := s.Rows.Streams[at]
	people := make([]StreamlineMember, len(stream.People))
	for i, person := range stream.People {
		member, found := members[person.UserID]
		if !found {
			return StreamState{}, nil, s.seatWithNoMember(person.UserID, id)
		}
		people[i] = member
	}
	return stream, people, nil
}
