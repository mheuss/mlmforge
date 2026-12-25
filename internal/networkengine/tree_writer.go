package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/platform"
)

// defaultTreeLockWait bounds how long a TreeWriter waits for a tree's lock.
const defaultTreeLockWait = 30 * time.Second

// AddRootRequest asks for a tree's root. The type and matrix parameters shape
// the tree when its stream is empty.
type AddRootRequest struct {
	TreeID          string
	UserID          string
	SponsorID       string
	TreeType        string
	MatrixWidth     *int
	MatrixSpillover *string
	EnrolledAt      time.Time // zero means the writer's current time; a named time needs a Reason
	Actor           Actor
	Reason          string // required with EnrolledAt
}

// PlaceRequest asks for a node. Position is nil for a unilevel tree. A matrix
// request with no ParentID and no Position takes the slot the tree's policy
// chooses below SponsorID.
type PlaceRequest struct {
	TreeID     string
	UserID     string
	ParentID   string
	SponsorID  string
	Position   *int
	EnrolledAt time.Time // zero means the writer's current time; a named time needs a Reason
	Actor      Actor
	Reason     string // required with EnrolledAt
}

// RemoveRequest asks for a node's removal. PruningMode names how the removal
// treats the node's downline. Empty means attach.
type RemoveRequest struct {
	TreeID      string
	UserID      string
	PruningMode PruningMode
	Actor       Actor
	Reason      string // required
}

// MoveRequest asks for a member, with its downline, to move under a new
// parent.
type MoveRequest struct {
	TreeID   string
	UserID   string
	ParentID string
	Position *int
	Actor    Actor
	Reason   string // required
}

// CaughtUpEvent names a redelivered last event.
type CaughtUpEvent struct {
	EventID string
	Version int64
	Type    string
}

// Placement is where a placement puts a user.
type Placement struct {
	ParentID string
	Slot     *int
}

// WriteResult describes one write. EventID, Version and Placed are set once the
// append is confirmed.
type WriteResult struct {
	Stream        string
	EventID       string
	Version       int64
	Placed        *Placement             // the place an appended node_placed records
	CaughtUp      *CaughtUpEvent         // the stream's last event, redelivered and handled without error
	ProjectionErr error                  // any failure after the append was confirmed
	Observed      *ProjectionObservation // the projected version, re-read after a projection error
	Refusal       *RecordedRefusal       // where the write's refusal is stored, when it was recorded
	Warnings      []string               // what the write observed and carried on past, in order
	ReleaseErr    error                  // the unlock failed
}

// ProjectionObservation is the tree's projected version, read after a
// projection error.
type ProjectionObservation struct {
	Version int64
	Found   bool
	Err     error
}

// LoadRequest names a tree to load and the shape the caller expects. A nil
// matrix field was not given.
type LoadRequest struct {
	TreeID          string
	TreeType        string
	MatrixWidth     *int
	MatrixSpillover *string
}

// LoadResult describes one load.
type LoadResult struct {
	TreeID         string                 // the canonical form of the requested tree ID
	CaughtUp       *CaughtUpEvent         // the stream's last event, redelivered and handled without error
	ProjectedAfter *ProjectionObservation // the projected version read after a redelivery
	Nodes          int                    // the active rows the load leaves, set only when Load returns no error
	Warnings       []string               // what a fallback during the load observed, in order
	ReleaseErr     error                  // the unlock failed
}

// TreeWriter appends tree events and projects them, one tree at a time.
type TreeWriter struct {
	*writerCore[treeShape, []TreeNodeRow]
	store  TreeStore
	engine TreeRebuilder
	policy func(treeShape, SponsorHistory, TakenSlots) Policy
	now    func() time.Time
}

// TreeWriterOption configures a TreeWriter.
type TreeWriterOption func(*TreeWriter)

// WithLockWait sets how long each write waits for its tree's lock. A wait of
// zero or less is ignored.
func WithLockWait(d time.Duration) TreeWriterOption {
	return func(w *TreeWriter) {
		if d > 0 {
			w.lockWait = d
		}
	}
}

// NewTreeWriter creates a writer over one event store, tree store, snapshot
// store, engine and locker.
func NewTreeWriter(events platform.EventStore, store TreeStore, snapshots SnapshotStore, engine TreeRebuilder,
	locker TreeLocker, opts ...TreeWriterOption) *TreeWriter {
	// A panic rather than an error: a nil store is a wiring mistake, not a
	// runtime condition.
	if snapshots == nil {
		panic("NewTreeWriter was given a nil SnapshotStore")
	}
	w := &TreeWriter{
		writerCore: &writerCore[treeShape, []TreeNodeRow]{
			events:    events,
			versions:  store,
			snapshots: snapshots,
			engine:    engine,
			locker:    locker,
			lockWait:  defaultTreeLockWait,
			kind:      treeKind{events: events, store: store, engine: engine, consumer: NewTreeEventConsumer(store, engine)},
		},
		store:  store,
		engine: engine,
		policy: resolvePolicy,
		now:    time.Now,
	}
	for _, opt := range opts {
		opt(w)
	}
	return w
}

// AddRoot appends a tree.root_added event and projects it.
func (w *TreeWriter) AddRoot(ctx context.Context, r AddRootRequest) (WriteResult, error) {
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
	sponsorID, err := requestID("sponsor_id", r.SponsorID)
	if err != nil {
		return WriteResult{}, err
	}
	tree := treeID.String()
	stream := TreeStreamName(tree)
	at, err := w.enrollmentTime(fmt.Sprintf("add root %s to tree %s", userID, tree), r.EnrolledAt, r.Reason)
	if err != nil {
		return WriteResult{}, err
	}
	base := RootAddedPayload{TreeID: tree, UserID: userID.String(), SponsorID: sponsorID.String(), EnrolledAt: at}
	if err := checkRootAddedIDs(base); err != nil {
		return WriteResult{}, refusedAs(RefusalInvalidRequest, err)
	}

	shape, found, err := w.readShape(ctx, stream)
	if err != nil {
		return WriteResult{}, err
	}
	conflict := func(recorded treeShape) error {
		code := RefusalInvalidRequest
		if supportedTreeTypes[r.TreeType] && recorded.treeType != r.TreeType {
			code = RefusalWrongTreeType
		}
		return refusedAs(code, shapeConflict("add root to", tree, stream, recorded, r.TreeType, r.MatrixWidth, r.MatrixSpillover))
	}
	var requested treeShape
	if found {
		if err := conflict(shape); err != nil {
			return WriteResult{}, err
		}
	} else {
		if requested, err = shapeFromRequest("add root to", tree, r.TreeType, r.MatrixWidth, r.MatrixSpillover); err != nil {
			return WriteResult{}, refusedAs(RefusalInvalidRequest, err)
		}
		shape = requested
	}

	spec := writeSpec{
		treeID: treeID,
		shape:  shape,
		build: func(shape treeShape) (platform.NewEvent, writeCheck, error) {
			payload := base
			payload.TreeType = shape.treeType
			if shape.treeType == treeTypeMatrix {
				width, spillover := shape.width, shape.spillover
				payload.MatrixWidth, payload.MatrixSpillover = &width, &spillover
			}
			event, err := newTreeEvent(EventTypeRootAdded, payload, meta)
			return event, w.checkChange(tree, rootSteps(payload), stepRuleCodes), refusedAs(enrollmentDateCode(r.EnrolledAt), err)
		},
	}
	if !found {
		spec.underLock = func(ctx context.Context) (treeShape, error) {
			recorded, found, err := w.readShape(ctx, stream)
			if err != nil {
				return treeShape{}, err
			}
			if !found {
				return requested, nil
			}
			if err := conflict(recorded); err != nil {
				return treeShape{}, err
			}
			return recorded, nil
		}
	}
	return w.write(ctx, spec)
}

// Place appends a tree.node_placed event and projects it.
func (w *TreeWriter) Place(ctx context.Context, r PlaceRequest) (WriteResult, error) {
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
	if r.ParentID != "" {
		if parentID, err = requestID("parent_id", r.ParentID); err != nil {
			return WriteResult{}, err
		}
	}
	sponsorID, err := requestID("sponsor_id", r.SponsorID)
	if err != nil {
		return WriteResult{}, err
	}
	tree := treeID.String()
	stream := TreeStreamName(tree)
	at, err := w.enrollmentTime(fmt.Sprintf("place %s in tree %s", userID, tree), r.EnrolledAt, r.Reason)
	if err != nil {
		return WriteResult{}, err
	}

	shape, found, err := w.readShape(ctx, stream)
	if err != nil {
		return WriteResult{}, err
	}
	if !found {
		return WriteResult{}, refusedAs(RefusalTreeNotFound,
			fmt.Errorf("place %s in tree %s: stream %s has no events", userID, tree, stream))
	}
	if err := checkPlaceRequest(shape.treeType, tree, userID.String(), r.ParentID, r.Position); err != nil {
		return WriteResult{}, err
	}
	refusal := &refusalRecord{operation: RefusedPlace, user: userID.String(), requestID: r.Actor.RequestID, meta: meta,
		enrollment: func(context.Context) (string, time.Time, error) { return sponsorID.String(), at, nil }}
	if r.ParentID == "" {
		return w.placeBySpillover(ctx, treeID, shape, userID.String(), sponsorID.String(), at, enrollmentDateCode(r.EnrolledAt), meta, refusal)
	}
	payload := NodePlacedPayload{
		TreeID:     tree,
		UserID:     userID.String(),
		ParentID:   parentID.String(),
		SponsorID:  sponsorID.String(),
		Position:   r.Position,
		TreeType:   shape.treeType,
		EnrolledAt: at,
	}
	if err := checkNodePlacedIDs(payload); err != nil {
		return WriteResult{}, refusedAs(RefusalInvalidRequest, err)
	}
	if err := checkNodePlacedShape(payload); err != nil {
		return WriteResult{}, refusedAs(positionCode(shape.treeType, r.Position), err)
	}

	return w.write(ctx, writeSpec{
		treeID: treeID,
		shape:  shape,
		build: func(treeShape) (platform.NewEvent, writeCheck, error) {
			event, err := newTreeEvent(EventTypeNodePlaced, payload, meta)
			fits := w.checkChange(tree, placedSteps(payload), stepCodesWithout("SPONSOR_NOT_FOUND"))
			return event, func(ctx context.Context) error {
				if err := w.refuseTanked(ctx, tree, payload.UserID); err != nil {
					return err
				}
				if err := w.refuseAbsentSponsor(ctx, tree, payload.UserID, payload.SponsorID); err != nil {
					return err
				}
				return fits(ctx)
			}, refusedAs(enrollmentDateCode(r.EnrolledAt), err)
		},
		refusal: refusal,
	})
}

// placeBySpillover appends a tree.node_placed at the slot the tree's policy
// chooses below sponsor, and projects it.
func (w *TreeWriter) placeBySpillover(ctx context.Context, treeID uuid.UUID, shape treeShape, user, sponsor string,
	at time.Time, dateCode RefusalCode, meta json.RawMessage, refusal *refusalRecord) (WriteResult, error) {
	tree := treeID.String()
	for _, f := range []struct{ name, value string }{{"user_id", user}, {"sponsor_id", sponsor}} {
		if err := checkCanonicalID("node_placed", tree, f.name, f.value, false); err != nil {
			return WriteResult{}, refusedAs(RefusalInvalidRequest, err)
		}
	}
	return w.write(ctx, writeSpec{
		treeID: treeID,
		shape:  shape,
		plan: func(ctx context.Context, shape treeShape) (platform.NewEvent, writeCheck, error) {
			return w.planSpillover(ctx, tree, shape, user, sponsor, at, dateCode, meta)
		},
		refusal: refusal,
	})
}

// planSpillover returns the event that places user at the slot the policy
// chooses below sponsor in the loaded tree, and the check that it would apply.
func (w *TreeWriter) planSpillover(ctx context.Context, tree string, shape treeShape, user, sponsor string,
	at time.Time, dateCode RefusalCode, meta json.RawMessage) (platform.NewEvent, writeCheck, error) {
	if err := w.refuseTanked(ctx, tree, user); err != nil {
		return platform.NewEvent{}, nil, err
	}
	if err := w.refuseAbsentSponsor(ctx, tree, user, sponsor); err != nil {
		return platform.NewEvent{}, nil, err
	}
	refused := func(err error) error {
		return fmt.Errorf("plan the placement of %s in tree %s: %w; nothing was appended", user, tree, err)
	}
	view, err := loadTreeView(ctx, w.engine, tree, sponsor, shape.width)
	if err != nil {
		if isEngineCode(err, engineCodeUserNotFound) {
			if in, readErr := w.membershipOf(ctx, tree).InTree(sponsor); readErr == nil && !in {
				err = refusedAs(RefusalSponsorNotInTree, err)
			}
		}
		return platform.NewEvent{}, nil, refused(err)
	}
	parent, position, err := chooseSpillSlot(view, w.policyFor(ctx, tree, shape), user, sponsor, at)
	if err != nil {
		return platform.NewEvent{}, nil, refused(err)
	}
	payload := NodePlacedPayload{TreeID: tree, UserID: user, ParentID: parent, SponsorID: sponsor,
		Position: position, TreeType: shape.treeType, EnrolledAt: at}
	if err := checkNodePlacedIDs(payload); err != nil {
		return platform.NewEvent{}, nil, refused(err)
	}
	if err := checkNodePlacedShape(payload); err != nil {
		return platform.NewEvent{}, nil, refused(err)
	}
	event, err := newTreeEvent(EventTypeNodePlaced, payload, meta)
	return event, w.checkChange(tree, placedSteps(payload), stepCodesFor("USER_ALREADY_EXISTS")), refusedAs(dateCode, err)
}

// chooseSpillSlot returns the parent and slot p chooses for user below sponsor
// in view.
func chooseSpillSlot(view TreeView, p Policy, user, sponsor string, at time.Time) (string, *int, error) {
	steps, err := planPlacement(view, p, user, sponsor, at.Unix())
	if err != nil {
		return "", nil, err
	}
	return spilloverSlot(steps)
}

// spilloverSlot returns the parent and position of the single place step in steps.
func spilloverSlot(steps []ChangeStep) (string, *int, error) {
	kinds := make([]string, len(steps))
	for i, step := range steps {
		kinds[i] = step.Kind
	}
	if len(steps) != 1 || steps[0].Kind != StepPlace {
		return "", nil, fmt.Errorf("the placement plan holds %d steps, of kinds %v", len(steps), kinds)
	}
	if steps[0].ParentID == nil {
		return "", nil, fmt.Errorf("the placement plan's place step for %s names no parent", steps[0].UserID)
	}
	return *steps[0].ParentID, steps[0].Position, nil
}

// writeCheck returns why a write would not apply, or nil.
type writeCheck func(ctx context.Context) error

// checkChange returns a check that steps would apply to tree. A refused step
// gets its code from codes.
func (w *TreeWriter) checkChange(tree string, steps []ChangeStep, codes map[string]RefusalCode) writeCheck {
	return func(ctx context.Context) error {
		if err := w.engine.CheckChange(ctx, tree, steps); err != nil {
			return codeStepRefusal(fmt.Errorf("check_change in tree %s returned: %w; nothing was appended", tree, err), codes)
		}
		return nil
	}
}

// refuseTanked refuses a user who has an active holding-tank entry in tree.
func (w *TreeWriter) refuseTanked(ctx context.Context, tree, user string) error {
	held, err := w.store.InHoldingTank(ctx, tree, user)
	if err != nil {
		return fmt.Errorf("read the holding tank of tree %s for %s: %w; nothing was appended", tree, user, err)
	}
	if held {
		return fmt.Errorf("place %s in tree %s: %w; nothing was appended", user, tree, &PolicyRefusal{
			Code: policyCodeUserInHoldingTank, Message: fmt.Sprintf("user %s has an active holding-tank entry", user)})
	}
	return nil
}

// refuseAbsentSponsor refuses to place a user who is not in tree under a
// sponsor who is not in it either.
func (w *TreeWriter) refuseAbsentSponsor(ctx context.Context, tree, user, sponsor string) error {
	members := w.membershipOf(ctx, tree)
	for _, id := range []string{user, sponsor} {
		in, err := members.InTree(id)
		if err != nil {
			return fmt.Errorf("place %s in tree %s: read whether %s is in the tree: %w; nothing was appended", user, tree, id, err)
		}
		if in {
			return nil
		}
	}
	return fmt.Errorf("place %s in tree %s: %w; nothing was appended to stream %s", user, tree, &PolicyRefusal{
		Code: policyCodeSponsorNotInTree, Message: fmt.Sprintf("sponsor %s is not in the tree", sponsor)}, TreeStreamName(tree))
}

// checkPlaceRequest refuses a placement request whose parent and position do
// not fit treeType.
func checkPlaceRequest(treeType, tree, user, parent string, position *int) error {
	var observed string
	switch {
	case parent == "" && treeType != treeTypeMatrix:
		observed = fmt.Sprintf("the %s placement request has no parent", treeType)
	case parent == "" && treeType == treeTypeMatrix && position != nil:
		observed = fmt.Sprintf("the matrix placement request names position %d and no parent", *position)
	case position == nil && treeType == treeTypeBinary:
		observed = "the binary placement request has no position"
	case position == nil && treeType == treeTypeMatrix && parent != "":
		observed = fmt.Sprintf("the matrix placement request names parent %s and no position", parent)
	default:
		return nil
	}
	code := RefusalPositionRequired
	if parent == "" {
		code = RefusalInvalidRequest
	}
	return refusedAs(code, fmt.Errorf("place %s in tree %s: %w", user, tree,
		&PolicyRefusal{Code: policyCodePositionRequired, Message: observed}))
}

// Remove plans a removal, appends it as a tree.nodes_changed event and
// projects it.
func (w *TreeWriter) Remove(ctx context.Context, r RemoveRequest) (WriteResult, error) {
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
	tree := treeID.String()
	stream := TreeStreamName(tree)
	if _, err := requiredReason(fmt.Sprintf("remove %s from tree %s", userID, tree), r.Reason); err != nil {
		return WriteResult{}, err
	}

	shape, found, err := w.readShape(ctx, stream)
	if err != nil {
		return WriteResult{}, err
	}
	if !found {
		return WriteResult{}, refusedAs(RefusalTreeNotFound,
			fmt.Errorf("remove %s from tree %s: stream %s has no events", userID, tree, stream))
	}
	if err := checkRemovalMode(userID.String(), tree, stream, shape.treeType, r.PruningMode); err != nil {
		return WriteResult{}, err
	}
	if err := checkCanonicalID("a removal", tree, "user_id", userID.String(), false); err != nil {
		return WriteResult{}, refusedAs(RefusalInvalidRequest, err)
	}
	mode := RemovalMode(r.PruningMode)
	if mode == "" {
		mode = RemovalAttach
	}

	return w.write(ctx, writeSpec{
		treeID: treeID,
		shape:  shape,
		plan: func(ctx context.Context, shape treeShape) (platform.NewEvent, writeCheck, error) {
			return w.planRemoval(ctx, tree, shape, userID.String(), mode, meta)
		},
		refusal: &refusalRecord{operation: RefusedRemove, user: userID.String(), requestID: r.Actor.RequestID, meta: meta,
			enrollment: func(ctx context.Context) (string, time.Time, error) {
				return w.placedEnrollment(ctx, tree, userID.String())
			}},
	})
}

// planRemoval returns the event that removes user from the loaded tree, and
// the check that it would apply.
func (w *TreeWriter) planRemoval(ctx context.Context, tree string, shape treeShape, user string, mode RemovalMode,
	meta json.RawMessage) (platform.NewEvent, writeCheck, error) {
	refused := func(err error) error {
		return fmt.Errorf("plan the removal of %s from tree %s: %w; nothing was appended to stream %s",
			user, tree, err, TreeStreamName(tree))
	}
	view, err := loadTreeView(ctx, w.engine, tree, user, shape.width)
	if err != nil {
		return platform.NewEvent{}, nil, refused(absentAs(RefusalPersonNotInTree, err))
	}
	policy := w.policyFor(ctx, tree, shape)
	steps, err := planRemoval(view, policy, user, mode)
	if err != nil {
		return platform.NewEvent{}, nil, refused(err)
	}
	payload := NodesChangedPayload{
		Schema: nodesChangedSchema, TreeID: tree, TreeType: shape.treeType, ChangedAt: w.now().UTC(), Steps: steps,
		Reason: ChangeReason{Kind: changeReasonRemove, UserID: user, Mode: mode}, Policy: policy.Name,
	}
	if err := checkNodesChangedShape(payload, shape.treeType); err != nil {
		return platform.NewEvent{}, nil, refused(err)
	}
	event, err := newTreeEvent(EventTypeNodesChanged, payload, meta)
	return event, w.checkChange(tree, steps, nil), err
}

// Move appends one operator move as a tree.nodes_changed event and projects it.
func (w *TreeWriter) Move(ctx context.Context, r MoveRequest) (WriteResult, error) {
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
	parentID, err := requestID("parent_id", r.ParentID)
	if err != nil {
		return WriteResult{}, err
	}
	tree, user, parent := treeID.String(), userID.String(), parentID.String()
	stream := TreeStreamName(tree)
	if _, err := requiredReason(fmt.Sprintf("move %s in tree %s", user, tree), r.Reason); err != nil {
		return WriteResult{}, err
	}

	shape, found, err := w.readShape(ctx, stream)
	if err != nil {
		return WriteResult{}, err
	}
	if !found {
		return WriteResult{}, refusedAs(RefusalTreeNotFound,
			fmt.Errorf("move %s in tree %s: stream %s has no events", user, tree, stream))
	}

	return w.write(ctx, writeSpec{
		treeID: treeID,
		shape:  shape,
		plan: func(ctx context.Context, shape treeShape) (platform.NewEvent, writeCheck, error) {
			return w.planMove(ctx, tree, shape, user, parent, r.Position, meta)
		},
	})
}

// planMove returns the event that moves user under parent in the loaded tree,
// and the check that it would apply.
func (w *TreeWriter) planMove(ctx context.Context, tree string, shape treeShape, user, parent string, position *int,
	meta json.RawMessage) (platform.NewEvent, writeCheck, error) {
	refused := func(err error) error {
		return fmt.Errorf("plan the move of %s in tree %s: %w; nothing was appended", user, tree, err)
	}
	steps := NewChangeSet().Move(user, parent, position).Steps()
	payload := NodesChangedPayload{
		Schema: nodesChangedSchema, TreeID: tree, TreeType: shape.treeType, ChangedAt: w.now().UTC(), Steps: steps,
		Reason: ChangeReason{Kind: changeReasonOperatorMove, UserID: user}, Policy: policyNameOperator,
	}
	if err := checkNodesChangedShape(payload, shape.treeType); err != nil {
		code := positionCode(shape.treeType, position)
		if user == uuid.Nil.String() || parent == uuid.Nil.String() {
			code = RefusalInvalidRequest
		}
		return platform.NewEvent{}, nil, refusedAs(code, refused(err))
	}
	view, err := loadTreeView(ctx, w.engine, tree, user, shape.width)
	if err != nil {
		return platform.NewEvent{}, nil, refused(absentAs(RefusalPersonNotInTree, err))
	}
	if node, ok := view.Node(user); ok && node.ParentID == parent {
		switch {
		case position == nil:
			return platform.NewEvent{}, nil, refusedAs(RefusalAlreadyThere,
				refused(fmt.Errorf("%s is already under %s", user, parent)))
		case node.Position != nil && *node.Position == *position:
			return platform.NewEvent{}, nil, refusedAs(RefusalAlreadyThere,
				refused(fmt.Errorf("%s is already in slot %d under %s", user, *position, parent)))
		}
	}
	event, err := newTreeEvent(EventTypeNodesChanged, payload, meta)
	return event, w.checkChange(tree, steps, stepRuleCodes), err
}

// policyFor returns the placement policy for tree. It reads past sponsors
// and a parent's taken slots under ctx.
func (w *TreeWriter) policyFor(ctx context.Context, tree string, shape treeShape) Policy {
	return w.policy(shape, w.historyOf(ctx, tree), takenSlotsFunc(func(parent string) ([]int, error) {
		return readTakenSlots(ctx, w.engine, tree, parent)
	}))
}

// historyOf returns the sponsor history of tree, read under ctx.
func (w *TreeWriter) historyOf(ctx context.Context, tree string) SponsorHistory {
	return sponsorHistoryFunc(func(user string) (string, bool, error) {
		return w.store.SponsorOf(ctx, tree, user)
	})
}

// HoldingTank returns the tree's holding tank in its policy's order. A non-nil
// sponsorID keeps only that sponsor's entries.
func (w *TreeWriter) HoldingTank(ctx context.Context, treeID string, sponsorID *string) ([]TankEntry, error) {
	id, err := nonNilRequestID("tree_id", treeID)
	if err != nil {
		return nil, err
	}
	if sponsorID != nil {
		sponsor, err := nonNilRequestID("sponsor_id", *sponsorID)
		if err != nil {
			return nil, err
		}
		canonical := sponsor.String()
		sponsorID = &canonical
	}
	tree := id.String()
	stream := TreeStreamName(tree)
	shape, found, err := w.readShape(ctx, stream)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, refusedAs(RefusalTreeNotFound,
			fmt.Errorf("read the holding tank of tree %s: stream %s has no events", tree, stream))
	}
	return w.store.HoldingTank(ctx, tree, sponsorID, w.policyFor(ctx, tree, shape).Tank)
}

// checkRemovalMode refuses a pruning mode that does not fit the tree type the
// stream records.
func checkRemovalMode(user, tree, stream, treeType string, mode PruningMode) error {
	prefix := fmt.Sprintf("remove %s from tree %s: stream %s records tree type %s at version 1", user, tree, stream, treeType)
	switch {
	case mode == "" || mode == PruningAttach:
		return nil
	case treeType != treeTypeMatrix:
		code := RefusalInvalidRequest
		if mode == PruningPromoteEarliest || mode == PruningHoldingTank {
			code = RefusalWrongTreeType
		}
		return refusedAs(code, fmt.Errorf("%s, and the request names pruning mode %q, which is not %s", prefix, mode, PruningAttach))
	case mode == PruningPromoteEarliest || mode == PruningHoldingTank:
		return nil
	default:
		return refusedAs(RefusalInvalidRequest,
			fmt.Errorf("%s, and the request names pruning mode %q, which is not %s, %s or %s",
				prefix, mode, PruningAttach, PruningPromoteEarliest, PruningHoldingTank))
	}
}

// shapeConflict refuses a requested type or matrix parameter that differs from
// the shape version 1 records. Absent matrix parameters match.
func shapeConflict(action, tree, stream string, recorded treeShape, treeType string, width *int, spillover *string) error {
	prefix := fmt.Sprintf("%s tree %s: stream %s records", action, tree, stream)
	if recorded.treeType != treeType {
		return fmt.Errorf("%s tree type %s at version 1, and the request names %s", prefix, recorded.treeType, treeType)
	}
	if recorded.treeType != treeTypeMatrix {
		if width != nil {
			return fmt.Errorf("%s no matrix width at version 1, and the request names %d", prefix, *width)
		}
		if spillover != nil {
			return fmt.Errorf("%s no matrix spillover at version 1, and the request names %q", prefix, *spillover)
		}
		return nil
	}
	if width != nil && *width != recorded.width {
		return fmt.Errorf("%s matrix width %d at version 1, and the request names %d", prefix, recorded.width, *width)
	}
	if spillover != nil && *spillover != recorded.spillover {
		return fmt.Errorf("%s matrix spillover %q at version 1, and the request names %q",
			prefix, recorded.spillover, *spillover)
	}
	return nil
}

// readShape reads version 1 of a stream. found is false for an empty stream.
func (w *TreeWriter) readShape(ctx context.Context, stream string) (shape treeShape, found bool, err error) {
	first, err := w.events.ReadStream(ctx, stream, 1, 1)
	if err != nil {
		return treeShape{}, false, &storeReadError{what: fmt.Sprintf("read version 1 of stream %s", stream), err: err}
	}
	if len(first) == 0 {
		return treeShape{}, false, nil
	}
	shape, err = readTreeShape(stream, first[0])
	if err != nil {
		return treeShape{}, false, &storedRootError{err: err}
	}
	return shape, true, nil
}

// writeSpec is one operation, ready for the locked part of the write.
type writeSpec struct {
	treeID uuid.UUID
	shape  treeShape
	// build returns the event to append and the check to make first, for the
	// shape the write goes ahead with. It runs before the tree is loaded.
	build func(shape treeShape) (platform.NewEvent, writeCheck, error)
	// plan stands in for build in a write decided from the loaded tree. It runs
	// after catch-up.
	plan func(ctx context.Context, shape treeShape) (platform.NewEvent, writeCheck, error)
	// underLock, when set, returns the shape the write goes ahead with in place
	// of shape.
	underLock func(ctx context.Context) (treeShape, error)
	// refusal, when set, is what to record when plan or the check refuses the
	// write with a code that is recorded.
	refusal *refusalRecord
}

// write runs the locked part of a write.
func (w *TreeWriter) write(ctx context.Context, spec writeSpec) (result WriteResult, err error) {
	tree := spec.treeID.String()
	stream := TreeStreamName(tree)
	result.Stream = stream

	unlock, err := w.lock(ctx, spec.treeID)
	if err != nil {
		return result, err
	}
	defer func() {
		result.ReleaseErr = unlock()
	}()
	defer func() {
		err = w.dropUnusable(ctx, tree, err)
		result.ProjectionErr = w.dropUnusable(ctx, tree, result.ProjectionErr)
	}()

	shape := spec.shape
	if spec.underLock != nil {
		if shape, err = spec.underLock(ctx); err != nil {
			return result, err
		}
	}
	var event platform.NewEvent
	var check writeCheck
	if spec.build != nil {
		if event, check, err = spec.build(shape); err != nil {
			return result, err
		}
	}
	prep, err := w.prepare(ctx, tree, shape)
	result.Warnings = prep.warnings
	if err != nil {
		return result, err
	}
	loaded, found, last := prep.loaded, prep.found, prep.last
	var expected int64
	if last != nil {
		expected = last.Version
		if result.CaughtUp, err = w.catchUp(ctx, tree, stream, shape, *last, loaded, found); err != nil {
			return result, err
		}
	}
	if spec.plan != nil {
		if event, check, err = spec.plan(ctx, shape); err != nil {
			result.Refusal, err = w.recordRefusal(ctx, tree, spec.refusal, codePolicyRefusal(err))
			return result, err
		}
	}
	if err := check(ctx); err != nil {
		result.Refusal, err = w.recordRefusal(ctx, tree, spec.refusal, codePolicyRefusal(err))
		return result, err
	}
	placed, err := placementIn(event)
	if err != nil {
		return result, fmt.Errorf("%w; nothing was appended", err)
	}
	version, err := w.append(ctx, stream, expected, event)
	if err != nil {
		return result, err
	}
	result.EventID, result.Version, result.Placed = event.ID, version, placed
	result.ProjectionErr = w.project(ctx, stream, shape, event.ID, version)
	if result.ProjectionErr != nil {
		result.Observed = w.observe(ctx, tree)
	} else if version-prep.snapshotVersion >= snapshotInterval {
		result.Warnings = append(result.Warnings, w.maybeSnapshot(ctx, tree, shape, version, prep)...)
	}
	return result, nil
}

// placementIn returns the place a node_placed event records, or nil for any
// other event.
func placementIn(event platform.NewEvent) (*Placement, error) {
	if event.Type != EventTypeNodePlaced {
		return nil, nil
	}
	var payload NodePlacedPayload
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		return nil, fmt.Errorf("unmarshal %s payload: %w", event.Type, err)
	}
	return &Placement{ParentID: payload.ParentID, Slot: payload.Position}, nil
}

// Load loads the tree, and brings its store level with its stream when the
// store is one event behind.
func (w *TreeWriter) Load(ctx context.Context, r LoadRequest) (result LoadResult, err error) {
	treeID, err := parseRequestID("tree_id", r.TreeID)
	if err != nil {
		return result, err
	}
	tree := treeID.String()
	result.TreeID = tree
	stream := TreeStreamName(tree)

	shape, found, err := w.loadShape(ctx, tree, stream, r)
	if err != nil {
		return result, err
	}
	unlock, err := w.lock(ctx, treeID)
	if err != nil {
		return result, err
	}
	defer func() {
		result.ReleaseErr = unlock()
	}()
	defer func() { err = w.dropUnusable(ctx, tree, err) }()
	// Version 1's absence is not final until the lock is held.
	if !found {
		if shape, _, err = w.loadShape(ctx, tree, stream, r); err != nil {
			return result, err
		}
	}

	prep, err := w.prepare(ctx, tree, shape)
	result.Warnings = prep.warnings
	if err != nil {
		return result, rejectEarlyRead(tree, err)
	}
	loaded, found, last := prep.loaded, prep.found, prep.last
	if last == nil || last.Version != loaded+1 {
		result.Nodes = prep.nodes
		return result, nil
	}
	if result.CaughtUp, err = w.catchUp(ctx, tree, stream, shape, *last, loaded, found); err != nil {
		return result, err
	}
	after, afterFound, err := w.store.ProjectedVersion(ctx, tree)
	if err != nil {
		return result, fmt.Errorf("read the projected version of tree %s after redelivering version %d: %w",
			tree, last.Version, err)
	}
	result.ProjectedAfter = &ProjectionObservation{Version: after, Found: afterFound}
	rows, err := w.store.GetByTree(ctx, tree)
	if err != nil {
		return result, fmt.Errorf("read the active rows of tree %s after redelivering version %d: %w",
			tree, last.Version, err)
	}
	result.Nodes = len(rows)
	return result, nil
}

// loadShape returns the shape a load goes ahead with: the one version 1
// records, or the requested one for an empty stream.
func (w *TreeWriter) loadShape(ctx context.Context, tree, stream string, r LoadRequest) (treeShape, bool, error) {
	recorded, found, err := w.readShape(ctx, stream)
	var invalid *storedRootError
	if errors.As(err, &invalid) {
		return treeShape{}, false, newTreeLoadRejected(TreeLoadStoredRootInvalid, tree, nil, err.Error())
	}
	if err != nil {
		return treeShape{}, false, rejectEarlyRead(tree, err)
	}
	if found {
		if err := shapeConflict("load", tree, stream, recorded, r.TreeType, r.MatrixWidth, r.MatrixSpillover); err != nil {
			return recorded, true, newTreeLoadRejected(TreeLoadConfigInvalid, tree, nil, err.Error())
		}
		return recorded, true, nil
	}
	shape, err := shapeFromRequest("load", tree, r.TreeType, r.MatrixWidth, r.MatrixSpillover)
	return shape, false, err
}

// rejectEarlyRead types a failed read made before any engine call as a load
// rejection, and returns any other error unchanged.
func rejectEarlyRead(tree string, err error) error {
	var read *storeReadError
	if !errors.As(err, &read) {
		return err
	}
	return newTreeLoadRejected(TreeLoadStoreReadFailed, tree, read.err, err.Error())
}

// storedRootError is a stream's version 1 that is not a valid root_added.
type storedRootError struct{ err error }

func (e *storedRootError) Error() string { return e.err.Error() }
func (e *storedRootError) Unwrap() error { return e.err }

// redeliver projects an event saved by an earlier write.
func (k treeKind) redeliver(ctx context.Context, shape treeShape, event platform.Event) error {
	return k.consumer.HandleEvent(ctx, shape, event)
}

// project projects the event this write saved, or the rejection a reject resumes.
func (k treeKind) project(ctx context.Context, shape treeShape, event platform.Event) error {
	return k.consumer.HandleEvent(ctx, shape, event)
}

// newTreeEvent builds an event with a new ID.
func newTreeEvent(eventType string, payload any, meta json.RawMessage) (platform.NewEvent, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return platform.NewEvent{}, fmt.Errorf("marshal %s payload: %w", eventType, err)
	}
	return platform.NewEvent{ID: uuid.NewString(), Type: eventType, Payload: data, Metadata: meta}, nil
}
