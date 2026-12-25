package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// messageCase drives one path of the core and returns the message it gives.
type messageCase struct {
	text func(t *testing.T, env *boxEnv) string
	want string
}

// requireBoxMessages runs each case on a box that holds one item, and checks
// that its message names the box and never a tree.
func requireBoxMessages(t *testing.T, cases map[string]messageCase) {
	t.Helper()
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			env := newBoxEnv()
			env.fill(t, "a")

			got := tc.text(t, env)

			assert.Contains(t, got, tc.want)
			assert.NotContains(t, strings.ToLower(got), "tree")
		})
	}
}

func TestWriterCore_NamesItsKindWhenALoadFails(t *testing.T) {
	boom := errors.New("boom")
	ctx := context.Background()
	load := "load box " + boxID + "; nothing was appended: "
	at := func(stage string) string { return load + "build box " + boxID + " at stage " + stage }
	// failed loads the box through a core whose engine set changed.
	failed := func(t *testing.T, env *boxEnv, set func(*boxEngine)) string {
		t.Helper()
		c, engine := env.core()
		set(engine)
		_, err := c.prepare(ctx, boxID, "")
		require.Error(t, err)
		return err.Error()
	}
	requireBoxMessages(t, map[string]messageCase{
		"rows that fail their check": {func(t *testing.T, env *boxEnv) string {
			env.store.rowsErr = boom
			return env.prepareErr(t)
		}, load + "boom"},
		"a failed read after a snapshot": {func(t *testing.T, env *boxEnv) string {
			env.snapshot(t, 1, boxShape, "[]")
			env.events = &failingReadEvents{MemoryEventStore: env.events.(*platform.MemoryEventStore), from: 2, limit: 1, err: boom}
			return env.prepareErr(t)
		}, at("replay")},
		"a failed restore": {func(t *testing.T, env *boxEnv) string {
			env.snapshot(t, 2, boxShape, `["a"]`)
			return failed(t, env, func(e *boxEngine) { e.fail = boom })
		}, at("restore")},
		"a failed drop": {func(t *testing.T, env *boxEnv) string {
			env.snapshot(t, 2, boxShape, `["z"]`)
			return failed(t, env, func(e *boxEngine) { e.dropErr = boom })
		}, at("drop")},
		"a drop that finds nothing": {func(t *testing.T, env *boxEnv) string {
			env.snapshot(t, 2, boxShape, `["z"]`)
			return failed(t, env, func(e *boxEngine) { e.dropsNothing = true })
		}, at("drop")},
		"a failed replay": {func(t *testing.T, env *boxEnv) string {
			env.save(t, "box.unknown", boxPayload{})
			env.store.version = 3
			return env.prepareErr(t)
		}, at("replay")},
		"a replay that does not match": {func(t *testing.T, env *boxEnv) string {
			env.store.items = []string{"z"}
			return env.prepareErr(t)
		}, at("membership")},
		"a failed snapshot read": {func(t *testing.T, env *boxEnv) string {
			env.snapshots = getFailingSnapshots{SnapshotStore: env.snapshots, err: boom}
			return env.prepareWarning(t)
		}, "reading the snapshot of box " + boxID + " returned: boom"},
		"a lock wait the caller ended": {func(t *testing.T, env *boxEnv) string {
			env.locker = deadlineErrLocker{boom}
			ended, cancel := context.WithCancel(ctx)
			cancel()
			c, _ := env.core()
			_, err := c.lock(ended, uuid.MustParse(boxID))
			require.Error(t, err)
			return err.Error()
		}, "the lock on box " + boxID + " was not acquired"},
		"an unusable structure that does not drop": {func(t *testing.T, env *boxEnv) string {
			c, engine := env.core()
			engine.dropErr = boom
			err := c.dropUnusable(ctx, boxID, &EngineError{Code: engineCodeTreeUnusable})
			return strings.ReplaceAll(err.Error(), engineCodeTreeUnusable, "")
		}, "dropping the structure of box " + boxID + " returned: boom"},
		"a rejection that does not decode": {func(t *testing.T, env *boxEnv) string {
			bad := platform.Event{ID: "r", Type: boxRejected, Version: 3, Payload: json.RawMessage(`{"version":"x"}`)}
			c, _ := env.core()
			return c.pendingRejection(boxID, &bad, 1, false, nil).Error()
		}, "stream box-" + boxID + " ends with rejection r at version 3, and box " + boxID + " has no projection row"},
	})
}

func TestWriterCore_NamesItsKindWhenASnapshotIsNotTaken(t *testing.T) {
	boom := errors.New("boom")
	ctx := context.Background()
	// taken returns the warnings of a snapshot at version, after set changed the engine.
	taken := func(env *boxEnv, version int64, prep prepared, set func(*boxEngine)) string {
		c, engine := env.core()
		set(engine)
		return strings.Join(c.maybeSnapshot(ctx, boxID, "", version, prep), "\n")
	}
	keep := func(*boxEngine) {}
	requireBoxMessages(t, map[string]messageCase{
		"a failed read of the last attempt": {func(t *testing.T, env *boxEnv) string {
			env.snapshots = lastAttemptFailingStore{SnapshotStore: env.snapshots, err: boom}
			return taken(env, 2, prepared{}, keep)
		}, "attempt of box " + boxID + " at version 2 returned: boom"},
		"a recent stored attempt": {func(t *testing.T, env *boxEnv) string {
			require.NoError(t, env.snapshots.RecordAttempt(ctx, SnapshotAttempt{TreeID: boxID, Version: 2, Stored: true}))
			return taken(env, 3, prepared{loaded: 2}, keep)
		}, "skipped the snapshot of box " + boxID + " at version 3; the last attempt, at version 2, stored a snapshot"},
		"a recent failed attempt": {func(t *testing.T, env *boxEnv) string {
			require.NoError(t, env.snapshots.RecordAttempt(ctx, SnapshotAttempt{TreeID: boxID, Version: 2, Observed: "x"}))
			return taken(env, 3, prepared{}, keep)
		}, "skipped the snapshot of box " + boxID + " at version 3; the last attempt, at version 2, stored nothing: x"},
		"an attempt not recorded": {func(t *testing.T, env *boxEnv) string {
			env.snapshots = recordFailingStore{SnapshotStore: env.snapshots, err: boom}
			return taken(env, 2, prepared{}, keep)
		}, "recording the snapshot attempt of box " + boxID + " at version 2 returned: boom"},
		"a failed read of the projected version": {func(t *testing.T, env *boxEnv) string {
			env.store.readErr = boom
			return taken(env, 2, prepared{}, keep)
		}, "projected version of box " + boxID + " before a snapshot returned: boom"},
		"another projected version": {func(t *testing.T, env *boxEnv) string {
			return taken(env, 9, prepared{}, keep)
		}, "box " + boxID + " has projected version 2"},
		"a snapshot of another type": {func(t *testing.T, env *boxEnv) string {
			return taken(env, 2, prepared{}, func(e *boxEngine) { e.takenType = treeTypeBinary })
		}, "take_snapshot for box " + boxID + " at version 2 returned box type binary"},
		"a failed put": {func(t *testing.T, env *boxEnv) string {
			env.snapshots = failingPutStore{SnapshotStore: env.snapshots, err: boom}
			return taken(env, 2, prepared{}, keep)
		}, "storing the snapshot of box " + boxID + " at version 2 returned: boom"},
		"a put that stores nothing": {func(t *testing.T, env *boxEnv) string {
			env.snapshots = noopPutStore{env.snapshots}
			return taken(env, 2, prepared{}, keep)
		}, "storing the snapshot of box " + boxID + " at version 2 stored nothing"},
	})
}

func TestWriterCore_NamesItsKindWhenARedeliveryFails(t *testing.T) {
	boom := errors.New("boom")
	failed := func(t *testing.T, env *boxEnv, eventType string) string {
		t.Helper()
		env.save(t, eventType, boxPayload{Item: "b"})
		_, _, err := loadBox(t, env)
		require.Error(t, err)
		return err.Error()
	}
	requireBoxMessages(t, map[string]messageCase{
		"a type the kind does not know": {func(t *testing.T, env *boxEnv) string {
			return failed(t, env, "box.unknown")
		}, "stream box-" + boxID + " ends with event "},
		"a failed read of the projected version": {func(t *testing.T, env *boxEnv) string {
			env.store.readErr, env.store.goodReads = boom, 1
			return failed(t, env, boxChanged)
		}, "read the projected version of box " + boxID + " after redelivering version 3: boom"},
		"a failed count of the rows": {func(t *testing.T, env *boxEnv) string {
			env.store.countErr = boom
			return failed(t, env, boxChanged)
		}, "read the active rows of box " + boxID + " after redelivering version 3: boom"},
	})
}

func TestWriterCore_NamesItsKindWhenARejectionIsRefused(t *testing.T) {
	refused := func(t *testing.T, env *boxEnv, target platform.Event) string {
		t.Helper()
		_, err := rejectBoxEvent(t, env, target)
		require.Error(t, err)
		return err.Error()
	}
	// behind rejects an event a second time, with the store at version.
	behind := func(t *testing.T, env *boxEnv, version int64) string {
		t.Helper()
		bad := env.save(t, boxChanged, boxPayload{Item: "b"})
		env.save(t, boxRejected, boxRejectionOf(bad))
		env.store.version = version
		return refused(t, env, bad)
	}
	requireBoxMessages(t, map[string]messageCase{
		"a failed read of the projected version": {func(t *testing.T, env *boxEnv) string {
			env.store.readErr = errors.New("boom")
			return refused(t, env, platform.Event{ID: boxID})
		}, "read the projected version of box " + boxID + "; nothing was appended: boom"},
		"an empty stream": {func(t *testing.T, _ *boxEnv) string {
			return refused(t, newBoxEnv(), platform.Event{ID: boxID})
		}, "in box " + boxID + ": a read of the last event of stream box-" + boxID + " returned none"},
		"a store with no projection": {func(t *testing.T, env *boxEnv) string {
			return behind(t, env, 0)
		}, "box " + boxID + " has no projection row and stream box-" + boxID},
		"a store too far behind": {func(t *testing.T, env *boxEnv) string {
			return behind(t, env, 1)
		}, "box " + boxID + " has projected version 1, and stream box-" + boxID},
	})
}
