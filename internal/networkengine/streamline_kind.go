package networkengine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/mlmforge/mlmforge/internal/platform"
)

// streamlineFacts are the fixed facts about a streamline.
var streamlineFacts = kindFacts{
	noun:      streamlineNoun,
	idField:   "structure_id",
	rejection: EventTypeStreamlineEventRejected,
	known: map[string]bool{
		EventTypeStreamlineCreated:       true,
		EventTypeStreamlineChanged:       true,
		EventTypeStreamlineEventRejected: true,
	},
	// Rejecting created would leave a streamline with no settings.
	rejectable:     map[string]bool{EventTypeStreamlineChanged: true},
	refusalToStore: streamlineRefusalToStore,
	refusalStream:  StreamlineRefusalStreamName,
	rebuildCommand: "mlmforge streamline rebuild-tables --streamline-id",
}

// streamlineRefusalToStore returns the refusal err carries when it is one that is stored.
func streamlineRefusalToStore(err error) (storedRefusal, bool) {
	var refused *RefusedError
	if !errors.As(err, &refused) || refused.Code != RefusalSponsorNotInStreamline {
		return storedRefusal{}, false
	}
	return storedRefusal{code: string(refused.Code), message: refused.Error()}, true
}

// streamlineKind holds what is specific to a streamline.
type streamlineKind struct {
	events platform.EventStore
	store  StreamlineStore
	engine StreamlineEngine
}

var _ structureKind[StreamlineSettings, *StreamlineRows] = streamlineKind{}

func (k streamlineKind) facts() *kindFacts { return &streamlineFacts }

func (k streamlineKind) storedRows(ctx context.Context, id string) (int64, bool, *StreamlineRows, error) {
	version, rows, err := k.store.ProjectedRows(ctx, id)
	return version, rows != nil, rows, err
}

// checkRows refuses rows with settings other than the given ones, and members
// who are not exactly the people seated in a stream.
func (k streamlineKind) checkRows(id string, settings StreamlineSettings, rows *StreamlineRows) error {
	if rows == nil {
		return nil
	}
	if rows.Settings != settings {
		return fmt.Errorf("the streamlines row of %s holds settings %+v; the settings expected for it are %+v", id, rows.Settings, settings)
	}
	members := map[string]bool{}
	for _, m := range rows.Members {
		members[m.UserID] = true
	}
	seated := map[string]bool{}
	for _, s := range rows.Streams {
		for _, p := range s.People {
			if seated[p.UserID] = true; !members[p.UserID] {
				return fmt.Errorf("streamline %s has an active seat for %s in stream %d, and no active member row for them", id, p.UserID, s.ID)
			}
		}
	}
	for _, m := range rows.Members {
		if !seated[m.UserID] {
			return fmt.Errorf("streamline %s has an active member row for %s, and no active seat for them", id, m.UserID)
		}
	}
	return nil
}

func (k streamlineKind) size(rows *StreamlineRows) int {
	if rows == nil {
		return 0
	}
	return len(rows.Members)
}

func (k streamlineKind) countRows(ctx context.Context, id string) (int, error) {
	return k.store.CountMembers(ctx, id)
}

func (k streamlineKind) snapshotType(StreamlineSettings) string { return streamlineSnapshotType }

func (k streamlineKind) create(ctx context.Context, id string, _ StreamlineSettings) error {
	return k.engine.CreateEmptyStreamline(ctx, id)
}

func (k streamlineKind) replay(ctx context.Context, id string, _ StreamlineSettings, from, to int64, report func(ReplayProgress)) (replayResult, error) {
	reached, err := replayEvents(ctx, k.events, streamlineReplay{engine: k.engine}, id, from, to, report)
	return replayResult{reached: reached}, err
}

func (k streamlineKind) compareRestored(ctx context.Context, id string, rows *StreamlineRows) (string, error) {
	held, err := k.engine.GetStreamline(ctx, id)
	if err != nil {
		return "", fmt.Errorf("read streamline %s from the engine: %w", id, err)
	}
	return streamlineDifference(held, rows.state()), nil
}

func (k streamlineKind) compareReplayed(ctx context.Context, id string, _ replayResult, rows *StreamlineRows) (string, error) {
	return k.compareRestored(ctx, id, rows)
}

// state returns the structure the rows describe. A nil r is a streamline with
// no stored row.
func (r *StreamlineRows) state() *StreamlineState {
	if r == nil {
		return &StreamlineState{NextStreamID: 1}
	}
	state := &StreamlineState{NextStreamID: r.NextStreamID, Streams: r.Streams}
	for _, m := range r.Members {
		if m.SponsorID != nil {
			state.Sponsors = append(state.Sponsors, StreamlineSponsor{UserID: m.UserID, SponsorID: *m.SponsorID})
		}
	}
	return state
}

// streamlineDifference states the first difference between the engine's
// structure and the store's, or returns "".
func streamlineDifference(engine, store *StreamlineState) string {
	if engine.NextStreamID != store.NextStreamID {
		return fmt.Sprintf("the engine's next stream ID is %d; the store's is %d", engine.NextStreamID, store.NextStreamID)
	}
	if len(engine.Streams) != len(store.Streams) {
		return fmt.Sprintf("the engine holds %d streams; the store holds %d", len(engine.Streams), len(store.Streams))
	}
	for i, held := range engine.Streams {
		if diff := streamDifference(held, store.Streams[i]); diff != "" {
			return diff
		}
	}
	if len(engine.Sponsors) != len(store.Sponsors) {
		return fmt.Sprintf("the engine holds sponsors for %d people; the store holds them for %d", len(engine.Sponsors), len(store.Sponsors))
	}
	for i, held := range engine.Sponsors {
		if stored := store.Sponsors[i]; held != stored {
			return fmt.Sprintf("the engine holds sponsor %s for %s; the store holds sponsor %s for %s",
				held.SponsorID, held.UserID, stored.SponsorID, stored.UserID)
		}
	}
	return ""
}

// streamDifference states the first difference between the engine's stream and
// the store's, or returns "".
func streamDifference(engine, store StreamState) string {
	describe := func(s StreamState) string {
		owner := "no owner"
		if s.OwnerID != nil {
			owner = "owner " + *s.OwnerID
		}
		return fmt.Sprintf("stream %d with %s, frozen %t, created at %d and %d people", s.ID, owner, s.Frozen, s.CreatedAt, len(s.People))
	}
	if held, stored := describe(engine), describe(store); held != stored {
		return "the engine holds " + held + "; the store holds " + stored
	}
	for i, held := range engine.People {
		if stored := store.People[i]; held != stored {
			return fmt.Sprintf("the engine seats %s, enrolled at %d, at place %d of stream %d; the store seats %s, enrolled at %d",
				held.UserID, held.EnrolledAt, i, engine.ID, stored.UserID, stored.EnrolledAt)
		}
	}
	return ""
}

func (k streamlineKind) rejected(rejection platform.Event) (rejectedEvent, error) {
	p, err := readStreamlineRejection(rejection)
	return p.rejected(), err
}

func (k streamlineKind) redeliver(ctx context.Context, settings StreamlineSettings, event platform.Event) error {
	return k.project(ctx, settings, event)
}

func (k streamlineKind) project(ctx context.Context, _ StreamlineSettings, event platform.Event) error {
	switch event.Type {
	case EventTypeStreamlineCreated:
		return k.projectCreated(ctx, event)
	case EventTypeStreamlineChanged:
		return k.projectChanged(ctx, event)
	case EventTypeStreamlineEventRejected:
		return k.projectRejection(ctx, event)
	}
	return fmt.Errorf("event %s at version %d in stream %s has type %q, which a streamline does not project; nothing was projected",
		event.ID, event.Version, event.Stream, event.Type)
}

func (k streamlineKind) projectCreated(ctx context.Context, event platform.Event) error {
	created, err := readStreamlineCreated(event)
	if err != nil {
		return unprojectable(err)
	}
	return k.store.ProjectCreated(ctx, created.StructureID, created.settings(), created.CreatedAt)
}

func (k streamlineKind) projectChanged(ctx context.Context, event platform.Event) error {
	changed, err := readStreamlineChanged(event)
	if err != nil {
		return unprojectable(err)
	}
	if err := k.engine.ApplyStreamChange(ctx, changed.StructureID, changed.Steps, event.ID); err != nil {
		return fmt.Errorf("apply event %s to streamline %s in the engine: %w", event.ID, changed.StructureID, err)
	}
	// The engine already holds the change. The deadline grows with the rows, so
	// a large change can finish.
	rows := changedRows(changed.Steps)
	limit := defaultRemovalFloor + time.Duration(rows)*defaultRemovalPerRow
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
	defer cancel()
	err = k.store.ProjectChange(writeCtx, changed.StructureID, changed.Steps, event.Version)
	if err != nil && writeCtx.Err() != nil {
		return fmt.Errorf("the projection's %s deadline, for about %d rows, ended: %w: %w", limit, rows, writeCtx.Err(), err)
	}
	return err
}

// changedRows estimates how many rows steps change.
func changedRows(steps []StreamStep) int {
	rows := 0
	for _, s := range steps {
		rows += 1 + len(s.UserIDs) + len(s.StreamIDs) + 2*int(s.Count)
	}
	return rows
}

func (k streamlineKind) projectRejection(ctx context.Context, event platform.Event) error {
	named, err := readStreamlineRejection(event)
	if err != nil {
		return err
	}
	if !streamlineFacts.rejectable[named.RejectedType] {
		return fmt.Errorf("rejection %s at version %d in stream %s names event %s of type %q, which cannot be rejected; nothing was projected",
			event.ID, event.Version, event.Stream, named.RejectedEventID, named.RejectedType)
	}
	return k.store.ProjectRejection(ctx, named.StructureID, event.Version)
}

// cannotApply reports whether retryErr is the engine refusing last, or last carrying
// something that cannot be projected.
func (k streamlineKind) cannotApply(_ context.Context, _ string, _ StreamlineSettings, last platform.Event, retryErr error) (bool, error) {
	var failed *CatchUpFailedError
	if !errors.As(retryErr, &failed) || !sameUUID(failed.EventID, last.ID) {
		return false, nil
	}
	return errors.Is(failed.Err, ErrUnprojectableEvent) || isEngineCode(failed.Err, engineCodeChangeStepRefused) ||
		isEngineCode(failed.Err, engineCodeChangeFinalStateRefused), nil
}

// streamlineReplay applies one streamline's events to engine.
type streamlineReplay struct{ engine StreamlineEngine }

var _ replayKind = streamlineReplay{}

func (s streamlineReplay) facts() *kindFacts { return &streamlineFacts }

func (s streamlineReplay) rejected(r *replayer, ev platform.Event) (rejectedEvent, error) {
	p, err := readStreamlineRejection(ev)
	if err != nil {
		return rejectedEvent{}, r.failEvent(ev, err)
	}
	return p.rejected(), nil
}

func (s streamlineReplay) apply(ctx context.Context, r *replayer, ev platform.Event) error {
	if ev.Type == EventTypeStreamlineCreated {
		// A created event applies nothing to the engine, so it is only decoded.
		if _, err := readStreamlineCreated(ev); err != nil {
			return r.failEvent(ev, err)
		}
		return nil
	}
	changed, err := readStreamlineChanged(ev)
	if err != nil {
		return r.failEvent(ev, err)
	}
	if err := s.engine.ApplyStreamChange(ctx, r.id, changed.Steps, ev.ID); err != nil {
		return r.failEvent(ev, err)
	}
	return nil
}
