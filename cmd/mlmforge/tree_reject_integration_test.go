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

// rejectTime is the enrolment and removal time these tests write.
var rejectTime = time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)

// readTreeStream reads a tree's whole stream.
func readTreeStream(t *testing.T, events platform.EventStore, tree string) []platform.Event {
	t.Helper()
	got, err := events.ReadStream(t.Context(), networkengine.TreeStreamName(tree), 1, 0)
	require.NoError(t, err)
	return got
}

// requireGrewByTheRejection checks that after is before with one rejection of
// rejected appended, and returns that rejection.
func requireGrewByTheRejection(t *testing.T, before, after []platform.Event, rejected string) platform.Event {
	t.Helper()
	require.Len(t, after, len(before)+1, "the stream did not grow by exactly one event")
	require.Equal(t, before, after[:len(before)], "an earlier event changed")
	last := after[len(after)-1]
	require.Equal(t, networkengine.EventTypeEventRejected, last.Type)
	var p networkengine.EventRejectedPayload
	require.NoError(t, json.Unmarshal(last.Payload, &p))
	require.Equal(t, rejected, p.RejectedEventID)
	return last
}

// requireProjectedVersion requires tree's projection row to hold want, or tree
// to have no projection row when want is 0.
func requireProjectedVersion(t *testing.T, store networkengine.TreeStore, tree string, want int64) {
	t.Helper()
	got, found, err := store.ProjectedVersion(t.Context(), tree)
	require.NoError(t, err)
	require.Equal(t, want > 0, found, "a projection row")
	require.Equal(t, want, got)
}

// requireNoRowEver requires tree to hold no row for user, removed rows included.
func requireNoRowEver(t *testing.T, store networkengine.TreeStore, tree, user string) {
	t.Helper()
	row, err := store.GetNodeIncludingRemoved(t.Context(), tree, user)
	require.NoError(t, err)
	require.Nil(t, row, "a row for a placement the engine refused")
}

// appendRefusedRoot appends a root_added the engine call is never made for.
func appendRefusedRoot(t *testing.T, events platform.EventStore, tree, sponsor string) platform.Event {
	t.Helper()
	return appendUnprojected(t, events, tree, 0, networkengine.EventTypeRootAdded, networkengine.RootAddedPayload{
		TreeID: tree, UserID: uuid.Nil.String(), SponsorID: sponsor, TreeType: "unilevel", EnrolledAt: rejectTime,
	})
}

func TestTreeRejectEvent_RecoversARefusedPlacement(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	worker := requireWorker(t)
	pool := pgContainer.NewPool(t)
	tree, root, child, next, absent := testTreeID(850), testUserID(1), testUserID(2), testUserID(3), testUserID(9)
	conn := []string{"--db-url", pgContainer.DSN, "--worker", worker, "--tree-id", tree}
	out, err := runTreeCmd(t, append([]string{"add-root", "--user-id", root, "--sponsor-id", root, "--tree-type", "unilevel"}, conn...)...)
	require.NoError(t, err, out.stderr.String())
	events := platform.NewPostgresEventStore(pool)
	store := networkengine.NewPostgresTreeStore(pool)
	stuck := appendUnprojected(t, events, tree, 1, networkengine.EventTypeNodePlaced, networkengine.NodePlacedPayload{
		TreeID: tree, UserID: child, ParentID: root, SponsorID: absent, TreeType: "unilevel", EnrolledAt: rejectTime,
	})
	place := append([]string{"place", "--user-id", next, "--parent-id", root, "--sponsor-id", root}, conn...)
	_, err = runTreeCmd(t, place...)
	var failed *networkengine.CatchUpFailedError
	require.ErrorAs(t, err, &failed, "the first write after the append")
	require.ErrorContains(t, err, "SPONSOR_NOT_FOUND")
	_, err = runTreeCmd(t, place...)
	require.ErrorContains(t, err, "SPONSOR_NOT_FOUND", "the second write")
	before := readTreeStream(t, events, tree)

	out, err = runTreeCmd(t, append([]string{"reject-event", "--event-id", stuck.ID, "--reason", "sponsor never enrolled"}, conn...)...)

	require.NoError(t, err, out.stderr.String())
	rejection := requireGrewByTheRejection(t, before, readTreeStream(t, events, tree), stuck.ID)
	var p networkengine.EventRejectedPayload
	require.NoError(t, json.Unmarshal(rejection.Payload, &p))
	require.Equal(t, networkengine.EventRejectedPayload{
		TreeID: tree, RejectedEventID: stuck.ID, RejectedVersion: 2,
		RejectedType: networkengine.EventTypeNodePlaced, Reason: "sponsor never enrolled",
	}, p)
	require.Equal(t, "appended rejection "+rejection.ID+" at version 3 to stream "+networkengine.TreeStreamName(tree)+
		" for event "+stuck.ID+"; projected\n", out.stdout.String())
	require.Contains(t, out.stderr.String(), "retrying event "+stuck.ID+" at version 2 returned: redelivering event "+stuck.ID)
	requireNoRowEver(t, store, tree, child)
	requireProjectedVersion(t, store, tree, 3)

	out, err = runTreeCmd(t, place...)
	require.NoError(t, err, out.stderr.String())
	out, err = runTreeCmd(t, append([]string{"load", "--tree-type", "unilevel"}, conn...)...)
	require.NoError(t, err, out.stderr.String())
	require.Equal(t, "loaded tree "+tree+" (2 nodes)\n", out.stdout.String())
}

func TestTreeRejectEvent_ClearsAnAbsentSponsorPlacementOnTheFirstTry(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	worker := requireWorker(t)
	pool := pgContainer.NewPool(t)
	tree, root, child, next, absent := testTreeID(940), testUserID(1), testUserID(2), testUserID(3), testUserID(9)
	conn := []string{"--db-url", pgContainer.DSN, "--worker", worker, "--tree-id", tree}
	out, err := runTreeCmd(t, append([]string{"add-root", "--user-id", root, "--sponsor-id", root, "--tree-type", "unilevel"}, conn...)...)
	require.NoError(t, err, out.stderr.String())
	events := platform.NewPostgresEventStore(pool)
	store := networkengine.NewPostgresTreeStore(pool)
	stuck := appendUnprojected(t, events, tree, 1, networkengine.EventTypeNodePlaced, networkengine.NodePlacedPayload{
		TreeID: tree, UserID: child, ParentID: root, SponsorID: absent, TreeType: "unilevel", EnrolledAt: rejectTime,
	})
	before := readTreeStream(t, events, tree)

	out, err = runTreeCmd(t, append([]string{"reject-event", "--event-id", stuck.ID, "--reason", "sponsor never enrolled"}, conn...)...)

	require.NoError(t, err, out.stderr.String())
	rejection := requireGrewByTheRejection(t, before, readTreeStream(t, events, tree), stuck.ID)
	require.Equal(t, "appended rejection "+rejection.ID+" at version 3 to stream "+networkengine.TreeStreamName(tree)+
		" for event "+stuck.ID+"; projected\n", out.stdout.String())
	require.Contains(t, out.stderr.String(), "retrying event "+stuck.ID+" at version 2 returned: redelivering event "+stuck.ID+
		" (tree.node_placed) at version 2 in stream "+networkengine.TreeStreamName(tree)+
		" returned: engine apply_change for "+child+" in tree "+tree+
		": engine error [CHANGE_STEP_REFUSED]: step 0 (place) refused: SPONSOR_NOT_FOUND: sponsor "+absent+" not found in tree")
	requireNoRowEver(t, store, tree, child)
	requireProjectedVersion(t, store, tree, 3)

	out, err = runTreeCmd(t, append([]string{"place", "--user-id", next, "--parent-id", root, "--sponsor-id", root}, conn...)...)
	require.NoError(t, err, out.stderr.String())
	out, err = runTreeCmd(t, append([]string{"load", "--tree-type", "unilevel"}, conn...)...)
	require.NoError(t, err, out.stderr.String())
	require.Equal(t, "loaded tree "+tree+" (2 nodes)\n", out.stdout.String())
}

func TestTreeRejectEvent_RecoversARefusedRoot(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	worker := requireWorker(t)
	pool := pgContainer.NewPool(t)
	tree, second := testTreeID(851), testUserID(2)
	conn := []string{"--db-url", pgContainer.DSN, "--worker", worker, "--tree-id", tree}
	events := platform.NewPostgresEventStore(pool)
	store := networkengine.NewPostgresTreeStore(pool)
	rootAdded := appendRefusedRoot(t, events, tree, second)
	before := readTreeStream(t, events, tree)

	out, err := runTreeCmd(t, append([]string{"reject-event", "--event-id", rootAdded.ID, "--reason", "engine refused the root"}, conn...)...)

	require.NoError(t, err, out.stderr.String())
	requireGrewByTheRejection(t, before, readTreeStream(t, events, tree), rootAdded.ID)
	require.Contains(t, out.stderr.String(), "retrying event "+rootAdded.ID+" at version 1 returned: redelivering event "+rootAdded.ID)
	requireProjectedVersion(t, store, tree, 2)

	_, err = runTreeCmd(t, append([]string{"add-root", "--user-id", second, "--sponsor-id", second, "--tree-type", "binary"}, conn...)...)
	require.ErrorContains(t, err, "records tree type unilevel at version 1, and the request names binary")
	out, err = runTreeCmd(t, append([]string{"add-root", "--user-id", second, "--sponsor-id", second, "--tree-type", "unilevel"}, conn...)...)
	require.NoError(t, err, out.stderr.String())
	require.Contains(t, out.stdout.String(), " at version 3 to stream "+networkengine.TreeStreamName(tree)+"; projected\n")
	active, err := store.GetNode(t.Context(), tree, second)
	require.NoError(t, err)
	require.NotNil(t, active)
	require.Equal(t, 0, active.Depth)
}

// detachLeafEvent returns a nodes_changed that detaches user from tree, a
// unilevel tree.
func detachLeafEvent(tree, user string) networkengine.NodesChangedPayload {
	return networkengine.NodesChangedPayload{
		Schema: 1, TreeID: tree, TreeType: "unilevel", ChangedAt: rejectTime,
		Steps:  networkengine.NewChangeSet().DetachLeaf(user).Steps(),
		Reason: networkengine.ChangeReason{Kind: "remove", UserID: user, Mode: networkengine.RemovalAttach},
		Policy: "v1",
	}
}

func TestTreeRejectEvent_RecoversARefusedRemoval(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	worker := requireWorker(t)
	pool := pgContainer.NewPool(t)
	tree, root, child, grandchild, next := testTreeID(852), testUserID(1), testUserID(2), testUserID(3), testUserID(4)
	conn := []string{"--db-url", pgContainer.DSN, "--worker", worker, "--tree-id", tree}
	for _, args := range [][]string{
		{"add-root", "--user-id", root, "--sponsor-id", root, "--tree-type", "unilevel"},
		{"place", "--user-id", child, "--parent-id", root, "--sponsor-id", root},
		{"place", "--user-id", grandchild, "--parent-id", child, "--sponsor-id", child},
	} {
		out, err := runTreeCmd(t, append(args, conn...)...)
		require.NoError(t, err, out.stderr.String())
	}
	events := platform.NewPostgresEventStore(pool)
	store := networkengine.NewPostgresTreeStore(pool)
	childRow, err := store.GetNode(t.Context(), tree, child)
	require.NoError(t, err)
	require.NotNil(t, childRow)
	removal := appendUnprojected(t, events, tree, 3, networkengine.EventTypeNodesChanged, detachLeafEvent(tree, child))
	_, err = runTreeCmd(t, append([]string{"place", "--user-id", next, "--parent-id", root, "--sponsor-id", root}, conn...)...)
	var failed *networkengine.CatchUpFailedError
	require.ErrorAs(t, err, &failed)
	require.ErrorContains(t, err, "HAS_CHILDREN")
	before := readTreeStream(t, events, tree)

	out, err := runTreeCmd(t, append([]string{"reject-event", "--event-id", removal.ID, "--reason", "the user still has a recruit"}, conn...)...)

	require.NoError(t, err, out.stderr.String())
	requireGrewByTheRejection(t, before, readTreeStream(t, events, tree), removal.ID)
	require.Contains(t, out.stderr.String(), "retrying event "+removal.ID+" at version 4 returned: redelivering event "+removal.ID)
	row, err := store.GetNode(t.Context(), tree, child)
	require.NoError(t, err)
	require.NotNil(t, row, "rejecting the removal took the user out of the tree")
	require.Equal(t, childRow.ID, row.ID)
	requireProjectedVersion(t, store, tree, 5)

	out, err = runTreeCmd(t, append([]string{"place", "--user-id", next, "--parent-id", child, "--sponsor-id", child}, conn...)...)
	require.NoError(t, err, out.stderr.String())
	out, err = runTreeCmd(t, append([]string{"load", "--tree-type", "unilevel"}, conn...)...)
	require.NoError(t, err, out.stderr.String())
	require.Equal(t, "loaded tree "+tree+" (4 nodes)\n", out.stdout.String())
}
