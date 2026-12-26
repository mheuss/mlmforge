package networkengine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/mlmforge/mlmforge/internal/platform"
)

// BoardPlanEngine is what builds, changes and reads a board plan made without settings.
type BoardPlanEngine interface {
	BoardEngine
	structureEngine
	CreateChangeSetBoardPlan(ctx context.Context, structure string, width, height uint8, firstBoardID string, createdAt int64) error
	ApplyBoardChange(ctx context.Context, structure string, steps []BoardStep, changedAt int64, eventID string) error
}

var _ BoardPlanEngine = (*EngineClient)(nil)

// boardFacts are the fixed facts about a board plan.
var boardFacts = kindFacts{
	noun:      boardNoun,
	idField:   "structure_id",
	rejection: EventTypeBoardEventRejected,
	known: map[string]bool{
		EventTypeBoardCreated:       true,
		EventTypeBoardChanged:       true,
		EventTypeBoardEventRejected: true,
	},
	// Rejecting created would leave a board plan with no settings.
	rejectable: map[string]bool{EventTypeBoardChanged: true},
}

// boardKind holds what is specific to a board plan.
type boardKind struct {
	events platform.EventStore
	store  BoardStore
	engine BoardPlanEngine
}

var _ structureKind[boardPlanSettings, *BoardPlanRows] = boardKind{}

func (k boardKind) facts() *kindFacts { return &boardFacts }

func (k boardKind) storedRows(ctx context.Context, id string) (int64, bool, *BoardPlanRows, error) {
	version, rows, err := k.store.ProjectedRows(ctx, id)
	return version, rows != nil, rows, err
}

// checkRows refuses rows with settings other than the given ones, a person on
// more boards than the settings allow, and members who are not exactly the
// people seated.
func (k boardKind) checkRows(id string, settings boardPlanSettings, rows *BoardPlanRows) error {
	if rows == nil {
		return nil
	}
	settings.FirstBoardID = "" // not compared
	if rows.Settings != settings {
		return fmt.Errorf("the board_plans row of %s holds settings %+v; the settings expected for it are %+v", id, rows.Settings, settings)
	}
	seats := map[string]int{}
	for _, b := range rows.Boards {
		for _, person := range b.UserIDs {
			seats[person]++
		}
	}
	for _, m := range rows.Members {
		switch held := seats[m.UserID]; {
		case held == 0:
			return fmt.Errorf("board plan %s has an active member row for %s, and no active seat for them", id, m.UserID)
		case held > int(settings.MaxSeatsPerPerson):
			return fmt.Errorf("board plan %s: %s has active seats on %d boards; the settings allow %d", id, m.UserID, held, settings.MaxSeatsPerPerson)
		}
		delete(seats, m.UserID)
	}
	for _, b := range rows.Boards {
		for _, person := range b.UserIDs {
			if seats[person] > 0 {
				return fmt.Errorf("board plan %s has an active seat for %s, and no active member row for them", id, person)
			}
		}
	}
	return nil
}

func (k boardKind) size(rows *BoardPlanRows) int {
	if rows == nil {
		return 0
	}
	return len(rows.Members)
}

func (k boardKind) countRows(ctx context.Context, id string) (int, error) {
	return k.store.CountMembers(ctx, id)
}

func (k boardKind) snapshotType(boardPlanSettings) string { return boardSnapshotType }

func (k boardKind) create(ctx context.Context, id string, s boardPlanSettings) error {
	return k.engine.CreateChangeSetBoardPlan(ctx, id, s.Width, s.Height, s.FirstBoardID, s.CreatedAt)
}

func (k boardKind) replay(ctx context.Context, id string, _ boardPlanSettings, from, to int64) (replayResult, error) {
	reached, err := replayEvents(ctx, k.events, boardReplay{engine: k.engine}, id, from, to)
	return replayResult{reached: reached}, err
}

func (k boardKind) compareRestored(ctx context.Context, id string, rows *BoardPlanRows) (string, error) {
	held, err := k.engine.GetBoardPlan(ctx, id)
	if err != nil {
		return "", fmt.Errorf("read board plan %s from the engine: %w", id, err)
	}
	if rows == nil {
		return newBoardPlanDifference(held), nil
	}
	return boardDifference(held, rows.state()), nil
}

func (k boardKind) compareReplayed(ctx context.Context, id string, _ replayResult, rows *BoardPlanRows) (string, error) {
	return k.compareRestored(ctx, id, rows)
}

// newBoardPlanDifference states how held differs from a plan with nothing
// stored, which has one empty board, or returns "".
func newBoardPlanDifference(held *BoardPlanState) string {
	people := 0
	for _, b := range held.Boards {
		people += len(b.UserIDs)
	}
	if held.NextBoardSeq != 1 || len(held.Boards) != 1 || people != 0 {
		return fmt.Sprintf("the engine holds %d boards with %d people and next board number %d; the store holds no board plan",
			len(held.Boards), people, held.NextBoardSeq)
	}
	return ""
}

// boardDifference states the first difference between the engine's boards and
// the store's, or returns "".
func boardDifference(engine, store *BoardPlanState) string {
	plan := func(s *BoardPlanState) string {
		return fmt.Sprintf("a %dx%d board plan with next board number %d and %d boards", s.Width, s.Height, s.NextBoardSeq, len(s.Boards))
	}
	if held, stored := plan(engine), plan(store); held != stored {
		return "the engine holds " + held + "; the store holds " + stored
	}
	board := func(b BoardState) string {
		return fmt.Sprintf("board %s, number %d, parent %s, created at %d, last active at %d, with %d people",
			b.BoardID, b.Seq, printed(b.ParentBoardID), b.CreatedAt, b.LastActivityAt, len(b.UserIDs))
	}
	for i, b := range engine.Boards {
		other := store.Boards[i]
		if held, stored := board(b), board(other); held != stored {
			return "the engine holds " + held + "; the store holds " + stored
		}
		for place, person := range b.UserIDs {
			if person != other.UserIDs[place] {
				return fmt.Sprintf("the engine seats %s at place %d of board %s; the store seats %s", person, place, b.BoardID, other.UserIDs[place])
			}
		}
	}
	return ""
}

func (k boardKind) rejected(rejection platform.Event) (rejectedEvent, error) {
	p, err := readBoardRejection(rejection)
	return p.rejected(), err
}

func (k boardKind) redeliver(ctx context.Context, settings boardPlanSettings, event platform.Event) error {
	return k.project(ctx, settings, event)
}

func (k boardKind) project(ctx context.Context, _ boardPlanSettings, event platform.Event) error {
	switch event.Type {
	case EventTypeBoardCreated:
		created, err := readBoardPlanCreated(event)
		if err != nil {
			return unprojectable(err)
		}
		return k.store.ProjectCreated(ctx, created.StructureID, created.settings())
	case EventTypeBoardChanged:
		return k.projectChanged(ctx, event)
	case EventTypeBoardEventRejected:
		return k.projectRejection(ctx, event)
	}
	return fmt.Errorf("event %s at version %d in stream %s has type %q, which a board plan does not project; nothing was projected",
		event.ID, event.Version, event.Stream, event.Type)
}

func (k boardKind) projectChanged(ctx context.Context, event platform.Event) error {
	changed, err := readBoardPlanChanged(event)
	if err != nil {
		return unprojectable(err)
	}
	if err := k.engine.ApplyBoardChange(ctx, changed.StructureID, changed.Steps, changed.ChangedAt.Unix(), event.ID); err != nil {
		return fmt.Errorf("apply event %s to board plan %s in the engine: %w", event.ID, changed.StructureID, err)
	}
	// The engine already holds the change. The deadline grows with the rows, so
	// a large change can finish.
	rows := changedBoardRows(changed.Steps)
	limit := defaultRemovalFloor + time.Duration(rows)*defaultRemovalPerRow
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
	defer cancel()
	err = k.store.ProjectChange(writeCtx, changed.StructureID, storedBoardChange{version: event.Version, eventID: event.ID,
		at: changed.ChangedAt, operation: changed.Operation, change: changed.change()})
	if err != nil && writeCtx.Err() != nil {
		return fmt.Errorf("the projection's %s deadline, for about %d rows, ended: %w: %w", limit, rows, writeCtx.Err(), err)
	}
	return err
}

// changedBoardRows estimates how many rows steps change.
func changedBoardRows(steps []BoardStep) int {
	rows := 0
	for _, s := range steps {
		rows += 3 + len(s.UserIDs)
		for _, b := range s.NewBoards {
			rows += 2 + 2*len(b.UserIDs)
		}
	}
	return rows
}

func (k boardKind) projectRejection(ctx context.Context, event platform.Event) error {
	named, err := readBoardRejection(event)
	if err != nil {
		return err
	}
	if !boardFacts.rejectable[named.RejectedType] {
		return fmt.Errorf("rejection %s at version %d in stream %s names event %s of type %q, which cannot be rejected; nothing was projected",
			event.ID, event.Version, event.Stream, named.RejectedEventID, named.RejectedType)
	}
	return k.store.ProjectRejection(ctx, named.StructureID, event.Version)
}

// cannotApply reports whether retryErr is the engine refusing last, or last
// carrying something that cannot be projected.
func (k boardKind) cannotApply(_ context.Context, _ string, _ boardPlanSettings, last platform.Event, retryErr error) (bool, error) {
	var failed *CatchUpFailedError
	if !errors.As(retryErr, &failed) || !sameUUID(failed.EventID, last.ID) {
		return false, nil
	}
	return errors.Is(failed.Err, ErrUnprojectableEvent) || isEngineCode(failed.Err, engineCodeChangeStepRefused), nil
}

// boardReplay applies one board plan's events to engine.
type boardReplay struct{ engine BoardPlanEngine }

var _ replayKind = boardReplay{}

func (b boardReplay) facts() *kindFacts { return &boardFacts }

func (b boardReplay) rejected(r *replayer, ev platform.Event) (rejectedEvent, error) {
	p, err := readBoardRejection(ev)
	if err != nil {
		return rejectedEvent{}, r.failEvent(ev, err)
	}
	return p.rejected(), nil
}

func (b boardReplay) apply(ctx context.Context, r *replayer, ev platform.Event) error {
	if ev.Type == EventTypeBoardCreated {
		// A created event applies nothing to the engine, so it is only decoded.
		if _, err := readBoardPlanCreated(ev); err != nil {
			return r.failEvent(ev, err)
		}
		return nil
	}
	changed, err := readBoardPlanChanged(ev)
	if err != nil {
		return r.failEvent(ev, err)
	}
	if err := b.engine.ApplyBoardChange(ctx, r.id, changed.Steps, changed.ChangedAt.Unix(), ev.ID); err != nil {
		return r.failEvent(ev, err)
	}
	return nil
}
