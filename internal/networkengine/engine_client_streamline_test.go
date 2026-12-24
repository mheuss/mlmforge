package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStreamStep_WritesAndReadsEachKindWithEveryKey(t *testing.T) {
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

		read := StreamStep{UserID: "stale", CreatedAt: 99}
		require.NoError(t, json.Unmarshal(got, &read), tc.want)
		want := tc.step
		if want.UserIDs == nil && read.UserIDs != nil {
			want.UserIDs = []string{}
		}
		if want.StreamIDs == nil && read.StreamIDs != nil {
			want.StreamIDs = []uint32{}
		}
		require.Equal(t, want, read)

		for _, key := range []string{
			"first_stream_id", "count", "created_at", "user_id", "user_ids", "stream_id", "stream_ids", "enrolled_at", "sponsor_id", "owner_id",
		} {
			var body map[string]any
			require.NoError(t, json.Unmarshal(got, &body))
			if _, taken := body[key]; !taken {
				continue
			}
			body[key] = nil
			withNull, err := json.Marshal(body)
			require.NoError(t, err)
			delete(body, key)
			without, err := json.Marshal(body)
			require.NoError(t, err)

			refusal := fmt.Sprintf("stream step %q has no value for %q", tc.step.Kind, key)
			require.ErrorContains(t, json.Unmarshal(without, &StreamStep{}), refusal)
			if key == "sponsor_id" || (key == "owner_id" && tc.step.Kind == StreamStepSetOwner) {
				require.NoError(t, json.Unmarshal(withNull, &StreamStep{}))
			} else {
				require.ErrorContains(t, json.Unmarshal(withNull, &StreamStep{}), refusal)
			}
		}
	}
}

func TestStreamStep_RefusesToReadABadStep(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{`null`, `stream step kind "" is unknown`},
		{`{"user_id":"u2"}`, `stream step kind "" is unknown`},
		{`{"kind":"teleport"}`, `stream step kind "teleport" is unknown`},
		{`{"kind":"leave"}`, `stream step "leave" has no value for "user_id"`},
		{`{"kind":"leave","user_id":null}`, `stream step "leave" has no value for "user_id"`},
		{`{"kind":"join","user_id":"u2","stream_id":1,"enrolled_at":6}`, `stream step "join" has no value for "sponsor_id"`},
		{`{"kind":"open_streams","first_stream_id":1,"count":2,"owner_id":null,"created_at":5}`, `stream step "open_streams" has no value for "owner_id"`},
		{`{"kind":"set_owner","stream_ids":[1]}`, `stream step "set_owner" has no value for "owner_id"`},
		{`{"kind":"freeze","stream_ids":null}`, `stream step "freeze" has no value for "stream_ids"`},
		{`{"kind":"freeze","stream_ids":[1, null]}`, `stream step "freeze" "stream_ids" entry 1 is null`},
		{`{"kind":"set_sponsor","user_ids":[null],"sponsor_id":null}`, `stream step "set_sponsor" "user_ids" entry 0 is null`},
		{`{"kind":"leave","user_id":"u2","stream_id":1,"count":2}`, `stream step "leave" does not take "count"`},
		{`{"kind":"leave","user_id":7}`, `stream step "leave" "user_id": json: cannot unmarshal number`},
		{`{"kind":"freeze","stream_ids":[4294967296]}`, `stream step "freeze" "stream_ids": json: cannot unmarshal number 4294967296`},
	} {
		var step StreamStep
		require.ErrorContains(t, json.Unmarshal([]byte(tc.body), &step), tc.want, tc.body)
	}
}

func TestStreamStep_RefusesAnUnknownKind(t *testing.T) {
	_, err := json.Marshal([]StreamStep{{Kind: "teleport"}})
	require.ErrorContains(t, err, `stream step kind "teleport" is unknown`)
}

func TestStreamStep_RefusesToWriteOpenStreamsWithNoOwner(t *testing.T) {
	step := StreamStep{Kind: StreamStepOpenStreams, FirstStreamID: 1, Count: 2, CreatedAt: 5}
	_, err := json.Marshal(step)
	require.ErrorContains(t, err, `stream step "open_streams" has no value for "owner_id"`)

	mock := &mockTransport{response: json.RawMessage(`{"checked":true}`)}
	err = newEngineClientWithTransport(mock).CheckStreamChange(context.Background(), "s", []StreamStep{step})
	require.ErrorContains(t, err, `stream step "open_streams" has no value for "owner_id"`)
	require.Empty(t, mock.lastOp)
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
			"apply_stream_change", "applied", `{"structure":"s","steps":[],"event_id":"e-1"}`,
			func(c *EngineClient) error { return c.ApplyStreamChange(ctx, "s", nil, "e-1") },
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

	for _, body := range []string{`{}`, `{"created":false}`, `null`} {
		err := newEngineClientWithTransport(&mockTransport{response: json.RawMessage(body)}).CreateEmptyStreamline(context.Background(), "s")
		require.ErrorContains(t, err, `"created" is not true`, body)
	}
}

func TestEngineClient_StreamlineCalls_ReturnTheEnginesError(t *testing.T) {
	ctx := context.Background()
	refused := errors.New("refused")
	client := newEngineClientWithTransport(&mockTransport{err: refused})

	require.ErrorIs(t, client.CreateEmptyStreamline(ctx, "s"), refused)
	require.ErrorIs(t, client.CheckStreamChange(ctx, "s", nil), refused)
	require.ErrorIs(t, client.ApplyStreamChange(ctx, "s", nil, "e-1"), refused)
	_, err := client.GetStreamlineView(ctx, "s", nil, true)
	require.ErrorIs(t, err, refused)
	_, err = client.GetStreamline(ctx, "s")
	require.ErrorIs(t, err, refused)
}

const (
	viewBody = `{"next_stream_id":3,"member_count":2,"people":[` +
		`{"user_id":"u1","sponsor_id":null,"recruits":["u2","u3"],"streams":[` +
		`{"id":1,"owned":true,"frozen":false,"created_at":5,"member_count":2},` +
		`{"id":2,"owned":false,"frozen":true,"created_at":7,"member_count":4}]},` +
		`{"user_id":"u2","sponsor_id":"u1","recruits":[],"streams":[` +
		`{"id":1,"owned":false,"frozen":false,"created_at":5,"member_count":2}]}]}`
	stateBody = `{"next_stream_id":4,"streams":[` +
		`{"id":1,"owner_id":null,"frozen":false,"created_at":5,"people":[{"user_id":"u2","enrolled_at":6},{"user_id":"u3","enrolled_at":8}]},` +
		`{"id":3,"owner_id":"u5","frozen":true,"created_at":9,"people":[{"user_id":"u5","enrolled_at":9}]}],` +
		`"sponsors":[{"user_id":"u7","sponsor_id":"u4"},{"user_id":"u8","sponsor_id":"u6"}]}`
)

func TestEngineClient_GetStreamlineView_DecodesAView(t *testing.T) {
	mock := &mockTransport{response: json.RawMessage(viewBody)}
	client := newEngineClientWithTransport(mock)

	got, err := client.GetStreamlineView(context.Background(), "s", []string{"u1"}, true)

	require.NoError(t, err)
	require.JSONEq(t, `{"structure":"s","user_ids":["u1"],"include_recruits":true}`, string(mock.lastParams))
	require.Equal(t, "get_streamline_view", mock.lastOp)
	require.Equal(t, &StreamlineView{NextStreamID: 3, MemberCount: 2, People: []StreamlinePerson{
		{UserID: "u1", Recruits: []string{"u2", "u3"}, Streams: []StreamSeat{
			{ID: 1, Owned: true, CreatedAt: 5, MemberCount: 2},
			{ID: 2, Frozen: true, CreatedAt: 7, MemberCount: 4},
		}},
		{UserID: "u2", SponsorID: strPtr("u1"), Recruits: []string{}, Streams: []StreamSeat{
			{ID: 1, CreatedAt: 5, MemberCount: 2},
		}},
	}}, got)
}

func TestEngineClient_GetStreamlineView_NeedsRecruitsOnlyWhenAsked(t *testing.T) {
	body := strings.Replace(viewBody, `"recruits":["u2","u3"]`, `"recruits":null`, 1)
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
	mock := &mockTransport{response: json.RawMessage(stateBody)}

	got, err := newEngineClientWithTransport(mock).GetStreamline(context.Background(), "s")

	require.NoError(t, err)
	require.Equal(t, "get_streamline", mock.lastOp)
	require.JSONEq(t, `{"structure":"s"}`, string(mock.lastParams))
	require.Equal(t, &StreamlineState{
		NextStreamID: 4,
		Streams: []StreamState{
			{ID: 1, CreatedAt: 5, People: []StreamPerson{{UserID: "u2", EnrolledAt: 6}, {UserID: "u3", EnrolledAt: 8}}},
			{ID: 3, OwnerID: strPtr("u5"), Frozen: true, CreatedAt: 9, People: []StreamPerson{{UserID: "u5", EnrolledAt: 9}}},
		},
		Sponsors: []StreamlineSponsor{{UserID: "u7", SponsorID: "u4"}, {UserID: "u8", SponsorID: "u6"}},
	}, got)
}

func TestEngineClient_GetStreamlineView_LeavesOutRecruitsItDidNotAskFor(t *testing.T) {
	client := newEngineClientWithTransport(&mockTransport{response: json.RawMessage(viewBody)})

	got, err := client.GetStreamlineView(context.Background(), "s", []string{"u1"}, false)

	require.NoError(t, err)
	require.Nil(t, got.People[0].Recruits)
}

func TestEngineClient_StreamlineReads_RefuseAnEmptyID(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct{ body, id, empty, want string }{
		{viewBody, `"user_id":"u1"`, `"user_id":""`, `get_streamline_view: people entry 0 has no value for "user_id"`},
		{viewBody, `"sponsor_id":null`, `"sponsor_id":""`, `get_streamline_view: people entry 0 has no value for "sponsor_id"`},
		{viewBody, `["u2","u3"]`, `["u2",null]`, `get_streamline_view: people entry 0 recruits entry 1 is empty or null`},
		{viewBody, `["u2","u3"]`, `["","u3"]`, `get_streamline_view: people entry 0 recruits entry 0 is empty or null`},
		{stateBody, `"owner_id":null`, `"owner_id":""`, `get_streamline: streams entry 0 has no value for "owner_id"`},
		{stateBody, `"user_id":"u3"`, `"user_id":""`, `get_streamline: streams entry 0 person 1 has no value for "user_id"`},
		{stateBody, `"user_id":"u7"`, `"user_id":""`, `get_streamline: sponsors entry 0 has no value for "user_id"`},
		{stateBody, `"sponsor_id":"u6"`, `"sponsor_id":""`, `get_streamline: sponsors entry 1 has no value for "sponsor_id"`},
	} {
		body := strings.Replace(tc.body, tc.id, tc.empty, 1)
		require.NotEqual(t, tc.body, body, "%s is not in the body", tc.id)
		client := newEngineClientWithTransport(&mockTransport{response: json.RawMessage(body)})
		var err error
		if tc.body == viewBody {
			_, err = client.GetStreamlineView(ctx, "s", nil, true)
		} else {
			_, err = client.GetStreamline(ctx, "s")
		}
		require.EqualError(t, err, tc.want)
	}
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
		{viewBody, `"recruits":["u2","u3"],`, `get_streamline_view: people entry 0 has no value for "recruits"`, view},
		{viewBody, `"id":1,`, `get_streamline_view: people entry 0 stream 0 has no value for "id"`, view},
		{viewBody, `"owned":true,`, `get_streamline_view: people entry 0 stream 0 has no value for "owned"`, view},
		{viewBody, `"frozen":false,`, `get_streamline_view: people entry 0 stream 0 has no value for "frozen"`, view},
		{viewBody, `"created_at":5,`, `get_streamline_view: people entry 0 stream 0 has no value for "created_at"`, view},
		{viewBody, `,"member_count":2}`, `get_streamline_view: people entry 0 stream 0 has no value for "member_count"`, view},
		{stateBody, `"next_stream_id":4,`, `get_streamline: response has no value for "next_stream_id"`, state},
		{stateBody, `"id":1,`, `get_streamline: streams entry 0 has no value for "id"`, state},
		{stateBody, `"owner_id":null,`, `get_streamline: streams entry 0 has no value for "owner_id"`, state},
		{stateBody, `"frozen":false,`, `get_streamline: streams entry 0 has no value for "frozen"`, state},
		{stateBody, `"created_at":5,`, `get_streamline: streams entry 0 has no value for "created_at"`, state},
		{stateBody, `"user_id":"u2",`, `get_streamline: streams entry 0 person 0 has no value for "user_id"`, state},
		{stateBody, `,"enrolled_at":6`, `get_streamline: streams entry 0 person 0 has no value for "enrolled_at"`, state},
		{stateBody, `"user_id":"u7",`, `get_streamline: sponsors entry 0 has no value for "user_id"`, state},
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
