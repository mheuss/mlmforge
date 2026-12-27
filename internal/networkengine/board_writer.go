package networkengine

import (
	"context"
	"errors"
	"fmt"
	"slices"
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
	// A panic rather than an error: a nil snapshot store is a wiring mistake, not a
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
	settings, found, err := readBoardPlanSettings(ctx, w.events, id.String())
	if err == nil && !found {
		err = refusedAs(RefusalBoardPlanNotFound, fmt.Errorf("board plan %s: stream %s has no events", id, BoardStreamName(id.String())))
	}
	return id, settings, err
}

// readBoardPlanSettings reads the settings that version 1 of a board plan's
// stream records. found is false for an empty stream.
func readBoardPlanSettings(ctx context.Context, events platform.EventStore, id string) (settings boardPlanSettings, found bool, err error) {
	stream := BoardStreamName(id)
	first, err := events.ReadStream(ctx, stream, 1, 1)
	if err != nil {
		return boardPlanSettings{}, false, fmt.Errorf("read version 1 of stream %s: %w", stream, err)
	}
	if len(first) == 0 {
		return boardPlanSettings{}, false, nil
	}
	if first[0].Type != EventTypeBoardCreated {
		return boardPlanSettings{}, false, fmt.Errorf("stream %s holds %q at version 1, not %s", stream, first[0].Type, EventTypeBoardCreated)
	}
	created, err := readBoardPlanCreated(first[0])
	if err != nil {
		return boardPlanSettings{}, false, err
	}
	return created.settings(), true, nil
}

// SavedCycles returns the cycles a board plan saved at or after from and before
// to, in the order they happened. It refuses a to later than the current whole
// second, and a board plan whose stored rows are not level with its events.
func (w *BoardWriter) SavedCycles(ctx context.Context, structureID string, from, to time.Time) (cycles []SavedBoardCycle, err error) {
	if !from.Before(to) {
		return nil, refusedAs(RefusalInvalidRequest, fmt.Errorf("read the cycles of board plan %s: the start %s is not before the end %s",
			structureID, from.Format(time.RFC3339Nano), to.Format(time.RFC3339Nano)))
	}
	parsed, _, err := w.existing(ctx, structureID)
	if err != nil {
		return nil, err
	}
	id := parsed.String()
	// Without the lock, a change that is being saved could be missed.
	unlock, err := w.lock(ctx, parsed)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, unlock()) }()
	// Keep this to the whole second. A finer clock could accept an end that a later change falls before.
	if now := w.wholeSecond(); to.After(now) {
		return nil, refusedAs(RefusalPeriodNotEnded, fmt.Errorf("read the cycles of board plan %s: the end %s is later than the writer's clock, which reads %s to the second; no cycles were read",
			id, to.Format(time.RFC3339Nano), now.Format(time.RFC3339)))
	}
	stream := BoardStreamName(id)
	last, err := w.events.ReadLastEvent(ctx, stream)
	if err != nil {
		return nil, fmt.Errorf("read the last event of stream %s: %w", stream, err)
	}
	projected, found, err := w.store.ProjectedVersion(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("read the projected version of board plan %s: %w", id, err)
	}
	if !found {
		return nil, fmt.Errorf("board plan %s has no board_plans row, and stream %s ends at version %d; no cycles were read",
			id, stream, last.Version)
	}
	if projected != last.Version {
		return nil, fmt.Errorf("board plan %s has projected version %d, and stream %s ends at version %d; no cycles were read",
			id, projected, stream, last.Version)
	}
	if cycles, err = w.store.SavedCycles(ctx, id, from, to); err != nil {
		return nil, fmt.Errorf("read the cycles of board plan %s: %w", id, err)
	}
	return cycles, nil
}

// wholeSecond returns the writer's current time without its fraction of a second.
func (w *BoardWriter) wholeSecond() time.Time { return w.now().UTC().Truncate(time.Second) }

// BoardJoinRequest asks for a person in the sponsor tree to join.
type BoardJoinRequest struct {
	StructureID string
	UserID      string
	Actor       Actor
	Reason      string
}

// BoardLeaveRequest asks for a person to leave the board plan.
type BoardLeaveRequest struct {
	StructureID string
	UserID      string
	Actor       Actor
	Reason      string // required
}

// BoardCompressRequest asks for people to be taken off their boards, in order.
type BoardCompressRequest struct {
	StructureID string
	UserIDs     []string // at least one
	Actor       Actor
	Reason      string // required
}

// BoardDissolveRequest asks for a board to be taken away and its people seated again.
type BoardDissolveRequest struct {
	StructureID string
	BoardID     string
	Actor       Actor
	Reason      string // required
}

// BoardCycleOneRequest asks for the oldest full board to cycle.
type BoardCycleOneRequest struct {
	StructureID string
	Actor       Actor
	Reason      string // required
}

// BoardWriteResult describes one change to a board plan.
type BoardWriteResult struct {
	WriteResult
	Cycles         []BoardCycle // the cycles the saved event records, in order
	LeaverFinished bool         // the person who asked to leave finished in a cycle first
}

// Join appends a board.changed event that seats a person, and projects it.
func (w *BoardWriter) Join(ctx context.Context, r BoardJoinRequest) (BoardWriteResult, error) {
	user, err := nonNilRequestID("user_id", r.UserID)
	if err != nil {
		return BoardWriteResult{}, err
	}
	return w.change(ctx, plannedBoardRequest{
		structureID: r.StructureID, actor: r.Actor, reason: r.Reason,
		operation: BoardOperationJoin, request: BoardChangeRequest{UserID: user.String()},
		plan: func(ctx context.Context, p boardPlanner, at int64) (BoardChange, error) {
			return p.PlanJoin(ctx, user.String(), at)
		},
	})
}

// Leave appends a board.changed event that takes a person off the boards, and projects it.
func (w *BoardWriter) Leave(ctx context.Context, r BoardLeaveRequest) (BoardWriteResult, error) {
	user, err := nonNilRequestID("user_id", r.UserID)
	if err != nil {
		return BoardWriteResult{}, err
	}
	result, err := w.change(ctx, plannedBoardRequest{
		structureID: r.StructureID, actor: r.Actor, reason: r.Reason,
		operation: BoardOperationLeave, request: BoardChangeRequest{UserID: user.String()},
		plan: func(ctx context.Context, p boardPlanner, at int64) (BoardChange, error) {
			return p.PlanLeave(ctx, user.String(), at)
		},
	})
	result.LeaverFinished = slices.ContainsFunc(result.Cycles, func(c BoardCycle) bool {
		return c.UserID == user.String() && c.Outcome == CycledMemberFinished
	})
	return result, err
}

// Compress appends a board.changed event that takes people off the boards, and
// projects it. It appends nothing when nothing has to change.
func (w *BoardWriter) Compress(ctx context.Context, r BoardCompressRequest) (BoardWriteResult, error) {
	if len(r.UserIDs) == 0 {
		return BoardWriteResult{}, refusedAs(RefusalInvalidRequest, errors.New("user_ids is empty; nothing was appended"))
	}
	users := make([]string, 0, len(r.UserIDs))
	for i, userID := range r.UserIDs {
		user, err := nonNilRequestID(fmt.Sprintf("user_ids entry %d", i), userID)
		if err != nil {
			return BoardWriteResult{}, err
		}
		users = append(users, user.String())
	}
	return w.change(ctx, plannedBoardRequest{
		structureID: r.StructureID, actor: r.Actor, reason: r.Reason,
		operation: BoardOperationCompress, request: BoardChangeRequest{UserIDs: users},
		plan: func(ctx context.Context, p boardPlanner, at int64) (BoardChange, error) {
			return p.PlanCompress(ctx, users, at)
		},
	})
}

// Dissolve appends a board.changed event that takes a board away, and projects it.
func (w *BoardWriter) Dissolve(ctx context.Context, r BoardDissolveRequest) (BoardWriteResult, error) {
	board, err := nonNilRequestID("board_id", r.BoardID)
	if err != nil {
		return BoardWriteResult{}, err
	}
	return w.change(ctx, plannedBoardRequest{
		structureID: r.StructureID, actor: r.Actor, reason: r.Reason,
		operation: BoardOperationDissolve, request: BoardChangeRequest{BoardID: board.String()},
		plan: func(ctx context.Context, p boardPlanner, at int64) (BoardChange, error) {
			return p.PlanDissolve(ctx, board.String(), at)
		},
	})
}

// CycleOne appends a board.changed event that cycles the oldest full board, and projects it.
func (w *BoardWriter) CycleOne(ctx context.Context, r BoardCycleOneRequest) (BoardWriteResult, error) {
	return w.change(ctx, plannedBoardRequest{
		structureID: r.StructureID, actor: r.Actor, reason: r.Reason, operation: BoardOperationCycleOne,
		plan: func(ctx context.Context, p boardPlanner, at int64) (BoardChange, error) {
			return p.PlanCycleOne(ctx, at)
		},
	})
}

// plannedBoardRequest is one request, ready to plan. The IDs in its request field are canonical.
type plannedBoardRequest struct {
	structureID string
	actor       Actor
	reason      string
	operation   string
	request     BoardChangeRequest
	plan        func(ctx context.Context, p boardPlanner, at int64) (BoardChange, error)
}

// change plans a request from the loaded boards, and appends and projects the steps.
func (w *BoardWriter) change(ctx context.Context, r plannedBoardRequest) (BoardWriteResult, error) {
	if r.operation != BoardOperationJoin {
		if _, err := requiredReason(r.operation+" in board plan "+r.structureID, r.reason); err != nil {
			return BoardWriteResult{}, err
		}
	}
	meta, err := newTreeEventMetadata(r.actor, r.reason)
	if err != nil {
		return BoardWriteResult{}, err
	}
	structureID, settings, err := w.existing(ctx, r.structureID)
	if err != nil {
		return BoardWriteResult{}, err
	}
	id := structureID.String()
	var lines SponsorLines
	var cycles []BoardCycle
	written, err := w.write(ctx, structureWrite[boardPlanSettings]{
		id:    structureID,
		shape: settings,
		plan: func(ctx context.Context, settings boardPlanSettings) (platform.NewEvent, writeCheck, error) {
			policy, err := resolveBoardPolicy(settings.Rules)
			if err != nil {
				return platform.NewEvent{}, nil, err
			}
			planner := newBoardPlanner(w.engine, id, policy, func() SponsorLines {
				lines = w.store.SponsorLines(id, settings.SponsorTreeID)
				return lines
			})
			planner.maxBytes = w.maxChangeBytes
			// Read under the lock, so a change that waited does not carry an older time.
			at := w.wholeSecond()
			change, err := r.plan(ctx, planner, at.Unix())
			if err != nil {
				return platform.NewEvent{}, nil, fmt.Errorf("%w; nothing was appended", err)
			}
			if len(change.Steps) == 0 {
				return platform.NewEvent{}, nil, errNothingToChange
			}
			if err := checkBoardChangeRecord(r.operation, change); err != nil {
				return platform.NewEvent{}, nil, fmt.Errorf("the planned change to board plan %s: %w; nothing was appended", id, err)
			}
			cycles = change.Cycles
			event, err := newTreeEvent(EventTypeBoardChanged, BoardPlanChangedPayload{
				Schema: boardSchema, StructureID: id, ChangedAt: at, Policy: policy.Name, Operation: r.operation,
				Steps: change.Steps, Cycles: nonNilList(change.Cycles), Joined: change.Joined, Request: r.request,
			}, meta)
			return event, nil, err
		},
		beforeAppend: w.refuseLargePayload,
	})
	result := BoardWriteResult{WriteResult: written}
	if written.EventID != "" {
		result.Cycles = cycles
	}
	if lines != nil {
		for _, m := range lines.MissingSponsors() {
			result.Warnings = append(result.Warnings, fmt.Sprintf(
				"person %s has sponsor %s, who has no row in sponsor tree %s; their sponsor line is empty",
				m.UserID, m.SponsorID, settings.SponsorTreeID))
		}
	}
	return result, err
}

// refuseLargePayload refuses an event the event store cannot hold.
func (w *BoardWriter) refuseLargePayload(event platform.NewEvent) error {
	if size := len(event.Payload); size > w.maxPayloadBytes {
		return refusedAs(RefusalChangeTooLarge, fmt.Errorf("the event takes %d bytes, over the limit of %d", size, w.maxPayloadBytes))
	}
	return nil
}

// BoardRejectRequest names the board plan event to reject and why.
type BoardRejectRequest struct {
	StructureID string
	EventID     string
	Actor       Actor
	Reason      string // required
}

// Reject appends a rejection of the stream's last event, or projects one
// already there, under the board plan's lock.
func (w *BoardWriter) Reject(ctx context.Context, r BoardRejectRequest) (RejectResult, error) {
	meta, err := newTreeEventMetadata(r.Actor, "")
	if err != nil {
		return RejectResult{}, err
	}
	eventID, err := requestID("event_id", r.EventID)
	if err != nil {
		return RejectResult{}, err
	}
	reason, err := requiredReason(fmt.Sprintf("reject event %s in board plan %s", eventID, r.StructureID), r.Reason)
	if err != nil {
		return RejectResult{}, err
	}
	id, settings, err := w.existing(ctx, r.StructureID)
	if err != nil {
		return RejectResult{}, err
	}
	return w.reject(ctx, structureReject[boardPlanSettings]{
		id: id, eventID: eventID, shape: settings,
		build: func(last platform.Event) (platform.NewEvent, error) {
			return newTreeEvent(EventTypeBoardEventRejected, BoardEventRejectedPayload{
				StructureID: id.String(), RejectedEventID: last.ID, RejectedVersion: last.Version, RejectedType: last.Type, Reason: reason,
			}, meta)
		},
	})
}
