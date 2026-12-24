package networkengine

import (
	"cmp"
	"fmt"
	"slices"
)

// v1StreamAllowance plans the freezes, unfreezes and new streams that move a person toward their total.
type v1StreamAllowance struct {
	limit   uint32
	freezes bool
}

func (a v1StreamAllowance) CheckTotal(total uint32) error {
	if total > a.limit {
		return refusedAs(RefusalAllowanceAboveLimit, fmt.Errorf("the total is %d; the limit is %d", total, a.limit))
	}
	return nil
}

func (a v1StreamAllowance) PlanTotal(person StreamlinePerson, total, nextStreamID uint32, at int64) []StreamStep {
	owned := slices.DeleteFunc(slices.Clone(person.Streams), func(s StreamSeat) bool { return !s.Owned })
	slices.SortFunc(owned, func(x, y StreamSeat) int {
		return cmp.Or(cmp.Compare(x.CreatedAt, y.CreatedAt), cmp.Compare(x.ID, y.ID))
	})
	var frozen, open []uint32
	for _, s := range owned {
		if s.Frozen {
			frozen = append(frozen, s.ID)
		} else {
			open = append(open, s.ID)
		}
	}
	counted := uint32(len(person.Streams) - len(frozen))
	if total < counted {
		return a.lower(open, counted-total)
	}
	return raise(person.UserID, frozen, total-counted, nextStreamID, at)
}

// lower freezes up to excess of the open streams, newest first.
func (a v1StreamAllowance) lower(open []uint32, excess uint32) []StreamStep {
	if !a.freezes || len(open) == 0 {
		return nil
	}
	slices.Reverse(open)
	return []StreamStep{{Kind: StreamStepFreeze, StreamIDs: open[:min(int(excess), len(open))]}}
}

// raise unfreezes streams oldest first, then opens new ones for whatever is still missing.
func raise(owner string, frozen []uint32, missing, nextStreamID uint32, at int64) []StreamStep {
	var steps []StreamStep
	thaw := min(int(missing), len(frozen))
	if thaw > 0 {
		steps = append(steps, StreamStep{Kind: StreamStepUnfreeze, StreamIDs: frozen[:thaw]})
	}
	if count := missing - uint32(thaw); count > 0 {
		steps = append(steps, openStreams(owner, nextStreamID, count, at))
	}
	return steps
}

// openStreams is the step that opens count streams for owner.
func openStreams(owner string, firstStreamID, count uint32, at int64) StreamStep {
	return StreamStep{Kind: StreamStepOpenStreams, FirstStreamID: firstStreamID, Count: count, OwnerID: &owner, CreatedAt: at}
}
