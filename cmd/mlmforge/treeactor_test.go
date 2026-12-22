package main

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// treeWriteArgs is a complete command line for each subcommand that appends, with no admin and no reason.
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
	requireNamesEveryTreeLeaf(t, commands, map[string]string{"load": "load appends no event"})
}

func TestTreeWriteCmds_TheHelpSaysTheAdminIsUnverified(t *testing.T) {
	for _, c := range newTreeCmd().Commands() {
		if c.Name() == "load" {
			assert.Nil(t, c.Flags().Lookup("admin-id"), "load --admin-id")
			continue
		}
		assert.Contains(t, c.Long, "--admin-id names the admin", "%s help", c.Name())
		assert.Contains(t, c.Long, "records that ID as unverified.", "%s help", c.Name())
		flag := c.Flags().Lookup("admin-id")
		require.NotNil(t, flag, "%s --admin-id", c.Name())
		assert.Equal(t, "Admin who asks for the change (UUID). Recorded as given, and not verified", flag.Usage)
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
