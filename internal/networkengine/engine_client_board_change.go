package networkengine

import (
	"context"
	"fmt"
	"slices"
)

// Step kinds for BoardStep.Kind.
const (
	BoardStepSeat     = "seat"
	BoardStepUnseat   = "unseat"
	BoardStepSplit    = "split"
	BoardStepDissolve = "dissolve"
)

// BoardStep is one step of a board change set, in its wire shape.
// A nil NewBoards or UserIDs is left out. An empty one is sent.
type BoardStep struct {
	Kind         string     `json:"kind"`
	BoardID      string     `json:"board_id"`
	UserID       string     `json:"user_id,omitempty"`
	Position     *uint32    `json:"position,omitempty"`
	CycledUserID string     `json:"cycled_user_id,omitempty"`
	NewBoards    []NewBoard `json:"new_boards,omitzero"`
	UserIDs      []string   `json:"user_ids,omitzero"`
}

// NewBoard is one board a split makes, with its people in seat order.
type NewBoard struct {
	BoardID string   `json:"board_id"`
	Seq     int64    `json:"seq"`
	UserIDs []string `json:"user_ids"`
}

// BoardPlanState is a whole board plan.
type BoardPlanState struct {
	Width        uint8
	Height       uint8
	NextBoardSeq int64
	Boards       []BoardState
}

// BoardState is one board, with its people in seat order.
type BoardState struct {
	BoardID        string
	Seq            int64
	ParentBoardID  *string
	CreatedAt      int64
	LastActivityAt int64
	UserIDs        []string
}

// A nil pointer in these wire types is an absent or null key.
type boardPlanWire struct {
	Width        *uint8            `json:"width"`
	Height       *uint8            `json:"height"`
	NextBoardSeq *int64            `json:"next_board_seq"`
	Boards       *[]boardStateWire `json:"boards"`
}

type boardStateWire struct {
	BoardID        *string             `json:"board_id"`
	Seq            *int64              `json:"seq"`
	ParentBoardID  nullableKey[string] `json:"parent_board_id"`
	CreatedAt      *int64              `json:"created_at"`
	LastActivityAt *int64              `json:"last_activity_at"`
	UserIDs        *[]string           `json:"user_ids"`
}

// CreateChangeSetBoardPlan creates a board plan that holds no settings and one empty board.
func (c *EngineClient) CreateChangeSetBoardPlan(ctx context.Context, structure string, width, height uint8, firstBoardID string, createdAt int64) error {
	return c.callConfirmed(ctx, "create_board_plan", "created", map[string]any{
		"structure":      structure,
		"width":          width,
		"height":         height,
		"first_board_id": firstBoardID,
		"timestamp":      createdAt,
	})
}

// CheckBoardChange checks steps against structure without applying them.
func (c *EngineClient) CheckBoardChange(ctx context.Context, structure string, steps []BoardStep, changedAt int64) error {
	return c.callConfirmed(ctx, "check_board_change", "checked", map[string]any{
		"structure":  structure,
		"steps":      nonNilList(steps),
		"changed_at": changedAt,
	})
}

// ApplyBoardChange applies steps to structure as one change.
func (c *EngineClient) ApplyBoardChange(ctx context.Context, structure string, steps []BoardStep, changedAt int64, eventID string) error {
	return c.callConfirmed(ctx, "apply_board_change", "applied", map[string]any{
		"structure":  structure,
		"steps":      nonNilList(steps),
		"changed_at": changedAt,
		"event_id":   eventID,
	})
}

// GetBoardPlan reads every board in structure and the people on it.
func (c *EngineClient) GetBoardPlan(ctx context.Context, structure string) (*BoardPlanState, error) {
	const op = "get_board_plan"
	w, err := callInto[boardPlanWire](c, ctx, op, map[string]any{"structure": structure})
	if err != nil {
		return nil, err
	}
	if err := requireKeys(op+": response",
		wireKey{"width", w.Width != nil},
		wireKey{"height", w.Height != nil},
		wireKey{"next_board_seq", w.NextBoardSeq != nil},
		wireKey{"boards", w.Boards != nil},
	); err != nil {
		return nil, err
	}
	out := &BoardPlanState{Width: *w.Width, Height: *w.Height, NextBoardSeq: *w.NextBoardSeq, Boards: make([]BoardState, 0, len(*w.Boards))}
	for i, b := range *w.Boards {
		board, err := b.board(fmt.Sprintf("%s: boards entry %d", op, i))
		if err != nil {
			return nil, err
		}
		out.Boards = append(out.Boards, board)
	}
	return out, nil
}

// board checks one decoded boards entry and returns it.
func (b boardStateWire) board(where string) (BoardState, error) {
	if err := requireKeys(where,
		wireKey{"board_id", isID(b.BoardID)},
		wireKey{"seq", b.Seq != nil},
		wireKey{"parent_board_id", isIDOrNull(b.ParentBoardID)},
		wireKey{"created_at", b.CreatedAt != nil},
		wireKey{"last_activity_at", b.LastActivityAt != nil},
		wireKey{"user_ids", b.UserIDs != nil},
	); err != nil {
		return BoardState{}, err
	}
	if i := slices.Index(*b.UserIDs, ""); i >= 0 {
		return BoardState{}, fmt.Errorf("%s user_ids entry %d is empty or null", where, i)
	}
	return BoardState{BoardID: *b.BoardID, Seq: *b.Seq, ParentBoardID: b.ParentBoardID.value,
		CreatedAt: *b.CreatedAt, LastActivityAt: *b.LastActivityAt, UserIDs: *b.UserIDs}, nil
}
