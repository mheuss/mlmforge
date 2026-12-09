package networkengine

import "fmt"

// v1Slots chooses the first open slot breadth-first under the sponsor.
type v1Slots struct{}

func (v1Slots) ChooseSlot(v TreeView, sponsorID string) (string, int, error) {
	if v.Width() < 0 || v.Width() == 1 {
		return "", 0, fmt.Errorf("choose slot: the view of sponsor %s has width %d", sponsorID, v.Width())
	}
	if v.Width() == 0 {
		return "", 0, &PolicyRefusal{Code: policyCodePositionRequired,
			Message: fmt.Sprintf("the view of sponsor %s has width %d", sponsorID, v.Width())}
	}
	g, err := gridFrom(v, sponsorID)
	if err != nil {
		return "", 0, err
	}
	return g.firstOpenSlot(sponsorID)
}

// slotGrid holds each node's slots, "" for an empty slot.
type slotGrid struct {
	width int
	slots map[string][]string
}

// gridFrom reads the slots of start and every node below it in v.
func gridFrom(v TreeView, start string) (slotGrid, error) {
	g := slotGrid{width: v.Width(), slots: map[string][]string{}}
	queue := []string{start}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if _, done := g.slots[id]; done {
			continue
		}
		n, ok := v.Node(id)
		if !ok {
			return slotGrid{}, fmt.Errorf("slot grid: %s is not in the view", id)
		}
		if !n.InSubtree {
			return slotGrid{}, fmt.Errorf("slot grid: %s is in the view but outside the viewed subtree", id)
		}
		row := make([]string, g.width)
		for _, c := range n.Children {
			child, ok := v.Node(c)
			if !ok {
				return slotGrid{}, fmt.Errorf("slot grid: child %s of %s is not in the view", c, id)
			}
			if child.Position == nil || *child.Position < 0 || *child.Position >= g.width {
				return slotGrid{}, fmt.Errorf("slot grid: child %s of %s has position %s, outside width %d", c, id, positionText(child.Position), g.width)
			}
			if prev := row[*child.Position]; prev != "" {
				return slotGrid{}, fmt.Errorf("slot grid: children %s and %s of %s both have position %d", prev, c, id, *child.Position)
			}
			row[*child.Position] = c
			queue = append(queue, c)
		}
		g.slots[id] = row
	}
	return g, nil
}

// firstOpenSlot searches breadth-first from start, scanning each node's slots in order.
func (g slotGrid) firstOpenSlot(start string) (string, int, error) {
	queue := []string{start}
	seen := map[string]bool{}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if seen[cur] {
			continue
		}
		seen[cur] = true
		row, ok := g.slots[cur]
		if !ok {
			return "", 0, fmt.Errorf("spillover search from %s reached %s, which the grid does not hold", start, cur)
		}
		for pos, child := range row {
			if child == "" {
				return cur, pos, nil
			}
		}
		queue = append(queue, row...)
	}
	return "", 0, fmt.Errorf("spillover search from %s found no open slot after searching %d nodes", start, len(seen))
}
