package networkengine

import (
	"container/heap"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/google/uuid"
)

type loadTreeConfig struct {
	matrixParamsSet bool
	matrixWidth     int
	matrixSpillover string
}

// supportedTreeTypes are the accepted tree structures.
var supportedTreeTypes = map[string]bool{
	treeTypeUnilevel: true,
	treeTypeBinary:   true,
	treeTypeMatrix:   true,
}

// supportedSpillover are the spillover values a load may name.
var supportedSpillover = map[string]bool{
	"breadth_first": true,
}

// slotKey identifies one occupied child position. Two nodes claiming the same
// key means the adjacency rows disagree about who sits where. Matrix and
// binary index children by position; unilevel does not.
type slotKey struct {
	parentID string
	position int
}

// validateTreeConfig proves the load's configuration is sound: a supported tree
// type, and for a matrix tree a width and spillover the engine will accept.
func validateTreeConfig(treeID, treeType string, cfg loadTreeConfig) error {
	if !supportedTreeTypes[treeType] {
		return newTreeLoadRejected(TreeLoadConfigInvalid, treeID, nil,
			fmt.Sprintf("tree %s has unsupported type %q", treeID, treeType))
	}
	if treeType != treeTypeMatrix {
		return nil
	}
	if !cfg.matrixParamsSet {
		return newTreeLoadRejected(TreeLoadConfigInvalid, treeID, nil,
			fmt.Sprintf("tree %s is a matrix tree, and its configuration does not mark a width and spillover as set", treeID))
	}
	// MatrixTree::new rejects width < 2, and width is a u8 on the wire.
	if cfg.matrixWidth < 2 || cfg.matrixWidth > math.MaxUint8 {
		return newTreeLoadRejected(TreeLoadConfigInvalid, treeID, nil,
			fmt.Sprintf("tree %s has matrix width %d outside the supported range 2..%d",
				treeID, cfg.matrixWidth, math.MaxUint8))
	}
	if !supportedSpillover[cfg.matrixSpillover] {
		return newTreeLoadRejected(TreeLoadConfigInvalid, treeID, nil,
			fmt.Sprintf("tree %s has unsupported spillover %q", treeID, cfg.matrixSpillover))
	}
	return nil
}

// validateNodes proves the node set is structurally consistent before any
// engine mutation. A tree that fails here leaves the engine untouched, so the
// load can be retried once the data is corrected.
//
// It proves every non-root node's parent and sponsor exists in the set. The
// depth rule also refuses a loop of parent links. It does not look for a loop
// of sponsor links.
//
// cfg supplies matrix width and spillover for the slot rule below.
// validateTreeConfig has already proved both are in range. Binary positions are
// fixed at 0 and 1; unilevel nodes carry no position.
func validateNodes(treeID, treeType string, cfg loadTreeConfig, nodes []TreeNodeRow) error {
	// Pointers, not values: a distributor network can hold hundreds of
	// thousands of rows, and TreeNodeRow is wide. nodes is never mutated here,
	// so the pointers stay valid for the life of the call.
	byID := make(map[string]*TreeNodeRow, len(nodes))
	var root *TreeNodeRow

	for i := range nodes {
		n := &nodes[i]
		if n.UserID == "" {
			return newTreeLoadRejected(TreeLoadDataInvalid, treeID, nil,
				fmt.Sprintf("tree %s has a row with an empty user ID (row ID %q)", treeID, n.ID))
		}
		if id, err := uuid.Parse(n.UserID); err == nil && id == uuid.Nil {
			return newTreeLoadRejected(TreeLoadDataInvalid, treeID, nil,
				fmt.Sprintf("tree %s has a row with the nil UUID as its user ID (row ID %q)", treeID, n.ID),
				n.UserID)
		}
		if _, dup := byID[n.UserID]; dup {
			return newTreeLoadRejected(TreeLoadDataInvalid, treeID, nil,
				fmt.Sprintf("tree %s has duplicate user %s (data corruption?)", treeID, n.UserID),
				n.UserID)
		}
		byID[n.UserID] = n
		if n.Depth == 0 {
			if root != nil {
				return newTreeLoadRejected(TreeLoadDataInvalid, treeID, nil,
					fmt.Sprintf("tree %s has more than one depth-0 root (%s and %s)",
						treeID, root.UserID, n.UserID),
					root.UserID, n.UserID)
			}
			root = n
		}
	}
	if root == nil {
		return newTreeLoadRejected(TreeLoadDataInvalid, treeID, nil,
			fmt.Sprintf("tree %s has no depth-0 root node (data corruption?)", treeID))
	}

	// Root invariants. AddRoot takes neither a parent nor a position, so a row
	// carrying either describes a topology the engine cannot reproduce. Root
	// sponsorship is deliberately exempt: AddRoot takes no sponsor and the
	// engine root carries sponsor: None, so whatever a root row stores is
	// projection metadata that reload drops. See docs/development/network-engine.md.
	if root.ParentID != nil {
		return newTreeLoadRejected(TreeLoadDataInvalid, treeID, nil,
			fmt.Sprintf("root %s in tree %s has parent %s (the engine root has no parent)",
				root.UserID, treeID, *root.ParentID),
			root.UserID, *root.ParentID)
	}
	if root.Position != nil {
		return newTreeLoadRejected(TreeLoadDataInvalid, treeID, nil,
			fmt.Sprintf("root %s in tree %s has position %d (the engine root occupies no slot)",
				root.UserID, treeID, *root.Position),
			root.UserID)
	}

	// Slot rule per tree type, derived once. Every supported type is named
	// explicitly so that adding a fourth to supportedTreeTypes without deciding
	// its slot rule fails here with an actionable message, rather than
	// inheriting limit 0 and rejecting every node with "outside the range
	// 0..-1".
	var limit int
	hasSlots := true
	switch treeType {
	case treeTypeUnilevel:
		// Unilevel appends to the parent's child list; children carry no slot.
		hasSlots = false
	case treeTypeBinary:
		// Binary is a width-2 matrix as far as slot validation is concerned.
		limit = 2
	case treeTypeMatrix:
		limit = cfg.matrixWidth
	default:
		return newTreeLoadRejected(TreeLoadConfigInvalid, treeID, nil,
			fmt.Sprintf("tree %s has type %q with no slot rule (add one to validateNodes)",
				treeID, treeType))
	}

	// Only sized when it will be used. A size hint allocates buckets eagerly,
	// and unilevel skips the slot block entirely — sizing it there would strand
	// megabytes on the tree type most likely to carry hundreds of thousands of
	// rows. Left nil for unilevel, which is safe because the skip below
	// guarantees no read or write.
	var occupied map[slotKey]string
	if hasSlots {
		occupied = make(map[slotKey]string, len(nodes))
	}

	for i := range nodes {
		n := &nodes[i]
		if n.UserID == root.UserID {
			continue
		}
		if n.ParentID == nil || n.SponsorID == nil {
			return newTreeLoadRejected(TreeLoadDataInvalid, treeID, nil,
				fmt.Sprintf("node %s in tree %s has nil parent or sponsor (data corruption?)",
					n.UserID, treeID),
				n.UserID)
		}
		// Only the root may reference itself. A non-root self-sponsor resolves
		// against byID and would pass an existence check, then fail in the
		// engine: the same call that creates the node resolves its sponsor, so
		// the sponsor does not exist yet.
		if *n.ParentID == n.UserID {
			return newTreeLoadRejected(TreeLoadDataInvalid, treeID, nil,
				fmt.Sprintf("node %s in tree %s is its own parent", n.UserID, treeID),
				n.UserID)
		}
		if *n.SponsorID == n.UserID {
			return newTreeLoadRejected(TreeLoadDataInvalid, treeID, nil,
				fmt.Sprintf("node %s in tree %s is its own sponsor", n.UserID, treeID),
				n.UserID)
		}
		parent, ok := byID[*n.ParentID]
		if !ok {
			return newTreeLoadRejected(TreeLoadDataInvalid, treeID, nil,
				fmt.Sprintf("node %s in tree %s references parent %s that is not in the tree",
					n.UserID, treeID, *n.ParentID),
				n.UserID, *n.ParentID)
		}
		if _, ok := byID[*n.SponsorID]; !ok {
			return newTreeLoadRejected(TreeLoadDataInvalid, treeID, nil,
				fmt.Sprintf("node %s in tree %s references sponsor %s that is not in the tree",
					n.UserID, treeID, *n.SponsorID),
				n.UserID, *n.SponsorID)
		}
		// Relaxing this rule lets a loop of parent links through.
		if n.Depth != parent.Depth+1 {
			return newTreeLoadRejected(TreeLoadDataInvalid, treeID, nil,
				fmt.Sprintf("node %s in tree %s has depth %d but parent %s has depth %d",
					n.UserID, treeID, n.Depth, parent.UserID, parent.Depth),
				n.UserID, parent.UserID)
		}

		if !hasSlots {
			if n.Position != nil {
				return newTreeLoadRejected(TreeLoadDataInvalid, treeID, nil,
					fmt.Sprintf("%s node %s in tree %s has position %d, expected none",
						treeType, n.UserID, treeID, *n.Position),
					n.UserID)
			}
			continue
		}

		if n.Position == nil {
			return newTreeLoadRejected(TreeLoadDataInvalid, treeID, nil,
				fmt.Sprintf("%s node %s in tree %s has nil position (the adjacency row is incomplete)",
					treeType, n.UserID, treeID),
				n.UserID)
		}
		pos := *n.Position
		if pos < 0 || pos >= limit {
			return newTreeLoadRejected(TreeLoadDataInvalid, treeID, nil,
				fmt.Sprintf("%s node %s in tree %s has position %d outside the range 0..%d",
					treeType, n.UserID, treeID, pos, limit-1),
				n.UserID)
		}
		key := slotKey{parentID: *n.ParentID, position: pos}
		if other, taken := occupied[key]; taken {
			return newTreeLoadRejected(TreeLoadDataInvalid, treeID, nil,
				fmt.Sprintf("%s nodes %s and %s in tree %s both claim parent %s position %d",
					treeType, other, n.UserID, treeID, *n.ParentID, pos),
				other, n.UserID, *n.ParentID)
		}
		occupied[key] = n.UserID
	}
	return nil
}

// sponsorQueue is a min-heap of nodes whose sponsor is already ordered,
// shallowest first, then earliest enrolled, then user ID. The tuple makes the
// output deterministic regardless of how the store broke ties.
//
// Less has no tiebreak beyond UserID, so two rows sharing a user ID would
// order arbitrarily. validateNodes rejects that case before this runs.
//
// Holds pointers for the same reason validateNodes does: TreeNodeRow is wide
// and a distributor network can hold hundreds of thousands of rows.
type sponsorQueue []*TreeNodeRow

func (q sponsorQueue) Len() int      { return len(q) }
func (q sponsorQueue) Swap(i, j int) { q[i], q[j] = q[j], q[i] }

func (q sponsorQueue) Less(i, j int) bool {
	if q[i].Depth != q[j].Depth {
		return q[i].Depth < q[j].Depth
	}
	if !q[i].EnrolledAt.Equal(q[j].EnrolledAt) {
		return q[i].EnrolledAt.Before(q[j].EnrolledAt)
	}
	return q[i].UserID < q[j].UserID
}

func (q *sponsorQueue) Push(x any) { *q = append(*q, x.(*TreeNodeRow)) }

func (q *sponsorQueue) Pop() any {
	old := *q
	last := len(old) - 1
	item := old[last]
	old[last] = nil // let the row go if the caller drops the queue
	*q = old[:last]
	return item
}

// orderBySponsor proves that the sponsor links hold no loop, and returns the
// nodes with every sponsor before the members they sponsor.
//
// Parent links are left out on purpose. A tree may loop through a mix of
// parent and sponsor links: a member can sit above their own sponsor.
//
// validateNodes must run first. This assumes every sponsor reference resolves
// within nodes, and that only the root self-references.
func orderBySponsor(treeID string, nodes []TreeNodeRow) ([]*TreeNodeRow, error) {
	// waiting[u] = how many rows of u still wait on a sponsor.
	// dependents[u] = users waiting on u.
	waiting := make(map[string]int, len(nodes))
	dependents := make(map[string][]string, len(nodes))
	byID := make(map[string]*TreeNodeRow, len(nodes))

	for i := range nodes {
		n := &nodes[i]
		byID[n.UserID] = n
		if sponsor := orderingSponsor(n); sponsor != "" {
			waiting[n.UserID]++
			dependents[sponsor] = append(dependents[sponsor], n.UserID)
		}
	}

	ready := &sponsorQueue{}
	for i := range nodes {
		if waiting[nodes[i].UserID] == 0 {
			*ready = append(*ready, &nodes[i])
		}
	}
	heap.Init(ready)

	ordered := make([]*TreeNodeRow, 0, len(nodes))
	for ready.Len() > 0 {
		n := heap.Pop(ready).(*TreeNodeRow)
		ordered = append(ordered, n)

		for _, d := range dependents[n.UserID] {
			waiting[d]--
			if waiting[d] == 0 {
				heap.Push(ready, byID[d])
			}
		}
	}

	if len(ordered) != len(nodes) {
		return nil, cycleError(treeID, nodes, ordered, byID)
	}
	return ordered, nil
}

// orderingSponsor returns the sponsor that must come before n, or "" when none
// must. The root's stored sponsor is projection metadata, so it never counts.
func orderingSponsor(n *TreeNodeRow) string {
	if n.ParentID == nil || n.SponsorID == nil || *n.SponsorID == n.UserID {
		return ""
	}
	return *n.SponsorID
}

// preflight proves the rows are structurally consistent and that their sponsor
// links hold no loop. It calls no engine. An empty set passes.
func preflight(treeID, treeType string, cfg loadTreeConfig, nodes []TreeNodeRow) error {
	if len(nodes) == 0 {
		return nil
	}
	if err := validateNodes(treeID, treeType, cfg, nodes); err != nil {
		return err
	}
	_, err := orderBySponsor(treeID, nodes)
	return err
}

// cycleError explains why a sponsor order could not be produced. It runs only
// on the failure path, so it recomputes what it needs rather than making the
// successful pass carry it.
//
// BR-4 requires naming the offending nodes. Listing the stuck set does not
// satisfy that: the set is the cycle members plus everything blocked behind
// them, and the blocked nodes usually outnumber the cycle by a wide margin, so
// any prefix of it can name only bystanders. Instead this walks to a concrete
// cycle and names that, keeping the stuck count as the blast radius.
//
// The walk terminates. Every stuck node's sponsor was never emitted, that
// sponsor is itself stuck, and the stuck set is finite, so following sponsors
// must revisit a node within len(stuck) steps.
// The revisit closes a real cycle.
func cycleError(treeID string, nodes []TreeNodeRow, ordered []*TreeNodeRow, byID map[string]*TreeNodeRow) error {
	emitted := make(map[string]struct{}, len(ordered))
	for _, n := range ordered {
		emitted[n.UserID] = struct{}{}
	}

	var stuck []string
	for _, n := range nodes {
		if _, done := emitted[n.UserID]; !done {
			stuck = append(stuck, n.UserID)
		}
	}
	// Sorted so a given corrupt tree always reports the same cycle, even when
	// it contains several.
	sort.Strings(stuck)

	// Every node was emitted yet the counts disagree, so two rows shared a user
	// ID: both were pushed, one key landed in emitted. validateNodes rejects
	// duplicates, so this needs a broken precondition to reach — but the walk
	// below indexes stuck[0], and a panic here takes down the process rather than
	// returning an error.
	if len(stuck) == 0 {
		return newTreeLoadRejected(TreeLoadDataInvalid, treeID, nil,
			fmt.Sprintf("tree %s: the sponsor order holds %d of %d nodes, and no node is left out (duplicate user IDs?)",
				treeID, len(ordered), len(nodes)))
	}

	// unmet returns id's sponsor when it was never emitted, or "".
	unmet := func(id string) string {
		n, ok := byID[id]
		if !ok {
			return ""
		}
		sponsor := orderingSponsor(n)
		if _, done := emitted[sponsor]; done {
			return ""
		}
		return sponsor
	}

	seenAt := make(map[string]int, len(stuck))
	var path []string
	// "" ends the walk, so a stuck node with an empty user ID would stop it
	// before any cycle is named.
	for cur := stuck[0]; cur != ""; cur = unmet(cur) {
		if idx, ok := seenAt[cur]; ok {
			cycle := append(append([]string{}, path[idx:]...), cur)
			return newTreeLoadRejected(TreeLoadDataInvalid, treeID, nil,
				fmt.Sprintf(
					"tree %s: %d of %d nodes cannot be ordered because their sponsor references form a cycle: %s",
					treeID, len(stuck), len(nodes), strings.Join(cycle, " -> ")),
				cycle...)
		}
		seenAt[cur] = len(path)
		path = append(path, cur)
	}

	// The walk ran out of unmet dependencies instead of closing a loop, so the
	// last hop named a user it could not follow. Name that user and, when the
	// walk took more than one step, whoever referenced it — not every node
	// blocked behind them. validateNodes rejects both causes (dangling
	// references and duplicate rows), so reaching here needs a broken
	// precondition.
	//
	// Deliberately one branch rather than separating "target absent" from
	// "target present but stalled": the second is reachable only through
	// duplicate rows, and an exit no fixture reaches does not survive rewrites.
	//
	// The wording is exact for the absent case and loose for the stalled one,
	// where byID's surviving copy resolves its sponsor and the unmet edge belongs
	// to the shadowed row the message cannot name. Only duplicate rows reach
	// that, and validateNodes rejects them.
	// An empty walk names nobody, so it carries nobody. A bare
	// path[len(path)-1] would also panic and take down the process rather than
	// returning an error.
	stopped := ""
	var named []string
	if len(path) > 0 {
		stopped = path[len(path)-1]
		named = append(named, stopped)
	}
	via := ""
	if len(path) >= 2 {
		via = fmt.Sprintf(", reached from %s", path[len(path)-2])
		named = append(named, path[len(path)-2])
	}
	return newTreeLoadRejected(TreeLoadDataInvalid, treeID, nil,
		fmt.Sprintf(
			"tree %s: %d of %d nodes cannot be ordered (the sponsor order stops at %s%s, whose sponsor cannot be resolved)",
			treeID, len(stuck), len(nodes), stopped, via),
		named...)
}
