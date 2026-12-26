package networkengine

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/platform"
)

// maxBoardChangeBytes is the most JSON one change's steps and cycles can take.
const maxBoardChangeBytes = platform.MaxJSONFieldBytes

// BoardEngine is the engine calls a board planner makes.
type BoardEngine interface {
	GetBoardPlan(ctx context.Context, structure string) (*BoardPlanState, error)
	CheckBoardChange(ctx context.Context, structure string, steps []BoardStep, changedAt int64) error
}

// boardPlanner plans one board plan's changes from what its engine holds.
type boardPlanner struct {
	engine    BoardEngine
	structure string
	policy    BoardPolicy
	// openLines returns the sponsor lines for one change.
	openLines func() SponsorLines
	newID     func() string
	maxBytes  int
}

// newBoardPlanner returns a planner that gives each new board a random ID.
func newBoardPlanner(engine BoardEngine, structure string, policy BoardPolicy, openLines func() SponsorLines) boardPlanner {
	return boardPlanner{engine: engine, structure: structure, policy: policy, openLines: openLines,
		newID: uuid.NewString, maxBytes: maxBoardChangeBytes}
}

// PlanJoin plans adding a person at Unix second at, and checks the plan.
func (p boardPlanner) PlanJoin(ctx context.Context, userID string, at int64) (BoardChange, error) {
	id, err := nonNilRequestID("user_id", userID)
	if err != nil {
		return BoardChange{}, err
	}
	user := id.String()
	return p.plan(ctx, at, func(d *boardDraft) error {
		if len(d.boardsOf(user)) > 0 {
			return refusedAs(RefusalPersonAlreadyOnBoard, fmt.Errorf("person %s is already on a board", user))
		}
		line, err := d.lines.JoinerLine(ctx, user)
		if err != nil {
			return err
		}
		if !line.InTree {
			return refusedAs(RefusalPersonNotInSponsorTree, fmt.Errorf("person %s has no place in the sponsor tree", user))
		}
		d.change.Joined = &BoardJoined{UserID: user}
		if sponsor := line.SponsorID; sponsor != "" {
			d.change.Joined.SponsorID = &sponsor
		}
		if err := d.cycleFullBoards(ctx); err != nil {
			return err
		}
		return d.seatAndCycle(ctx, user)
	})
}

// PlanLeave plans taking a person off the boards, and checks the plan. The plan has no unseat step when a cycle finishes them first.
func (p boardPlanner) PlanLeave(ctx context.Context, userID string, at int64) (BoardChange, error) {
	id, err := nonNilRequestID("user_id", userID)
	if err != nil {
		return BoardChange{}, err
	}
	user := id.String()
	return p.plan(ctx, at, func(d *boardDraft) error {
		if len(d.boardsOf(user)) == 0 {
			return refusedAs(RefusalPersonNotOnBoard, fmt.Errorf("person %s is on no board", user))
		}
		if err := d.cycleFullBoards(ctx); err != nil {
			return err
		}
		return d.takeOff(ctx, user)
	})
}

// PlanCompress plans taking people off the boards in the order given, and checks the plan.
// It skips anyone on no board, and returns no steps when nothing has to change.
func (p boardPlanner) PlanCompress(ctx context.Context, userIDs []string, at int64) (BoardChange, error) {
	users := make([]string, 0, len(userIDs))
	for i, userID := range userIDs {
		id, err := nonNilRequestID(fmt.Sprintf("user_ids entry %d", i), userID)
		if err != nil {
			return BoardChange{}, err
		}
		users = append(users, id.String())
	}
	return p.plan(ctx, at, func(d *boardDraft) error {
		if err := d.cycleFullBoards(ctx); err != nil {
			return err
		}
		for _, user := range users {
			if err := d.takeOff(ctx, user); err != nil {
				return err
			}
		}
		return nil
	})
}

// PlanCycleOne plans cycling the oldest full board, and checks the plan.
func (p boardPlanner) PlanCycleOne(ctx context.Context, at int64) (BoardChange, error) {
	return p.plan(ctx, at, func(d *boardDraft) error {
		full := d.fullBoards()
		if len(full) == 0 {
			return refusedAs(RefusalNoFullBoard, errors.New("no board is full"))
		}
		return d.cycle(ctx, full[0], 0)
	})
}

// PlanDissolve plans taking a board away and seating its people again, and checks the plan.
func (p boardPlanner) PlanDissolve(ctx context.Context, boardID string, at int64) (BoardChange, error) {
	id, err := nonNilRequestID("board_id", boardID)
	if err != nil {
		return BoardChange{}, err
	}
	return p.plan(ctx, at, func(d *boardDraft) error {
		b := d.board(id.String())
		switch {
		case b == nil:
			return refusedAs(RefusalBoardNotFound, fmt.Errorf("board %s is not in the structure", id))
		case d.full(b):
			return refusedAs(RefusalBoardFull, fmt.Errorf("board %s is full", id))
		}
		if err := p.policy.CheckDissolve(len(d.boards)); err != nil {
			return err
		}
		return d.dissolve(ctx, b)
	})
}

// plan builds a change from the engine's boards, and has the engine check it.
func (p boardPlanner) plan(ctx context.Context, at int64, build func(d *boardDraft) error) (BoardChange, error) {
	change, err := p.draft(ctx, at, build)
	if err != nil || len(change.Steps) == 0 {
		return BoardChange{}, err
	}
	if err := p.engine.CheckBoardChange(ctx, p.structure, change.Steps, at); err != nil {
		return BoardChange{}, err
	}
	return change, nil
}

// draft builds a change, and closes the sponsor lines it read.
func (p boardPlanner) draft(ctx context.Context, at int64, build func(d *boardDraft) error) (BoardChange, error) {
	state, err := p.engine.GetBoardPlan(ctx, p.structure)
	if err != nil {
		return BoardChange{}, err
	}
	lines := p.openLines()
	defer lines.Close(ctx)
	d := &boardDraft{policy: p.policy, lines: lines, newID: p.newID, at: at, maxBytes: p.maxBytes}
	d.load(state)
	if err := build(d); err != nil {
		return BoardChange{}, err
	}
	return d.change, nil
}
