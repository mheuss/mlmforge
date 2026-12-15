package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// vrow is one hand-built get_subtree entry. parent and sponsor are "" for none.
func vrow(user, parent string, position *int, depth uint32, sponsor string, enrolledAt int64, sponsored ...string) SubtreeNode {
	n := SubtreeNode{UserID: user, Position: position, Depth: depth, EnrolledAt: enrolledAt, Sponsored: append([]string{}, sponsored...)}
	if parent != "" {
		n.ParentID = &parent
	}
	if sponsor != "" {
		n.SponsorID = &sponsor
	}
	return n
}

// upline lists sponsor upline entries, closest first.
func upline(users ...string) []EngineNode {
	out := make([]EngineNode, 0, len(users))
	for _, u := range users {
		out = append(out, EngineNode{UserID: u})
	}
	return out
}

// testView builds a TreeView from hand-built rows listed breadth-first.
func testView(t *testing.T, width int, up []EngineNode, rows ...SubtreeNode) TreeView {
	t.Helper()
	v, err := buildTreeView(rows, up, width)
	if err != nil {
		t.Fatalf("build tree view: %v", err)
	}
	return v
}

func TestTreeView_NodeReturnsACopyAWriteCannotReachTheView(t *testing.T) {
	v := testView(t, 2, nil,
		vrow("r", "", nil, 0, "", 1, "a", "b"),
		vrow("a", "r", intPtr(0), 1, "r", 2),
		vrow("b", "r", intPtr(1), 1, "r", 3))

	r, _ := v.Node("r")
	r.Children[0] = "x"
	r.Sponsored[0] = "x"
	a, _ := v.Node("a")
	*a.Position = 9

	r2, _ := v.Node("r")
	if !reflect.DeepEqual(r2.Children, []string{"a", "b"}) {
		t.Errorf("r.Children = %v after a write through an earlier copy, want [a b]", r2.Children)
	}
	if !reflect.DeepEqual(r2.Sponsored, []string{"a", "b"}) {
		t.Errorf("r.Sponsored = %v after a write through an earlier copy, want [a b]", r2.Sponsored)
	}
	a2, _ := v.Node("a")
	if a2.Position == nil || *a2.Position != 0 {
		t.Errorf("a.Position = %s after a write through an earlier copy, want 0", positionText(a2.Position))
	}
}

func TestBuildTreeView_ListsChildrenInSubtreeOrder(t *testing.T) {
	v := testView(t, 2, nil,
		vrow("r", "", nil, 0, "", 1, "a", "b"),
		vrow("a", "r", intPtr(0), 1, "r", 2),
		vrow("b", "r", intPtr(1), 1, "r", 3))

	r, _ := v.Node("r")
	if !reflect.DeepEqual(r.Children, []string{"a", "b"}) || !r.InSubtree {
		t.Errorf("root = %+v, want children [a b] in the subtree", r)
	}
	if v.Width() != 2 {
		t.Errorf("width = %d, want 2", v.Width())
	}
}

func TestBuildTreeView_HoldsTheUplineAndRecruitsOutsideTheSubtree(t *testing.T) {
	v := testView(t, 0, upline("s1", "s2"),
		vrow("x", "p", nil, 3, "s1", 5, "y", "out"),
		vrow("y", "x", nil, 4, "x", 6))

	if s1, _ := v.Node("s1"); s1.SponsorID != "s2" || s1.InSubtree {
		t.Errorf("s1 = %+v, want sponsor s2 outside the subtree", s1)
	}
	if s2, _ := v.Node("s2"); s2.SponsorID != "" {
		t.Errorf("s2 = %+v, want no sponsor", s2)
	}
	if out, ok := v.Node("out"); !ok || out.SponsorID != "x" || out.InSubtree {
		t.Errorf("out = %+v (held %v), want a stub sponsored by x", out, ok)
	}
}

func TestBuildTreeView_AcceptsASponsorAncestorInsideTheSubtree(t *testing.T) {
	v := testView(t, 2, upline("s", "t"),
		vrow("x", "p", intPtr(0), 1, "s", 5, "z"),
		vrow("s", "x", intPtr(0), 2, "t", 1, "x"))

	if s, _ := v.Node("s"); !s.InSubtree || s.SponsorID != "t" || s.ParentID != "x" {
		t.Errorf("s = %+v, want the subtree entry, sponsored by t", s)
	}
	if tt, ok := v.Node("t"); !ok || tt.InSubtree {
		t.Errorf("t = %+v (held %v), want an upline entry", tt, ok)
	}
}

func TestBuildTreeView_AcceptsAnUplineEntryItsInSubtreeSponsorLists(t *testing.T) {
	v := testView(t, 2, upline("s1", "s2", "t"),
		vrow("x", "p", intPtr(0), 1, "s1", 5),
		vrow("s2", "x", intPtr(0), 2, "t", 1, "s1"))

	if s1, _ := v.Node("s1"); s1.InSubtree || s1.SponsorID != "s2" {
		t.Errorf("s1 = %+v, want an upline entry sponsored by s2", s1)
	}
}

func TestBuildTreeView_Refusals(t *testing.T) {
	cases := []struct {
		name string
		sub  []SubtreeNode
		up   []EngineNode
		want string
	}{
		{"no entries", nil, nil, "the subtree has no entries"},
		{"a repeated user", []SubtreeNode{vrow("r", "", nil, 0, "", 1), vrow("r", "", nil, 0, "", 1)}, nil, "lists r twice"},
		{"a parent not in the subtree", []SubtreeNode{vrow("r", "", nil, 0, "", 1), vrow("a", "q", nil, 1, "r", 2)}, nil, `names parent "q"`},
		{"an upline that disagrees with the sponsor", []SubtreeNode{vrow("x", "p", nil, 1, "s", 1)}, upline("t"), `has sponsor "s", and its sponsor upline starts at "t"`},
		{"an upline entry with no user", []SubtreeNode{vrow("x", "p", nil, 1, "s", 1)}, []EngineNode{{UserID: "s"}, {}}, "upline entry 1 has no user_id"},
		{"a subtree sponsor the upline disagrees with", []SubtreeNode{vrow("x", "p", nil, 1, "y", 1), vrow("y", "x", nil, 2, "x", 2)}, upline("y"), `y is already held with sponsor "x", and has "" in the sponsor upline`},
		{"a recruit listed by two sponsors", []SubtreeNode{vrow("x", "p", nil, 1, "", 1, "y", "z"), vrow("y", "x", nil, 2, "x", 2, "z")}, nil, "z is listed as a recruit of x and of y"},
		{"a recruit listed twice by one sponsor", []SubtreeNode{vrow("x", "p", nil, 1, "", 1, "z", "z")}, nil, "z is listed as a recruit of x and of x"},
		{"a recruit whose sponsor disagrees", []SubtreeNode{vrow("x", "p", nil, 1, "", 1, "y"), vrow("y", "x", nil, 2, "q", 2)}, nil, `x lists recruit y, which has sponsor "q"`},
		{"a recruit the sponsor does not list", []SubtreeNode{vrow("x", "p", nil, 1, "", 1), vrow("y", "x", nil, 2, "x", 2)}, nil, `y has sponsor "x", whose sponsored list does not name it`},
		{"an upline entry its in-subtree sponsor does not list", []SubtreeNode{vrow("x", "p", nil, 1, "s1", 1), vrow("s2", "x", nil, 2, "t", 2)}, upline("s1", "s2", "t"), `s1 has sponsor "s2", whose sponsored list does not name it`},
		{"a recruit held from the upline with another sponsor", []SubtreeNode{vrow("x", "p", nil, 1, "s", 1, "t")}, upline("s", "t"), `x lists recruit t, which has sponsor ""`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := buildTreeView(tc.sub, tc.up, 0)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

// replyTransport answers each op with a fixed response and records each op and its params.
type replyTransport struct {
	replies map[string]string
	calls   []string
	params  []map[string]any
}

func (r *replyTransport) Call(_ context.Context, op string, params json.RawMessage) (json.RawMessage, error) {
	r.calls = append(r.calls, op)
	var p map[string]any
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, fmt.Errorf("replyTransport: params for %q: %w", op, err)
	}
	r.params = append(r.params, p)
	reply, ok := r.replies[op]
	if !ok {
		return nil, fmt.Errorf("replyTransport: no reply set for op %q", op)
	}
	return json.RawMessage(reply), nil
}

func (r *replyTransport) Close() error { return nil }

func TestLoadTreeView_ReadsTheSubtreeAndUplineInTwoCalls(t *testing.T) {
	rt := &replyTransport{replies: map[string]string{
		"get_subtree":        `[{"user_id":"x","parent_id":"p","position":0,"depth":1,"sponsor_id":"p","enrolled_at":5,"sponsored":[]}]`,
		"get_sponsor_upline": `[{"user_id":"p","depth":0,"enrolled_at":1}]`,
	}}
	v, err := loadTreeView(context.Background(), newEngineClientWithTransport(rt), "s", "x", 2)
	if err != nil {
		t.Fatalf("load tree view: %v", err)
	}
	if !reflect.DeepEqual(rt.calls, []string{"get_subtree", "get_sponsor_upline"}) {
		t.Errorf("calls = %v, want get_subtree then get_sponsor_upline", rt.calls)
	}
	want := []map[string]any{
		{"structure": "s", "user_id": "x"},
		{"structure": "s", "user_id": "x", "depth": float64(0)},
	}
	if !reflect.DeepEqual(rt.params, want) {
		t.Errorf("params = %v, want %v", rt.params, want)
	}
	if x, _ := v.Node("x"); x.ParentID != "p" || x.SponsorID != "p" {
		t.Errorf("x = %+v", x)
	}
}

func TestLoadTreeView_RefusesASubtreeOfAnotherUser(t *testing.T) {
	rt := &replyTransport{replies: map[string]string{
		"get_subtree": `[{"user_id":"w","parent_id":"p","position":0,"depth":1,"sponsor_id":"p","enrolled_at":5,"sponsored":[]}]`,
	}}
	_, err := loadTreeView(context.Background(), newEngineClientWithTransport(rt), "s", "x", 2)
	if err == nil || !strings.Contains(err.Error(), "get_subtree's first entry is w") {
		t.Fatalf("err = %v, want a refusal naming w", err)
	}
}

func TestReadTakenSlots_ListsEachChildsSlot(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		treeType string
		slots    []int
		want     []int
	}{
		{treeTypeBinary, []int{1}, []int{1}},
		{treeTypeMatrix, []int{2, 0}, []int{0, 2}},
	} {
		t.Run(tc.treeType, func(t *testing.T) {
			env := newWriterEnv()
			mustAddRoot(t, env, tc.treeType)
			for i, slot := range tc.slots {
				mustPlace(t, env, testUserUUID(10+i), intPtr(slot))
			}
			req := LoadRequest{TreeID: writerTree, TreeType: tc.treeType}
			if tc.treeType == treeTypeMatrix {
				width, spillover := 3, "breadth_first"
				req.MatrixWidth, req.MatrixSpillover = &width, &spillover
			}
			w, engine := env.writer()
			_, err := w.Load(ctx, req)
			require.NoError(t, err)

			got, err := readTakenSlots(ctx, engine, writerTree, writerRoot)

			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestReadTakenSlots_PassesADownlineErrorThrough(t *testing.T) {
	gone := errors.New("worker gone")
	engine := newFakeWriterEngine()
	engine.downlineErr = gone

	_, err := readTakenSlots(context.Background(), engine, writerTree, writerRoot)

	require.ErrorIs(t, err, gone)
	require.ErrorContains(t, err, "read the children of "+writerRoot+": worker gone")
}

func TestReadTakenSlots_PassesAPositionErrorThrough(t *testing.T) {
	ctx := context.Background()
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeBinary)
	child := testUserUUID(10)
	mustPlace(t, env, child, intPtr(0))
	w, engine := env.writer()
	_, err := w.Load(ctx, LoadRequest{TreeID: writerTree, TreeType: treeTypeBinary})
	require.NoError(t, err)
	gone := errors.New("worker gone")
	engine.positionErr = gone

	_, err = readTakenSlots(ctx, engine, writerTree, writerRoot)

	require.ErrorIs(t, err, gone)
	require.ErrorContains(t, err, "read the slot of "+child+" under "+writerRoot+": worker gone")
}

func TestResolvePolicy_HandsTheSlotReaderToTheRemovalPlanner(t *testing.T) {
	slots := takenSlotsFunc(func(parent string) ([]int, error) {
		if parent != "p" {
			return nil, fmt.Errorf("asked for the slots under %q, not p", parent)
		}
		return []int{7}, nil
	})

	p := resolvePolicy(treeShape{treeType: treeTypeBinary}, nil, slots)

	r, ok := p.Removal.(v1Removal)
	require.True(t, ok, "Removal = %T", p.Removal)
	got, err := r.Slots.TakenSlots("p")
	require.NoError(t, err)
	assert.Equal(t, []int{7}, got)
}
