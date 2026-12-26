package networkengine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A box is a made-up kind of structure that holds a list of items.
const (
	boxCreated  = "box.created"
	boxChanged  = "box.changed"
	boxRejected = "box.event_rejected"
)

var boxFacts = kindFacts{
	noun:       "box",
	idField:    "box_id",
	rejection:  boxRejected,
	known:      map[string]bool{boxCreated: true, boxChanged: true, boxRejected: true},
	rejectable: map[string]bool{boxChanged: true},
	refusalToStore: func(err error) (storedRefusal, bool) {
		var refused *RefusedError
		if !errors.As(err, &refused) || refused.Code != "box_closed" {
			return storedRefusal{}, false
		}
		return storedRefusal{code: string(refused.Code), message: refused.Error()}, true
	},
	refusalStream: func(id string) string { return "box_refusal-" + id },
}

// boxPayload is every box event's payload. EventID, Version and Type name the
// event a rejection rejects. Code and Message say why a write was refused.
type boxPayload struct {
	BoxID   string `json:"box_id"`
	Item    string `json:"item,omitempty"`
	EventID string `json:"event_id,omitempty"`
	Version int64  `json:"version,omitempty"`
	Type    string `json:"type,omitempty"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

var errBoxFull = errors.New("the box is full")

// boxEngine holds boxes in memory.
type boxEngine struct {
	boxes    map[string][]string
	restored int
	// The rest are injected failures.
	fail         error
	dropErr      error
	dropsNothing bool
	takenType    string
}

func newBoxEngine() *boxEngine { return &boxEngine{boxes: map[string][]string{}} }

func (e *boxEngine) add(id, item string) error {
	if _, held := e.boxes[id]; !held {
		return fmt.Errorf("the engine holds no box %s", id)
	}
	if len(e.boxes[id]) == 3 {
		return errBoxFull
	}
	e.boxes[id] = append(e.boxes[id], item)
	return nil
}

// boxReplay applies one box's events to engine.
type boxReplay struct{ engine *boxEngine }

func (b boxReplay) facts() *kindFacts { return &boxFacts }

func (b boxReplay) rejected(r *replayer, ev platform.Event) (rejectedEvent, error) {
	var p boxPayload
	if err := json.Unmarshal(ev.Payload, &p); err != nil {
		return rejectedEvent{}, r.failEvent(ev, err)
	}
	return rejectedEvent{id: p.EventID, version: p.Version, eventType: p.Type}, r.checkID(ev, p.BoxID)
}

func (b boxReplay) apply(_ context.Context, r *replayer, ev platform.Event) error {
	var p boxPayload
	if err := json.Unmarshal(ev.Payload, &p); err != nil {
		return r.failEvent(ev, err)
	}
	if err := r.checkID(ev, p.BoxID); err != nil {
		return err
	}
	if ev.Type == boxCreated {
		b.engine.boxes[r.id] = nil
	}
	if ev.Type == boxChanged {
		if err := b.engine.add(r.id, p.Item); err != nil {
			return r.failEvent(ev, err)
		}
	}
	return nil
}

func boxEvent(t *testing.T, eventType string, p boxPayload) platform.NewEvent {
	t.Helper()
	p.BoxID = cmp.Or(p.BoxID, boxID)
	data, err := json.Marshal(p)
	require.NoError(t, err)
	return platform.NewEvent{ID: uuid.NewString(), Type: eventType, Payload: data}
}

// saveBoxEvent appends an event to the box's stream without projecting it.
func saveBoxEvent(t *testing.T, events platform.EventStore, eventType string, p boxPayload) platform.Event {
	t.Helper()
	ctx, stream := context.Background(), "box-"+boxID
	last, err := events.ReadLastEvent(ctx, stream)
	require.NoError(t, err)
	var expected int64
	if last != nil {
		expected = last.Version
	}
	require.NoError(t, events.Append(ctx, stream, expected, []platform.NewEvent{boxEvent(t, eventType, p)}))
	last, err = events.ReadLastEvent(ctx, stream)
	require.NoError(t, err)
	return *last
}

// boxRejectionOf returns the payload that rejects ev.
func boxRejectionOf(ev platform.Event) boxPayload {
	return boxPayload{EventID: ev.ID, Version: ev.Version, Type: ev.Type}
}

func TestReplayEvents_AppliesAnotherKindsStream(t *testing.T) {
	events, engine := platform.NewMemoryEventStore(), newBoxEngine()
	saveBoxEvent(t, events, boxCreated, boxPayload{})
	saveBoxEvent(t, events, boxChanged, boxPayload{Item: "a"})
	bad := saveBoxEvent(t, events, boxChanged, boxPayload{Item: "b"})
	saveBoxEvent(t, events, boxRejected, boxRejectionOf(bad))
	saveBoxEvent(t, events, boxChanged, boxPayload{Item: "c"})

	reached, err := replayEvents(context.Background(), events, boxReplay{engine}, boxID, 1, 5, nil)

	require.NoError(t, err)
	assert.Equal(t, int64(5), reached)
	assert.Equal(t, []string{"a", "c"}, engine.boxes[boxID])
}

func TestReplayEvents_NamesItsKindInARefusal(t *testing.T) {
	other := uuid.NewString()
	for name, tc := range map[string]struct {
		eventType string
		payload   boxPayload
		want      string
	}{
		"an unknown type":         {"box.unknown", boxPayload{}, `expected a box event type; observed type "box.unknown"`},
		"another box's rejection": {boxRejected, boxPayload{BoxID: other}, "expected box_id " + boxID + "; observed box_id " + other},
		"another box's event":     {boxChanged, boxPayload{BoxID: other}, "expected box_id " + boxID + "; observed box_id " + other},
	} {
		t.Run(name, func(t *testing.T) {
			events := platform.NewMemoryEventStore()
			bad := saveBoxEvent(t, events, tc.eventType, tc.payload)

			_, err := replayEvents(context.Background(), events, boxReplay{newBoxEngine()}, boxID, 1, 1, nil)

			require.EqualError(t, err, fmt.Sprintf("build box %s at stage replay: reached version 0 of projected version 1; "+
				"event %s at version 1 of type %s failed; %s", boxID, bad.ID, tc.eventType, tc.want))
		})
	}
}

func TestReplayEvents_RefusesARejectionItsKindForbids(t *testing.T) {
	events := platform.NewMemoryEventStore()
	created := saveBoxEvent(t, events, boxCreated, boxPayload{})
	bad := saveBoxEvent(t, events, boxRejected, boxRejectionOf(created))

	_, err := replayEvents(context.Background(), events, boxReplay{newBoxEngine()}, boxID, 1, 2, nil)

	require.EqualError(t, err, fmt.Sprintf("build box %s at stage replay: reached version 0 of projected version 2; "+
		"event %s at version 2 of type %s failed; expected a rejection of a box event type that can be rejected; "+
		"observed a rejection of type %q", boxID, bad.ID, boxRejected, boxCreated))
}

func TestReplayEvents_NamesItsKindWhenItFails(t *testing.T) {
	boom := errors.New("boom")
	for name, tc := range map[string]struct {
		readErr error
		to      int64
		want    string
	}{
		"a failed read":     {boom, 5, "boom"},
		"a failed event":    {nil, 5, "the box is full"},
		"a missing version": {nil, 6, "expected events through version 6; observed events through version 5"},
	} {
		t.Run(name, func(t *testing.T) {
			events := platform.NewMemoryEventStore()
			saveBoxEvent(t, events, boxCreated, boxPayload{})
			for range 4 {
				saveBoxEvent(t, events, boxChanged, boxPayload{Item: "a"})
			}
			source := &failingReadEvents{MemoryEventStore: events, err: tc.readErr}
			if tc.readErr != nil {
				source.from = 1
			}

			_, err := replayEvents(context.Background(), source, boxReplay{newBoxEngine()}, boxID, 1, tc.to, nil)

			require.ErrorContains(t, err, "build box "+boxID+" at stage replay")
			assert.ErrorContains(t, err, tc.want)
		})
	}
}

// slowReplay takes each to apply one event.
type slowReplay struct {
	boxReplay
	each time.Duration
}

func (s slowReplay) apply(context.Context, *replayer, platform.Event) error {
	time.Sleep(s.each)
	return nil
}

func TestReplayEvents_ReportsItsProgressAtMostEveryTenSeconds(t *testing.T) {
	for name, tc := range map[string]struct {
		each time.Duration
		want []int64
	}{
		"a last check at 9.9 seconds": {1650 * time.Millisecond, nil},
		"a replay of 42 seconds":      {6 * time.Second, []int64{2, 4, 6}},
		"events of 25 seconds each":   {25 * time.Second, []int64{1, 2, 3, 4, 5, 6}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				events := platform.NewMemoryEventStore()
				for range 7 {
					saveBoxEvent(t, events, boxChanged, boxPayload{})
				}
				var got []int64
				report := func(p ReplayProgress) {
					assert.Equal(t, ReplayProgress{Kind: "box", ID: boxID, Reached: p.Reached, Target: 7}, p)
					got = append(got, p.Reached)
				}

				reached, err := replayEvents(context.Background(), events, slowReplay{each: tc.each}, boxID, 1, 7, report)

				require.NoError(t, err)
				assert.Equal(t, int64(7), reached)
				assert.Equal(t, tc.want, got)
			})
		})
	}
}

func TestReplayEvents_RunsLongWithNoReport(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		events := platform.NewMemoryEventStore()
		for range 3 {
			saveBoxEvent(t, events, boxChanged, boxPayload{})
		}

		reached, err := replayEvents(context.Background(), events, slowReplay{each: time.Minute}, boxID, 1, 3, nil)

		require.NoError(t, err)
		assert.Equal(t, int64(3), reached)
	})
}

// slowReadEvents takes ten seconds to read a page of a stream.
type slowReadEvents struct{ platform.EventStore }

func (e slowReadEvents) ReadStream(ctx context.Context, stream string, from, limit int64) ([]platform.Event, error) {
	time.Sleep(10 * time.Second)
	return e.EventStore.ReadStream(ctx, stream, from, limit)
}

func TestWriterCore_ReportsTheProgressOfEachReplay(t *testing.T) {
	for name, tc := range map[string]struct {
		snapshot bool
		want     string
	}{
		"from the start":  {false, "replaying box " + boxID + ": reached version 0, target version 3"},
		"from a snapshot": {true, "replaying box " + boxID + ": reached version 1, target version 3"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				env := newBoxEnv()
				env.fill(t, "a", "b")
				if tc.snapshot {
					env.snapshot(t, 1, boxShape, "[]")
				}
				env.events = slowReadEvents{env.events}
				c, _ := env.core()
				var got []string
				c.OnReplayProgress(func(p ReplayProgress) { got = append(got, p.String()) })

				_, err := c.prepare(context.Background(), boxID, "")

				require.NoError(t, err)
				assert.Equal(t, []string{tc.want}, got)
			})
		})
	}
}
