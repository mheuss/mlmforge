package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// dropRequest asks to drop user from writerTree's holding tank.
func dropRequest(user string) TankDropRequest {
	return TankDropRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: user}
}

// mustDrop drops user from writerTree's holding tank through a writer.
func mustDrop(t *testing.T, env *writerEnv, user string) WriteResult {
	t.Helper()
	w, _ := env.writer()
	res, err := w.DropFromTank(context.Background(), dropRequest(user))
	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	return res
}

// dropLoadRequest asks to load writerTree as a width-3 breadth_first matrix.
func dropLoadRequest() LoadRequest {
	width, spillover := 3, "breadth_first"
	return LoadRequest{TreeID: writerTree, TreeType: treeTypeMatrix, MatrixWidth: &width, MatrixSpillover: &spillover}
}

// dropFailingStore fails the next ProjectTankDrop with err.
type dropFailingStore struct {
	*MemoryTreeStore
	err error
}

func (s *dropFailingStore) ProjectTankDrop(ctx context.Context, treeID, userID, eventID string, eventVersion int64) error {
	if err := s.err; err != nil {
		s.err = nil
		return err
	}
	return s.MemoryTreeStore.ProjectTankDrop(ctx, treeID, userID, eventID, eventVersion)
}

// dropUnprojected drops user from writerTree's holding tank through a writer
// whose store fails the drop's projection.
func dropUnprojected(t *testing.T, env *writerEnv, user string) WriteResult {
	t.Helper()
	store := &dropFailingStore{MemoryTreeStore: env.store, err: errors.New("connection reset")}
	res, err := NewTreeWriter(env.events, store, env.snapshots, newFakeWriterEngine(), env.locker).
		DropFromTank(context.Background(), dropRequest(user))
	require.NoError(t, err)
	require.ErrorContains(t, res.ProjectionErr, "connection reset")
	return res
}

// leaveOutOfBand closes user's active tank row in writerTree without an event.
func leaveOutOfBand(t *testing.T, env *writerEnv, user string) {
	t.Helper()
	for i := range env.store.tank {
		if row := &env.store.tank[i]; row.treeID == uuidKey(writerTree) && row.userID == uuidKey(user) && row.leftAt == nil {
			at, by := writeTime, testNodeUUID(77)
			row.leftAt, row.leftByEventID = &at, &by
			return
		}
	}
	require.FailNowf(t, "no active tank row", "user %s in tree %s", user, writerTree)
}

// requireLeftBy fails t unless user's one tank row in writerTree was left by eventID.
func requireLeftBy(t *testing.T, env *writerEnv, user, eventID string) {
	t.Helper()
	rows := tankRowsOf(t, env.store, writerTree, user)
	require.Len(t, rows, 1, "tank rows of %s", user)
	require.NotNil(t, rows[0].leftByEventID, "left_by_event_id of %s", user)
	assert.Equal(t, eventID, *rows[0].leftByEventID, "left_by_event_id of %s", user)
}

// deepNodes copies rows and each value their pointer fields hold.
func deepNodes(rows []TreeNodeRow) []TreeNodeRow {
	out := make([]TreeNodeRow, len(rows))
	for i, r := range rows {
		r.ParentID, r.SponsorID, r.Position = copyPointer(r.ParentID), copyPointer(r.SponsorID), copyPointer(r.Position)
		r.RemovedAt, r.RemovedByEventID = copyPointer(r.RemovedAt), copyPointer(r.RemovedByEventID)
		r.RemovedVersion, r.RejectedByEventID = copyPointer(r.RemovedVersion), copyPointer(r.RejectedByEventID)
		out[i] = r
	}
	return out
}

func TestTreeWriterDropFromTank_DropsAnActiveEntry(t *testing.T) {
	ctx := context.Background()
	env := newWriterEnv()
	tankSAndX(t, env)
	nodes := deepNodes(env.store.nodes)
	recruit := tankRowsOf(t, env.store, writerTree, fromTankX)
	w, engine := env.writer(withClock(at(writeTime)))

	res, err := w.DropFromTank(ctx, dropRequest(fromTankS))

	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	events := streamEvents(t, env.events, TreeStreamName(writerTree))
	last := events[len(events)-1]
	require.Equal(t, EventTypeTankEntryDropped, last.Type)
	assert.Equal(t, res.EventID, last.ID)
	var p TankEntryDroppedPayload
	require.NoError(t, json.Unmarshal(last.Payload, &p))
	assert.Equal(t, TankEntryDroppedPayload{TreeID: writerTree, UserID: fromTankS, DroppedAt: writeTime}, p)
	requireInTank(t, env, fromTankS, false)
	requireLeftBy(t, env, fromTankS, res.EventID)
	assert.Equal(t, recruit, tankRowsOf(t, env.store, writerTree, fromTankX), "tank row of X")
	assert.Equal(t, nodes, env.store.nodes, "tree_nodes rows")
	projected, found, err := env.store.ProjectedVersion(ctx, writerTree)
	require.NoError(t, err)
	assert.Equal(t, []any{res.Version, true}, []any{projected, found})
	for _, call := range engine.calls {
		assert.False(t, strings.HasPrefix(call, "check_change"), "engine call %q", call)
	}
}

func TestTreeWriterDropFromTank_RefusesAUserWithNoActiveEntry(t *testing.T) {
	cases := map[string]func(t *testing.T, env *writerEnv) string{
		"a user never tanked": func(*testing.T, *writerEnv) string { return fromTankGhost },
		"a placed user": func(t *testing.T, env *writerEnv) string {
			mustPlace(t, env, writerChild, intPtr(0))
			return writerChild
		},
		"a user already dropped": func(t *testing.T, env *writerEnv) string {
			mustDrop(t, env, fromTankS)
			return fromTankS
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			env := newWriterEnv()
			tankSAndX(t, env)
			user := setup(t, env)
			before := readWritten(t, env.events, env.store)
			w, _ := env.writer()

			_, err := w.DropFromTank(context.Background(), dropRequest(user))

			requireRefusal(t, err, policyCodeUserNotInHoldingTank, "user "+user+" has no active holding-tank entry")
			assert.ErrorContains(t, err, "nothing was appended")
			assert.Equal(t, before, readWritten(t, env.events, env.store))
		})
	}
}

func TestTreeWriterDropFromTank_AFailedTankReadIsNotARefusal(t *testing.T) {
	env := newWriterEnv()
	tankSAndX(t, env)
	before := readWritten(t, env.events, env.store)
	w := NewTreeWriter(env.events, tankReadFailingStore{env.store}, env.snapshots, newFakeWriterEngine(), env.locker)

	_, err := w.DropFromTank(context.Background(), dropRequest(fromTankS))

	require.ErrorIs(t, err, errTankReadFailed)
	var refusal *PolicyRefusal
	assert.False(t, errors.As(err, &refusal), "a policy refusal in %v", err)
	assert.ErrorContains(t, err, "read the holding-tank entry")
	assert.ErrorContains(t, err, "nothing was appended")
	assert.Equal(t, before, readWritten(t, env.events, env.store))
}

func TestTreeWriterDropFromTank_RefusesATreeThatIsNotAMatrix(t *testing.T) {
	for _, treeType := range []string{treeTypeUnilevel, treeTypeBinary} {
		t.Run(treeType, func(t *testing.T) {
			env := newWriterEnv()
			mustAddRoot(t, env, treeType)
			stream := TreeStreamName(writerTree)
			w := NewTreeWriter(env.events, env.store, env.snapshots, newFakeWriterEngine(), refusingLocker{t})

			_, err := w.DropFromTank(context.Background(), dropRequest(writerChild))

			require.EqualError(t, err, fmt.Sprintf("drop %s from the holding tank of tree %s: stream %s records tree type %s at version 1, and a drop from the holding tank takes a matrix tree",
				writerChild, writerTree, stream, treeType))
		})
	}
}

func TestTreeWriterDropFromTank_RefusesABadRequestBeforeTheLock(t *testing.T) {
	cases := map[string]struct {
		root bool
		req  TankDropRequest
		want string
	}{
		"a tree with no stream": {req: dropRequest(fromTankS),
			want: "drop " + fromTankS + " from the holding tank of tree " + writerTree + ": stream " + TreeStreamName(writerTree) + " has no events"},
		"a user_id that is not a UUID": {root: true, req: TankDropRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: "u"},
			want: `user_id "u" is not a UUID`},
		"a nil user_id": {root: true, req: dropRequest(uuid.Nil.String()),
			want: "tank_entry_dropped in tree " + writerTree + " has the nil UUID as user_id"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			env := newWriterEnv()
			if tc.root {
				mustAddRoot(t, env, treeTypeMatrix)
			}
			w := NewTreeWriter(env.events, env.store, env.snapshots, newFakeWriterEngine(), refusingLocker{t})

			_, err := w.DropFromTank(context.Background(), tc.req)

			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestTreeWriterDropFromTank_ADropWithNoTimeAppendsNothing(t *testing.T) {
	env := newWriterEnv()
	tankSAndX(t, env)
	before := streamEvents(t, env.events, TreeStreamName(writerTree))
	w, _ := env.writer(withClock(at(time.Time{})))

	_, err := w.DropFromTank(context.Background(), dropRequest(fromTankS))

	require.ErrorContains(t, err, "has a zero dropped_at; nothing was appended")
	assert.Equal(t, before, streamEvents(t, env.events, TreeStreamName(writerTree)))
}

func TestTreeWriterDropFromTank_TheNextWriteDoesNotRedeliverTheDrop(t *testing.T) {
	ctx := context.Background()
	env := newWriterEnv()
	tankSAndX(t, env)
	drop := mustDrop(t, env, fromTankS)

	placed := mustPlace(t, env, writerChild, intPtr(0))

	assert.Nil(t, placed.CaughtUp)
	assert.Equal(t, drop.Version+1, placed.Version)
	projected, _, err := env.store.ProjectedVersion(ctx, writerTree)
	require.NoError(t, err)
	assert.Equal(t, placed.Version, projected)
	requireLeftBy(t, env, fromTankS, drop.EventID)
}

func TestTreeWriterDropFromTank_CatchUpProjectsADropTheStoreMissed(t *testing.T) {
	env := newWriterEnv()
	tankSAndX(t, env)
	drop := dropUnprojected(t, env, fromTankS)
	requireInTank(t, env, fromTankS, true)
	w, _ := env.writer()

	loaded, err := w.Load(context.Background(), dropLoadRequest())

	require.NoError(t, err)
	assert.Equal(t, &CaughtUpEvent{EventID: drop.EventID, Version: drop.Version, Type: EventTypeTankEntryDropped}, loaded.CaughtUp)
	requireInTank(t, env, fromTankS, false)
	requireLeftBy(t, env, fromTankS, drop.EventID)
}

func TestTreeWriterDropFromTank_ASnapshotAtTheDropRestoresCleanly(t *testing.T) {
	ctx := context.Background()
	env := newWriterEnv()
	tankSAndX(t, env)
	drop := mustDrop(t, env, fromTankS)
	writing, writingEngine := env.writer()
	_, err := writing.Load(ctx, dropLoadRequest())
	require.NoError(t, err)
	_, _, stored := writing.takeSnapshot(ctx, writerTree, matrixShapeOf(3), drop.Version)
	require.True(t, stored, "a snapshot at the drop's version %d", drop.Version)
	w, engine := env.writer()

	loaded, err := w.Load(ctx, dropLoadRequest())

	require.NoError(t, err)
	assert.Nil(t, loaded.CaughtUp)
	assert.Empty(t, loaded.Warnings)
	assert.Contains(t, engine.calls, "restore_snapshot")
	assert.NotContains(t, engine.calls, "create_matrix_tree 3 breadth_first")
	requireSameTree(t, writingEngine, engine, writerTree, writerRoot, treeTypeMatrix)
	requireInTank(t, env, fromTankS, false)
}

func TestTreeWriterDropFromTank_ASnapshotAtARejectedDropIsDiscarded(t *testing.T) {
	ctx := context.Background()
	env := newWriterEnv()
	tankSAndX(t, env)
	res := mustDrop(t, env, fromTankS)
	writing, _ := env.writer()
	_, err := writing.Load(ctx, dropLoadRequest())
	require.NoError(t, err)
	_, _, stored := writing.takeSnapshot(ctx, writerTree, matrixShapeOf(3), res.Version)
	require.True(t, stored, "a snapshot at the drop's version %d", res.Version)
	drop := streamEvents(t, env.events, TreeStreamName(writerTree))[res.Version-1]
	rejection := appendDirect(t, env.events, EventTypeEventRejected, EventRejectedPayload{TreeID: writerTree,
		RejectedEventID: drop.ID, RejectedVersion: drop.Version, RejectedType: drop.Type, Reason: "appended by the test"})
	require.NoError(t, env.store.ProjectRejection(ctx, writerTree, drop.ID, rejection.ID, rejection.Version))
	w, _ := env.writer()

	loaded, err := w.Load(ctx, dropLoadRequest())

	require.NoError(t, err)
	assert.Equal(t, []string{fmt.Sprintf("the snapshot of tree %s is at version %d, and rejection %s at version %d names that version; deleted the snapshot",
		writerTree, drop.Version, rejection.ID, rejection.Version)}, loaded.Warnings)
	_, found, err := env.snapshots.Get(ctx, writerTree)
	require.NoError(t, err)
	assert.False(t, found, "a stored snapshot of tree %s", writerTree)
	requireInTank(t, env, fromTankS, true)
}

func TestTreeWriterDropFromTank_RejectClearsADropWhoseEntryIsGone(t *testing.T) {
	ctx := context.Background()
	env := newWriterEnv()
	tankSAndX(t, env)
	stuck := dropUnprojected(t, env, fromTankS)
	leaveOutOfBand(t, env, fromTankS)
	w, _ := env.writer()

	rejected, err := w.Reject(ctx, rejectRequest(stuck.EventID))

	require.NoError(t, err)
	require.Equal(t, RejectOutcomeRejected, rejected.Outcome)
	var failed *CatchUpFailedError
	require.ErrorAs(t, rejected.RetryErr, &failed)
	require.ErrorIs(t, failed.Err, ErrNoActiveTankEntry)
	require.NoError(t, rejected.ProjectionErr)
	mustPlace(t, env, writerChild, intPtr(0))

	second := mustDrop(t, env, fromTankX)
	stored := streamEvents(t, env.events, TreeStreamName(writerTree))[second.Version-1]
	before := readTank(t, env.store, writerTree)
	consumer := NewTreeEventConsumer(env.store, newEngineClientWithTransport(newRecordingTransport()))

	require.NoError(t, consumer.HandleEvent(ctx, matrixShapeOf(3), stored))

	assert.Equal(t, before, readTank(t, env.store, writerTree), "tank rows after the drop was delivered again")
}

func TestTreeWriterDropFromTank_ADropFollowedByAPlacementCannotBeRejected(t *testing.T) {
	ctx := context.Background()
	env := newWriterEnv()
	tankSAndX(t, env)
	drop := mustDrop(t, env, fromTankS)
	placed := mustPlace(t, env, fromTankS, intPtr(1))
	stream := TreeStreamName(writerTree)
	w, _ := env.writer()

	_, err := w.Reject(ctx, rejectRequest(drop.EventID))

	require.EqualError(t, err, fmt.Sprintf("stream %s ends with event %s at version %d, not event %s; nothing was appended",
		stream, placed.EventID, placed.Version, drop.EventID))
	require.Len(t, streamEvents(t, env.events, stream), int(placed.Version))
	rejection := appendDirect(t, env.events, EventTypeEventRejected, EventRejectedPayload{TreeID: writerTree,
		RejectedEventID: placed.EventID, RejectedVersion: placed.Version, RejectedType: EventTypeNodePlaced,
		Reason: "appended by the test"})
	require.NoError(t, env.store.ProjectRejection(ctx, writerTree, placed.EventID, rejection.ID, rejection.Version))
	requireInTank(t, env, fromTankS, false)
	requireLeftBy(t, env, fromTankS, drop.EventID)
}
