package networkengine

import (
	"strings"
	"testing"
)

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

// Listing order and ID order both put b in the middle, so only the lowest-slot rule picks it.
func TestV1PlanRemoval_PromoteBreaksAnEnrollmentTieByLowestSlot(t *testing.T) {
	v := testView(t, 3, upline("p"),
		vrow("x", "p", intPtr(1), 1, "p", 1, "a", "b", "c"),
		vrow("a", "x", intPtr(2), 2, "x", 3),
		vrow("b", "x", intPtr(0), 2, "x", 3),
		vrow("c", "x", intPtr(1), 2, "x", 3))
	got, err := planV1Removal(v, "x", RemovalPromoteEarliest)
	requireSteps(t, got, err, NewChangeSet().
		DetachNode("x").
		Move("b", "p", intPtr(1)).
		Move("c", "b", intPtr(0)).
		Move("a", "b", intPtr(1)).
		SetSponsor("a", "p").
		SetSponsor("b", "p").
		SetSponsor("c", "p"))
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

func TestV1PlanRemoval_PromoteWritesEachMoveIntoTheGrid(t *testing.T) {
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

func TestV1PlanRemoval_PromoteSearchesIntoAMovedSiblingsOwnRow(t *testing.T) {
	v := testView(t, 3, upline("p"),
		vrow("x", "p", intPtr(0), 1, "p", 1),
		vrow("c0", "x", intPtr(0), 2, "p", 2),
		vrow("c1", "x", intPtr(1), 2, "p", 3),
		vrow("c2", "x", intPtr(2), 2, "p", 4),
		vrow("g0", "c0", intPtr(0), 3, "p", 5),
		vrow("g1", "c0", intPtr(1), 3, "p", 6),
		vrow("d0", "c1", intPtr(0), 3, "p", 7),
		vrow("d1", "c1", intPtr(1), 3, "p", 8),
		vrow("a0", "g0", intPtr(0), 4, "p", 9),
		vrow("a1", "g0", intPtr(1), 4, "p", 10),
		vrow("a2", "g0", intPtr(2), 4, "p", 11),
		vrow("b0", "g1", intPtr(0), 4, "p", 12),
		vrow("b1", "g1", intPtr(1), 4, "p", 13),
		vrow("b2", "g1", intPtr(2), 4, "p", 14))
	got, err := planV1Removal(v, "x", RemovalPromoteEarliest)
	requireSteps(t, got, err, NewChangeSet().
		DetachNode("x").
		Move("c0", "p", intPtr(0)).
		Move("c1", "c0", intPtr(2)).
		Move("c2", "c1", intPtr(2)))
}

func TestV1PlanRemoval_PromoteErrors(t *testing.T) {
	cases := []struct {
		name  string
		width int
		want  string
	}{
		{"a node with no position", 2, "matrix node x has no position"},
		{"a negative width", -1, "the view of x has width -1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := testView(t, tc.width, upline("p"),
				vrow("x", "p", nil, 1, "p", 1),
				vrow("c", "x", intPtr(0), 2, "p", 2))
			_, err := planV1Removal(v, "x", RemovalPromoteEarliest)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}
