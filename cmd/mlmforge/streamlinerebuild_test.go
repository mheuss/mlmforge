package main

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStreamlineRebuildTables_ReportsEachOutcome(t *testing.T) {
	id := testTreeID(1)
	replaced := networkengine.RebuildResult{Version: 7, Replaced: true}
	tables := []networkengine.TableDifferences{
		{Table: "streamlines", Different: 1, Listed: []networkengine.RowDifference{{Stored: "old", Rebuilt: "new"}}},
		{Table: "streamline_streams"},
		{Table: "streamline_seats", Missing: 21, Extra: 1, Listed: []networkengine.RowDifference{{Stored: "gone"}, {Rebuilt: "added"}}},
	}
	differences := "the stored rows of streamline " + id + " differ from the rows its events give\n" +
		"streamlines: 0 missing, 0 extra, 1 different\n  stored: old\n  events: new\n" +
		"streamline_streams: 0 missing, 0 extra, 0 different\n" +
		"streamline_seats: 21 missing, 1 extra, 0 different\n  extra: gone\n  missing: added\n  and 20 more\n"
	late := replaced
	late.ReleaseErr = errors.New("lock lost")
	for name, tc := range map[string]struct {
		answer         streamlineAnswer
		stdout, stderr string
		exit           int
	}{
		"rows replaced": {answer: streamlineAnswer{rebuilt: replaced, tables: tables},
			stdout: differences + "replaced the stored rows of streamline " + id + " with the rows its events through version 7 give\n"},
		"nothing differed": {answer: streamlineAnswer{rebuilt: networkengine.RebuildResult{Version: 7}},
			stdout: "nothing differed and no row was changed; the stored rows of streamline " + id + " match its events through version 7\n"},
		"a lock that was not released": {answer: streamlineAnswer{rebuilt: late, tables: tables},
			stdout: differences + "replaced the stored rows of streamline " + id + " with the rows its events through version 7 give\n",
			stderr: "warning: releasing the streamline lock reported: lock lost\n"},
		"a failure before the report": {answer: streamlineAnswer{err: errors.New("no row was changed")}, exit: 1,
			stderr: "Error: no row was changed\n"},
		"a failure and a lock that was not released": {answer: streamlineAnswer{rebuilt: networkengine.RebuildResult{ReleaseErr: errors.New("lock lost")}, err: errors.New("no row was changed")}, exit: 1,
			stderr: "warning: releasing the streamline lock reported: lock lost\nError: no row was changed\n"},
		"a failure after the report": {answer: streamlineAnswer{tables: tables, err: &networkengine.RebuildOutcomeUnknownError{Err: errors.New("no reply")}}, exit: 1,
			stdout: differences,
			stderr: "Error: committing the rebuilt rows returned: no reply; whether the rows were replaced is unknown, and it is safe to run the rebuild again\n"},
	} {
		t.Run(name, func(t *testing.T) {
			r := tc.answer.run(t, nil, "rebuild-tables", "--streamline-id", strings.ToUpper(id))

			assert.Equal(t, tc.stdout, r.stdout)
			assert.Equal(t, tc.stderr, r.stderr)
			assert.Equal(t, tc.exit, exitCode(r.err))
			assert.Equal(t, []any{id}, tc.answer.asked)
		})
	}
}

func TestStreamlineRebuildTables_ReturnsAFailedReport(t *testing.T) {
	broken := errors.New("broken pipe")
	answer := &streamlineAnswer{tables: []networkengine.TableDifferences{}, rebuilt: networkengine.RebuildResult{Replaced: true}}
	open := func(context.Context, string, string) (*streamlineDeps, error) {
		return &streamlineDeps{release: func() error { return nil }}, nil
	}
	cmd := newStreamlineCmdWith(open, func(*streamlineDeps) streamlineWriter { return answer })
	cmd.SetOut(brokenOut{broken})
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"rebuild-tables", "--streamline-id", testTreeID(1), "--db-url", "postgres://x", "--worker", workerStub(t)})

	require.ErrorIs(t, cmd.Execute(), broken)
}
