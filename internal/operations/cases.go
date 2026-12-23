package operations

import (
	"errors"
	"fmt"
	"time"
)

// CaseKind says what opened a case.
type CaseKind string

const (
	// CaseTank is a person waiting in a tree's holding tank.
	CaseTank CaseKind = "tank"
	// CaseRefusedPlacement is a person whose placement was refused.
	CaseRefusedPlacement CaseKind = "refused_placement"
)

// CaseOutcome says how a case ended.
type CaseOutcome string

const (
	// CasePlaced means the person was placed in the tree.
	CasePlaced CaseOutcome = "placed"
	// CaseDropped means the person was dropped from the holding tank.
	CaseDropped CaseOutcome = "dropped"
	// CaseWithdrawn means an admin withdrew the case.
	CaseWithdrawn CaseOutcome = "withdrawn"
)

// CaseEntryKind says what one entry in a case's history records.
type CaseEntryKind string

const (
	// EntryTanked records that the person was sent to the holding tank.
	EntryTanked CaseEntryKind = "tanked"
	// EntryRefused records that a placement was refused.
	EntryRefused CaseEntryKind = "refused"
	// EntryPlaced records that the person was placed.
	EntryPlaced CaseEntryKind = "placed"
	// EntryDropped records that the person was dropped from the holding tank.
	EntryDropped CaseEntryKind = "dropped"
	// EntryUndone records that the event which closed the case was rejected.
	EntryUndone CaseEntryKind = "undone"
	// EntryWithdrawn records that an admin withdrew the case.
	EntryWithdrawn CaseEntryKind = "withdrawn"
)

// CasePermissionWithdraw is the permission a withdrawal records.
const CasePermissionWithdraw = "cases.withdraw"

// CaseActor is who asked for a change.
type CaseActor struct {
	Type       string
	ID         string
	Verified   bool
	Permission string
	RequestID  string
}

// CaseNotice is one fact about a person's wait for a place in a tree.
type CaseNotice struct {
	Kind          CaseEntryKind // Handle takes any kind but EntryWithdrawn
	TreeID        string
	UserID        string    // empty for EntryUndone
	SponsorID     string    // the sponsor the fact names, or empty
	Code          string    // empty unless a placement was refused
	EnrolledAt    time.Time // set for EntryTanked and EntryRefused
	Since         time.Time // when the wait started, for EntryTanked and EntryRefused
	Actor         *CaseActor
	Reason        string
	EventID       string
	EventPosition int64
	EventAt       time.Time
	UndoneEventID string // the rejected event, for EntryUndone
}

// Case is one person's wait for a place in one tree.
type Case struct {
	ID              string
	Kind            CaseKind
	TreeID          string
	UserID          string
	SponsorID       string // empty when none is recorded
	EnrolledAt      time.Time
	Code            string // the last refusal's code, or empty
	OpenedAt        time.Time
	OpenedByEventID string
	ClosedAt        time.Time // zero while the case is open
	ClosedByEventID string    // empty while the case is open, and when it was withdrawn
	Outcome         CaseOutcome
	SponsorWaiting  bool // a sponsor other than the person has an open case in the same tree
}

// CaseEntry is one line of a case's history.
type CaseEntry struct {
	Kind       CaseEntryKind
	EventID    string // empty for EntryWithdrawn
	HappenedAt time.Time
	SponsorID  string
	Code       string
	Actor      *CaseActor // nil when the event records nobody
	Reason     string
}

// CaseFilter narrows a list of open cases. An empty field matches every case.
type CaseFilter struct {
	TreeID          string
	OpenedByEventID string
}

// ErrCaseNotFound means no case has the ID asked for. Use errors.Is to check
// for this error.
var ErrCaseNotFound = errors.New("no case has this ID")

// CaseNotWithdrawableError reports a case that cannot be withdrawn as it is.
type CaseNotWithdrawableError struct {
	CaseID  string
	Kind    CaseKind
	Outcome CaseOutcome // empty while the case is open
}

// Error says what the case's kind or outcome was.
func (e *CaseNotWithdrawableError) Error() string {
	if e.Outcome != "" {
		return fmt.Sprintf("the case is closed as %s", e.Outcome)
	}
	return fmt.Sprintf("the case is a %s case, and only a %s case can be withdrawn", e.Kind, CaseRefusedPlacement)
}
