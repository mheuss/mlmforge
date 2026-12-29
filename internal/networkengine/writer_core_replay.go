package networkengine

import (
	"context"
	"fmt"
	"time"

	"github.com/mlmforge/mlmforge/internal/platform"
)

// replayPageSize is how many events one stream read asks for during replay.
const replayPageSize = 500

// replayReportInterval is how long a replay runs before it first reports its
// progress, and the least time between two reports.
const replayReportInterval = 10 * time.Second

// ReplayProgress is how far a running replay has got.
type ReplayProgress struct {
	Kind    string // the kind of structure, such as "streamline"
	ID      string // the structure's ID
	Reached int64  // the last version applied or skipped
	Target  int64  // the version the replay stops at
	Storing bool   // whether the replay writes stored rows, not the engine's structure
}

func (p ReplayProgress) String() string {
	doing := "replaying"
	if p.Storing {
		doing = "storing the rows of"
	}
	return fmt.Sprintf("%s %s %s: reached version %d, target version %d", doing, p.Kind, p.ID, p.Reached, p.Target)
}

// replayResult is how far a replay got.
type replayResult struct {
	reached int64  // the last version applied or skipped
	root    string // the root the replay left in the engine, empty when none
}

// replayKind is what one kind of structure supplies to a replay.
type replayKind interface {
	facts() *kindFacts
	// rejected returns the event that rejection ev names. It refuses a payload
	// that names another structure.
	rejected(r *replayer, ev platform.Event) (rejectedEvent, error)
	// apply checks ev against the stream and applies it.
	apply(ctx context.Context, r *replayer, ev platform.Event) error
}

// replayEvents applies events from through to of the structure's stream through
// kind, and returns the last version it applied or skipped. It skips an event
// when the next event in that range is a rejection naming it. Between events it
// calls report while it runs past replayReportInterval, unless report is nil.
func replayEvents(ctx context.Context, events platform.StreamReader, kind replayKind, id string, from, to int64,
	report func(ReplayProgress)) (int64, error) {
	noun := kind.facts().noun
	stream := noun.stream(id)
	r := &replayer{kind: kind, id: id, to: to, reached: from - 1}
	reported := time.Now()
	next := from
	for next <= to {
		page, err := events.ReadStream(ctx, stream, next, min(int64(replayPageSize), to-next+1))
		if err != nil {
			return r.reached, r.failRead(fmt.Errorf("read stream %s from version %d: %w", stream, next, err))
		}
		if len(page) == 0 {
			break
		}
		for _, ev := range page {
			if ev.Version > to {
				return r.reached, r.invariant(fmt.Sprintf("events through version %d", to),
					fmt.Sprintf("event at version %d", ev.Version))
			}
			if ev.Version != next {
				return r.reached, r.invariant(fmt.Sprintf("version %d", next), fmt.Sprintf("version %d", ev.Version))
			}
			if err := r.accept(ctx, ev); err != nil {
				return r.reached, err
			}
			next++
			if report != nil && time.Since(reported) >= replayReportInterval {
				report(ReplayProgress{Kind: noun.String(), ID: id, Reached: r.reached, Target: to})
				reported = time.Now()
			}
		}
	}
	if next != to+1 {
		return r.reached, r.invariant(fmt.Sprintf("events through version %d", to),
			fmt.Sprintf("events through version %d", next-1))
	}
	if err := r.flush(ctx); err != nil {
		return r.reached, err
	}
	return r.reached, nil
}

// replayer holds one event back until the next shows whether it was rejected.
type replayer struct {
	kind    replayKind
	id      string
	to      int64
	pending *platform.Event
	reached int64
}

// accept takes the next event in version order.
func (r *replayer) accept(ctx context.Context, ev platform.Event) error {
	facts := r.kind.facts()
	if ev.Type == facts.rejection {
		if err := r.checkRejection(ev); err != nil {
			return err
		}
		r.pending = nil
		r.reached = ev.Version
		return nil
	}
	// Checking the payload here would refuse a stream whose bad event a later
	// rejection skips.
	if !facts.known[ev.Type] {
		return r.unknownType(ev)
	}
	if err := r.flush(ctx); err != nil {
		return err
	}
	held := ev
	r.pending = &held
	return nil
}

// flush applies the held event.
func (r *replayer) flush(ctx context.Context) error {
	if r.pending == nil {
		return nil
	}
	ev := *r.pending
	r.pending = nil
	if err := r.kind.apply(ctx, r, ev); err != nil {
		return err
	}
	r.reached = ev.Version
	return nil
}

// checkRejection refuses a rejection that does not name the held event, or that
// names a type that cannot be rejected.
func (r *replayer) checkRejection(ev platform.Event) error {
	p, err := r.kind.rejected(r, ev)
	if err != nil {
		return err
	}
	if r.pending == nil {
		return r.invariantAt(ev, "a held event for the rejection to name",
			fmt.Sprintf("rejection at version %d names version %d; no event is held", ev.Version, p.version))
	}
	prev := *r.pending
	if p.version != prev.Version || !sameUUID(p.id, prev.ID) || p.eventType != prev.Type {
		return r.invariantAt(ev,
			fmt.Sprintf("event %s (%s) at version %d", prev.ID, prev.Type, prev.Version),
			fmt.Sprintf("event %s (%s) at version %d", p.id, p.eventType, p.version))
	}
	if facts := r.kind.facts(); !facts.rejectable[prev.Type] {
		return r.invariantAt(ev, fmt.Sprintf("a rejection of a %s event type that can be rejected", facts.noun),
			fmt.Sprintf("a rejection of type %q", prev.Type))
	}
	return nil
}

// checkID refuses a payload that names a structure other than the one replayed.
func (r *replayer) checkID(ev platform.Event, payloadID string) error {
	if !sameUUID(payloadID, r.id) {
		field := r.kind.facts().idField
		return r.invariantAt(ev, field+" "+r.id, field+" "+payloadID)
	}
	return nil
}

func (r *replayer) unknownType(ev platform.Event) error {
	return r.invariantAt(ev, fmt.Sprintf("a %s event type", r.kind.facts().noun), fmt.Sprintf("type %q", ev.Type))
}

func (r *replayer) failRead(err error) error {
	return &TreeReplayError{TreeID: r.id, Stage: TreeReplayStageReplay,
		ReachedVersion: r.reached, ProjectedVersion: r.to, Err: err, noun: r.kind.facts().noun}
}

func (r *replayer) failEvent(ev platform.Event, err error) error {
	return &TreeReplayError{TreeID: r.id, Stage: TreeReplayStageReplay, ReachedVersion: r.reached,
		ProjectedVersion: r.to, FailedVersion: ev.Version, FailedEventID: ev.ID, FailedType: ev.Type, Err: err,
		noun: r.kind.facts().noun}
}

func (r *replayer) invariant(expected, observed string) error {
	return &TreeReplayError{TreeID: r.id, Stage: TreeReplayStageReplay, ReachedVersion: r.reached,
		ProjectedVersion: r.to, Expected: expected, Observed: observed, noun: r.kind.facts().noun}
}

func (r *replayer) invariantAt(ev platform.Event, expected, observed string) error {
	return &TreeReplayError{TreeID: r.id, Stage: TreeReplayStageReplay, ReachedVersion: r.reached,
		ProjectedVersion: r.to, FailedVersion: ev.Version, FailedEventID: ev.ID, FailedType: ev.Type,
		Expected: expected, Observed: observed, noun: r.kind.facts().noun}
}
