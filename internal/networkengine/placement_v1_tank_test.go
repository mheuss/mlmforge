package networkengine

import "testing"

func TestV1PlanRemoval_HoldingTankDetachesTheSubtreeAndRepairsOutsideRecruits(t *testing.T) {
	v := testView(t, 2, upline("p"),
		vrow("x", "p", intPtr(1), 1, "p", 5, "a", "z"),
		vrow("a", "x", intPtr(0), 2, "x", 6, "b", "w"),
		vrow("b", "x", intPtr(1), 2, "a", 7))
	got, err := planV1Removal(v, "x", RemovalHoldingTank)
	requireSteps(t, got, err, NewChangeSet().DetachSubtree("x", true).SetSponsor("z", "p").SetSponsor("w", "p"))
}

func TestV1PlanRemoval_HoldingTankOnALeafStillUsesTheTank(t *testing.T) {
	v := testView(t, 2, upline("p"), vrow("x", "p", intPtr(0), 1, "p", 5))
	got, err := planV1Removal(v, "x", RemovalHoldingTank)
	requireSteps(t, got, err, NewChangeSet().DetachSubtree("x", true))
}

func TestV1PlanRemoval_HoldingTankRepairsMembersBreadthFirstInSlotOrder(t *testing.T) {
	v := testView(t, 2, upline("p"),
		vrow("x", "p", intPtr(1), 1, "p", 5, "a", "b", "ox"),
		vrow("a", "x", intPtr(0), 2, "x", 6, "c", "oa"),
		vrow("b", "x", intPtr(1), 2, "x", 7, "ob"),
		vrow("c", "a", intPtr(0), 3, "a", 8, "oc"))
	got, err := planV1Removal(v, "x", RemovalHoldingTank)
	requireSteps(t, got, err, NewChangeSet().DetachSubtree("x", true).
		SetSponsor("ox", "p").SetSponsor("oa", "p").SetSponsor("ob", "p").SetSponsor("oc", "p"))
}
