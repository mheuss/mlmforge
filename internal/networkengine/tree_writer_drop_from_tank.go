package networkengine

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/mlmforge/mlmforge/internal/platform"
)

// TankDropRequest asks for one user's active holding-tank entry to be dropped.
type TankDropRequest struct {
	TreeID string
	UserID string
	Actor  Actor
	Reason string // required
}

// DropFromTank appends a tree.tank_entry_dropped for a user with an active
// holding-tank entry, and projects it.
func (w *TreeWriter) DropFromTank(ctx context.Context, r TankDropRequest) (WriteResult, error) {
	meta, err := newTreeEventMetadata(r.Actor, r.Reason)
	if err != nil {
		return WriteResult{}, err
	}
	treeID, err := nonNilRequestID("tree_id", r.TreeID)
	if err != nil {
		return WriteResult{}, err
	}
	userID, err := requestID("user_id", r.UserID)
	if err != nil {
		return WriteResult{}, err
	}
	tree, user := treeID.String(), userID.String()
	stream := TreeStreamName(tree)
	if _, err := requiredReason(fmt.Sprintf("drop %s from the holding tank of tree %s", user, tree), r.Reason); err != nil {
		return WriteResult{}, err
	}
	shape, found, err := w.readShape(ctx, stream)
	if err != nil {
		return WriteResult{}, err
	}
	if !found {
		return WriteResult{}, refusedAs(RefusalTreeNotFound,
			fmt.Errorf("drop %s from the holding tank of tree %s: stream %s has no events", user, tree, stream))
	}
	if shape.treeType != treeTypeMatrix {
		return WriteResult{}, refusedAs(RefusalWrongTreeType, fmt.Errorf(
			"drop %s from the holding tank of tree %s: stream %s records tree type %s at version 1, and a drop from the holding tank takes a matrix tree",
			user, tree, stream, shape.treeType))
	}
	payload := TankEntryDroppedPayload{TreeID: tree, UserID: user}
	if err := checkTankEntryDroppedIDs(payload); err != nil {
		return WriteResult{}, refusedAs(RefusalInvalidRequest, err)
	}
	return w.write(ctx, writeSpec{
		treeID: treeID,
		shape:  shape,
		plan: func(ctx context.Context, _ treeShape) (platform.NewEvent, writeCheck, error) {
			return w.planDrop(ctx, payload, meta)
		},
	})
}

// planDrop returns the event that drops payload's user from the holding tank
// at the writer's current time, and a check that always passes.
func (w *TreeWriter) planDrop(ctx context.Context, payload TankEntryDroppedPayload, meta json.RawMessage) (platform.NewEvent, writeCheck, error) {
	refused := func(err error) error {
		return fmt.Errorf("plan the drop of %s from the holding tank of tree %s: %w; nothing was appended",
			payload.UserID, payload.TreeID, err)
	}
	held, err := w.store.InHoldingTank(ctx, payload.TreeID, payload.UserID)
	if err != nil {
		return platform.NewEvent{}, nil, refused(fmt.Errorf("read the holding-tank entry: %w", err))
	}
	if !held {
		return platform.NewEvent{}, nil, refused(&PolicyRefusal{Code: policyCodeUserNotInHoldingTank,
			Message: fmt.Sprintf("user %s has no active holding-tank entry", payload.UserID)})
	}
	payload.DroppedAt = w.now().UTC()
	if err := checkTankEntryDroppedShape(payload); err != nil {
		return platform.NewEvent{}, nil, refused(err)
	}
	event, err := newTreeEvent(EventTypeTankEntryDropped, payload, meta)
	return event, func(context.Context) error { return nil }, err
}
