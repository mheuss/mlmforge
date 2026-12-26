package networkengine

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/mlmforge/mlmforge/internal/platform"
)

// replayStream applies events from through to of tree's stream to engine. It
// skips an event when the next event in that range is a rejection naming it.
func replayStream(ctx context.Context, events platform.EventStore, engine TreeMutator,
	tree string, shape treeShape, from, to int64, report func(ReplayProgress)) (replayResult, error) {
	kind := &treeReplay{engine: engine, shape: shape}
	reached, err := replayEvents(ctx, events, kind, tree, from, to, report)
	return replayResult{reached: reached, root: kind.root}, err
}

// treeReplay applies one tree's events to engine.
type treeReplay struct {
	engine TreeMutator
	shape  treeShape
	root   string // the user the last applied root_added names
}

func (t *treeReplay) facts() *kindFacts { return &treeFacts }

// rejected returns the event that rejection ev names.
func (t *treeReplay) rejected(r *replayer, ev platform.Event) (rejectedEvent, error) {
	var p EventRejectedPayload
	if err := json.Unmarshal(ev.Payload, &p); err != nil {
		return rejectedEvent{}, r.failEvent(ev, fmt.Errorf("unmarshal event_rejected payload: %w", err))
	}
	return rejectedEvent{id: p.RejectedEventID, version: p.RejectedVersion, eventType: p.RejectedType}, r.checkID(ev, p.TreeID)
}

// apply checks ev against the stream and makes its engine call.
func (t *treeReplay) apply(ctx context.Context, r *replayer, ev platform.Event) error {
	call, root, err := t.call(r, ev)
	if err != nil {
		return err
	}
	if _, err := call.apply(ctx, t.engine); err != nil {
		return r.failEvent(ev, fmt.Errorf("engine %s for %s: %w", call.op, call.userID, err))
	}
	if ev.Type == EventTypeRootAdded {
		t.root = root
	}
	return nil
}

// call decodes ev, checks it against the stream, and returns its engine call
// and, for a root_added, the user it names.
func (t *treeReplay) call(r *replayer, ev platform.Event) (engineCall, string, error) {
	switch ev.Type {
	case EventTypeRootAdded:
		var p RootAddedPayload
		if err := json.Unmarshal(ev.Payload, &p); err != nil {
			return engineCall{}, "", r.failEvent(ev, fmt.Errorf("unmarshal root_added payload: %w", err))
		}
		if err := r.checkID(ev, p.TreeID); err != nil {
			return engineCall{}, "", err
		}
		if err := checkRootAddedIDs(p); err != nil {
			return engineCall{}, "", r.failEvent(ev, err)
		}
		return rootAddedCall(p, ev.ID), p.UserID, nil
	case EventTypeNodePlaced:
		var p NodePlacedPayload
		if err := json.Unmarshal(ev.Payload, &p); err != nil {
			return engineCall{}, "", r.failEvent(ev, fmt.Errorf("unmarshal node_placed payload: %w", err))
		}
		if err := r.checkID(ev, p.TreeID); err != nil {
			return engineCall{}, "", err
		}
		if err := checkNodePlacedIDs(p); err != nil {
			return engineCall{}, "", r.failEvent(ev, err)
		}
		if p.TreeType != t.shape.treeType {
			return engineCall{}, "", r.invariantAt(ev, "tree type "+t.shape.treeType, "tree type "+p.TreeType)
		}
		if err := checkNodePlacedShape(p); err != nil {
			return engineCall{}, "", r.failEvent(ev, err)
		}
		return nodePlacedCall(p, ev.ID), "", nil
	case EventTypeNodesChanged:
		var p NodesChangedPayload
		if err := json.Unmarshal(ev.Payload, &p); err != nil {
			return engineCall{}, "", r.failEvent(ev, fmt.Errorf("unmarshal nodes_changed payload: %w", err))
		}
		if err := r.checkID(ev, p.TreeID); err != nil {
			return engineCall{}, "", err
		}
		if err := checkNodesChangedShape(p, t.shape.treeType); err != nil {
			return engineCall{}, "", r.failEvent(ev, err)
		}
		return nodesChangedCall(p, ev.ID), "", nil
	case EventTypeTankEntryDropped:
		var p TankEntryDroppedPayload
		if err := json.Unmarshal(ev.Payload, &p); err != nil {
			return engineCall{}, "", r.failEvent(ev, fmt.Errorf("unmarshal tank_entry_dropped payload: %w", err))
		}
		if err := r.checkID(ev, p.TreeID); err != nil {
			return engineCall{}, "", err
		}
		if err := checkTankEntryDroppedShape(p); err != nil {
			return engineCall{}, "", r.failEvent(ev, err)
		}
		if t.shape.treeType != treeTypeMatrix {
			return engineCall{}, "", r.failEvent(ev, fmt.Errorf(
				"tank_entry_dropped for %s is on a stream that records tree type %q; the holding tank takes a matrix tree",
				p.UserID, t.shape.treeType))
		}
		return tankEntryDroppedCall(p), "", nil
	default:
		return engineCall{}, "", r.unknownType(ev)
	}
}
