package networkengine

import (
	"context"
	"fmt"
)

const engineCodeTreeExists = "TREE_EXISTS"

// engineOutcome is what an engine call returned beyond its error.
type engineOutcome struct {
	responsored []Responsored
	relocated   []RelocatedNode
	removed     []string
}

// engineCall is the engine mutation one tree event makes.
type engineCall struct {
	op     string
	userID string
	apply  func(ctx context.Context, engine TreeMutator) (engineOutcome, error)
}

// depthOf returns the depth the call left userID at, when it placed or moved them.
func (o engineOutcome) depthOf(userID string) (int, bool) {
	for _, m := range o.relocated {
		if sameUUID(m.UserID, userID) {
			return m.Depth, true
		}
	}
	return 0, false
}

// changeSetCall returns the engine call that applies steps to tree for eventID.
// userID names the user in errors.
func changeSetCall(tree, eventID, userID string, steps []ChangeStep) engineCall {
	return engineCall{op: "apply_change", userID: userID,
		apply: func(ctx context.Context, engine TreeMutator) (engineOutcome, error) {
			r, err := engine.ApplyChange(ctx, tree, steps, eventID)
			if err != nil {
				return engineOutcome{}, err
			}
			return changeOutcome(steps, r), nil
		}}
}

// changeOutcome returns what applying steps changed, given apply's result.
func changeOutcome(steps []ChangeStep, r ApplyChangeResult) engineOutcome {
	out := engineOutcome{removed: r.Tombstoned}
	for _, m := range r.Moved {
		out.relocated = append(out.relocated, RelocatedNode{UserID: m.UserID, ParentID: m.ParentID,
			Position: copyPointer(m.Position), Depth: int(m.Depth)})
	}
	gone := make(map[string]bool, len(r.Tombstoned))
	for _, id := range r.Tombstoned {
		gone[id] = true
	}
	// A user's last set_sponsor wins, and a detached user keeps its stored sponsor.
	at := map[string]int{}
	for _, step := range steps {
		if step.Kind != StepSetSponsor || gone[step.UserID] {
			continue
		}
		moved := Responsored{UserID: step.UserID, NewSponsorID: *step.SponsorID}
		if i, seen := at[step.UserID]; seen {
			out.responsored[i] = moved
			continue
		}
		at[step.UserID] = len(out.responsored)
		out.responsored = append(out.responsored, moved)
	}
	return out
}

// rootSteps returns the change set a root_added event makes.
func rootSteps(p RootAddedPayload) []ChangeStep {
	return NewChangeSet().Root(p.UserID, p.EnrolledAt.Unix()).Steps()
}

// placedSteps returns the change set a node_placed event makes.
func placedSteps(p NodePlacedPayload) []ChangeStep {
	return NewChangeSet().Place(p.UserID, p.ParentID, p.Position, p.SponsorID, p.EnrolledAt.Unix()).Steps()
}

// rootAddedCall returns the engine call the root_added event eventID makes.
func rootAddedCall(p RootAddedPayload, eventID string) engineCall {
	return changeSetCall(p.TreeID, eventID, p.UserID, rootSteps(p))
}

// nodePlacedCall returns the engine call the node_placed event eventID makes.
func nodePlacedCall(p NodePlacedPayload, eventID string) engineCall {
	return changeSetCall(p.TreeID, eventID, p.UserID, placedSteps(p))
}

// nodesChangedCall returns the engine call the nodes_changed event eventID makes.
func nodesChangedCall(p NodesChangedPayload, eventID string) engineCall {
	return changeSetCall(p.TreeID, eventID, p.Reason.UserID, p.Steps)
}

// nodeRemovedCall returns the engine call a node_removed event makes in a tree
// of treeType.
func nodeRemovedCall(p NodeRemovedPayload, treeType string) (engineCall, error) {
	if treeType == treeTypeMatrix {
		if p.PruningMode == "" {
			return engineCall{}, fmt.Errorf(
				"node_removed for %s in tree %s: the caller names the tree matrix, and the payload carries no pruning mode",
				p.UserID, p.TreeID)
		}
		return engineCall{op: "remove_node", userID: p.UserID,
			apply: func(ctx context.Context, engine TreeMutator) (engineOutcome, error) {
				r, err := engine.RemoveMatrixNode(ctx, p.TreeID, p.UserID, p.PruningMode)
				if err != nil {
					return engineOutcome{}, err
				}
				removed := []string{p.UserID}
				if p.PruningMode == PruningHoldingTank {
					removed = r.MovedToTank
				}
				out := engineOutcome{responsored: r.Responsored, removed: removed}
				for _, m := range r.Relocated {
					out.relocated = append(out.relocated, RelocatedNode{UserID: m.UserID, ParentID: m.ParentID,
						Position: &m.Position, Depth: m.Depth})
				}
				return out, nil
			}}, nil
	}
	return engineCall{op: "remove_node", userID: p.UserID,
		apply: func(ctx context.Context, engine TreeMutator) (engineOutcome, error) {
			moved, err := engine.RemoveNode(ctx, p.TreeID, p.UserID)
			return engineOutcome{responsored: moved, removed: []string{p.UserID}}, err
		}}, nil
}
