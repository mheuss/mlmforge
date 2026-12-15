package networkengine

// resolvePolicy returns the placement policy for a tree of the given shape,
// reading past sponsors from h.
func resolvePolicy(_ treeShape, h SponsorHistory) Policy {
	return Policy{Name: policyNameV1, Slots: v1Slots{}, Removal: v1Removal{History: h}, Sponsors: v1Sponsors{},
		TankSponsors: v1TankSponsors{}, Tank: v1TankOrder}
}

// sponsorHistoryFunc is a SponsorHistory from a function.
type sponsorHistoryFunc func(userID string) (sponsorID string, found bool, err error)

// SponsorOf calls f.
func (f sponsorHistoryFunc) SponsorOf(userID string) (string, bool, error) { return f(userID) }

// treeMembershipFunc is a TreeMembership from a function.
type treeMembershipFunc func(userID string) (bool, error)

// InTree calls f.
func (f treeMembershipFunc) InTree(userID string) (bool, error) { return f(userID) }

// planPlacement returns the change set that places userID, sponsored by sponsorID, at the slot p chooses.
func planPlacement(v TreeView, p Policy, userID, sponsorID string, enrolledAt int64) ([]ChangeStep, error) {
	parent, position, err := p.Slots.ChooseSlot(v, sponsorID)
	if err != nil {
		return nil, err
	}
	return NewChangeSet().Place(userID, parent, &position, sponsorID, enrolledAt).Steps(), nil
}

// planRemoval returns p's removal plan for userID in mode.
func planRemoval(v TreeView, p Policy, userID string, mode RemovalMode) ([]ChangeStep, error) {
	return p.Removal.PlanRemoval(v, userID, mode, p.Sponsors)
}
