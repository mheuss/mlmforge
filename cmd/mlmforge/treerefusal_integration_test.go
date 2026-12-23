package main

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/require"
)

func TestTreeCmds_EachRecordedRefusalIsStoredAndExitsOne(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	worker := requireWorker(t)
	pool := pgContainer.NewPool(t)
	events := platform.NewPostgresEventStore(pool)
	tree, root, child, left, right, absent, tanked := testTreeID(1312), testUserID(1), testUserID(2), testUserID(3), testUserID(4),
		testUserID(9), testUserID(10)
	conn := []string{"--db-url", pgContainer.DSN, "--worker", worker, "--tree-id", tree, "--admin-id", testAdmin}
	for _, args := range [][]string{
		{"add-root", "--user-id", root, "--sponsor-id", root, "--tree-type", "matrix", "--matrix-width", "2", "--matrix-spillover", "breadth_first"},
		{"place", "--user-id", child, "--parent-id", root, "--sponsor-id", root, "--position", "0"},
		{"place", "--user-id", left, "--parent-id", child, "--sponsor-id", child, "--position", "0"},
		{"place", "--user-id", right, "--parent-id", child, "--sponsor-id", child, "--position", "1"},
	} {
		out, err := runTreeCmdAsTyped(t, append(args, conn...)...)
		require.NoError(t, err, out.stderr.String())
	}
	_, err := pool.Exec(t.Context(), `INSERT INTO holding_tank (tree_id, user_id, entry_reason, sponsor_id, enrolled_at, entered_version, entered_at, entered_by_event_id)
		VALUES ($1, $2, 'removal', $3, now(), 4, now(), gen_random_uuid())`, tree, tanked, absent)
	require.NoError(t, err)
	before := readTreeStream(t, events, tree)
	refusals := func() []platform.Event {
		stored, err := events.ReadStream(t.Context(), "refusal-"+tree, 1, 0)
		require.NoError(t, err)
		return stored
	}
	type refusedCommand struct {
		args                                               []string
		permission, reason, user, operation, code, sponsor string
	}
	cases := []refusedCommand{
		{
			args:       []string{"place", "--user-id", testUserID(8), "--sponsor-id", absent},
			permission: "tree.place", user: testUserID(8), operation: "place", code: "SPONSOR_NOT_IN_TREE", sponsor: absent,
		},
		{
			args:       []string{"place-from-tank", "--user-id", tanked},
			permission: "tree.place_from_tank", user: tanked, operation: "place_from_tank", code: "NO_SURVIVING_SPONSOR", sponsor: absent,
		},
		{
			args:       []string{"remove", "--user-id", child},
			permission: "tree.remove", reason: "asked to leave", user: child, operation: "remove", code: "REMOVAL_DOWNLINE_DOES_NOT_FIT", sponsor: root,
		},
	}
	run := func(tc refusedCommand) (*cmdOutput, error) {
		args := append(append([]string{}, tc.args...), conn...)
		if tc.reason != "" {
			args = append(args, "--reason", tc.reason)
		}
		return runTreeCmdAsTyped(t, args...)
	}

	for i, tc := range cases {
		out, err := run(tc)

		require.Error(t, err, tc.operation)
		require.Equal(t, 1, exitCode(err), tc.operation)
		require.Contains(t, out.stderr.String(), tc.code, tc.operation)
		stored := refusals()
		require.Len(t, stored, i+1, tc.operation)
		require.Equal(t, "recorded the refusal as event "+stored[i].ID+" in stream refusal-"+tree+"\n", out.stdout.String(), tc.operation)
		require.Equal(t, stored[i].ID, requireRecordedAs(t, stored[i], tc.permission, tc.reason), tc.operation)
		var got networkengine.PlacementRefusedPayload
		require.NoError(t, json.Unmarshal(stored[i].Payload, &got), tc.operation)
		require.Equal(t, []string{tree, tc.user, tc.sponsor, tc.operation, tc.code},
			[]string{got.TreeID, got.UserID, got.SponsorID, got.Operation, got.Code})
		require.False(t, got.EnrolledAt.IsZero(), tc.operation)
	}

	_, err = pool.Exec(t.Context(), `ALTER TABLE events ADD CONSTRAINT refuse_refusals CHECK (stream NOT LIKE 'refusal-%') NOT VALID`)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := pool.Exec(context.Background(), `ALTER TABLE events DROP CONSTRAINT IF EXISTS refuse_refusals`)
		require.NoError(t, err)
	})
	for _, tc := range cases {
		out, err := run(tc)

		require.Error(t, err, tc.operation)
		require.Equal(t, 4, exitCode(err), tc.operation)
		require.Empty(t, out.stdout.String(), tc.operation)
		require.Contains(t, out.stderr.String(), tc.code, tc.operation)
		require.Contains(t, out.stderr.String(), "the refusal was not confirmed as recorded", tc.operation)
		require.Contains(t, out.stderr.String(), "refuse_refusals", tc.operation)
	}
	require.Len(t, refusals(), len(cases))
	require.Equal(t, before, readTreeStream(t, events, tree))
}
