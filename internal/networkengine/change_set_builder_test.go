package networkengine

import (
	"context"
	"testing"
)

// changeSet builds a list of change steps for tests.
type changeSet struct{ steps []ChangeStep }

func newChangeSet() *changeSet { return &changeSet{steps: []ChangeStep{}} }

func (c *changeSet) root(user string, enrolledAt int64) *changeSet {
	c.steps = append(c.steps, ChangeStep{Kind: StepPlaceRoot, UserID: user, EnrolledAt: &enrolledAt})
	return c
}

func (c *changeSet) place(user, parent string, position *int, sponsor string, enrolledAt int64) *changeSet {
	c.steps = append(c.steps, ChangeStep{Kind: StepPlace, UserID: user, ParentID: &parent, Position: position, SponsorID: &sponsor, EnrolledAt: &enrolledAt})
	return c
}

func (c *changeSet) move(user, parent string, position *int) *changeSet {
	c.steps = append(c.steps, ChangeStep{Kind: StepMove, UserID: user, ParentID: &parent, Position: position})
	return c
}

func (c *changeSet) detachLeaf(user string) *changeSet {
	c.steps = append(c.steps, ChangeStep{Kind: StepDetachLeaf, UserID: user})
	return c
}

func (c *changeSet) detachNode(user string) *changeSet {
	c.steps = append(c.steps, ChangeStep{Kind: StepDetachNode, UserID: user})
	return c
}

func (c *changeSet) detachSubtree(user string, toTank bool) *changeSet {
	c.steps = append(c.steps, ChangeStep{Kind: StepDetachSubtree, UserID: user, ToTank: &toTank})
	return c
}

func (c *changeSet) setSponsor(user, sponsor string) *changeSet {
	c.steps = append(c.steps, ChangeStep{Kind: StepSetSponsor, UserID: user, SponsorID: &sponsor})
	return c
}

func (c *changeSet) apply(t *testing.T, client *EngineClient, structure string) ApplyChangeResult {
	t.Helper()
	r, err := client.ApplyChange(context.Background(), structure, c.steps, "test-event")
	if err != nil {
		t.Fatalf("apply_change: %v", err)
	}
	return r
}

func TestChangeSetBuilder_EmitsEveryStepKind(t *testing.T) {
	steps := newChangeSet().
		root("r", 1).
		place("p", "r", intPtr(1), "r", 2).
		move("p", "q", intPtr(0)).
		detachLeaf("a").
		detachNode("b").
		detachSubtree("c", true).
		setSponsor("d", "e").
		steps

	kinds := []string{StepPlaceRoot, StepPlace, StepMove, StepDetachLeaf, StepDetachNode, StepDetachSubtree, StepSetSponsor}
	if len(steps) != len(kinds) {
		t.Fatalf("got %d steps, want %d", len(steps), len(kinds))
	}
	for i, k := range kinds {
		if steps[i].Kind != k {
			t.Errorf("step %d kind = %q, want %q", i, steps[i].Kind, k)
		}
	}
	str := func(p *string) string {
		if p == nil {
			return "<nil>"
		}
		return *p
	}
	num := func(p *int) int {
		if p == nil {
			return -1
		}
		return *p
	}
	if s := steps[0]; s.UserID != "r" || s.EnrolledAt == nil || *s.EnrolledAt != 1 || s.ParentID != nil || s.SponsorID != nil {
		t.Errorf("root = %+v", s)
	}
	if s := steps[1]; s.UserID != "p" || str(s.ParentID) != "r" || num(s.Position) != 1 || str(s.SponsorID) != "r" || s.EnrolledAt == nil || *s.EnrolledAt != 2 {
		t.Errorf("place = %+v", s)
	}
	if s := steps[2]; s.UserID != "p" || str(s.ParentID) != "q" || num(s.Position) != 0 || s.SponsorID != nil {
		t.Errorf("move = %+v", s)
	}
	if s := steps[3]; s.UserID != "a" || s.ParentID != nil {
		t.Errorf("detach_leaf = %+v", s)
	}
	if s := steps[4]; s.UserID != "b" || s.ParentID != nil {
		t.Errorf("detach_node = %+v", s)
	}
	if s := steps[5]; s.UserID != "c" || s.ToTank == nil || !*s.ToTank {
		t.Errorf("detach_subtree = %+v", s)
	}
	if s := steps[6]; s.UserID != "d" || str(s.SponsorID) != "e" || s.ParentID != nil {
		t.Errorf("set_sponsor = %+v", s)
	}
}
