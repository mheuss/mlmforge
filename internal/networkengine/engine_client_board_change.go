package networkengine

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
)

// Step kinds for BoardStep.Kind.
const (
	BoardStepSeat     = "seat"
	BoardStepUnseat   = "unseat"
	BoardStepSplit    = "split"
	BoardStepDissolve = "dissolve"
)

// BoardStep is one step of a board change set. Kind decides which fields are sent.
type BoardStep struct {
	Kind         string     `json:"kind"`
	BoardID      string     `json:"board_id"`
	UserID       string     `json:"user_id"`
	Position     *uint32    `json:"position"`
	CycledUserID string     `json:"cycled_user_id"`
	NewBoards    []NewBoard `json:"new_boards"`
	UserIDs      []string   `json:"user_ids"`
}

// MarshalJSON writes the fields the step's kind takes, and a nil list as an empty one. It refuses a seat step with no position.
func (s BoardStep) MarshalJSON() ([]byte, error) {
	out := map[string]any{"kind": s.Kind, "board_id": s.BoardID}
	switch s.Kind {
	case BoardStepSeat:
		if s.Position == nil {
			return nil, fmt.Errorf("board step %q has no value for %q", s.Kind, "position")
		}
		out["user_id"], out["position"] = s.UserID, s.Position
	case BoardStepUnseat:
		out["user_id"] = s.UserID
	case BoardStepSplit:
		boards := make([]NewBoard, 0, len(s.NewBoards))
		for _, b := range s.NewBoards {
			b.UserIDs = nonNilList(b.UserIDs)
			boards = append(boards, b)
		}
		out["cycled_user_id"], out["new_boards"] = s.CycledUserID, boards
	case BoardStepDissolve:
		out["user_ids"] = nonNilList(s.UserIDs)
	default:
		return nil, fmt.Errorf("board step kind %q is unknown", s.Kind)
	}
	return json.Marshal(out)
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

// requiredField is a key a JSON object must hold, and where its value goes.
type requiredField struct {
	name  string
	value any
}

// readFields reads sent into fields. It refuses a missing key, a null and an extra key. where starts its messages.
func readFields(where string, sent map[string]json.RawMessage, fields []requiredField) error {
	for _, f := range fields {
		raw, ok := sent[f.name]
		if !ok || string(raw) == "null" {
			return fmt.Errorf("%s has no value for %q", where, f.name)
		}
		if err := json.Unmarshal(raw, f.value); err != nil {
			return fmt.Errorf("%s %q: %w", where, f.name, err)
		}
		if i := nullEntry(raw); i >= 0 {
			return fmt.Errorf("%s %q entry %d is null", where, f.name, i)
		}
		delete(sent, f.name)
	}
	if len(sent) > 0 {
		return fmt.Errorf("%s does not take %q", where, slices.Sorted(maps.Keys(sent))[0])
	}
	return nil
}

// UnmarshalJSON reads a step, and refuses one whose keys are not those its kind takes.
func (s *BoardStep) UnmarshalJSON(data []byte) error {
	var sent map[string]json.RawMessage
	if err := json.Unmarshal(data, &sent); err != nil {
		return err
	}
	var step BoardStep
	if raw, ok := sent["kind"]; ok {
		if err := json.Unmarshal(raw, &step.Kind); err != nil {
			return fmt.Errorf("board step \"kind\": %w", err)
		}
	}
	delete(sent, "kind")
	var newBoards []json.RawMessage
	fields := []requiredField{{"board_id", &step.BoardID}}
	switch step.Kind {
	case BoardStepSeat:
		fields = append(fields, requiredField{"user_id", &step.UserID}, requiredField{"position", &step.Position})
	case BoardStepUnseat:
		fields = append(fields, requiredField{"user_id", &step.UserID})
	case BoardStepSplit:
		fields = append(fields, requiredField{"cycled_user_id", &step.CycledUserID}, requiredField{"new_boards", &newBoards})
	case BoardStepDissolve:
		fields = append(fields, requiredField{"user_ids", &step.UserIDs})
	default:
		return fmt.Errorf("board step kind %q is unknown", step.Kind)
	}
	if err := readFields(fmt.Sprintf("board step %q", step.Kind), sent, fields); err != nil {
		return err
	}
	if step.Kind == BoardStepSplit {
		step.NewBoards = make([]NewBoard, len(newBoards))
	}
	for i, raw := range newBoards {
		if err := json.Unmarshal(raw, &step.NewBoards[i]); err != nil {
			return fmt.Errorf("board step %q \"new_boards\" entry %d: %w", step.Kind, i, err)
		}
	}
	*s = step
	return nil
}

// UnmarshalJSON reads a new board, and refuses a missing key, a null, an extra key and a negative seq.
func (b *NewBoard) UnmarshalJSON(data []byte) error {
	var sent map[string]json.RawMessage
	if err := json.Unmarshal(data, &sent); err != nil {
		return err
	}
	var board NewBoard
	if err := readFields("new board", sent, []requiredField{
		{"board_id", &board.BoardID}, {"seq", &board.Seq}, {"user_ids", &board.UserIDs},
	}); err != nil {
		return err
	}
	if board.Seq < 0 {
		return fmt.Errorf("new board has seq %d", board.Seq)
	}
	*b = board
	return nil
}
