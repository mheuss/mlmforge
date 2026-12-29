package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sync"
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

func TestStreamlineWriter_ARepeatAfterAFailedProjectionAppliesTheChangeOrSaysItIsSaved(t *testing.T) {
	env := newCreatedStreamline(t, streamlineSettings())
	store := env.store
	env.store = stoppingStore{store}
	join := sendJoin(StreamlineJoinRequest{StructureID: historyStructure, UserID: testUserUUID(1), Actor: asking()})
	first, err := join(env.writer(t))
	require.NoError(t, err)
	require.ErrorIs(t, first.ProjectionErr, errStopped)

	stopped, err := join(env.writer(t))

	require.NoError(t, err)
	require.ErrorIs(t, stopped.ProjectionErr, errStopped)
	assert.True(t, stopped.AlreadySaved)
	assert.Equal(t, first.EventID, stopped.EventID)
	assert.Equal(t, int64(2), stopped.Version)
	assert.Equal(t, &ProjectionObservation{Version: 1, Found: true}, stopped.Observed)
	env.store = store
	applied := env.send(t, join)
	assert.Equal(t, WriteResult{Stream: first.Stream, EventID: first.EventID, Version: 2, AlreadySaved: true,
		CaughtUp: &CaughtUpEvent{EventID: first.EventID, Version: 2, Type: EventTypeStreamlineChanged}}, applied)
	assert.Len(t, streamEvents(t, env.events, first.Stream), 2)
	loaded, _ := env.load(t)
	assert.Equal(t, LoadResult{TreeID: historyStructure, Nodes: 1}, loaded)
}

// emptyTables deletes every streamline row.
func (e *streamlineEnv) emptyTables(t *testing.T) {
	t.Helper()
	_, err := e.pool.Exec(context.Background(), "TRUNCATE streamlines, streamline_streams, streamline_seats, streamline_members")
	require.NoError(t, err)
}

func TestStreamlineWriter_ARepeatOnEmptyTables(t *testing.T) {
	create := sendCreate(createStreamline(streamlineSettings()))
	t.Run("fills them when the create is the only event", func(t *testing.T) {
		env := newStreamlineEnv(t)
		first := env.send(t, create)
		env.emptyTables(t)

		again := env.send(t, create)

		assert.True(t, again.AlreadySaved)
		assert.Equal(t, &CaughtUpEvent{EventID: first.EventID, Version: 1, Type: EventTypeStreamlineCreated}, again.CaughtUp)
		env.run(t, streamJoin(1, 0, 10))
	})
	t.Run("says the change is saved when they are several events behind", func(t *testing.T) {
		env := newStreamlineEnv(t)
		first := env.send(t, create)
		env.run(t, streamJoin(1, 0, 10), streamJoin(2, 1, 20))
		env.emptyTables(t)

		again, err := create(env.writer(t))

		require.NoError(t, err)
		var missing *ProjectionMissingError
		require.ErrorAs(t, again.ProjectionErr, &missing)
		require.ErrorContains(t, again.ProjectionErr, rebuildCommand)
		assert.Equal(t, first.EventID, again.EventID)
		assert.Equal(t, int64(1), again.Version)
		assert.True(t, again.AlreadySaved)
		assert.Equal(t, &ProjectionObservation{}, again.Observed)
		assert.Len(t, streamEvents(t, env.events, first.Stream), 3)
	})
}

func TestStreamlineWriter_ARefusedRequestIsTriedAgain(t *testing.T) {
	env := newCreatedStreamline(t, streamlineSettings())
	env.run(t, streamJoin(1, 0, 10))
	actor := asking()
	join := sendJoin(StreamlineJoinRequest{StructureID: historyStructure, UserID: testUserUUID(3), SponsorID: testUserUUID(2), Actor: actor})
	refused, err := join(env.writer(t))
	requireCode(t, err, RefusalSponsorNotInStreamline)
	require.NotNil(t, refused.Refusal, "%v", err)
	require.Equal(t, actor.RequestID, refused.Refusal.EventID)
	env.run(t, streamJoin(2, 1, 20))

	saved := env.send(t, join)

	assert.False(t, saved.AlreadySaved)
	assert.NotEqual(t, actor.RequestID, saved.EventID)
	again := env.send(t, join)
	assert.True(t, again.AlreadySaved)
	assert.Equal(t, saved.EventID, again.EventID)
	assert.Len(t, streamEvents(t, env.events, saved.Stream), 4)
	assert.Len(t, streamEvents(t, env.events, StreamlineRefusalStreamName(historyStructure)), 1)
}

func TestStreamlineWriter_AnotherRefusalWithTheRequestIDIsNotThisOnesRecord(t *testing.T) {
	stream := StreamlineRefusalStreamName(historyStructure)
	refusal := func(structure string) string {
		return `{"structure_id": "` + structure + `", "user_id": "` + testUserUUID(2) + `", "sponsor_id": "` + absentSponsor + `"}`
	}
	other := " and records the refusal of person " + testUserUUID(2) + " with sponsor " + absentSponsor + "; this refusal was not recorded"
	unknown := "; whether this refusal was recorded is unknown"
	for name, tc := range map[string]struct {
		eventType, payload string
		user, sponsor      string
		want               []string // nil when the stored event is this refusal's record
	}{
		"the same person and sponsor": {user: testUserUUID(2), sponsor: absentSponsor},
		"another person":              {user: testUserUUID(3), sponsor: absentSponsor, want: []string{other}},
		"another sponsor":             {user: testUserUUID(2), sponsor: testUserUUID(8), want: []string{other}},
		"a payload that does not decode": {payload: `{"user_id": 2}`, user: testUserUUID(2), sponsor: absentSponsor,
			want: []string{", and reading it returned: unmarshal the payload of event ", unknown}},
		"another streamline in the payload": {payload: refusal(testUserUUID(7)), user: testUserUUID(2), sponsor: absentSponsor,
			want: []string{" names structure_id ", unknown}},
		"no person in the payload": {payload: `{"structure_id": "` + historyStructure + `", "sponsor_id": "` + absentSponsor + `"}`,
			user: testUserUUID(2), sponsor: absentSponsor, want: []string{` has user_id "" and sponsor_id `, unknown}},
		"no sponsor in the payload": {payload: `{"structure_id": "` + historyStructure + `", "user_id": "` + testUserUUID(2) + `"}`,
			user: testUserUUID(2), sponsor: absentSponsor, want: []string{` and sponsor_id ""`, unknown}},
		"another event type": {eventType: "streamline.other", user: testUserUUID(2), sponsor: absentSponsor,
			want: []string{" has type streamline.other, not streamline.join_refused", unknown}},
	} {
		t.Run(name, func(t *testing.T) {
			env := newCreatedStreamline(t, streamlineSettings())
			env.run(t, streamJoin(1, 0, 10))
			actor := asking()
			stored := platform.NewEvent{ID: actor.RequestID, Type: EventTypeStreamlineJoinRefused, Payload: json.RawMessage(refusal(historyStructure))}
			if tc.eventType != "" {
				stored.Type = tc.eventType
			}
			if tc.payload != "" {
				stored.Payload = json.RawMessage(tc.payload)
			}
			require.NoError(t, env.events.Append(context.Background(), stream, 0, []platform.NewEvent{stored}))

			res, err := env.writer(t).Join(context.Background(), StreamlineJoinRequest{StructureID: historyStructure,
				UserID: tc.user, SponsorID: tc.sponsor, Actor: actor})

			requireCode(t, err, RefusalSponsorNotInStreamline)
			assert.Len(t, streamEvents(t, env.events, stream), 1)
			var unrecorded *RefusalNotRecordedError
			if tc.want == nil {
				require.False(t, errors.As(err, &unrecorded), "%v", err)
				assert.Equal(t, &RecordedRefusal{Stream: stream, EventID: actor.RequestID}, res.Refusal)
				return
			}
			require.ErrorAs(t, err, &unrecorded)
			assert.Nil(t, res.Refusal)
			require.ErrorContains(t, err, "sponsor "+tc.sponsor+" is not in the streamline; event "+actor.RequestID+
				" in stream "+stream+" already has this request's ID")
			for _, want := range tc.want {
				require.ErrorContains(t, err, want)
			}
		})
	}
}

func TestStreamlineWriter_ARejectedRequestNeedsANewRequestID(t *testing.T) {
	ctx := context.Background()
	env := newCreatedStreamline(t, streamlineSettings())
	env.run(t, streamJoin(1, 0, 10))
	remove := StreamlineRemoveRequest{StructureID: historyStructure, UserID: testUserUUID(1), Actor: asking(), Reason: testReason}
	bad := changeOf(StreamStep{Kind: StreamStepLeave, UserID: testUserUUID(9)})
	bad.Request = StreamlineChangeRequest{Operation: StreamlineOperationRemove, UserID: remove.UserID}
	event, err := newTreeEvent(EventTypeStreamlineChanged, bad, nil)
	require.NoError(t, err)
	event.ID = requestEventID(uuid.MustParse(remove.Actor.RequestID))
	require.NoError(t, env.events.Append(ctx, StreamlineStreamName(historyStructure), 2, []platform.NewEvent{event}))
	rejected, err := reject(t, env, event.ID)
	require.NoError(t, errors.Join(err, rejected.ProjectionErr))

	_, err = sendRemove(remove)(env.writer(t))

	requireCode(t, err, RefusalRequestRejected)
	remove.Actor = asking()
	assert.Equal(t, int64(5), env.send(t, sendRemove(remove)).Version)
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

func TestStreamlineWriter_OneRequestIDOnTwoStreamlinesAtOnceIsSavedOnce(t *testing.T) {
	env := newStreamlineEnv(t)
	for round := range 5 {
		actor := asking()
		ids := []string{testUserUUID(100 + round), testUserUUID(200 + round)}
		results, errs := make([]WriteResult, len(ids)), make([]error, len(ids))
		start := make(chan struct{})
		var done sync.WaitGroup
		for i, id := range ids {
			r := createStreamline(streamlineSettings())
			r.StructureID, r.Actor = id, actor
			w := env.writer(t)
			done.Go(func() {
				<-start
				results[i], errs[i] = w.Create(context.Background(), r)
			})
		}
		close(start)
		done.Wait()

		won, lost := 0, 1
		if errs[0] != nil {
			won, lost = 1, 0
		}
		requireWritten(t, results[won], errs[won])
		requireCode(t, errs[lost], RefusalRequestIDReused)
		assert.Empty(t, results[lost].EventID)
		assert.Len(t, streamEvents(t, env.events, StreamlineStreamName(ids[won])), 1)
		assert.Empty(t, streamEvents(t, env.events, StreamlineStreamName(ids[lost])))
	}
}

func TestStreamlineWriter_ARequestIDSavedElsewhereDuringAWriteIsRefused(t *testing.T) {
	env := newStreamlineEnv(t)
	here := createStreamline(streamlineSettings())
	elsewhere := here
	elsewhere.StructureID = writerTree
	other := env.writer(t)
	env.eventStore = &interruptedEvents{EventStore: env.events, before: func() {
		res, err := other.Create(context.Background(), elsewhere)
		requireWritten(t, res, err)
	}}

	res, err := env.writer(t).Create(context.Background(), here)

	requireCode(t, err, RefusalRequestIDReused)
	assert.Equal(t, WriteResult{Stream: StreamlineStreamName(historyStructure)}, res)
	assert.Empty(t, streamEvents(t, env.events, StreamlineStreamName(historyStructure)))
	assert.Len(t, streamEvents(t, env.events, StreamlineStreamName(writerTree)), 1)
}

func TestStreamlineWriter_AWriteThatLosesItsLockToItsOwnRepeatIsAlreadySaved(t *testing.T) {
	env := newStreamlineEnv(t)
	env.locker = NewPostgresTreeLocker(env.dsn)
	create := sendCreate(createStreamline(streamlineSettings()))
	second := env.writer(t)
	var saved WriteResult
	var savedErr error
	env.eventStore = &interruptedEvents{EventStore: env.events, before: func() {
		terminateTreeLockHolder(t, env.pool)
		saved, savedErr = create(second)
	}}

	res, err := create(env.writer(t))

	requireWritten(t, saved, savedErr)
	require.NoError(t, errors.Join(err, res.ProjectionErr))
	require.Error(t, res.ReleaseErr)
	assert.False(t, saved.AlreadySaved)
	assert.True(t, res.AlreadySaved)
	assert.Equal(t, saved.EventID, res.EventID)
	assert.Equal(t, int64(1), res.Version)
	assert.Len(t, streamEvents(t, env.events, StreamlineStreamName(historyStructure)), 1)
}

// lostAfter saves each append, runs after with the saved event, and then returns
// an error for the append.
type lostAfter struct {
	platform.EventStore
	after func(saved platform.Event)
}

func (e *lostAfter) Append(ctx context.Context, stream string, expected int64, events []platform.NewEvent) error {
	if err := e.EventStore.Append(ctx, stream, expected, events); err != nil {
		return err
	}
	saved, err := e.ReadEvent(ctx, events[0].ID)
	if err != nil {
		return err
	}
	e.after(*saved)
	return errLostReply
}

func TestStreamlineWriter_AChangeRejectedDuringItsWriteIsNotReportedAsSaved(t *testing.T) {
	ctx := context.Background()
	stream := StreamlineStreamName(historyStructure)
	for name, arrange := range map[string]func(t *testing.T, env *streamlineEnv, r StreamlineRemoveRequest) platform.EventStore{
		"another try saved an event the worker refuses": func(t *testing.T, env *streamlineEnv, r StreamlineRemoveRequest) platform.EventStore {
			return &failingAppends{EventStore: env.events, answer: func(string) error { return errLostReply }, before: func() {
				terminateTreeLockHolder(t, env.pool)
				bad := changeOf(StreamStep{Kind: StreamStepLeave, UserID: testUserUUID(9)})
				bad.Request = StreamlineChangeRequest{Operation: StreamlineOperationRemove, UserID: r.UserID}
				event, err := newTreeEvent(EventTypeStreamlineChanged, bad, nil)
				require.NoError(t, err)
				event.ID = requestEventID(uuid.MustParse(r.Actor.RequestID))
				require.NoError(t, env.events.Append(ctx, stream, 2, []platform.NewEvent{event}))
				rejecter := NewStreamlineWriter(env.events, env.store, env.snapshots, env.engine(t), env.locker)
				rejected, err := rejecter.Reject(ctx, StreamlineRejectRequest{StructureID: historyStructure, EventID: event.ID,
					Actor: testActor, Reason: testReason})
				require.NoError(t, errors.Join(err, rejected.ProjectionErr))
			}}
		},
		"the worker accepts the event, and the rejection is projected": func(t *testing.T, env *streamlineEnv, _ StreamlineRemoveRequest) platform.EventStore {
			return &lostAfter{EventStore: env.events, after: func(saved platform.Event) {
				terminateTreeLockHolder(t, env.pool)
				rejection := appendStreamlineEvent(t, env.events, EventTypeStreamlineEventRejected, streamlineRejectionOf(saved))
				require.NoError(t, env.store.ProjectRejection(ctx, historyStructure, rejection.Version))
			}}
		},
		"the worker accepts the event, and the rejection is only saved": func(t *testing.T, env *streamlineEnv, _ StreamlineRemoveRequest) platform.EventStore {
			return &lostAfter{EventStore: env.events, after: func(saved platform.Event) {
				terminateTreeLockHolder(t, env.pool)
				appendStreamlineEvent(t, env.events, EventTypeStreamlineEventRejected, streamlineRejectionOf(saved))
			}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			env := newCreatedStreamline(t, streamlineSettings())
			env.locker = NewPostgresTreeLocker(env.dsn)
			env.run(t, streamJoin(1, 0, 10))
			r := StreamlineRemoveRequest{StructureID: historyStructure, UserID: testUserUUID(1), Actor: asking(), Reason: testReason}
			env.eventStore = arrange(t, env, r)

			res, err := sendRemove(r)(env.writer(t))

			requireCode(t, err, RefusalRequestRejected)
			assert.NotContains(t, err.Error(), "nothing was appended")
			require.Error(t, res.ReleaseErr)
			assert.Equal(t, WriteResult{Stream: stream, ReleaseErr: res.ReleaseErr}, res)
			env.eventStore = env.events
			_, err = sendRemove(r)(env.writer(t))
			requireCode(t, err, RefusalRequestRejected)
			assert.Len(t, streamEvents(t, env.events, stream), 4)
		})
	}
}

func TestStreamlineWriter_ARepeatWhoseChangeIsRejectedMeanwhileIsRefused(t *testing.T) {
	ctx := context.Background()
	stream := StreamlineStreamName(historyStructure)
	env := newCreatedStreamline(t, streamlineSettings())
	env.locker = NewPostgresTreeLocker(env.dsn)
	env.run(t, streamJoin(1, 0, 10))
	r := StreamlineRemoveRequest{StructureID: historyStructure, UserID: testUserUUID(1), Actor: asking(), Reason: testReason}
	bad := changeOf(StreamStep{Kind: StreamStepLeave, UserID: testUserUUID(9)})
	bad.Request = StreamlineChangeRequest{Operation: StreamlineOperationRemove, UserID: r.UserID}
	event, err := newTreeEvent(EventTypeStreamlineChanged, bad, nil)
	require.NoError(t, err)
	event.ID = requestEventID(uuid.MustParse(r.Actor.RequestID))
	require.NoError(t, env.events.Append(ctx, stream, 2, []platform.NewEvent{event}))
	env.eventStore = &readsFrom{EventStore: env.events, from: 4, after: func() {
		terminateTreeLockHolder(t, env.pool)
		rejecter := NewStreamlineWriter(env.events, env.store, env.snapshots, env.engine(t), env.locker)
		rejected, err := rejecter.Reject(ctx, StreamlineRejectRequest{StructureID: historyStructure, EventID: event.ID,
			Actor: testActor, Reason: testReason})
		require.NoError(t, errors.Join(err, rejected.ProjectionErr))
	}}

	res, err := sendRemove(r)(env.writer(t))

	requireCode(t, err, RefusalRequestRejected)
	require.Error(t, res.ReleaseErr)
	assert.Equal(t, WriteResult{Stream: stream, ReleaseErr: res.ReleaseErr}, res)
	assert.Len(t, streamEvents(t, env.events, stream), 4)
}
