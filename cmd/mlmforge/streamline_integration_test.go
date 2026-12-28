package main

import (
	"context"
	"encoding/json"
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
	pool   *pgxpool.Pool
	events platform.EventStore
	ran    map[string]bool // the commands that were run
}

func newSavedStreamline(t *testing.T, number int) *savedStreamline {
	t.Helper()
	worker, pool := requireWorker(t), pgContainer.NewPool(t)
	return &savedStreamline{id: testTreeID(number), worker: worker, pool: pool, events: platform.NewPostgresEventStore(pool), ran: map[string]bool{}}
}

// run runs one command. A command that appends asks as testAdmin, for testReason.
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
	r.stdout, r.stderr, r.err = runRoot(append(args, more...)...)
	return r
}

// stream returns the events of a stream.
func (s *savedStreamline) stream(t *testing.T, name string) []platform.Event {
	t.Helper()
	events, err := s.events.ReadStream(t.Context(), name, 1, 0)
	require.NoError(t, err)
	return events
}

// requireAppended requires that r exited 0 and that the event it appended is
// the streamline's last, at version. It returns the request ID.
func (s *savedStreamline) requireAppended(t *testing.T, r streamlineRun, version int, permission string) string {
	t.Helper()
	require.NoError(t, r.err, r.stderr)
	requestID, _ := cutRequestID(t, r.stderr)
	stream := s.stream(t, "streamline-"+s.id)
	require.Len(t, stream, version)
	last := stream[version-1]
	require.Equal(t, requestID, requireRecordedAs(t, last, permission, testReason))
	return requestID
}

func TestStreamlineCommands_DriveASavedStreamline(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	s := newSavedStreamline(t, 13261)
	first, second := testUserID(1), testUserID(2)
	appended := func(version string) string {
		return "^appended event " + eventIDPattern + " at version " + version + " to stream streamline-" + s.id + "; projected\n$"
	}

	created := s.run("create")
	s.requireAppended(t, created, 1, "streamline.create")
	assert.Regexp(t, appended("1"), created.stdout)

	joined := s.run("join", "--user-id", first, "--enrolled-at", "2026-09-01T12:30:00Z")
	joinID := s.requireAppended(t, joined, 2, "streamline.join")
	assert.Regexp(t, appended("2"), joined.stdout)
	joinEvent := appendedEventID(t, joined.stdout)

	again := s.run("join", "--user-id", first, "--request-id", joinID)
	require.NoError(t, again.err, again.stderr)
	assert.Equal(t, "this request was already saved, as event "+joinEvent+" at version 2 of stream streamline-"+s.id+"; nothing was appended\n"+
		"saved enrollment time: 2026-09-01T12:30:00Z\n", again.stdout)

	reused := s.run("join", "--user-id", second, "--sponsor-id", first, "--request-id", joinID)
	assert.Equal(t, 1, exitCode(reused.err))
	assert.Contains(t, reused.stderr, "Error: request ID "+joinID+" saved event "+joinEvent)

	s.requireAppended(t, s.run("join", "--user-id", second, "--sponsor-id", first), 3, "streamline.join")
	s.requireAppended(t, s.run("set-allowance", "--user-id", first, "--total", "2"), 4, "streamline.set_allowance")

	unchanged := s.run("set-allowance", "--user-id", first, "--total", "2")
	require.NoError(t, unchanged.err, unchanged.stderr)
	assert.Equal(t, "nothing had to change; no event was appended to stream streamline-"+s.id+"\n", unchanged.stdout)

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

	s.requireAppended(t, s.run("remove", "--user-id", second), 5, "streamline.remove")
	assert.Equal(t, streamlineRun{stdout: "loaded streamline " + s.id + " (1 people)\n"}, s.run("load"))

	bad := s.saveUnusable(t, 5)
	stopped := s.run("load")
	assert.Equal(t, 1, exitCode(stopped.err))
	assert.Contains(t, stopped.stderr, "load stopped at redelivery: ")
	rejected := s.run("reject-event", "--event-id", bad)
	require.NoError(t, rejected.err, rejected.stderr)
	assert.Regexp(t, "^appended rejection "+eventIDPattern+" at version 7 to stream streamline-"+s.id+" for event "+bad+"; projected\n$", rejected.stdout)
	rejection := s.stream(t, "streamline-"+s.id)[6]
	rejectionRequest, _ := cutRequestID(t, rejected.stderr)
	var named networkengine.StreamlineEventRejectedPayload
	require.NoError(t, json.Unmarshal(rejection.Payload, &named))
	assert.Equal(t, testReason, named.Reason)
	assert.Equal(t, rejectionRequest, requireRecordedAs(t, rejection, "streamline.reject_event", ""))
	assert.Equal(t, streamlineRun{stdout: "loaded streamline " + s.id + " (1 people)\n"}, s.run("load"))

	var leaves []string
	for _, path := range leafPaths(newStreamlineCmd(), nil) {
		leaves = append(leaves, strings.Join(path, " "))
	}
	assert.ElementsMatch(t, leaves, slices.Collect(maps.Keys(s.ran)))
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

func TestStreamlineCreate_ExitsThreeUntilARepeatFindsTheStoreLevel(t *testing.T) {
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

	require.NoError(t, level.err, level.stderr)
	assert.Equal(t, "redelivered event "+event+" at version 1\n"+saved, level.stdout)
	assert.Len(t, s.stream(t, "streamline-"+s.id), 1)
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
	assert.Equal(t, "recorded the refusal as event "+stored[0].ID+" in stream "+refusals+"\n", refused.stdout)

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
	assert.Len(t, s.stream(t, refusals), 1)
}
