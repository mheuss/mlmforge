package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/config"
	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// streamlineChanges are the commands that take a --request-id.
var streamlineChanges = []string{"create", "join", "remove", "set-allowance"}

// changeArgs returns a complete command line for a change, followed by more flags.
func changeArgs(command string, more ...string) []string {
	return append(append([]string{command}, streamlineCommands[command]...), more...)
}

// streamlineActor is the actor that a command asks as.
func streamlineActor(requestID, permission string) networkengine.Actor {
	return networkengine.Actor{Type: networkengine.ActorTypeAdmin, ID: testAdmin, Permission: permission, RequestID: requestID}
}

// savedJoin answers every read by event ID with err, or with one payload.
type savedJoin struct {
	platform.EventStore
	payload string
	err     error
}

func (s savedJoin) ReadEvent(context.Context, string) (*platform.Event, error) {
	if s.err != nil {
		return nil, s.err
	}
	return &platform.Event{Payload: json.RawMessage(s.payload)}, nil
}

func TestStreamlineChanges_ReportEachOutcome(t *testing.T) {
	broken, stream := errors.New("no rows"), "streamline-s"
	seen := func(version int64) *networkengine.ProjectionObservation {
		return &networkengine.ProjectionObservation{Version: version, Found: true}
	}
	appended := networkengine.WriteResult{Stream: stream, EventID: "e", Version: 4}
	appendedBehind := networkengine.WriteResult{Stream: stream, EventID: "e", Version: 4, ProjectionErr: broken, Observed: seen(3)}
	repeat := networkengine.WriteResult{Stream: stream, EventID: "e", Version: 4, AlreadySaved: true}
	repeatBehind, repeatLevel := repeat, repeat
	repeatBehind.ProjectionErr, repeatBehind.Observed = broken, seen(3)
	repeatLevel.ProjectionErr, repeatLevel.Observed = broken, seen(6)
	savedLine := "this request was already saved, as event e at version 4 of stream streamline-s; nothing was appended\n"
	repeatWarning := "warning: event e at version 4 was already saved and checking that the store holds it returned an error: no rows. "
	unsaved := &networkengine.RefusalNotRecordedError{Stream: "streamline_refusal-s", EventID: "r", Refusal: errors.New("no such sponsor"), SaveErr: errors.New("lost")}
	for name, tc := range map[string]struct {
		res            networkengine.WriteResult
		err            error
		exit           int
		stdout, stderr string
	}{
		"saved": {res: appended, stdout: "appended event e at version 4 to stream streamline-s; projected\n"},
		"saved, with the store behind": {res: appendedBehind, exit: 3,
			stdout: "appended event e at version 4 to stream streamline-s; projection returned an error\n",
			stderr: "warning: event e at version 4 was appended and its projection returned an error: no rows. " +
				"The streamline's projected version is 3. The next write or streamline load of this streamline redelivers it.\n" +
				"Error: event e at version 4 was appended and the store was not observed current\n"},
		"already saved": {res: repeat, stdout: savedLine},
		"already saved, with the store behind": {res: repeatBehind, exit: 3, stdout: savedLine,
			stderr: repeatWarning + "The streamline's projected version is 3.\n" +
				"Error: event e at version 4 was already saved and the store was not observed current\n"},
		"already saved, with the store past it": {res: repeatLevel, stdout: savedLine, stderr: repeatWarning + "The streamline's projected version is 6.\n"},
		"nothing to change": {res: networkengine.WriteResult{Stream: stream, Unchanged: true},
			stdout: "nothing had to change; no event was appended to stream streamline-s\n"},
		"refused": {res: networkengine.WriteResult{Stream: stream}, err: errors.New("no such person"), exit: 1, stderr: "Error: no such person\n"},
		"refused, and the refusal saved": {err: errors.New("no such sponsor"), exit: 1, stderr: "Error: no such sponsor\n",
			res:    networkengine.WriteResult{Stream: stream, Refusal: &networkengine.RecordedRefusal{EventID: "r", Stream: "streamline_refusal-s"}},
			stdout: "recorded the refusal as event r in stream streamline_refusal-s\n"},
		"refused, and the refusal not confirmed as saved": {res: networkengine.WriteResult{Stream: stream}, err: unsaved, exit: 4,
			stderr: "Error: " + unsaved.Error() + "\n"},
	} {
		for _, command := range streamlineChanges {
			t.Run(command+"/"+name, func(t *testing.T) {
				answer, stdout := &streamlineAnswer{write: tc.res, err: tc.err}, tc.stdout
				if command == "join" && tc.res.AlreadySaved {
					stdout += "saved enrollment time: 2026-09-01T12:30:00Z\n"
				}

				r := answer.run(t, savedJoin{payload: `{"changed_at": "2026-09-01T14:30:00+02:00"}`}, changeArgs(command)...)

				_, stderr := cutRequestID(t, r.stderr)
				assert.Equal(t, tc.exit, exitCode(r.err))
				assert.Equal(t, stdout, r.stdout)
				assert.Equal(t, tc.stderr, stderr)
			})
		}
	}
}

func TestStreamlineJoin_ARequestIDWithAnotherRefusalSaysWhatToDo(t *testing.T) {
	taken := &networkengine.RefusalNotRecordedError{Stream: "streamline_refusal-s", EventID: "r",
		Refusal: errors.New("no such sponsor"), SaveErr: errors.New("taken"), Stored: errors.New("event r is another refusal")}

	r := (&streamlineAnswer{err: taken}).run(t, nil, changeArgs("join")...)

	_, stderr := cutRequestID(t, r.stderr)
	assert.Equal(t, 4, exitCode(r.err))
	require.ErrorIs(t, r.err, taken.Stored)
	assert.Empty(t, r.stdout)
	assert.Equal(t, "Error: no such sponsor; event r is another refusal. For a different join, leave out --request-id\n", stderr)
}

func TestStreamlineSetAllowance_WarnsNextToTheAdviceToRunAgain(t *testing.T) {
	r := (&streamlineAnswer{}).run(t, nil, "set-allowance", "--help")

	require.NoError(t, r.err)
	assert.Contains(t, r.stdout, "run the same command again with --request-id and that ID. "+
		"Before you do, check the person's streams, and which are frozen, with mlmforge streamline show. "+
		"A run that saved no change did not use up its request ID, so running it again can undo a change that was made since. ")
}

func TestReportWrite_AnEndedContextDoesNotDenyASavedEvent(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	lost := errors.New("lost")
	report := func(err error) error {
		var out, warn strings.Builder
		return reportWrite(ctx, streamlineKind, &out, &warn, networkengine.WriteResult{}, err)
	}

	assert.EqualError(t, report(lost), "the command's context ended (context canceled) and no append was confirmed: lost")
	assert.EqualError(t, report(&networkengine.SavedEventError{Err: lost}), "lost")
}

func TestStreamlineChanges_SendTheRequestIDTheyPrint(t *testing.T) {
	requestOf := func(asked any) string {
		switch r := asked.(type) {
		case networkengine.CreateStreamlineRequest:
			return r.Actor.RequestID
		case networkengine.StreamlineJoinRequest:
			return r.Actor.RequestID
		case networkengine.StreamlineRemoveRequest:
			return r.Actor.RequestID
		case networkengine.StreamlineAllowanceRequest:
			return r.Actor.RequestID
		}
		return ""
	}
	given := "ABCDEFAB-CDEF-4BCD-8FAB-CDEFABCDEFAB"
	for _, command := range streamlineChanges {
		t.Run(command, func(t *testing.T) {
			answer := &streamlineAnswer{}
			first, _ := cutRequestID(t, answer.run(t, nil, changeArgs(command)...).stderr)
			second, _ := cutRequestID(t, answer.run(t, nil, changeArgs(command)...).stderr)
			third, _ := cutRequestID(t, answer.run(t, nil, changeArgs(command, "--request-id", given)...).stderr)

			assert.NotEqual(t, first, second)
			assert.Equal(t, uuid.Version(4), uuid.MustParse(first).Version())
			assert.Equal(t, strings.ToLower(given), third)
			require.Len(t, answer.asked, 3)
			assert.Equal(t, []string{first, second, third}, []string{requestOf(answer.asked[0]), requestOf(answer.asked[1]), requestOf(answer.asked[2])})
		})
	}
}

func TestStreamlineCommands_PrintTheRequestIDBeforeTheDatabaseOpens(t *testing.T) {
	for name := range streamlineCommands {
		if !appends(name) {
			continue
		}
		t.Run(name, func(t *testing.T) {
			var opened bool
			root := &cobra.Command{Use: "mlmforge"}
			var printed func() string
			root.AddCommand(newStreamlineCmdWith(func(context.Context, string, string) (*streamlineDeps, error) {
				opened = true
				cutRequestID(t, printed())
				return nil, errors.New("no database")
			}, newStreamlineWriter))
			var out, errOut strings.Builder
			printed = errOut.String
			root.SetOut(&out)
			root.SetErr(&errOut)

			err := execute(root, append([]string{"streamline"}, changeArgs(name, "--db-url", "postgres://x", "--worker", workerStub(t))...))

			require.EqualError(t, err, "no database")
			assert.True(t, opened)
			assert.Empty(t, out.String())
		})
	}
}

func TestStreamlineChanges_RefuseABadFlagBeforeTheDatabase(t *testing.T) {
	event := uuid.NewSHA1(uuid.NameSpaceURL, []byte("e")).String()
	for _, command := range streamlineChanges {
		for name, tc := range map[string]struct{ flag, value, want string }{
			"a request ID that is no UUID": {"--request-id", "again", `--request-id "again" is not a UUID`},
			"an empty request ID":          {"--request-id", "", `--request-id "" is not a UUID`},
			"a request ID of all zeros":    {"--request-id", uuid.Nil.String(), `--request-id "` + uuid.Nil.String() + `" is all zeros`},
			"a request ID that looks like an event ID": {"--request-id", event,
				`--request-id "` + event + `" is a version 5 UUID, which looks like an event ID`},
			"a blank reason": {"--reason", " ", `--reason " " is blank`},
		} {
			t.Run(command+"/"+name, func(t *testing.T) {
				answer := &streamlineAnswer{}

				r := answer.run(t, nil, changeArgs(command, tc.flag, tc.value)...)

				require.EqualError(t, r.err, tc.want)
				assert.Equal(t, "Error: "+tc.want+"\n", r.stderr)
				assert.False(t, r.opened, "the command opened its dependencies")
				assert.Empty(t, answer.asked)
			})
		}
	}
}

// changedPlan writes the plan at path with old replaced by new, and returns the
// new file's path.
func changedPlan(t *testing.T, path, old, new string) string {
	t.Helper()
	plan, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, 1, strings.Count(string(plan), old))
	changed := filepath.Join(t.TempDir(), "plan.yaml")
	require.NoError(t, os.WriteFile(changed, []byte(strings.Replace(string(plan), old, new, 1)), 0o600))
	return changed
}

const planStreams = `      streams:
        assignment_mode: sponsor_stream
        per_enrollment_choice: false
        freeze_on_demotion: freeze_owner
        additional_per_rank:
          Team Lead: 1
          Director: 2
`

func TestStreamlineChanges_NameTheTimeoutThatEndedAProjection(t *testing.T) {
	ended := fmt.Errorf("store the change: %w", statementCancel)
	for command := range streamlineCommands {
		if !appends(command) {
			continue
		}
		t.Run(command, func(t *testing.T) {
			answer := &streamlineAnswer{timeouts: timeoutRecordWith(t), write: networkengine.WriteResult{Stream: "s", EventID: "e", Version: 2, ProjectionErr: ended},
				reject: networkengine.RejectResult{Outcome: networkengine.RejectOutcomeRejected, ProjectionErr: ended}}

			r := answer.run(t, nil, changeArgs(command)...)

			assert.Equal(t, 3, exitCode(r.err))
			assert.Contains(t, r.stderr, "the server canceled the statement: statement_timeout is ")
		})
	}
}

func TestStreamlineCreate_SendsThePlansSettings(t *testing.T) {
	other := changedPlan(t, streamlinePlan, planStreams, `      streams:
        assignment_mode: round_robin
        per_enrollment_choice: true
        freeze_on_demotion: no_effect
        additional_per_rank: {}
`)
	for name, tc := range map[string]struct {
		plan, structure string
		want            networkengine.StreamlineSettings
	}{
		"as the fixture has them": {streamlinePlan, planSecondID, networkengine.StreamlineSettings{
			AssignmentMode: config.AssignmentModeSponsorStream, FreezeOnDemotion: config.FreezeOnDemotionFreezeOwner}},
		"each one changed": {other, strings.ToUpper(planSecondID), networkengine.StreamlineSettings{
			AssignmentMode: config.AssignmentModeRoundRobin, EnrollmentStreamChoice: true, FreezeOnDemotion: config.FreezeOnDemotionNoEffect}},
	} {
		t.Run(name, func(t *testing.T) {
			answer := &streamlineAnswer{}

			r := answer.run(t, nil, changeArgs("create", "--plan", tc.plan, "--plan-structure-id", tc.structure, "--reason", testReason)...)

			require.NoError(t, r.err)
			requestID, rest := cutRequestID(t, r.stderr)
			assert.Empty(t, rest)
			assert.Equal(t, []any{networkengine.CreateStreamlineRequest{StructureID: testTreeID(1), Settings: tc.want,
				Actor: streamlineActor(requestID, "streamline.create"), Reason: testReason}}, answer.asked)
		})
	}
}

func TestStreamlineCreate_RefusesAPlanWithNoSettings(t *testing.T) {
	for name, tc := range map[string]struct{ plan, structure, want string }{
		"no streams block": {changedPlan(t, streamlinePlan, planStreams, ""), planSecondID,
			`plan "Streamline Direct": plan structure ` + planSecondID + ` ("StreamlineTree") has no streams block; ` +
				"it has to state assignment_mode, per_enrollment_choice and freeze_on_demotion"},
		"a unilevel structure": {streamlinePlan, planFirstID, `plan "Streamline Direct": plan structure ` + planFirstID + ` has type "unilevel", not "streamline"`},
		"an ID that the plan does not have": {streamlinePlan, testTreeID(9),
			`plan "Streamline Direct" has no structure with the ID "` + testTreeID(9) + `"`},
		"a structure's name":    {streamlinePlan, "StreamlineTree", `--plan-structure-id "StreamlineTree" is not a UUID`},
		"a file that is absent": {"absent.yaml", planSecondID, "read the plan: open absent.yaml: no such file or directory"},
	} {
		t.Run(name, func(t *testing.T) {
			answer := &streamlineAnswer{}

			r := answer.run(t, nil, changeArgs("create", "--plan", tc.plan, "--plan-structure-id", tc.structure)...)

			require.EqualError(t, r.err, tc.want)
			assert.Equal(t, "Error: "+tc.want+"\n", r.stderr)
			assert.Empty(t, answer.asked)
		})
	}
}

func TestStreamlineCreate_PrintsThePlansWarnings(t *testing.T) {
	lag := changedPlan(t, streamlinePlan, "payout_lag_days: 7", "payout_lag_days: 45")

	r := (&streamlineAnswer{}).run(t, nil, changeArgs("create", "--plan", lag)...)

	require.NoError(t, r.err)
	rest, found := strings.CutPrefix(r.stderr, longLagWarning)
	require.True(t, found, r.stderr)
	cutRequestID(t, rest)
}

func TestStreamlineChanges_SendWhatTheFlagsAsk(t *testing.T) {
	id, user, sponsor := testTreeID(1), testUserID(2), testUserID(1)
	stream := uint32(7)
	at := time.Date(2026, 9, 1, 12, 30, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		args       []string
		permission string
		want       func(networkengine.Actor) any
	}{
		"join as the first person": {changeArgs("join"), "streamline.join", func(a networkengine.Actor) any {
			return networkengine.StreamlineJoinRequest{StructureID: id, UserID: user, Actor: a}
		}},
		"join with every flag": {
			changeArgs("join", "--sponsor-id", sponsor, "--stream-id", "7", "--enrolled-at", "2026-09-01T14:30:00+02:00", "--reason", testReason),
			"streamline.join", func(a networkengine.Actor) any {
				return networkengine.StreamlineJoinRequest{StructureID: id, UserID: user, SponsorID: sponsor, StreamID: &stream, EnrolledAt: at,
					Actor: a, Reason: testReason}
			}},
		"join a stream named 0": {changeArgs("join", "--stream-id", "0"), "streamline.join", func(a networkengine.Actor) any {
			return networkengine.StreamlineJoinRequest{StructureID: id, UserID: user, StreamID: new(uint32), Actor: a}
		}},
		"remove": {changeArgs("remove"), "streamline.remove", func(a networkengine.Actor) any {
			return networkengine.StreamlineRemoveRequest{StructureID: id, UserID: user, Actor: a, Reason: testReason}
		}},
		"set-allowance": {changeArgs("set-allowance", "--reason", testReason), "streamline.set_allowance", func(a networkengine.Actor) any {
			return networkengine.StreamlineAllowanceRequest{StructureID: id, UserID: user, Total: 3, Actor: a, Reason: testReason}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			answer := &streamlineAnswer{}

			r := answer.run(t, nil, tc.args...)

			require.NoError(t, r.err)
			requestID, rest := cutRequestID(t, r.stderr)
			assert.Empty(t, rest)
			assert.Equal(t, []any{tc.want(streamlineActor(requestID, tc.permission))}, answer.asked)
		})
	}
}

func TestStreamlineChanges_RefuseWhatOnlyOneCommandTakes(t *testing.T) {
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"a time with no reason":       {changeArgs("join", "--enrolled-at", "2026-09-01T12:30:00Z"), "--enrolled-at was given with no --reason"},
		"a time that is not one":      {changeArgs("join", "--enrolled-at", "today"), `--enrolled-at "today" is not an RFC 3339 time: `},
		"a stream that is negative":   {changeArgs("join", "--stream-id", "-1"), "--stream-id"},
		"a total that is negative":    {changeArgs("set-allowance", "--total", "-1"), "--total"},
		"a removal with no reason":    {changeArgs("remove")[:7], `required flag(s) "reason" not set`},
		"an allowance with no total":  {changeArgs("set-allowance")[:7], `required flag(s) "total" not set`},
		"a join with no person":       {changeArgs("join")[:5], `required flag(s) "user-id" not set`},
		"a removal with no person":    {append(changeArgs("remove")[:5], "--reason", testReason), `required flag(s) "user-id" not set`},
		"an allowance with no person": {append(changeArgs("set-allowance")[:5], "--total", "3"), `required flag(s) "user-id" not set`},
	} {
		t.Run(name, func(t *testing.T) {
			answer := &streamlineAnswer{}

			r := answer.run(t, nil, tc.args...)

			require.ErrorContains(t, r.err, tc.want)
			assert.NotContains(t, r.stderr, "request ID:")
			assert.Empty(t, answer.asked)
		})
	}
}

func TestStreamlineJoin_ARepeatPrintsTheSavedEnrollmentTime(t *testing.T) {
	id, event := testTreeID(1), uuid.NewString()
	saved := platform.NewMemoryEventStore()
	payload, err := json.Marshal(networkengine.StreamlineChangedPayload{Schema: 1, StructureID: id,
		ChangedAt: time.Date(2026, 9, 1, 12, 30, 0, 0, time.UTC),
		Steps:     []networkengine.StreamStep{{Kind: networkengine.StreamStepFreeze, StreamIDs: []uint32{1}}}})
	require.NoError(t, err)
	require.NoError(t, saved.Append(t.Context(), networkengine.StreamlineStreamName(id), 0,
		[]platform.NewEvent{{ID: event, Type: networkengine.EventTypeStreamlineChanged, Payload: payload}}))
	first := "this request was already saved, as event " + event + " at version 2 of stream s; nothing was appended\n"
	const warning = "warning: reading the saved enrollment time returned: "
	for name, tc := range map[string]struct {
		events         platform.EventStore
		behind         error
		stdout, stderr string
		exit           int
	}{
		"the event": {events: saved, stdout: first + "saved enrollment time: 2026-09-01T12:30:00Z\n"},
		"the event, with the store behind": {events: saved, behind: errors.New("no rows"), exit: 3,
			stdout: first + "saved enrollment time: 2026-09-01T12:30:00Z\n",
			stderr: "warning: event " + event + " at version 2 was already saved and checking that the store holds it returned an error: no rows. " +
				"The streamline's projected version was not read.\nError: event " + event + " at version 2 was already saved and the store was not observed current\n"},
		"a failed read": {events: savedJoin{err: errors.New("unread")}, stdout: first, stderr: warning + "unread\n"},
		"a read that a timeout ended": {events: savedJoin{err: statementCancel}, stdout: first,
			stderr: warning + statementCancel.Error() + " (the server canceled the statement: statement_timeout is 30s (set by: mlmforge default))\n"},
		"a payload that cannot be read": {events: savedJoin{payload: "[]"}, stdout: first,
			stderr: warning + "event " + event + ": json: cannot unmarshal array into Go value of type networkengine.StreamlineChangedPayload\n"},
		"a payload with no time": {events: savedJoin{payload: "{}"}, stdout: first,
			stderr: warning + "event " + event + " records no time\n"},
		"no such event": {events: platform.NewMemoryEventStore(), stdout: first,
			stderr: warning + "no event has the ID " + event + "\n"},
	} {
		t.Run(name, func(t *testing.T) {
			answer := &streamlineAnswer{timeouts: timeoutRecordWith(t),
				write: networkengine.WriteResult{Stream: "s", EventID: event, Version: 2, AlreadySaved: true, ProjectionErr: tc.behind}}

			r := answer.run(t, tc.events, changeArgs("join")...)

			_, stderr := cutRequestID(t, r.stderr)
			assert.Equal(t, tc.exit, exitCode(r.err))
			assert.Equal(t, tc.stdout, r.stdout)
			assert.Equal(t, tc.stderr, stderr)
		})
	}
}
