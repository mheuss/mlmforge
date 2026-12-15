package networkengine

import (
	"errors"
	"reflect"
	"testing"
)

type stubSlots struct {
	parent   string
	position int
	err      error
}

func (s stubSlots) ChooseSlot(TreeView, string) (string, int, error) {
	return s.parent, s.position, s.err
}

type stubRemoval struct {
	steps []ChangeStep
	got   *SponsorChooser
}

func (s stubRemoval) PlanRemoval(_ TreeView, _ string, _ RemovalMode, sponsors SponsorChooser) ([]ChangeStep, error) {
	*s.got = sponsors
	return s.steps, nil
}

type stubSponsors struct{ sponsor string }

func (s stubSponsors) ChooseSponsor(TreeView, SponsorHistory, string, map[string]bool) (string, error) {
	return s.sponsor, nil
}

// reverseTank lists the tank by user ID, highest first.
func reverseTank(a, b TankEntry) bool { return a.UserID > b.UserID }

func TestResolvePolicy_ReturnsV1ForEveryTreeShape(t *testing.T) {
	for _, shape := range []treeShape{{treeType: treeTypeUnilevel}, {treeType: treeTypeBinary}, {treeType: treeTypeMatrix, width: 3, spillover: "breadth_first"}} {
		p := resolvePolicy(shape, nil, nil)
		if _, ok := p.Slots.(v1Slots); !ok {
			t.Errorf("%s: Slots = %T, want v1Slots", shape.treeType, p.Slots)
		}
		if _, ok := p.Removal.(v1Removal); !ok {
			t.Errorf("%s: Removal = %T, want v1Removal", shape.treeType, p.Removal)
		}
		if _, ok := p.Sponsors.(v1Sponsors); !ok {
			t.Errorf("%s: Sponsors = %T, want v1Sponsors", shape.treeType, p.Sponsors)
		}
		if _, ok := p.TankSponsors.(v1TankSponsors); !ok {
			t.Errorf("%s: TankSponsors = %T, want v1TankSponsors", shape.treeType, p.TankSponsors)
		}
		if reflect.ValueOf(p.Tank).Pointer() != reflect.ValueOf(TankOrder(v1TankOrder)).Pointer() {
			t.Errorf("%s: Tank is not v1TankOrder", shape.treeType)
		}
	}
}

func TestPolicySeams_AStubSlotChooserDecidesThePlacement(t *testing.T) {
	p := resolvePolicy(treeShape{treeType: treeTypeMatrix, width: 2}, nil, nil)
	p.Slots = stubSlots{parent: "q", position: 1}
	v := testView(t, 2, nil, vrow("r", "", nil, 0, "", 1))

	got, err := planPlacement(v, p, "u", "r", 9)

	requireSteps(t, got, err, NewChangeSet().Place("u", "q", intPtr(1), "r", 9))
}

func TestPolicySeams_PlacementPassesASlotRefusalThrough(t *testing.T) {
	p := resolvePolicy(treeShape{treeType: treeTypeMatrix, width: 2}, nil, nil)
	refusal := &PolicyRefusal{Code: policyCodePositionRequired, Message: "stub"}
	p.Slots = stubSlots{err: refusal}
	v := testView(t, 2, nil, vrow("r", "", nil, 0, "", 1))

	got, err := planPlacement(v, p, "u", "r", 9)

	if got != nil {
		t.Errorf("steps = %v, want none", got)
	}
	var pr *PolicyRefusal
	if !errors.As(err, &pr) || pr != refusal {
		t.Fatalf("err = %v, want the stub's refusal", err)
	}
}

func TestPolicySeams_AStubRemovalPlannerDecidesTheChangeSet(t *testing.T) {
	p := resolvePolicy(treeShape{treeType: treeTypeMatrix, width: 2}, nil, nil)
	want := NewChangeSet().DetachLeaf("x")
	var handed SponsorChooser
	p.Removal = stubRemoval{steps: want.Steps(), got: &handed}
	p.Sponsors = stubSponsors{sponsor: "handed"}
	v := testView(t, 2, nil, vrow("r", "", nil, 0, "", 1))

	got, err := planRemoval(v, p, "x", RemovalHoldingTank)

	requireSteps(t, got, err, want)
	if handed != p.Sponsors {
		t.Errorf("the planner was handed sponsor chooser %#v, want the policy's %#v", handed, p.Sponsors)
	}
}

func TestPolicySeams_AStubSponsorChooserDecidesTheRepair(t *testing.T) {
	stub := stubSponsors{sponsor: "chosen"}
	p := resolvePolicy(treeShape{treeType: treeTypeUnilevel}, nil, nil)
	p.Sponsors = stub
	v := testView(t, 0, upline("s"), vrow("x", "p", nil, 1, "s", 5, "y"))

	got, err := planRemoval(v, p, "x", RemovalAttach)

	requireSteps(t, got, err, NewChangeSet().DetachLeaf("x").SetSponsor("y", "chosen"))
}

func TestPolicySeams_SortTankFollowsASwappedOrder(t *testing.T) {
	a := TankEntry{UserID: "a", EnteredVersion: 1}
	b := TankEntry{UserID: "b", EnteredVersion: 2}

	got := SortTank([]TankEntry{a, b}, reverseTank)

	if got[0].UserID != "b" || got[1].UserID != "a" {
		t.Fatalf("order = %+v, want b then a", got)
	}
}
