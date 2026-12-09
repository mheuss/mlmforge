package networkengine

import "slices"

// ChangeSet builds an ordered list of change steps.
type ChangeSet struct{ steps []ChangeStep }

// NewChangeSet returns an empty change set.
func NewChangeSet() *ChangeSet { return &ChangeSet{steps: []ChangeStep{}} }

// Root appends a place_root step.
func (c *ChangeSet) Root(user string, enrolledAt int64) *ChangeSet {
	c.steps = append(c.steps, ChangeStep{Kind: StepPlaceRoot, UserID: user, EnrolledAt: &enrolledAt})
	return c
}

// Place appends a place step.
func (c *ChangeSet) Place(user, parent string, position *int, sponsor string, enrolledAt int64) *ChangeSet {
	c.steps = append(c.steps, ChangeStep{Kind: StepPlace, UserID: user, ParentID: &parent, Position: copyPointer(position), SponsorID: &sponsor, EnrolledAt: &enrolledAt})
	return c
}

// Move appends a move step.
func (c *ChangeSet) Move(user, parent string, position *int) *ChangeSet {
	c.steps = append(c.steps, ChangeStep{Kind: StepMove, UserID: user, ParentID: &parent, Position: copyPointer(position)})
	return c
}

// DetachLeaf appends a detach_leaf step.
func (c *ChangeSet) DetachLeaf(user string) *ChangeSet {
	c.steps = append(c.steps, ChangeStep{Kind: StepDetachLeaf, UserID: user})
	return c
}

// DetachNode appends a detach_node step.
func (c *ChangeSet) DetachNode(user string) *ChangeSet {
	c.steps = append(c.steps, ChangeStep{Kind: StepDetachNode, UserID: user})
	return c
}

// DetachSubtree appends a detach_subtree step.
func (c *ChangeSet) DetachSubtree(user string, toTank bool) *ChangeSet {
	c.steps = append(c.steps, ChangeStep{Kind: StepDetachSubtree, UserID: user, ToTank: &toTank})
	return c
}

// SetSponsor appends a set_sponsor step.
func (c *ChangeSet) SetSponsor(user, sponsor string) *ChangeSet {
	c.steps = append(c.steps, ChangeStep{Kind: StepSetSponsor, UserID: user, SponsorID: &sponsor})
	return c
}

// Steps returns the steps in the order they were added.
func (c *ChangeSet) Steps() []ChangeStep {
	out := slices.Clone(c.steps)
	for i, s := range out {
		out[i].ParentID = copyPointer(s.ParentID)
		out[i].Position = copyPointer(s.Position)
		out[i].SponsorID = copyPointer(s.SponsorID)
		out[i].EnrolledAt = copyPointer(s.EnrolledAt)
		out[i].ToTank = copyPointer(s.ToTank)
	}
	return out
}

// copyPointer returns a pointer the caller does not share, or nil.
func copyPointer[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
