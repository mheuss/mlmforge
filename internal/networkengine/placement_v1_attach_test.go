package networkengine

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// countingSlots is a TakenSlots that answers from a map and counts its calls.
type countingSlots struct {
	taken map[string][]int
	err   error
	calls int
}

func (s *countingSlots) TakenSlots(parent string) ([]int, error) {
	s.calls++
	if s.err != nil {
		return nil, s.err
	}
	return s.taken[parent], nil
}

// planAttach plans an attach removal with v1's planner, v1's sponsor chooser and slots.
func planAttach(v TreeView, userID string, slots TakenSlots) ([]ChangeStep, error) {
	return v1Removal{Slots: slots}.PlanRemoval(v, userID, RemovalAttach, v1Sponsors{})
}

func TestV1Attach_AChildlessMemberPlansTodaysLeafSteps(t *testing.T) {
	for _, tc := range []struct {
		name     string
		width    int
		position *int
	}{
		{"unilevel", 0, nil},
		{"binary", 0, intPtr(0)},
		{"matrix", 2, intPtr(1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			slots := &countingSlots{}
			v := testView(t, tc.width, upline("s", "r"), vrow("x", "p", tc.position, 2, "s", 5, "z", "y"))

			got, err := planAttach(v, "x", slots)

			requireSteps(t, got, err, NewChangeSet().DetachLeaf("x").SetSponsor("z", "s").SetSponsor("y", "s"))
			assert.Zero(t, slots.calls, "slot reads")
		})
	}
}

func TestV1Attach_UnilevelAttachesEveryChildInChildOrder(t *testing.T) {
	slots := &countingSlots{}
	v := testView(t, 0, upline("p"),
		vrow("x", "p", nil, 1, "p", 5, "b"),
		vrow("b", "x", nil, 2, "x", 7),
		vrow("a", "x", nil, 2, "p", 6))

	got, err := planAttach(v, "x", slots)

	requireSteps(t, got, err, NewChangeSet().DetachNode("x").Move("b", "p", nil).Move("a", "p", nil).SetSponsor("b", "p"))
	assert.Zero(t, slots.calls, "slot reads")
}

func TestV1Attach_BinaryMovesTheOneChildIntoTheFreedSlot(t *testing.T) {
	slots := &countingSlots{}
	v := testView(t, 0, upline("p"),
		vrow("x", "p", intPtr(1), 1, "p", 5, "a"),
		vrow("a", "x", intPtr(0), 2, "x", 6))

	got, err := planAttach(v, "x", slots)

	requireSteps(t, got, err, NewChangeSet().DetachNode("x").Move("a", "p", intPtr(1)).SetSponsor("a", "p"))
	assert.Zero(t, slots.calls, "slot reads")
}

func TestV1Attach_MatrixMovesTheOneChildIntoTheFreedSlot(t *testing.T) {
	v := testView(t, 3, upline("p"),
		vrow("x", "p", intPtr(0), 1, "p", 5),
		vrow("a", "x", intPtr(2), 2, "p", 6))

	got, err := planAttach(v, "x", &countingSlots{})

	requireSteps(t, got, err, NewChangeSet().DetachNode("x").Move("a", "p", intPtr(0)))
}

func TestV1Attach_RefusesBinaryChildrenThatDoNotFit(t *testing.T) {
	v := testView(t, 0, upline("p"),
		vrow("x", "p", intPtr(0), 1, "p", 5),
		vrow("a", "x", intPtr(0), 2, "p", 6),
		vrow("b", "x", intPtr(1), 2, "p", 7))
	for _, tc := range []struct {
		name  string
		taken []int
		want  string
	}{
		{"the parent has a free slot", []int{0},
			"cannot remove x: 2 children (a in slot 0, b in slot 1) need a slot under p, x's placement parent; " +
				"only x's freed slot 0 counts; p also has free slots [1], where a child can be moved first; shortfall 1"},
		{"the parent is full", []int{0, 1},
			"cannot remove x: 2 children (a in slot 0, b in slot 1) need a slot under p, x's placement parent; " +
				"only x's freed slot 0 counts; p has no other free slots; shortfall 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			slots := &countingSlots{taken: map[string][]int{"p": tc.taken}}

			_, err := planAttach(v, "x", slots)

			requireRefusal(t, err, policyCodeRemovalDownlineDoesNotFit, tc.want)
			var r *PolicyRefusal
			require.True(t, errors.As(err, &r))
			assert.Equal(t, tc.want, r.Message)
			assert.Equal(t, 1, slots.calls, "slot reads")
		})
	}
}

func TestV1Attach_RefusesMatrixChildrenThatDoNotFit(t *testing.T) {
	v := testView(t, 3, upline("p"),
		vrow("x", "p", intPtr(1), 1, "p", 5),
		vrow("a", "x", intPtr(0), 2, "p", 6),
		vrow("b", "x", intPtr(1), 2, "p", 7),
		vrow("c", "x", intPtr(2), 2, "p", 8))
	want := "cannot remove x: 3 children (a in slot 0, b in slot 1, c in slot 2) need a slot under p, x's placement parent; " +
		"only x's freed slot 1 counts; p also has free slots [0 2], where a child can be moved first; shortfall 2"

	_, err := planAttach(v, "x", &countingSlots{taken: map[string][]int{"p": {1}}})

	var r *PolicyRefusal
	require.True(t, errors.As(err, &r), "err = %v", err)
	assert.Equal(t, policyCodeRemovalDownlineDoesNotFit, r.Code)
	assert.Equal(t, want, r.Message)
}

func TestV1Attach_TheFitCheckComesBeforeSponsorRepair(t *testing.T) {
	v := testView(t, 0, nil,
		vrow("x", "p", intPtr(0), 1, "", 5, "y"),
		vrow("a", "x", intPtr(0), 2, "", 6),
		vrow("b", "x", intPtr(1), 2, "", 7))

	_, err := planAttach(v, "x", &countingSlots{taken: map[string][]int{"p": {0, 1}}})

	requireRefusal(t, err, policyCodeRemovalDownlineDoesNotFit)
}

func TestV1Attach_RefusesAViewThatMixesSlottedAndUnslottedNodes(t *testing.T) {
	for _, tc := range []struct {
		name string
		x, a *int
		want string
	}{
		{"unslotted parent, slotted child", nil, intPtr(0), "x has position null and its child a has position 0"},
		{"slotted parent, unslotted child", intPtr(0), nil, "x has position 0 and its child a has position null"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := testView(t, 0, upline("p"), vrow("x", "p", tc.x, 1, "p", 5), vrow("a", "x", tc.a, 2, "p", 6))

			_, err := planAttach(v, "x", &countingSlots{})

			var r *PolicyRefusal
			require.Error(t, err)
			assert.False(t, errors.As(err, &r), "a mixed view is a plain error, not a refusal")
			assert.ErrorContains(t, err, tc.want)
		})
	}
}

func TestV1Attach_APositionlessBinaryViewPlansMovesTheWriterRefuses(t *testing.T) {
	p, x, a := testUserUUID(1), testUserUUID(2), testUserUUID(3)
	v := testView(t, 0, upline(p), vrow(x, p, nil, 1, p, 5), vrow(a, x, nil, 2, p, 6))
	steps, err := planAttach(v, x, &countingSlots{})
	require.NoError(t, err)

	err = checkNodesChangedShape(NodesChangedPayload{Schema: nodesChangedSchema, TreeID: writerTree, TreeType: treeTypeBinary,
		ChangedAt: writeTime, Steps: steps, Reason: ChangeReason{Kind: changeReasonRemove, UserID: x, Mode: RemovalAttach},
		Policy: policyNameV1}, treeTypeBinary)

	require.ErrorContains(t, err, "nodes_changed step 1 (move) of "+a+" in tree "+writerTree+" has no position")
}

func TestV1Attach_ErrorsWhenItCannotReadTheParentsSlots(t *testing.T) {
	v := testView(t, 0, upline("p"),
		vrow("x", "p", intPtr(0), 1, "p", 5),
		vrow("a", "x", intPtr(0), 2, "p", 6),
		vrow("b", "x", intPtr(1), 2, "p", 7))
	for _, tc := range []struct {
		name  string
		slots TakenSlots
		want  string
	}{
		{"no reader", nil, "no slot reader"},
		{"a read error", &countingSlots{err: errors.New("worker gone")}, "worker gone"},
		{"a read that misses x's slot", &countingSlots{taken: map[string][]int{"p": {1}}}, "which do not hold x's slot 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := planAttach(v, "x", tc.slots)

			var r *PolicyRefusal
			require.Error(t, err)
			assert.False(t, errors.As(err, &r), "err = %v", err)
			assert.True(t, strings.Contains(err.Error(), tc.want), "err = %v", err)
		})
	}
}
