package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// savedStreamline runs the streamline commands on one streamline, against
// Postgres and a real worker.
type savedStreamline struct {
	id     string
	worker string
	dsn    string
	pool   *pgxpool.Pool
	events platform.EventStore
	ran    map[string]bool // the commands that were run
}

func newSavedStreamline(t *testing.T, number int) *savedStreamline {
	t.Helper()
	worker, pool := requireWorker(t), pgContainer.NewPool(t)
	return &savedStreamline{id: testTreeID(number), worker: worker, dsn: pgContainer.DSN, pool: pool,
		events: platform.NewPostgresEventStore(pool), ran: map[string]bool{}}
}

// run runs one command. A command that appends is given an admin ID and a reason.
func (s *savedStreamline) run(command string, more ...string) streamlineRun {
	s.ran[command] = true
	args := []string{"streamline", command, "--streamline-id", s.id}
	if command != "show" {
		args = append(args, "--worker", s.worker)
	}
	if appends(command) {
		args = append(args, "--admin-id", testAdmin, "--reason", testReason)
	}
	if command == "create" {
		args = append(args, "--plan", streamlinePlan, "--plan-structure-id", planSecondID)
	}
	var r streamlineRun
	r.stdout, r.stderr, r.err = executeRootCaptured(append(append(args, more...), "--db-url", s.dsn)...)
	return r
}

// stream returns the events of a stream.
func (s *savedStreamline) stream(t *testing.T, name string) []platform.Event {
	t.Helper()
	events, err := s.events.ReadStream(t.Context(), name, 1, 0)
	require.NoError(t, err)
	return events
}

// requireAppended requires that r exited 0 with no warning, and that the event
// it appended is the streamline's last, at version, and records want. It
// returns the request ID.
func (s *savedStreamline) requireAppended(t *testing.T, r streamlineRun, version int, permission string, want networkengine.StreamlineChangeRequest) string {
	t.Helper()
	require.NoError(t, r.err, r.stderr)
	requestID, rest := cutRequestID(t, r.stderr)
	require.Empty(t, rest)
	stream := s.stream(t, "streamline-"+s.id)
	require.Len(t, stream, version)
	last := stream[version-1]
	require.Equal(t, fmt.Sprintf("appended event %s at version %d to stream streamline-%s; projected\n", last.ID, version, s.id), r.stdout)
	require.Equal(t, requestID, requireRecordedAs(t, last, permission, testReason))
	var saved networkengine.StreamlineChangedPayload
	require.NoError(t, json.Unmarshal(last.Payload, &saved))
	require.Equal(t, want, saved.Request)
	return requestID
}

// requireNothingAppended requires that r exited 0 with no warning and printed
// want.
func requireNothingAppended(t *testing.T, r streamlineRun, want string) {
	t.Helper()
	require.NoError(t, r.err, r.stderr)
	_, rest := cutRequestID(t, r.stderr)
	assert.Empty(t, rest)
	assert.Equal(t, want, r.stdout)
}

func TestStreamlineCommands_DriveASavedStreamline(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	s := newSavedStreamline(t, 13261)
	first, second := testUserID(1), testUserID(2)
	total := uint32(2)

	s.requireAppended(t, s.run("create"), 1, "streamline.create", networkengine.StreamlineChangeRequest{})

	joined := s.run("join", "--user-id", first, "--enrolled-at", "2026-09-01T12:30:00Z")
	joinID := s.requireAppended(t, joined, 2, "streamline.join",
		networkengine.StreamlineChangeRequest{Operation: networkengine.StreamlineOperationJoin, UserID: first})
	joinEvent := appendedEventID(t, joined.stdout)

	again := s.run("join", "--user-id", first, "--request-id", joinID)
	requireNothingAppended(t, again, "this request was already saved, as event "+joinEvent+" at version 2 of stream streamline-"+s.id+"; nothing was appended\n"+
		"saved enrollment time: 2026-09-01T12:30:00Z\n")

	reused := s.run("join", "--user-id", second, "--sponsor-id", first, "--request-id", joinID)
	assert.Equal(t, 1, exitCode(reused.err))
	assert.Contains(t, reused.stderr, "Error: request ID "+joinID+" saved event "+joinEvent)

	s.requireAppended(t, s.run("join", "--user-id", second, "--sponsor-id", first), 3, "streamline.join",
		networkengine.StreamlineChangeRequest{Operation: networkengine.StreamlineOperationJoin, UserID: second, SponsorID: first})
	s.requireAppended(t, s.run("set-allowance", "--user-id", first, "--total", "2"), 4, "streamline.set_allowance",
		networkengine.StreamlineChangeRequest{Operation: networkengine.StreamlineOperationSetAllowance, UserID: first, Total: &total})

	unchanged := s.run("set-allowance", "--user-id", first, "--total", "2")
	requireNothingAppended(t, unchanged, "nothing had to change; no event was appended to stream streamline-"+s.id+"\n")

	head := "streamline: " + s.id + "\nstreamline version: 4\n"
	assert.Equal(t, streamlineRun{stdout: head + "assignment_mode: sponsor_stream\nper_enrollment_choice: false\nfreeze_on_demotion: freeze_owner\n" +
		"people: 2\nopen streams: 2\n\nstream: 1\nowner: " + first + "\nfrozen: no\npeople: 2\n\nstream: 2\nowner: " + first + "\nfrozen: no\npeople: 1\n"},
		s.run("show"))
	assert.Equal(t, streamlineRun{stdout: "person: " + second + "\n" + head + "sponsor: " + first + "\nsits in streams: 1\nowns streams: none\n"},
		s.run("show", "--user-id", second))
	assert.Equal(t, streamlineRun{stdout: "stream: 1\n" + head + "owner: " + first + "\nfrozen: no\npeople: 2\n" +
		"person: " + first + ", sponsor: none\nperson: " + second + ", sponsor: " + first + "\n"},
		s.run("show", "--stream-id", "1"))
	missing := s.run("show", "--stream-id", "9")
	assert.Equal(t, 1, exitCode(missing.err))
	assert.Contains(t, missing.stderr, "streamline "+s.id+" has no open stream 9 at version 4")

	s.requireAppended(t, s.run("remove", "--user-id", second), 5, "streamline.remove",
		networkengine.StreamlineChangeRequest{Operation: networkengine.StreamlineOperationRemove, UserID: second})
	assert.Equal(t, streamlineRun{stdout: "person: " + first + "\nstreamline: " + s.id + "\nstreamline version: 5\nsponsor: none\n" +
		"sits in streams: 1, 2\nowns streams: 1, 2\n"}, s.run("show", "--user-id", first))
	assert.Equal(t, streamlineRun{stdout: "loaded streamline " + s.id + " (1 people)\n"}, s.run("load"))

	bad := s.saveUnusable(t, 5)
	stopped := s.run("load")
	assert.Equal(t, 1, exitCode(stopped.err))
	assert.Contains(t, stopped.stderr, "load stopped at redelivery: ")
	assert.Contains(t, stopped.stderr, "user "+testUserID(9)+" holds no seat")
	rejected := s.run("reject-event", "--event-id", bad)
	require.NoError(t, rejected.err, rejected.stderr)
	stream := s.stream(t, "streamline-"+s.id)
	require.Len(t, stream, 7)
	rejection := stream[6]
	assert.Equal(t, "appended rejection "+rejection.ID+" at version 7 to stream streamline-"+s.id+" for event "+bad+"; projected\n", rejected.stdout)
	rejectionRequest, retried := cutRequestID(t, rejected.stderr)
	assert.Regexp(t, "^retrying event "+bad+" at version 6 returned: .* holds no seat.*\n$", retried)
	var named networkengine.StreamlineEventRejectedPayload
	require.NoError(t, json.Unmarshal(rejection.Payload, &named))
	assert.Equal(t, networkengine.StreamlineEventRejectedPayload{StructureID: s.id, RejectedEventID: bad, RejectedVersion: 6,
		RejectedType: networkengine.EventTypeStreamlineChanged, Reason: testReason}, named)
	assert.Equal(t, rejectionRequest, requireRecordedAs(t, rejection, "streamline.reject_event", ""))
	assert.Equal(t, streamlineRun{stdout: "loaded streamline " + s.id + " (1 people)\n"}, s.run("load"))

	stored := s.rowText(t)
	_, err := s.pool.Exec(t.Context(), `UPDATE streamlines SET next_stream_id = 9`)
	require.NoError(t, err)
	differs := s.run("load")
	assert.Equal(t, 1, exitCode(differs.err))
	assert.Contains(t, differs.stderr, "the store's is 9. Run mlmforge streamline rebuild-tables --streamline-id "+s.id+" to replace the stored rows")
	refused := s.run("join", "--user-id", testUserID(8))
	assert.Equal(t, 1, exitCode(refused.err))
	assert.Equal(t, 1, strings.Count(refused.stderr, "Run mlmforge streamline rebuild-tables --streamline-id "+s.id), refused.stderr)
	rebuilt := s.run("rebuild-tables")
	require.NoError(t, rebuilt.err)
	assert.Empty(t, rebuilt.stderr)
	assert.Regexp(t, `^the stored rows of streamline `+s.id+` differ from the rows its events give
streamlines: 0 missing, 0 extra, 1 different
  stored: \{.*"next_stream_id":9,.*\}
  events: \{.*"next_stream_id":3,.*\}
streamline_streams: 0 missing, 0 extra, 0 different
streamline_seats: 0 missing, 0 extra, 0 different
streamline_members: 0 missing, 0 extra, 0 different
replaced the stored rows of streamline `+s.id+` with the rows its events through version 7 give
$`, rebuilt.stdout)
	assert.Equal(t, stored, s.rowText(t))
	assert.Equal(t, streamlineRun{stdout: "nothing differed and no row was changed; the stored rows of streamline " + s.id +
		" match its events through version 7\n"}, s.run("rebuild-tables"))
	assert.Len(t, s.stream(t, "streamline-"+s.id), 7)

	var leaves []string
	for _, path := range leafPaths(newStreamlineCmd(), nil) {
		leaves = append(leaves, strings.Join(path, " "))
	}
	assert.ElementsMatch(t, leaves, slices.Collect(maps.Keys(s.ran)))
}

// rowText returns every row of the streamline tables as text, by table.
func (s *savedStreamline) rowText(t *testing.T) map[string]string {
	t.Helper()
	rows := map[string]string{}
	for _, table := range []string{"streamlines", "streamline_streams", "streamline_seats", "streamline_members"} {
		var text string
		require.NoError(t, s.pool.QueryRow(t.Context(),
			`SELECT coalesce(string_agg(r::text, E'\n' ORDER BY r::text), '') FROM `+table+` r`).Scan(&text))
		rows[table] = text
	}
	return rows
}

// saveUnusable appends an event that takes out a person who is not in the
// streamline, and returns its ID.
func (s *savedStreamline) saveUnusable(t *testing.T, after int64) string {
	t.Helper()
	at, absent := time.Date(2026, 9, 2, 0, 0, 0, 0, time.UTC), testUserID(9)
	payload, err := json.Marshal(networkengine.StreamlineChangedPayload{Schema: 1, StructureID: s.id, ChangedAt: at, Policy: "v1",
		Steps:   []networkengine.StreamStep{{Kind: networkengine.StreamStepLeave, UserID: absent}},
		Request: networkengine.StreamlineChangeRequest{Operation: networkengine.StreamlineOperationRemove, UserID: absent}})
	require.NoError(t, err)
	event := platform.NewEvent{ID: uuid.NewString(), Type: networkengine.EventTypeStreamlineChanged, Payload: payload}
	require.NoError(t, s.events.Append(t.Context(), "streamline-"+s.id, after, []platform.NewEvent{event}))
	return event.ID
}

func TestStreamlineCreate_ExitsThreeUntilARepeatBringsTheStoreLevel(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	t.Setenv("PGOPTIONS", "")
	t.Setenv(statementTimeoutEnv, "")
	t.Setenv(lockTimeoutEnv, "500ms")
	s := newSavedStreamline(t, 13262)
	held := holdTx(t)
	_, err := held.Exec(t.Context(), `INSERT INTO streamlines
		(structure_id, assignment_mode, enrollment_stream_choice, freeze_on_demotion, next_stream_id, projected_version, created_at)
		VALUES ($1, 'sponsor_stream', false, 'freeze_owner', 1, 1, now())`, s.id)
	require.NoError(t, err)

	first := s.run("create")

	assert.Equal(t, 3, exitCode(first.err), first.stderr)
	event := appendedEventID(t, first.stdout)
	assert.Contains(t, first.stdout, "; projection returned an error\n")
	assert.Contains(t, first.stderr, "lock_timeout is 500ms")
	requestID, _ := cutRequestID(t, first.stderr)
	saved := "this request was already saved, as event " + event + " at version 1 of stream streamline-" + s.id + "; nothing was appended\n"

	behind := s.run("create", "--request-id", requestID)

	assert.Equal(t, 3, exitCode(behind.err), behind.stderr)
	assert.Equal(t, saved, behind.stdout)
	assert.Contains(t, behind.stderr, "The streamline has no projection row.\n")
	shown := s.run("show")
	require.NoError(t, shown.err)
	assert.Contains(t, shown.stdout, "the stored streamline may be behind: it records no version, and its saved events end at version 1\nstored rows: none\n")

	require.NoError(t, held.Rollback(t.Context()))
	level := s.run("create", "--request-id", requestID)

	requireNothingAppended(t, level, "redelivered event "+event+" at version 1\n"+saved)
	assert.Len(t, s.stream(t, "streamline-"+s.id), 1)
	shown = s.run("show")
	require.NoError(t, shown.err)
	assert.True(t, strings.HasPrefix(shown.stdout, "streamline: "+s.id+"\nstreamline version: 1\n"), shown.stdout)
}

func TestStreamlineJoin_ARefusalExitsOneWhenSavedAndFourWhenNot(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	s := newSavedStreamline(t, 13263)
	require.NoError(t, s.run("create").err)
	refusals := "streamline_refusal-" + s.id

	refused := s.run("join", "--user-id", testUserID(2), "--sponsor-id", testUserID(9))

	assert.Equal(t, 1, exitCode(refused.err))
	assert.Contains(t, refused.stderr, "Error: sponsor "+testUserID(9)+" is not in the streamline\n")
	stored := s.stream(t, refusals)
	require.Len(t, stored, 1)
	requestID, _ := cutRequestID(t, refused.stderr)
	assert.Equal(t, requestID, requireRecordedAs(t, stored[0], "streamline.join", testReason))
	var refusal networkengine.StreamlineJoinRefusedPayload
	require.NoError(t, json.Unmarshal(stored[0].Payload, &refusal))
	assert.Equal(t, []string{s.id, testUserID(2), testUserID(9)}, []string{refusal.StructureID, refusal.UserID, refusal.SponsorID})
	recorded := "recorded the refusal as event " + stored[0].ID + " in stream " + refusals + "\n"
	assert.Equal(t, recorded, refused.stdout)

	repeat := s.run("join", "--user-id", testUserID(2), "--sponsor-id", testUserID(9), "--request-id", requestID)
	assert.Equal(t, 1, exitCode(repeat.err), repeat.stderr)
	assert.Equal(t, recorded, repeat.stdout)
	for _, other := range [][2]string{{testUserID(3), testUserID(9)}, {testUserID(2), testUserID(8)}} {
		reused := s.run("join", "--user-id", other[0], "--sponsor-id", other[1], "--request-id", requestID)
		assert.Equal(t, 4, exitCode(reused.err), reused.stderr)
		assert.Empty(t, reused.stdout)
		assert.Contains(t, reused.stderr, "sponsor "+other[1]+" is not in the streamline; event "+requestID+" in stream "+refusals+
			" already has this request's ID and records the refusal of person "+testUserID(2)+" with sponsor "+testUserID(9)+
			"; this refusal was not recorded. For a different join, leave out --request-id\n")
	}
	assert.Equal(t, stored, s.stream(t, refusals))

	unreadable := uuid.NewString()
	require.NoError(t, s.events.Append(t.Context(), refusals, -1, []platform.NewEvent{
		{ID: unreadable, Type: networkengine.EventTypeStreamlineJoinRefused, Payload: json.RawMessage(`{"user_id": 2}`)}}))
	unread := s.run("join", "--user-id", testUserID(2), "--sponsor-id", testUserID(9), "--request-id", unreadable)
	assert.Equal(t, 4, exitCode(unread.err), unread.stderr)
	assert.Empty(t, unread.stdout)
	assert.Contains(t, unread.stderr, "; whether this refusal was recorded is unknown")

	_, err := s.pool.Exec(t.Context(), `ALTER TABLE events ADD CONSTRAINT refuse_streamline_refusals CHECK (stream NOT LIKE 'streamline_refusal-%') NOT VALID`)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := s.pool.Exec(context.Background(), `ALTER TABLE events DROP CONSTRAINT IF EXISTS refuse_streamline_refusals`)
		require.NoError(t, err)
	})

	unsaved := s.run("join", "--user-id", testUserID(2), "--sponsor-id", testUserID(9))

	assert.Equal(t, 4, exitCode(unsaved.err), unsaved.stderr)
	assert.Empty(t, unsaved.stdout)
	assert.Contains(t, unsaved.stderr, "sponsor "+testUserID(9)+" is not in the streamline")
	assert.Contains(t, unsaved.stderr, "the refusal was not confirmed as recorded")
	assert.Contains(t, unsaved.stderr, "refuse_streamline_refusals")
	assert.Len(t, s.stream(t, refusals), 2)
}
