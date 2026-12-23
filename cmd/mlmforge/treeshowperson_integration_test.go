package main

import (
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/require"
)

// markerWorker returns the path of a worker that leaves a file at marker when it starts.
func markerWorker(t *testing.T) (path, marker string) {
	t.Helper()
	dir := t.TempDir()
	path, marker = filepath.Join(dir, "network-engine-worker"), filepath.Join(dir, "started")
	require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\ntouch '"+marker+"'\n"), 0o755))
	return path, marker
}

// readOnlyDSN returns the test database's URL with every session set read-only.
func readOnlyDSN(t *testing.T) string {
	t.Helper()
	u, err := url.Parse(pgContainer.DSN)
	require.NoError(t, err)
	q := u.Query()
	q.Set("default_transaction_read_only", "on")
	u.RawQuery = q.Encode()
	return u.String()
}

// showPerson runs tree show-person on a read-only session and requires that no worker started.
func showPerson(t *testing.T, tree, user string) (*cmdOutput, error) {
	t.Helper()
	worker, marker := markerWorker(t)
	out, err := runTreeCmd(t, "show-person", "--db-url", readOnlyDSN(t), "--worker", worker, "--tree-id", tree, "--user-id", user)
	require.NoFileExists(t, marker, "the file a started worker leaves")
	return out, err
}

func TestShowPersonChecks_SeeAWriteAndAWorkerStart(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	_ = pgContainer.NewPool(t)
	pool, err := pgxpool.New(t.Context(), readOnlyDSN(t))
	require.NoError(t, err)
	defer pool.Close()

	_, err = pool.Exec(t.Context(), `DELETE FROM tree_projections`)

	require.ErrorContains(t, err, "read-only transaction")

	worker, marker := markerWorker(t)

	_, err = runTreeCmd(t, "load", "--db-url", pgContainer.DSN, "--worker", worker, "--tree-id", testTreeID(65), "--tree-type", "unilevel")

	require.Error(t, err, "a load over a worker that only leaves a file")
	require.FileExists(t, marker)
}

// runTree runs each given tree command and requires each one to succeed.
func runTree(t *testing.T, conn []string, commands ...[]string) {
	t.Helper()
	for _, args := range commands {
		out, err := runTreeCmd(t, append(args, conn...)...)
		require.NoError(t, err, out.stderr.String())
	}
}

// eventCount returns how many events the test database holds.
func eventCount(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	require.NoError(t, pool.QueryRow(t.Context(), `SELECT count(*) FROM events`).Scan(&n))
	return n
}

func TestTreeShowPerson_ShowsAPlacedAndAWaitingPersonInAMatrix(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	worker := requireWorker(t)
	pool := pgContainer.NewPool(t)
	tree, root, a, b, below := testTreeID(60), testUserID(1), testUserID(2), testUserID(3), testUserID(4)
	conn := []string{"--db-url", pgContainer.DSN, "--worker", worker, "--tree-id", tree}
	at := func(day string) []string { return []string{"--enrolled-at", "2026-09-" + day + "T12:00:00Z"} }
	runTree(t, conn,
		append([]string{"add-root", "--user-id", root, "--sponsor-id", root, "--tree-type", "matrix",
			"--matrix-width", "3", "--matrix-spillover", "breadth_first"}, at("20")...),
		append([]string{"place", "--user-id", a, "--parent-id", root, "--position", "2", "--sponsor-id", root}, at("21")...),
		append([]string{"place", "--user-id", b, "--parent-id", root, "--position", "0", "--sponsor-id", root}, at("22")...),
		append([]string{"place", "--user-id", below, "--parent-id", a, "--position", "1", "--sponsor-id", b}, at("23")...),
	)

	out, err := showPerson(t, tree, root)

	require.NoError(t, err)
	require.Equal(t, "person: "+root+"\ntree: "+tree+"\ntree version: 4\nstate: in the tree\nparent: none\nsponsor: "+root+
		"\nenrolled: 2026-09-20T12:00:00Z\ndirectly below: 2\n  "+b+" slot 0\n  "+a+" slot 2\n", out.stdout.String())
	require.Empty(t, out.stderr.String())

	out, err = showPerson(t, tree, below)

	require.NoError(t, err)
	require.Equal(t, "person: "+below+"\ntree: "+tree+"\ntree version: 4\nstate: in the tree\nparent: "+a+"\nslot: 1\nsponsor: "+b+
		"\nenrolled: 2026-09-23T12:00:00Z\ndirectly below: 0\n", out.stdout.String())

	runTree(t, conn, []string{"remove", "--user-id", a, "--pruning-mode", "holding_tank"})
	var entered time.Time
	require.NoError(t, pool.QueryRow(t.Context(),
		`SELECT entered_at FROM holding_tank WHERE tree_id = $1 AND user_id = $2`, tree, below).Scan(&entered))
	events := eventCount(t, pool)

	out, err = showPerson(t, tree, below)

	require.NoError(t, err)
	require.Equal(t, "person: "+below+"\ntree: "+tree+"\ntree version: 5\nstate: waiting in the holding tank\nsponsor: "+b+
		"\nentered: "+entered.UTC().Format(time.RFC3339)+"\n", out.stdout.String())
	require.Empty(t, out.stderr.String())
	_, err = runTreeCmd(t, "show-person", "--db-url", pgContainer.DSN, "--tree-id", tree, "--user-id", below)
	require.NoError(t, err, "lookup on a session that takes writes")
	require.Equal(t, events, eventCount(t, pool), "saved events after the lookup")
}

func TestTreeShowPerson_AUnilevelPlaceHasNoSlot(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	worker := requireWorker(t)
	_ = pgContainer.NewPool(t)
	tree := testTreeID(61)
	seedTree(t, worker, tree, 1)

	out, err := showPerson(t, tree, testUserID(2))

	require.NoError(t, err)
	require.Equal(t, "person: "+testUserID(2)+"\ntree: "+tree+"\ntree version: 2\nstate: in the tree\nparent: "+testUserID(1)+
		"\nsponsor: "+testUserID(1)+"\nenrolled: 2026-09-23T13:00:00Z\ndirectly below: 0\n", out.stdout.String())
}

func TestTreeShowPerson_AMissingTreeAndAMissingPersonExitOneWithTheirOwnMessage(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	worker := requireWorker(t)
	_ = pgContainer.NewPool(t)
	tree, absentTree, absent := testTreeID(62), testTreeID(63), testUserID(9)
	seedTree(t, worker, tree, 0)

	out, err := showPerson(t, absentTree, testUserID(1))

	require.Equal(t, 1, exitCode(err))
	require.Equal(t, "Error: tree "+absentTree+" does not exist: it has no saved events and no stored version\n", out.stderr.String())
	require.Empty(t, out.stdout.String())

	out, err = showPerson(t, tree, absent)

	require.Equal(t, 1, exitCode(err))
	require.Equal(t, "Error: person "+absent+" is not in tree "+tree+": no place and no active holding-tank entry at tree version 1\n",
		out.stderr.String())
	require.Empty(t, out.stdout.String())
}

func TestTreeShowPerson_SaysWhenTheStoredTreeIsBehindAndLeavesItBehind(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	worker := requireWorker(t)
	pool := pgContainer.NewPool(t)
	tree, root := testTreeID(64), testUserID(1)
	seedTree(t, worker, tree, 0)
	appendUnprojected(t, platform.NewPostgresEventStore(pool), tree, 1, networkengine.EventTypeNodePlaced, networkengine.NodePlacedPayload{
		TreeID: tree, UserID: testUserID(2), ParentID: root, SponsorID: root,
		TreeType: "unilevel", EnrolledAt: time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC),
	})

	out, err := showPerson(t, tree, root)

	require.NoError(t, err)
	require.Contains(t, out.stdout.String(), "tree version: 1\n"+
		"note: the stored tree is behind: it is at version 1, and its saved events end at version 2\n")
	require.Contains(t, out.stdout.String(), "directly below: 0\n")
	_, err = runTreeCmd(t, "show-person", "--db-url", pgContainer.DSN, "--tree-id", tree, "--user-id", root)
	require.NoError(t, err, "lookup on a session that takes writes")
	version, _, err := networkengine.NewPostgresTreeStore(pool).ProjectedVersion(t.Context(), tree)
	require.NoError(t, err)
	require.Equal(t, int64(1), version, "projected version after the lookup")
}
