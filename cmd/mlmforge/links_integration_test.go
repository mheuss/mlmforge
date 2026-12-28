package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mlmforge/mlmforge/internal/config"
	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const otherAdmin = "0000000a-0000-0000-0000-000000000002"

// newLinksEnv returns an empty test database with saved trees, a saved
// streamline and a saved board plan in it.
func newLinksEnv(t *testing.T) *pgxpool.Pool {
	t.Helper()
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	pool := pgContainer.NewPool(t)
	events := platform.NewPostgresEventStore(pool)
	for i, treeType := range []string{"unilevel", "unilevel", "binary", "matrix"} {
		appendUnprojected(t, events, testTreeID(i+1), 0, networkengine.EventTypeRootAdded, networkengine.RootAddedPayload{
			TreeID: testTreeID(i + 1), UserID: testUserID(1), SponsorID: testUserID(1), TreeType: treeType, EnrolledAt: rejectTime})
	}
	created, err := json.Marshal(networkengine.StreamlineCreatedPayload{Schema: 1, StructureID: testTreeID(5),
		AssignmentMode: config.AssignmentModeRoundRobin, EnrollmentStreamChoice: new(false), FreezeOnDemotion: config.FreezeOnDemotionNoEffect, CreatedAt: rejectTime})
	require.NoError(t, err)
	require.NoError(t, events.Append(t.Context(), networkengine.StreamlineStreamName(testTreeID(5)), 0,
		[]platform.NewEvent{{ID: uuid.NewString(), Type: networkengine.EventTypeStreamlineCreated, Payload: created}}))
	created, err = json.Marshal(networkengine.BoardPlanCreatedPayload{Schema: 1, StructureID: testTreeID(6), Width: 2, Height: 2, ReEntryEnabled: new(true),
		ReEntryPosition: networkengine.ReEntryBottom, MaxCascadeDepth: 10, MaxSeatsPerPerson: 1, SponsorTreeID: testTreeID(1), FirstBoardID: uuid.NewString(), CreatedAt: rejectTime})
	require.NoError(t, err)
	require.NoError(t, events.Append(t.Context(), networkengine.BoardStreamName(testTreeID(6)), 0,
		[]platform.NewEvent{{ID: uuid.NewString(), Type: networkengine.EventTypeBoardCreated, Payload: created}}))
	return pool
}

// history returns every link of a plan structure.
func history(t *testing.T, pool *pgxpool.Pool, id string) []networkengine.StructureLink {
	t.Helper()
	links, err := networkengine.NewPostgresStructureLinkStore(pool).LinkHistory(t.Context(), config.PlanStructureID(id))
	require.NoError(t, err)
	return links
}

func TestLinks_CreateReplaceListAndHistory(t *testing.T) {
	pool := newLinksEnv(t)
	run := func(args ...string) string {
		t.Helper()
		stdout, stderr, err := runRoot(args...)
		require.NoError(t, err, stderr)
		return stdout
	}

	assert.Equal(t, `plan: Hybrid Unilevel-Binary, version 2
structures: 2
without a usable link: 2

plan structure: `+planFirstID+`
name: UniTeam
type: unilevel
problem: has no link

plan structure: `+planSecondID+`
name: PowerLeg
type: binary
problem: has no link
`, run("links", "list", "--plan", hybridPlan))
	assert.Equal(t, "plan structure: "+planFirstID+"\nlinks: 0\n", run("links", "history", "--plan-structure-id", planFirstID))

	assert.Equal(t, "linked plan structure "+planFirstID+` ("UniTeam", unilevel) to saved structure `+testTreeID(1)+" (unilevel_tree)\n",
		run(linkArgs("create", map[string]string{"plan-structure-id": strings.ToUpper(planFirstID), "reason": "launch"})...))

	made := history(t, pool, planFirstID)
	require.Len(t, made, 1)
	assert.Equal(t, networkengine.Actor{Type: "admin", ID: testAdmin, Permission: networkengine.PermissionLinkCreate, RequestID: made[0].Actor.RequestID}, made[0].Actor)
	assert.Equal(t, "launch", made[0].Reason)

	assert.Contains(t, run(linkArgs("create", map[string]string{"admin-id": otherAdmin, "reason": "again"})...), "Nothing was saved.")
	assert.Equal(t, made, history(t, pool, planFirstID))

	assert.Equal(t, "replaced the link of plan structure "+planFirstID+` ("UniTeam", unilevel) to saved structure `+testTreeID(1)+
		"\nit now links to saved structure "+testTreeID(2)+" (unilevel_tree)\n",
		run(linkArgs("replace", map[string]string{"saved-id": testTreeID(2), "current-saved-id": testTreeID(1), "admin-id": otherAdmin, "reason": "moved"})...))

	links := history(t, pool, planFirstID)
	require.Len(t, links, 2)
	assert.Equal(t, networkengine.Actor{Type: "admin", ID: otherAdmin, Permission: networkengine.PermissionLinkReplace, RequestID: links[1].Actor.RequestID}, links[1].Actor)
	assert.Equal(t, "moved", links[1].Reason)
	shown := run("links", "history", "--plan-structure-id", planFirstID)
	assert.Equal(t, shown, run("links", "history", "--plan-structure-id", strings.ToUpper(planFirstID)))
	assert.Contains(t, shown, "replaced by: admin "+otherAdmin+" (unverified), reason \"moved\"\n")
	assert.Contains(t, shown, "linked: "+links[0].LinkedAt.Format(time.RFC3339)+", by admin "+testAdmin+" (unverified), reason \"launch\"\n")

	listed := run("links", "list", "--plan", hybridPlan)
	assert.Contains(t, listed, "without a usable link: 1\n")
	assert.Contains(t, listed, "type: unilevel\nsaved structure: "+testTreeID(2)+" (unilevel_tree)\n")
	assert.Contains(t, listed, "type: binary\nproblem: has no link\n")

	run(linkArgs("create", map[string]string{"plan-structure-id": planSecondID, "saved-id": testTreeID(3)})...)
	assert.Contains(t, run("links", "list", "--plan", streamlinePlan), "type: streamline\nproblem: has type streamline, which needs a saved streamline, "+
		"and is linked to saved structure "+testTreeID(3)+" (binary_tree)\n")
}

func TestLinks_Refusals(t *testing.T) {
	pool := newLinksEnv(t)
	_, stderr, err := runRoot(linkArgs("create", nil)...)
	require.NoError(t, err, stderr)
	before := history(t, pool, planFirstID)
	unlinked := map[string]string{"plan-structure-id": planSecondID}
	with := func(base map[string]string, more ...string) map[string]string {
		set := map[string]string{}
		for k, v := range base {
			set[k] = v
		}
		for i := 0; i < len(more); i += 2 {
			set[more[i]] = more[i+1]
		}
		return set
	}
	first, second := `plan structure "`+planFirstID+`": `, `plan structure "`+planSecondID+`": `
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"create over another link": {linkArgs("create", with(nil, "saved-id", testTreeID(2))),
			"plan structure " + planFirstID + " is already linked to saved structure " + testTreeID(1) + " (unilevel_tree)"},
		"create on a kind the structure cannot use": {linkArgs("create", with(unlinked)),
			"link " + second + "the plan structure has type binary, which needs a saved binary_tree, and saved structure " + testTreeID(1) + " is a unilevel_tree"},
		"create on a streamline": {linkArgs("create", with(unlinked, "saved-id", testTreeID(5))),
			"link " + second + "the plan structure has type binary, which needs a saved binary_tree, and saved structure " + testTreeID(5) + " is a streamline"},
		"create for a board plan on a tree": {linkArgs("create", with(unlinked, "plan", boardPlan)),
			"link " + second + "the plan structure has type board_plan, which needs a saved board, and saved structure " + testTreeID(1) + " is a unilevel_tree"},
		"replace when another structure is linked": {linkArgs("replace", with(nil, "saved-id", testTreeID(2), "current-saved-id", testTreeID(4))),
			"plan structure " + planFirstID + " is linked to saved structure " + testTreeID(1) +
				" (unilevel_tree), and the replacement expected " + testTreeID(4)},
		"replace on a kind the structure cannot use": {linkArgs("replace", with(nil, "saved-id", testTreeID(3), "current-saved-id", testTreeID(1))),
			"replace the link of " + first + "the plan structure has type unilevel, which needs a saved unilevel_tree, and saved structure " + testTreeID(3) + " is a binary_tree"},
		"replace with no link": {linkArgs("replace", with(unlinked, "saved-id", testTreeID(3))),
			"plan structure " + planSecondID + " has no link to replace"},
	} {
		t.Run(name, func(t *testing.T) {
			stdout, _, err := runRoot(tc.args...)

			require.EqualError(t, err, tc.want)
			assert.Equal(t, 1, exitCode(err))
			assert.Empty(t, stdout)
			assert.Equal(t, before, history(t, pool, planFirstID))
			assert.Empty(t, history(t, pool, planSecondID))
		})
	}
	for command, current := range map[string]string{"create": "", "replace": testTreeID(1)} {
		t.Run(command+" on a saved ID that does not exist", func(t *testing.T) {
			set := with(nil, "saved-id", testTreeID(9))
			if current != "" {
				set["current-saved-id"] = current
			}
			_, _, err := runRoot(linkArgs(command, set)...)

			var missing *networkengine.SavedStructureNotFoundError
			require.ErrorAs(t, err, &missing)
			assert.ErrorContains(t, err, testTreeID(9))
			assert.Equal(t, before, history(t, pool, planFirstID))
		})
	}
}

func TestLinksCreate_LinksAStreamline(t *testing.T) {
	newLinksEnv(t)

	stdout, stderr, err := runRoot(linkArgs("create", map[string]string{"plan": streamlinePlan, "plan-structure-id": planSecondID, "saved-id": testTreeID(5)})...)

	require.NoError(t, err, stderr)
	assert.Equal(t, "linked plan structure "+planSecondID+` ("StreamlineTree", streamline) to saved structure `+testTreeID(5)+" (streamline)\n", stdout)
}

func TestLinksCreate_LinksABoardPlan(t *testing.T) {
	pool := newLinksEnv(t)

	stdout, stderr, err := runRoot(linkArgs("create", map[string]string{"plan": boardPlan, "plan-structure-id": planSecondID, "saved-id": testTreeID(6)})...)

	require.NoError(t, err, stderr)
	assert.Equal(t, "linked plan structure "+planSecondID+` ("Sales Board", board_plan) to saved structure `+testTreeID(6)+" (board)\n", stdout)
	links := history(t, pool, planSecondID)
	require.Len(t, links, 1)
	assert.Equal(t, networkengine.SavedBoard, links[0].SavedKind)
}

func TestLinksCreateAndReplace_SucceedWhenTheirOutputCannotBeWritten(t *testing.T) {
	pool := newLinksEnv(t)
	for _, args := range [][]string{linkArgs("create", nil), linkArgs("replace", map[string]string{"saved-id": testTreeID(2), "current-saved-id": testTreeID(1)})} {
		root := newRootCmd()
		root.SetOut(closedOutput{})
		root.SetArgs(append(args, "--db-url", pgContainer.DSN))

		require.NoError(t, root.Execute())
	}
	assert.Len(t, history(t, pool, planFirstID), 2)
}

func TestLinks_APlansWarningsLeaveStdoutUnchanged(t *testing.T) {
	newLinksEnv(t)
	warned := longLagPlan(t)
	for _, tc := range []struct{ quiet, warned []string }{
		{[]string{"links", "list", "--plan", hybridPlan}, []string{"links", "list", "--plan", warned}},
		{linkArgs("create", nil), linkArgs("create", map[string]string{"plan-structure-id": planSecondID, "saved-id": testTreeID(3), "plan": warned})},
	} {
		quietOut, quietErr, err := runRoot(tc.quiet...)
		require.NoError(t, err)
		assert.Empty(t, quietErr)

		warnedOut, warnedErr, err := runRoot(tc.warned...)
		require.NoError(t, err)
		assert.Equal(t, longLagWarning, warnedErr)
		if tc.quiet[1] == "list" {
			assert.Equal(t, quietOut, warnedOut)
		} else {
			assert.Equal(t, "linked plan structure "+planSecondID+` ("PowerLeg", binary) to saved structure `+testTreeID(3)+" (binary_tree)\n", warnedOut)
		}
	}
}
