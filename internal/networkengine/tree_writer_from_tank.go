package networkengine

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/platform"
)

// PlaceFromTankRequest asks for a user in the holding tank to go back into the
// tree. ParentID and Position are both given or both left out.
type PlaceFromTankRequest struct {
	TreeID   string
	UserID   string
	ParentID string
	Position *int
	// SkipWaitingSponsor climbs past every sponsor who is in the holding tank.
	SkipWaitingSponsor bool
	Actor              Actor
	Reason             string // optional
}

// PlaceFromTank appends a tree.node_placed for a user in the holding tank, with
// the sponsor the tree's policy chooses, and projects it.
func (w *TreeWriter) PlaceFromTank(ctx context.Context, r PlaceFromTankRequest) (WriteResult, error) {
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
	var parentID uuid.UUID
	var parent string
	if r.ParentID != "" {
		if parentID, err = requestID("parent_id", r.ParentID); err != nil {
			return WriteResult{}, err
		}
		parent = parentID.String()
	}
	tree, user := treeID.String(), userID.String()
	stream := TreeStreamName(tree)
	shape, found, err := w.readShape(ctx, stream)
	if err != nil {
		return WriteResult{}, err
	}
	if !found {
		return WriteResult{}, refusedAs(RefusalTreeNotFound,
			fmt.Errorf("place %s from the holding tank of tree %s: stream %s has no events", user, tree, stream))
	}
	if shape.treeType != treeTypeMatrix {
		return WriteResult{}, refusedAs(RefusalWrongTreeType, fmt.Errorf(
			"place %s from the holding tank of tree %s: stream %s records tree type %s at version 1, and a placement from the holding tank takes a matrix tree",
			user, tree, stream, shape.treeType))
	}
	if err := checkPlaceRequest(shape.treeType, tree, user, parent, r.Position); err != nil {
		return WriteResult{}, err
	}
	if parent != "" {
		if err := checkNodePlacedShape(NodePlacedPayload{TreeID: tree, UserID: user, ParentID: parent,
			Position: r.Position, TreeType: shape.treeType}); err != nil {
			return WriteResult{}, refusedAs(positionCode(shape.treeType, r.Position), err)
		}
	}
	for _, f := range []struct{ name, value string }{{"user_id", user}, {"parent_id", parent}} {
		if f.value == "" {
			continue
		}
		if err := checkCanonicalID("node_placed", tree, f.name, f.value, false); err != nil {
			return WriteResult{}, refusedAs(RefusalInvalidRequest, err)
		}
	}
	return w.write(ctx, writeSpec{
		treeID: treeID,
		shape:  shape,
		plan: func(ctx context.Context, shape treeShape) (platform.NewEvent, writeCheck, error) {
			return w.planFromTank(ctx, tree, shape, user, parent, r.Position, r.SkipWaitingSponsor, meta)
		},
		refusal: &refusalRecord{operation: RefusedPlaceFromTank, user: user, requestID: r.Actor.RequestID, meta: meta,
			enrollment: func(ctx context.Context) (string, time.Time, error) {
				return w.tankedEnrollment(ctx, tree, user)
			}},
	})
}

// planFromTank returns the event that places user from the holding tank of the
// loaded tree, and the check that it would apply.
func (w *TreeWriter) planFromTank(ctx context.Context, tree string, shape treeShape, user, parent string,
	position *int, skipWaitingSponsor bool, meta json.RawMessage) (platform.NewEvent, writeCheck, error) {
	refused := func(err error) error {
		return fmt.Errorf("plan the placement of %s from the holding tank of tree %s: %w; nothing was appended to stream %s",
			user, tree, err, TreeStreamName(tree))
	}
	enrolledAt, held, err := w.store.TankEnrollment(ctx, tree, user)
	if err != nil {
		return platform.NewEvent{}, nil, refused(fmt.Errorf("read the holding-tank entry: %w", err))
	}
	if !held {
		return platform.NewEvent{}, nil, refused(&PolicyRefusal{Code: policyCodeUserNotInHoldingTank,
			Message: fmt.Sprintf("user %s has no active holding-tank entry", user)})
	}
	p := w.policyFor(ctx, tree, shape)
	sponsor, err := p.TankSponsors.ChooseTankSponsor(w.membershipOf(ctx, tree), w.tankOf(ctx, tree), w.historyOf(ctx, tree), user,
		skipWaitingSponsor)
	if err != nil {
		return platform.NewEvent{}, nil, refused(err)
	}
	var codes map[string]RefusalCode
	if parent != "" {
		codes = stepCodesFor(engineCodeUserNotFound, "POSITION_OCCUPIED", "INVALID_POSITION", "POSITION_REQUIRED",
			"POSITION_NOT_ALLOWED")
	} else {
		view, err := loadTreeView(ctx, w.engine, tree, sponsor, shape.width)
		if err != nil {
			return platform.NewEvent{}, nil, refused(err)
		}
		if parent, position, err = chooseSpillSlot(view, p, user, sponsor, enrolledAt); err != nil {
			return platform.NewEvent{}, nil, refused(err)
		}
	}
	payload := NodePlacedPayload{TreeID: tree, UserID: user, ParentID: parent, SponsorID: sponsor,
		Position: position, TreeType: shape.treeType, EnrolledAt: enrolledAt}
	if err := checkNodePlacedIDs(payload); err != nil {
		return platform.NewEvent{}, nil, refused(err)
	}
	if err := checkNodePlacedShape(payload); err != nil {
		return platform.NewEvent{}, nil, refused(err)
	}
	event, err := newTreeEvent(EventTypeNodePlaced, payload, meta)
	return event, w.checkChange(tree, placedSteps(payload), codes), err
}

// membershipOf returns the membership of tree, read under ctx.
func (w *TreeWriter) membershipOf(ctx context.Context, tree string) TreeMembership {
	return treeMembershipFunc(func(user string) (bool, error) {
		row, err := w.store.GetNode(ctx, tree, user)
		return row != nil, err
	})
}

// tankOf returns the holding-tank membership of tree, read under ctx.
func (w *TreeWriter) tankOf(ctx context.Context, tree string) TankMembership {
	return tankMembershipFunc(func(user string) (bool, error) {
		return w.store.InHoldingTank(ctx, tree, user)
	})
}
