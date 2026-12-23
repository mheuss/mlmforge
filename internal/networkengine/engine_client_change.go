package networkengine

import (
	"context"
	"fmt"
)

// Step kinds for ChangeStep.Kind.
const (
	StepPlaceRoot     = "place_root"
	StepPlace         = "place"
	StepMove          = "move"
	StepDetachLeaf    = "detach_leaf"
	StepDetachNode    = "detach_node"
	StepDetachSubtree = "detach_subtree"
	StepSetSponsor    = "set_sponsor"
)

// Engine refusal codes for change sets.
const (
	engineCodeChangeStepRefused       = "CHANGE_STEP_REFUSED"
	engineCodeChangeFinalStateRefused = "CHANGE_FINAL_STATE_REFUSED"
	engineCodeSponsorlessNonRoot      = "SPONSORLESS_NON_ROOT"
	engineCodeTreeUnusable            = "TREE_UNUSABLE"
	engineCodeUserNotFound            = "USER_NOT_FOUND"
)

// ChangeStep is one step of a change set, in its wire shape.
type ChangeStep struct {
	Kind       string  `json:"kind"`
	UserID     string  `json:"user_id"`
	ParentID   *string `json:"parent_id,omitempty"`
	Position   *int    `json:"position,omitempty"`
	SponsorID  *string `json:"sponsor_id,omitempty"`
	EnrolledAt *int64  `json:"enrolled_at,omitempty"`
	ToTank     *bool   `json:"to_tank,omitempty"`
}

// MovedNode is a live node a change set placed, or whose parent, slot or depth it changed.
type MovedNode struct {
	UserID   string
	ParentID string
	Position *int
	Depth    uint32
}

// DetachedMember is one member of a detached subtree.
type DetachedMember struct {
	UserID     string
	SponsorID  *string
	EnrolledAt int64
}

// DetachedSubtree lists the members one detach_subtree step removed.
type DetachedSubtree struct {
	StepIndex int
	ToTank    bool
	Members   []DetachedMember
}

// ApplyChangeResult is what apply_change reports.
type ApplyChangeResult struct {
	Tombstoned       []string
	Moved            []MovedNode
	DetachedSubtrees []DetachedSubtree
}

// A nil pointer in these wire types is an absent or null key.
type applyChangeWire struct {
	Tombstoned       *[]string              `json:"tombstoned"`
	Moved            *[]movedWire           `json:"moved"`
	DetachedSubtrees *[]detachedSubtreeWire `json:"detached_subtrees"`
}

type movedWire struct {
	UserID   *string `json:"user_id"`
	ParentID *string `json:"parent_id"`
	Position *int    `json:"position"`
	Depth    *uint32 `json:"depth"`
}

type detachedSubtreeWire struct {
	StepIndex *int                  `json:"step_index"`
	ToTank    *bool                 `json:"to_tank"`
	Members   *[]detachedMemberWire `json:"members"`
}

type detachedMemberWire struct {
	UserID     *string `json:"user_id"`
	SponsorID  *string `json:"sponsor_id"`
	EnrolledAt *int64  `json:"enrolled_at"`
}

// SubtreeNode is one entry of a get_subtree answer.
type SubtreeNode struct {
	UserID     string   `json:"user_id"`
	ParentID   *string  `json:"parent_id"`
	Position   *int     `json:"position"`
	Depth      uint32   `json:"depth"`
	SponsorID  *string  `json:"sponsor_id"`
	EnrolledAt int64    `json:"enrolled_at"`
	Sponsored  []string `json:"sponsored"`
}

// subtreeNodeWire is one get_subtree entry as decoded.
type subtreeNodeWire struct {
	UserID     *string   `json:"user_id"`
	ParentID   *string   `json:"parent_id"`
	Position   *int      `json:"position"`
	Depth      *uint32   `json:"depth"`
	SponsorID  *string   `json:"sponsor_id"`
	EnrolledAt *int64    `json:"enrolled_at"`
	Sponsored  *[]string `json:"sponsored"`
}

// GetSubtree reads every node in userID's subtree, breadth-first.
func (c *EngineClient) GetSubtree(ctx context.Context, structure, userID string) ([]SubtreeNode, error) {
	entries, err := callInto[[]subtreeNodeWire](c, ctx, "get_subtree", map[string]any{"structure": structure, "user_id": userID})
	if err != nil {
		return nil, err
	}
	if entries == nil {
		return nil, fmt.Errorf("get_subtree: response is null, not a list")
	}
	return subtreeFrom(entries)
}

// subtreeFrom checks each decoded get_subtree entry and returns the entries.
func subtreeFrom(entries []subtreeNodeWire) ([]SubtreeNode, error) {
	out := make([]SubtreeNode, 0, len(entries))
	for i, e := range entries {
		if e.UserID == nil || *e.UserID == "" {
			return nil, fmt.Errorf("get_subtree: entry %d has an absent, null or empty \"user_id\"", i)
		}
		if e.ParentID != nil && *e.ParentID == "" {
			return nil, fmt.Errorf("get_subtree: entry for %s has an empty \"parent_id\"", *e.UserID)
		}
		if e.SponsorID != nil && *e.SponsorID == "" {
			return nil, fmt.Errorf("get_subtree: entry for %s has an empty \"sponsor_id\"", *e.UserID)
		}
		if e.Depth == nil {
			return nil, fmt.Errorf("get_subtree: entry for %s has no \"depth\"", *e.UserID)
		}
		if e.EnrolledAt == nil {
			return nil, fmt.Errorf("get_subtree: entry for %s has no \"enrolled_at\"", *e.UserID)
		}
		if e.Sponsored == nil {
			return nil, fmt.Errorf("get_subtree: entry for %s has no \"sponsored\" list", *e.UserID)
		}
		for j, s := range *e.Sponsored {
			if s == "" {
				return nil, fmt.Errorf("get_subtree: entry for %s has an empty \"sponsored\" ID at index %d", *e.UserID, j)
			}
		}
		out = append(out, SubtreeNode{UserID: *e.UserID, ParentID: e.ParentID, Position: e.Position, Depth: *e.Depth,
			SponsorID: e.SponsorID, EnrolledAt: *e.EnrolledAt, Sponsored: *e.Sponsored})
	}
	return out, nil
}

// CheckChange asks whether apply_change would accept steps, changing nothing.
func (c *EngineClient) CheckChange(ctx context.Context, structure string, steps []ChangeStep) error {
	_, err := c.call(ctx, "check_change", map[string]any{"structure": structure, "steps": nonNilSteps(steps)})
	return err
}

// ApplyChange applies steps whole, or returns the engine's refusal.
func (c *EngineClient) ApplyChange(ctx context.Context, structure string, steps []ChangeStep, eventID string) (ApplyChangeResult, error) {
	w, err := callInto[applyChangeWire](c, ctx, "apply_change", map[string]any{"structure": structure, "steps": nonNilSteps(steps), "event_id": eventID})
	if err != nil {
		return ApplyChangeResult{}, err
	}
	switch {
	case w.Tombstoned == nil:
		return ApplyChangeResult{}, fmt.Errorf("apply_change: response \"tombstoned\" is absent or null")
	case w.Moved == nil:
		return ApplyChangeResult{}, fmt.Errorf("apply_change: response \"moved\" is absent or null")
	case w.DetachedSubtrees == nil:
		return ApplyChangeResult{}, fmt.Errorf("apply_change: response \"detached_subtrees\" is absent or null")
	}
	for i, id := range *w.Tombstoned {
		if id == "" {
			return ApplyChangeResult{}, fmt.Errorf("apply_change: tombstoned entry %d is empty or null", i)
		}
	}
	moved, err := movedFrom(*w.Moved)
	if err != nil {
		return ApplyChangeResult{}, err
	}
	detached, err := detachedFrom(*w.DetachedSubtrees)
	if err != nil {
		return ApplyChangeResult{}, err
	}
	return ApplyChangeResult{Tombstoned: *w.Tombstoned, Moved: moved, DetachedSubtrees: detached}, nil
}

// movedFrom checks each decoded moved entry and returns the entries.
func movedFrom(entries []movedWire) ([]MovedNode, error) {
	out := make([]MovedNode, 0, len(entries))
	for i, e := range entries {
		if e.UserID == nil {
			return nil, fmt.Errorf("apply_change: moved entry %d has no \"user_id\"", i)
		}
		if e.ParentID == nil {
			return nil, fmt.Errorf("apply_change: moved entry for %s has no \"parent_id\"", *e.UserID)
		}
		if e.Depth == nil {
			return nil, fmt.Errorf("apply_change: moved entry for %s has no \"depth\"", *e.UserID)
		}
		out = append(out, MovedNode{UserID: *e.UserID, ParentID: *e.ParentID, Position: e.Position, Depth: *e.Depth})
	}
	return out, nil
}

// detachedFrom checks each decoded detached subtree and its members and returns them.
func detachedFrom(entries []detachedSubtreeWire) ([]DetachedSubtree, error) {
	out := make([]DetachedSubtree, 0, len(entries))
	for i, e := range entries {
		if e.StepIndex == nil {
			return nil, fmt.Errorf("apply_change: detached_subtrees entry %d has no \"step_index\"", i)
		}
		if e.ToTank == nil {
			return nil, fmt.Errorf("apply_change: detached_subtrees entry %d has no \"to_tank\"", i)
		}
		if e.Members == nil {
			return nil, fmt.Errorf("apply_change: detached_subtrees entry %d has no \"members\"", i)
		}
		members := make([]DetachedMember, 0, len(*e.Members))
		for j, m := range *e.Members {
			if m.UserID == nil {
				return nil, fmt.Errorf("apply_change: detached_subtrees entry %d member %d has no \"user_id\"", i, j)
			}
			if m.EnrolledAt == nil {
				return nil, fmt.Errorf("apply_change: detached_subtrees entry %d member %s has no \"enrolled_at\"", i, *m.UserID)
			}
			members = append(members, DetachedMember{UserID: *m.UserID, SponsorID: m.SponsorID, EnrolledAt: *m.EnrolledAt})
		}
		out = append(out, DetachedSubtree{StepIndex: *e.StepIndex, ToTank: *e.ToTank, Members: members})
	}
	return out, nil
}

// nonNilSteps returns steps, or an empty slice when steps is nil.
func nonNilSteps(steps []ChangeStep) []ChangeStep {
	if steps == nil {
		return []ChangeStep{}
	}
	return steps
}
