package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/platform"
)

// TreeEventConsumer projects tree events into the adjacency table and Rust
// engine.
type TreeEventConsumer struct {
	store  TreeStore
	engine TreeEngine
	// removalFloor and removalPerRow set a projection's deadline.
	removalFloor  time.Duration
	removalPerRow time.Duration
}

// NewTreeEventConsumer creates a consumer that projects events into
// the given store and engine.
func NewTreeEventConsumer(store TreeStore, engine TreeEngine) *TreeEventConsumer {
	return &TreeEventConsumer{
		store:         store,
		engine:        engine,
		removalFloor:  defaultRemovalFloor,
		removalPerRow: defaultRemovalPerRow,
	}
}

// HandleEvent processes a single tree event from a stream that records shape.
func (c *TreeEventConsumer) HandleEvent(ctx context.Context, shape treeShape, event platform.Event) error {
	switch event.Type {
	case EventTypeRootAdded:
		return c.handleRootAdded(ctx, event)
	case EventTypeNodePlaced:
		return c.handleNodePlaced(ctx, shape, event)
	case EventTypeNodeRemoved:
		return fmt.Errorf("event %s at version %d in stream %s has type %q, which is not projected",
			event.ID, event.Version, event.Stream, event.Type)
	case EventTypeNodesChanged:
		return c.handleNodesChanged(ctx, shape, event)
	case EventTypeEventRejected:
		return c.handleEventRejected(ctx, event)
	case EventTypeTankEntryDropped:
		return c.handleTankEntryDropped(ctx, shape, event)
	default:
		return fmt.Errorf("event %s at version %d in stream %s has type %q, which the consumer does not know; nothing was projected",
			event.ID, event.Version, event.Stream, event.Type)
	}
}

// checkStream rejects an event that did not arrive on treeID's stream.
func checkStream(event platform.Event, eventName, treeID, userID string) error {
	if want := TreeStreamName(treeID); event.Stream != want {
		return fmt.Errorf("%s for %s in tree %s arrived on stream %q, want %q",
			eventName, userID, treeID, event.Stream, want)
	}
	return nil
}

// checkReplayedInsert decides whether an add whose insert was skipped is
// already projected.
func (c *TreeEventConsumer) checkReplayedInsert(
	ctx context.Context,
	eventID, treeID, userID string,
	insertErr error,
) error {
	existing, gerr := c.store.GetNodeIncludingRemoved(ctx, treeID, userID)
	if gerr != nil {
		return fmt.Errorf("read existing row for %s in tree %s: %w (%w)", userID, treeID, gerr, insertErr)
	}
	if existing != nil && sameUUID(existing.ID, eventID) && existing.RemovedAt == nil {
		return nil
	}
	return fmt.Errorf("%w: the read for %s in tree %s returned %s (%w)",
		ErrReplayedPlacement, userID, treeID, describeExistingRow(existing), insertErr)
}

// describeExistingRow renders what a tombstone-aware read returned.
func describeExistingRow(row *TreeNodeRow) string {
	if row == nil {
		return "no row"
	}
	if row.RemovedAt == nil {
		return fmt.Sprintf("an active row carrying event %s", row.ID)
	}
	return fmt.Sprintf("a row carrying event %s, removed at %s",
		row.ID, row.RemovedAt.UTC().Format(time.RFC3339Nano))
}

func (c *TreeEventConsumer) handleRootAdded(ctx context.Context, event platform.Event) error {
	var payload RootAddedPayload
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		return unprojectable(fmt.Errorf("unmarshal root_added payload: %w", err))
	}

	if err := checkStream(event, "root_added", payload.TreeID, payload.UserID); err != nil {
		return unprojectable(err)
	}
	if err := checkRootAddedIDs(payload); err != nil {
		return unprojectable(err)
	}

	if _, err := c.apply(ctx, payload.TreeID, event, rootAddedCall(payload, event.ID)); err != nil {
		return err
	}
	return c.insert(ctx, event, TreeNodeRow{
		ID:         event.ID,
		TreeID:     payload.TreeID,
		UserID:     payload.UserID,
		SponsorID:  &payload.SponsorID,
		Depth:      0,
		EnrolledAt: payload.EnrolledAt,
	})
}

// apply makes call in the engine once, after refusing an event below the
// tree's projected version.
func (c *TreeEventConsumer) apply(ctx context.Context, treeID string, event platform.Event, call engineCall) (engineOutcome, error) {
	if err := c.refuseBelow(ctx, treeID, event.Version); err != nil {
		return engineOutcome{}, err
	}
	// Never retried. A refusal after a lost reply would read as the engine
	// refusing the event.
	out, err := call.apply(ctx, c.engine)
	if err != nil {
		return engineOutcome{}, fmt.Errorf("engine %s for %s in tree %s: %w", call.op, call.userID, treeID, err)
	}
	return out, nil
}

// refuseBelow refuses an event below the tree's projected version.
func (c *TreeEventConsumer) refuseBelow(ctx context.Context, treeID string, version int64) error {
	projected, found, err := c.store.ProjectedVersion(ctx, treeID)
	if err != nil {
		return fmt.Errorf("read the projected version of tree %s: %w", treeID, err)
	}
	if found && version < projected {
		return &ProjectionRefusedError{TreeID: treeID, EventVersion: version, ProjectedVersion: projected}
	}
	return nil
}

// insert stores the row an add projects, or confirms the row is already there.
func (c *TreeEventConsumer) insert(ctx context.Context, event platform.Event, node TreeNodeRow) error {
	err := c.store.ProjectInsert(ctx, node, event.Version)
	if err == nil {
		return nil
	}
	if !errors.Is(err, ErrNodeAlreadyProjected) {
		return fmt.Errorf("store node %s: %w", node.UserID, err)
	}
	return c.checkReplayedInsert(ctx, event.ID, node.TreeID, node.UserID, err)
}

func (c *TreeEventConsumer) handleNodePlaced(ctx context.Context, shape treeShape, event platform.Event) error {
	var payload NodePlacedPayload
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		return unprojectable(fmt.Errorf("unmarshal node_placed payload: %w", err))
	}

	// Reject malformed payloads before either projection. A node_placed that
	// cannot be applied faithfully must not land anywhere: a stored row the
	// engine never honored is the divergence this consumer exists to prevent.
	if err := checkStream(event, "node_placed", payload.TreeID, payload.UserID); err != nil {
		return unprojectable(err)
	}
	if err := checkNodePlacedIDs(payload); err != nil {
		return unprojectable(err)
	}
	if err := checkNodePlacedOnStream(payload, shape.treeType); err != nil {
		return unprojectable(err)
	}

	out, err := c.apply(ctx, payload.TreeID, event, nodePlacedCall(payload, event.ID))
	if err != nil {
		return err
	}
	depth, ok := out.depthOf(payload.UserID)
	if !ok {
		return fmt.Errorf("apply_change for node_placed %s reported no depth for %s in tree %s", event.ID, payload.UserID, payload.TreeID)
	}
	return c.insert(ctx, event, TreeNodeRow{
		ID:         event.ID,
		TreeID:     payload.TreeID,
		UserID:     payload.UserID,
		ParentID:   &payload.ParentID,
		SponsorID:  &payload.SponsorID,
		Position:   payload.Position,
		Depth:      depth,
		EnrolledAt: payload.EnrolledAt,
	})
}

func (c *TreeEventConsumer) handleNodesChanged(ctx context.Context, shape treeShape, event platform.Event) error {
	var payload NodesChangedPayload
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		return unprojectable(fmt.Errorf("unmarshal nodes_changed payload: %w", err))
	}
	if err := checkStream(event, "nodes_changed", payload.TreeID, payload.Reason.UserID); err != nil {
		return unprojectable(err)
	}
	if err := checkNodesChangedShape(payload, shape.treeType); err != nil {
		return unprojectable(err)
	}
	out, err := c.apply(ctx, payload.TreeID, event, nodesChangedCall(payload, event.ID))
	if err != nil {
		return err
	}
	return c.projectChange(ctx, payload, event, out)
}

// projectChange stores what a nodes_changed event changed. The outcome cannot be
// rebuilt here, so the write outlives the caller's context.
func (c *TreeEventConsumer) projectChange(ctx context.Context, payload NodesChangedPayload, event platform.Event, out engineOutcome) error {
	projection := RemovalProjection{Users: out.removed, Responsored: out.responsored, Relocated: out.relocated,
		Tanked: out.tanked, EnteredAt: payload.ChangedAt}
	what := "remove node and re-sponsor recruits"
	if payload.Reason.Kind == changeReasonOperatorMove {
		what = "project the move of " + payload.Reason.UserID
	}
	rows := removalRows(projection)
	limit := c.removalFloor + time.Duration(rows)*c.removalPerRow
	writeCtx, cancelWrite := context.WithTimeout(context.WithoutCancel(ctx), limit)
	defer cancelWrite()
	if err := c.store.ProjectChange(writeCtx, payload.TreeID, projection, event.ID, event.Version); err != nil {
		if writeCtx.Err() != nil {
			return fmt.Errorf("%s: the projection's %s deadline, for %d rows, ended: %w: %w",
				what, limit, rows, writeCtx.Err(), err)
		}
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}

// handleEventRejected applies an operator's rejection of the event before it.
func (c *TreeEventConsumer) handleEventRejected(ctx context.Context, event platform.Event) error {
	var p EventRejectedPayload
	if err := json.Unmarshal(event.Payload, &p); err != nil {
		return fmt.Errorf("unmarshal event_rejected payload: %w", err)
	}
	for _, field := range []struct{ name, value string }{
		{"tree_id", p.TreeID},
		{"rejected_event_id", p.RejectedEventID},
		{"rejected_type", p.RejectedType},
		{"reason", p.Reason},
	} {
		if strings.TrimSpace(field.value) == "" {
			return fmt.Errorf("event_rejected %s has an empty %s", event.ID, field.name)
		}
	}
	if want := TreeStreamName(p.TreeID); event.Stream != want {
		return fmt.Errorf("event_rejected %s for tree %s arrived on stream %q, want %q", event.ID, p.TreeID, event.Stream, want)
	}
	if event.Version < 2 {
		return fmt.Errorf("event_rejected %s is at version %d, below 2", event.ID, event.Version)
	}
	if p.RejectedVersion != event.Version-1 {
		return fmt.Errorf("event_rejected %s at version %d names rejected version %d, not %d",
			event.ID, event.Version, p.RejectedVersion, event.Version-1)
	}
	if !rejectableEventTypes[p.RejectedType] {
		return fmt.Errorf("event_rejected %s names rejected type %q, which is not a rejectable tree event type",
			event.ID, p.RejectedType)
	}
	rejected, err := uuid.Parse(p.RejectedEventID)
	if err != nil {
		return fmt.Errorf("event_rejected %s names rejected_event_id %q, which is not a UUID: %w", event.ID, p.RejectedEventID, err)
	}
	if err := c.store.ProjectRejection(ctx, p.TreeID, rejected.String(), event.ID, event.Version); err != nil {
		return fmt.Errorf("project event_rejected %s: %w", event.ID, err)
	}
	return nil
}

// handleTankEntryDropped closes the dropped user's active holding-tank entry.
func (c *TreeEventConsumer) handleTankEntryDropped(ctx context.Context, shape treeShape, event platform.Event) error {
	var p TankEntryDroppedPayload
	if err := json.Unmarshal(event.Payload, &p); err != nil {
		return unprojectable(fmt.Errorf("unmarshal tank_entry_dropped payload: %w", err))
	}
	if err := checkStream(event, "tank_entry_dropped", p.TreeID, p.UserID); err != nil {
		return unprojectable(err)
	}
	if err := checkTankEntryDroppedShape(p); err != nil {
		return unprojectable(err)
	}
	if shape.treeType != treeTypeMatrix {
		return unprojectable(fmt.Errorf(
			"tank_entry_dropped %s for %s in tree %s is on a stream that records tree type %q; the holding tank takes a matrix tree",
			event.ID, p.UserID, p.TreeID, shape.treeType))
	}
	if err := c.store.ProjectTankDrop(ctx, p.TreeID, p.UserID, event.ID, event.Version); err != nil {
		return fmt.Errorf("project tank_entry_dropped %s for %s in tree %s: %w", event.ID, p.UserID, p.TreeID, err)
	}
	return nil
}

// isEngineCode reports whether err carries the given worker error code.
//
// errors.As rather than a type assertion, so a caller does not depend on how
// deeply the transport's error is wrapped.
func isEngineCode(err error, code string) bool {
	var e *EngineError
	return errors.As(err, &e) && e.Code == code
}

// sameUUID compares two identifiers by value rather than by spelling, so case
// and any other valid textual variation do not read as a disagreement. An
// identifier that does not parse cannot be confirmed equal to anything.
func sameUUID(a, b string) bool {
	ua, err := uuid.Parse(a)
	if err != nil {
		return false
	}
	ub, err := uuid.Parse(b)
	if err != nil {
		return false
	}
	return ua == ub
}

// storeWriteTimeout bounds a store write detached from the caller's context.
// WithoutCancel strips the deadline along with the cancellation, so without
// this the write has no bound at all.
const storeWriteTimeout = 5 * time.Second

// Defaults for a projection's deadline.
const (
	defaultRemovalFloor  = 5 * time.Second
	defaultRemovalPerRow = 100 * time.Microsecond
)

// removalRows returns how many rows projecting r writes.
func removalRows(r RemovalProjection) int {
	return len(r.Users) + len(r.Responsored) + len(r.Relocated) + len(r.Tanked)
}

// detachedWrite returns a context a store write can finish on after the caller
// has given up, still bounded so it cannot hang.
//
// Two reasons to detach. The write is the second half of an operation whose
// first half already committed, so abandoning it leaves a divergence no later
// run repairs. And a cancelled context makes pgx destroy the connection
// instead of returning it to the pool, so cancellation load leaks capacity.
func detachedWrite(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), storeWriteTimeout)
}

// detachedRead returns a context a read can finish on after the caller has
// given up, still bounded so it cannot hang.
func detachedRead(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), storeWriteTimeout)
}
