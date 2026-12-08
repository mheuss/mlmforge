package networkengine

// resolvePolicy returns the placement policy for a tree of the given shape.
func resolvePolicy(_ treeShape) Policy {
	return Policy{Slots: v1Slots{}, Removal: v1Removal{}, Sponsors: v1Sponsors{}, Tank: v1TankOrder}
}

// planPlacement returns the change set that places userID under sponsorID at p's chosen slot.
func planPlacement(v TreeView, p Policy, userID, sponsorID string, enrolledAt int64) ([]ChangeStep, error) {
	parent, position, err := p.Slots.ChooseSlot(v, sponsorID)
	if err != nil {
		return nil, err
	}
	return NewChangeSet().Place(userID, parent, &position, sponsorID, enrolledAt).Steps(), nil
}

// planRemoval returns the change set that removes userID in mode, repairing recruits with p's SponsorChooser.
func planRemoval(v TreeView, p Policy, userID string, mode RemovalMode) ([]ChangeStep, error) {
	return p.Removal.PlanRemoval(v, userID, mode, p.Sponsors)
}
