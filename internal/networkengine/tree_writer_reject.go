package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/mlmforge/mlmforge/internal/platform"
)

// rejectionPayload decodes a rejection's payload.
func rejectionPayload(event platform.Event) (EventRejectedPayload, error) {
	var p EventRejectedPayload
	if err := json.Unmarshal(event.Payload, &p); err != nil {
		return EventRejectedPayload{}, fmt.Errorf("unmarshal event_rejected payload of event %s: %w", event.ID, err)
	}
	return p, nil
}

// rejectionRefusalCodes are the engine and policy codes that count as evidence
// that an event cannot apply.
var rejectionRefusalCodes = map[string]bool{
	"POSITION_OCCUPIED":         true,
	"INVALID_POSITION":          true,
	"HAS_CHILDREN":              true,
	"CANNOT_REMOVE_ROOT":        true,
	"TREE_EMPTY":                true,
	"SPONSOR_NOT_FOUND":         true,
	"SUBTREE_FULL":              true,
	"SPONSORLESS_WITH_RECRUITS": true,
	"SPONSOR_CYCLE":             true,
	"NIL_USER_ID":               true,

	engineCodeChangeStepRefused:       true,
	engineCodeChangeFinalStateRefused: true,
	engineCodeSponsorlessNonRoot:      true,

	policyCodePositionRequired:  true,
	policyCodeUserInHoldingTank: true,
}

// rejectionSentinels are the errors that count as evidence that an event
// cannot apply.
var rejectionSentinels = []error{
	ErrReplayedPlacement, ErrActiveUserConflict, ErrSlotConflict, ErrRootConflict, ErrUnprojectableEvent,
	ErrNoActiveTankEntry,
}

// cannotApply reports whether a failed retry of last shows that last cannot
// apply.
func (k treeKind) cannotApply(ctx context.Context, tree string, shape treeShape, last platform.Event, retryErr error) (bool, error) {
	var replay *TreeReplayError
	if errors.As(retryErr, &replay) && replayRefusedPlacement(replay, last) {
		return true, nil
	}
	var failed *CatchUpFailedError
	if errors.As(retryErr, &failed) {
		if !sameUUID(failed.EventID, last.ID) {
			return false, nil
		}
		for _, sentinel := range rejectionSentinels {
			if errors.Is(failed.Err, sentinel) {
				return true, nil
			}
		}
		return refusalIsEvidence(failed.Err), nil
	}
	var rejected *TreeLoadRejectedError
	if !errors.As(retryErr, &rejected) || rejected.Kind != TreeLoadDataInvalid {
		return false, nil
	}
	return k.stuckRowStopsTheLoad(ctx, tree, shape, last.ID)
}

// refusalIsEvidence reports whether err carries an engine or policy refusal
// whose code is in rejectionRefusalCodes.
func refusalIsEvidence(err error) bool {
	var engineErr *EngineError
	if errors.As(err, &engineErr) {
		return rejectionRefusalCodes[engineErr.Code]
	}
	var policyErr *PolicyRefusal
	return errors.As(err, &policyErr) && rejectionRefusalCodes[policyErr.Code]
}

// stuckRowStopsTheLoad reports whether the tree holds an active row carrying
// eventID, and its other active rows pass the load's preflight without it.
func (k treeKind) stuckRowStopsTheLoad(ctx context.Context, tree string, shape treeShape, eventID string) (bool, error) {
	rows, err := k.store.GetByTreeDepthOrdered(ctx, tree)
	if err != nil {
		return false, fmt.Errorf("read the active rows of tree %s to preflight them without event %s's row: %w", tree, eventID, err)
	}
	remaining := make([]TreeNodeRow, 0, len(rows))
	held := false
	for _, row := range rows {
		if sameUUID(row.ID, eventID) {
			held = true
			continue
		}
		remaining = append(remaining, row)
	}
	if !held {
		return false, nil
	}
	return preflight(tree, shape.treeType, shape.config(), remaining) == nil, nil
}

// replayRefusedPlacement reports whether e is replay refusing last, a
// node_placed, with a code in rejectionRefusalCodes.
func replayRefusedPlacement(e *TreeReplayError, last platform.Event) bool {
	if e.Stage != TreeReplayStageReplay || last.Type != EventTypeNodePlaced {
		return false
	}
	if e.FailedVersion != last.Version || !sameUUID(e.FailedEventID, last.ID) {
		return false
	}
	var engineErr *EngineError
	return errors.As(e.Err, &engineErr) && rejectionRefusalCodes[engineErr.Code]
}

// RejectRequest names the tree event to reject and why.
type RejectRequest struct {
	TreeID  string
	EventID string
	Actor   Actor
	Reason  string // required
}

// RejectOutcome names what a Reject did.
type RejectOutcome string

const (
	// RejectOutcomeRejected appended a rejection.
	RejectOutcomeRejected RejectOutcome = "rejected"
	// RejectOutcomeResumed projected a rejection already in the stream.
	RejectOutcomeResumed RejectOutcome = "resumed"
	// RejectOutcomeAlreadyApplied found the rejection already projected.
	RejectOutcomeAlreadyApplied RejectOutcome = "already_applied"
)

// RejectResult describes one Reject.
type RejectResult struct {
	Stream          string
	Outcome         RejectOutcome
	RejectedEventID string                 // the event the rejection names
	RejectedVersion int64                  // that event's version
	RetryErr        error                  // what the retry returned, when it failed
	EventID         string                 // the rejection's ID, once appended or found
	Version         int64                  // the rejection's version
	ProjectionErr   error                  // any failure projecting the rejection
	Observed        *ProjectionObservation // the projected version, re-read after a projection error
	Warnings        []string               // what a fallback during the retry's load observed, in order
	ReleaseErr      error                  // the unlock failed
}

// Reject appends a rejection of the stream's last event, or projects one
// already there, under the tree's lock.
func (w *TreeWriter) Reject(ctx context.Context, r RejectRequest) (result RejectResult, err error) {
	meta, err := newTreeEventMetadata(r.Actor, "")
	if err != nil {
		return result, err
	}
	treeID, err := requestID("tree_id", r.TreeID)
	if err != nil {
		return result, err
	}
	eventID, err := requestID("event_id", r.EventID)
	if err != nil {
		return result, err
	}
	tree := treeID.String()
	stream := TreeStreamName(tree)
	result.Stream = stream
	reason, err := requiredReason(fmt.Sprintf("reject event %s in tree %s", eventID, tree), r.Reason)
	if err != nil {
		return result, err
	}
	shape, found, err := w.readShape(ctx, stream)
	if err != nil {
		return result, err
	}
	if !found {
		return result, refusedAs(RefusalTreeNotFound,
			fmt.Errorf("reject event %s in tree %s: stream %s has no events", eventID, tree, stream))
	}

	return w.reject(ctx, structureReject[treeShape]{
		id: treeID, eventID: eventID, shape: shape,
		build: func(last platform.Event) (platform.NewEvent, error) {
			return newTreeEvent(EventTypeEventRejected, EventRejectedPayload{
				TreeID: tree, RejectedEventID: last.ID, RejectedVersion: last.Version, RejectedType: last.Type, Reason: reason,
			}, meta)
		},
	})
}
