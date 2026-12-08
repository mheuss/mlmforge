package networkengine

import (
	"reflect"
	"testing"
)

type stubSlots struct {
	parent   string
	position int
}

func (s stubSlots) ChooseSlot(TreeView, string) (string, int, error) {
	return s.parent, s.position, nil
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
		p := resolvePolicy(shape)
		if _, ok := p.Slots.(v1Slots); !ok {
			t.Errorf("%s: Slots = %T, want v1Slots", shape.treeType, p.Slots)
		}
		if _, ok := p.Removal.(v1Removal); !ok {
			t.Errorf("%s: Removal = %T, want v1Removal", shape.treeType, p.Removal)
		}
		if _, ok := p.Sponsors.(v1Sponsors); !ok {
			t.Errorf("%s: Sponsors = %T, want v1Sponsors", shape.treeType, p.Sponsors)
		}
		if reflect.ValueOf(p.Tank).Pointer() != reflect.ValueOf(TankOrder(v1TankOrder)).Pointer() {
			t.Errorf("%s: Tank is not v1TankOrder", shape.treeType)
		}
	}
}

func TestPolicySeams_AStubSlotChooserDecidesThePlacement(t *testing.T) {
	p := resolvePolicy(treeShape{treeType: treeTypeMatrix, width: 2})
	p.Slots = stubSlots{parent: "q", position: 1}
	v := testView(t, 2, nil, vrow("r", "", nil, 0, "", 1))

	got, err := planPlacement(v, p, "u", "r", 9)

	requireSteps(t, got, err, NewChangeSet().Place("u", "q", intPtr(1), "r", 9))
}

func TestPolicySeams_AStubRemovalPlannerDecidesTheChangeSet(t *testing.T) {
	p := resolvePolicy(treeShape{treeType: treeTypeMatrix, width: 2})
	want := NewChangeSet().DetachLeaf("x")
	var handed SponsorChooser
	p.Removal = stubRemoval{steps: want.Steps(), got: &handed}
	v := testView(t, 2, nil, vrow("r", "", nil, 0, "", 1))

	got, err := planRemoval(v, p, "x", RemovalHoldingTank)

	requireSteps(t, got, err, want)
	if _, ok := handed.(v1Sponsors); !ok {
		t.Errorf("the planner was handed sponsor chooser %T, want the policy's v1Sponsors", handed)
	}
}

func TestPolicySeams_AStubSponsorChooserDecidesTheRepair(t *testing.T) {
	stub := stubSponsors{sponsor: "chosen"}
	p := resolvePolicy(treeShape{treeType: treeTypeUnilevel})
	p.Sponsors = stub
	v := testView(t, 0, upline("s"), vrow("x", "p", nil, 1, "s", 5, "y"))

	got, err := planRemoval(v, p, "x", RemovalLeaf)

	requireSteps(t, got, err, NewChangeSet().DetachLeaf("x").SetSponsor("y", "chosen"))
}

func TestPolicySeams_AStubTankOrderDecidesTheListing(t *testing.T) {
	p := resolvePolicy(treeShape{treeType: treeTypeMatrix, width: 2})
	p.Tank = reverseTank
	a := TankEntry{UserID: "a", EnteredVersion: 1}
	b := TankEntry{UserID: "b", EnteredVersion: 2}

	got := SortTank([]TankEntry{a, b}, p.Tank)

	if got[0].UserID != "b" || got[1].UserID != "a" {
		t.Fatalf("order = %+v, want b then a", got)
	}
}
