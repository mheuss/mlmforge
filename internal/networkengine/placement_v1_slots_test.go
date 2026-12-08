package networkengine

import (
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

func TestV1ChooseSlot_RefusesATreeWithNoWidth(t *testing.T) {
	v := testView(t, 0, nil, vrow("r", "", nil, 0, "", 1))
	_, _, err := v1Slots{}.ChooseSlot(v, "r")
	requireRefusal(t, err, policyCodePositionRequired, "sponsor r", "width 0")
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

func TestSlotGrid_ASearchThatRunsOutNamesWhatItSearched(t *testing.T) {
	g := slotGrid{width: 2, slots: map[string][]string{"a": {"b", "b"}, "b": {"a", "a"}}}
	_, _, err := g.firstOpenSlot("a")
	if err == nil || err.Error() != "spillover search from a found no open slot after searching 2 nodes" {
		t.Fatalf("err = %v", err)
	}
}
