package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testReadLastEvent holds both EventStore twins to one ReadLastEvent contract.
func testReadLastEvent(t *testing.T, newStore func(t *testing.T) EventStore) {
	ctx := context.Background()
	appendOne := func(t *testing.T, s EventStore, stream string, expected int64, id string) {
		t.Helper()
		require.NoError(t, s.Append(ctx, stream, expected, []NewEvent{{
			ID: id, Type: "OrderPlaced", Payload: json.RawMessage(`{}`),
		}}))
	}

	t.Run("an empty stream returns nil", func(t *testing.T) {
		s := newStore(t)

		got, err := s.ReadLastEvent(ctx, "order-1")

		require.NoError(t, err)
		assert.Nil(t, got)
	})

	t.Run("a single event is the last event", func(t *testing.T) {
		s := newStore(t)
		appendOne(t, s, "order-1", 0, "00000000-0000-0000-0000-000000000001")

		got, err := s.ReadLastEvent(ctx, "order-1")

		require.NoError(t, err)
		require.NotNil(t, got)
		assert.Equal(t, "00000000-0000-0000-0000-000000000001", got.ID)
		assert.Equal(t, "order-1", got.Stream)
		assert.Equal(t, int64(1), got.Version)
	})

	t.Run("several events return the highest version", func(t *testing.T) {
		s := newStore(t)
		appendOne(t, s, "order-1", 0, "00000000-0000-0000-0000-000000000001")
		appendOne(t, s, "order-1", 1, "00000000-0000-0000-0000-000000000002")
		appendOne(t, s, "order-1", 2, "00000000-0000-0000-0000-000000000003")

		got, err := s.ReadLastEvent(ctx, "order-1")

		require.NoError(t, err)
		require.NotNil(t, got)
		assert.Equal(t, "00000000-0000-0000-0000-000000000003", got.ID)
		assert.Equal(t, int64(3), got.Version)
	})

	t.Run("a neighbouring stream is not read", func(t *testing.T) {
		s := newStore(t)
		appendOne(t, s, "order-1", 0, "00000000-0000-0000-0000-000000000001")
		appendOne(t, s, "order-10", 0, "00000000-0000-0000-0000-000000000002")
		appendOne(t, s, "order-10", 1, "00000000-0000-0000-0000-000000000003")

		got, err := s.ReadLastEvent(ctx, "order-1")

		require.NoError(t, err)
		require.NotNil(t, got)
		assert.Equal(t, "00000000-0000-0000-0000-000000000001", got.ID)
		assert.Equal(t, int64(1), got.Version)
	})

	t.Run("the returned event does not share bytes with the store", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.Append(ctx, "order-1", 0, []NewEvent{{
			ID: "00000000-0000-0000-0000-000000000001", Type: "OrderPlaced",
			Payload: json.RawMessage(`{}`), Metadata: json.RawMessage(`{"a":1}`),
		}}))
		first, err := s.ReadLastEvent(ctx, "order-1")
		require.NoError(t, err)
		require.NotNil(t, first)

		first.Payload[0] = 'X'
		first.Metadata[0] = 'X'
		again, err := s.ReadLastEvent(ctx, "order-1")

		require.NoError(t, err)
		require.NotNil(t, again)
		assert.JSONEq(t, `{}`, string(again.Payload))
		assert.JSONEq(t, `{"a":1}`, string(again.Metadata))
	})

	t.Run("an invalid stream name is refused", func(t *testing.T) {
		s := newStore(t)

		_, err := s.ReadLastEvent(ctx, "orderwithoutaseparator")

		require.ErrorIs(t, err, ErrInvalidStreamName)
	})
}

func TestMemoryEventStore_ReadLastEvent(t *testing.T) {
	testReadLastEvent(t, func(*testing.T) EventStore { return NewMemoryEventStore() })
}

func TestPostgresEventStore_ReadLastEvent(t *testing.T) {
	testReadLastEvent(t, func(t *testing.T) EventStore { return newTestPostgresStore(t) })
}

// testReadEvent checks ReadEvent against an EventStore.
func testReadEvent(t *testing.T, newStore func(t *testing.T) EventStore) {
	ctx := context.Background()
	const (
		id1 = "00000000-0000-0000-0000-00000000000a"
		id2 = "00000000-0000-0000-0000-00000000000b"
		id3 = "00000000-0000-0000-0000-00000000000c"
	)
	event := func(id, payload string) NewEvent {
		return NewEvent{ID: id, Type: "OrderPlaced", Payload: json.RawMessage(payload), Metadata: json.RawMessage(`{"a":1}`)}
	}
	filled := func(t *testing.T) EventStore {
		t.Helper()
		s := newStore(t)
		require.NoError(t, s.Append(ctx, "order-1", 0, []NewEvent{event(id1, `{"n":1}`)}))
		require.NoError(t, s.Append(ctx, "order-2", 0, []NewEvent{event(id2, `{"n":2}`), event(id3, `{"n":3}`)}))
		return s
	}

	t.Run("an ID no event has returns nil", func(t *testing.T) {
		got, err := filled(t).ReadEvent(ctx, "00000000-0000-0000-0000-00000000000d")

		require.NoError(t, err)
		assert.Nil(t, got)
	})

	t.Run("each event is found as its stream holds it", func(t *testing.T) {
		s := filled(t)
		for _, stream := range []string{"order-1", "order-2"} {
			events, err := s.ReadStream(ctx, stream, 1, 0)
			require.NoError(t, err)
			require.NotEmpty(t, events)
			for _, want := range events {
				got, err := s.ReadEvent(ctx, want.ID)

				require.NoError(t, err)
				assert.Equal(t, &want, got)
			}
		}
	})

	t.Run("another spelling of the ID finds the event", func(t *testing.T) {
		got, err := filled(t).ReadEvent(ctx, "{"+strings.ToUpper(id3)+"}")

		require.NoError(t, err)
		require.NotNil(t, got)
		assert.Equal(t, id3, got.ID)
	})

	t.Run("a malformed ID is refused", func(t *testing.T) {
		_, err := filled(t).ReadEvent(ctx, "nope")

		require.EqualError(t, err, `eventstore: event ID "nope" does not parse as a UUID`)
	})

	t.Run("the returned event does not share bytes with the store", func(t *testing.T) {
		s := filled(t)
		first, err := s.ReadEvent(ctx, id1)
		require.NoError(t, err)
		require.NotNil(t, first)

		first.Payload[0] = 'X'
		first.Metadata[0] = 'X'
		again, err := s.ReadEvent(ctx, id1)

		require.NoError(t, err)
		require.NotNil(t, again)
		assert.JSONEq(t, `{"n":1}`, string(again.Payload))
		assert.JSONEq(t, `{"a":1}`, string(again.Metadata))
	})
}

func TestMemoryEventStore_ReadEvent(t *testing.T) {
	testReadEvent(t, func(*testing.T) EventStore { return NewMemoryEventStore() })
}

func TestPostgresEventStore_ReadEvent(t *testing.T) {
	testReadEvent(t, func(t *testing.T) EventStore { return newTestPostgresStore(t) })
}

// testDuplicateEventIDs checks that an EventStore refuses a reused event ID.
func testDuplicateEventIDs(t *testing.T, newStore func(t *testing.T) EventStore) {
	ctx := context.Background()
	const (
		id1 = "00000000-0000-0000-0000-000000000001"
		id2 = "00000000-0000-0000-0000-000000000002"
	)
	event := func(id string) NewEvent {
		return NewEvent{ID: id, Type: "OrderPlaced", Payload: json.RawMessage(`{}`)}
	}
	requireDuplicate := func(t *testing.T, err error, index int, id string) {
		t.Helper()
		var taken *DuplicateEventIDError
		require.ErrorAs(t, err, &taken)
		require.Equal(t, DuplicateEventIDError{Index: index, EventID: id}, *taken)
		var ce *ConcurrencyError
		require.False(t, errors.As(err, &ce), "expected a duplicate ID refusal, got %v", err)
	}

	t.Run("a batch with an ID the stream holds is refused and nothing is written", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.Append(ctx, "order-1", 0, []NewEvent{event(id1)}))

		err := s.Append(ctx, "order-1", 1, []NewEvent{event(id2), event(id1)})

		requireDuplicate(t, err, 1, id1)
		got, err := s.ReadStream(ctx, "order-1", 1, 0)
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, id1, got[0].ID)
	})

	t.Run("a batch with an ID another stream holds is refused and nothing is written", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.Append(ctx, "order-1", 0, []NewEvent{event(id1)}))

		err := s.Append(ctx, "order-2", 0, []NewEvent{event(id2), event(id1)})

		requireDuplicate(t, err, 1, id1)
		stream, err := s.ReadStream(ctx, "order-2", 1, 0)
		require.NoError(t, err)
		assert.Empty(t, stream)
		category, err := s.ReadCategory(ctx, "order", 0, 0)
		require.NoError(t, err)
		require.Len(t, category, 1)
		assert.Equal(t, "order-1", category[0].Stream)
	})

	t.Run("a batch with another spelling of an ID the stream holds is refused and nothing is written", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.Append(ctx, "order-1", 0, []NewEvent{event("a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11")}))

		err := s.Append(ctx, "order-1", 1, []NewEvent{event(id2), event("A0EEBC99-9C0B-4EF8-BB6D-6BB9BD380A11")})

		requireDuplicate(t, err, 1, "A0EEBC99-9C0B-4EF8-BB6D-6BB9BD380A11")
		got, err := s.ReadStream(ctx, "order-1", 1, 0)
		require.NoError(t, err)
		require.Len(t, got, 1)
	})

	t.Run("two spellings of one ID within one batch refuse the whole batch", func(t *testing.T) {
		s := newStore(t)

		err := s.Append(ctx, "order-1", 0, []NewEvent{
			event("a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11"), event("{a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11}"),
		})

		requireDuplicate(t, err, 1, "{a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11}")
		got, err := s.ReadStream(ctx, "order-1", 1, 0)
		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("a reused ID within one batch refuses the whole batch", func(t *testing.T) {
		s := newStore(t)

		err := s.Append(ctx, "order-1", 0, []NewEvent{event(id1), event(id2), event(id1)})

		requireDuplicate(t, err, 2, id1)
		got, err := s.ReadStream(ctx, "order-1", 1, 0)
		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("an append at expected version -1 with an ID the store holds is refused before its context expires", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.Append(ctx, "order-1", 0, []NewEvent{event(id1)}))
		bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()

		err := s.Append(bounded, "order-1", -1, []NewEvent{event(id1)})

		requireDuplicate(t, err, 0, id1)
		require.NoError(t, bounded.Err(), "the append returned %v", err)
		got, err := s.ReadStream(ctx, "order-1", 1, 0)
		require.NoError(t, err)
		require.Len(t, got, 1)
	})
}

func TestMemoryEventStore_DuplicateEventIDs(t *testing.T) {
	testDuplicateEventIDs(t, func(*testing.T) EventStore { return NewMemoryEventStore() })
}

func TestPostgresEventStore_DuplicateEventIDs(t *testing.T) {
	testDuplicateEventIDs(t, func(t *testing.T) EventStore { return newTestPostgresStore(t) })
}

// testByteIsolation checks that an EventStore keeps its own copy of Payload
// and Metadata bytes.
func testByteIsolation(t *testing.T, newStore func(t *testing.T) EventStore) {
	ctx := context.Background()
	appendOne := func(t *testing.T, s EventStore) {
		t.Helper()
		require.NoError(t, s.Append(ctx, "order-1", 0, []NewEvent{{
			ID: "00000000-0000-0000-0000-000000000001", Type: "OrderPlaced",
			Payload: json.RawMessage(`{}`), Metadata: json.RawMessage(`{"a":1}`),
		}}))
	}

	t.Run("the caller's slices do not share bytes with the store", func(t *testing.T) {
		s := newStore(t)
		payload := json.RawMessage(`{}`)
		metadata := json.RawMessage(`{"a":1}`)
		require.NoError(t, s.Append(ctx, "order-1", 0, []NewEvent{{
			ID: "00000000-0000-0000-0000-000000000001", Type: "OrderPlaced",
			Payload: payload, Metadata: metadata,
		}}))

		payload[0] = 'X'
		metadata[0] = 'X'
		got, err := s.ReadLastEvent(ctx, "order-1")

		require.NoError(t, err)
		require.NotNil(t, got)
		assert.JSONEq(t, `{}`, string(got.Payload))
		assert.JSONEq(t, `{"a":1}`, string(got.Metadata))
	})

	t.Run("events from ReadStream do not share bytes with the store", func(t *testing.T) {
		s := newStore(t)
		appendOne(t, s)
		first, err := s.ReadStream(ctx, "order-1", 1, 0)
		require.NoError(t, err)
		require.Len(t, first, 1)

		first[0].Payload[0] = 'X'
		first[0].Metadata[0] = 'X'
		again, err := s.ReadStream(ctx, "order-1", 1, 0)

		require.NoError(t, err)
		require.Len(t, again, 1)
		assert.JSONEq(t, `{}`, string(again[0].Payload))
		assert.JSONEq(t, `{"a":1}`, string(again[0].Metadata))
	})

	t.Run("events from ReadCategory do not share bytes with the store", func(t *testing.T) {
		s := newStore(t)
		appendOne(t, s)
		first, err := s.ReadCategory(ctx, "order", 0, 0)
		require.NoError(t, err)
		require.Len(t, first, 1)

		first[0].Payload[0] = 'X'
		first[0].Metadata[0] = 'X'
		again, err := s.ReadCategory(ctx, "order", 0, 0)

		require.NoError(t, err)
		require.Len(t, again, 1)
		assert.JSONEq(t, `{}`, string(again[0].Payload))
		assert.JSONEq(t, `{"a":1}`, string(again[0].Metadata))
	})
}

func TestMemoryEventStore_ByteIsolation(t *testing.T) {
	testByteIsolation(t, func(*testing.T) EventStore { return NewMemoryEventStore() })
}

func TestPostgresEventStore_ByteIsolation(t *testing.T) {
	testByteIsolation(t, func(t *testing.T) EventStore { return newTestPostgresStore(t) })
}

// testEventIDForms checks which spellings of an event ID an EventStore
// accepts, and the form it reads them back in.
func testEventIDForms(t *testing.T, newStore func(t *testing.T) EventStore) {
	ctx := context.Background()
	const canonical = "a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11"
	appendID := func(s EventStore, id string) error {
		return s.Append(ctx, "order-1", 0, []NewEvent{{ID: id, Type: "OrderPlaced", Payload: json.RawMessage(`{}`)}})
	}

	accepted := []string{
		"a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11",
		"A0EEBC99-9C0B-4EF8-BB6D-6BB9BD380A11",
		"{a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11}",
		"a0eebc999c0b4ef8bb6d6bb9bd380a11",
		"a0ee-bc99-9c0b-4ef8-bb6d-6bb9-bd38-0a11",
		"a0eebc99-9c0b4ef8-bb6d6bb9-bd380a11",
		"{a0eebc999c0b4ef8bb6d6bb9bd380a11}",
	}
	for _, id := range accepted {
		t.Run("accepts "+id, func(t *testing.T) {
			s := newStore(t)

			require.NoError(t, appendID(s, id))

			got, err := s.ReadStream(ctx, "order-1", 1, 0)
			require.NoError(t, err)
			require.Len(t, got, 1)
			assert.Equal(t, canonical, got[0].ID)
		})
	}

	refused := []string{
		"evt-1",
		"urn:uuid:a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11",
		"a0eebc99x9c0bx4ef8xbb6dx6bb9bd380a11",
		" a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11",
		"{a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11",
		"a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11}",
		"a0eebc99--9c0b-4ef8-bb6d-6bb9bd380a11",
		"a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11-",
		"a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a1",
		"a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11a",
		"a0-eebc99-9c0b-4ef8-bb6d-6bb9bd380a11",
	}
	for _, id := range refused {
		t.Run("refuses "+id, func(t *testing.T) {
			s := newStore(t)

			require.Error(t, appendID(s, id))

			got, err := s.ReadStream(ctx, "order-1", 1, 0)
			require.NoError(t, err)
			assert.Empty(t, got)
		})
	}

	t.Run("a version conflict is reported ahead of an ID that does not parse", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, appendID(s, canonical))

		err := appendID(s, "evt-2")

		var ce *ConcurrencyError
		require.ErrorAs(t, err, &ce)
	})

	t.Run("a missing Type later in the batch is reported ahead of an ID that does not parse", func(t *testing.T) {
		s := newStore(t)

		err := s.Append(ctx, "order-1", 0, []NewEvent{
			{ID: "evt-1", Type: "OrderPlaced", Payload: json.RawMessage(`{}`)},
			{ID: canonical, Payload: json.RawMessage(`{}`)},
		})

		require.ErrorContains(t, err, "event at index 1 has empty Type")
	})
}

func TestMemoryEventStore_EventIDForms(t *testing.T) {
	testEventIDForms(t, func(*testing.T) EventStore { return NewMemoryEventStore() })
}

func TestPostgresEventStore_EventIDForms(t *testing.T) {
	testEventIDForms(t, func(t *testing.T) EventStore { return newTestPostgresStore(t) })
}

// testAppendAndRead checks what an EventStore stores on append and returns on read.
func testAppendAndRead(t *testing.T, newStore func(t *testing.T) EventStore) {
	ctx := context.Background()

	t.Run("one event reads back with the fields the store assigns", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.Append(ctx, "order-abc", 0, []NewEvent{{
			ID: "00000000-0000-0000-0000-000000000001", Type: "OrderCompleted",
			Payload: json.RawMessage(`{"order_id":"abc"}`),
		}}))

		got, err := s.ReadStream(ctx, "order-abc", 1, 0)

		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, "00000000-0000-0000-0000-000000000001", got[0].ID)
		assert.Equal(t, "order-abc", got[0].Stream)
		assert.Equal(t, "OrderCompleted", got[0].Type)
		assert.Equal(t, int64(1), got[0].Version)
		assert.Positive(t, got[0].GlobalPosition)
		assert.JSONEq(t, `{"order_id":"abc"}`, string(got[0].Payload))
		assert.False(t, got[0].Timestamp.IsZero())
	})

	t.Run("several events in one append get consecutive versions and increasing positions", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.Append(ctx, "order-abc", 0, []NewEvent{
			{ID: "00000000-0000-0000-0000-000000000001", Type: "OrderCreated", Payload: json.RawMessage(`{}`)},
			{ID: "00000000-0000-0000-0000-000000000002", Type: "OrderCompleted", Payload: json.RawMessage(`{}`)},
		}))

		got, err := s.ReadStream(ctx, "order-abc", 1, 0)

		require.NoError(t, err)
		require.Len(t, got, 2)
		assert.Equal(t, int64(1), got[0].Version)
		assert.Equal(t, int64(2), got[1].Version)
		assert.Positive(t, got[0].GlobalPosition)
		assert.Greater(t, got[1].GlobalPosition, got[0].GlobalPosition)
	})

	t.Run("metadata reads back", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.Append(ctx, "order-abc", 0, []NewEvent{{
			ID: "00000000-0000-0000-0000-000000000001", Type: "OrderCompleted",
			Payload: json.RawMessage(`{}`), Metadata: json.RawMessage(`{"actor":"user-123"}`),
		}}))

		got, err := s.ReadStream(ctx, "order-abc", 1, 0)

		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.JSONEq(t, `{"actor":"user-123"}`, string(got[0].Metadata))
	})

	t.Run("nil metadata reads back as nil", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.Append(ctx, "order-abc", 0, []NewEvent{{
			ID: "00000000-0000-0000-0000-000000000001", Type: "OrderCompleted", Payload: json.RawMessage(`{}`),
		}}))

		got, err := s.ReadStream(ctx, "order-abc", 1, 0)

		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Nil(t, got[0].Metadata)
	})

	t.Run("a payload reads back equal as JSON, not byte for byte", func(t *testing.T) {
		for _, raw := range []string{`{"a":1,"a":2}`, `1E+2`} {
			t.Run(fmt.Sprintf("%q", raw), func(t *testing.T) {
				s := newStore(t)
				require.NoError(t, s.Append(ctx, "order-abc", 0, []NewEvent{{
					ID: "00000000-0000-0000-0000-000000000001", Type: "OrderCreated",
					Payload: json.RawMessage(raw), Metadata: json.RawMessage(raw),
				}}))

				got, err := s.ReadStream(ctx, "order-abc", 1, 0)

				require.NoError(t, err)
				require.Len(t, got, 1)
				assert.JSONEq(t, raw, string(got[0].Payload))
				assert.JSONEq(t, raw, string(got[0].Metadata))
			})
		}
	})
}

func TestMemoryEventStore_AppendAndRead(t *testing.T) {
	testAppendAndRead(t, func(*testing.T) EventStore { return NewMemoryEventStore() })
}

func TestPostgresEventStore_AppendAndRead(t *testing.T) {
	testAppendAndRead(t, func(t *testing.T) EventStore { return newTestPostgresStore(t) })
}

// testOptimisticConcurrency checks an EventStore's expected-version rules.
func testOptimisticConcurrency(t *testing.T, newStore func(t *testing.T) EventStore) {
	ctx := context.Background()
	event := func(id, typ string) []NewEvent {
		return []NewEvent{{ID: id, Type: typ, Payload: json.RawMessage(`{}`)}}
	}

	t.Run("a stale expected version is refused with its versions", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.Append(ctx, "order-abc", 0, event("00000000-0000-0000-0000-000000000001", "OrderCreated")))

		err := s.Append(ctx, "order-abc", 0, event("00000000-0000-0000-0000-000000000002", "OrderCompleted"))

		var concErr *ConcurrencyError
		require.ErrorAs(t, err, &concErr)
		assert.Equal(t, "order-abc", concErr.Stream)
		assert.Equal(t, int64(0), concErr.ExpectedVersion)
		assert.Equal(t, int64(1), concErr.ActualVersion)
	})

	t.Run("a refused append leaves the stream unchanged", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.Append(ctx, "order-abc", 0, event("00000000-0000-0000-0000-000000000001", "OrderCreated")))
		var concErr *ConcurrencyError
		require.ErrorAs(t, s.Append(ctx, "order-abc", 0, event("00000000-0000-0000-0000-000000000002", "OrderCompleted")), &concErr)

		got, err := s.ReadStream(ctx, "order-abc", 1, 0)

		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, "00000000-0000-0000-0000-000000000001", got[0].ID)
	})

	t.Run("expected version 0 creates a new stream", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.Append(ctx, "order-new", 0, event("00000000-0000-0000-0000-000000000001", "OrderCreated")))

		got, err := s.ReadStream(ctx, "order-new", 1, 0)

		require.NoError(t, err)
		assert.Len(t, got, 1)
	})

	t.Run("the current version as expected version appends", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.Append(ctx, "order-abc", 0, event("00000000-0000-0000-0000-000000000001", "OrderCreated")))
		require.NoError(t, s.Append(ctx, "order-abc", 1, event("00000000-0000-0000-0000-000000000002", "OrderCompleted")))

		got, err := s.ReadStream(ctx, "order-abc", 1, 0)

		require.NoError(t, err)
		assert.Len(t, got, 2)
	})

	t.Run("expected version -1 skips the check", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.Append(ctx, "order-abc", 0, event("00000000-0000-0000-0000-000000000001", "OrderCreated")))
		require.NoError(t, s.Append(ctx, "order-abc", -1, event("00000000-0000-0000-0000-000000000002", "OrderCompleted")))

		got, err := s.ReadStream(ctx, "order-abc", 1, 0)

		require.NoError(t, err)
		assert.Len(t, got, 2)
	})

	t.Run("versions count per stream", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.Append(ctx, "order-abc", 0, []NewEvent{
			{ID: "00000000-0000-0000-0000-000000000001", Type: "OrderCreated", Payload: json.RawMessage(`{}`)},
			{ID: "00000000-0000-0000-0000-000000000002", Type: "OrderCompleted", Payload: json.RawMessage(`{}`)},
		}))
		require.NoError(t, s.Append(ctx, "order-def", 0, event("00000000-0000-0000-0000-000000000003", "OrderCreated")))

		abc, err := s.ReadStream(ctx, "order-abc", 1, 0)
		require.NoError(t, err)
		def, err := s.ReadStream(ctx, "order-def", 1, 0)
		require.NoError(t, err)

		require.Len(t, abc, 2)
		assert.Equal(t, int64(1), abc[0].Version)
		assert.Equal(t, int64(2), abc[1].Version)
		require.Len(t, def, 1)
		assert.Equal(t, int64(1), def[0].Version)
	})
}

func TestMemoryEventStore_OptimisticConcurrency(t *testing.T) {
	testOptimisticConcurrency(t, func(*testing.T) EventStore { return NewMemoryEventStore() })
}

func TestPostgresEventStore_OptimisticConcurrency(t *testing.T) {
	testOptimisticConcurrency(t, func(t *testing.T) EventStore { return newTestPostgresStore(t) })
}

// testReadStream checks what an EventStore's ReadStream returns.
func testReadStream(t *testing.T, newStore func(t *testing.T) EventStore) {
	ctx := context.Background()
	appendN := func(t *testing.T, s EventStore, n int) {
		t.Helper()
		events := make([]NewEvent, n)
		for i := range events {
			events[i] = NewEvent{
				ID:   fmt.Sprintf("00000000-0000-0000-0000-%012d", i+1),
				Type: "OrderStep", Payload: json.RawMessage(`{}`),
			}
		}
		require.NoError(t, s.Append(ctx, "order-abc", 0, events))
	}
	ids := func(events []Event) []string {
		out := make([]string, len(events))
		for i, e := range events {
			out[i] = e.ID
		}
		return out
	}

	t.Run("a stream with no events returns none", func(t *testing.T) {
		s := newStore(t)

		got, err := s.ReadStream(ctx, "nonexistent-stream", 1, 0)

		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("reading from a version returns that version onward", func(t *testing.T) {
		s := newStore(t)
		appendN(t, s, 3)

		got, err := s.ReadStream(ctx, "order-abc", 2, 0)

		require.NoError(t, err)
		require.Len(t, got, 2)
		assert.Equal(t, int64(2), got[0].Version)
		assert.Equal(t, int64(3), got[1].Version)
	})

	t.Run("reading from version 0 reads from version 1", func(t *testing.T) {
		s := newStore(t)
		appendN(t, s, 2)

		got, err := s.ReadStream(ctx, "order-abc", 0, 0)

		require.NoError(t, err)
		require.Len(t, got, 2)
		assert.Equal(t, int64(1), got[0].Version)
		assert.Equal(t, int64(2), got[1].Version)
	})

	t.Run("a limit returns the first events in version order", func(t *testing.T) {
		s := newStore(t)
		appendN(t, s, 5)

		got, err := s.ReadStream(ctx, "order-abc", 1, 3)

		require.NoError(t, err)
		assert.Equal(t, []string{
			"00000000-0000-0000-0000-000000000001",
			"00000000-0000-0000-0000-000000000002",
			"00000000-0000-0000-0000-000000000003",
		}, ids(got))
	})

	t.Run("an invalid stream name is refused", func(t *testing.T) {
		s := newStore(t)

		got, err := s.ReadStream(ctx, "nohyphen", 1, 0)

		require.ErrorIs(t, err, ErrInvalidStreamName)
		assert.Nil(t, got)
	})
}

func TestMemoryEventStore_ReadStream(t *testing.T) {
	testReadStream(t, func(*testing.T) EventStore { return NewMemoryEventStore() })
}

func TestPostgresEventStore_ReadStream(t *testing.T) {
	testReadStream(t, func(t *testing.T) EventStore { return newTestPostgresStore(t) })
}

// testCategoryReads checks what an EventStore's ReadCategory returns.
func testCategoryReads(t *testing.T, newStore func(t *testing.T) EventStore) {
	ctx := context.Background()
	appendTo := func(t *testing.T, s EventStore, stream, id string) {
		t.Helper()
		require.NoError(t, s.Append(ctx, stream, 0, []NewEvent{{
			ID: id, Type: "Created", Payload: json.RawMessage(`{}`),
		}}))
	}
	ids := func(events []Event) []string {
		out := make([]string, len(events))
		for i, e := range events {
			out[i] = e.ID
		}
		return out
	}
	requireIncreasing := func(t *testing.T, events []Event) {
		t.Helper()
		for i := range events {
			require.Positive(t, events[i].GlobalPosition, "event %d", i)
			if i > 0 {
				require.Greater(t, events[i].GlobalPosition, events[i-1].GlobalPosition, "event %d", i)
			}
		}
	}

	t.Run("a category returns its streams' events in append order", func(t *testing.T) {
		s := newStore(t)
		appendTo(t, s, "order-abc", "00000000-0000-0000-0000-000000000001")
		appendTo(t, s, "order-def", "00000000-0000-0000-0000-000000000002")
		appendTo(t, s, "autoship-xyz", "00000000-0000-0000-0000-000000000003")

		got, err := s.ReadCategory(ctx, "order", 0, 0)

		require.NoError(t, err)
		assert.Equal(t, []string{"00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000000002"}, ids(got))
		requireIncreasing(t, got)
	})

	t.Run("events from other categories between them keep the order", func(t *testing.T) {
		s := newStore(t)
		appendTo(t, s, "order-abc", "00000000-0000-0000-0000-000000000001")
		appendTo(t, s, "autoship-xyz", "00000000-0000-0000-0000-000000000002")
		appendTo(t, s, "order-def", "00000000-0000-0000-0000-000000000003")

		got, err := s.ReadCategory(ctx, "order", 0, 0)
		require.NoError(t, err)
		between, err := s.ReadCategory(ctx, "autoship", 0, 0)

		require.NoError(t, err)
		require.Equal(t, []string{"00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000000003"}, ids(got))
		requireIncreasing(t, got)
		require.Len(t, between, 1)
		assert.Greater(t, between[0].GlobalPosition, got[0].GlobalPosition)
		assert.Less(t, between[0].GlobalPosition, got[1].GlobalPosition)
	})

	t.Run("append order wins over stream and ID order", func(t *testing.T) {
		s := newStore(t)
		appendTo(t, s, "order-zzz", "00000000-0000-0000-0000-000000000009")
		appendTo(t, s, "order-aaa", "00000000-0000-0000-0000-000000000001")
		require.NoError(t, s.Append(ctx, "order-zzz", 1, []NewEvent{{
			ID: "00000000-0000-0000-0000-000000000005", Type: "Created", Payload: json.RawMessage(`{}`),
		}}))

		got, err := s.ReadCategory(ctx, "order", 0, 0)

		require.NoError(t, err)
		assert.Equal(t, []string{
			"00000000-0000-0000-0000-000000000009",
			"00000000-0000-0000-0000-000000000001",
			"00000000-0000-0000-0000-000000000005",
		}, ids(got))
		requireIncreasing(t, got)
	})

	t.Run("afterPosition returns only later events", func(t *testing.T) {
		s := newStore(t)
		appendTo(t, s, "order-abc", "00000000-0000-0000-0000-000000000001")
		appendTo(t, s, "order-def", "00000000-0000-0000-0000-000000000002")
		all, err := s.ReadCategory(ctx, "order", 0, 0)
		require.NoError(t, err)
		require.Len(t, all, 2)

		got, err := s.ReadCategory(ctx, "order", all[0].GlobalPosition, 0)

		require.NoError(t, err)
		assert.Equal(t, []string{"00000000-0000-0000-0000-000000000002"}, ids(got))
	})

	t.Run("an empty category returns none", func(t *testing.T) {
		s := newStore(t)

		fresh, err := s.ReadCategory(ctx, "nonexistent", 0, 0)
		require.NoError(t, err)
		assert.Empty(t, fresh)

		appendTo(t, s, "autoship-xyz", "00000000-0000-0000-0000-000000000001")
		got, err := s.ReadCategory(ctx, "nonexistent", 0, 0)

		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("the category is the part before the first hyphen", func(t *testing.T) {
		s := newStore(t)
		appendTo(t, s, "commission-period-2026-01", "00000000-0000-0000-0000-000000000001")
		appendTo(t, s, "order-abc", "00000000-0000-0000-0000-000000000002")
		appendTo(t, s, "commissionfee-1", "00000000-0000-0000-0000-000000000003")

		got, err := s.ReadCategory(ctx, "commission", 0, 0)

		require.NoError(t, err)
		assert.Equal(t, []string{"00000000-0000-0000-0000-000000000001"}, ids(got))

		hyphenated, err := s.ReadCategory(ctx, "commission-period", 0, 0)

		require.NoError(t, err)
		assert.Empty(t, hyphenated)
	})

	t.Run("a limit returns the first events in append order", func(t *testing.T) {
		s := newStore(t)
		appendTo(t, s, "autoship-xyz", "00000000-0000-0000-0000-000000000008")
		appendTo(t, s, "order-zzz", "00000000-0000-0000-0000-000000000009")
		appendTo(t, s, "order-aaa", "00000000-0000-0000-0000-000000000001")
		require.NoError(t, s.Append(ctx, "order-zzz", 1, []NewEvent{{
			ID: "00000000-0000-0000-0000-000000000005", Type: "Created", Payload: json.RawMessage(`{}`),
		}}))
		appendTo(t, s, "order-mmm", "00000000-0000-0000-0000-000000000003")

		got, err := s.ReadCategory(ctx, "order", 0, 3)

		require.NoError(t, err)
		assert.Equal(t, []string{
			"00000000-0000-0000-0000-000000000009",
			"00000000-0000-0000-0000-000000000001",
			"00000000-0000-0000-0000-000000000005",
		}, ids(got))
	})

	t.Run("a refused append between two appends keeps the order and afterPosition", func(t *testing.T) {
		s := newStore(t)
		appendTo(t, s, "order-abc", "00000000-0000-0000-0000-000000000001")
		refused := s.Append(ctx, "order-def", 0, []NewEvent{{
			ID: "00000000-0000-0000-0000-000000000001", Type: "Created", Payload: json.RawMessage(`{}`),
		}})
		require.Error(t, refused)
		var concErr *ConcurrencyError
		require.False(t, errors.As(refused, &concErr), "expected a duplicate ID refusal, got %v", refused)
		appendTo(t, s, "order-ghi", "00000000-0000-0000-0000-000000000002")

		got, err := s.ReadCategory(ctx, "order", 0, 0)
		require.NoError(t, err)
		require.Equal(t, []string{"00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000000002"}, ids(got))
		requireIncreasing(t, got)
		t.Logf("positions after a refused append: %d, %d", got[0].GlobalPosition, got[1].GlobalPosition)

		after, err := s.ReadCategory(ctx, "order", got[0].GlobalPosition, 0)

		require.NoError(t, err)
		assert.Equal(t, []string{"00000000-0000-0000-0000-000000000002"}, ids(after))
	})
}

func TestMemoryEventStore_CategoryReads(t *testing.T) {
	testCategoryReads(t, func(*testing.T) EventStore { return NewMemoryEventStore() })
}

func TestPostgresEventStore_CategoryReads(t *testing.T) {
	testCategoryReads(t, func(t *testing.T) EventStore { return newTestPostgresStore(t) })
}

// testAppendRefusals checks the inputs an EventStore's Append refuses before writing.
func testAppendRefusals(t *testing.T, newStore func(t *testing.T) EventStore) {
	ctx := context.Background()
	valid := []NewEvent{{ID: "00000000-0000-0000-0000-000000000001", Type: "OrderCreated", Payload: json.RawMessage(`{}`)}}

	t.Run("the unedited batch is accepted", func(t *testing.T) {
		s := newStore(t)

		require.NoError(t, s.Append(ctx, "order-abc", 0, valid))

		got, err := s.ReadStream(ctx, "order-abc", 1, 0)
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, "00000000-0000-0000-0000-000000000001", got[0].ID)
	})

	for _, stream := range []string{"", "singleton", "-abc", "order-"} {
		t.Run(fmt.Sprintf("stream name %q is refused", stream), func(t *testing.T) {
			s := newStore(t)

			err := s.Append(ctx, stream, 0, valid)

			require.ErrorIs(t, err, ErrInvalidStreamName)
		})
	}

	t.Run("an empty batch is refused", func(t *testing.T) {
		s := newStore(t)

		require.ErrorIs(t, s.Append(ctx, "order-abc", 0, []NewEvent{}), ErrEmptyAppend)
	})

	t.Run("a nil batch is refused", func(t *testing.T) {
		s := newStore(t)

		require.ErrorIs(t, s.Append(ctx, "order-abc", 0, nil), ErrEmptyAppend)
	})

	for _, tc := range []struct {
		name  string
		event NewEvent
		want  string
	}{
		{"an empty ID", NewEvent{ID: "", Type: "OrderCreated", Payload: json.RawMessage(`{}`)}, "empty ID"},
		{"an empty Type", NewEvent{ID: "00000000-0000-0000-0000-000000000001", Type: "", Payload: json.RawMessage(`{}`)}, "empty Type"},
		{"a nil Payload", NewEvent{ID: "00000000-0000-0000-0000-000000000001", Type: "OrderCreated"}, "nil Payload"},
	} {
		t.Run(tc.name+" is refused", func(t *testing.T) {
			s := newStore(t)

			err := s.Append(ctx, "order-abc", 0, []NewEvent{tc.event})

			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
			got, err := s.ReadStream(ctx, "order-abc", 1, 0)
			require.NoError(t, err)
			assert.Empty(t, got)
		})
	}

	t.Run("a later event's refusal names it and writes nothing", func(t *testing.T) {
		s := newStore(t)

		err := s.Append(ctx, "order-abc", 0, []NewEvent{
			{ID: "00000000-0000-0000-0000-000000000001", Type: "OrderCreated", Payload: json.RawMessage(`{}`)},
			{ID: "00000000-0000-0000-0000-000000000002", Type: "", Payload: json.RawMessage(`{}`)},
		})

		require.ErrorContains(t, err, "index 1 has empty Type")
		got, err := s.ReadStream(ctx, "order-abc", 1, 0)
		require.NoError(t, err)
		assert.Empty(t, got)
	})
}

// unstorableEvent is one Append input the event store must refuse.
type unstorableEvent struct {
	name   string
	stream string
	event  NewEvent
	want   string
}

// unstorableEvents returns the Append inputs the event store must refuse.
func unstorableEvents() []unstorableEvent {
	const id = "00000000-0000-0000-0000-000000000001"
	event := func(typ, payload string) NewEvent {
		return NewEvent{ID: id, Type: typ, Payload: json.RawMessage(payload)}
	}
	withMetadata := func(metadata json.RawMessage) NewEvent {
		return NewEvent{ID: id, Type: "OrderCreated", Payload: json.RawMessage(`{}`), Metadata: metadata}
	}
	return []unstorableEvent{
		{"a Payload that is not JSON", "order-abc", event("OrderCreated", `{`), "index 0 has Payload that encoding/json refused: unexpected end of JSON input (offset 1)"},
		{"an empty non-nil Payload", "order-abc", NewEvent{ID: id, Type: "OrderCreated", Payload: json.RawMessage{}}, "index 0 has Payload that is empty"},
		{"a Payload that is not UTF-8", "order-abc", event("OrderCreated", "{\"a\":\"\xff\"}"), "index 0 has Payload that is not valid UTF-8 at byte 6"},
		{"a NUL escape in a Payload value", "order-abc", event("OrderCreated", `{"a":"\u0000"}`), `index 0 has Payload that holds a \u0000 escape at byte 6`},
		{"a NUL escape in a Payload key", "order-abc", event("OrderCreated", `{"\u0000":1}`), `holds a \u0000 escape at byte 2`},
		{"a NUL escape after an escaped backslash", "order-abc", event("OrderCreated", `{"a":"\\\u0000"}`), `holds a \u0000 escape at byte 8`},
		{"a NUL escape inside a longer string", "order-abc", event("OrderCreated", `{"a":"x\u0000y"}`), `holds a \u0000 escape at byte 7`},
		{"a lone high surrogate", "order-abc", event("OrderCreated", `{"a":"\ud800"}`), "index 0 has Payload that holds an unpaired surrogate escape at byte 6"},
		{"a high surrogate before plain text", "order-abc", event("OrderCreated", `{"a":"\ud800x"}`), "holds an unpaired surrogate escape at byte 6"},
		{"two high surrogates", "order-abc", event("OrderCreated", `{"a":"\ud800\ud800"}`), "holds an unpaired surrogate escape at byte 6"},
		{"a lone low surrogate", "order-abc", event("OrderCreated", `{"a":"\udc00"}`), "holds an unpaired surrogate escape at byte 6"},
		{"an uppercase lone low surrogate", "order-abc", event("OrderCreated", `{"a":"\uDC00"}`), "holds an unpaired surrogate escape at byte 6"},
		{"a surrogate pair in the wrong order", "order-abc", event("OrderCreated", `{"a":"\ude00\ud83d"}`), "holds an unpaired surrogate escape at byte 6"},
		{"a Metadata that is not JSON", "order-abc", withMetadata(json.RawMessage(`{`)), "index 0 has Metadata that encoding/json refused: unexpected end of JSON input (offset 1)"},
		{"an empty non-nil Metadata", "order-abc", withMetadata(json.RawMessage{}), "index 0 has Metadata that is empty"},
		{"a Metadata that is not UTF-8", "order-abc", withMetadata(json.RawMessage("{\"a\":\"\xff\"}")), "index 0 has Metadata that is not valid UTF-8 at byte 6"},
		{"an unpaired surrogate in Metadata", "order-abc", withMetadata(json.RawMessage(`{"a":"\ud800"}`)), "index 0 has Metadata that holds an unpaired surrogate escape at byte 6"},
		{"a NUL escape in Metadata", "order-abc", withMetadata(json.RawMessage(`{"a":"\u0000"}`)), `index 0 has Metadata that holds a \u0000 escape at byte 6`},
		{"a NUL in Type", "order-abc", event("Order\x00Created", `{}`), `index 0 has Type "Order\x00Created", which holds a NUL byte`},
		{"a Type that is not UTF-8", "order-abc", event("Order\xffCreated", `{}`), `index 0 has Type "Order\xffCreated", which is not valid UTF-8`},
		{"a NUL in the stream name", "order-a\x00b", event("OrderCreated", `{}`), `invalid stream name: "order-a\x00b" holds a NUL byte`},
		{"a stream name that is not UTF-8", "order-a\xffb", event("OrderCreated", `{}`), `invalid stream name: "order-a\xffb" is not valid UTF-8`},
	}
}

// unstorableClaimKeys returns inputs whose claim key is not text Postgres can store.
func unstorableClaimKeys() []unstorableEvent {
	return []unstorableEvent{
		{"a NUL in ClaimKey", "order-abc", claimEvent("structure:\x00"), `index 0 has ClaimKey "structure:\x00", which holds a NUL byte`},
		{"a ClaimKey that is not UTF-8", "order-abc", claimEvent("structure:\xff"), `index 0 has ClaimKey "structure:\xff", which is not valid UTF-8`},
	}
}

// unstorableNumbers returns Append inputs holding a number on the far side of a Postgres numeric limit.
func unstorableNumbers() []unstorableEvent {
	const id = "00000000-0000-0000-0000-000000000001"
	payload := func(number string) NewEvent {
		return NewEvent{ID: id, Type: "OrderCreated", Payload: json.RawMessage(`{"a":` + number + `}`)}
	}
	const (
		lead     = "index 0 has Payload that holds a number at byte 5 whose first significant digit is at 10^"
		scale    = "index 0 has Payload that holds a number at byte 5 with "
		scaleEnd = " digits after the decimal point once its exponent is applied, over 16383"
		exponent = "index 0 has Payload that holds a number at byte 5 whose exponent is beyond 1073741823 in absolute value"
	)
	return []unstorableEvent{
		{"a number at 10^131072", "order-abc", payload(`1e131072`), lead + "131072, over 10^131071"},
		{"a two-digit mantissa that reaches 10^131072", "order-abc", payload(`10e131071`), lead + "131072, over 10^131071"},
		{"a 131073-digit integer", "order-abc", payload(`1` + strings.Repeat("0", 131072)), lead + "131072, over 10^131071"},
		{"a number at 10^1000000", "order-abc", payload(`1e1000000`), lead + "1000000, over 10^131071"},
		{"a negative number with an uppercase E at 10^131072", "order-abc", payload(`-1E131072`), lead + "131072, over 10^131071"},
		{"a number with scale 16384", "order-abc", payload(`1e-16384`), scale + "16384" + scaleEnd},
		{"a negative number with an uppercase E and scale 16384", "order-abc", payload(`-1E-16384`), scale + "16384" + scaleEnd},
		{"a fraction digit that takes the scale to 16384", "order-abc", payload(`1.5e-16383`), scale + "16384" + scaleEnd},
		{"a trailing zero that takes the scale to 16384", "order-abc", payload(`10e-16384`), scale + "16384" + scaleEnd},
		{"a zero with scale 16384", "order-abc", payload(`0e-16384`), scale + "16384" + scaleEnd},
		{"16384 written fraction digits", "order-abc", payload(`1.` + strings.Repeat("0", 16384)), scale + "16384" + scaleEnd},
		{"a positive exponent that leaves 16384 fraction digits", "order-abc", payload(`1.` + strings.Repeat("0", 16385) + `e1`), scale + "16384" + scaleEnd},
		{"a number at 10^-1000000", "order-abc", payload(`1e-1000000`), scale + "1000000" + scaleEnd},
		{"a zero with exponent 1073741824", "order-abc", payload(`0e1073741824`), exponent},
		{"a 20-digit positive exponent", "order-abc", payload(`1e99999999999999999999`), exponent},
		{"a 20-digit negative exponent", "order-abc", payload(`1e-99999999999999999999`), exponent},
		{"an exponent past the limit behind leading zeros", "order-abc", payload(`1e0000000000000000001073741824`), exponent},
		{"a number past 10^131071 after a string of digits and inside an array", "order-abc",
			NewEvent{ID: id, Type: "OrderCreated", Payload: json.RawMessage(`{"s":"1e131072","a":[1,1e131072]}`)},
			"index 0 has Payload that holds a number at byte 23 whose first significant digit is at 10^131072, over 10^131071"},
		{"a Metadata number at 10^131072", "order-abc",
			NewEvent{ID: id, Type: "OrderCreated", Payload: json.RawMessage(`{}`), Metadata: json.RawMessage(`{"a":1e131072}`)},
			"index 0 has Metadata that holds a number at byte 5 whose first significant digit is at 10^131072, over 10^131071"},
	}
}

// testUnstorableEvents checks that Append refuses each listed input and writes nothing.
func testUnstorableEvents(t *testing.T, newStore func(t *testing.T) EventStore) {
	ctx := context.Background()
	const id = "00000000-0000-0000-0000-000000000001"
	t.Run("the unedited event is accepted and written", func(t *testing.T) {
		s := newStore(t)

		require.NoError(t, s.Append(ctx, "order-abc", 0, []NewEvent{{ID: id, Type: "OrderCreated", Payload: json.RawMessage(`{}`)}}))

		got, err := s.ReadCategory(ctx, "order", 0, 0)
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, "order-abc", got[0].Stream)
		assert.Equal(t, "OrderCreated", got[0].Type)
	})
	deep := strings.Repeat("[", 10001) + strings.Repeat("]", 10001)
	cases := append(append(unstorableEvents(), unstorableNumbers()...), unstorableEvent{
		"JSON nested past encoding/json's depth limit", "order-abc",
		NewEvent{ID: id, Type: "OrderCreated", Payload: json.RawMessage(deep)},
		"index 0 has Payload that encoding/json refused: exceeded max depth (offset 10001)",
	}, unstorableEvent{
		"a ClaimKey over the limit", "order-abc", claimEvent(strings.Repeat("k", 256)),
		"which is 256 bytes, over the limit of 255",
	})
	cases = append(cases, unstorableClaimKeys()...)
	for _, tc := range cases {
		t.Run(tc.name+" is refused and writes nothing", func(t *testing.T) {
			s := newStore(t)

			err := s.Append(ctx, tc.stream, 0, []NewEvent{tc.event})

			require.ErrorContains(t, err, tc.want)
			if tc.stream == "order-abc" {
				assert.ErrorIs(t, err, ErrInvalidEvent)
			} else {
				assert.NotErrorIs(t, err, ErrInvalidEvent)
			}
			got, err := s.ReadCategory(ctx, "order", 0, 0)
			require.NoError(t, err)
			assert.Empty(t, got)
		})
	}
}

func TestMemoryEventStore_UnstorableEvents(t *testing.T) {
	testUnstorableEvents(t, func(*testing.T) EventStore { return NewMemoryEventStore() })
}

func TestPostgresEventStore_UnstorableEvents(t *testing.T) {
	testUnstorableEvents(t, func(t *testing.T) EventStore { return newTestPostgresStore(t) })
}

// testStorableEvents checks that Append accepts each listed value as Payload and Metadata.
func testStorableEvents(t *testing.T, newStore func(t *testing.T) EventStore) {
	ctx := context.Background()
	for _, raw := range []string{
		`1`, `"x"`, `null`, `true`, ` {} `, "\t[1,{\"a\":[]}]\n", `-0`,
		`{"a":"\\u0000"}`,
		`{"a":"\\\\u0000"}`,
		`{"a":"\u0001"}`,
		`{"a":"\u00e9"}`,
		`{"a":"\ud83d` + `\ude00"}`,
		`{"a":"\uD83D` + `\uDE00"}`,
	} {
		t.Run(fmt.Sprintf("%q is accepted as Payload and Metadata", raw), func(t *testing.T) {
			s := newStore(t)

			require.NoError(t, s.Append(ctx, "order-abc", 0, []NewEvent{{
				ID: "00000000-0000-0000-0000-000000000001", Type: "OrderCreated",
				Payload: json.RawMessage(raw), Metadata: json.RawMessage(raw),
			}}))

			got, err := s.ReadStream(ctx, "order-abc", 1, 0)
			require.NoError(t, err)
			require.Len(t, got, 1)
			assert.JSONEq(t, raw, string(got[0].Payload))
			assert.JSONEq(t, raw, string(got[0].Metadata))
		})
	}
}

func TestMemoryEventStore_StorableEvents(t *testing.T) {
	testStorableEvents(t, func(*testing.T) EventStore { return NewMemoryEventStore() })
}

func TestPostgresEventStore_StorableEvents(t *testing.T) {
	testStorableEvents(t, func(t *testing.T) EventStore { return newTestPostgresStore(t) })
}

// testSizeCap holds both EventStore twins to the Payload and Metadata size cap.
func testSizeCap(t *testing.T, newStore func(t *testing.T) EventStore) {
	ctx := context.Background()
	const id = "00000000-0000-0000-0000-000000000001"
	quoted := func(n int) json.RawMessage {
		return json.RawMessage(`"` + strings.Repeat("a", n-2) + `"`)
	}
	refusals := []struct {
		name  string
		event NewEvent
		want  string
	}{
		{"a Payload one byte over the cap",
			NewEvent{ID: id, Type: "OrderCreated", Payload: quoted(33554433)},
			"index 0 has Payload of 33554433 bytes, over the limit of 33554432"},
		{"a Metadata one byte over the cap",
			NewEvent{ID: id, Type: "OrderCreated", Payload: json.RawMessage(`{}`), Metadata: quoted(33554433)},
			"index 0 has Metadata of 33554433 bytes, over the limit of 33554432"},
		{"an oversized Payload that is not JSON",
			NewEvent{ID: id, Type: "OrderCreated", Payload: json.RawMessage(strings.Repeat("[", 33554433))},
			"index 0 has Payload of 33554433 bytes, over the limit of 33554432"},
		{"an oversized Metadata that is not JSON",
			NewEvent{ID: id, Type: "OrderCreated", Payload: json.RawMessage(`{}`), Metadata: json.RawMessage(strings.Repeat("[", 33554433))},
			"index 0 has Metadata of 33554433 bytes, over the limit of 33554432"},
	}
	for _, tc := range refusals {
		t.Run(tc.name+" is refused and writes nothing", func(t *testing.T) {
			s := newStore(t)

			err := s.Append(ctx, "order-abc", 0, []NewEvent{tc.event})

			require.ErrorContains(t, err, tc.want)
			assert.ErrorIs(t, err, ErrInvalidEvent)
			got, err := s.ReadStream(ctx, "order-abc", 1, 0)
			require.NoError(t, err)
			assert.Empty(t, got)
		})
	}
	t.Run("a Payload of exactly the cap is stored and reads back equal as JSON", func(t *testing.T) {
		s := newStore(t)
		raw := quoted(33554432)

		require.NoError(t, s.Append(ctx, "order-abc", 0, []NewEvent{{ID: id, Type: "OrderCreated", Payload: raw}}))

		got, err := s.ReadStream(ctx, "order-abc", 1, 0)
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.JSONEq(t, string(raw), string(got[0].Payload))
	})
	t.Run("a Metadata of exactly the cap is stored and reads back equal as JSON", func(t *testing.T) {
		s := newStore(t)
		raw := quoted(33554432)

		require.NoError(t, s.Append(ctx, "order-abc", 0, []NewEvent{{
			ID: id, Type: "OrderCreated", Payload: json.RawMessage(`{}`), Metadata: raw,
		}}))

		got, err := s.ReadStream(ctx, "order-abc", 1, 0)
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.JSONEq(t, string(raw), string(got[0].Metadata))
	})
}

func TestMemoryEventStore_SizeCap(t *testing.T) {
	testSizeCap(t, func(*testing.T) EventStore { return NewMemoryEventStore() })
}

func TestPostgresEventStore_SizeCap(t *testing.T) {
	testSizeCap(t, func(t *testing.T) EventStore { return newTestPostgresStore(t) })
}

// repeatedNumbers returns a JSON array of n copies of the number literal lit, followed by the literals in tail.
func repeatedNumbers(lit string, n int, tail ...string) json.RawMessage {
	items := slices.Repeat([]string{lit}, n)
	return json.RawMessage("[" + strings.Join(append(items, tail...), ",") + "]")
}

// requireRepeatedNumber checks that raw is an array of n numbers, each with the value of lit.
func requireRepeatedNumber(t *testing.T, raw json.RawMessage, lit string, n int) {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var got []json.Number
	require.NoError(t, dec.Decode(&got))
	require.Len(t, got, n)
	want := valueOf(t, lit)
	for i, number := range got {
		require.Equal(t, want, valueOf(t, string(number)), "element %d", i)
	}
}

// testDecimalTextLimit holds both EventStore twins to the limit on an event's numbers written as plain decimals.
func testDecimalTextLimit(t *testing.T, newStore func(t *testing.T) EventStore) {
	ctx := context.Background()
	const (
		id  = "00000000-0000-0000-0000-000000000001"
		big = `1e131071`
	)
	refusals := []struct {
		name  string
		event NewEvent
		want  string
	}{
		{"a Payload of 8192 numbers at 10^131071",
			NewEvent{ID: id, Type: "OrderCreated", Payload: repeatedNumbers(big, 8192)},
			"index 0 has numbers that take 1073741824 bytes written as plain decimals, Payload and Metadata together, over the limit of 67108864"},
		{"a Payload and a Metadata each under the limit and over it together",
			NewEvent{ID: id, Type: "OrderCreated", Payload: repeatedNumbers(big, 300), Metadata: repeatedNumbers(big, 300)},
			"index 0 has numbers that take 78643200 bytes written as plain decimals, Payload and Metadata together, over the limit of 67108864"},
		{"a Payload one byte over the limit",
			NewEvent{ID: id, Type: "OrderCreated", Payload: repeatedNumbers(big, 512, `1`)},
			"index 0 has numbers that take 67108865 bytes written as plain decimals, Payload and Metadata together, over the limit of 67108864"},
	}
	for _, tc := range refusals {
		t.Run(tc.name+" is refused and writes nothing", func(t *testing.T) {
			s := newStore(t)

			err := s.Append(ctx, "order-abc", 0, []NewEvent{tc.event})

			require.ErrorContains(t, err, tc.want)
			assert.ErrorIs(t, err, ErrInvalidEvent)
			got, err := s.ReadStream(ctx, "order-abc", 1, 0)
			require.NoError(t, err)
			assert.Empty(t, got)
		})
	}
	t.Run("a Payload exactly at the limit is stored and reads back with its values", func(t *testing.T) {
		s := newStore(t)

		require.NoError(t, s.Append(ctx, "order-abc", 0, []NewEvent{{ID: id, Type: "OrderCreated", Payload: repeatedNumbers(big, 512)}}))

		got, err := s.ReadStream(ctx, "order-abc", 1, 0)
		require.NoError(t, err)
		require.Len(t, got, 1)
		requireRepeatedNumber(t, got[0].Payload, big, 512)
	})
	t.Run("a Payload and a Metadata exactly at the limit together are stored and read back with their values", func(t *testing.T) {
		s := newStore(t)

		require.NoError(t, s.Append(ctx, "order-abc", 0, []NewEvent{{
			ID: id, Type: "OrderCreated", Payload: repeatedNumbers(big, 256), Metadata: repeatedNumbers(big, 256),
		}}))

		got, err := s.ReadStream(ctx, "order-abc", 1, 0)
		require.NoError(t, err)
		require.Len(t, got, 1)
		requireRepeatedNumber(t, got[0].Payload, big, 256)
		requireRepeatedNumber(t, got[0].Metadata, big, 256)
	})
}

func TestMemoryEventStore_DecimalTextLimit(t *testing.T) {
	testDecimalTextLimit(t, func(*testing.T) EventStore { return NewMemoryEventStore() })
}

func TestPostgresEventStore_DecimalTextLimit(t *testing.T) {
	testDecimalTextLimit(t, func(t *testing.T) EventStore { return newTestPostgresStore(t) })
}

// storableNumbers returns numbers on the near side of each Postgres numeric limit.
func storableNumbers() []string {
	return []string{
		`1e131071`,
		`9.999e131071`,
		`-9.999e131071`,
		`0.1e131072`,
		`1` + strings.Repeat("0", 131071),
		`1e00000000000000000000131071`,
		`1e-16383`,
		`-1e-16383`,
		`1.` + strings.Repeat("0", 16383),
		`0e-16383`,
		`0e1073741823`,
		`0e+1073741823`,
		`-0e1073741823`,
		`1.` + strings.Repeat("0", 16384) + `e1`,
		`0.1e-16382`,
	}
}

// decimalValue is a JSON number reduced to its sign, its significant digits and the power of ten of the first one.
type decimalValue struct {
	negative bool
	digits   string
	lead     int
}

// valueOf reduces the JSON number literal lit to a decimalValue.
func valueOf(t *testing.T, lit string) decimalValue {
	t.Helper()
	unsigned := strings.TrimPrefix(lit, "-")
	mantissa, exponent, hasExponent := strings.Cut(strings.ToLower(unsigned), "e")
	exp := 0
	if hasExponent {
		var err error
		exp, err = strconv.Atoi(exponent)
		require.NoError(t, err, "the exponent of %.40s", lit)
	}
	whole, fraction, _ := strings.Cut(mantissa, ".")
	all := whole + fraction
	significant := strings.TrimLeft(all, "0")
	if significant == "" {
		return decimalValue{digits: "0"}
	}
	return decimalValue{
		negative: unsigned != lit,
		digits:   strings.TrimRight(significant, "0"),
		lead:     len(whole) - 1 - (len(all) - len(significant)) + exp,
	}
}

// memberA returns the literal text of the number in member "a" of raw.
func memberA(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var v struct {
		A json.Number `json:"a"`
	}
	require.NoError(t, json.Unmarshal(raw, &v))
	return string(v.A)
}

// testStorableNumbers checks that Append stores each number on the near side of a numeric limit and reads back its value.
func testStorableNumbers(t *testing.T, newStore func(t *testing.T) EventStore) {
	ctx := context.Background()
	for _, lit := range storableNumbers() {
		name := lit
		if len(name) > 40 {
			name = fmt.Sprintf("%s... (%d bytes)", name[:12], len(name))
		}
		t.Run(name+" is stored and reads back with its value", func(t *testing.T) {
			s := newStore(t)
			raw := json.RawMessage(`{"a":` + lit + `}`)

			require.NoError(t, s.Append(ctx, "order-abc", 0, []NewEvent{{
				ID: "00000000-0000-0000-0000-000000000001", Type: "OrderCreated",
				Payload: raw, Metadata: raw,
			}}))

			got, err := s.ReadStream(ctx, "order-abc", 1, 0)
			require.NoError(t, err)
			require.Len(t, got, 1)
			want := valueOf(t, lit)
			assert.Equal(t, want, valueOf(t, memberA(t, got[0].Payload)))
			assert.Equal(t, want, valueOf(t, memberA(t, got[0].Metadata)))
		})
	}
}

func TestMemoryEventStore_StorableNumbers(t *testing.T) {
	testStorableNumbers(t, func(*testing.T) EventStore { return NewMemoryEventStore() })
}

func TestPostgresEventStore_StorableNumbers(t *testing.T) {
	testStorableNumbers(t, func(t *testing.T) EventStore { return newTestPostgresStore(t) })
}

// unstorableName is one stream name and one category the event store must refuse.
type unstorableName struct{ name, stream, category, want string }

// unstorableNames returns the names the event store must refuse.
func unstorableNames() []unstorableName {
	return []unstorableName{
		{"a NUL", "order-a\x00b", "ord\x00er", "holds a NUL byte"},
		{"invalid UTF-8", "order-a\xffb", "ord\xffer", "is not valid UTF-8"},
	}
}

// testUnstorableNames checks that Append and the reads refuse each listed name.
func testUnstorableNames(t *testing.T, newStore func(t *testing.T) EventStore) {
	ctx := context.Background()
	for _, tc := range unstorableNames() {
		t.Run("a stream name holding "+tc.name+" is refused by Append, ReadStream and ReadLastEvent", func(t *testing.T) {
			s := newStore(t)

			err := s.Append(ctx, tc.stream, 0, []NewEvent{{ID: "00000000-0000-0000-0000-000000000001", Type: "OrderCreated", Payload: json.RawMessage(`{}`)}})
			require.ErrorIs(t, err, ErrInvalidStreamName)
			require.ErrorContains(t, err, tc.want)
			_, err = s.ReadStream(ctx, tc.stream, 1, 0)
			require.ErrorIs(t, err, ErrInvalidStreamName)
			require.ErrorContains(t, err, tc.want)
			_, err = s.ReadLastEvent(ctx, tc.stream)
			require.ErrorIs(t, err, ErrInvalidStreamName)
			require.ErrorContains(t, err, tc.want)
		})
		t.Run("a category holding "+tc.name+" is refused by ReadCategory", func(t *testing.T) {
			s := newStore(t)

			_, err := s.ReadCategory(ctx, tc.category, 0, 0)

			require.ErrorContains(t, err, fmt.Sprintf("eventstore: category %q %s", tc.category, tc.want))
		})
	}
}

func TestMemoryEventStore_UnstorableNames(t *testing.T) {
	testUnstorableNames(t, func(*testing.T) EventStore { return NewMemoryEventStore() })
}

func TestPostgresEventStore_UnstorableNames(t *testing.T) {
	testUnstorableNames(t, func(t *testing.T) EventStore { return newTestPostgresStore(t) })
}

// testCancelledContext checks Append and the reads under a cancelled context,
// and that an invalid argument is reported first.
func testCancelledContext(t *testing.T, newStore func(t *testing.T) EventStore) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()

	t.Run("Append and the reads return context.Canceled and Append writes nothing", func(t *testing.T) {
		s := newStore(t)

		err := s.Append(cancelled, "order-abc", 0, []NewEvent{{ID: "00000000-0000-0000-0000-000000000001", Type: "OrderCreated", Payload: json.RawMessage(`{}`)}})
		assert.ErrorIs(t, err, context.Canceled, "Append")
		_, err = s.ReadStream(cancelled, "order-abc", 1, 0)
		assert.ErrorIs(t, err, context.Canceled, "ReadStream")
		_, err = s.ReadLastEvent(cancelled, "order-abc")
		assert.ErrorIs(t, err, context.Canceled, "ReadLastEvent")
		_, err = s.ReadEvent(cancelled, "00000000-0000-0000-0000-000000000001")
		assert.ErrorIs(t, err, context.Canceled, "ReadEvent")
		_, err = s.ReadCategory(cancelled, "order", 0, 0)
		assert.ErrorIs(t, err, context.Canceled, "ReadCategory")

		got, err := s.ReadCategory(context.Background(), "order", 0, 0)
		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("an invalid argument is reported ahead of the cancelled context", func(t *testing.T) {
		s := newStore(t)

		assert.ErrorIs(t, s.Append(cancelled, "order-abc", 0, nil), ErrEmptyAppend, "Append")
		assert.ErrorContains(t, s.Append(cancelled, "order-abc", 0, []NewEvent{{ID: "00000000-0000-0000-0000-000000000001", Type: "", Payload: json.RawMessage(`{}`)}}),
			"index 0 has empty Type", "Append with an invalid event")
		_, err := s.ReadStream(cancelled, "singleton", 1, 0)
		assert.ErrorIs(t, err, ErrInvalidStreamName, "ReadStream")
		_, err = s.ReadLastEvent(cancelled, "singleton")
		assert.ErrorIs(t, err, ErrInvalidStreamName, "ReadLastEvent")
		_, err = s.ReadEvent(cancelled, "nope")
		assert.EqualError(t, err, `eventstore: event ID "nope" does not parse as a UUID`, "ReadEvent")
		_, err = s.ReadCategory(cancelled, "ord\x00er", 0, 0)
		assert.ErrorContains(t, err, "eventstore: category", "ReadCategory")
		assert.NotErrorIs(t, err, context.Canceled, "ReadCategory")
	})
}

func TestMemoryEventStore_CancelledContext(t *testing.T) {
	testCancelledContext(t, func(*testing.T) EventStore { return NewMemoryEventStore() })
}

func TestPostgresEventStore_CancelledContext(t *testing.T) {
	testCancelledContext(t, func(t *testing.T) EventStore { return newTestPostgresStore(t) })
}

func TestMemoryEventStore_AppendRefusals(t *testing.T) {
	testAppendRefusals(t, func(*testing.T) EventStore { return NewMemoryEventStore() })
}

func TestPostgresEventStore_AppendRefusals(t *testing.T) {
	testAppendRefusals(t, func(t *testing.T) EventStore { return newTestPostgresStore(t) })
}

// testConcurrentUse checks that concurrent appends and reads lose no events.
func testConcurrentUse(t *testing.T, newStore func(t *testing.T) EventStore) {
	ctx := context.Background()
	const (
		numWriters     = 10
		eventsPerWrite = 5
	)
	s := newStore(t)
	submitted := make([][]string, numWriters)
	var allSubmitted []string
	for w := range numWriters {
		for i := range eventsPerWrite {
			id := fmt.Sprintf("00000000-0000-0000-%04d-%012d", w, i)
			submitted[w] = append(submitted[w], id)
			allSubmitted = append(allSubmitted, id)
		}
	}
	ids := func(events []Event) []string {
		out := make([]string, len(events))
		for i, e := range events {
			out[i] = e.ID
		}
		return out
	}

	const half = 2
	reachedHalf := make(chan struct{}, numWriters)
	release := make(chan struct{})
	releaseWriters := sync.OnceFunc(func() { close(release) })
	done := make(chan struct{})
	stopReaders := sync.OnceFunc(func() { close(done) })
	var writers, readers sync.WaitGroup
	// A failed require must still release and join every goroutine, or they
	// block on release or call t after the test returns.
	defer func() {
		releaseWriters()
		writers.Wait()
		stopReaders()
		readers.Wait()
	}()

	for w := range numWriters {
		writers.Add(1)
		go func() {
			defer writers.Done()
			signalled := false
			defer func() {
				if !signalled {
					reachedHalf <- struct{}{}
				}
			}()
			stream := fmt.Sprintf("stream-%d", w)
			for i, id := range submitted[w] {
				if i == half {
					signalled = true
					reachedHalf <- struct{}{}
					<-release
				}
				if !assert.NoError(t, s.Append(ctx, stream, -1, []NewEvent{{
					ID: id, Type: "TestEvent", Payload: json.RawMessage(`{}`),
				}})) {
					return
				}

				own, err := s.ReadStream(ctx, stream, 1, 0)
				assert.NoError(t, err)
				assert.Equal(t, submitted[w][:i+1], ids(own), "stream-%d after append %d", w, i)
				category, err := s.ReadCategory(ctx, "stream", 0, 0)
				assert.NoError(t, err)
				assert.Contains(t, ids(category), id, "stream-%d after append %d", w, i)
			}
		}()
	}

	for range numWriters {
		<-reachedHalf
	}
	var halfSubmitted []string
	for w := range numWriters {
		got, err := s.ReadStream(ctx, fmt.Sprintf("stream-%d", w), 1, 0)
		require.NoError(t, err)
		assert.Equal(t, submitted[w][:half], ids(got), "stream-%d at the halfway point", w)
		halfSubmitted = append(halfSubmitted, submitted[w][:half]...)
	}
	midway, err := s.ReadCategory(ctx, "stream", 0, 0)
	require.NoError(t, err)
	assert.ElementsMatch(t, halfSubmitted, ids(midway), "category at the halfway point")

	for r := range numWriters {
		readers.Add(1)
		go func() {
			defer readers.Done()
			stream := fmt.Sprintf("stream-%d", r)
			seen := half
			for n := 1; ; n++ {
				got, err := s.ReadStream(ctx, stream, 1, 0)
				assert.NoError(t, err)
				assert.GreaterOrEqual(t, len(got), seen, "stream-%d shrank between reads", r)
				seen = len(got)
				if n < eventsPerWrite {
					continue
				}
				select {
				case <-done:
					return
				default:
				}
			}
		}()
	}
	readers.Add(1)
	go func() {
		defer readers.Done()
		seen := numWriters * half
		for n := 1; ; n++ {
			got, err := s.ReadCategory(ctx, "stream", 0, 0)
			assert.NoError(t, err)
			assert.GreaterOrEqual(t, len(got), seen, "category shrank between reads")
			seen = len(got)
			if n < numWriters*eventsPerWrite {
				continue
			}
			select {
			case <-done:
				return
			default:
			}
		}
	}()
	releaseWriters()
	writers.Wait()
	stopReaders()
	readers.Wait()

	streamOf := make(map[string]string, len(allSubmitted))
	for w := range numWriters {
		stream := fmt.Sprintf("stream-%d", w)
		got, err := s.ReadStream(ctx, stream, 1, 0)
		require.NoError(t, err)
		assert.Equal(t, submitted[w], ids(got), "stream-%d", w)
		for _, id := range submitted[w] {
			streamOf[id] = stream
		}
	}
	all, err := s.ReadCategory(ctx, "stream", 0, 0)
	require.NoError(t, err)
	assert.ElementsMatch(t, allSubmitted, ids(all))
	for _, e := range all {
		assert.Equal(t, streamOf[e.ID], e.Stream, "event %s", e.ID)
	}
}

func TestMemoryEventStore_ConcurrentUse(t *testing.T) {
	testConcurrentUse(t, func(*testing.T) EventStore { return NewMemoryEventStore() })
}

func TestPostgresEventStore_ConcurrentUse(t *testing.T) {
	testConcurrentUse(t, func(t *testing.T) EventStore { return newTestPostgresStore(t) })
}

// testConcurrentUnconditionalAppends checks that concurrent appends at expected version -1 to one stream all land.
func testConcurrentUnconditionalAppends(t *testing.T, newStore func(t *testing.T) EventStore) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	const (
		numWriters       = 10
		appendsPerWriter = 5
		stream           = "contended-1"
	)
	type origin struct{ writer, seq int }
	s := newStore(t)
	idOf := func(w, i int) string { return fmt.Sprintf("00000000-0000-0000-%04d-%012d", w, i) }
	origins := make(map[string]origin, numWriters*appendsPerWriter)
	for w := range numWriters {
		for i := range appendsPerWriter {
			origins[idOf(w, i)] = origin{writer: w, seq: i}
		}
	}

	start := make(chan struct{})
	errs := make(chan error, numWriters*appendsPerWriter)
	var writers sync.WaitGroup
	for w := range numWriters {
		writers.Add(1)
		go func() {
			defer writers.Done()
			<-start
			for i := range appendsPerWriter {
				errs <- s.Append(ctx, stream, -1, []NewEvent{{ID: idOf(w, i), Type: "TestEvent", Payload: json.RawMessage(`{}`)}})
			}
		}()
	}
	close(start)
	writers.Wait()
	close(errs)
	var failed []error
	for err := range errs {
		if err != nil {
			failed = append(failed, err)
		}
	}
	require.Empty(t, failed, "errors returned by appends at expected version -1")

	got, err := s.ReadStream(ctx, stream, 1, 0)
	require.NoError(t, err)
	require.Len(t, got, numWriters*appendsPerWriter, "events in %s", stream)
	next := make([]int, numWriters)
	for i, e := range got {
		assert.Equal(t, int64(i+1), e.Version, "version of event %s at index %d", e.ID, i)
		o, ok := origins[e.ID]
		require.True(t, ok, "event %s at version %d was not submitted", e.ID, e.Version)
		assert.Equal(t, next[o.writer], o.seq, "writer %d's append at version %d", o.writer, e.Version)
		next[o.writer] = o.seq + 1
	}
}

func TestMemoryEventStore_ConcurrentUnconditionalAppends(t *testing.T) {
	testConcurrentUnconditionalAppends(t, func(*testing.T) EventStore { return NewMemoryEventStore() })
}

func TestPostgresEventStore_ConcurrentUnconditionalAppends(t *testing.T) {
	testConcurrentUnconditionalAppends(t, func(t *testing.T) EventStore { return newTestPostgresStore(t) })
}
