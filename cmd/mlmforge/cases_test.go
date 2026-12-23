package main

import (
	"strings"
	"testing"
	"time"

	"github.com/mlmforge/mlmforge/internal/operations"
	"github.com/mlmforge/mlmforge/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPrintCase(t *testing.T) {
	at := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	hour := func(n int) time.Time { return at.Add(time.Duration(n) * time.Hour) }
	c := operations.Case{ID: "case-1", Kind: operations.CaseRefusedPlacement, TreeID: "tree-1", UserID: "person-1", EnrolledAt: at,
		OpenedAt: hour(1), OpenedByEventID: "event-1", ClosedAt: hour(3), Outcome: operations.CaseWithdrawn}
	entries := []operations.CaseEntry{
		{Kind: operations.EntryRefused, EventID: "event-1", HappenedAt: hour(1)},
		{Kind: operations.EntryRefused, EventID: "event-2", HappenedAt: hour(2), SponsorID: "sponsor-2", Code: "SPONSOR_NOT_IN_TREE",
			Actor: &operations.CaseActor{Type: "admin", ID: "a-1", Verified: true}, Reason: "one\ntwo\x1b[31m"},
		{Kind: operations.EntryWithdrawn, HappenedAt: hour(3), Code: "X\nstate: open",
			Actor: &operations.CaseActor{Type: "admin\nstate: open", ID: "\x1b]0;title"}, Reason: "r"},
	}
	var out strings.Builder

	require.NoError(t, printCase(&out, c, entries))

	assert.Equal(t, `case: case-1
kind: refused_placement
tree: tree-1
person: person-1
sponsor: not recorded
enrolled: 2026-09-01T12:00:00Z
refusal code: none
waiting since: 2026-09-01T13:00:00Z
opened by event: event-1
state: closed as withdrawn
closed: 2026-09-01T15:00:00Z
history:
  2026-09-01T13:00:00Z refused, by not recorded, event event-1
  2026-09-01T14:00:00Z refused with SPONSOR_NOT_IN_TREE, sponsor sponsor-2, by admin a-1 (verified), reason "one\ntwo\x1b[31m", event event-2
  2026-09-01T15:00:00Z withdrawn with "X\nstate: open", by "admin\nstate: open" "\x1b]0;title" (unverified), reason "r"
`, out.String())

	c.Code = "X\nstate: open"
	out.Reset()
	require.NoError(t, printCase(&out, c, nil))
	assert.Contains(t, out.String(), `refusal code: "X\nstate: open"`+"\n")
}

func TestCasesCommands_ARefusedConnStringPrintsNoPassword(t *testing.T) {
	ran := 0
	for _, args := range [][]string{{"list"}, {"show", "--case-id", "x"}, {"withdraw", "--case-id", "x", "--admin-id", "x", "--reason", "r"}} {
		for _, tc := range testutil.ConnStringCases() {
			if tc.PgxStage == "" || tc.ResolveStage != "" {
				continue
			}
			ran++
			t.Run(args[0]+"/"+tc.Name, func(t *testing.T) {
				testutil.IsolatePgxEnv(t)
				want := "open database pool: " + testutil.RefusalText(t, "pgx", tc.PgxStage)

				stdout, stderr, err := executeRootCaptured(append(append([]string{"cases"}, args...), "--db-url", tc.ConnString)...)

				requireRefusalPrinted(t, tc, want, stdout, stderr, err)
			})
		}
	}
	assert.Equal(t, 21, ran, "connection strings tried")
}
