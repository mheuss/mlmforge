package networkengine

import (
	"context"
	"fmt"
	"slices"
)

// treeReader lists the engine reads a TreeView is built from.
type treeReader interface {
	GetSubtree(ctx context.Context, structure, userID string) ([]SubtreeNode, error)
	GetSponsorUpline(ctx context.Context, structure, userID string, depth uint32) ([]EngineNode, error)
}

// engineView is a TreeView built from engine reads.
type engineView struct {
	width int
	nodes map[string]ViewNode
}

func (v engineView) Node(userID string) (ViewNode, bool) {
	n, ok := v.nodes[userID]
	if !ok {
		return ViewNode{}, false
	}
	n.Position = copyPointer(n.Position)
	n.Children = slices.Clone(n.Children)
	n.Sponsored = slices.Clone(n.Sponsored)
	return n, true
}

func (v engineView) Width() int { return v.width }

// loadTreeView reads userID's subtree and sponsor upline into a TreeView.
func loadTreeView(ctx context.Context, r treeReader, structure, userID string, width int) (TreeView, error) {
	sub, err := r.GetSubtree(ctx, structure, userID)
	if err != nil {
		return nil, fmt.Errorf("load tree view of %s: %w", userID, err)
	}
	if len(sub) > 0 && sub[0].UserID != userID {
		return nil, fmt.Errorf("load tree view of %s: get_subtree's first entry is %s", userID, sub[0].UserID)
	}
	up, err := r.GetSponsorUpline(ctx, structure, userID, 0)
	if err != nil {
		return nil, fmt.Errorf("load tree view of %s: %w", userID, err)
	}
	return buildTreeView(sub, up, width)
}

// buildTreeView assembles a view from a breadth-first subtree and the sponsor
// upline of the subtree's first node, closest sponsor first.
func buildTreeView(sub []SubtreeNode, up []EngineNode, width int) (engineView, error) {
	if len(sub) == 0 {
		return engineView{}, fmt.Errorf("build tree view: the subtree has no entries")
	}
	v := engineView{width: width, nodes: make(map[string]ViewNode, len(sub)+len(up))}
	for _, s := range sub {
		if _, dup := v.nodes[s.UserID]; dup {
			return engineView{}, fmt.Errorf("build tree view: the subtree lists %s twice", s.UserID)
		}
		v.nodes[s.UserID] = ViewNode{UserID: s.UserID, ParentID: derefID(s.ParentID), Position: s.Position, Depth: s.Depth,
			SponsorID: derefID(s.SponsorID), EnrolledAt: s.EnrolledAt, Sponsored: s.Sponsored, InSubtree: true}
	}
	for _, s := range sub[1:] {
		parent, ok := v.nodes[derefID(s.ParentID)]
		if !ok {
			return engineView{}, fmt.Errorf("build tree view: %s names parent %q, which the subtree does not list", s.UserID, derefID(s.ParentID))
		}
		parent.Children = append(parent.Children, s.UserID)
		v.nodes[parent.UserID] = parent
	}
	first := ""
	if len(up) > 0 {
		first = up[0].UserID
	}
	if top := v.nodes[sub[0].UserID]; top.SponsorID != first {
		return engineView{}, fmt.Errorf("build tree view: %s has sponsor %q, and its sponsor upline starts at %q", top.UserID, top.SponsorID, first)
	}
	for i, u := range up {
		if u.UserID == "" {
			return engineView{}, fmt.Errorf("build tree view: sponsor upline entry %d has no user_id", i)
		}
		sponsor := ""
		if i+1 < len(up) {
			sponsor = up[i+1].UserID
		}
		if held, ok := v.nodes[u.UserID]; ok {
			if held.SponsorID != sponsor {
				return engineView{}, fmt.Errorf("build tree view: %s is already held with sponsor %q, and has %q in the sponsor upline", u.UserID, held.SponsorID, sponsor)
			}
			continue
		}
		v.nodes[u.UserID] = ViewNode{UserID: u.UserID, Depth: u.Depth, SponsorID: sponsor, EnrolledAt: u.EnrolledAt}
	}
	listedBy := make(map[string]string)
	for _, s := range sub {
		for _, r := range s.Sponsored {
			if by, dup := listedBy[r]; dup {
				return engineView{}, fmt.Errorf("build tree view: %s is listed as a recruit of %s and of %s", r, by, s.UserID)
			}
			listedBy[r] = s.UserID
			held, ok := v.nodes[r]
			if !ok {
				v.nodes[r] = ViewNode{UserID: r, SponsorID: s.UserID}
				continue
			}
			if held.SponsorID != s.UserID {
				return engineView{}, fmt.Errorf("build tree view: %s lists recruit %s, which has sponsor %q", s.UserID, r, held.SponsorID)
			}
		}
	}
	ids := make([]string, 0, len(sub)+len(up))
	for _, s := range sub {
		ids = append(ids, s.UserID)
	}
	for _, u := range up {
		ids = append(ids, u.UserID)
	}
	for _, id := range ids {
		sponsor := v.nodes[id].SponsorID
		if n, ok := v.nodes[sponsor]; ok && n.InSubtree && listedBy[id] != sponsor {
			return engineView{}, fmt.Errorf("build tree view: %s has sponsor %q, whose sponsored list does not name it", id, sponsor)
		}
	}
	return v, nil
}

// derefID returns the ID p points to, or "" for nil.
func derefID(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// slotReader holds the engine reads that list a parent's children and their slots.
type slotReader interface {
	TreeInspector
	GetDownline(ctx context.Context, structure, userID string, depth uint32) ([]EngineNode, error)
}

// readTakenSlots returns the slot of each live child of parent, in child order.
func readTakenSlots(ctx context.Context, r slotReader, structure, parent string) ([]int, error) {
	kids, err := r.GetDownline(ctx, structure, parent, 1)
	if err != nil {
		return nil, fmt.Errorf("read the children of %s: %w", parent, err)
	}
	taken := make([]int, 0, len(kids))
	for _, k := range kids {
		pos, err := r.GetPosition(ctx, structure, k.UserID)
		if err != nil {
			return nil, fmt.Errorf("read the slot of %s under %s: %w", k.UserID, parent, err)
		}
		taken = append(taken, pos.Position)
	}
	return taken, nil
}
