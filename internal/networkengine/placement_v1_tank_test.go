package networkengine

import (
	"strings"
	"testing"
)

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

// mapView is a TreeView built by hand, so a test can give it shapes a real view refuses.
type mapView struct {
	width int
	nodes map[string]ViewNode
}

func (m mapView) Node(id string) (ViewNode, bool) { n, ok := m.nodes[id]; return n, ok }
func (m mapView) Width() int                      { return m.width }

func TestV1PlanRemoval_HoldingTankRefusesABrokenView(t *testing.T) {
	p := ViewNode{UserID: "p", Children: []string{"x"}}
	cases := []struct {
		name  string
		nodes []ViewNode
		want  string
	}{
		{"a child the view lacks", []ViewNode{p,
			{UserID: "x", ParentID: "p", Position: intPtr(0), Children: []string{"zz"}, InSubtree: true}},
			"holding tank: child zz of x is not in the view"},
		{"a child outside the subtree", []ViewNode{p,
			{UserID: "x", ParentID: "p", Position: intPtr(0), Children: []string{"a"}, InSubtree: true},
			{UserID: "a", ParentID: "x", Position: intPtr(0)}},
			"holding tank: child a of x is in the view but outside the viewed subtree"},
		{"a child cycle", []ViewNode{p,
			{UserID: "x", ParentID: "p", Position: intPtr(0), Children: []string{"a"}, InSubtree: true},
			{UserID: "a", ParentID: "x", Position: intPtr(0), Children: []string{"x"}, InSubtree: true}},
			"holding tank: child x of a was already reached"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := mapView{width: 2, nodes: map[string]ViewNode{}}
			for _, n := range tc.nodes {
				v.nodes[n.UserID] = n
			}
			_, err := planV1Removal(v, "x", RemovalHoldingTank)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestV1Repair_RefusesALeavingUserTheViewLacks(t *testing.T) {
	v := mapView{width: 2, nodes: map[string]ViewNode{}}
	_, err := v1Removal{sponsors: v1Sponsors{}}.repair(v, NewChangeSet(), []string{"zz"})
	if err == nil || !strings.Contains(err.Error(), "repair: leaving user zz is not in the view") {
		t.Fatalf("err = %v, want it to name zz", err)
	}
}
