package main

import (
	"bytes"
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// treeWriteArgs maps a subcommand to its arguments, without --admin-id or --reason.
var treeWriteArgs = map[string][]string{
	"add-root":        {"add-root", "--tree-id", "t", "--user-id", "u", "--sponsor-id", "s", "--tree-type", "unilevel"},
	"place":           {"place", "--tree-id", "t", "--user-id", "u", "--sponsor-id", "s"},
	"place-from-tank": {"place-from-tank", "--tree-id", "t", "--user-id", "u"},
	"drop-from-tank":  {"drop-from-tank", "--tree-id", "t", "--user-id", "u"},
	"remove":          {"remove", "--tree-id", "t", "--user-id", "u"},
	"move":            {"move", "--tree-id", "t", "--user-id", "u", "--parent-id", "p"},
	"reject-event":    {"reject-event", "--tree-id", "t", "--event-id", "e"},
}

// sentBy returns the actor and reason of the one request w recorded.
func sentBy(w *recordingWriter, command string) (networkengine.Actor, string) {
	switch command {
	case "add-root":
		return w.addRoot.Actor, w.addRoot.Reason
	case "place":
		return w.place.Actor, w.place.Reason
	case "place-from-tank":
		return w.placeFromTank.Actor, w.placeFromTank.Reason
	case "drop-from-tank":
		return w.dropFromTank.Actor, w.dropFromTank.Reason
	case "remove":
		return w.remove.Actor, w.remove.Reason
	case "move":
		return w.move.Actor, w.move.Reason
	default:
		return w.reject.Actor, w.reject.Reason
	}
}

func TestTreeWriteCmds_SendTheAdminAsAnUnverifiedActorWithTheirPermission(t *testing.T) {
	permissions := map[string]string{
		"add-root":        "tree.add_root",
		"place":           "tree.place",
		"place-from-tank": "tree.place_from_tank",
		"drop-from-tank":  "tree.drop_from_tank",
		"remove":          "tree.remove",
		"move":            "tree.move",
		"reject-event":    "tree.reject_event",
	}
	var commands []string
	for command, permission := range permissions {
		commands = append(commands, command)
		t.Run(command, func(t *testing.T) {
			args := append(append([]string{}, treeWriteArgs[command]...), "--admin-id", testAdmin, "--reason", "asked to leave")
			requests := map[string]bool{}
			for range 2 {
				w := &recordingWriter{rejectResult: networkengine.RejectResult{Outcome: networkengine.RejectOutcomeAlreadyApplied}}

				_, err := runWriteCmdAsTyped(t, context.Background(), w, args...)

				require.NoError(t, err)
				actor, reason := sentBy(w, command)
				_, err = uuid.Parse(actor.RequestID)
				require.NoError(t, err, "request ID")
				requests[actor.RequestID] = true
				assert.Equal(t, networkengine.Actor{Type: "admin", ID: testAdmin, Verified: false, Permission: permission,
					RequestID: actor.RequestID}, actor)
				assert.Equal(t, "asked to leave", reason)
			}
			assert.Len(t, requests, 2, "request IDs of two runs")
		})
	}
	requireNamesEveryTreeLeaf(t, commands, map[string]string{
		"load":        "load appends no event",
		"show-person": "show-person appends no event",
	})
}

func TestTreeWriteCmds_TheHelpSaysTheAdminIsUnverified(t *testing.T) {
	for _, c := range newTreeCmd().Commands() {
		if c.Name() == "load" || c.Name() == "show-person" {
			assert.Nil(t, c.Flags().Lookup("admin-id"), "%s --admin-id", c.Name())
			continue
		}
		assert.Contains(t, c.Long, "--admin-id names the admin", "%s help", c.Name())
		assert.Contains(t, c.Long, "records that ID as unverified.", "%s help", c.Name())
		flag := c.Flags().Lookup("admin-id")
		require.NotNil(t, flag, "%s --admin-id", c.Name())
		assert.Equal(t, "Admin who asks for the change (UUID). Recorded as unverified", flag.Usage)
	}
}

func TestTreeWriteCmds_TheHelpSaysTheEventRecordsTheReason(t *testing.T) {
	required := map[string]bool{"add-root": false, "place": false, "place-from-tank": false,
		"drop-from-tank": true, "remove": true, "move": true}
	for command, isRequired := range required {
		c, _, err := newTreeCmd().Find([]string{command})
		require.NoError(t, err)
		if isRequired {
			assert.Contains(t, c.Long, "--reason is required and the event records it.", "%s help", command)
			continue
		}
		flag := c.Flags().Lookup("reason")
		require.NotNil(t, flag, "%s --reason", command)
		assert.Contains(t, flag.Usage, "The event records it", "%s --reason", command)
	}
}

func TestTreeWriteCmds_TheHelpSaysWhatHappensToWhitespaceInAReason(t *testing.T) {
	for command := range treeWriteArgs {
		c, _, err := newTreeCmd().Find([]string{command})
		require.NoError(t, err)
		flag := c.Flags().Lookup("reason")
		require.NotNil(t, flag, "%s --reason", command)
		assert.Contains(t, flag.Usage, "Whitespace around the reason is removed. A blank value is refused", "%s --reason", command)
	}
}

func TestTreeWriteCmds_NoFlagSetsTheTimeOfARemovalMoveOrDrop(t *testing.T) {
	for _, c := range newTreeCmd().Commands() {
		for _, name := range []string{"removed-at", "moved-at", "dropped-at"} {
			assert.Nil(t, c.Flags().Lookup(name), "%s --%s", c.Name(), name)
		}
	}
	for _, command := range []string{"remove", "move", "drop-from-tank"} {
		c, _, err := newTreeCmd().Find([]string{command})
		require.NoError(t, err)
		assert.Contains(t, c.Long, "The event records the current time, and no flag sets another.", "%s help", command)
	}
}

func TestTreeWriteCmds_LeaveAnAbsentEnrollmentTimeToTheWriter(t *testing.T) {
	for _, command := range []string{"add-root", "place"} {
		t.Run(command, func(t *testing.T) {
			w := &recordingWriter{}

			_, err := runWriteCmd(t, w, treeWriteArgs[command]...)

			require.NoError(t, err)
			assert.Equal(t, []time.Time{{}, {}}, []time.Time{w.addRoot.EnrolledAt, w.place.EnrolledAt})
			c, _, err := newTreeCmd().Find([]string{command})
			require.NoError(t, err)
			assert.Contains(t, c.Long, "A typed --enrolled-at needs a --reason.")
		})
	}
}

func TestTreeWriteCmds_RefuseAnEnrollmentTimeTheyCannotRecord(t *testing.T) {
	for _, command := range []string{"add-root", "place"} {
		for value, want := range map[string]string{
			"":                     "--enrolled-at was given an empty value",
			"yesterday":            `--enrolled-at "yesterday" is not an RFC 3339 time`,
			"0001-01-01T00:00:00Z": `--enrolled-at "0001-01-01T00:00:00Z" is the zero time`,
		} {
			t.Run(command+" "+value, func(t *testing.T) {
				w := &recordingWriter{}

				_, err := runWriteCmd(t, w, append(append([]string{}, treeWriteArgs[command]...), "--enrolled-at", value)...)

				require.ErrorContains(t, err, want)
				assert.Equal(t, &recordingWriter{}, w, "requests the writer recorded")
			})
		}
	}
}

func TestTreeWriteCmds_ARefusedRequestExitsOneAndAppendsNothing(t *testing.T) {
	tree, user := testTreeID(1312), testUserID(1)
	ids := []string{"--tree-id", tree, "--user-id", user}
	commands := map[string][]string{
		"add-root":        append([]string{"add-root", "--sponsor-id", user, "--tree-type", "unilevel"}, ids...),
		"place":           append([]string{"place", "--parent-id", user, "--sponsor-id", user}, ids...),
		"place-from-tank": append([]string{"place-from-tank"}, ids...),
		"drop-from-tank":  append([]string{"drop-from-tank"}, ids...),
		"remove":          append([]string{"remove"}, ids...),
		"move":            append([]string{"move", "--parent-id", user}, ids...),
		"reject-event":    {"reject-event", "--tree-id", tree, "--event-id", testUserID(2)},
	}
	type refusal struct {
		args []string
		want string
	}
	cases := map[string]refusal{}
	for command, args := range commands {
		cases[command+" with no admin"] = refusal{append(slices.Clone(args), "--reason", "r"), `required flag(s) "admin-id" not set`}
		cases[command+" with an empty admin"] = refusal{append(slices.Clone(args), "--reason", "r", "--admin-id", ""), `actor_id "" is not a UUID`}
		cases[command+" with an admin in stray characters"] = refusal{append(slices.Clone(args), "--reason", "r", "--admin-id", "1"+testAdmin+"2"), `actor_id "1` + testAdmin + `2" is not a UUID`}
		cases[command+" with an empty reason"] = refusal{append(slices.Clone(args), "--admin-id", testAdmin, "--reason", ""), `--reason "" is blank`}
		cases[command+" with a blank reason"] = refusal{append(slices.Clone(args), "--admin-id", testAdmin, "--reason", " \t"), `--reason " \t" is blank`}
		cases[command+" with an admin that is no UUID"] = refusal{append(slices.Clone(args), "--reason", "r", "--admin-id", "mike"), `actor_id "mike" is not a UUID`}
	}
	for _, command := range []string{"drop-from-tank", "remove", "move", "reject-event"} {
		args := append(slices.Clone(commands[command]), "--admin-id", testAdmin)
		cases[command+" with no reason"] = refusal{args, `required flag(s) "reason" not set`}
	}
	for _, command := range []string{"add-root", "place"} {
		args := append(slices.Clone(commands[command]), "--admin-id", testAdmin, "--enrolled-at", "2026-09-23T12:00:00Z")
		cases[command+" with an enrollment time and no reason"] = refusal{args, "the request names enrollment time 2026-09-23T12:00:00Z, and the reason is empty after trimming whitespace"}
	}
	cases["remove with a user in stray characters"] = refusal{
		[]string{"remove", "--tree-id", tree, "--user-id", "1" + user + "2", "--admin-id", testAdmin, "--reason", "r"},
		`user_id "1` + user + `2" is not a UUID`}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			events := platform.NewMemoryEventStore()
			appendUnprojected(t, events, tree, 0, networkengine.EventTypeRootAdded, networkengine.RootAddedPayload{
				TreeID: tree, UserID: user, SponsorID: user, TreeType: "unilevel", EnrolledAt: time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC),
			})
			before := readTreeStream(t, events, tree)
			w := networkengine.NewTreeWriter(events, networkengine.NewMemoryTreeStore(), networkengine.NewMemorySnapshotStore(),
				createOnlyEngine{}, networkengine.NewMemoryTreeLocker())
			var warn bytes.Buffer

			code := runArgs(rootOver(t, w, &warn), append(append([]string{"tree"}, tc.args...), "--db-url", "postgres://x", "--worker", workerStub(t)))

			assert.Equal(t, 1, code)
			assert.Contains(t, warn.String(), tc.want)
			assert.Equal(t, before, readTreeStream(t, events, tree))
		})
	}
}
