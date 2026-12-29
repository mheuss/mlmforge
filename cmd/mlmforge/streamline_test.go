package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/config"
	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/mlmforge/mlmforge/internal/testutil"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// streamlineAnswer is a writer that records each request and answers all of
// them the same way.
type streamlineAnswer struct {
	write    networkengine.WriteResult
	load     networkengine.LoadResult
	reject   networkengine.RejectResult
	rebuilt  networkengine.RebuildResult
	tables   []networkengine.TableDifferences // what a rebuild reports; nil for no report
	err      error
	timeouts *timeoutRecord
	asked    []any
	onCall   func()
}

func (a *streamlineAnswer) record(request any) {
	a.asked = append(a.asked, request)
	if a.onCall != nil {
		a.onCall()
	}
}

func (a *streamlineAnswer) Create(_ context.Context, r networkengine.CreateStreamlineRequest) (networkengine.WriteResult, error) {
	a.record(r)
	return a.write, a.err
}

func (a *streamlineAnswer) Join(_ context.Context, r networkengine.StreamlineJoinRequest) (networkengine.WriteResult, error) {
	a.record(r)
	return a.write, a.err
}

func (a *streamlineAnswer) Remove(_ context.Context, r networkengine.StreamlineRemoveRequest) (networkengine.WriteResult, error) {
	a.record(r)
	return a.write, a.err
}

func (a *streamlineAnswer) SetAllowance(_ context.Context, r networkengine.StreamlineAllowanceRequest) (networkengine.WriteResult, error) {
	a.record(r)
	return a.write, a.err
}

func (a *streamlineAnswer) Load(_ context.Context, id string) (networkengine.LoadResult, error) {
	a.record(id)
	return a.load, a.err
}

func (a *streamlineAnswer) Reject(_ context.Context, r networkengine.StreamlineRejectRequest) (networkengine.RejectResult, error) {
	a.record(r)
	return a.reject, a.err
}

func (a *streamlineAnswer) RebuildTables(_ context.Context, id string, report func([]networkengine.TableDifferences) error) (networkengine.RebuildResult, error) {
	a.record(id)
	if a.tables != nil {
		if err := report(a.tables); err != nil {
			return networkengine.RebuildResult{}, err
		}
	}
	return a.rebuilt, a.err
}

// streamlineRun is what one streamline command printed and returned.
type streamlineRun struct {
	stdout, stderr string
	err            error
	opened         bool // whether the injected opener ran
}

// run runs one streamline command against a. The command reads events from
// events, which may be nil.
func (a *streamlineAnswer) run(t *testing.T, events platform.EventStore, args ...string) streamlineRun {
	t.Helper()
	var r streamlineRun
	open := func(context.Context, string, string) (*streamlineDeps, error) {
		r.opened = true
		return &streamlineDeps{events: events, timeouts: a.timeouts, release: func() error { return nil }}, nil
	}
	cmd := newStreamlineCmdWith(open, func(*streamlineDeps) streamlineWriter { return a })
	r.stdout, r.stderr, r.err = executeCaptured(cmd, append(args, "--db-url", "postgres://x", "--worker", workerStub(t))...)
	return r
}

// streamlineCommands is a complete command line for each streamline command.
var streamlineCommands = map[string][]string{
	"show":           {"--streamline-id", testTreeID(1)},
	"load":           {"--streamline-id", testTreeID(1)},
	"create":         {"--streamline-id", testTreeID(1), "--admin-id", testAdmin, "--plan", streamlinePlan, "--plan-structure-id", planSecondID},
	"join":           {"--streamline-id", testTreeID(1), "--admin-id", testAdmin, "--user-id", testUserID(2)},
	"remove":         {"--streamline-id", testTreeID(1), "--admin-id", testAdmin, "--user-id", testUserID(2), "--reason", testReason},
	"set-allowance":  {"--streamline-id", testTreeID(1), "--admin-id", testAdmin, "--user-id", testUserID(2), "--total", "3"},
	"reject-event":   {"--streamline-id", testTreeID(1), "--admin-id", testAdmin, "--event-id", testEventID, "--reason", testReason},
	"rebuild-tables": {"--streamline-id", testTreeID(1)},
}

// appends reports whether a streamline command appends an event.
func appends(name string) bool {
	return name != "show" && name != "load" && name != "rebuild-tables"
}

// cutRequestID checks that stderr starts with a request ID, and returns the ID
// and the rest of stderr.
func cutRequestID(t *testing.T, stderr string) (id, rest string) {
	t.Helper()
	line, rest, _ := strings.Cut(stderr, "\n")
	id, found := strings.CutPrefix(line, "request ID: ")
	require.True(t, found, "stderr starts with: %s", line)
	require.NoError(t, uuid.Validate(id))
	return id, rest
}

func TestStreamlineCommands_TheTableNamesEveryCommand(t *testing.T) {
	var leaves, named []string
	for _, path := range leafPaths(newStreamlineCmd(), nil) {
		leaves = append(leaves, strings.Join(path, " "))
	}
	for name := range streamlineCommands {
		named = append(named, name)
	}
	require.NotEmpty(t, leaves)
	require.ElementsMatch(t, leaves, named)
}

func TestStreamlineCommands_RefuseAnIDThatIsNotAUUIDBeforeTheDatabaseOpens(t *testing.T) {
	for name, flags := range streamlineCommands {
		cmd, _, err := newStreamlineCmd().Find([]string{name})
		require.NoError(t, err)
		tried := 0
		cmd.Flags().VisitAll(func(flag *pflag.Flag) {
			if !strings.Contains(flag.Usage, "(UUID)") {
				return
			}
			tried++
			for _, value := range []string{"", "x", uuid.Nil.String()} {
				t.Run(name+"/"+flag.Name+"/"+value, func(t *testing.T) {
					answer := &streamlineAnswer{}

					r := answer.run(t, nil, append(append([]string{name}, flags...), "--"+flag.Name, value)...)

					want := " is not a UUID"
					if value == uuid.Nil.String() {
						want = " is all zeros"
					}
					require.EqualError(t, r.err, fmt.Sprintf("--%s %q%s", flag.Name, value, want))
					assert.NotContains(t, r.stderr, "request ID:")
					assert.False(t, r.opened, "the command opened its dependencies")
					assert.Empty(t, answer.asked)
				})
			}
		})
		assert.Positive(t, tried, name)
	}
}

func TestStreamlineCommands_ARefusedConnStringPrintsNoPassword(t *testing.T) {
	ran := 0
	for name, flags := range streamlineCommands {
		for _, tc := range testutil.ConnStringCases() {
			if tc.PgxStage == "" || tc.ResolveStage != "" {
				continue
			}
			ran++
			t.Run(name+"/"+tc.Name, func(t *testing.T) {
				testutil.IsolatePgxEnv(t)
				want := "open database pool: " + testutil.RefusalText(t, "pgx", tc.PgxStage)

				stdout, stderr, err := executeRootCaptured(append([]string{"streamline", name, "--db-url", tc.ConnString, "--worker", workerStub(t)}, flags...)...)

				if appends(name) {
					_, stderr = cutRequestID(t, stderr)
				}
				requireRefusalPrinted(t, tc, want, stdout, stderr, err)
			})
		}
	}
	assert.Positive(t, ran, "connection strings tried")
}

// storedStreamline is a store that holds one streamline.
type storedStreamline struct {
	networkengine.StreamlineStore
	version int64
	rows    *networkengine.StreamlineRows
	events  platform.EventStore // what a rebuild refills the rows from
	err     error
}

func (s storedStreamline) ProjectedVersion(context.Context, string) (int64, bool, error) {
	return s.version, s.rows != nil, s.err
}

func (s storedStreamline) ProjectedRows(context.Context, string) (int64, *networkengine.StreamlineRows, error) {
	return s.version, s.rows, s.err
}

// RebuildRows refills and checks the rows, and stores nothing.
func (s storedStreamline) RebuildRows(ctx context.Context, r networkengine.StreamlineRebuild) (bool, error) {
	if err := r.Refill(ctx, s.events, func(context.Context, []networkengine.StreamStep, int64) error { return nil }); err != nil {
		return false, err
	}
	return false, r.Check(s.rows)
}

// streamlineEventStore holds a streamline stream that starts with a created
// event and ends at last.
func streamlineEventStore(t *testing.T, id string, last int) *platform.MemoryEventStore {
	t.Helper()
	events, choice := platform.NewMemoryEventStore(), true
	for version := range last {
		eventType, payload := networkengine.EventTypeStreamlineChanged, any(networkengine.StreamlineChangedPayload{StructureID: id})
		if version == 0 {
			eventType, payload = networkengine.EventTypeStreamlineCreated, networkengine.StreamlineCreatedPayload{
				Schema: 1, StructureID: id, AssignmentMode: config.AssignmentModeSponsorStream, EnrollmentStreamChoice: &choice,
				FreezeOnDemotion: config.FreezeOnDemotionFreezeOwner, CreatedAt: time.Date(2026, 9, 23, 13, 0, 0, 0, time.UTC)}
		}
		data, err := json.Marshal(payload)
		require.NoError(t, err)
		require.NoError(t, events.Append(t.Context(), networkengine.StreamlineStreamName(id), int64(version),
			[]platform.NewEvent{{ID: uuid.NewString(), Type: eventType, Payload: data}}))
	}
	return events
}

// twoStreams holds person 1, who owns and sits in both streams, and person 2,
// who sits in the second.
func twoStreams() *networkengine.StreamlineRows {
	first, second := testUserID(1), testUserID(2)
	return &networkengine.StreamlineRows{
		Settings: networkengine.StreamlineSettings{AssignmentMode: config.AssignmentModeSponsorStream, EnrollmentStreamChoice: true,
			FreezeOnDemotion: config.FreezeOnDemotionFreezeOwner},
		NextStreamID: 4,
		Streams: []networkengine.StreamState{
			{ID: 1, OwnerID: &first, People: []networkengine.StreamPerson{{UserID: first}}},
			{ID: 3, Frozen: true, OwnerID: &first, People: []networkengine.StreamPerson{{UserID: first}, {UserID: second}}},
		},
		Members: []networkengine.StreamlineMember{{UserID: first}, {UserID: second, SponsorID: &first}},
	}
}

func TestStreamlineShow_Prints(t *testing.T) {
	id, first, second := testTreeID(1), testUserID(1), testUserID(2)
	head := "streamline: " + id + "\nstreamline version: 3\n"
	settings := "assignment_mode: sponsor_stream\nper_enrollment_choice: true\nfreeze_on_demotion: freeze_owner\n"
	streams := "people: 2\nopen streams: 2\n" +
		"\nstream: 1\nowner: " + first + "\nfrozen: no\npeople: 1\n" +
		"\nstream: 3\nowner: " + first + "\nfrozen: yes\npeople: 2\n"
	behind := "note: the stored streamline is behind: it is at version 3, and its saved events end at version 4\n"
	unowned := twoStreams()
	unowned.Streams, unowned.Streams[0].OwnerID = unowned.Streams[:1], nil
	for name, tc := range map[string]struct {
		last   int
		store  storedStreamline
		person string
		want   string
	}{
		"a streamline":           {3, storedStreamline{version: 3, rows: twoStreams()}, "", head + settings + streams},
		"rows that are behind":   {4, storedStreamline{version: 3, rows: twoStreams()}, "", head + behind + settings + streams},
		"a stream with no owner": {3, storedStreamline{version: 3, rows: unowned}, "", head + settings + "people: 2\nopen streams: 1\n\nstream: 1\nowner: none\nfrozen: no\npeople: 1\n"},
		"no rows": {2, storedStreamline{}, "", "streamline: " + id + "\nstreamline version: 0\n" +
			"note: the stored streamline may be behind: it records no version, and its saved events end at version 2\nstored rows: none\n"},
		"an owner": {3, storedStreamline{version: 3, rows: twoStreams()}, first,
			"person: " + first + "\n" + head + "sponsor: none\nsits in streams: 1, 3\nowns streams: 1, 3\n"},
		"a person who owns nothing, in rows that are behind": {4, storedStreamline{version: 3, rows: twoStreams()}, second,
			"person: " + second + "\n" + head + behind + "sponsor: " + first + "\nsits in streams: 3\nowns streams: none\n"},
	} {
		t.Run(name, func(t *testing.T) {
			var more []string
			if tc.person != "" {
				more = []string{"--user-id", tc.person}
			}
			stdout, stderr, err := runStreamlineShow(t, streamlineEventStore(t, id, tc.last), tc.store, id, more...)

			require.NoError(t, err)
			assert.Empty(t, stderr)
			assert.Equal(t, tc.want, stdout)
		})
	}
}

func TestStreamlineShow_PrintsOneStreamsPeopleInOrder(t *testing.T) {
	id, first, second := testTreeID(1), testUserID(1), testUserID(2)
	held := storedStreamline{version: 3, rows: twoStreams()}
	held.rows.Streams[1].People = []networkengine.StreamPerson{{UserID: second}, {UserID: first}}
	held.rows.Streams = append(held.rows.Streams, networkengine.StreamState{ID: 4})
	head := "streamline: " + id + "\nstreamline version: 3\n"
	behind := "note: the stored streamline is behind: it is at version 3, and its saved events end at version 4\n"
	for name, tc := range map[string]struct {
		last         int
		stream, want string
	}{
		"in stored order": {3, "3", "stream: 3\n" + head + "owner: " + first + "\nfrozen: yes\npeople: 2\n" +
			"person: " + second + ", sponsor: " + first + "\nperson: " + first + ", sponsor: none\n"},
		"rows that are behind": {4, "1", "stream: 1\n" + head + behind + "owner: " + first + "\nfrozen: no\npeople: 1\n" +
			"person: " + first + ", sponsor: none\n"},
		"nobody in it": {3, "4", "stream: 4\n" + head + "owner: none\nfrozen: no\npeople: 0\n"},
	} {
		t.Run(name, func(t *testing.T) {
			stdout, stderr, err := runStreamlineShow(t, streamlineEventStore(t, id, tc.last), held, id, "--stream-id", tc.stream)

			require.NoError(t, err)
			assert.Empty(t, stderr)
			assert.Equal(t, tc.want, stdout)
		})
	}
}

// runStreamlineShow runs show over a store.
func runStreamlineShow(t *testing.T, events platform.EventStore, store networkengine.StreamlineStore, id string, more ...string) (stdout, stderr string, err error) {
	t.Helper()
	cmd := newStreamlineShowCmd(
		func() (dbTarget, string, error) { return dbTarget{}, "", nil },
		func(context.Context, string, string) (*streamlineDeps, error) {
			return &streamlineDeps{events: events, store: store, release: func() error { return nil }}, nil
		})
	return executeCaptured(cmd, append([]string{"--streamline-id", id}, more...)...)
}

func TestStreamlineShow_Fails(t *testing.T) {
	id, unread, held := testTreeID(1), errors.New("unread"), storedStreamline{version: 3, rows: twoStreams()}
	for name, tc := range map[string]struct {
		last  int
		store storedStreamline
		id    string
		more  []string
		want  string
	}{
		"no such streamline":       {0, storedStreamline{}, id, nil, "streamline " + id + " does not exist: it has no saved events and no stored rows"},
		"no such person":           {3, held, id, []string{"--user-id", testUserID(9)}, "person " + testUserID(9) + " is not in streamline " + id + " at version 3"},
		"no such stream":           {3, held, id, []string{"--stream-id", "2"}, "streamline " + id + " has no open stream 2 at version 3"},
		"a stream named 0":         {3, held, id, []string{"--stream-id", "0"}, "streamline " + id + " has no open stream 0 at version 3"},
		"a failed read":            {3, storedStreamline{err: unread}, id, nil, "read the stored rows of streamline " + id + ": unread"},
		"an ID that is not a UUID": {3, held, "s", nil, `--streamline-id "s" is not a UUID`},
	} {
		t.Run(name, func(t *testing.T) {
			stdout, _, err := runStreamlineShow(t, streamlineEventStore(t, id, tc.last), tc.store, tc.id, tc.more...)

			require.EqualError(t, err, tc.want)
			assert.Equal(t, 1, exitCode(err))
			assert.Empty(t, stdout)
		})
	}
	_, _, err := executeRootCaptured("streamline", "show", "--streamline-id", id, "--user-id", "", "--db-url", "postgres://x")
	assert.EqualError(t, err, `--user-id "" is not a UUID`)
	_, _, err = executeRootCaptured("streamline", "show", "--streamline-id", id, "--user-id", testUserID(1), "--stream-id", "1", "--db-url", "postgres://x")
	assert.EqualError(t, err, "--user-id and --stream-id were both given; give one of them")
}

func TestStreamlineShow_ReturnsAFailedWrite(t *testing.T) {
	broken := errors.New("broken pipe")

	assert.ErrorIs(t, printStreamline(brokenOut{broken}, networkengine.StoredStreamline{}), broken)
	assert.ErrorIs(t, printStream(brokenOut{broken}, networkengine.StoredStreamline{}, networkengine.StreamState{}, nil), broken)
	assert.ErrorIs(t, printStreamlinePlace(brokenOut{broken}, networkengine.StoredStreamline{}, networkengine.StreamlinePlace{}), broken)
}

func TestStreamlineShow_ReachesTheDatabaseWithNoWorkerSet(t *testing.T) {
	t.Setenv(workerPathEnv, "")
	testutil.IsolatePgxEnv(t)

	_, _, err := executeRootCaptured("streamline", "show", "--db-url", "postgres://user@localhost:1/db", "--streamline-id", testTreeID(1))

	require.ErrorContains(t, err, "reach database")
}

// printedError is the line the root prints for err.
func printedError(err error) string {
	if err == nil {
		return ""
	}
	return "Error: " + err.Error() + "\n"
}

func TestStreamlineLoad_ReportsWhatTheLoadDid(t *testing.T) {
	id := testTreeID(1)
	caughtUp := &networkengine.CaughtUpEvent{EventID: "e4", Version: 4}
	for name, tc := range map[string]struct {
		answer         streamlineAnswer
		stdout, stderr string
		failure        string
	}{
		"a load":         {streamlineAnswer{load: networkengine.LoadResult{TreeID: id, Nodes: 3}}, "loaded streamline " + id + " (3 people)\n", "", ""},
		"nobody in it":   {streamlineAnswer{load: networkengine.LoadResult{TreeID: id}}, "loaded streamline " + id + " (0 people)\n", "", ""},
		"with a warning": {streamlineAnswer{load: networkengine.LoadResult{TreeID: id, Nodes: 1, Warnings: []string{"w"}, ReleaseErr: errors.New("r")}}, "loaded streamline " + id + " (1 people)\n", "warning: w\nwarning: releasing the streamline lock reported: r\n", ""},
		"a redelivery": {streamlineAnswer{load: networkengine.LoadResult{TreeID: id, Nodes: 1, CaughtUp: caughtUp,
			ProjectedAfter: &networkengine.ProjectionObservation{Version: 4, Found: true}}},
			"redelivered event e4 at version 4\nloaded streamline " + id + " (1 people)\n", "", ""},
		"a redelivery that left no row": {streamlineAnswer{load: networkengine.LoadResult{TreeID: id, CaughtUp: caughtUp,
			ProjectedAfter: &networkengine.ProjectionObservation{}}, err: errors.New("no count")},
			"redelivered event e4 at version 4; the streamline has no projection row\n", "", "load failed: no count"},
		"a failed build": {streamlineAnswer{err: &networkengine.TreeReplayError{TreeID: id, Stage: networkengine.TreeReplayStageCreate, Err: errors.New("no engine")}},
			"", "", "load stopped at the create stage while building the streamline from its stream: "},
		"rows a rebuild can fix": {streamlineAnswer{err: &networkengine.RebuildAdvisedError{Advice: "Run the rebuild",
			Err: &networkengine.TreeReplayError{TreeID: id, Stage: networkengine.TreeReplayStageMembership, Mismatch: "one stream too many"}}},
			"", "", "; one stream too many. Run the rebuild"},
	} {
		t.Run(name, func(t *testing.T) {
			r := tc.answer.run(t, nil, "load", "--streamline-id", id)

			assert.Equal(t, tc.stdout, r.stdout)
			assert.Equal(t, tc.stderr, strings.TrimSuffix(r.stderr, printedError(r.err)))
			assert.Equal(t, []any{id}, tc.answer.asked)
			if tc.failure == "" {
				require.NoError(t, r.err)
				return
			}
			require.ErrorContains(t, r.err, tc.failure)
			assert.Equal(t, 1, exitCode(r.err))
		})
	}
}

// emptyStreamlineEngine builds a streamline and holds nobody.
type emptyStreamlineEngine struct{ networkengine.StreamlineEngine }

func (emptyStreamlineEngine) CreateEmptyStreamline(context.Context, string) error { return nil }

func (emptyStreamlineEngine) DropStructure(context.Context, string) (bool, error) { return true, nil }

func (emptyStreamlineEngine) GetStreamline(context.Context, string) (*networkengine.StreamlineState, error) {
	return nil, errors.New("no streamline today")
}

func TestStreamlineCommands_PrintTheProgressOfALongReplay(t *testing.T) {
	// The process's first signal registration must happen outside a synctest bubble.
	_, stop := signal.NotifyContext(t.Context(), os.Interrupt)
	defer stop()

	id, worker := testTreeID(862), workerStub(t)
	line := " streamline " + id + ": reached version 0, target version 1\n"
	for command, want := range map[string]string{
		"load":           "replaying" + line,
		"rebuild-tables": "replaying" + line + "storing the rows of" + line,
	} {
		t.Run(command, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { requireProgress(t, id, worker, command, want) })
		})
	}
}

// requireProgress runs command on a streamline whose events are slow to read,
// and requires that stderr is want.
func requireProgress(t *testing.T, id, worker, command, want string) {
	t.Helper()
	rows := &networkengine.StreamlineRows{NextStreamID: 1, Settings: twoStreams().Settings}
	events := slowReadEvents{streamlineEventStore(t, id, 1)}
	cmd := newStreamlineCmdWith(func(context.Context, string, string) (*streamlineDeps, error) {
		return &streamlineDeps{events: events, store: storedStreamline{version: 1, rows: rows, events: events},
			snapshots: networkengine.NewMemorySnapshotStore(), engine: emptyStreamlineEngine{},
			locker: networkengine.NewMemoryTreeLocker(), release: func() error { return nil }}, nil
	}, newStreamlineWriter)
	var stderr bytes.Buffer
	cmd.SetOut(io.Discard)
	cmd.SetErr(&stderr)
	cmd.SilenceErrors = true
	cmd.SetArgs([]string{command, "--streamline-id", id, "--db-url", "postgres://x", "--worker", worker})

	err := cmd.ExecuteContext(t.Context())

	require.ErrorContains(t, err, "no streamline today")
	require.Equal(t, want, stderr.String())
}
