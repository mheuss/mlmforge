package networkengine

import (
	"fmt"
	"math"
	"time"

	"github.com/google/uuid"
)

// checkCanonicalID refuses a value that is not a canonical UUID, and refuses
// the nil UUID unless allowNil is set.
func checkCanonicalID(eventName, treeID, field, value string, allowNil bool) error {
	id, err := uuid.Parse(value)
	if err != nil || id.String() != value {
		return fmt.Errorf("%s in tree %s has %s %q, which is not a canonical UUID", eventName, treeID, field, value)
	}
	if id == uuid.Nil && !allowNil {
		return fmt.Errorf("%s in tree %s has the nil UUID as %s", eventName, treeID, field)
	}
	return nil
}

// checkRootAddedIDs refuses a root_added whose user_id or sponsor_id is not a
// canonical UUID, or whose user_id is the nil UUID.
func checkRootAddedIDs(p RootAddedPayload) error {
	if err := checkCanonicalID("root_added", p.TreeID, "user_id", p.UserID, false); err != nil {
		return err
	}
	return checkCanonicalID("root_added", p.TreeID, "sponsor_id", p.SponsorID, true)
}

// checkNodePlacedIDs refuses a node_placed whose user_id, parent_id or
// sponsor_id is not a canonical UUID, or is the nil UUID.
func checkNodePlacedIDs(p NodePlacedPayload) error {
	for _, f := range []struct{ name, value string }{
		{"user_id", p.UserID}, {"parent_id", p.ParentID}, {"sponsor_id", p.SponsorID},
	} {
		if err := checkCanonicalID("node_placed", p.TreeID, f.name, f.value, false); err != nil {
			return err
		}
	}
	return nil
}

// Tree event type constants for the EventStore type field.
const (
	EventTypeRootAdded        = "tree.root_added"
	EventTypeNodePlaced       = "tree.node_placed"
	EventTypeNodeRemoved      = "tree.node_removed"
	EventTypeNodesChanged     = "tree.nodes_changed"
	EventTypeEventRejected    = "tree.event_rejected"
	EventTypeTankEntryDropped = "tree.tank_entry_dropped"
)

// TreeStreamName returns the EventStore stream name for a tree.
// Format: "tree-{treeID}" following the EventStore stream naming convention.
func TreeStreamName(treeID string) string {
	return "tree-" + treeID
}

// RootAddedPayload is the event payload when the first node is placed in a tree.
//
// TreeType names the tree's structure. MatrixWidth and MatrixSpillover are set
// exactly when TreeType is matrix.
type RootAddedPayload struct {
	TreeID          string    `json:"tree_id"`
	UserID          string    `json:"user_id"`
	SponsorID       string    `json:"sponsor_id"`
	EnrolledAt      time.Time `json:"enrolled_at"`
	TreeType        string    `json:"tree_type"`
	MatrixWidth     *int      `json:"matrix_width,omitempty"`
	MatrixSpillover *string   `json:"matrix_spillover,omitempty"`
}

// Tree structure types, as carried in tree events and checked by
// supportedTreeTypes. Raw string literals invite wrong-case drift.
const (
	treeTypeUnilevel = "unilevel"
	treeTypeBinary   = "binary"
	treeTypeMatrix   = "matrix"
)

// NodePlacedPayload is the event payload when a node is placed under a parent.
//
// TreeType is required and names the structure the tree was created with
// (unilevel, binary, matrix). An event with a missing or unknown type is
// rejected before projection.
//
// For matrix and binary trees, Position is required. Unilevel events must
// omit Position: unilevel trees have no slots. Placement is the producer's
// decision (ADR-020); the consumer never lets the engine invent one.
type NodePlacedPayload struct {
	TreeID     string    `json:"tree_id"`
	UserID     string    `json:"user_id"`
	ParentID   string    `json:"parent_id"`
	SponsorID  string    `json:"sponsor_id"`
	Position   *int      `json:"position,omitempty"`
	TreeType   string    `json:"tree_type"`
	EnrolledAt time.Time `json:"enrolled_at"`
}

// checkNodePlacedShape refuses a node_placed payload whose tree type or
// position the engine cannot apply as written.
func checkNodePlacedShape(payload NodePlacedPayload) error {
	if !supportedTreeTypes[payload.TreeType] {
		return fmt.Errorf("node_placed for %s in tree %s has unsupported tree_type %q",
			payload.UserID, payload.TreeID, payload.TreeType)
	}
	if payload.Position != nil && *payload.Position < 0 {
		return fmt.Errorf("node_placed for %s in tree %s has negative position %d",
			payload.UserID, payload.TreeID, *payload.Position)
	}
	switch payload.TreeType {
	case treeTypeMatrix:
		// The width bound needs the tree's configured width, which this
		// payload does not carry (HEU-554). The engine still enforces it.
		// The u8 ceiling needs no width: no matrix can have a slot above
		// math.MaxUint8, so anything larger is rejected here.
		if payload.Position == nil {
			return fmt.Errorf("matrix node_placed for %s in tree %s has no position; matrix events must carry explicit placement",
				payload.UserID, payload.TreeID)
		}
		if *payload.Position > math.MaxUint8 {
			return fmt.Errorf("matrix node_placed for %s in tree %s has position %d above the %d slot ceiling",
				payload.UserID, payload.TreeID, *payload.Position, math.MaxUint8)
		}
	case treeTypeBinary:
		if payload.Position == nil || *payload.Position > 1 {
			return fmt.Errorf("binary node_placed for %s in tree %s needs position 0 or 1",
				payload.UserID, payload.TreeID)
		}
	case treeTypeUnilevel:
		if payload.Position != nil {
			return fmt.Errorf("unilevel node_placed for %s in tree %s carries position %d; unilevel trees have no slots",
				payload.UserID, payload.TreeID, *payload.Position)
		}
	default:
		// A new type must fail here loudly until its position rule is
		// decided, not fall through and admit whatever the event carries.
		return fmt.Errorf("node_placed for %s in tree %s has type %q with no position rule (add one to checkNodePlacedShape)",
			payload.UserID, payload.TreeID, payload.TreeType)
	}
	return nil
}

// checkNodePlacedOnStream refuses a node_placed payload whose tree type is not
// streamType, or whose shape checkNodePlacedShape refuses.
func checkNodePlacedOnStream(p NodePlacedPayload, streamType string) error {
	if p.TreeType != streamType {
		return fmt.Errorf("node_placed for %s in tree %s has tree_type %q, and the stream records tree type %s",
			p.UserID, p.TreeID, p.TreeType, streamType)
	}
	return checkNodePlacedShape(p)
}

// TankEntryDroppedPayload is the payload of a tree.tank_entry_dropped event.
type TankEntryDroppedPayload struct {
	TreeID    string    `json:"tree_id"`
	UserID    string    `json:"user_id"`
	DroppedAt time.Time `json:"dropped_at"`
}

// checkTankEntryDroppedIDs refuses a tank_entry_dropped whose tree_id or
// user_id is not a canonical, non-nil UUID.
func checkTankEntryDroppedIDs(p TankEntryDroppedPayload) error {
	for _, f := range []struct{ name, value string }{{"tree_id", p.TreeID}, {"user_id", p.UserID}} {
		if err := checkCanonicalID("tank_entry_dropped", p.TreeID, f.name, f.value, false); err != nil {
			return err
		}
	}
	return nil
}

// checkTankEntryDroppedShape refuses a tank_entry_dropped whose tree_id or
// user_id is not a canonical, non-nil UUID, or whose dropped_at is zero.
func checkTankEntryDroppedShape(p TankEntryDroppedPayload) error {
	if err := checkTankEntryDroppedIDs(p); err != nil {
		return err
	}
	if p.DroppedAt.IsZero() {
		return fmt.Errorf("tank_entry_dropped for %s in tree %s has a zero dropped_at", p.UserID, p.TreeID)
	}
	return nil
}

// Values a nodes_changed payload carries.
const (
	nodesChangedSchema       = 1
	changeReasonRemove       = "remove"
	changeReasonOperatorMove = "operator_move"
	policyNameV1             = "v1"
	policyNameOperator       = "operator"
)

// ChangeReason says what request a change set answers.
type ChangeReason struct {
	Kind   string      `json:"kind"`
	UserID string      `json:"user_id"`
	Mode   RemovalMode `json:"mode,omitempty"`
}

// NodesChangedPayload is the event payload of a tree.nodes_changed change set.
type NodesChangedPayload struct {
	Schema    int          `json:"schema"`
	TreeID    string       `json:"tree_id"`
	TreeType  string       `json:"tree_type"`
	ChangedAt time.Time    `json:"changed_at"`
	Steps     []ChangeStep `json:"steps"`
	Reason    ChangeReason `json:"reason"`
	Policy    string       `json:"policy"`
}

// changeStepIDs names the ID fields each step kind of a nodes_changed carries.
var changeStepIDs = map[string][]string{
	StepMove:          {"user_id", "parent_id"},
	StepDetachLeaf:    {"user_id"},
	StepDetachNode:    {"user_id"},
	StepDetachSubtree: {"user_id"},
	StepSetSponsor:    {"user_id", "sponsor_id"},
}

// checkNodesChangedShape refuses a nodes_changed payload that is not valid for
// a stream recording streamType.
func checkNodesChangedShape(p NodesChangedPayload, streamType string) error {
	if p.Schema != nodesChangedSchema {
		return fmt.Errorf("nodes_changed in tree %s has schema %d, not %d", p.TreeID, p.Schema, nodesChangedSchema)
	}
	if p.TreeType != streamType {
		return fmt.Errorf("nodes_changed in tree %s has tree_type %q, and the stream records tree type %s",
			p.TreeID, p.TreeType, streamType)
	}
	if p.ChangedAt.IsZero() {
		return fmt.Errorf("nodes_changed in tree %s has no changed_at", p.TreeID)
	}
	detaches := 0
	for i, step := range p.Steps {
		if err := checkChangeStep(p, i, step); err != nil {
			return err
		}
		switch step.Kind {
		case StepDetachLeaf, StepDetachNode, StepDetachSubtree:
			detaches++
		}
	}
	switch p.Reason.Kind {
	case changeReasonRemove:
		if detaches == 0 {
			return fmt.Errorf("nodes_changed in tree %s has %d steps, and none detaches a user", p.TreeID, len(p.Steps))
		}
		return nil
	case changeReasonOperatorMove:
		return checkOperatorMoveSteps(p)
	default:
		return fmt.Errorf("nodes_changed in tree %s has reason kind %q, which is neither %q nor %q",
			p.TreeID, p.Reason.Kind, changeReasonRemove, changeReasonOperatorMove)
	}
}

// checkOperatorMoveSteps refuses an operator move that is not one move of its
// reason's user.
func checkOperatorMoveSteps(p NodesChangedPayload) error {
	if len(p.Steps) != 1 || p.Steps[0].Kind != StepMove {
		kinds := make([]string, len(p.Steps))
		for i, step := range p.Steps {
			kinds[i] = step.Kind
		}
		return fmt.Errorf("nodes_changed in tree %s has reason kind %q and steps %v, not one move",
			p.TreeID, p.Reason.Kind, kinds)
	}
	if p.Steps[0].UserID != p.Reason.UserID {
		return fmt.Errorf("nodes_changed in tree %s has reason user_id %s and its move step moves %s",
			p.TreeID, p.Reason.UserID, p.Steps[0].UserID)
	}
	return nil
}

// checkChangeStep refuses step i of p when its kind, IDs, position or to_tank
// is not valid.
func checkChangeStep(p NodesChangedPayload, i int, step ChangeStep) error {
	name := fmt.Sprintf("nodes_changed step %d (%s)", i, step.Kind)
	fields, ok := changeStepIDs[step.Kind]
	if !ok {
		return fmt.Errorf("%s in tree %s has a kind nodes_changed does not carry", name, p.TreeID)
	}
	ids := map[string]string{"user_id": step.UserID, "parent_id": derefID(step.ParentID), "sponsor_id": derefID(step.SponsorID)}
	for _, field := range fields {
		if err := checkCanonicalID(name, p.TreeID, field, ids[field], false); err != nil {
			return err
		}
	}
	if (step.Kind == StepDetachSubtree) != (step.ToTank != nil) {
		return fmt.Errorf("%s in tree %s: to_tank set=%t; only a detach_subtree step carries it", name, p.TreeID, step.ToTank != nil)
	}
	if step.Kind != StepMove {
		return nil
	}
	return checkMovePosition(name, p, step)
}

// topSlots gives the highest slot any tree of a type can have. A type with no
// slots has no entry.
var topSlots = map[string]int{treeTypeBinary: 1, treeTypeMatrix: math.MaxUint8}

// checkMovePosition refuses a move step whose position its tree type does not allow.
func checkMovePosition(name string, p NodesChangedPayload, step ChangeStep) error {
	ceiling, slotted := topSlots[p.TreeType]
	switch {
	case !slotted && step.Position != nil:
		return fmt.Errorf("%s of %s in tree %s carries position %d; %s trees have no slots",
			name, step.UserID, p.TreeID, *step.Position, p.TreeType)
	case !slotted:
		return nil
	case step.Position == nil:
		return fmt.Errorf("%s of %s in tree %s has no position", name, step.UserID, p.TreeID)
	case *step.Position < 0 || *step.Position > ceiling:
		return fmt.Errorf("%s of %s in tree %s has position %d, outside 0 to %d",
			name, step.UserID, p.TreeID, *step.Position, ceiling)
	}
	return nil
}

// EventRejectedPayload is the event payload when an operator rejects a
// tree stream's last event. RejectedVersion is the rejection's own version
// minus one.
type EventRejectedPayload struct {
	TreeID          string `json:"tree_id"`
	RejectedEventID string `json:"rejected_event_id"`
	RejectedVersion int64  `json:"rejected_version"`
	RejectedType    string `json:"rejected_type"`
	Reason          string `json:"reason"`
}

// rejectableEventTypes are the event types a rejection may name.
var rejectableEventTypes = map[string]bool{
	EventTypeRootAdded:        true,
	EventTypeNodePlaced:       true,
	EventTypeNodesChanged:     true,
	EventTypeTankEntryDropped: true,
}
