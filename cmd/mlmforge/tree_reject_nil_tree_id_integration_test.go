package main

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/require"
)

// savedNilTree saves a tree whose ID is the nil UUID, loads it so its root is
// projected, and appends a placement the engine refuses.
func savedNilTree(t *testing.T, pool *pgxpool.Pool, conn []string) platform.Event {
	t.Helper()
	tree, root := uuid.Nil.String(), testUserID(1)
	events := platform.NewPostgresEventStore(pool)
	appendUnprojected(t, events, tree, 0, networkengine.EventTypeRootAdded, networkengine.RootAddedPayload{
		TreeID: tree, UserID: root, SponsorID: root, TreeType: "unilevel", EnrolledAt: rejectTime,
	})
	requireLoadsOneNode(t, conn)
	return appendUnprojected(t, events, tree, 1, networkengine.EventTypeNodePlaced, networkengine.NodePlacedPayload{
		TreeID: tree, UserID: testUserID(2), ParentID: root, SponsorID: testUserID(9), TreeType: "unilevel", EnrolledAt: rejectTime,
	})
}

func requireLoadsOneNode(t *testing.T, conn []string) {
	t.Helper()
	out, err := runTreeCmd(t, append([]string{"load", "--tree-type", "unilevel"}, conn...)...)
	require.NoError(t, err, out.stderr.String())
	require.Contains(t, out.stdout.String(), "loaded tree "+uuid.Nil.String()+" (1 nodes)\n")
}

func TestTreeRejectEvent_RepairsASavedTreeWithTheNilID(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	worker := requireWorker(t)
	pool := pgContainer.NewPool(t)
	tree := uuid.Nil.String()
	conn := []string{"--db-url", pgContainer.DSN, "--worker", worker, "--tree-id", tree}
	stuck := savedNilTree(t, pool, conn)
	events := platform.NewPostgresEventStore(pool)
	_, err := runTreeCmd(t, append([]string{"load", "--tree-type", "unilevel"}, conn...)...)
	require.ErrorContains(t, err, "SPONSOR_NOT_FOUND", "the load before the rejection")
	before := readTreeStream(t, events, tree)

	out, err := runTreeCmd(t, append([]string{"reject-event", "--event-id", stuck.ID, "--reason", "sponsor never enrolled"}, conn...)...)

	require.NoError(t, err, out.stderr.String())
	requireGrewByTheRejection(t, before, readTreeStream(t, events, tree), stuck.ID)
	requireProjectedVersion(t, networkengine.NewPostgresTreeStore(pool), tree, 3)
	requireLoadsOneNode(t, conn)
}

func TestTreeRejectEvent_ResumesAPendingRejectionOnATreeWithTheNilID(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	worker := requireWorker(t)
	pool := pgContainer.NewPool(t)
	tree := uuid.Nil.String()
	conn := []string{"--db-url", pgContainer.DSN, "--worker", worker, "--tree-id", tree}
	stuck := savedNilTree(t, pool, conn)
	events := platform.NewPostgresEventStore(pool)
	rejection := appendCorrectRejection(t, events, tree, stuck)

	_, err := runTreeCmd(t, append([]string{"load", "--tree-type", "unilevel"}, conn...)...)

	var pending *networkengine.RejectionPendingError
	require.ErrorAs(t, err, &pending)
	require.ErrorContains(t, err, "Run mlmforge tree reject-event --tree-id "+tree+" --event-id "+stuck.ID)
	requireResumed(t, events, networkengine.NewPostgresTreeStore(pool), tree, stuck, rejection, conn)
	requireLoadsOneNode(t, conn)
}
