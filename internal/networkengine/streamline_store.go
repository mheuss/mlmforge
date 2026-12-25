package networkengine

import (
	"context"
	"time"
)

// StreamlineRows is what the store holds for one streamline now.
type StreamlineRows struct {
	Settings     StreamlineSettings
	NextStreamID uint32
	Streams      []StreamState      // in ID order, each with its people from the top down
	Members      []StreamlineMember // in user ID order
}

// StreamlineMember is one person in a streamline.
type StreamlineMember struct {
	UserID    string
	SponsorID *string // nil when the person has no sponsor
}

// StreamlineStore holds the rows projected from streamline events.
type StreamlineStore interface {
	// ProjectedVersion returns the stream version the streamline's rows reflect.
	// found is false when it has no streamlines row.
	ProjectedVersion(ctx context.Context, structureID string) (version int64, found bool, err error)

	// ProjectedRows returns the streamline's projected version and its rows, read
	// together. rows is nil when it has no streamlines row.
	ProjectedRows(ctx context.Context, structureID string) (version int64, rows *StreamlineRows, err error)

	// CountMembers returns how many people are in the streamline.
	CountMembers(ctx context.Context, structureID string) (int, error)

	// ProjectCreated stores the streamline that the created event at version 1
	// records. It changes nothing when the streamline is already stored.
	ProjectCreated(ctx context.Context, structureID string, settings StreamlineSettings, createdAt time.Time) error

	// ProjectChange stores what the steps of the changed event at eventVersion do,
	// and records eventVersion as the projected version. All of it lands or none
	// of it does. It changes nothing when that version is already projected, and
	// refuses one that skips a version.
	ProjectChange(ctx context.Context, structureID string, steps []StreamStep, eventVersion int64) error

	// ProjectRejection records eventVersion, a rejection's version, as the
	// projected version. It changes nothing when that version is already projected.
	// It refuses a rejection of an event whose rows are stored.
	ProjectRejection(ctx context.Context, structureID string, eventVersion int64) error
}
