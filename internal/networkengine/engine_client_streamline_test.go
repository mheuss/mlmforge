package networkengine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStreamStep_MarshalsEachKindWithEveryKey(t *testing.T) {
	for _, tc := range []struct {
		step StreamStep
		want string
	}{
		{
			StreamStep{Kind: StreamStepOpenStreams, FirstStreamID: 1, Count: 2, OwnerID: strPtr("u1"), CreatedAt: 5},
			`{"kind":"open_streams","first_stream_id":1,"count":2,"owner_id":"u1","created_at":5}`,
		},
		{
			StreamStep{Kind: StreamStepJoin, UserID: "u2", StreamID: 1, SponsorID: strPtr("u1"), EnrolledAt: 6},
			`{"kind":"join","user_id":"u2","stream_id":1,"sponsor_id":"u1","enrolled_at":6}`,
		},
		{
			StreamStep{Kind: StreamStepJoin, UserID: "u2", StreamID: 1},
			`{"kind":"join","user_id":"u2","stream_id":1,"sponsor_id":null,"enrolled_at":0}`,
		},
		{
			StreamStep{Kind: StreamStepLeave, UserID: "u2"},
			`{"kind":"leave","user_id":"u2"}`,
		},
		{
			StreamStep{Kind: StreamStepSetSponsor, UserIDs: []string{"u2", "u3"}},
			`{"kind":"set_sponsor","user_ids":["u2","u3"],"sponsor_id":null}`,
		},
		{
			StreamStep{Kind: StreamStepSetSponsor, SponsorID: strPtr("u1")},
			`{"kind":"set_sponsor","user_ids":[],"sponsor_id":"u1"}`,
		},
		{
			StreamStep{Kind: StreamStepSetOwner, OwnerID: strPtr("u1")},
			`{"kind":"set_owner","stream_ids":[],"owner_id":"u1"}`,
		},
		{
			StreamStep{Kind: StreamStepSetOwner, StreamIDs: []uint32{1}},
			`{"kind":"set_owner","stream_ids":[1],"owner_id":null}`,
		},
		{
			StreamStep{Kind: StreamStepFreeze, StreamIDs: []uint32{1, 2}},
			`{"kind":"freeze","stream_ids":[1,2]}`,
		},
		{
			StreamStep{Kind: StreamStepUnfreeze, StreamIDs: []uint32{2}},
			`{"kind":"unfreeze","stream_ids":[2]}`,
		},
		{
			StreamStep{Kind: StreamStepCloseStreams},
			`{"kind":"close_streams","stream_ids":[]}`,
		},
	} {
		got, err := json.Marshal(tc.step)
		require.NoError(t, err)
		require.JSONEq(t, tc.want, string(got))
	}
}

func TestStreamStep_RefusesAnUnknownKind(t *testing.T) {
	_, err := json.Marshal([]StreamStep{{Kind: "teleport"}})
	require.ErrorContains(t, err, `stream step kind "teleport" is unknown`)
}

func TestEngineClient_StreamChange_SendsStepsAndNeedsTheAnswer(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		op, answer, wantParams string
		call                   func(*EngineClient) error
	}{
		{
			"check_stream_change", "checked", `{"structure":"s","steps":[]}`,
			func(c *EngineClient) error { return c.CheckStreamChange(ctx, "s", nil) },
		},
		{
			"apply_stream_change", "applied", `{"structure":"s","steps":[{"kind":"leave","user_id":"u2"}],"event_id":"e-1"}`,
			func(c *EngineClient) error {
				return c.ApplyStreamChange(ctx, "s", []StreamStep{{Kind: StreamStepLeave, UserID: "u2"}}, "e-1")
			},
		},
	} {
		mock := &mockTransport{response: json.RawMessage(`{"` + tc.answer + `":true}`)}
		require.NoError(t, tc.call(newEngineClientWithTransport(mock)), tc.op)
		require.Equal(t, tc.op, mock.lastOp)
		require.JSONEq(t, tc.wantParams, string(mock.lastParams), tc.op)

		for _, body := range []string{`{}`, `{"` + tc.answer + `":false}`, `{"` + tc.answer + `":null}`} {
			err := tc.call(newEngineClientWithTransport(&mockTransport{response: json.RawMessage(body)}))
			require.ErrorContains(t, err, `"`+tc.answer+`" is not true`, "%s answered %s", tc.op, body)
		}
	}
}

func TestEngineClient_CreateEmptyStreamline_SendsNoSettings(t *testing.T) {
	mock := &mockTransport{response: json.RawMessage(`{"created":true}`)}
	require.NoError(t, newEngineClientWithTransport(mock).CreateEmptyStreamline(context.Background(), "s"))
	require.Equal(t, "create_streamline", mock.lastOp)
	require.JSONEq(t, `{"structure":"s"}`, string(mock.lastParams))
}

const (
	viewBody = `{"next_stream_id":3,"member_count":2,"people":[` +
		`{"user_id":"u1","sponsor_id":null,"recruits":["u2"],"streams":[{"id":1,"owned":true,"frozen":false,"created_at":5,"member_count":2}]}]}`
	stateBody = `{"next_stream_id":3,"streams":[` +
		`{"id":1,"owner_id":null,"frozen":false,"created_at":5,"people":[{"user_id":"u2","enrolled_at":6}]}],` +
		`"sponsors":[{"user_id":"u3","sponsor_id":"u4"}]}`
)

func TestEngineClient_GetStreamlineView_DecodesAView(t *testing.T) {
	mock := &mockTransport{response: json.RawMessage(viewBody)}
	client := newEngineClientWithTransport(mock)

	got, err := client.GetStreamlineView(context.Background(), "s", []string{"u1"}, true)

	require.NoError(t, err)
	require.JSONEq(t, `{"structure":"s","user_ids":["u1"],"include_recruits":true}`, string(mock.lastParams))
	require.Equal(t, &StreamlineView{NextStreamID: 3, MemberCount: 2, People: []StreamlinePerson{{
		UserID:   "u1",
		Recruits: []string{"u2"},
		Streams:  []StreamSeat{{ID: 1, Owned: true, CreatedAt: 5, MemberCount: 2}},
	}}}, got)
}

func TestEngineClient_GetStreamlineView_NeedsRecruitsOnlyWhenAsked(t *testing.T) {
	body := strings.Replace(viewBody, `"recruits":["u2"]`, `"recruits":null`, 1)
	mock := &mockTransport{response: json.RawMessage(body)}
	client := newEngineClientWithTransport(mock)

	got, err := client.GetStreamlineView(context.Background(), "s", nil, false)
	require.NoError(t, err)
	require.JSONEq(t, `{"structure":"s","user_ids":[],"include_recruits":false}`, string(mock.lastParams))
	require.Nil(t, got.People[0].Recruits)

	_, err = client.GetStreamlineView(context.Background(), "s", nil, true)
	require.EqualError(t, err, `get_streamline_view: people entry 0 has no value for "recruits"`)
}

func TestEngineClient_GetStreamline_DecodesAState(t *testing.T) {
	client := newEngineClientWithTransport(&mockTransport{response: json.RawMessage(stateBody)})

	got, err := client.GetStreamline(context.Background(), "s")

	require.NoError(t, err)
	require.Equal(t, &StreamlineState{
		NextStreamID: 3,
		Streams:      []StreamState{{ID: 1, CreatedAt: 5, People: []StreamPerson{{UserID: "u2", EnrolledAt: 6}}}},
		Sponsors:     []StreamlineSponsor{{UserID: "u3", SponsorID: "u4"}},
	}, got)
}

func TestEngineClient_GetStreamlineView_LeavesOutRecruitsItDidNotAskFor(t *testing.T) {
	client := newEngineClientWithTransport(&mockTransport{response: json.RawMessage(viewBody)})

	got, err := client.GetStreamlineView(context.Background(), "s", []string{"u1"}, false)

	require.NoError(t, err)
	require.Nil(t, got.People[0].Recruits)
}

func TestEngineClient_StreamlineReads_KeepSponsorsOwnersAndFrozenFlags(t *testing.T) {
	ctx := context.Background()
	set := strings.NewReplacer(`"sponsor_id":null`, `"sponsor_id":"u0"`, `"owner_id":null`, `"owner_id":"u2"`, `"frozen":false`, `"frozen":true`)

	view, err := newEngineClientWithTransport(&mockTransport{response: json.RawMessage(set.Replace(viewBody))}).
		GetStreamlineView(ctx, "s", []string{"u1"}, true)
	require.NoError(t, err)
	require.Equal(t, strPtr("u0"), view.People[0].SponsorID)
	require.True(t, view.People[0].Streams[0].Frozen)

	state, err := newEngineClientWithTransport(&mockTransport{response: json.RawMessage(set.Replace(stateBody))}).
		GetStreamline(ctx, "s")
	require.NoError(t, err)
	require.Equal(t, strPtr("u2"), state.Streams[0].OwnerID)
	require.True(t, state.Streams[0].Frozen)
}

func TestEngineClient_StreamlineReads_RefuseAnAbsentKey(t *testing.T) {
	ctx := context.Background()
	view := func(c *EngineClient) error {
		_, err := c.GetStreamlineView(ctx, "s", nil, true)
		return err
	}
	state := func(c *EngineClient) error {
		_, err := c.GetStreamline(ctx, "s")
		return err
	}
	for _, tc := range []struct {
		body, remove, want string
		call               func(*EngineClient) error
	}{
		{viewBody, `"next_stream_id":3,`, `get_streamline_view: response has no value for "next_stream_id"`, view},
		{viewBody, `"member_count":2,`, `get_streamline_view: response has no value for "member_count"`, view},
		{viewBody, `"user_id":"u1",`, `get_streamline_view: people entry 0 has no value for "user_id"`, view},
		{viewBody, `"sponsor_id":null,`, `get_streamline_view: people entry 0 has no value for "sponsor_id"`, view},
		{viewBody, `"recruits":["u2"],`, `get_streamline_view: people entry 0 has no value for "recruits"`, view},
		{viewBody, `"id":1,`, `get_streamline_view: people entry 0 stream 0 has no value for "id"`, view},
		{viewBody, `"owned":true,`, `get_streamline_view: people entry 0 stream 0 has no value for "owned"`, view},
		{viewBody, `"frozen":false,`, `get_streamline_view: people entry 0 stream 0 has no value for "frozen"`, view},
		{viewBody, `"created_at":5,`, `get_streamline_view: people entry 0 stream 0 has no value for "created_at"`, view},
		{viewBody, `,"member_count":2}`, `get_streamline_view: people entry 0 stream 0 has no value for "member_count"`, view},
		{stateBody, `"next_stream_id":3,`, `get_streamline: response has no value for "next_stream_id"`, state},
		{stateBody, `"id":1,`, `get_streamline: streams entry 0 has no value for "id"`, state},
		{stateBody, `"owner_id":null,`, `get_streamline: streams entry 0 has no value for "owner_id"`, state},
		{stateBody, `"frozen":false,`, `get_streamline: streams entry 0 has no value for "frozen"`, state},
		{stateBody, `"created_at":5,`, `get_streamline: streams entry 0 has no value for "created_at"`, state},
		{stateBody, `"user_id":"u2",`, `get_streamline: streams entry 0 person 0 has no value for "user_id"`, state},
		{stateBody, `,"enrolled_at":6`, `get_streamline: streams entry 0 person 0 has no value for "enrolled_at"`, state},
		{stateBody, `"user_id":"u3",`, `get_streamline: sponsors entry 0 has no value for "user_id"`, state},
		{stateBody, `,"sponsor_id":"u4"`, `get_streamline: sponsors entry 0 has no value for "sponsor_id"`, state},
	} {
		put := ""
		if strings.HasSuffix(tc.remove, "}") {
			put = "}"
		}
		body := strings.Replace(tc.body, tc.remove, put, 1)
		require.NotEqual(t, tc.body, body, "%s is not in the body", tc.remove)
		err := tc.call(newEngineClientWithTransport(&mockTransport{response: json.RawMessage(body)}))
		require.EqualError(t, err, tc.want)
	}
	for _, tc := range []struct {
		body, want string
		call       func(*EngineClient) error
	}{
		{`{"next_stream_id":1,"member_count":0}`, `get_streamline_view: response has no value for "people"`, view},
		{
			`{"next_stream_id":1,"streams":[],"sponsors":[{"user_id":"u3","sponsor_id":null}]}`,
			`get_streamline: sponsors entry 0 has no value for "sponsor_id"`, state,
		},
		{
			`{"next_stream_id":1,"member_count":1,"people":[{"user_id":"u1","sponsor_id":null,"recruits":[]}]}`,
			`get_streamline_view: people entry 0 has no value for "streams"`, view,
		},
		{`{"next_stream_id":1,"sponsors":[]}`, `get_streamline: response has no value for "streams"`, state},
		{`{"next_stream_id":1,"streams":[]}`, `get_streamline: response has no value for "sponsors"`, state},
		{
			`{"next_stream_id":2,"streams":[{"id":1,"owner_id":null,"frozen":false,"created_at":5}],"sponsors":[]}`,
			`get_streamline: streams entry 0 has no value for "people"`, state,
		},
	} {
		err := tc.call(newEngineClientWithTransport(&mockTransport{response: json.RawMessage(tc.body)}))
		require.EqualError(t, err, tc.want)
	}
}
