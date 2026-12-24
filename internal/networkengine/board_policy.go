package networkengine

import (
	"context"
	"errors"
	"fmt"
)

// The ways a board plan can choose a board for a person.
const (
	ReEntryBottom       = "bottom"
	ReEntrySponsorBoard = "sponsor_board"
)

// BoardSettings are the seating settings a board plan was created with.
type BoardSettings struct {
	ReEntryEnabled  bool
	ReEntryPosition string
	MaxCascadeDepth uint32
}

// SeatChooser picks the board a person sits on next.
type SeatChooser interface {
	// Prepare reads what seating people will need, for all of them at once.
	Prepare(ctx context.Context, people []string, lines SponsorLines) error
	// ChooseBoard returns nil when no board has an open seat for person.
	ChooseBoard(ctx context.Context, person string, boards *boardDraft, lines SponsorLines) (*draftBoard, error)
}

// BoardPolicy is one set of board plan rules.
type BoardPolicy struct {
	Name  string
	Seats SeatChooser
	// Split shares out everyone below the top person of a full board. It returns width lists, in the order the new boards are numbered.
	Split func(people []string, width int) [][]string
	// ReturnAfterCycle says whether a cycled person is seated again in the same change.
	ReturnAfterCycle bool
	// MaxCascadeDepth is how many cycles deep one chain can go.
	MaxCascadeDepth uint32
	// CheckDissolve refuses a dissolve when a structure holds this many boards.
	CheckDissolve func(boards int) error
	// AfterDissolve returns the people of a dissolved board to seat in the same change, in order.
	AfterDissolve func(former []string) []string
}

// resolveBoardPolicy returns the policy for a board plan's recorded settings.
func resolveBoardPolicy(s BoardSettings) (BoardPolicy, error) {
	policy := BoardPolicy{
		Name:             policyNameV1,
		Split:            splitUnderTheTop,
		ReturnAfterCycle: s.ReEntryEnabled,
		MaxCascadeDepth:  s.MaxCascadeDepth,
		CheckDissolve:    keepTheLastBoard,
		AfterDissolve:    seatEveryone,
	}
	switch s.ReEntryPosition {
	case ReEntryBottom:
		policy.Seats = oldestBoard{}
	case ReEntrySponsorBoard:
		policy.Seats = sponsorBoard{}
	default:
		return BoardPolicy{}, fmt.Errorf("board settings: re-entry position %q is unknown", s.ReEntryPosition)
	}
	if s.MaxCascadeDepth == 0 {
		return BoardPolicy{}, errors.New("board settings: the cascade limit is 0")
	}
	return policy, nil
}
