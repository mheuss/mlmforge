package networkengine

import "testing"

func TestV1PlanRemoval_PromoteMovesTheEarliestChildAndSpillsTheRest(t *testing.T) {
	v := testView(t, 2, upline("p"),
		vrow("x", "p", intPtr(0), 1, "p", 1, "c1", "c2"),
		vrow("c1", "x", intPtr(0), 2, "x", 5),
		vrow("c2", "x", intPtr(1), 2, "x", 3, "g1", "g2"),
		vrow("g1", "c2", intPtr(0), 3, "c2", 6),
		vrow("g2", "c2", intPtr(1), 3, "c2", 7))
	got, err := planV1Removal(v, "x", RemovalPromoteEarliest)
	requireSteps(t, got, err, NewChangeSet().
		DetachNode("x").
		Move("c2", "p", intPtr(0)).
		Move("c1", "g1", intPtr(0)).
		SetSponsor("c1", "p").
		SetSponsor("c2", "p"))
}

// The tied children are listed, and named, against slot order, so only the lowest-slot rule passes.
func TestV1PlanRemoval_PromoteBreaksAnEnrollmentTieByLowestSlot(t *testing.T) {
	v := testView(t, 2, upline("p"),
		vrow("x", "p", intPtr(1), 1, "p", 1, "c1", "c2"),
		vrow("c1", "x", intPtr(1), 2, "x", 3),
		vrow("c2", "x", intPtr(0), 2, "x", 3))
	got, err := planV1Removal(v, "x", RemovalPromoteEarliest)
	requireSteps(t, got, err, NewChangeSet().
		DetachNode("x").
		Move("c2", "p", intPtr(1)).
		Move("c1", "c2", intPtr(0)).
		SetSponsor("c1", "p").
		SetSponsor("c2", "p"))
}

func TestV1PlanRemoval_PromoteFillsDirectSlotsInOrderBeforeSearching(t *testing.T) {
	v := testView(t, 3, upline("p"),
		vrow("x", "p", intPtr(2), 1, "p", 1),
		vrow("c0", "x", intPtr(0), 2, "p", 2),
		vrow("c1", "x", intPtr(1), 2, "p", 1),
		vrow("c2", "x", intPtr(2), 2, "p", 4),
		vrow("g", "c1", intPtr(0), 3, "p", 5))
	got, err := planV1Removal(v, "x", RemovalPromoteEarliest)
	requireSteps(t, got, err, NewChangeSet().
		DetachNode("x").
		Move("c1", "p", intPtr(2)).
		Move("c0", "c1", intPtr(1)).
		Move("c2", "c1", intPtr(2)))
}

func TestV1PlanRemoval_PromoteSearchesIntoASiblingItAlreadyMoved(t *testing.T) {
	v := testView(t, 3, upline("p"),
		vrow("x", "p", intPtr(0), 1, "p", 1),
		vrow("c0", "x", intPtr(0), 2, "p", 1),
		vrow("c1", "x", intPtr(1), 2, "p", 2),
		vrow("c2", "x", intPtr(2), 2, "p", 3),
		vrow("g0", "c0", intPtr(0), 3, "p", 4),
		vrow("g1", "c0", intPtr(1), 3, "p", 5),
		vrow("g2", "c0", intPtr(2), 3, "p", 6))
	got, err := planV1Removal(v, "x", RemovalPromoteEarliest)
	requireSteps(t, got, err, NewChangeSet().
		DetachNode("x").
		Move("c0", "p", intPtr(0)).
		Move("c1", "g0", intPtr(0)).
		Move("c2", "g0", intPtr(1)))
}
