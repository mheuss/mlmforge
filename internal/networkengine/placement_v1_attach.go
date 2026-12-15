package networkengine

import (
	"fmt"
	"strings"
)

// planAttach moves x's children under x's placement parent, or refuses when
// they do not fit there.
func (r v1Removal) planAttach(v TreeView, x ViewNode) ([]ChangeStep, error) {
	if len(x.Children) == 0 {
		return r.planLeaf(v, x)
	}
	children := make([]ViewNode, 0, len(x.Children))
	for _, id := range x.Children {
		c, ok := v.Node(id)
		if !ok {
			return nil, fmt.Errorf("plan removal: child %s of %s is not in the view", id, x.UserID)
		}
		if (c.Position == nil) != (x.Position == nil) {
			return nil, fmt.Errorf("plan removal: %s has position %s and its child %s has position %s; a view's nodes are all slotted or all unslotted",
				x.UserID, positionText(x.Position), id, positionText(c.Position))
		}
		children = append(children, c)
	}
	cs := NewChangeSet().DetachNode(x.UserID)
	if x.Position == nil {
		for _, c := range children {
			cs.Move(c.UserID, x.ParentID, nil)
		}
		return r.repair(v, cs, []string{x.UserID})
	}
	if len(children) > 1 {
		return nil, r.downlineDoesNotFit(v, x, children)
	}
	cs.Move(children[0].UserID, x.ParentID, x.Position)
	return r.repair(v, cs, []string{x.UserID})
}

// downlineDoesNotFit refuses x's removal. It names each child's slot, the
// freed slot the rule uses, the parent's other free slots and the shortfall.
func (r v1Removal) downlineDoesNotFit(v TreeView, x ViewNode, children []ViewNode) error {
	if r.Slots == nil {
		return fmt.Errorf("plan removal: %d children of %s need a slot under %s, and the planner has no slot reader to name %s's free slots",
			len(children), x.UserID, x.ParentID, x.ParentID)
	}
	taken, err := r.Slots.TakenSlots(x.ParentID)
	if err != nil {
		return fmt.Errorf("plan removal: read the slots under %s: %w", x.ParentID, err)
	}
	held := make(map[int]bool, len(taken))
	for _, s := range taken {
		held[s] = true
	}
	if !held[*x.Position] {
		return fmt.Errorf("plan removal: the slots read under %s are %v, which do not hold %s's slot %d",
			x.ParentID, taken, x.UserID, *x.Position)
	}
	width := v.Width()
	if width == 0 {
		width = 2
	}
	free := []int{}
	for s := range width {
		if !held[s] {
			free = append(free, s)
		}
	}
	named := make([]string, len(children))
	for i, c := range children {
		named[i] = fmt.Sprintf("%s in slot %d", c.UserID, *c.Position)
	}
	others := fmt.Sprintf("%s has no other free slots", x.ParentID)
	if len(free) > 0 {
		others = fmt.Sprintf("%s also has free slots %v, where a child can be moved first", x.ParentID, free)
	}
	return &PolicyRefusal{Code: policyCodeRemovalDownlineDoesNotFit, Message: fmt.Sprintf(
		"cannot remove %s: %d children (%s) need a slot under %s, %s's placement parent; only %s's freed slot %d counts; %s; shortfall %d",
		x.UserID, len(children), strings.Join(named, ", "), x.ParentID, x.UserID, x.UserID, *x.Position, others, len(children)-1)}
}
