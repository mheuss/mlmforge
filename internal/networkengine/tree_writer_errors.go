package networkengine

import (
	"fmt"
	"time"
)

// appendConflictError reports an append refused on its expected version.
type appendConflictError struct {
	stream   string
	expected int64
	err      error
}

func (e *appendConflictError) Error() string {
	return fmt.Sprintf("append to stream %s at expected version %d was refused with a concurrency conflict",
		e.stream, e.expected)
}

func (e *appendConflictError) Unwrap() error { return e.err }

// CatchUpFailedError reports a redelivery of a stream's last event that
// returned an error.
type CatchUpFailedError struct {
	TreeID  string
	EventID string
	Version int64
	Type    string
	Err     error
	noun    structureNoun
}

func (e *CatchUpFailedError) Error() string {
	return fmt.Sprintf("redelivering event %s (%s) at version %d in stream %s returned: %v; nothing was appended",
		e.EventID, e.Type, e.Version, e.noun.stream(e.TreeID), e.Err)
}

func (e *CatchUpFailedError) Unwrap() error { return e.Err }

// AppendOutcomeUnknownError reports an append that returned an error, whose
// version could not be read or checked to learn whether it landed.
type AppendOutcomeUnknownError struct {
	Stream    string
	Version   int64
	EventID   string
	AppendErr error
	ReadErr   error
}

func (e *AppendOutcomeUnknownError) Error() string {
	return fmt.Sprintf("append of event %s to stream %s at version %d returned: %v; "+
		"reading version %d to confirm it returned: %v; whether the event was appended is unknown",
		e.EventID, e.Stream, e.Version, e.AppendErr, e.Version, e.ReadErr)
}

func (e *AppendOutcomeUnknownError) Unwrap() []error { return []error{e.AppendErr, e.ReadErr} }

// TreeLockWaitError reports a tree lock the writer waited for and did not
// acquire.
type TreeLockWaitError struct {
	TreeID string
	Waited time.Duration
	Err    error
	noun   structureNoun
}

func (e *TreeLockWaitError) Error() string {
	return fmt.Sprintf("waited %s for the lock on %s %s and did not acquire it; the locker returned: %v",
		e.Waited, e.noun, e.TreeID, e.Err)
}

func (e *TreeLockWaitError) Unwrap() error { return e.Err }

// ProjectionMissingError reports a tree with no projection row whose stream
// ends past version 1.
type ProjectionMissingError struct {
	TreeID      string
	LastVersion int64
	noun        structureNoun
}

func (e *ProjectionMissingError) Error() string {
	return fmt.Sprintf("%s %s has no projection row and stream %s ends at version %d; nothing was appended",
		e.noun, e.TreeID, e.noun.stream(e.TreeID), e.LastVersion)
}

// StreamMovedError reports a stream whose last version is neither the tree's
// projected version nor one past it. The stream can be ahead of that version or
// behind it. LoadedVersion is the projected version read. NoLoad is set when no
// load followed that read.
type StreamMovedError struct {
	TreeID        string
	LoadedVersion int64
	LastVersion   int64
	NoLoad        bool
	noun          structureNoun
}

func (e *StreamMovedError) Error() string {
	if e.NoLoad {
		return fmt.Sprintf("%s %s has projected version %d, and stream %s ends at version %d; nothing was appended",
			e.noun, e.TreeID, e.LoadedVersion, e.noun.stream(e.TreeID), e.LastVersion)
	}
	return fmt.Sprintf("%s %s had projected version %d before its load, and stream %s ends at version %d; nothing was appended",
		e.noun, e.TreeID, e.LoadedVersion, e.noun.stream(e.TreeID), e.LastVersion)
}

// RejectionPendingError reports a stream that ends with a rejection the store
// has not applied.
type RejectionPendingError struct {
	TreeID          string
	RejectionID     string
	Version         int64
	RejectedEventID string
	Projected       int64
	Found           bool  // the tree has a projection row
	LoadErr         error // the load's error, when the load also failed
	noun            structureNoun
}

func (e *RejectionPendingError) Error() string {
	seen := fmt.Sprintf("has projected version %d", e.Projected)
	if !e.Found {
		seen = "has no projection row"
	}
	again := fmt.Sprintf("Reject event %s again to project it", e.RejectedEventID)
	if e.noun == treeNoun || e.noun == streamlineNoun {
		again = fmt.Sprintf("Run mlmforge %[1]s reject-event --%[1]s-id %[2]s --event-id %[3]s --admin-id <uuid> --reason <text> again to project it",
			e.noun, e.TreeID, e.RejectedEventID)
	}
	msg := fmt.Sprintf("stream %s ends with rejection %s at version %d of event %s, and %s %s %s; nothing was appended. %s",
		e.noun.stream(e.TreeID), e.RejectionID, e.Version, e.RejectedEventID, e.noun, e.TreeID, seen, again)
	if e.LoadErr != nil {
		msg += ". The load before this check returned: " + e.LoadErr.Error()
	}
	return msg
}

func (e *RejectionPendingError) Unwrap() error { return e.LoadErr }
