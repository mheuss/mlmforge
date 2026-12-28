package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// lastEventScript is an event store whose ReadLastEvent answers from a script.
// It refuses any stream but the test tree's.
type lastEventScript struct {
	*platform.MemoryEventStore
	// real is how many reads answer from the store before answer takes over.
	real   int
	answer *platform.Event
}

func (s *lastEventScript) ReadLastEvent(ctx context.Context, stream string) (*platform.Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if stream != TreeStreamName(writerTree) {
		return nil, fmt.Errorf("lastEventScript: unscripted stream %s", stream)
	}
	if s.real > 0 {
		s.real--
		return s.MemoryEventStore.ReadLastEvent(ctx, stream)
	}
	return s.answer, nil
}

// memoryEvents returns env's event store.
func memoryEvents(t *testing.T, env *writerEnv) *platform.MemoryEventStore {
	t.Helper()
	events, ok := env.events.(*platform.MemoryEventStore)
	require.True(t, ok)
	return events
}

func TestTreeWriterMessages_AFailedSnapshotBuild(t *testing.T) {
	boom := errors.New("boom")
	t.Run("the read after the snapshot fails", func(t *testing.T) {
		env := newWriterEnv()
		mustAddRoot(t, env, treeTypeUnilevel)
		mustPlace(t, env, writerChild, nil)
		seedSnapshot(t, env, 1)
		env.events = &failingReadEvents{MemoryEventStore: memoryEvents(t, env), from: 2, err: boom}
		w, _ := env.writer()

		_, err := w.Load(context.Background(), loadRequest())

		require.EqualError(t, err, fmt.Sprintf("load tree %[1]s; nothing was appended: build tree %[1]s at stage replay: "+
			"reached version 0 of projected version 2: read version 2 of stream tree-%[1]s after the snapshot: boom", writerTree))
	})
	t.Run("the drop after the failure fails too", func(t *testing.T) {
		env, w, engine := midReplayLoad(t)
		third := streamEvents(t, env.events, TreeStreamName(writerTree))[2]
		engine.dropErr = errors.New("no drop")

		_, err := w.Load(context.Background(), loadRequest())

		require.EqualError(t, err, fmt.Sprintf("load tree %[1]s; nothing was appended: build tree %[1]s at stage drop: "+
			"reached version 2 of projected version 3: no drop; the drop followed: build tree %[1]s at stage replay: "+
			"reached version 2 of projected version 3; event %[2]s at version 3 of type tree.node_placed failed: "+
			"engine apply_change for %[3]s: %[4]v", writerTree, third.ID, writerOther, fakeHandlerPanic()))
	})
	t.Run("the restore fails", func(t *testing.T) {
		env := newWriterEnv()
		mustAddRoot(t, env, treeTypeUnilevel)
		seedSnapshot(t, env, 1)
		w, engine := env.writer()
		engine.restoreErr = boom

		_, err := w.Load(context.Background(), loadRequest())

		require.EqualError(t, err, fmt.Sprintf("load tree %[1]s; nothing was appended: build tree %[1]s at stage restore: "+
			"reached version 0 of projected version 1: restore the snapshot at version 1: boom", writerTree))
	})
	t.Run("the store holds no active rows", func(t *testing.T) {
		env := newWriterEnv()
		mustAddRoot(t, env, treeTypeUnilevel)
		snap := seedSnapshot(t, env, 1)
		root := streamEvents(t, env.events, TreeStreamName(writerTree))[0]
		rejection := appendDirect(t, env.events, EventTypeEventRejected, EventRejectedPayload{TreeID: writerTree,
			RejectedEventID: root.ID, RejectedVersion: 1, RejectedType: root.Type, Reason: testReason})
		require.NoError(t, env.store.ProjectRejection(context.Background(), writerTree, root.ID, rejection.ID, 2))
		snap.Version = 2
		requireStored(t, context.Background(), env.snapshots, snap)
		w, _ := env.writer()

		res, err := w.Load(context.Background(), loadRequest())

		require.NoError(t, err)
		assert.Equal(t, []string{fmt.Sprintf("the snapshot of tree %[1]s at version 2 could not be used "+
			"(build tree %[1]s at stage membership: reached version 2 of projected version 2; "+
			"the store holds no active rows, and the engine was restored from a snapshot); "+
			"dropped the structure; deleted the snapshot", writerTree)}, res.Warnings)
	})
}

func TestTreeWriterMessages_AFailedLock(t *testing.T) {
	env := newWriterEnv()
	w := NewTreeWriter(env.events, env.store, env.snapshots, newFakeWriterEngine(), immediateErrLocker{errors.New("boom")})

	_, err := w.Load(context.Background(), loadRequest())

	require.EqualError(t, err, fmt.Sprintf("lock tree %s: boom", writerTree))
}

func TestTreeWriterMessages_AFailedCreate(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	engine := &createFailingEngine{fakeWriterEngine: newFakeWriterEngine(), err: errors.New("boom")}
	w := NewTreeWriter(env.events, env.store, env.snapshots, engine, env.locker)

	_, err := w.Load(context.Background(), loadRequest())

	require.EqualError(t, err, fmt.Sprintf("create tree %[1]s in the engine; nothing was appended: "+
		"build tree %[1]s at stage create: reached version 0 of projected version 1: boom", writerTree))
}

// createFailingEngine is a fakeWriterEngine that fails every CreateTree.
type createFailingEngine struct {
	*fakeWriterEngine
	err error
}

func (e *createFailingEngine) CreateTree(context.Context, string, string) error { return e.err }

func TestTreeWriterMessages_AnAppendThatDoesNotLand(t *testing.T) {
	stream := TreeStreamName(writerTree)
	event := platform.NewEvent{ID: uuid.NewString(), Type: EventTypeNodePlaced, Payload: json.RawMessage("{}")}
	other := platform.Event{ID: uuid.NewString(), Stream: stream, Version: 1, Type: EventTypeRootAdded}
	for name, tc := range map[string]struct {
		appendErr error
		readAs    *platform.Event
		want      string
	}{
		"the store refuses the event": {platform.ErrInvalidEvent, nil,
			fmt.Sprintf("append event %s to stream %s: %v", event.ID, stream, platform.ErrInvalidEvent)},
		"the event's ID is taken, by an event at its version": {&platform.DuplicateEventIDError{EventID: event.ID},
			&platform.Event{ID: event.ID, Stream: stream, Version: 1, Type: event.Type},
			fmt.Sprintf("append to stream %s was refused: %v; nothing was appended", stream, &platform.DuplicateEventIDError{EventID: event.ID})},
		"the version holds no event": {errors.New("boom"), nil,
			fmt.Sprintf("append event %s to stream %s at version 1 returned: boom; a read of that version found no event", event.ID, stream)},
		"the version holds another event": {errors.New("boom"), &other,
			fmt.Sprintf("append event %[1]s to stream %[2]s at version 1 returned: boom; "+
				"a read of that version found event %[3]s, so event %[1]s was not appended", event.ID, stream, other.ID)},
	} {
		t.Run(name, func(t *testing.T) {
			env := newWriterEnv()
			env.events = &scriptedEvents{MemoryEventStore: memoryEvents(t, env), appendErr: tc.appendErr,
				readAs: tc.readAs, readAsVersion: 1}
			w, _ := env.writer()

			_, err := w.append(context.Background(), stream, 0, event, nil)

			require.EqualError(t, err, tc.want)
		})
	}
}

func TestTreeWriterMessages_ARejectOnAnUnexpectedStream(t *testing.T) {
	stream := TreeStreamName(writerTree)
	t.Run("a rejection at version 1", func(t *testing.T) {
		env := newWriterEnv()
		rejection := appendDirect(t, env.events, EventTypeEventRejected, EventRejectedPayload{TreeID: writerTree,
			RejectedEventID: uuid.NewString(), RejectedVersion: 1, RejectedType: EventTypeRootAdded, Reason: testReason})
		w, _ := env.writer()

		err := w.checkRejectionTarget(context.Background(), stream, rejection)

		require.EqualError(t, err, fmt.Sprintf("rejection %s is at version 1 of stream %s, below 2", rejection.ID, stream))
	})
	t.Run("the event before the rejection", func(t *testing.T) {
		env := newWriterEnv()
		mustAddRoot(t, env, treeTypeUnilevel)
		root := streamEvents(t, env.events, stream)[0]
		rejection := appendDirect(t, env.events, EventTypeEventRejected, EventRejectedPayload{TreeID: writerTree,
			RejectedEventID: root.ID, RejectedVersion: 1, RejectedType: root.Type, Reason: testReason})
		env.events = &failingReadEvents{MemoryEventStore: memoryEvents(t, env), from: 1, err: errors.New("boom")}
		w, _ := env.writer()

		err := w.checkRejectionTarget(context.Background(), stream, rejection)

		require.EqualError(t, err, fmt.Sprintf("read version 1 of stream %s, before rejection %s: boom", stream, rejection.ID))
	})
	other := platform.Event{ID: uuid.NewString(), Stream: stream, Version: 1, Type: EventTypeRootAdded}
	for name, tc := range map[string]struct {
		real   int
		answer *platform.Event
		want   func(root string) string
	}{
		"no last event": {0, nil, func(root string) string {
			return fmt.Sprintf("reject event %s in tree %s: a read of the last event of stream %s returned none", root, writerTree, stream)
		}},
		"no last event on the retry": {1, nil, func(root string) string {
			return fmt.Sprintf("retrying event %[1]s at version 1 in stream %[2]s returned an error that is not one reject-event accepts as evidence; "+
				"nothing was appended: a read of stream %[2]s for the retry returned no last event, where event %[1]s was expected", root, stream)
		}},
		"another last event on the retry": {1, &other, func(root string) string {
			return fmt.Sprintf("retrying event %[1]s at version 1 in stream %[2]s returned an error that is not one reject-event accepts as evidence; "+
				"nothing was appended: a read of stream %[2]s for the retry returned last event %[3]s, where event %[1]s was expected", root, stream, other.ID)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			env := newWriterEnv()
			root := appendDirect(t, env.events, EventTypeRootAdded, RootAddedPayload{TreeID: writerTree, UserID: writerRoot,
				SponsorID: writerRoot, EnrolledAt: writeTime, TreeType: treeTypeUnilevel})
			env.events = &lastEventScript{MemoryEventStore: memoryEvents(t, env), real: tc.real, answer: tc.answer}
			w, _ := env.writer()

			_, err := w.Reject(context.Background(), rejectRequest(root.ID))

			require.EqualError(t, err, tc.want(root.ID))
		})
	}
}

func TestReplayStreamMessages(t *testing.T) {
	t.Run("a failed read", func(t *testing.T) {
		events := &failingReadEvents{MemoryEventStore: platform.NewMemoryEventStore(), from: 1, err: errors.New("boom")}

		_, err := replayStream(context.Background(), events, newFakeWriterEngine(), writerTree, unilevelShape, 1, 1, nil)

		require.EqualError(t, err, fmt.Sprintf("build tree %[1]s at stage replay: reached version 0 of projected version 1: "+
			"read stream tree-%[1]s from version 1: boom", writerTree))
	})
	const badPayload = "not an object"
	failed := func(ev platform.Event, reached int64, cause string) string {
		return fmt.Sprintf("build tree %s at stage replay: reached version %d of projected version %d; "+
			"event %s at version %d of type %s failed: %s", writerTree, reached, ev.Version, ev.ID, ev.Version, ev.Type, cause)
	}
	for eventType, tc := range map[string]struct {
		into    any
		reached int64
	}{
		EventTypeRootAdded:        {&RootAddedPayload{}, 1},
		EventTypeNodePlaced:       {&NodePlacedPayload{}, 1},
		EventTypeNodesChanged:     {&NodesChangedPayload{}, 1},
		EventTypeTankEntryDropped: {&TankEntryDroppedPayload{}, 1},
		EventTypeEventRejected:    {&EventRejectedPayload{}, 0},
	} {
		t.Run("a payload that does not decode: "+eventType, func(t *testing.T) {
			env := newReplayEnv(t)
			bad := appendDirect(t, env.events, eventType, badPayload)
			decodeErr := json.Unmarshal(bad.Payload, tc.into)
			require.Error(t, decodeErr)

			_, err := env.replay(1, 2)

			require.EqualError(t, err, failed(bad, tc.reached,
				fmt.Sprintf("unmarshal %s payload: %v", strings.TrimPrefix(eventType, "tree."), decodeErr)))
		})
	}
	t.Run("an engine refusal", func(t *testing.T) {
		env := newReplayEnv(t)
		env.engine.failAdd = map[string]error{writerChild: errors.New("boom")}
		placed := env.place(t, writerChild)

		_, err := env.replay(1, 2)

		require.EqualError(t, err, failed(placed, 1, fmt.Sprintf("engine apply_change for %s: boom", writerChild)))
	})
	t.Run("a rejection for another tree", func(t *testing.T) {
		env := newReplayEnv(t)
		placed := env.place(t, writerChild)
		other := uuid.NewString()
		rejection := appendDirect(t, env.events, EventTypeEventRejected, EventRejectedPayload{TreeID: other,
			RejectedEventID: placed.ID, RejectedVersion: placed.Version, RejectedType: placed.Type, Reason: testReason})

		_, err := env.replay(1, 3)

		require.EqualError(t, err, fmt.Sprintf("build tree %[1]s at stage replay: reached version 1 of projected version 3; "+
			"event %[2]s at version 3 of type tree.event_rejected failed; expected tree_id %[1]s; observed tree_id %[3]s",
			writerTree, rejection.ID, other))
	})
	t.Run("a tank drop on a unilevel stream", func(t *testing.T) {
		env := newReplayEnv(t)
		drop := appendDirect(t, env.events, EventTypeTankEntryDropped,
			TankEntryDroppedPayload{TreeID: writerTree, UserID: writerChild, DroppedAt: writeTime})

		_, err := env.replay(1, 2)

		require.EqualError(t, err, failed(drop, 1, fmt.Sprintf("tank_entry_dropped for %s is on a stream that records tree type \"unilevel\"; "+
			"the holding tank takes a matrix tree", writerChild)))
	})
}
