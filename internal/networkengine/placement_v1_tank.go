package networkengine

import "fmt"

// planTank detaches x's subtree into the holding tank and repairs the recruits outside it.
func (r v1Removal) planTank(v TreeView, x ViewNode) ([]ChangeStep, error) {
	members := []string{x.UserID}
	reached := map[string]bool{x.UserID: true}
	for i := 0; i < len(members); i++ {
		n, ok := v.Node(members[i])
		if !ok {
			return nil, fmt.Errorf("holding tank: %s is not in the view", members[i])
		}
		for _, c := range n.Children {
			child, ok := v.Node(c)
			switch {
			case !ok:
				return nil, fmt.Errorf("holding tank: child %s of %s is not in the view", c, n.UserID)
			case !child.InSubtree:
				return nil, fmt.Errorf("holding tank: child %s of %s is in the view but outside the viewed subtree", c, n.UserID)
			case reached[c]:
				return nil, fmt.Errorf("holding tank: child %s of %s was already reached", c, n.UserID)
			}
			reached[c] = true
			members = append(members, c)
		}
	}
	cs := NewChangeSet().DetachSubtree(x.UserID, true)
	return r.repair(v, cs, members)
}
