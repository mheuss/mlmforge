package main

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/require"
)

func TestTreeWriteCmds_EveryStoredEventNamesTheAdminThePermissionTheRequestAndTheReason(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	worker := requireWorker(t)
	pool := pgContainer.NewPool(t)
	events := platform.NewPostgresEventStore(pool)
	tree, root, a, b := testTreeID(1311), testUserID(1), testUserID(2), testUserID(3)
	conn := []string{"--db-url", pgContainer.DSN, "--worker", worker, "--tree-id", tree, "--admin-id", testAdmin}
	started := time.Now().UTC()
	steps := []struct {
		args       []string
		permission string
		reason     string
	}{
		{[]string{"add-root", "--user-id", root, "--sponsor-id", root, "--tree-type", "matrix", "--matrix-width", "2",
			"--matrix-spillover", "breadth_first"}, "tree.add_root", ""},
		{[]string{"place", "--user-id", a, "--parent-id", root, "--sponsor-id", root, "--position", "0",
			"--enrolled-at", "2026-09-23T12:00:00Z"}, "tree.place", "enrolled on paper"},
		{[]string{"place", "--user-id", b, "--parent-id", a, "--sponsor-id", a, "--position", "0"}, "tree.place", ""},
		{[]string{"move", "--user-id", b, "--parent-id", root, "--position", "1"}, "tree.move", "wrong leg"},
		{[]string{"remove", "--user-id", a, "--pruning-mode", "holding_tank"}, "tree.remove", "asked to leave"},
		{[]string{"place-from-tank", "--user-id", a}, "tree.place_from_tank", ""},
		{[]string{"remove", "--user-id", a, "--pruning-mode", "holding_tank"}, "tree.remove", "left again"},
		{[]string{"drop-from-tank", "--user-id", a}, "tree.drop_from_tank", "will not return"},
	}
	for _, step := range steps {
		args := append(append([]string{}, step.args...), conn...)
		if step.reason != "" {
			args = append(args, "--reason", step.reason)
		}
		out, err := runTreeCmdAsTyped(t, args...)
		require.NoError(t, err, out.stderr.String())
	}
	finished := time.Now().UTC()

	stored := readTreeStream(t, events, tree)
	require.Len(t, stored, len(steps))
	requests := map[string]bool{}
	for i, step := range steps {
		requests[requireRecordedAs(t, stored[i], step.permission, step.reason)] = true
	}
	require.Len(t, requests, len(steps), "request IDs")
	for version, field := range map[int]string{1: "enrolled_at", 3: "enrolled_at", 4: "changed_at", 5: "changed_at", 7: "changed_at", 8: "dropped_at"} {
		var payload map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(stored[version-1].Payload, &payload))
		var at time.Time
		require.NoError(t, json.Unmarshal(payload[field], &at), "%s at version %d", field, version)
		require.WithinRange(t, at, started, finished, "%s at version %d", field, version)
	}

	stuck := appendUnprojected(t, events, tree, int64(len(steps)), networkengine.EventTypeNodePlaced, networkengine.NodePlacedPayload{
		TreeID: tree, UserID: a, ParentID: root, SponsorID: testUserID(9), Position: new(int), TreeType: "matrix", EnrolledAt: started,
	})
	out, err := runTreeCmdAsTyped(t, append([]string{"reject-event", "--event-id", stuck.ID, "--reason", "sponsor never enrolled"}, conn...)...)
	require.NoError(t, err, out.stderr.String())
	last, err := events.ReadLastEvent(t.Context(), networkengine.TreeStreamName(tree))
	require.NoError(t, err)
	require.Equal(t, networkengine.EventTypeEventRejected, last.Type)
	require.NotContains(t, requests, requireRecordedAs(t, *last, "tree.reject_event", ""), "request IDs")
	var rejected networkengine.EventRejectedPayload
	require.NoError(t, json.Unmarshal(last.Payload, &rejected))
	require.Equal(t, "sponsor never enrolled", rejected.Reason)

	out, err = runTreeCmdAsTyped(t, "load", "--tree-type", "matrix", "--db-url", pgContainer.DSN, "--worker", worker, "--tree-id", tree)
	require.NoError(t, err, out.stderr.String())
	require.Equal(t, "loaded tree "+tree+" (2 nodes)\n", out.stdout.String())
}

// requireRecordedAs requires ev's metadata to name testAdmin unverified under
// permission, with reason when it is not empty, and returns the request ID.
func requireRecordedAs(t *testing.T, ev platform.Event, permission, reason string) string {
	t.Helper()
	var got map[string]any
	require.NoError(t, json.Unmarshal(ev.Metadata, &got), "metadata at version %d", ev.Version)
	request, _ := got["request_id"].(string)
	_, err := uuid.Parse(request)
	require.NoError(t, err, "request_id at version %d", ev.Version)
	want := map[string]any{"actor_type": "admin", "actor_id": testAdmin, "actor_verified": false,
		"permission": permission, "request_id": request}
	if reason != "" {
		want["reason"] = reason
	}
	require.Equal(t, want, got, "metadata at version %d", ev.Version)
	return request
}
