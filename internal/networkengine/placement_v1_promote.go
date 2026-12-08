package networkengine

import (
	"fmt"
	"slices"
)

// planPromote moves x's earliest-enrolled child into x's slot and re-homes
// the other children under it, breadth-first.
func (r v1Removal) planPromote(v TreeView, x ViewNode) ([]ChangeStep, error) {
	if x.Position == nil {
		return nil, fmt.Errorf("plan removal: matrix node %s has no position", x.UserID)
	}
	g, err := gridFrom(v, x.UserID)
	if err != nil {
		return nil, err
	}
	children := slices.DeleteFunc(slices.Clone(g.slots[x.UserID]), func(c string) bool { return c == "" })
	promoted := children[0]
	earliest, _ := v.Node(promoted)
	for _, c := range children[1:] {
		// Strictly earlier, so a tie keeps the lowest slot.
		if n, _ := v.Node(c); n.EnrolledAt < earliest.EnrolledAt {
			promoted, earliest = c, n
		}
	}
	cs := NewChangeSet().DetachNode(x.UserID).Move(promoted, x.ParentID, x.Position)
	for _, c := range children {
		if c == promoted {
			continue
		}
		parent, at, err := g.firstOpenSlot(promoted)
		if err != nil {
			return nil, err
		}
		g.slots[parent][at] = c
		cs.Move(c, parent, &at)
	}
	return r.repair(v, cs, []string{x.UserID})
}
