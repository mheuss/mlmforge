package networkengine

import "fmt"

// v1Removal plans the change set that removes one user.
type v1Removal struct {
	History  SponsorHistory
	Slots    TakenSlots
	sponsors SponsorChooser
}

func (r v1Removal) PlanRemoval(v TreeView, userID string, mode RemovalMode, sponsors SponsorChooser) ([]ChangeStep, error) {
	r.sponsors = sponsors
	x, ok := v.Node(userID)
	if !ok || !x.InSubtree {
		return nil, fmt.Errorf("plan removal: user %s is not in the viewed subtree", userID)
	}
	if x.ParentID == "" {
		return nil, &PolicyRefusal{Code: policyCodeCannotRemoveRoot, Message: fmt.Sprintf("user %s has no parent", userID)}
	}
	if v.Width() == 0 {
		if mode != RemovalLeaf {
			return nil, fmt.Errorf("plan removal: a unilevel or binary removal takes mode %q, not %q", RemovalLeaf, mode)
		}
		if len(x.Children) > 0 {
			return nil, &PolicyRefusal{Code: policyCodeHasChildren, Message: fmt.Sprintf("user %s has children %v", userID, x.Children)}
		}
		return r.planLeaf(v, x)
	}
	if v.Width() < 0 || v.Width() == 1 {
		return nil, fmt.Errorf("plan removal: the view of %s has width %d", userID, v.Width())
	}
	switch {
	case mode == RemovalPromoteEarliest && len(x.Children) == 0:
		return r.planLeaf(v, x)
	case mode == RemovalPromoteEarliest:
		return r.planPromote(v, x)
	case mode == RemovalHoldingTank:
		return r.planTank(v, x)
	default:
		return nil, fmt.Errorf("plan removal: a matrix removal takes mode %q or %q, not %q", RemovalPromoteEarliest, RemovalHoldingTank, mode)
	}
}

// planLeaf detaches a node with no children and repairs its recruits.
func (r v1Removal) planLeaf(v TreeView, x ViewNode) ([]ChangeStep, error) {
	cs := NewChangeSet().DetachLeaf(x.UserID)
	return r.repair(v, cs, []string{x.UserID})
}

// repair appends a set_sponsor for every recruit of the leaving users that
// stays, in the leaving users' order and then sponsored-list order.
func (r v1Removal) repair(v TreeView, cs *ChangeSet, leavingInOrder []string) ([]ChangeStep, error) {
	leaving := make(map[string]bool, len(leavingInOrder))
	for _, id := range leavingInOrder {
		leaving[id] = true
	}
	for _, id := range leavingInOrder {
		n, ok := v.Node(id)
		if !ok {
			return nil, fmt.Errorf("repair: leaving user %s is not in the view", id)
		}
		for _, recruit := range n.Sponsored {
			if leaving[recruit] {
				continue
			}
			sponsor, err := r.sponsors.ChooseSponsor(v, r.History, recruit, leaving)
			if err != nil {
				return nil, err
			}
			cs.SetSponsor(recruit, sponsor)
		}
	}
	return cs.Steps(), nil
}
