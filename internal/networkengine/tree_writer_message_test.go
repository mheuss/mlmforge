package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// lastEventScript is an event store whose ReadLastEvent answers from a script.
type lastEventScript struct {
	*platform.MemoryEventStore
	// real is how many reads answer from the store before answer takes over.
	real   int
	answer *platform.Event
}

func (s *lastEventScript) ReadLastEvent(ctx context.Context, stream string) (*platform.Event, error) {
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

func TestTreeWriterMessages_ARejectThatCannotReadItsStream(t *testing.T) {
	stream := TreeStreamName(writerTree)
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

		_, err := replayStream(context.Background(), events, newFakeWriterEngine(), writerTree, unilevelShape, 1, 1)

		require.EqualError(t, err, fmt.Sprintf("build tree %[1]s at stage replay: reached version 0 of projected version 1: "+
			"read stream tree-%[1]s from version 1: boom", writerTree))
	})
	const badPayload = "not an object"
	failed := func(ev platform.Event, reached int64, cause string) string {
		return fmt.Sprintf("build tree %s at stage replay: reached version %d of projected version %d; "+
			"event %s at version %d of type %s failed: %s", writerTree, reached, ev.Version, ev.ID, ev.Version, ev.Type, cause)
	}
	for eventType, into := range map[string]any{
		EventTypeRootAdded:        &RootAddedPayload{},
		EventTypeNodePlaced:       &NodePlacedPayload{},
		EventTypeNodesChanged:     &NodesChangedPayload{},
		EventTypeTankEntryDropped: &TankEntryDroppedPayload{},
		EventTypeEventRejected:    &EventRejectedPayload{},
	} {
		t.Run("a payload that does not decode: "+eventType, func(t *testing.T) {
			env := newReplayEnv(t)
			bad := appendDirect(t, env.events, eventType, badPayload)
			decodeErr := json.Unmarshal(bad.Payload, into)
			require.Error(t, decodeErr)
			// A rejection is read before the event it follows is applied.
			reached := int64(1)
			if eventType == EventTypeEventRejected {
				reached = 0
			}

			_, err := env.replay(1, 2)

			require.EqualError(t, err, failed(bad, reached,
				fmt.Sprintf("unmarshal %s payload: %v", eventType[len("tree."):], decodeErr)))
		})
	}
	t.Run("a tank drop on a unilevel stream", func(t *testing.T) {
		env := newReplayEnv(t)
		drop := appendDirect(t, env.events, EventTypeTankEntryDropped,
			TankEntryDroppedPayload{TreeID: writerTree, UserID: writerChild, DroppedAt: writeTime})

		_, err := env.replay(1, 2)

		require.EqualError(t, err, failed(drop, 1, fmt.Sprintf("tank_entry_dropped for %s is on a stream that records tree type \"unilevel\"; "+
			"the holding tank takes a matrix tree", writerChild)))
	})
}
