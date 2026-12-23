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
	cases := []struct {
		args                                         []string
		permission, reason, operation, code, sponsor string
		user                                         string
	}{
		{[]string{"place", "--user-id", testUserID(8), "--sponsor-id", absent}, "tree.place", "", "place", "SPONSOR_NOT_IN_TREE", absent, testUserID(8)},
		{[]string{"place-from-tank", "--user-id", tanked}, "tree.place_from_tank", "", "place_from_tank", "NO_SURVIVING_SPONSOR", absent, tanked},
		{[]string{"remove", "--user-id", child}, "tree.remove", "asked to leave", "remove", "REMOVAL_DOWNLINE_DOES_NOT_FIT", root, child},
	}
	run := func(i int) (*cmdOutput, error) {
		args := append(append([]string{}, cases[i].args...), conn...)
		if cases[i].reason != "" {
			args = append(args, "--reason", cases[i].reason)
		}
		return runTreeCmdAsTyped(t, args...)
	}

	for i, tc := range cases {
		out, err := run(i)

		require.Error(t, err)
		require.Equal(t, 1, exitCode(err))
		require.Contains(t, out.stderr.String(), tc.code)
		stored := refusals()
		require.Len(t, stored, i+1)
		require.Equal(t, "recorded the refusal as event "+stored[i].ID+" in stream refusal-"+tree+"\n", out.stdout.String())
		require.Equal(t, stored[i].ID, requireRecordedAs(t, stored[i], tc.permission, tc.reason))
		var got networkengine.PlacementRefusedPayload
		require.NoError(t, json.Unmarshal(stored[i].Payload, &got))
		require.Equal(t, []string{tree, tc.user, tc.sponsor, tc.operation, tc.code},
			[]string{got.TreeID, got.UserID, got.SponsorID, got.Operation, got.Code})
		require.False(t, got.EnrolledAt.IsZero())
	}

	_, err = pool.Exec(t.Context(), `ALTER TABLE events ADD CONSTRAINT refuse_refusals CHECK (stream NOT LIKE 'refusal-%') NOT VALID`)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := pool.Exec(context.Background(), `ALTER TABLE events DROP CONSTRAINT IF EXISTS refuse_refusals`)
		require.NoError(t, err)
	})
	for i, tc := range cases {
		out, err := run(i)

		require.Error(t, err)
		require.Equal(t, 4, exitCode(err))
		require.Empty(t, out.stdout.String())
		require.Contains(t, out.stderr.String(), tc.code)
		require.Contains(t, out.stderr.String(), "the refusal was not confirmed as recorded")
		require.Contains(t, out.stderr.String(), "refuse_refusals")
	}
	require.Len(t, refusals(), len(cases))
	require.Equal(t, before, readTreeStream(t, events, tree))
}
