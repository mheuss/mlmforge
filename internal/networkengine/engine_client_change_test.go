package networkengine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func int64Ptr(i int64) *int64 { return &i }

const fullApplyResult = `{
	"tombstoned": ["u3", "u2"],
	"moved": [{"user_id": "u7", "parent_id": "u1", "position": 4, "depth": 1}],
	"detached_subtrees": [{"step_index": 2, "to_tank": false, "members": [
		{"user_id": "u3", "sponsor_id": "u2", "enrolled_at": 3},
		{"user_id": "u2", "sponsor_id": null, "enrolled_at": 2}
	]}]
}`

func TestEngineClient_ApplyChange_SendsTheStepsAndEventID(t *testing.T) {
	mock := &mockTransport{response: json.RawMessage(`{"tombstoned":[],"moved":[],"detached_subtrees":[]}`)}
	client := newEngineClientWithTransport(mock)
	pos := 1
	steps := []ChangeStep{{Kind: StepPlace, UserID: "u2", ParentID: strPtr("u1"), Position: &pos, SponsorID: strPtr("u1"), EnrolledAt: int64Ptr(2)}}

	if _, err := client.ApplyChange(context.Background(), "s", steps, "e-1"); err != nil {
		t.Fatalf("ApplyChange: %v", err)
	}
	if mock.lastOp != "apply_change" {
		t.Errorf("op = %q, want apply_change", mock.lastOp)
	}
	var params struct {
		Structure string           `json:"structure"`
		EventID   string           `json:"event_id"`
		Steps     []map[string]any `json:"steps"`
	}
	if err := json.Unmarshal(mock.lastParams, &params); err != nil {
		t.Fatalf("decode params: %v", err)
	}
	if params.Structure != "s" || params.EventID != "e-1" {
		t.Errorf("params = %s", mock.lastParams)
	}
	want := map[string]any{"kind": "place", "user_id": "u2", "parent_id": "u1", "position": float64(1), "sponsor_id": "u1", "enrolled_at": float64(2)}
	if len(params.Steps) != 1 || len(params.Steps[0]) != len(want) {
		t.Fatalf("steps = %v, want one step %v", params.Steps, want)
	}
	for k, v := range want {
		if params.Steps[0][k] != v {
			t.Errorf("step %s = %v, want %v", k, params.Steps[0][k], v)
		}
	}
}

func TestEngineClient_ApplyChange_DecodesAFullResult(t *testing.T) {
	client := newEngineClientWithTransport(&mockTransport{response: json.RawMessage(fullApplyResult)})
	got, err := client.ApplyChange(context.Background(), "s", nil, "e-1")
	if err != nil {
		t.Fatalf("ApplyChange: %v", err)
	}
	if len(got.Tombstoned) != 2 || got.Tombstoned[0] != "u3" || got.Tombstoned[1] != "u2" {
		t.Errorf("tombstoned = %v", got.Tombstoned)
	}
	if len(got.Moved) != 1 {
		t.Fatalf("moved = %v", got.Moved)
	}
	m := got.Moved[0]
	if m.UserID != "u7" || m.ParentID != "u1" || m.Position == nil || *m.Position != 4 || m.Depth != 1 {
		t.Errorf("moved[0] = %+v", m)
	}
	if len(got.DetachedSubtrees) != 1 {
		t.Fatalf("detached_subtrees = %v", got.DetachedSubtrees)
	}
	d := got.DetachedSubtrees[0]
	if d.StepIndex != 2 || d.ToTank || len(d.Members) != 2 {
		t.Fatalf("detached_subtrees[0] = %+v", d)
	}
	if d.Members[0].UserID != "u3" || d.Members[0].SponsorID == nil || *d.Members[0].SponsorID != "u2" || d.Members[0].EnrolledAt != 3 {
		t.Errorf("members[0] = %+v", d.Members[0])
	}
	if d.Members[1].UserID != "u2" || d.Members[1].SponsorID != nil || d.Members[1].EnrolledAt != 2 {
		t.Errorf("members[1] = %+v", d.Members[1])
	}
}

func TestEngineClient_ApplyChange_RefusesAResponseMissingAKey(t *testing.T) {
	for _, key := range []string{"tombstoned", "moved", "detached_subtrees"} {
		for _, absent := range []bool{true, false} {
			label := key + " null"
			if absent {
				label = key + " absent"
			}
			t.Run(label, func(t *testing.T) {
				var full map[string]any
				if err := json.Unmarshal([]byte(fullApplyResult), &full); err != nil {
					t.Fatal(err)
				}
				if absent {
					delete(full, key)
				} else {
					full[key] = nil
				}
				body, _ := json.Marshal(full)
				client := newEngineClientWithTransport(&mockTransport{response: body})
				_, err := client.ApplyChange(context.Background(), "s", nil, "e-1")
				if err == nil || !strings.Contains(err.Error(), `"`+key+`" is absent or null`) {
					t.Fatalf("err = %v, want one naming %q", err, key)
				}
			})
		}
	}
}

func TestEngineClient_ApplyChange_RefusesANullTombstone(t *testing.T) {
	body := `{"tombstoned":["u3",null],"moved":[],"detached_subtrees":[]}`
	client := newEngineClientWithTransport(&mockTransport{response: json.RawMessage(body)})
	_, err := client.ApplyChange(context.Background(), "s", nil, "e-1")
	if err == nil || !strings.Contains(err.Error(), "tombstoned entry 1 is empty or null") {
		t.Fatalf("err = %v, want one naming tombstoned entry 1", err)
	}
}

func TestEngineClient_ApplyChange_SendsPositionZeroAndToTankFalse(t *testing.T) {
	mock := &mockTransport{response: json.RawMessage(`{"tombstoned":[],"moved":[],"detached_subtrees":[]}`)}
	client := newEngineClientWithTransport(mock)
	zero, no := 0, false
	steps := []ChangeStep{
		{Kind: StepMove, UserID: "u2", ParentID: strPtr("u1"), Position: &zero},
		{Kind: StepDetachSubtree, UserID: "u3", ToTank: &no},
	}
	if _, err := client.ApplyChange(context.Background(), "s", steps, "e-1"); err != nil {
		t.Fatalf("ApplyChange: %v", err)
	}
	var params map[string]json.RawMessage
	if err := json.Unmarshal(mock.lastParams, &params); err != nil {
		t.Fatalf("decode params: %v", err)
	}
	want := `[{"kind":"move","user_id":"u2","parent_id":"u1","position":0},{"kind":"detach_subtree","user_id":"u3","to_tank":false}]`
	if string(params["steps"]) != want {
		t.Errorf("steps = %s, want %s", params["steps"], want)
	}
}

func TestEngineClient_ApplyChange_RefusesAnEntryMissingARequiredField(t *testing.T) {
	cases := []struct {
		name  string
		field string
		edit  func(r map[string]any) map[string]any
	}{
		{"moved user_id", "user_id", func(r map[string]any) map[string]any { return r["moved"].([]any)[0].(map[string]any) }},
		{"moved parent_id", "parent_id", func(r map[string]any) map[string]any { return r["moved"].([]any)[0].(map[string]any) }},
		{"moved depth", "depth", func(r map[string]any) map[string]any { return r["moved"].([]any)[0].(map[string]any) }},
		{"detached step_index", "step_index", func(r map[string]any) map[string]any { return r["detached_subtrees"].([]any)[0].(map[string]any) }},
		{"detached to_tank", "to_tank", func(r map[string]any) map[string]any { return r["detached_subtrees"].([]any)[0].(map[string]any) }},
		{"detached members", "members", func(r map[string]any) map[string]any { return r["detached_subtrees"].([]any)[0].(map[string]any) }},
		{"member user_id", "user_id", func(r map[string]any) map[string]any {
			return r["detached_subtrees"].([]any)[0].(map[string]any)["members"].([]any)[0].(map[string]any)
		}},
		{"member enrolled_at", "enrolled_at", func(r map[string]any) map[string]any {
			return r["detached_subtrees"].([]any)[0].(map[string]any)["members"].([]any)[0].(map[string]any)
		}},
	}
	for _, tc := range cases {
		for _, absent := range []bool{true, false} {
			label := tc.name + " null"
			if absent {
				label = tc.name + " absent"
			}
			t.Run(label, func(t *testing.T) {
				var full map[string]any
				if err := json.Unmarshal([]byte(fullApplyResult), &full); err != nil {
					t.Fatal(err)
				}
				entry := tc.edit(full)
				if absent {
					delete(entry, tc.field)
				} else {
					entry[tc.field] = nil
				}
				body, _ := json.Marshal(full)
				client := newEngineClientWithTransport(&mockTransport{response: body})
				_, err := client.ApplyChange(context.Background(), "s", nil, "e-1")
				if err == nil || !strings.Contains(err.Error(), `has no "`+tc.field+`"`) {
					t.Fatalf("err = %v, want one naming %q", err, tc.field)
				}
			})
		}
	}
}

func TestEngineClient_ApplyChange_AcceptsANullPositionAndSponsor(t *testing.T) {
	body := `{"tombstoned":["u2"],"moved":[{"user_id":"u7","parent_id":"u1","position":null,"depth":1}],
		"detached_subtrees":[{"step_index":0,"to_tank":true,"members":[{"user_id":"u2","sponsor_id":null,"enrolled_at":2}]}]}`
	client := newEngineClientWithTransport(&mockTransport{response: json.RawMessage(body)})
	got, err := client.ApplyChange(context.Background(), "s", nil, "e-1")
	if err != nil {
		t.Fatalf("ApplyChange: %v", err)
	}
	if got.Moved[0].Position != nil || got.DetachedSubtrees[0].Members[0].SponsorID != nil || !got.DetachedSubtrees[0].ToTank {
		t.Errorf("result = %+v", got)
	}
}

func TestEngineClient_CheckChange_SendsCheckChange(t *testing.T) {
	mock := &mockTransport{response: json.RawMessage(`{"checked":true}`)}
	client := newEngineClientWithTransport(mock)
	steps := []ChangeStep{{Kind: StepDetachLeaf, UserID: "u2"}}
	if err := client.CheckChange(context.Background(), "s", steps); err != nil {
		t.Fatalf("CheckChange: %v", err)
	}
	if mock.lastOp != "check_change" {
		t.Errorf("op = %q, want check_change", mock.lastOp)
	}
	var params map[string]json.RawMessage
	if err := json.Unmarshal(mock.lastParams, &params); err != nil {
		t.Fatalf("decode params: %v", err)
	}
	if _, ok := params["event_id"]; ok {
		t.Errorf("params carry event_id: %s", mock.lastParams)
	}
	if string(params["structure"]) != `"s"` || string(params["steps"]) != `[{"kind":"detach_leaf","user_id":"u2"}]` {
		t.Errorf("params = %s", mock.lastParams)
	}
}

func TestEngineClient_ChangeCalls_SendAnEmptyListForNilSteps(t *testing.T) {
	mock := &mockTransport{response: json.RawMessage(`{"tombstoned":[],"moved":[],"detached_subtrees":[]}`)}
	client := newEngineClientWithTransport(mock)
	steps := func() string {
		var params map[string]json.RawMessage
		if err := json.Unmarshal(mock.lastParams, &params); err != nil {
			t.Fatalf("decode params: %v", err)
		}
		return string(params["steps"])
	}

	_ = client.CheckChange(context.Background(), "s", nil)
	if got := steps(); got != "[]" {
		t.Errorf("check_change steps = %s, want []", got)
	}
	if _, err := client.ApplyChange(context.Background(), "s", nil, "e-1"); err != nil {
		t.Fatalf("ApplyChange: %v", err)
	}
	if got := steps(); got != "[]" {
		t.Errorf("apply_change steps = %s, want []", got)
	}
}

func TestEngineClient_GetSubtree_DecodesEntries(t *testing.T) {
	mock := &mockTransport{response: json.RawMessage(`[
		{"user_id":"u1","parent_id":null,"position":null,"depth":0,"sponsor_id":null,"enrolled_at":1,"sponsored":["u2"]},
		{"user_id":"u2","parent_id":"u1","position":0,"depth":1,"sponsor_id":"u1","enrolled_at":2,"sponsored":[]}
	]`)}
	client := newEngineClientWithTransport(mock)
	got, err := client.GetSubtree(context.Background(), "s", "u1")
	if err != nil {
		t.Fatalf("GetSubtree: %v", err)
	}
	if mock.lastOp != "get_subtree" || string(mock.lastParams) != `{"structure":"s","user_id":"u1"}` {
		t.Errorf("op = %q, params = %s", mock.lastOp, mock.lastParams)
	}
	if len(got) != 2 {
		t.Fatalf("got %d entries, want 2", len(got))
	}
	root, child := got[0], got[1]
	if root.UserID != "u1" || root.ParentID != nil || root.Position != nil || root.SponsorID != nil || root.Depth != 0 || root.EnrolledAt != 1 || len(root.Sponsored) != 1 || root.Sponsored[0] != "u2" {
		t.Errorf("root = %+v", root)
	}
	if child.ParentID == nil || *child.ParentID != "u1" || child.Position == nil || *child.Position != 0 || child.Depth != 1 || child.SponsorID == nil || *child.SponsorID != "u1" {
		t.Errorf("child = %+v", child)
	}
}

func TestEngineClient_GetSubtree_RefusesAnEntryMissingARequiredField(t *testing.T) {
	full := `"user_id":"u1","parent_id":null,"position":null,"depth":0,"sponsor_id":null,"enrolled_at":1,"sponsored":[]`
	cases := []struct {
		name, entry, want string
	}{
		{"no user_id", strings.Replace(full, `"user_id":"u1",`, "", 1), `entry 0 has an absent, null or empty "user_id"`},
		{"a null user_id", strings.Replace(full, `"user_id":"u1"`, `"user_id":null`, 1), `entry 0 has an absent, null or empty "user_id"`},
		{"an empty user_id", strings.Replace(full, `"user_id":"u1"`, `"user_id":""`, 1), `entry 0 has an absent, null or empty "user_id"`},
		{"a null depth", strings.Replace(full, `"depth":0`, `"depth":null`, 1), `entry for u1 has no "depth"`},
		{"a null enrolled_at", strings.Replace(full, `"enrolled_at":1`, `"enrolled_at":null`, 1), `entry for u1 has no "enrolled_at"`},
		{"no depth", strings.Replace(full, `"depth":0,`, "", 1), `entry for u1 has no "depth"`},
		{"no enrolled_at", strings.Replace(full, `"enrolled_at":1,`, "", 1), `entry for u1 has no "enrolled_at"`},
		{"no sponsored", strings.Replace(full, `,"sponsored":[]`, "", 1), `entry for u1 has no "sponsored" list`},
		{"a null sponsored", strings.Replace(full, `"sponsored":[]`, `"sponsored":null`, 1), `entry for u1 has no "sponsored" list`},
		{"an empty sponsored ID", strings.Replace(full, `"sponsored":[]`, `"sponsored":["u2",""]`, 1), `empty "sponsored" ID at index 1`},
		{"an empty parent_id", strings.Replace(full, `"parent_id":null`, `"parent_id":""`, 1), `entry for u1 has an empty "parent_id"`},
		{"an empty sponsor_id", strings.Replace(full, `"sponsor_id":null`, `"sponsor_id":""`, 1), `entry for u1 has an empty "sponsor_id"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := newEngineClientWithTransport(&mockTransport{response: json.RawMessage("[{" + tc.entry + "}]")})
			_, err := client.GetSubtree(context.Background(), "s", "u1")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestEngineClient_GetSubtree_RefusesANullResponse(t *testing.T) {
	client := newEngineClientWithTransport(&mockTransport{response: json.RawMessage(`null`)})
	_, err := client.GetSubtree(context.Background(), "s", "u1")
	if err == nil || !strings.Contains(err.Error(), "get_subtree: response is null") {
		t.Fatalf("err = %v", err)
	}
}
