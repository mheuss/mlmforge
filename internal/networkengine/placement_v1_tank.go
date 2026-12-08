package networkengine

// planTank detaches x's subtree into the holding tank and repairs the recruits outside it.
func (r v1Removal) planTank(v TreeView, x ViewNode) ([]ChangeStep, error) {
	members := []string{x.UserID}
	for i := 0; i < len(members); i++ {
		n, _ := v.Node(members[i])
		members = append(members, n.Children...)
	}
	cs := NewChangeSet().DetachSubtree(x.UserID, true)
	return r.repair(v, cs, members)
}
