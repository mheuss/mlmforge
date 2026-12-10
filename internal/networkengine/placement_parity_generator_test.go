package networkengine

import (
	"maps"
	"math/rand/v2"
	"slices"
	"testing"
)

// parityGen draws seeded tree writes, including removals aimed at the root and removals aimed at nodes with children.
type parityGen struct {
	rng      *rand.Rand
	treeType string
	width    int
	next     int
	lastTank bool
}

func newParityGen(seed uint64, treeType string, width int) *parityGen {
	var stream uint64
	switch treeType {
	case treeTypeUnilevel:
		stream = 1
	case treeTypeBinary:
		stream = 2
	case treeTypeMatrix:
		stream = 3
	default:
		panic("newParityGen: unknown tree type " + treeType)
	}
	return &parityGen{rng: rand.New(rand.NewPCG(seed, stream)), treeType: treeType, width: width, next: 2}
}

// liveTree indexes a subtree read for the generator.
type liveTree struct {
	nodes    []SubtreeNode
	byUser   map[string]SubtreeNode
	children map[string][]SubtreeNode
}

func indexLive(nodes []SubtreeNode) liveTree {
	lt := liveTree{nodes: nodes, byUser: map[string]SubtreeNode{}, children: map[string][]SubtreeNode{}}
	for _, n := range nodes {
		lt.byUser[n.UserID] = n
		if n.ParentID != nil {
			lt.children[*n.ParentID] = append(lt.children[*n.ParentID], n)
		}
	}
	// Slot order: the first of tied children must be the lowest slot.
	for _, kids := range lt.children {
		slices.SortStableFunc(kids, func(a, b SubtreeNode) int {
			if a.Position == nil || b.Position == nil {
				return 0
			}
			return *a.Position - *b.Position
		})
	}
	return lt
}

// openSlots lists the free slots under parent, or one nil entry for unilevel.
func (g *parityGen) openSlots(lt liveTree, parent string) []*int {
	slots := 0
	switch g.treeType {
	case treeTypeUnilevel:
		return []*int{nil}
	case treeTypeBinary:
		slots = 2
	default:
		slots = g.width
	}
	taken := map[int]bool{}
	for _, c := range lt.children[parent] {
		taken[*c.Position] = true
	}
	var open []*int
	for pos := range slots {
		if !taken[pos] {
			open = append(open, intPtr(pos))
		}
	}
	return open
}

func (g *parityGen) pick(nodes []SubtreeNode) SubtreeNode { return nodes[g.rng.IntN(len(nodes))] }

func (g *parityGen) freshUser() string {
	u := testUserUUID(g.next)
	g.next++
	return u
}

// op draws the next write for the tree lt describes.
func (g *parityGen) op(lt liveTree) parityOp {
	nonRoot := lt.nodes[1:]
	wantRemove := g.lastTank && g.rng.IntN(100) < 70
	roll := g.rng.IntN(100)
	switch {
	case !wantRemove && g.treeType == treeTypeMatrix && roll < 35:
		return g.place(lt)
	case !wantRemove && g.treeType == treeTypeMatrix && roll < 60:
		return g.spill(lt)
	case !wantRemove && g.treeType != treeTypeMatrix && roll < 60:
		return g.place(lt)
	case len(nonRoot) == 0 && g.rng.IntN(100) >= 15:
		return g.place(lt)
	}
	return g.remove(lt, nonRoot)
}

func (g *parityGen) place(lt liveTree) parityOp {
	g.lastTank = false
	var parents []SubtreeNode
	for _, n := range lt.nodes {
		if len(g.openSlots(lt, n.UserID)) > 0 {
			parents = append(parents, n)
		}
	}
	parent := g.pick(parents)
	open := g.openSlots(lt, parent.UserID)
	sponsor := parent.UserID
	if g.rng.IntN(100) < 30 {
		sponsor = g.pick(lt.nodes).UserID
	}
	return parityOp{kind: parityPlace, user: g.freshUser(), parent: parent.UserID, position: open[g.rng.IntN(len(open))],
		sponsor: sponsor, enrolledAt: int64(g.rng.IntN(3))}
}

func (g *parityGen) spill(lt liveTree) parityOp {
	g.lastTank = false
	sponsor := lt.nodes[0].UserID
	if g.rng.IntN(100) < 50 {
		sponsor = g.pick(lt.nodes).UserID
	}
	return parityOp{kind: paritySpill, user: g.freshUser(), sponsor: sponsor, enrolledAt: int64(g.rng.IntN(3))}
}

func (g *parityGen) remove(lt liveTree, nonRoot []SubtreeNode) parityOp {
	if g.treeType != treeTypeMatrix {
		g.lastTank = false
		var parents []SubtreeNode
		for _, n := range nonRoot {
			if len(lt.children[n.UserID]) > 0 {
				parents = append(parents, n)
			}
		}
		target := lt.nodes[0]
		if len(nonRoot) > 0 && g.rng.IntN(100) >= 15 {
			target = g.pick(nonRoot)
			if len(parents) > 0 && g.rng.IntN(100) < 50 {
				target = g.pick(parents)
			}
		}
		return parityOp{kind: parityRemove, user: target.UserID, mode: RemovalLeaf}
	}
	mode := RemovalPromoteEarliest
	if g.lastTank || g.rng.IntN(100) < 40 {
		mode = RemovalHoldingTank
	}
	target := lt.nodes[0]
	if len(nonRoot) > 0 && g.rng.IntN(100) >= 15 {
		target = g.pick(nonRoot)
		deep, tied := promoteCandidates(lt, g.width)
		if roll := g.rng.IntN(100); mode == RemovalPromoteEarliest && roll < 30 && len(deep) > 0 {
			target = g.pick(deep)
		} else if mode == RemovalPromoteEarliest && roll < 60 && len(tied) > 0 {
			target = g.pick(tied)
		}
	}
	g.lastTank = mode == RemovalHoldingTank && target.UserID != lt.nodes[0].UserID
	return parityOp{kind: parityRemove, user: target.UserID, mode: mode}
}

// promoteCandidates lists the non-root nodes with at least two children
// whose earliest child has width children, and those whose earliest
// children tie on enrolled_at.
func promoteCandidates(lt liveTree, width int) (deep, tied []SubtreeNode) {
	for _, n := range lt.nodes[1:] {
		kids := lt.children[n.UserID]
		if len(kids) < 2 {
			continue
		}
		earliest, ties := earliestChild(kids)
		if len(lt.children[earliest.UserID]) == width {
			deep = append(deep, n)
		}
		if ties > 1 {
			tied = append(tied, n)
		}
	}
	return deep, tied
}

// earliestChild returns the first of kids with the lowest enrolled_at, and
// how many of kids share that enrolled_at.
func earliestChild(kids []SubtreeNode) (SubtreeNode, int) {
	earliest, ties := kids[0], 0
	for _, k := range kids {
		if k.EnrolledAt < earliest.EnrolledAt {
			earliest = k
		}
	}
	for _, k := range kids {
		if k.EnrolledAt == earliest.EnrolledAt {
			ties++
		}
	}
	return earliest, ties
}

// parityCounts tallies the cases the generator's weights exist to force.
type parityCounts struct {
	ties, deepSearch, rootRemovals, loneRootRemovals, tankChains, hasChildren int
}

// observe counts the ties, deep searches and root removals op would meet
// on the tree lt describes.
func (c *parityCounts) observe(op parityOp, lt liveTree, width int) {
	if op.kind != parityRemove {
		return
	}
	if op.user == lt.nodes[0].UserID {
		c.rootRemovals++
		if len(lt.nodes) == 1 {
			c.loneRootRemovals++
		}
		return
	}
	if width == 0 {
		return
	}
	kids := lt.children[op.user]
	if op.mode != RemovalPromoteEarliest || len(kids) < 2 {
		return
	}
	earliest, tied := earliestChild(kids)
	if tied > 1 {
		c.ties++
	}
	if len(lt.children[earliest.UserID]) == width {
		c.deepSearch++
	}
}

// requireForced fails for each forced case treeType should have hit and did not.
func (c parityCounts) requireForced(t *testing.T, treeType string) {
	t.Helper()
	want := map[string]int{"root removals": c.rootRemovals, "removals of a root with no children": c.loneRootRemovals}
	if treeType == treeTypeMatrix {
		want["enrollment ties among promoted siblings"] = c.ties
		want["promotions whose direct slots were full"] = c.deepSearch
		want["chained holding-tank removals"] = c.tankChains
	} else {
		want["HAS_CHILDREN refusals"] = c.hasChildren
	}
	for _, name := range slices.Sorted(maps.Keys(want)) {
		n := want[name]
		if n == 0 {
			t.Errorf("%s: the run produced no %s", treeType, name)
		} else {
			t.Logf("%s: %d %s", treeType, n, name)
		}
	}
}

func TestParityGen_TheSameSeedDrawsTheSameOps(t *testing.T) {
	lt := indexLive([]SubtreeNode{
		vrow(testUserUUID(1), "", nil, 0, "", 0, testUserUUID(2)),
		vrow(testUserUUID(2), testUserUUID(1), intPtr(0), 1, testUserUUID(1), 1),
	})
	draw := func() []string {
		g := newParityGen(7, treeTypeMatrix, 2)
		var out []string
		for range 20 {
			out = append(out, g.op(lt).String())
		}
		return out
	}
	if a, b := draw(), draw(); !slices.Equal(a, b) {
		t.Fatalf("two draws from seed 7 differ:\n%v\n%v", a, b)
	}
}

func TestParityCounts_ObserveFollowsTheSlotOrderedEarliestChild(t *testing.T) {
	r := testUserUUID(1)
	lt := indexLive([]SubtreeNode{
		vrow(r, "", nil, 0, "", 0),
		vrow("x", r, intPtr(0), 1, r, 1),
		vrow("y", r, intPtr(1), 1, r, 1),
		vrow("a", "x", intPtr(1), 2, r, 3),
		vrow("b", "x", intPtr(0), 2, r, 3),
		vrow("c", "y", intPtr(0), 2, r, 2),
		vrow("b1", "b", intPtr(0), 3, r, 4),
		vrow("b2", "b", intPtr(1), 3, r, 5),
		vrow("c1", "c", intPtr(0), 3, r, 4),
		vrow("c2", "c", intPtr(1), 3, r, 5),
	})

	deep, tied := promoteCandidates(lt, 2)
	if len(deep) != 1 || deep[0].UserID != "x" || len(tied) != 1 || tied[0].UserID != "x" {
		t.Fatalf("deep = %v, tied = %v, want only x in each", deep, tied)
	}

	var c parityCounts
	c.observe(parityOp{kind: parityRemove, user: "x", mode: RemovalPromoteEarliest}, lt, 2)
	c.observe(parityOp{kind: parityRemove, user: "y", mode: RemovalPromoteEarliest}, lt, 2)
	c.observe(parityOp{kind: parityRemove, user: "x", mode: RemovalHoldingTank}, lt, 2)
	c.observe(parityOp{kind: parityRemove, user: r, mode: RemovalHoldingTank}, lt, 2)
	want := parityCounts{ties: 1, deepSearch: 1, rootRemovals: 1}
	if c != want {
		t.Fatalf("counts = %+v, want %+v", c, want)
	}
}

func TestParityCounts_ObserveCountsRootRemovalsOutsideMatrix(t *testing.T) {
	r := testUserUUID(1)
	lone := indexLive([]SubtreeNode{vrow(r, "", nil, 0, "", 0)})
	withChild := indexLive([]SubtreeNode{vrow(r, "", nil, 0, "", 0), vrow("x", r, nil, 1, r, 1)})

	var c parityCounts
	c.observe(parityOp{kind: parityRemove, user: r, mode: RemovalLeaf}, lone, 0)
	c.observe(parityOp{kind: parityRemove, user: r, mode: RemovalLeaf}, withChild, 0)
	c.observe(parityOp{kind: parityRemove, user: "x", mode: RemovalLeaf}, withChild, 0)
	want := parityCounts{rootRemovals: 2, loneRootRemovals: 1}
	if c != want {
		t.Fatalf("counts = %+v, want %+v", c, want)
	}
}
