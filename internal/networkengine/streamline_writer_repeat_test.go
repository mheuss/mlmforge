package networkengine

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mlmforge/mlmforge/internal/config"
	"github.com/mlmforge/mlmforge/internal/platform"
)

// streamlineSend sends one request through a writer.
type streamlineSend func(w *StreamlineWriter) (WriteResult, error)

func sendCreate(r CreateStreamlineRequest) streamlineSend {
	return func(w *StreamlineWriter) (WriteResult, error) { return w.Create(context.Background(), r) }
}

func sendJoin(r StreamlineJoinRequest) streamlineSend {
	return func(w *StreamlineWriter) (WriteResult, error) { return w.Join(context.Background(), r) }
}

func sendRemove(r StreamlineRemoveRequest) streamlineSend {
	return func(w *StreamlineWriter) (WriteResult, error) { return w.Remove(context.Background(), r) }
}

func sendAllowance(r StreamlineAllowanceRequest) streamlineSend {
	return func(w *StreamlineWriter) (WriteResult, error) { return w.SetAllowance(context.Background(), r) }
}

// send sends a request through a writer of its own, and requires it to be saved and applied.
func (e *streamlineEnv) send(t *testing.T, send streamlineSend) WriteResult {
	t.Helper()
	res, err := send(e.writer(t))
	requireWritten(t, res, err)
	return res
}

func TestStreamlineWriter_AChangeSentTwiceIsSavedOnce(t *testing.T) {
	one, two, stream := testUserUUID(1), testUserUUID(2), uint32(1)
	create := createStreamline(streamlineSettings())
	for name, tc := range map[string]struct {
		before []historyRequest // nil for the create itself
		send   streamlineSend
	}{
		"create": {nil, sendCreate(create)},
		"join": {[]historyRequest{streamJoin(1, 0, 10)}, sendJoin(StreamlineJoinRequest{StructureID: historyStructure, UserID: two,
			SponsorID: one, StreamID: &stream, EnrolledAt: writeTime, Actor: asking(), Reason: testReason})},
		"remove": {[]historyRequest{streamJoin(1, 0, 10), streamJoin(2, 1, 20)},
			sendRemove(StreamlineRemoveRequest{StructureID: historyStructure, UserID: two, Actor: asking(), Reason: testReason})},
		"set allowance": {[]historyRequest{streamJoin(1, 0, 10)},
			sendAllowance(StreamlineAllowanceRequest{StructureID: historyStructure, UserID: one, Total: 3, Actor: asking()})},
	} {
		t.Run(name, func(t *testing.T) {
			env := newStreamlineEnv(t)
			if tc.before != nil {
				env.send(t, sendCreate(create))
				env.run(t, tc.before...)
			}
			first := env.send(t, tc.send)
			require.False(t, first.AlreadySaved)
			_, held := env.load(t)

			again := env.send(t, tc.send)

			assert.Equal(t, WriteResult{Stream: first.Stream, EventID: first.EventID, Version: first.Version, AlreadySaved: true}, again)
			saved := streamEvents(t, env.events, first.Stream)
			require.Len(t, saved, int(first.Version))
			assert.Equal(t, first.EventID, saved[first.Version-1].ID)
			_, after := env.load(t)
			assert.Equal(t, held, after)
		})
	}
}

func TestStreamlineWriter_ARepeatDoesNotUndoANewerChange(t *testing.T) {
	env := newCreatedStreamline(t, streamlineSettings())
	env.run(t, streamJoin(1, 0, 10))
	three := sendAllowance(StreamlineAllowanceRequest{StructureID: historyStructure, UserID: testUserUUID(1), Total: 3, Actor: asking()})
	first := env.send(t, three)
	env.run(t, streamTotal(1, 5))

	again := env.send(t, three)

	assert.True(t, again.AlreadySaved)
	assert.Equal(t, first.EventID, again.EventID)
	_, state := env.load(t)
	assert.Len(t, state.Streams, 5)
}

func TestStreamlineWriter_ARequestIDUsedForADifferentRequestIsRefused(t *testing.T) {
	one, two, three := testUserUUID(1), testUserUUID(2), testUserUUID(3)
	stream, otherStream := uint32(1), uint32(2)
	env := newStreamlineEnv(t)
	created := createStreamline(streamlineSettings())
	env.send(t, sendCreate(created))
	env.run(t, streamJoin(1, 0, 10))
	other := createStreamline(streamlineSettings())
	other.StructureID = writerTree
	env.send(t, sendCreate(other))
	joined := StreamlineJoinRequest{StructureID: historyStructure, UserID: two, SponsorID: one, StreamID: &stream,
		EnrolledAt: writeTime, Actor: asking(), Reason: testReason}
	env.send(t, sendJoin(joined))
	left := StreamlineRemoveRequest{StructureID: historyStructure, UserID: two, Actor: asking(), Reason: testReason}
	env.send(t, sendRemove(left))
	allowed := StreamlineAllowanceRequest{StructureID: historyStructure, UserID: one, Total: 2, Actor: asking()}
	env.send(t, sendAllowance(allowed))
	before := streamEvents(t, env.events, StreamlineStreamName(historyStructure))

	create := func(change func(r *CreateStreamlineRequest)) streamlineSend {
		r := created
		change(&r)
		return sendCreate(r)
	}
	join := func(change func(r *StreamlineJoinRequest)) streamlineSend {
		r := joined
		change(&r)
		return sendJoin(r)
	}
	for name, tc := range map[string]struct {
		send streamlineSend
		want string
	}{
		"create, another assignment mode": {create(func(r *CreateStreamlineRequest) { r.Settings.AssignmentMode = config.AssignmentModeRoundRobin }),
			`assignment_mode "sponsor_stream" and this one has "round_robin"`},
		"create, another stream choice": {create(func(r *CreateStreamlineRequest) { r.Settings.EnrollmentStreamChoice = false }),
			`enrollment_stream_choice "true" and this one has "false"`},
		"create, another freeze rule": {create(func(r *CreateStreamlineRequest) { r.Settings.FreezeOnDemotion = config.FreezeOnDemotionNoEffect }),
			`freeze_on_demotion "freeze_owner" and this one has "no_effect"`},
		"create, another structure": {create(func(r *CreateStreamlineRequest) { r.StructureID = testUserUUID(77) }),
			"this request is for stream " + StreamlineStreamName(testUserUUID(77))},
		"join, another person":  {join(func(r *StreamlineJoinRequest) { r.UserID = three }), `user_id "` + two + `" and this one has "` + three + `"`},
		"join, another sponsor": {join(func(r *StreamlineJoinRequest) { r.SponsorID = three }), `sponsor_id "` + one + `" and this one has "` + three + `"`},
		"join, no sponsor":      {join(func(r *StreamlineJoinRequest) { r.SponsorID = "" }), `sponsor_id "` + one + `" and this one has ""`},
		"join, another stream":  {join(func(r *StreamlineJoinRequest) { r.StreamID = &otherStream }), `stream_id "1" and this one has "2"`},
		"join, no stream":       {join(func(r *StreamlineJoinRequest) { r.StreamID = nil }), `stream_id "1" and this one has ""`},
		"join, another time": {join(func(r *StreamlineJoinRequest) { r.EnrolledAt = writeTime.Add(time.Second) }),
			`change time "2026-09-23T12:00:00Z" and this one has "2026-09-23T12:00:01Z"`},
		"join, another structure": {join(func(r *StreamlineJoinRequest) { r.StructureID = writerTree }),
			"this request is for stream " + StreamlineStreamName(writerTree)},
		"remove, another person": {sendRemove(StreamlineRemoveRequest{StructureID: historyStructure, UserID: one, Actor: left.Actor, Reason: testReason}),
			`user_id "` + two + `" and this one has "` + one + `"`},
		"allowance, another person": {sendAllowance(StreamlineAllowanceRequest{StructureID: historyStructure, UserID: two, Total: 2, Actor: allowed.Actor}),
			`user_id "` + one + `" and this one has "` + two + `"`},
		"allowance, another total": {sendAllowance(StreamlineAllowanceRequest{StructureID: historyStructure, UserID: one, Total: 4, Actor: allowed.Actor}),
			`total "2" and this one has "4"`},
		"a remove with a join's ID": {sendRemove(StreamlineRemoveRequest{StructureID: historyStructure, UserID: two, Actor: joined.Actor, Reason: testReason}),
			`operation "join" and this one has "remove"`},
		"a join with a create's ID": {join(func(r *StreamlineJoinRequest) { r.Actor = created.Actor }),
			`event type "streamline.created" and this one has "streamline.changed"`},
		"a create with a join's ID": {create(func(r *CreateStreamlineRequest) { r.Actor = joined.Actor }),
			`event type "streamline.changed" and this one has "streamline.created"`},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := tc.send(env.writer(t))

			requireCode(t, err, RefusalRequestIDReused)
			require.ErrorContains(t, err, tc.want)
			assert.Empty(t, res.EventID)
			assert.Equal(t, before, streamEvents(t, env.events, StreamlineStreamName(historyStructure)))
		})
	}
	assert.Len(t, streamEvents(t, env.events, StreamlineStreamName(writerTree)), 1)
	assert.Empty(t, streamEvents(t, env.events, StreamlineStreamName(testUserUUID(77))))
}

func TestStreamlineWriter_ARepeatMayDifferInWhatDoesNotChangeTheRequest(t *testing.T) {
	env := newCreatedStreamline(t, streamlineSettings())
	joined := StreamlineJoinRequest{StructureID: historyStructure, UserID: testUserUUID(1),
		EnrolledAt: writeTime.Add(-time.Hour), Actor: asking(), Reason: testReason}
	first := env.send(t, sendJoin(joined))
	saved := streamEvents(t, env.events, first.Stream)
	for name, change := range map[string]func(r *StreamlineJoinRequest){
		"another admin and permission": func(r *StreamlineJoinRequest) { r.Actor.ID, r.Actor.Permission = testUserUUID(901), "streamline.other" },
		"another reason":               func(r *StreamlineJoinRequest) { r.Reason = "asked twice" },
		"no enrollment time":           func(r *StreamlineJoinRequest) { r.EnrolledAt, r.Reason = time.Time{}, "" },
		"the same second in another zone": func(r *StreamlineJoinRequest) {
			r.EnrolledAt = r.EnrolledAt.Add(time.Millisecond).In(time.FixedZone("east", 3600))
		},
		"other spellings": func(r *StreamlineJoinRequest) {
			r.StructureID, r.Actor.RequestID = "{"+historyStructure+"}", "{"+r.Actor.RequestID+"}"
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := joined
			change(&r)

			again := env.send(t, sendJoin(r))

			assert.Equal(t, WriteResult{Stream: first.Stream, EventID: first.EventID, Version: first.Version, AlreadySaved: true}, again)
			assert.Equal(t, saved, streamEvents(t, env.events, first.Stream))
		})
	}
}

func TestStreamlineWriter_ARequestSavedInAnotherSchemaIsNotCompared(t *testing.T) {
	env := newCreatedStreamline(t, streamlineSettings())
	total := uint32(3)
	r := StreamlineAllowanceRequest{StructureID: historyStructure, UserID: testUserUUID(1), Total: total, Actor: asking()}
	event, err := newTreeEvent(EventTypeStreamlineChanged, StreamlineChangedPayload{Schema: streamlineSchema + 1, StructureID: historyStructure,
		Request:   StreamlineChangeRequest{Operation: StreamlineOperationSetAllowance, UserID: r.UserID, Total: &total},
		ChangedAt: writeTime}, nil)
	require.NoError(t, err)
	event.ID = requestEventID(uuid.MustParse(r.Actor.RequestID))
	stream := StreamlineStreamName(historyStructure)
	require.NoError(t, env.events.Append(context.Background(), stream, 1, []platform.NewEvent{event}))

	res, err := sendAllowance(r)(env.writer(t))

	require.ErrorContains(t, err, "has schema 2, not 1; nothing was appended")
	var refused *RefusedError
	assert.NotErrorAs(t, err, &refused)
	assert.Empty(t, res.EventID)
	assert.Len(t, streamEvents(t, env.events, stream), 2)
}

func TestStreamlineRequests_FieldCountIsPinned(t *testing.T) {
	for _, tc := range []struct {
		request  any
		compared int
	}{{StreamlineSettings{}, 3}, {StreamlineChangeRequest{}, 5}} {
		kind := reflect.TypeOf(tc.request)
		assert.Equal(t, tc.compared, kind.NumField(),
			"%s has a different number of fields; check that a repeat compares each one, then change this number", kind.Name())
	}
}

func TestStreamlineWriter_AnEventIDIsNotARequestID(t *testing.T) {
	saved := asking()
	saved.RequestID = requestEventID(uuid.New())
	for method, call := range streamlineCalls {
		if method == "Load" || method == "Reject" {
			continue
		}
		t.Run(method, func(t *testing.T) {
			events := platform.NewMemoryEventStore()
			appendStreamlineEvent(t, events, EventTypeStreamlineCreated, createdPayload())

			err := call(unusedStreamlineWriter(t, events), historyStructure, saved)

			requireCode(t, err, RefusalInvalidRequest)
			require.ErrorContains(t, err, "which looks like an event ID")
			assert.Len(t, streamEvents(t, events, StreamlineStreamName(historyStructure)), 1)
		})
	}
}
