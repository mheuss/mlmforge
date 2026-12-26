package networkengine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/config"
	"github.com/mlmforge/mlmforge/internal/platform"
)

// CreateBoardPlanRequest asks for a board plan with one empty board. It takes
// its settings from one structure of Plan.
type CreateBoardPlanRequest struct {
	StructureID     string
	SponsorTreeID   string // the unilevel tree that holds the plan's people
	Plan            *config.CompensationPlan
	PlanStructureID config.PlanStructureID
	Actor           Actor
	Reason          string
}

// BoardWriter appends board plan events and projects them, one board plan at a time.
type BoardWriter struct {
	*writerCore[boardPlanSettings, *BoardPlanRows]
	engine BoardPlanEngine
	store  BoardStore
	now    func() time.Time

	maxChangeBytes  int // the most JSON a change's steps and cycles can take
	maxPayloadBytes int // the most JSON a whole payload can take
}

// NewBoardWriter creates a writer over one event store, board store, snapshot
// store, engine and locker.
func NewBoardWriter(events platform.EventStore, store BoardStore, snapshots SnapshotStore, engine BoardPlanEngine,
	locker TreeLocker) *BoardWriter {
	// A panic rather than an error: a nil store is a wiring mistake, not a
	// runtime condition.
	if snapshots == nil {
		panic("NewBoardWriter was given a nil SnapshotStore")
	}
	return &BoardWriter{
		writerCore: &writerCore[boardPlanSettings, *BoardPlanRows]{
			events:    events,
			versions:  store,
			snapshots: snapshots,
			engine:    engine,
			locker:    locker,
			lockWait:  defaultTreeLockWait,
			kind:      boardKind{events: events, store: store, engine: engine},
		},
		engine:          engine,
		store:           store,
		now:             time.Now,
		maxChangeBytes:  maxBoardChangeBytes,
		maxPayloadBytes: platform.MaxJSONFieldBytes,
	}
}

// Create appends a board.created event and projects it.
func (w *BoardWriter) Create(ctx context.Context, r CreateBoardPlanRequest) (WriteResult, error) {
	meta, err := newTreeEventMetadata(r.Actor, r.Reason)
	if err != nil {
		return WriteResult{}, err
	}
	structureID, err := nonNilRequestID("structure_id", r.StructureID)
	if err != nil {
		return WriteResult{}, err
	}
	sponsorTreeID, err := nonNilRequestID("sponsor_tree_id", r.SponsorTreeID)
	if err != nil {
		return WriteResult{}, err
	}
	settings, err := newBoardPlanSettings(r.Plan, r.PlanStructureID)
	if err != nil {
		return WriteResult{}, refusedAs(RefusalInvalidRequest, err)
	}
	id := structureID.String()
	settings.SponsorTreeID, settings.FirstBoardID, settings.CreatedAt = sponsorTreeID.String(), uuid.NewString(), w.wholeSecond().Unix()
	return w.write(ctx, structureWrite[boardPlanSettings]{
		id:    structureID,
		shape: settings,
		underLock: func(ctx context.Context) (boardPlanSettings, error) {
			if err := refuseIDInUse(ctx, w.events, id, BoardStreamName(id), RefusalBoardPlanAlreadyExists); err != nil {
				return settings, err
			}
			if err := refuseIDInUse(ctx, w.events, id, TreeStreamName(id), RefusalStructureIDInUse); err != nil {
				return settings, err
			}
			if err := refuseIDInUse(ctx, w.events, id, StreamlineStreamName(id), RefusalStructureIDInUse); err != nil {
				return settings, err
			}
			return settings, refuseSponsorTree(ctx, w.events, settings.SponsorTreeID)
		},
		build: func(settings boardPlanSettings) (platform.NewEvent, writeCheck, error) {
			event, err := newTreeEvent(EventTypeBoardCreated, newBoardPlanCreated(id, settings), meta)
			// underLock has already refused an ID in use.
			return event, func(context.Context) error { return nil }, err
		},
	})
}

// newBoardPlanSettings reads a new board plan's settings from a plan, and
// refuses settings a board plan cannot have.
func newBoardPlanSettings(plan *config.CompensationPlan, id config.PlanStructureID) (boardPlanSettings, error) {
	if plan == nil {
		return boardPlanSettings{}, errors.New("the request has no plan")
	}
	p, err := plan.BoardPlanSettings(id)
	if err != nil {
		return boardPlanSettings{}, err
	}
	return checkedBoardPlanSettings(p)
}

// checkedBoardPlanSettings returns p as settings to record. It refuses a value
// over its limit, and lowers nothing.
func checkedBoardPlanSettings(p config.BoardPlanSettings) (boardPlanSettings, error) {
	rules := BoardSettings{ReEntryEnabled: p.ReEntryEnabled, ReEntryPosition: p.ReEntryPosition, MaxCascadeDepth: p.MaxCascadeDepth}
	settings := boardPlanSettings{Width: p.Width, Height: p.Height, Rules: rules, MaxSeatsPerPerson: p.MaxSeatsPerPerson}
	return settings, checkBoardPlanSettings(settings)
}

// refuseSponsorTree refuses a tree that has no events or is not unilevel.
func refuseSponsorTree(ctx context.Context, events platform.EventStore, tree string) error {
	stream := TreeStreamName(tree)
	first, err := events.ReadStream(ctx, stream, 1, 1)
	if err != nil {
		return fmt.Errorf("read version 1 of stream %s; nothing was appended: %w", stream, err)
	}
	if len(first) == 0 {
		return refusedAs(RefusalSponsorTreeNotFound, fmt.Errorf("sponsor tree %s: stream %s has no events; nothing was appended", tree, stream))
	}
	shape, err := readTreeShape(stream, first[0])
	if err != nil {
		return fmt.Errorf("%w; nothing was appended", err)
	}
	if shape.treeType != treeTypeUnilevel {
		return refusedAs(RefusalSponsorTreeWrongType,
			fmt.Errorf("sponsor tree %s has type %q, not %q; nothing was appended", tree, shape.treeType, treeTypeUnilevel))
	}
	return nil
}

// Load builds the board plan in the engine, and brings its store level with its
// stream when the store is one event behind.
func (w *BoardWriter) Load(ctx context.Context, structureID string) (LoadResult, error) {
	id, settings, err := w.existing(ctx, structureID)
	if err != nil {
		return LoadResult{}, err
	}
	result, err := w.load(ctx, structureLoad[boardPlanSettings]{id: id, shape: settings})
	result.TreeID = id.String()
	return result, err
}

// existing parses a requested board plan ID and reads the settings its stream
// records. It refuses a board plan that has no events.
func (w *BoardWriter) existing(ctx context.Context, structureID string) (uuid.UUID, boardPlanSettings, error) {
	id, err := nonNilRequestID("structure_id", structureID)
	if err != nil {
		return id, boardPlanSettings{}, err
	}
	stream := BoardStreamName(id.String())
	first, err := w.events.ReadStream(ctx, stream, 1, 1)
	if err != nil {
		return id, boardPlanSettings{}, fmt.Errorf("read version 1 of stream %s: %w", stream, err)
	}
	if len(first) == 0 {
		return id, boardPlanSettings{}, refusedAs(RefusalBoardPlanNotFound, fmt.Errorf("board plan %s: stream %s has no events", id, stream))
	}
	if first[0].Type != EventTypeBoardCreated {
		return id, boardPlanSettings{}, fmt.Errorf("stream %s holds %q at version 1, not %s", stream, first[0].Type, EventTypeBoardCreated)
	}
	created, err := readBoardPlanCreated(first[0])
	if err != nil {
		return id, boardPlanSettings{}, err
	}
	return id, created.settings(), nil
}

// wholeSecond returns the writer's current time without its fraction of a second.
func (w *BoardWriter) wholeSecond() time.Time { return w.now().UTC().Truncate(time.Second) }
