package main

import (
	"errors"
	"testing"

	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testEventID is an event that a test asks to reject.
const testEventID = "e7000000-0000-4000-8000-000000000001"

func TestStreamlineRejectEvent_SendsWhatTheFlagsAsk(t *testing.T) {
	answer := &streamlineAnswer{reject: networkengine.RejectResult{Outcome: networkengine.RejectOutcomeRejected}}

	r := answer.run(t, nil, changeArgs("reject-event")...)

	require.NoError(t, r.err)
	requestID, rest := cutRequestID(t, r.stderr)
	assert.Empty(t, rest)
	assert.Equal(t, []any{networkengine.StreamlineRejectRequest{StructureID: testTreeID(1), EventID: testEventID, Reason: testReason,
		Actor: streamlineActor(requestID, "streamline.reject_event")}}, answer.asked)
}

func TestStreamlineRejectEvent_ReportsEachOutcome(t *testing.T) {
	result := func(outcome networkengine.RejectOutcome) networkengine.RejectResult {
		return networkengine.RejectResult{Outcome: outcome, Stream: "streamline-s", EventID: "r", Version: 5, RejectedEventID: "e", RejectedVersion: 4}
	}
	behind := result(networkengine.RejectOutcomeRejected)
	behind.ProjectionErr = errors.New("no rows")
	level := behind
	level.Observed = &networkengine.ProjectionObservation{Version: 5, Found: true}
	retried := result(networkengine.RejectOutcomeRejected)
	retried.RetryErr = errors.New("no such person")
	for name, tc := range map[string]struct {
		res            networkengine.RejectResult
		err            error
		exit           int
		stdout, stderr string
	}{
		"rejected": {res: result(networkengine.RejectOutcomeRejected),
			stdout: "appended rejection r at version 5 to stream streamline-s for event e; projected\n"},
		"rejected after a failed retry": {res: retried,
			stdout: "appended rejection r at version 5 to stream streamline-s for event e; projected\n",
			stderr: "retrying event e at version 4 returned: no such person\n"},
		"projected by another run": {res: level,
			stdout: "appended rejection r at version 5 to stream streamline-s for event e; projection returned an error\n",
			stderr: "warning: rejection r at version 5 is in the stream and its projection returned an error: no rows. The streamline's projected version is 5.\n"},
		"projected now": {res: result(networkengine.RejectOutcomeResumed),
			stdout: "rejection r at version 5 for event e was pending; projected; nothing was appended\n"},
		"projected before": {res: result(networkengine.RejectOutcomeAlreadyApplied),
			stdout: "rejection r at version 5 for event e is already projected; nothing was appended\n"},
		"not projected": {res: behind, exit: 3,
			stdout: "appended rejection r at version 5 to stream streamline-s for event e; projection returned an error\n",
			stderr: "warning: rejection r at version 5 is in the stream and its projection returned an error: no rows. The streamline's projected version was not read.\n" +
				"Error: rejection r at version 5 is in the stream and the store was not observed current; run streamline reject-event again to project it\n"},
		"refused": {err: errors.New("the event applied"), exit: 1, stderr: "Error: the event applied\n"},
	} {
		t.Run(name, func(t *testing.T) {
			answer := &streamlineAnswer{reject: tc.res, err: tc.err}

			r := answer.run(t, nil, changeArgs("reject-event")...)

			_, stderr := cutRequestID(t, r.stderr)
			assert.Equal(t, tc.exit, exitCode(r.err))
			assert.Equal(t, tc.stdout, r.stdout)
			assert.Equal(t, tc.stderr, stderr)
		})
	}
}

func TestStreamlineRejectEvent_RefusesABadFlagBeforeTheDatabase(t *testing.T) {
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"a blank reason": {changeArgs("reject-event", "--reason", " "), `--reason " " is blank`},
		"no reason":      {changeArgs("reject-event")[:7], `required flag(s) "reason" not set`},
		"no event": {[]string{"reject-event", "--streamline-id", testTreeID(1), "--admin-id", testAdmin, "--reason", testReason},
			`required flag(s) "event-id" not set`},
		"a request ID": {changeArgs("reject-event", "--request-id", testEventID), "unknown flag: --request-id"},
	} {
		t.Run(name, func(t *testing.T) {
			answer := &streamlineAnswer{}

			r := answer.run(t, nil, tc.args...)

			require.EqualError(t, r.err, tc.want)
			assert.NotContains(t, r.stderr, "request ID:")
			assert.False(t, r.opened, "the command opened its dependencies")
			assert.Empty(t, answer.asked)
		})
	}
}
