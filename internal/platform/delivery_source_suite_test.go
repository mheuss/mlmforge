package platform

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// deliverySourceStore is a store that appends events and reads them for delivery.
type deliverySourceStore interface {
	EventStore
	DeliverySource
}

// appendTestEvents appends one event to each named stream, in order.
func appendTestEvents(t *testing.T, s EventStore, streams ...string) {
	t.Helper()
	for _, stream := range streams {
		require.NoError(t, s.Append(context.Background(), stream, -1, []NewEvent{{
			ID: uuid.NewString(), Type: "Happened", Payload: json.RawMessage(`{"n":1}`), Metadata: json.RawMessage(`{"m":1}`),
		}}))
	}
}

// positionsOf returns each event's global position.
func positionsOf(events []Event) []int64 {
	positions := []int64{}
	for _, e := range events {
		positions = append(positions, e.GlobalPosition)
	}
	return positions
}

// testDeliverySource runs the DeliverySource contract against the stores newStore returns.
func testDeliverySource(t *testing.T, newStore func(t *testing.T) deliverySourceStore) {
	ctx := context.Background()

	t.Run("an empty store's safe position is 0", func(t *testing.T) {
		got, err := newStore(t).SafePosition(ctx)

		require.NoError(t, err)
		assert.Equal(t, int64(0), got)
	})

	t.Run("the safe position is the last event's, whatever its category", func(t *testing.T) {
		s := newStore(t)
		appendTestEvents(t, s, "tree-1", "order-1", "tree-1")

		got, err := s.SafePosition(ctx)

		require.NoError(t, err)
		assert.Equal(t, int64(3), got)
	})

	ranges := []struct {
		name        string
		categories  []string
		after, upTo int64
		limit       int64
		want        []int64
	}{
		{"two categories come back in position order", []string{"refusal", "tree"}, 0, 5, 0, []int64{1, 3, 4, 5}},
		{"the after position is left out", []string{"tree", "refusal"}, 1, 5, 0, []int64{3, 4, 5}},
		{"the up-to position is kept", []string{"tree", "refusal"}, 0, 4, 0, []int64{1, 3, 4}},
		{"a limit keeps the lowest positions", []string{"tree", "refusal"}, 0, 5, 2, []int64{1, 3}},
		{"a category named twice returns each event once", []string{"tree", "tree"}, 0, 5, 0, []int64{1, 4, 5}},
		{"a negative limit keeps every event", []string{"tree", "refusal"}, 0, 5, -1, []int64{1, 3, 4, 5}},
		{"one position", []string{"tree"}, 3, 4, 1, []int64{4}},
		{"an empty range", []string{"tree"}, 5, 5, 0, []int64{}},
		{"a category with no events", []string{"cart"}, 0, 5, 0, []int64{}},
		{"no categories", nil, 0, 5, 0, []int64{}},
	}
	for _, tc := range ranges {
		t.Run("ReadRange: "+tc.name, func(t *testing.T) {
			s := newStore(t)
			appendTestEvents(t, s, "tree-1", "order-1", "refusal-1", "tree-2", "tree-1")

			got, err := s.ReadRange(ctx, tc.categories, tc.after, tc.upTo, tc.limit)

			require.NoError(t, err)
			assert.Equal(t, tc.want, positionsOf(got))
		})
	}

	t.Run("ReadRange returns the event ReadStream returns", func(t *testing.T) {
		s := newStore(t)
		appendTestEvents(t, s, "tree-1")
		want, err := s.ReadStream(ctx, "tree-1", 1, 0)
		require.NoError(t, err)

		got, err := s.ReadRange(ctx, []string{"tree"}, 0, 1, 0)

		require.NoError(t, err)
		assert.Equal(t, want, got)
	})

	t.Run("changing a returned payload and metadata leaves the stored event alone", func(t *testing.T) {
		s := newStore(t)
		appendTestEvents(t, s, "tree-1")
		first, err := s.ReadRange(ctx, []string{"tree"}, 0, 1, 0)
		require.NoError(t, err)
		require.Len(t, first, 1)
		first[0].Payload[1] = 'X'
		first[0].Metadata[1] = 'X'

		second, err := s.ReadRange(ctx, []string{"tree"}, 0, 1, 0)

		require.NoError(t, err)
		require.Len(t, second, 1)
		assert.JSONEq(t, `{"n":1}`, string(second[0].Payload))
		assert.JSONEq(t, `{"m":1}`, string(second[0].Metadata))
	})

	for _, tc := range unstorableNames() {
		t.Run("ReadRange refuses a second category holding "+tc.name, func(t *testing.T) {
			_, err := newStore(t).ReadRange(ctx, []string{"tree", tc.category}, 0, 1, 0)

			require.ErrorContains(t, err, "eventstore: category")
			require.ErrorContains(t, err, tc.want)
		})
	}

	t.Run("a cancelled context ends both reads", func(t *testing.T) {
		s := newStore(t)
		cancelled, cancel := context.WithCancel(ctx)
		cancel()

		_, err := s.SafePosition(cancelled)
		require.ErrorIs(t, err, context.Canceled)
		_, err = s.ReadRange(cancelled, []string{"tree"}, 0, 1, 0)
		require.ErrorIs(t, err, context.Canceled)
	})

	t.Run("an invalid category is reported ahead of a cancelled context", func(t *testing.T) {
		cancelled, cancel := context.WithCancel(ctx)
		cancel()

		_, err := newStore(t).ReadRange(cancelled, []string{"tr\x00ee"}, 0, 1, 0)

		require.ErrorContains(t, err, "eventstore: category")
		require.NotErrorIs(t, err, context.Canceled)
	})
}

func TestMemoryEventStore_DeliverySource(t *testing.T) {
	testDeliverySource(t, func(*testing.T) deliverySourceStore { return NewMemoryEventStore() })
}

func TestPostgresEventStore_DeliverySource(t *testing.T) {
	testDeliverySource(t, func(t *testing.T) deliverySourceStore { return newTestPostgresStore(t) })
}
