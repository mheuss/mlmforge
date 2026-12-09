package networkengine

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestV1PlanRemoval_ErrorsOnAWidthNoMatrixHas(t *testing.T) {
	for _, width := range []int{-1, 1} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			v := testView(t, width, upline("p"), vrow("x", "p", intPtr(0), 1, "p", 2))
			_, err := planV1Removal(v, "x", RemovalPromoteEarliest)
			var refusal *PolicyRefusal
			want := fmt.Sprintf("the view of x has width %d", width)
			if err == nil || errors.As(err, &refusal) || !strings.Contains(err.Error(), want) {
				t.Fatalf("err = %v, want a plain error naming width %d", err, width)
			}
		})
	}
}

func TestV1PlanRemoval_RefusesTheRootInEveryTreeType(t *testing.T) {
	cases := []struct {
		name  string
		width int
		rows  []SubtreeNode
	}{
		{"unilevel root with a child", 0, []SubtreeNode{vrow("r", "", nil, 0, "", 1, "a"), vrow("a", "r", nil, 1, "r", 2)}},
		{"unilevel lone root", 0, []SubtreeNode{vrow("r", "", nil, 0, "", 1)}},
		{"binary root with a child", 0, []SubtreeNode{vrow("r", "", nil, 0, "", 1, "a"), vrow("a", "r", intPtr(1), 1, "r", 2)}},
		{"matrix root with a child", 2, []SubtreeNode{vrow("r", "", nil, 0, "", 1, "a"), vrow("a", "r", intPtr(0), 1, "r", 2)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mode := RemovalLeaf
			if tc.width > 0 {
				mode = RemovalPromoteEarliest
			}
			_, err := planV1Removal(testView(t, tc.width, nil, tc.rows...), "r", mode)
			requireRefusal(t, err, policyCodeCannotRemoveRoot, "user r has no parent")
		})
	}
}

func TestV1PlanRemoval_RefusesAUnilevelMemberWithChildren(t *testing.T) {
	v := testView(t, 0, upline("r"),
		vrow("a", "r", nil, 1, "r", 2, "b"),
		vrow("b", "a", nil, 2, "a", 3))
	_, err := planV1Removal(v, "a", RemovalLeaf)
	requireRefusal(t, err, policyCodeHasChildren, "user a has children [b]")
}

func TestV1PlanRemoval_LeafDetachesAndRepairsRecruitsElsewhere(t *testing.T) {
	v := testView(t, 0, upline("s", "r"),
		vrow("x", "p", nil, 2, "s", 5, "z", "y"))
	got, err := planV1Removal(v, "x", RemovalLeaf)
	requireSteps(t, got, err, NewChangeSet().DetachLeaf("x").SetSponsor("z", "s").SetSponsor("y", "s"))
}

func TestV1PlanRemoval_PassesASponsorRefusalThrough(t *testing.T) {
	v := testView(t, 0, nil,
		vrow("x", "p", nil, 2, "", 5, "y"))
	_, err := planV1Removal(v, "x", RemovalLeaf)
	requireRefusal(t, err, policyCodeSponsorlessWithRecruits, "recruit y")
}

func TestV1PlanRemoval_MatrixPromoteOnALeafPlansALeafRemoval(t *testing.T) {
	v := testView(t, 2, upline("p"),
		vrow("x", "p", intPtr(1), 1, "p", 5, "y"))
	got, err := planV1Removal(v, "x", RemovalPromoteEarliest)
	requireSteps(t, got, err, NewChangeSet().DetachLeaf("x").SetSponsor("y", "p"))
}

func TestV1PlanRemoval_RefusesAModeTheTreeTypeDoesNotTake(t *testing.T) {
	uni := testView(t, 0, upline("p"), vrow("x", "p", nil, 1, "p", 5))
	if _, err := planV1Removal(uni, "x", RemovalHoldingTank); err == nil || !strings.Contains(err.Error(), `takes mode "leaf", not "holding_tank"`) {
		t.Errorf("unilevel holding_tank: err = %v", err)
	}
	mat := testView(t, 2, upline("p"), vrow("x", "p", intPtr(0), 1, "p", 5))
	if _, err := planV1Removal(mat, "x", RemovalLeaf); err == nil || !strings.Contains(err.Error(), `not "leaf"`) {
		t.Errorf("matrix leaf: err = %v", err)
	}
}

func TestV1PlanRemoval_ErrorsOnAUserOutsideTheViewedSubtree(t *testing.T) {
	v := testView(t, 0, upline("s"), vrow("x", "p", nil, 1, "s", 5))
	for _, user := range []string{"s", "zz"} {
		if _, err := planV1Removal(v, user, RemovalLeaf); err == nil || !strings.Contains(err.Error(), "user "+user+" is not in the viewed subtree") {
			t.Errorf("%s: err = %v", user, err)
		}
	}
}

// planV1Removal plans a removal with v1's planner and v1's sponsor chooser.
func planV1Removal(v TreeView, userID string, mode RemovalMode) ([]ChangeStep, error) {
	return v1Removal{}.PlanRemoval(v, userID, mode, v1Sponsors{})
}
