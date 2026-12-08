package networkengine

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
)

type fixtureRow struct {
	user, parent, sponsor int
	position              *int
	depth                 uint32
}

// standardRows is the shared change-set fixture, with positions for a binary
// tree or a width-2 matrix.
var standardRows = []fixtureRow{
	{user: 1, depth: 0},
	{user: 2, parent: 1, position: intPtr(0), sponsor: 1, depth: 1},
	{user: 3, parent: 1, position: intPtr(1), sponsor: 1, depth: 1},
	{user: 4, parent: 2, position: intPtr(0), sponsor: 2, depth: 2},
	{user: 5, parent: 2, position: intPtr(1), sponsor: 2, depth: 2},
	{user: 6, parent: 4, position: intPtr(0), sponsor: 3, depth: 3},
}

// buildStandardFixture creates structure as treeType and places the standard rows in one change set.
func buildStandardFixture(t *testing.T, client *EngineClient, structure, treeType string) {
	t.Helper()
	ctx := context.Background()
	var err error
	if treeType == treeTypeMatrix {
		err = client.CreateMatrixTree(ctx, structure, 2, "breadth_first")
	} else {
		err = client.CreateTree(ctx, structure, treeType)
	}
	if err != nil {
		t.Fatalf("create %s tree: %v", treeType, err)
	}
	cs := newChangeSet()
	for _, r := range standardRows {
		if r.parent == 0 {
			cs.root(testUserUUID(r.user), int64(r.user))
			continue
		}
		pos := r.position
		if treeType == treeTypeUnilevel {
			pos = nil
		}
		cs.place(testUserUUID(r.user), testUserUUID(r.parent), pos, testUserUUID(r.sponsor), int64(r.user))
	}
	cs.apply(t, client, structure)
}

func subtreeOf(t *testing.T, client *EngineClient, structure string) []SubtreeNode {
	t.Helper()
	got, err := client.GetSubtree(context.Background(), structure, testUserUUID(1))
	if err != nil {
		t.Fatalf("get_subtree: %v", err)
	}
	return got
}

// comparableSubtree reads the subtree with each Sponsored list sorted.
func comparableSubtree(t *testing.T, client *EngineClient, structure string) []SubtreeNode {
	t.Helper()
	nodes := subtreeOf(t, client, structure)
	for i := range nodes {
		nodes[i].Sponsored = slices.Sorted(slices.Values(nodes[i].Sponsored))
	}
	return nodes
}

func TestChangeSets_BuildEachTreeType_OverARealWorker(t *testing.T) {
	for _, treeType := range []string{treeTypeUnilevel, treeTypeBinary, treeTypeMatrix} {
		t.Run(treeType, func(t *testing.T) {
			client := startWorker(t)
			buildStandardFixture(t, client, "s", treeType)
			got := subtreeOf(t, client, "s")
			if len(got) != len(standardRows) {
				t.Fatalf("got %d entries, want %d: %+v", len(got), len(standardRows), got)
			}
			for i, r := range standardRows {
				e := got[i]
				if e.UserID != testUserUUID(r.user) {
					t.Errorf("entry %d user = %s, want %s", i, e.UserID, testUserUUID(r.user))
					continue
				}
				if e.Depth != r.depth {
					t.Errorf("user %d depth = %d, want %d", r.user, e.Depth, r.depth)
				}
				if e.EnrolledAt != int64(r.user) {
					t.Errorf("user %d enrolled_at = %d, want %d", r.user, e.EnrolledAt, r.user)
				}
				if r.sponsor == 0 {
					if e.SponsorID != nil {
						t.Errorf("user %d sponsor = %s, want none", r.user, *e.SponsorID)
					}
				} else if e.SponsorID == nil || *e.SponsorID != testUserUUID(r.sponsor) {
					t.Errorf("user %d sponsor = %v, want %s", r.user, e.SponsorID, testUserUUID(r.sponsor))
				}
				if r.parent == 0 {
					if e.ParentID != nil {
						t.Errorf("user %d parent = %s, want none", r.user, *e.ParentID)
					}
				} else if e.ParentID == nil || *e.ParentID != testUserUUID(r.parent) {
					t.Errorf("user %d parent = %v, want %s", r.user, e.ParentID, testUserUUID(r.parent))
				}
				want := r.position
				if treeType == treeTypeUnilevel {
					want = nil
				}
				if (e.Position == nil) != (want == nil) || (want != nil && *e.Position != *want) {
					t.Errorf("user %d position = %v, want %v", r.user, e.Position, want)
				}
			}
		})
	}
}

func TestChangeSets_CheckChangeChangesNothing_OverARealWorker(t *testing.T) {
	client := startWorker(t)
	buildStandardFixture(t, client, "s", treeTypeMatrix)
	before := comparableSubtree(t, client, "s")

	if err := client.CheckChange(context.Background(), "s", newChangeSet().setSponsor(testUserUUID(6), testUserUUID(1)).steps); err != nil {
		t.Fatalf("check_change: %v", err)
	}
	if after := comparableSubtree(t, client, "s"); !reflect.DeepEqual(before, after) {
		t.Errorf("subtree changed\nbefore: %+v\nafter:  %+v", before, after)
	}
}

func TestChangeSets_NilStepsApplyNothing_OverARealWorker(t *testing.T) {
	client := startWorker(t)
	buildStandardFixture(t, client, "s", treeTypeMatrix)
	before := comparableSubtree(t, client, "s")
	if err := client.CheckChange(context.Background(), "s", nil); err != nil {
		t.Fatalf("check_change with nil steps: %v", err)
	}
	got, err := client.ApplyChange(context.Background(), "s", nil, "e-nil")
	if err != nil {
		t.Fatalf("apply_change with nil steps: %v", err)
	}
	if len(got.Tombstoned) != 0 || len(got.Moved) != 0 || len(got.DetachedSubtrees) != 0 {
		t.Errorf("result = %+v, want three empty lists", got)
	}
	if after := comparableSubtree(t, client, "s"); !reflect.DeepEqual(before, after) {
		t.Errorf("subtree changed\nbefore: %+v\nafter:  %+v", before, after)
	}
}

func TestChangeSets_CheckChangeRefuses_OverARealWorker(t *testing.T) {
	client := startWorker(t)
	buildStandardFixture(t, client, "s", treeTypeMatrix)
	before := comparableSubtree(t, client, "s")

	err := client.CheckChange(context.Background(), "s", newChangeSet().detachNode(testUserUUID(2)).steps)
	if code := engineCodeOf(err); code != engineCodeChangeFinalStateRefused {
		t.Fatalf("code = %q, want %q (err: %v)", code, engineCodeChangeFinalStateRefused, err)
	}
	if after := comparableSubtree(t, client, "s"); !reflect.DeepEqual(before, after) {
		t.Errorf("a refused check changed the subtree\nbefore: %+v\nafter:  %+v", before, after)
	}
}

func TestChangeSets_PromoteShape_OverARealWorker(t *testing.T) {
	client := startWorker(t)
	buildStandardFixture(t, client, "s", treeTypeMatrix)
	u := testUserUUID

	got := newChangeSet().
		detachNode(u(2)).
		move(u(4), u(1), intPtr(0)).
		move(u(5), u(4), intPtr(1)).
		setSponsor(u(4), u(1)).
		setSponsor(u(5), u(1)).
		apply(t, client, "s")

	if !reflect.DeepEqual(got.Tombstoned, []string{u(2)}) {
		t.Errorf("tombstoned = %v, want [%s]", got.Tombstoned, u(2))
	}
	want := []MovedNode{
		{UserID: u(4), ParentID: u(1), Position: intPtr(0), Depth: 1},
		{UserID: u(5), ParentID: u(4), Position: intPtr(1), Depth: 2},
		{UserID: u(6), ParentID: u(4), Position: intPtr(0), Depth: 2},
	}
	if !reflect.DeepEqual(got.Moved, want) {
		t.Errorf("moved = %+v, want %+v", got.Moved, want)
	}
	if len(got.DetachedSubtrees) != 0 {
		t.Errorf("detached_subtrees = %+v, want none", got.DetachedSubtrees)
	}

	byUser := map[string]SubtreeNode{}
	for _, n := range subtreeOf(t, client, "s") {
		byUser[n.UserID] = n
	}
	if n, ok := byUser[u(2)]; ok {
		t.Errorf("after apply, get_subtree still lists user 2: %+v", n)
	}
	wantRows := []struct {
		user, parent, sponsor string
		depth                 uint32
	}{
		{u(4), u(1), u(1), 1},
		{u(5), u(4), u(1), 2},
		{u(6), u(4), "", 2},
	}
	for _, w := range wantRows {
		n, ok := byUser[w.user]
		if !ok {
			t.Errorf("after apply, get_subtree has no row for %s", w.user)
			continue
		}
		if got := stringOrNil(n.ParentID); got != w.parent {
			t.Errorf("after apply, %s parent = %s, want %s", w.user, got, w.parent)
		}
		if got := stringOrNil(n.SponsorID); w.sponsor != "" && got != w.sponsor {
			t.Errorf("after apply, %s sponsor = %s, want %s", w.user, got, w.sponsor)
		}
		if n.Depth != w.depth {
			t.Errorf("after apply, %s depth = %d, want %d", w.user, n.Depth, w.depth)
		}
	}
}

// stringOrNil renders an optional ID for a test message.
func stringOrNil(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

func TestChangeSets_Refusals_OverARealWorker(t *testing.T) {
	u := testUserUUID
	cases := []struct {
		name  string
		steps *changeSet
		code  string
		names string
	}{
		{"a place under a missing parent", newChangeSet().place(u(9), u(99), intPtr(0), u(1), 9), engineCodeChangeStepRefused, u(99)},
		{"a detach_node that orphans its children", newChangeSet().detachNode(u(2)), engineCodeChangeFinalStateRefused, u(4)},
		{"a detach_leaf that leaves a recruit sponsorless", newChangeSet().detachLeaf(u(3)), engineCodeSponsorlessNonRoot, u(6)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := startWorker(t)
			buildStandardFixture(t, client, "s", treeTypeMatrix)
			before := comparableSubtree(t, client, "s")

			_, err := client.ApplyChange(context.Background(), "s", tc.steps.steps, "e-refused")
			if code := engineCodeOf(err); code != tc.code {
				t.Fatalf("code = %q, want %q (err: %v)", code, tc.code, err)
			}
			if !strings.Contains(err.Error(), tc.names) {
				t.Errorf("message does not name %s: %v", tc.names, err)
			}
			if after := comparableSubtree(t, client, "s"); !reflect.DeepEqual(before, after) {
				t.Errorf("a refused apply changed the subtree\nbefore: %+v\nafter:  %+v", before, after)
			}
		})
	}
}
