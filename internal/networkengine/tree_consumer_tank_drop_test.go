package networkengine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tankedConsumer returns a consumer over a store holding userChild in
// consumerTree's holding tank, and the transport its engine records to.
func tankedConsumer(t *testing.T) (*TreeEventConsumer, *MemoryTreeStore, *recordingTransport) {
	t.Helper()
	store := NewMemoryTreeStore()
	require.NoError(t, insertTank(context.Background(), store, makeTankRow(consumerTree, userChild, 1, nil)))
	transport := newRecordingTransport()
	return NewTreeEventConsumer(store, newEngineClientWithTransport(transport)), store, transport
}

// droppedEvent returns a tank_entry_dropped of userChild on consumerTree's
// stream at version 2.
func droppedEvent() platform.Event {
	ev := makeEvent(EventTypeTankEntryDropped,
		TankEntryDroppedPayload{TreeID: consumerTree, UserID: userChild, DroppedAt: writeTime})
	ev.Version = 2
	return ev
}

func TestTreeConsumer_ATankDropClosesTheActiveEntryWithNoEngineCall(t *testing.T) {
	ctx := context.Background()
	consumer, store, transport := tankedConsumer(t)
	event := droppedEvent()

	require.NoError(t, consumer.HandleEvent(ctx, matrixShapeOf(3), event))

	held, err := store.InHoldingTank(ctx, consumerTree, userChild)
	require.NoError(t, err)
	assert.False(t, held)
	rows := tankRowsOf(t, store, consumerTree, userChild)
	require.Len(t, rows, 1)
	require.NotNil(t, rows[0].leftByEventID)
	assert.Equal(t, event.ID, *rows[0].leftByEventID)
	assert.Empty(t, transport.calls)
}

func TestTreeConsumer_RefusesATankDropItCannotProject(t *testing.T) {
	payload := func(edit func(*TankEntryDroppedPayload)) json.RawMessage {
		p := TankEntryDroppedPayload{TreeID: consumerTree, UserID: userChild, DroppedAt: writeTime}
		edit(&p)
		data, err := json.Marshal(p)
		require.NoError(t, err)
		return data
	}
	matrix := matrixShapeOf(3)
	cases := map[string]struct {
		shape treeShape
		edit  func(*platform.Event)
	}{
		"a wrong stream":      {matrix, func(ev *platform.Event) { ev.Stream = TreeStreamName(testTreeUUID(2)) }},
		"a malformed payload": {matrix, func(ev *platform.Event) { ev.Payload = json.RawMessage(`{`) }},
		"a nil user_id": {matrix, func(ev *platform.Event) {
			ev.Payload = payload(func(p *TankEntryDroppedPayload) { p.UserID = uuid.Nil.String() })
		}},
		"a user_id that is not canonical": {matrix, func(ev *platform.Event) {
			ev.Payload = payload(func(p *TankEntryDroppedPayload) { p.UserID = strings.ReplaceAll(userChild, "-", "") })
		}},
		"a nil tree_id": {matrix, func(ev *platform.Event) {
			ev.Payload = payload(func(p *TankEntryDroppedPayload) { p.TreeID = uuid.Nil.String() })
			ev.Stream = TreeStreamName(uuid.Nil.String())
		}},
		"a tree_id that is not canonical": {matrix, func(ev *platform.Event) {
			noDashes := strings.ReplaceAll(consumerTree, "-", "")
			ev.Payload = payload(func(p *TankEntryDroppedPayload) { p.TreeID = noDashes })
			ev.Stream = TreeStreamName(noDashes)
		}},
		"a zero dropped_at": {matrix, func(ev *platform.Event) {
			ev.Payload = payload(func(p *TankEntryDroppedPayload) { p.DroppedAt = time.Time{} })
		}},
		"a unilevel stream": {unilevelShape, func(*platform.Event) {}},
		"a binary stream":   {treeShape{treeType: treeTypeBinary}, func(*platform.Event) {}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			consumer, store, transport := tankedConsumer(t)
			event := droppedEvent()
			tc.edit(&event)

			err := consumer.HandleEvent(ctx, tc.shape, event)

			require.ErrorIs(t, err, ErrUnprojectableEvent)
			held, herr := store.InHoldingTank(ctx, consumerTree, userChild)
			require.NoError(t, herr)
			assert.True(t, held, "active holding-tank entry of %s", userChild)
			_, found, verr := store.ProjectedVersion(ctx, consumerTree)
			require.NoError(t, verr)
			assert.False(t, found, "a projected version of tree %s", consumerTree)
			_, nilFound, nerr := store.ProjectedVersion(ctx, uuid.Nil.String())
			require.NoError(t, nerr)
			assert.False(t, nilFound, "a projected version of tree %s", uuid.Nil.String())
			assert.Empty(t, transport.calls)
		})
	}
}

func TestTreeConsumer_ATankDropTheStoreRefusesIsNotUnprojectable(t *testing.T) {
	leftAt, leftBy := tankTime, testNodeUUID(41)
	left := makeTankRow(consumerTree, userChild, 1, nil)
	left.leftAt, left.leftByEventID = &leftAt, &leftBy
	cases := map[string][]tankRow{
		"an empty store":                      nil,
		"a tank row already left out of band": {left},
	}
	for name, rows := range cases {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			store := NewMemoryTreeStore()
			for _, row := range rows {
				require.NoError(t, insertTank(ctx, store, row))
			}
			transport := newRecordingTransport()
			consumer := NewTreeEventConsumer(store, newEngineClientWithTransport(transport))

			err := consumer.HandleEvent(ctx, matrixShapeOf(3), droppedEvent())

			require.ErrorIs(t, err, ErrNoActiveTankEntry)
			assert.NotErrorIs(t, err, ErrUnprojectableEvent)
			assert.ElementsMatch(t, rows, readTank(t, store, consumerTree), "tank rows of tree %s", consumerTree)
			_, found, verr := store.ProjectedVersion(ctx, consumerTree)
			require.NoError(t, verr)
			assert.False(t, found, "a projected version of tree %s", consumerTree)
			assert.Empty(t, transport.calls)
		})
	}
}
