package networkengine

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mlmforge/mlmforge/internal/config"
	"github.com/mlmforge/mlmforge/internal/platform"
)

// streamlineCalls calls each of the writer's methods for one structure ID. Load
// ignores the actor.
var streamlineCalls = map[string]func(w *StreamlineWriter, id string, actor Actor) error{
	"Create": func(w *StreamlineWriter, id string, actor Actor) error {
		r := createStreamline(streamlineSettings())
		r.StructureID, r.Actor = id, actor
		_, err := w.Create(context.Background(), r)
		return err
	},
	"Join": func(w *StreamlineWriter, id string, actor Actor) error {
		_, err := w.Join(context.Background(), StreamlineJoinRequest{StructureID: id, UserID: testUserUUID(1), Actor: actor})
		return err
	},
	"Remove": func(w *StreamlineWriter, id string, actor Actor) error {
		_, err := w.Remove(context.Background(),
			StreamlineRemoveRequest{StructureID: id, UserID: testUserUUID(1), Actor: actor, Reason: testReason})
		return err
	},
	"SetAllowance": func(w *StreamlineWriter, id string, actor Actor) error {
		_, err := w.SetAllowance(context.Background(),
			StreamlineAllowanceRequest{StructureID: id, UserID: testUserUUID(1), Total: 2, Actor: actor})
		return err
	},
	"Load": func(w *StreamlineWriter, id string, _ Actor) error {
		_, err := w.Load(context.Background(), id)
		return err
	},
	"Reject": func(w *StreamlineWriter, id string, actor Actor) error {
		_, err := w.Reject(context.Background(),
			StreamlineRejectRequest{StructureID: id, EventID: testNodeUUID(1), Actor: actor, Reason: testReason})
		return err
	},
}

// unusedStreamlineWriter is a writer whose request must stop before its lock.
func unusedStreamlineWriter(t *testing.T, events platform.EventStore) *StreamlineWriter {
	return NewStreamlineWriter(events, stoppingStore{}, NewMemorySnapshotStore(), nil, refusingLocker{t})
}

func TestStreamlineWriter_EveryRequestRefusesTheNilStructureID(t *testing.T) {
	for method, call := range streamlineCalls {
		t.Run(method, func(t *testing.T) {
			events := platform.NewMemoryEventStore()

			err := call(unusedStreamlineWriter(t, events), nilUserID, testActor)

			requireCode(t, err, RefusalInvalidRequest)
			require.EqualError(t, err, "structure_id is the nil UUID")
			assert.Empty(t, streamEvents(t, events, StreamlineStreamName(nilUserID)))
		})
	}
}

func TestStreamlineWriter_EveryRequestButCreateNeedsAStreamline(t *testing.T) {
	for method, call := range streamlineCalls {
		if method == "Create" {
			continue
		}
		t.Run(method, func(t *testing.T) {
			err := call(unusedStreamlineWriter(t, platform.NewMemoryEventStore()), historyStructure, testActor)

			requireCode(t, err, RefusalStreamlineNotFound)
			require.EqualError(t, err, "streamline "+historyStructure+": stream "+StreamlineStreamName(historyStructure)+" has no events")
		})
	}
}

func TestStreamlineWriter_EveryRequestButLoadNeedsAnActor(t *testing.T) {
	for method, call := range streamlineCalls {
		if method == "Load" {
			continue
		}
		t.Run(method, func(t *testing.T) {
			events := platform.NewMemoryEventStore()
			appendStreamlineEvent(t, events, EventTypeStreamlineCreated, createdPayload())

			err := call(unusedStreamlineWriter(t, events), historyStructure, Actor{})

			requireCode(t, err, RefusalInvalidRequest)
			require.ErrorContains(t, err, "the request has no actor_type")
		})
	}
}

func TestStreamlineWriter_EveryRequestTakesTheStreamlinesLock(t *testing.T) {
	env := newCreatedStreamline(t, streamlineSettings())
	unlock, err := env.locker.Lock(context.Background(), uuid.MustParse(historyStructure))
	require.NoError(t, err)
	defer func() { require.NoError(t, unlock()) }()
	before := streamEvents(t, env.events, StreamlineStreamName(historyStructure))
	for method, call := range streamlineCalls {
		w := NewStreamlineWriter(env.events, env.store, env.snapshots, nil, env.locker)
		w.lockWait = 20 * time.Millisecond

		err := call(w, historyStructure, testActor)

		var waited *TreeLockWaitError
		require.ErrorAs(t, err, &waited, method)
		require.ErrorContains(t, err, "for the lock on streamline "+historyStructure, method)
	}
	assert.Equal(t, before, streamEvents(t, env.events, StreamlineStreamName(historyStructure)))
}

func TestStreamlineWriter_RefusesARequestItCannotUse(t *testing.T) {
	user, bad := testUserUUID(1), "nope"
	ctx := context.Background()
	for name, tc := range map[string]struct {
		call func(w *StreamlineWriter) error
		want string
	}{
		"unknown settings": {func(w *StreamlineWriter) error {
			_, err := w.Create(ctx, createStreamline(StreamlineSettings{AssignmentMode: "first_free", FreezeOnDemotion: config.FreezeOnDemotionNoEffect}))
			return err
		}, `assignment mode "first_free" is unknown`},
		"a malformed person": {func(w *StreamlineWriter) error {
			_, err := ask(w, historyRequest{op: historyJoin, user: bad})
			return err
		}, `user_id "nope" is not a UUID`},
		"a malformed sponsor": {func(w *StreamlineWriter) error {
			_, err := ask(w, historyRequest{op: historyJoin, user: user, sponsor: bad})
			return err
		}, `sponsor_id "nope" is not a UUID`},
		"a malformed event": {func(w *StreamlineWriter) error {
			_, err := w.Reject(ctx, StreamlineRejectRequest{StructureID: historyStructure, EventID: bad, Actor: testActor, Reason: testReason})
			return err
		}, `event_id "nope" is not a UUID`},
		"a removal with no reason": {func(w *StreamlineWriter) error {
			_, err := w.Remove(ctx, StreamlineRemoveRequest{StructureID: historyStructure, UserID: user, Actor: testActor, Reason: " "})
			return err
		}, "the reason is empty after trimming whitespace"},
		"a rejection with no reason": {func(w *StreamlineWriter) error {
			_, err := w.Reject(ctx, StreamlineRejectRequest{StructureID: historyStructure, EventID: testNodeUUID(1), Actor: testActor})
			return err
		}, "the reason is empty after trimming whitespace"},
		"a named time with no reason": {func(w *StreamlineWriter) error {
			_, err := w.Join(ctx, StreamlineJoinRequest{StructureID: historyStructure, UserID: user, EnrolledAt: writeTime, Actor: testActor})
			return err
		}, "the request names enrollment time 2026-09-23T12:00:00Z, and the reason is empty"},
		"a time JSON cannot hold": {func(w *StreamlineWriter) error {
			_, err := w.Join(ctx, StreamlineJoinRequest{StructureID: historyStructure, UserID: user,
				EnrolledAt: time.Date(10_000, 1, 1, 0, 0, 0, 0, time.UTC), Actor: testActor, Reason: testReason})
			return err
		}, "enrolled_at 10000-01-01T00:00:00Z cannot be stored"},
	} {
		t.Run(name, func(t *testing.T) {
			events := platform.NewMemoryEventStore()
			appendStreamlineEvent(t, events, EventTypeStreamlineCreated, createdPayload())

			err := tc.call(unusedStreamlineWriter(t, events))

			requireCode(t, err, RefusalInvalidRequest)
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestStreamlineWriter_CreateRefusesAnIDThatIsTaken(t *testing.T) {
	ctx := context.Background()
	taken := map[string]struct {
		save  func(t *testing.T, events platform.EventStore)
		code  RefusalCode
		saved int
	}{
		"by a streamline": {func(t *testing.T, events platform.EventStore) {
			appendStreamlineEvent(t, events, EventTypeStreamlineCreated, createdPayload())
		}, RefusalStreamlineAlreadyExists, 1},
		"by a tree": {func(t *testing.T, events platform.EventStore) {
			event, err := newTreeEvent(EventTypeRootAdded, RootAddedPayload{TreeID: historyStructure}, nil)
			require.NoError(t, err)
			require.NoError(t, events.Append(ctx, TreeStreamName(historyStructure), 0, []platform.NewEvent{event}))
		}, RefusalStructureIDInUse, 0},
	}
	for name, tc := range taken {
		t.Run(name, func(t *testing.T) {
			events := platform.NewMemoryEventStore()
			// The other write lands while this one waits for the lock.
			locker := lockAfter{NewMemoryTreeLocker(), func() { tc.save(t, events) }}
			w := NewStreamlineWriter(events, unreadableStreamlines{}, NewMemorySnapshotStore(), nil, locker)

			res, err := w.Create(ctx, createStreamline(streamlineSettings()))

			requireCode(t, err, tc.code)
			require.ErrorContains(t, err, "nothing was appended")
			assert.Empty(t, res.EventID)
			assert.Len(t, streamEvents(t, events, StreamlineStreamName(historyStructure)), tc.saved)
		})
	}
}

func TestTreeWriter_AddRootRefusesAStreamlinesID(t *testing.T) {
	env := newWriterEnv()
	w, _ := env.writer()
	var saved platform.Event
	w.locker = lockAfter{env.locker, func() {
		event, err := newTreeEvent(EventTypeStreamlineCreated, createdPayload(), nil)
		require.NoError(t, err)
		require.NoError(t, env.events.Append(context.Background(), StreamlineStreamName(writerTree), 0, []platform.NewEvent{event}))
		saved = lastEvent(t, env.events, StreamlineStreamName(writerTree))
	}}

	_, err := w.AddRoot(context.Background(), AddRootRequest{Actor: testActor, Reason: testReason, TreeID: writerTree,
		UserID: writerRoot, SponsorID: writerRoot, TreeType: treeTypeUnilevel, EnrolledAt: writeTime})

	requireCode(t, err, RefusalStructureIDInUse)
	require.EqualError(t, err, "ID "+writerTree+" is in use: stream "+saved.Stream+" holds event "+saved.ID+"; nothing was appended")
	assert.Empty(t, streamEvents(t, env.events, TreeStreamName(writerTree)))
}

// lockAfter runs before, then takes the lock.
type lockAfter struct {
	TreeLocker
	before func()
}

func (l lockAfter) Lock(ctx context.Context, id uuid.UUID) (func() error, error) {
	l.before()
	return l.TreeLocker.Lock(ctx, id)
}

func TestStreamlineWriter_ARefusedJoinIsStoredOnceAcrossARetry(t *testing.T) {
	ctx := context.Background()
	env := newCreatedStreamline(t, streamlineSettings())
	env.run(t, streamJoin(1, 0, 10))
	before := streamEvents(t, env.events, StreamlineStreamName(historyStructure))
	_, held := env.load(t)
	request := StreamlineJoinRequest{StructureID: historyStructure, UserID: testUserUUID(2), SponsorID: absentSponsor,
		EnrolledAt: writeTime.Add(time.Millisecond), Actor: testActor, Reason: testReason}
	stream := StreamlineRefusalStreamName(historyStructure)

	for range 2 {
		res, err := env.writer(t).Join(ctx, request)

		requireCode(t, err, RefusalSponsorNotInStreamline)
		require.Equal(t, WriteResult{Stream: StreamlineStreamName(historyStructure),
			Refusal: &RecordedRefusal{Stream: stream, EventID: testActor.RequestID}}, res)
	}

	stored := streamEvents(t, env.events, stream)
	require.Len(t, stored, 1)
	assert.Equal(t, EventTypeStreamlineJoinRefused, stored[0].Type)
	assert.JSONEq(t, `{"structure_id": "`+historyStructure+`", "user_id": "`+testUserUUID(2)+`", "sponsor_id": "`+absentSponsor+`",
		"enrolled_at": "2026-09-23T12:00:00Z", "operation": "join", "code": "sponsor_not_in_streamline",
		"message": "sponsor `+absentSponsor+` is not in the streamline"}`, string(stored[0].Payload))
	assert.Equal(t, before, streamEvents(t, env.events, StreamlineStreamName(historyStructure)))
	_, after := env.load(t)
	assert.Equal(t, held, after)
}

func TestStreamlineWriter_StoresNoOtherRefusal(t *testing.T) {
	env := newCreatedStreamline(t, streamlineSettings())
	env.run(t, streamJoin(1, 0, 10))
	for code, request := range map[RefusalCode]historyRequest{
		RefusalPersonAlreadyInStreamline: streamJoin(1, 1, 20),
		RefusalSponsorRequired:           streamJoin(2, 0, 20),
		RefusalPersonNotInStreamline:     streamLeave(2),
		RefusalAllowanceAboveLimit:       streamTotal(1, maxStreamAllowance+1),
	} {
		res, err := ask(env.writer(t), request)

		requireCode(t, err, code)
		assert.Equal(t, WriteResult{Stream: StreamlineStreamName(historyStructure)}, res)
	}
	assert.Empty(t, streamEvents(t, env.events, StreamlineRefusalStreamName(historyStructure)))
	assert.Len(t, streamEvents(t, env.events, StreamlineStreamName(historyStructure)), 2)
}

func TestStreamlineWriter_AnAllowanceThatChangesNothingSavesNothing(t *testing.T) {
	env := newCreatedStreamline(t, streamlineSettings())
	env.run(t, streamJoin(1, 0, 10), streamTotal(1, 3))

	res, err := ask(env.writer(t), streamTotal(1, 3))

	require.NoError(t, err)
	assert.Equal(t, WriteResult{Stream: StreamlineStreamName(historyStructure), Unchanged: true}, res)
	assert.Len(t, streamEvents(t, env.events, StreamlineStreamName(historyStructure)), 3)
}

// countingStreamline counts the calls that decide and apply a change.
type countingStreamline struct {
	StreamlineEngine
	views, checks, applies atomic.Int32
}

func (c *countingStreamline) GetStreamlineView(ctx context.Context, structure string, userIDs []string, includeRecruits bool) (*StreamlineView, error) {
	c.views.Add(1)
	return c.StreamlineEngine.GetStreamlineView(ctx, structure, userIDs, includeRecruits)
}

func (c *countingStreamline) CheckStreamChange(ctx context.Context, structure string, steps []StreamStep) error {
	c.checks.Add(1)
	return c.StreamlineEngine.CheckStreamChange(ctx, structure, steps)
}

func (c *countingStreamline) ApplyStreamChange(ctx context.Context, structure string, steps []StreamStep, eventID string) error {
	c.applies.Add(1)
	return c.StreamlineEngine.ApplyStreamChange(ctx, structure, steps, eventID)
}

func TestStreamlineWriter_AWriteMakesOneViewAndOneCheck(t *testing.T) {
	env := newCreatedStreamline(t, streamlineSettings())
	env.run(t, streamJoin(1, 0, 10))
	for i, request := range []historyRequest{streamJoin(2, 1, 20), streamTotal(2, 3), streamLeave(2)} {
		var counted *countingStreamline
		env.engineOf = func(e StreamlineEngine) StreamlineEngine {
			counted = &countingStreamline{StreamlineEngine: e}
			return counted
		}

		env.run(t, request)

		assert.Equal(t, int32(1), counted.views.Load(), "views, %s", request)
		assert.Equal(t, int32(1), counted.checks.Load(), "checks, %s", request)
		assert.Equal(t, int32(i+2), counted.applies.Load(), "changes replayed and applied, %s", request)
	}
}

func TestStreamlineWriter_SavesWhatWasAskedAndDecided(t *testing.T) {
	ctx := context.Background()
	env := newCreatedStreamline(t, streamlineSettings())
	one, two, stream := testUserUUID(1), testUserUUID(2), uint32(1)
	env.run(t, streamJoin(1, 0, 10))

	res, err := env.writer(t).Join(ctx, StreamlineJoinRequest{StructureID: historyStructure, UserID: two, SponsorID: one, StreamID: &stream,
		EnrolledAt: writeTime.Add(1500 * time.Millisecond), Actor: testActor, Reason: testReason})
	requireWritten(t, res, err)
	env.run(t, streamTotal(2, 2), streamLeave(1))

	saved := streamEvents(t, env.events, StreamlineStreamName(historyStructure))
	require.Len(t, saved, 5)
	assert.JSONEq(t, `{"schema": 1, "structure_id": "`+historyStructure+`", "assignment_mode": "sponsor_stream",
		"enrollment_stream_choice": true, "freeze_on_demotion": "freeze_owner", "created_at": "2026-09-23T12:00:00Z"}`, string(saved[0].Payload))
	assert.JSONEq(t, `{"schema": 1, "structure_id": "`+historyStructure+`", "changed_at": "2026-09-23T12:00:01Z", "policy": "v1",
		"steps": [{"kind": "join", "user_id": "`+two+`", "stream_id": 1, "sponsor_id": "`+one+`", "enrolled_at": 1790164801}],
		"request": {"operation": "join", "user_id": "`+two+`", "sponsor_id": "`+one+`", "stream_id": 1}}`, string(saved[2].Payload))
	assert.JSONEq(t, `{"operation": "set_allowance", "user_id": "`+two+`", "total": 2}`, requestOf(t, saved[3]))
	assert.JSONEq(t, `{"operation": "remove", "user_id": "`+one+`"}`, requestOf(t, saved[4]))
	var meta treeEventMetadata
	require.NoError(t, json.Unmarshal(saved[2].Metadata, &meta))
	assert.Equal(t, testActor, meta.actor())
	assert.Equal(t, testReason, meta.Reason)
}

// requestOf returns the request a changed event records.
func requestOf(t *testing.T, ev platform.Event) string {
	t.Helper()
	var p struct{ Request json.RawMessage }
	require.NoError(t, json.Unmarshal(ev.Payload, &p))
	return string(p.Request)
}

// manyRecruits answers every view with more recruits than one event can hold,
// and passes every check.
type manyRecruits struct {
	StreamlineEngine
	count int
}

func (m manyRecruits) GetStreamlineView(_ context.Context, _ string, userIDs []string, _ bool) (*StreamlineView, error) {
	leaver := StreamlinePerson{UserID: userIDs[0], Recruits: make([]string, m.count)}
	for i := range leaver.Recruits {
		leaver.Recruits[i] = testUserUUID(i + 10)
	}
	return &StreamlineView{NextStreamID: 2, MemberCount: m.count, People: []StreamlinePerson{leaver}}, nil
}

func (manyRecruits) CheckStreamChange(context.Context, string, []StreamStep) error { return nil }

func TestStreamlineWriter_AChangeTooLargeToStoreChangesNothing(t *testing.T) {
	env := newCreatedStreamline(t, streamlineSettings())
	env.run(t, streamJoin(1, 0, 10))
	_, held := env.load(t)
	env.engineOf = func(e StreamlineEngine) StreamlineEngine { return manyRecruits{e, 900_000} }

	res, err := ask(env.writer(t), streamLeave(1))

	require.ErrorIs(t, err, platform.ErrInvalidEvent)
	require.ErrorContains(t, err, "over the limit of")
	assert.Equal(t, WriteResult{Stream: StreamlineStreamName(historyStructure)}, res)
	env.engineOf = nil
	loaded, after := env.load(t)
	assert.Equal(t, LoadResult{TreeID: historyStructure, Nodes: 1}, loaded)
	assert.Equal(t, held, after)
}

func TestNewStreamlineWriter_NeedsASnapshotStore(t *testing.T) {
	assert.PanicsWithValue(t, "NewStreamlineWriter was given a nil SnapshotStore", func() {
		NewStreamlineWriter(platform.NewMemoryEventStore(), stoppingStore{}, nil, nil, NewMemoryTreeLocker())
	})
}
