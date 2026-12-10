package networkengine

import (
	"context"
	"maps"
	"slices"
)

// GetSubtree returns userID's node and every node below it, breadth first,
// with each parent's children in position order.
func (f *fakeWriterEngine) GetSubtree(_ context.Context, structure, userID string) ([]SubtreeNode, error) {
	f.calls = append(f.calls, "get_subtree")
	userID, err := parseRequestUUID("user_id", userID)
	if err != nil {
		return nil, err
	}
	t, err := f.tree(structure)
	if err != nil {
		return nil, err
	}
	if _, ok := t.nodes[userID]; !ok {
		return nil, fakeEngineError(engineCodeUserNotFound, "user %s not found in tree", userID)
	}
	children := map[string][]string{}
	for _, id := range slices.Sorted(maps.Keys(t.nodes)) {
		if parent := t.nodes[id].ParentUserID; parent != nil {
			children[*parent] = append(children[*parent], id)
		}
	}
	var out []SubtreeNode
	for queue := []string{userID}; len(queue) > 0; queue = queue[1:] {
		id := queue[0]
		pos := t.nodes[id]
		node := SubtreeNode{UserID: id, ParentID: copyPointer(pos.ParentUserID), Depth: pos.Depth,
			SponsorID: copyPointer(pos.SponsorUserID), EnrolledAt: pos.EnrolledAt, Sponsored: append([]string{}, t.sponsored[id]...)}
		if pos.ParentUserID != nil && t.treeType != treeTypeUnilevel {
			node.Position = &pos.Position
		}
		out = append(out, node)
		kids := children[id]
		slices.SortFunc(kids, t.compareSlots)
		queue = append(queue, kids...)
	}
	return out, nil
}

// GetSponsorUpline returns userID's sponsors, closest first, up to depth of
// them, or all of them when depth is 0.
func (f *fakeWriterEngine) GetSponsorUpline(_ context.Context, structure, userID string, depth uint32) ([]EngineNode, error) {
	userID, err := parseRequestUUID("user_id", userID)
	if err != nil {
		return nil, err
	}
	t, err := f.tree(structure)
	if err != nil {
		return nil, err
	}
	pos, ok := t.nodes[userID]
	if !ok {
		return nil, fakeEngineError(engineCodeUserNotFound, "user %s not found in tree", userID)
	}
	out := []EngineNode{}
	for pos.SponsorUserID != nil && (depth == 0 || uint32(len(out)) < depth) {
		pos = t.nodes[*pos.SponsorUserID]
		out = append(out, EngineNode{UserID: pos.UserID, Depth: pos.Depth, EnrolledAt: pos.EnrolledAt})
	}
	return out, nil
}
