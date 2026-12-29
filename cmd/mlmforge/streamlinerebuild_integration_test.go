package main

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// streamlinesWithNoRowsSQL lists the saved streamlines that have no stored rows.
const streamlinesWithNoRowsSQL = `SELECT substr(e.stream, 12) AS streamline_id
  FROM events e
 WHERE e.stream LIKE 'streamline-%'
   AND e.version = 1
   AND NOT EXISTS (SELECT 1 FROM streamlines s WHERE 'streamline-' || s.structure_id = e.stream)`

func TestStreamlineRebuildTables_BringsBackAStreamlineWhoseMigrationWasRolledBack(t *testing.T) {
	dsn := newMigrateDatabase(t)
	up := func() {
		t.Helper()
		out, err := runMigrate(t, dsn, "up")
		require.NoError(t, err, out.stderr.String())
	}
	up()
	pool, err := pgxpool.New(t.Context(), dsn)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	s := &savedStreamline{id: testTreeID(13264), worker: requireWorker(t), dsn: dsn, pool: pool,
		events: platform.NewPostgresEventStore(pool), ran: map[string]bool{}}
	first, second, third := testUserID(1), testUserID(2), testUserID(3)
	for _, command := range [][]string{
		{"create"},
		{"join", "--user-id", first, "--enrolled-at", "2026-09-01T12:30:00Z"},
		{"join", "--user-id", second, "--sponsor-id", first, "--enrolled-at", "2026-09-02T08:15:00Z"},
		{"set-allowance", "--user-id", second, "--total", "2"},
		{"remove", "--user-id", second},
	} {
		r := s.run(command[0], command[1:]...)
		require.NoError(t, r.err, r.stderr)
	}
	refused := s.run("join", "--user-id", third, "--sponsor-id", testUserID(9))
	require.Equal(t, 1, exitCode(refused.err))
	require.Len(t, s.stream(t, networkengine.StreamlineRefusalStreamName(s.id)), 1)
	withoutRows := func() []string {
		t.Helper()
		rows, err := pool.Query(t.Context(), streamlinesWithNoRowsSQL)
		require.NoError(t, err)
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		require.NoError(t, err)
		return ids
	}
	require.Empty(t, withoutRows())
	before := s.rowText(t)

	migrateTo(t, dsn, 19)
	up()

	assert.Equal(t, []string{s.id}, withoutRows())
	for _, stopped := range []streamlineRun{s.run("join", "--user-id", third, "--sponsor-id", first), s.run("load")} {
		assert.Equal(t, 1, exitCode(stopped.err))
		assert.Contains(t, stopped.stderr, "Run mlmforge streamline rebuild-tables --streamline-id "+s.id)
	}

	rebuilt := s.run("rebuild-tables")

	require.NoError(t, rebuilt.err, rebuilt.stderr)
	for _, lost := range []string{"streamlines: 1", "streamline_streams: 2", "streamline_seats: 3", "streamline_members: 2"} {
		assert.Contains(t, rebuilt.stdout, lost+" missing, 0 extra, 0 different\n")
	}
	assert.Contains(t, rebuilt.stdout, "replaced the stored rows of streamline "+s.id+" with the rows its events through version 5 give\n")
	assert.Equal(t, before, s.rowText(t))
	assert.Empty(t, withoutRows())
	s.requireAppended(t, s.run("join", "--user-id", third, "--sponsor-id", first), 6, "streamline.join",
		networkengine.StreamlineChangeRequest{Operation: networkengine.StreamlineOperationJoin, UserID: third, SponsorID: first})
	again := s.run("create")
	assert.Equal(t, 1, exitCode(again.err))
	assert.Contains(t, again.stderr, "Error: ID "+s.id+" is in use")
	assert.Len(t, s.stream(t, "streamline-"+s.id), 6)
}
