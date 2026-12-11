package networkengine

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestV1ChooseSlot_TakesTheSponsorsOwnOpenSlotFirst(t *testing.T) {
	v := testView(t, 2, nil,
		vrow("r", "", nil, 0, "", 1, "a"),
		vrow("a", "r", intPtr(1), 1, "r", 2))
	parent, pos, err := v1Slots{}.ChooseSlot(v, "r")
	if err != nil || parent != "r" || pos != 0 {
		t.Fatalf("got %s/%d, %v; want r/0", parent, pos, err)
	}
}

func TestV1ChooseSlot_SearchesBreadthFirstInSlotOrder(t *testing.T) {
	v := testView(t, 2, nil,
		vrow("r", "", nil, 0, "", 1, "a", "b", "c"),
		vrow("a", "r", intPtr(0), 1, "r", 2),
		vrow("b", "r", intPtr(1), 1, "r", 3),
		vrow("c", "a", intPtr(0), 2, "r", 4))
	parent, pos, err := v1Slots{}.ChooseSlot(v, "r")
	if err != nil || parent != "a" || pos != 1 {
		t.Fatalf("got %s/%d, %v; want a/1", parent, pos, err)
	}
}

func TestV1ChooseSlot_StaysUnderASponsorBelowTheViewsRoot(t *testing.T) {
	v := testView(t, 2, nil,
		vrow("r", "", nil, 0, "", 1, "a", "s"),
		vrow("a", "r", intPtr(0), 1, "r", 2),
		vrow("s", "r", intPtr(1), 1, "r", 3, "c", "d"),
		vrow("c", "s", intPtr(0), 2, "s", 4),
		vrow("d", "s", intPtr(1), 2, "s", 5))
	parent, pos, err := v1Slots{}.ChooseSlot(v, "s")
	if err != nil || parent != "c" || pos != 0 {
		t.Fatalf("got %s/%d, %v; want c/0", parent, pos, err)
	}
}

func TestV1ChooseSlot_RefusesATreeWithNoWidth(t *testing.T) {
	v := testView(t, 0, nil, vrow("r", "", nil, 0, "", 1))
	_, _, err := v1Slots{}.ChooseSlot(v, "r")
	requireRefusal(t, err, policyCodePositionRequired, "sponsor r", "width 0")
}

func TestV1ChooseSlot_ErrorsOnAWidthNoMatrixHas(t *testing.T) {
	for _, width := range []int{-1, 1} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			v := testView(t, width, nil, vrow("r", "", nil, 0, "", 1))
			_, _, err := v1Slots{}.ChooseSlot(v, "r")
			var refusal *PolicyRefusal
			want := fmt.Sprintf("sponsor r has width %d", width)
			if err == nil || errors.As(err, &refusal) || !strings.Contains(err.Error(), want) {
				t.Fatalf("err = %v, want a plain error naming width %d", err, width)
			}
		})
	}
}

func TestGridFrom_RefusesAStartOutsideTheSubtree(t *testing.T) {
	v := testView(t, 2, upline("s"), vrow("x", "p", intPtr(0), 1, "s", 1))
	cases := []struct{ start, want string }{
		{"zz", "slot grid: zz is not in the view"},
		{"s", "slot grid: s is in the view but outside the viewed subtree"},
	}
	for _, tc := range cases {
		t.Run(tc.start, func(t *testing.T) {
			_, err := gridFrom(v, tc.start)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestGridFrom_RefusesAChildOutsideTheWidth(t *testing.T) {
	v := testView(t, 2, nil,
		vrow("r", "", nil, 0, "", 1, "a"),
		vrow("a", "r", intPtr(2), 1, "r", 2))
	_, err := gridFrom(v, "r")
	if err == nil || !strings.Contains(err.Error(), "child a of r has position 2, outside width 2") {
		t.Fatalf("err = %v", err)
	}
}

func TestGridFrom_RefusesABadChildPosition(t *testing.T) {
	cases := []struct {
		name string
		rows []SubtreeNode
		want string
	}{
		{"no position", []SubtreeNode{vrow("r", "", nil, 0, "", 1, "a"), vrow("a", "r", nil, 1, "r", 2)}, "child a of r has position null, outside width 2"},
		{"a shared position", []SubtreeNode{vrow("r", "", nil, 0, "", 1, "a", "b"), vrow("a", "r", intPtr(0), 1, "r", 2), vrow("b", "r", intPtr(0), 1, "r", 3)}, "children a and b of r both have position 0"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := gridFrom(testView(t, 2, nil, tc.rows...), "r")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestSlotGrid_ASearchThatRunsOutNamesWhatItSearched(t *testing.T) {
	g := slotGrid{width: 2, slots: map[string][]string{"a": {"b", "b"}, "b": {"a", "a"}}}
	_, _, err := g.firstOpenSlot("a")
	if err == nil || err.Error() != "spillover search from a found no open slot after searching 2 nodes" {
		t.Fatalf("err = %v", err)
	}
}
