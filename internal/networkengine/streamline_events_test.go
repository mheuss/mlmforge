package networkengine

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mlmforge/mlmforge/internal/platform"
)

// createdPayload is the payload of a well-formed created event.
func createdPayload() StreamlineCreatedPayload {
	s := streamlineSettings()
	return StreamlineCreatedPayload{Schema: streamlineSchema, StructureID: historyStructure, AssignmentMode: s.AssignmentMode,
		EnrollmentStreamChoice: &s.EnrollmentStreamChoice, FreezeOnDemotion: s.FreezeOnDemotion, CreatedAt: writeTime}
}

// appendStreamlineEvent appends an event to the streamline's stream.
func appendStreamlineEvent(t *testing.T, events platform.EventStore, eventType string, payload any) platform.Event {
	t.Helper()
	ctx, stream := context.Background(), StreamlineStreamName(historyStructure)
	last, err := events.ReadLastEvent(ctx, stream)
	require.NoError(t, err)
	var expected int64
	if last != nil {
		expected = last.Version
	}
	event, err := newTreeEvent(eventType, payload, nil)
	require.NoError(t, err)
	require.NoError(t, events.Append(ctx, stream, expected, []platform.NewEvent{event}))
	return lastEvent(t, events, stream)
}

// changeOf returns a changed payload with steps.
func changeOf(steps ...StreamStep) StreamlineChangedPayload {
	return StreamlineChangedPayload{Schema: streamlineSchema, StructureID: historyStructure, ChangedAt: writeTime, Policy: policyNameV1, Steps: steps}
}

// streamlineRejectionOf returns the payload that rejects ev.
func streamlineRejectionOf(ev platform.Event) StreamlineEventRejectedPayload {
	return StreamlineEventRejectedPayload{StructureID: historyStructure, RejectedEventID: ev.ID, RejectedVersion: ev.Version,
		RejectedType: ev.Type, Reason: testReason}
}

// savedEvent returns an event of eventType at version, whose payload is edit
// applied to the JSON form of payload.
func savedEvent(t *testing.T, eventType string, version int64, payload any, edit func(map[string]any)) platform.Event {
	t.Helper()
	data, err := json.Marshal(payload)
	require.NoError(t, err)
	fields := map[string]any{}
	require.NoError(t, json.Unmarshal(data, &fields))
	if edit != nil {
		edit(fields)
	}
	data, err = json.Marshal(fields)
	require.NoError(t, err)
	return platform.Event{ID: uuid.NewString(), Stream: StreamlineStreamName(historyStructure), Version: version, Type: eventType, Payload: data}
}

func set(field string, value any) func(map[string]any) {
	return func(fields map[string]any) { fields[field] = value }
}

func without(field string) func(map[string]any) {
	return func(fields map[string]any) { delete(fields, field) }
}

func TestReadStreamlineCreated(t *testing.T) {
	read := func(version int64, edit func(map[string]any)) (StreamlineCreatedPayload, error) {
		return readStreamlineCreated(savedEvent(t, EventTypeStreamlineCreated, version, createdPayload(), edit))
	}
	created, err := read(1, nil)
	require.NoError(t, err)
	assert.Equal(t, streamlineSettings(), created.settings())
	assert.Equal(t, writeTime, created.CreatedAt)
	for want, tc := range map[string]struct {
		version int64
		edit    func(map[string]any)
	}{
		"is at version 2, not 1":                  {2, nil},
		"has schema 0, not 1":                     {1, without("schema")},
		"has schema 2, not 1":                     {1, set("schema", 2)},
		"has no enrollment_stream_choice":         {1, without("enrollment_stream_choice")},
		"has no created_at":                       {1, without("created_at")},
		`assignment mode "" is unknown`:           {1, without("assignment_mode")},
		`freeze on demotion "thaw" is unknown`:    {1, set("freeze_on_demotion", "thaw")},
		`names structure_id "` + writerTree + `"`: {1, set("structure_id", writerTree)},
		"unmarshal the payload":                   {1, set("schema", "one")},
	} {
		_, err := read(tc.version, tc.edit)
		assert.ErrorContains(t, err, want)
	}
}

func TestReadStreamlineChanged(t *testing.T) {
	user := testUserUUID(1)
	step := StreamStep{Kind: StreamStepJoin, UserID: user, StreamID: 1, SponsorID: &absentSponsor, EnrolledAt: 10}
	read := func(edit func(map[string]any)) (StreamlineChangedPayload, error) {
		return readStreamlineChanged(savedEvent(t, EventTypeStreamlineChanged, 2, changeOf(step), edit))
	}
	changed, err := read(nil)
	require.NoError(t, err)
	want := changeOf(step)
	want.Policy = ""
	assert.Equal(t, want, changed)
	changed, err = read(func(fields map[string]any) { fields["policy"], fields["request"] = 2, "swap" })
	require.NoError(t, err, "a policy and a request of other JSON types")
	assert.Equal(t, want, changed)
	loose := "{" + user + "}"
	withStep := func(fields map[string]any) func(map[string]any) { return set("steps", []any{fields}) }
	for want, edit := range map[string]func(map[string]any){
		"has schema 0, not 1":                     without("schema"),
		"has no steps":                            without("steps"),
		"has no changed_at":                       without("changed_at"),
		`names structure_id "` + writerTree + `"`: set("structure_id", writerTree),
		"unmarshal the payload":                   withStep(map[string]any{"kind": "swap"}),
		`step 0 (leave) names "` + loose + `", which is not a canonical UUID`: withStep(map[string]any{"kind": "leave", "user_id": loose}),
		`step 0 (join) names "` + loose + `", which is not a canonical UUID`: withStep(
			map[string]any{"kind": "join", "user_id": loose, "stream_id": 1, "sponsor_id": nil, "enrolled_at": 10}),
		`step 0 (set_sponsor) names "nope", which is not a canonical UUID`: withStep(
			map[string]any{"kind": "set_sponsor", "user_ids": []string{user, "nope"}, "sponsor_id": nil}),
		`step 0 (set_sponsor) names "", which is not a canonical UUID`: withStep(
			map[string]any{"kind": "set_sponsor", "user_ids": []string{user}, "sponsor_id": ""}),
		`step 0 (set_owner) names "x", which is not a canonical UUID`: withStep(
			map[string]any{"kind": "set_owner", "stream_ids": []int{1}, "owner_id": "x"}),
	} {
		_, err := read(edit)
		assert.ErrorContains(t, err, want)
	}
}

func TestReadStreamlineChanged_RefusesATimeOutsideTheYearsAnEventCanHold(t *testing.T) {
	user := testUserUUID(1)
	first := time.Date(0, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	last := time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC).Unix()
	for at, held := range map[int64]bool{
		first: true, last: true,
		first - 1: false, last + 1: false, -300_000_000_000: false, 9_400_000_000_000: false,
	} {
		for _, step := range []StreamStep{
			{Kind: StreamStepJoin, UserID: user, StreamID: 1, EnrolledAt: at},
			{Kind: StreamStepOpenStreams, FirstStreamID: 1, Count: 1, OwnerID: &user, CreatedAt: at},
		} {
			_, err := readStreamlineChanged(savedEvent(t, EventTypeStreamlineChanged, 2, changeOf(step), nil))
			if held {
				assert.NoError(t, err, "%s at %d", step.Kind, at)
				continue
			}
			assert.ErrorContains(t, err, fmt.Sprintf("step 0 (%s) holds time %d, which is outside the years 0 to 9999", step.Kind, at))
		}
	}
}
