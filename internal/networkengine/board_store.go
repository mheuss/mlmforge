package networkengine

import (
	"context"
	"time"
)

// BoardPlanRows is what the store holds for one board plan now.
type BoardPlanRows struct {
	Settings     boardPlanSettings // FirstBoardID is empty
	NextBoardSeq int64
	Boards       []BoardState  // oldest first, each with its people in seat order
	Members      []BoardMember // in user ID order
}

// BoardMember is one person in a board plan.
type BoardMember struct {
	UserID    string
	SponsorID *string // nil when none was recorded
}

// state returns the boards the rows describe.
func (r *BoardPlanRows) state() *BoardPlanState {
	return &BoardPlanState{Width: r.Settings.Width, Height: r.Settings.Height, NextBoardSeq: r.NextBoardSeq, Boards: r.Boards}
}

// storedBoardChange is a board.changed event, ready to store.
type storedBoardChange struct {
	version   int64
	eventID   string
	at        time.Time
	operation string
	change    BoardChange
}

// BoardStore holds the rows projected from board plan events.
type BoardStore interface {
	// ProjectedVersion returns the stream version the plan's rows reflect. found
	// is false when it has no board_plans row.
	ProjectedVersion(ctx context.Context, structureID string) (version int64, found bool, err error)

	// ProjectedRows returns the plan's projected version and its rows, read
	// together. rows is nil when it has no board_plans row.
	ProjectedRows(ctx context.Context, structureID string) (version int64, rows *BoardPlanRows, err error)

	// CountMembers returns how many people are in the plan.
	CountMembers(ctx context.Context, structureID string) (int, error)

	// ProjectCreated stores the plan and the first board that the created event
	// at version 1 records. It changes nothing when the plan is already stored.
	ProjectCreated(ctx context.Context, structureID string, settings boardPlanSettings) error

	// ProjectChange stores what a changed event does, and records its version as
	// the projected version. All of it lands or none of it does. It changes
	// nothing when that version is already projected, and refuses one that skips a
	// version.
	ProjectChange(ctx context.Context, structureID string, c storedBoardChange) error

	// ProjectRejection records eventVersion, a rejection's version, as the
	// projected version. It changes nothing when that version is already projected.
	ProjectRejection(ctx context.Context, structureID string, eventVersion int64) error

	// SavedCycles returns the cycles with a change time from from up to, but not
	// including, to. They are in the order they happened.
	SavedCycles(ctx context.Context, structureID string, from, to time.Time) ([]SavedBoardCycle, error)

	// SponsorLines returns the lines of a board plan's people in their sponsor tree, for one change.
	SponsorLines(structureID, sponsorTreeID string) SponsorLines
}
