package main

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/mlmforge/mlmforge/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPrintPersonPlace_PrintsEachState(t *testing.T) {
	parent, sponsor, slot := "p", "s", 1
	at := time.Date(2026, 9, 23, 13, 0, 0, 0, time.UTC)
	current := networkengine.TreeVersions{Stored: 4, Last: 4}
	for name, tc := range map[string]struct {
		place networkengine.PersonPlace
		want  string
	}{
		"placed in a slot": {
			networkengine.PersonPlace{TreeID: "t", UserID: "u", Versions: current, Placed: &networkengine.TreePlace{
				ParentID: &parent, Slot: &slot, SponsorID: &sponsor, EnrolledAt: at,
				Below: []networkengine.PersonBelow{{UserID: "a", Slot: new(int)}, {UserID: "b", Slot: &slot}},
			}},
			"person: u\ntree: t\ntree version: 4\nstate: in the tree\nparent: p\nslot: 1\nsponsor: s\n" +
				"enrolled: 2026-09-23T13:00:00Z\ndirectly below: 2\n  a slot 0\n  b slot 1\n",
		},
		"a root in a tree with no slots": {
			networkengine.PersonPlace{TreeID: "t", UserID: "u", Versions: current, Placed: &networkengine.TreePlace{
				EnrolledAt: at, Below: []networkengine.PersonBelow{{UserID: "a"}},
			}},
			"person: u\ntree: t\ntree version: 4\nstate: in the tree\nparent: none\nsponsor: none\n" +
				"enrolled: 2026-09-23T13:00:00Z\ndirectly below: 1\n  a\n",
		},
		"waiting, in a tree that is behind": {
			networkengine.PersonPlace{TreeID: "t", UserID: "u", Versions: networkengine.TreeVersions{Stored: 4, Last: 5},
				Waiting: &networkengine.TankWait{SponsorID: &sponsor, EnteredAt: at}},
			"person: u\ntree: t\ntree version: 4\n" +
				"note: the stored tree is behind: it is at version 4, and its saved events end at version 5\n" +
				"state: waiting in the holding tank\nsponsor: s\nentered: 2026-09-23T13:00:00Z\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer

			require.NoError(t, printPersonPlace(&out, tc.place))

			assert.Equal(t, tc.want, out.String())
		})
	}
}

// brokenOut fails every write.
type brokenOut struct{ err error }

func (w brokenOut) Write([]byte) (int, error) { return 0, w.err }

func TestPrintPersonPlace_ReturnsAFailedWrite(t *testing.T) {
	broken := errors.New("broken pipe")

	assert.ErrorIs(t, printPersonPlace(brokenOut{broken}, networkengine.PersonPlace{}), broken)
}

func TestTreeShowPerson_ReachesTheDatabaseWithNoWorkerSet(t *testing.T) {
	t.Setenv(workerPathEnv, "")
	testutil.IsolatePgxEnv(t)

	_, _, err := executeRootCaptured("tree", "show-person", "--db-url", "postgres://user@localhost:1/db",
		"--tree-id", testTreeID(1), "--user-id", testUserID(1))

	require.ErrorContains(t, err, "reach database")
}

func TestOpenTreeReadDeps_RecordsTimeoutsAndClosesThePool(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	t.Setenv("PGOPTIONS", "")
	t.Setenv(statementTimeoutEnv, "7s")
	deps, err := openTreeReadDeps(t.Context(), pgContainer.DSN, "")
	require.NoError(t, err)
	got, _ := deps.timeouts.describe("statement_timeout")
	assert.Equal(t, "statement_timeout is 7s (set by: "+statementTimeoutEnv+")", got)

	require.NoError(t, deps.release())

	_, err = deps.store.ReadPerson(t.Context(), testTreeID(1), testUserID(1))
	assert.ErrorContains(t, err, "closed pool")
}

func TestTreeShowPersonCmd_HelpStatesItsExitCodes(t *testing.T) {
	cmd := newTreeShowPersonCmd(nil, nil)

	assert.Contains(t, cmd.Long, "It writes nothing and starts no engine worker, so it needs no --worker.")
	assert.Contains(t, cmd.Long, "Exits 0 when it showed the person, including when the stored tree is behind.")
	assert.Contains(t, cmd.Long, "Exits 1 on any failure, including a tree that does not exist and a person who is not in the tree.")
}
