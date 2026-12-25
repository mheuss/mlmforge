package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// placeUnderRoot places n new users under writerRoot.
func placeUnderRoot(t *testing.T, env *writerEnv, first, n int) {
	t.Helper()
	require.Positive(t, n)
	seedUnderRoot(t, env, first, n-1)
	mustPlace(t, env, testUserUUID(first+n-1), nil)
}

// seedUnderRoot appends and projects n placements under writerRoot, without a writer.
func seedUnderRoot(t *testing.T, env *writerEnv, first, n int) {
	t.Helper()
	ctx := context.Background()
	stream, root := TreeStreamName(writerTree), writerRoot
	last, err := env.events.ReadLastEvent(ctx, stream)
	require.NoError(t, err)
	require.NotNil(t, last, "the last event of stream %s", stream)
	meta, err := newTreeEventMetadata(testActor, testReason)
	require.NoError(t, err)
	for i := range n {
		user, version := testUserUUID(first+i), last.Version+int64(i)+1
		event, err := newTreeEvent(EventTypeNodePlaced, NodePlacedPayload{TreeID: writerTree, UserID: user,
			ParentID: root, SponsorID: root, TreeType: treeTypeUnilevel, EnrolledAt: writeTime}, meta)
		require.NoError(t, err)
		require.NoError(t, env.events.Append(ctx, stream, version-1, []platform.NewEvent{event}))
		require.NoError(t, env.store.ProjectInsert(ctx, TreeNodeRow{ID: event.ID, TreeID: writerTree, UserID: user,
			ParentID: &root, SponsorID: &root, Depth: 1, EnrolledAt: writeTime}, version))
	}
}

func TestSeedUnderRoot_LeavesWhatTheWriterLeaves(t *testing.T) {
	type held struct {
		events                         []platform.Event
		rows                           []TreeNodeRow
		version                        int64
		projected, snapshot, attempted bool
	}
	ctx := context.Background()
	read := func(env *writerEnv) held {
		h := held{events: streamEvents(t, env.events, TreeStreamName(writerTree))}
		var err error
		h.rows, err = env.store.GetByTree(ctx, writerTree)
		require.NoError(t, err)
		require.Len(t, h.rows, len(h.events))
		for i := range h.events {
			require.Equal(t, h.events[i].ID, h.rows[i].ID, "the event of row %d", i)
			h.events[i].ID, h.events[i].Timestamp = "", time.Time{}
			h.rows[i].ID, h.rows[i].CreatedAt, h.rows[i].UpdatedAt = "", time.Time{}, time.Time{}
		}
		h.version, h.projected, err = env.store.ProjectedVersion(ctx, writerTree)
		require.NoError(t, err)
		_, h.snapshot, err = env.snapshots.Get(ctx, writerTree)
		require.NoError(t, err)
		_, h.attempted, err = env.snapshots.LastAttempt(ctx, writerTree)
		require.NoError(t, err)
		return h
	}
	written, seeded := newWriterEnv(), newWriterEnv()
	mustAddRoot(t, written, treeTypeUnilevel)
	mustAddRoot(t, seeded, treeTypeUnilevel)
	for user := 10; user < 13; user++ {
		mustPlace(t, written, testUserUUID(user), nil)
	}

	seedUnderRoot(t, seeded, 10, 1)
	seedUnderRoot(t, seeded, 11, 2)

	want := read(written)
	require.Len(t, want.events, 4)
	require.False(t, want.snapshot)
	require.False(t, want.attempted)
	assert.Equal(t, want, read(seeded))
}

func TestTreeWriterSnapshot_TakesTheFirstSnapshotAtVersion1000(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	// Each placement is a real write, so a snapshot taken at any version below the interval fails this test.
	for i := range snapshotInterval - 2 {
		mustPlace(t, env, testUserUUID(10+i), nil)
	}
	_, found, err := env.snapshots.Get(context.Background(), writerTree)
	require.NoError(t, err)
	require.False(t, found, "a snapshot was stored below version %d", snapshotInterval)

	res := mustPlace(t, env, testUserUUID(9000), nil)

	require.Equal(t, int64(snapshotInterval), res.Version)
	assert.Empty(t, res.Warnings)
	snap, found, err := env.snapshots.Get(context.Background(), writerTree)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, int64(snapshotInterval), snap.Version)
	assert.Equal(t, testSnapshotFormat, snap.Format)
	assert.Equal(t, treeTypeUnilevel, snap.TreeType)
	var held fakeSnapshot
	require.NoError(t, json.Unmarshal(snap.Data, &held))
	assert.Len(t, held.Nodes, snapshotInterval)
	assert.Contains(t, held.Nodes, testUserUUID(9000))
}

func TestTreeWriterSnapshot_StoresNothingWhenTheProjectionFails(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	placeUnderRoot(t, env, 10, snapshotInterval-2)
	w, engine := env.writer()
	user := testUserUUID(9000)
	engine.failAdd[user] = fakeHandlerPanic()

	res, err := w.Place(context.Background(), placeRequest(user, nil))

	require.NoError(t, err)
	require.Error(t, res.ProjectionErr)
	assert.ErrorContains(t, res.ProjectionErr, "engine apply_change for "+user)
	assert.True(t, isEngineCode(res.ProjectionErr, "INTERNAL_ERROR"), "got %v", res.ProjectionErr)
	assert.Empty(t, res.Warnings)
	assert.NotContains(t, engine.calls, "take_snapshot")
	_, found, err := env.snapshots.Get(context.Background(), writerTree)
	require.NoError(t, err)
	assert.False(t, found)
}

// failingPutStore fails every Put.
type failingPutStore struct {
	SnapshotStore
	err error
}

func (s failingPutStore) Put(context.Context, Snapshot) (bool, error) { return false, s.err }

func TestTreeWriterSnapshot_AFailedPutIsAWarning(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	placeUnderRoot(t, env, 10, snapshotInterval-2)
	w := NewTreeWriter(env.events, env.store, failingPutStore{SnapshotStore: env.snapshots, err: errors.New("disk full")},
		newFakeWriterEngine(), env.locker)

	res, err := w.Place(context.Background(), placeRequest(testUserUUID(9000), nil))

	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	assert.Equal(t, []string{"storing the snapshot of tree " + writerTree + " at version 1000 returned: disk full"}, res.Warnings)
}

// versionStore answers ProjectedVersion with a fixed result.
type versionStore struct {
	TreeStore
	version int64
	err     error
}

func (s versionStore) ProjectedVersion(context.Context, string) (int64, bool, error) {
	return s.version, true, s.err
}

func TestTreeWriterSnapshot_StoresNothingWhenTheProjectedVersionDiffers(t *testing.T) {
	cases := map[string]struct {
		store versionStore
		want  string
	}{
		"a failed read": {versionStore{err: errors.New("connection reset")},
			"reading the projected version of tree " + writerTree + " before a snapshot returned: connection reset; no snapshot was stored"},
		"another version": {versionStore{version: 999},
			"tree " + writerTree + " has projected version 999 (projection row found: true) after the write at version 1000; no snapshot was stored"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			env := newWriterEnv()
			engine := newFakeWriterEngine()
			tc.store.TreeStore = env.store
			w := NewTreeWriter(env.events, tc.store, env.snapshots, engine, env.locker)

			warning, attempted, stored := w.takeSnapshot(context.Background(), writerTree, treeShape{treeType: treeTypeUnilevel}, 1000)

			assert.Equal(t, tc.want, warning)
			assert.False(t, attempted)
			assert.False(t, stored)
			assert.NotContains(t, engine.calls, "take_snapshot")
		})
	}
}

// noopPutStore reports every Put as storing nothing.
type noopPutStore struct{ SnapshotStore }

func (noopPutStore) Put(context.Context, Snapshot) (bool, error) { return false, nil }

func TestTreeWriterSnapshot_APutThatStoresNothingIsAWarning(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	placeUnderRoot(t, env, 10, snapshotInterval-2)
	w := NewTreeWriter(env.events, env.store, noopPutStore{SnapshotStore: env.snapshots}, newFakeWriterEngine(), env.locker)

	res, err := w.Place(context.Background(), placeRequest(testUserUUID(9000), nil))

	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	assert.Equal(t, []string{"storing the snapshot of tree " + writerTree +
		" at version 1000 stored nothing; the store reported no row written"}, res.Warnings)
}

func TestTreeWriterSnapshot_ReportsWhetherTheEngineWasAskedAndTheStoreKeptIt(t *testing.T) {
	unchanged := func(env *writerEnv) SnapshotStore { return env.snapshots }
	cases := map[string]struct {
		snapshots         func(env *writerEnv) SnapshotStore
		takeErr           error
		retypeBeforeTake  string
		attempted, stored bool
		warns             bool
		warning           string
	}{
		"stored": {snapshots: unchanged, attempted: true, stored: true},
		"put failed": {snapshots: func(env *writerEnv) SnapshotStore {
			return failingPutStore{SnapshotStore: env.snapshots, err: errors.New("disk full")}
		}, attempted: true, warns: true},
		"stored nothing": {snapshots: func(env *writerEnv) SnapshotStore { return noopPutStore{SnapshotStore: env.snapshots} },
			attempted: true, warns: true},
		"take failed": {snapshots: unchanged, takeErr: errors.New("worker gone"), attempted: true, warns: true},
		"type mismatch": {snapshots: unchanged, retypeBeforeTake: treeTypeBinary, attempted: true, warns: true,
			warning: "take_snapshot for tree " + writerTree + " at version 1 returned tree type binary, " +
				"and version 1 records unilevel; no snapshot was stored"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			env := newWriterEnv()
			mustAddRoot(t, env, treeTypeUnilevel)
			engine := newFakeWriterEngine()
			w := NewTreeWriter(env.events, env.store, tc.snapshots(env), engine, env.locker)
			_, err := w.Load(context.Background(), loadRequest())
			require.NoError(t, err)
			engine.takeErr = tc.takeErr
			engine.retypeBeforeTake = tc.retypeBeforeTake

			warning, attempted, stored := w.takeSnapshot(context.Background(), writerTree, treeShape{treeType: treeTypeUnilevel}, 1)

			assert.Equal(t, tc.attempted, attempted, "attempted")
			assert.Equal(t, tc.stored, stored, "stored")
			assert.Equal(t, tc.warns, warning != "", "warning %q", warning)
			if tc.warning != "" {
				assert.Equal(t, tc.warning, warning)
			}
		})
	}
}

func TestTreeWriterSnapshot_AFailedTakeIsAWarning(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	placeUnderRoot(t, env, 10, snapshotInterval-2)
	w, engine := env.writer()
	engine.takeErr = errors.New("worker gone")

	res, err := w.Place(context.Background(), placeRequest(testUserUUID(9000), nil))

	require.NoError(t, err)
	assert.Equal(t, []string{"taking a snapshot of tree " + writerTree + " at version 1000 returned: worker gone"}, res.Warnings)
}

func TestTreeWriterSnapshot_StoresNothingWhenTheSnapshotTypeDiffers(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	placeUnderRoot(t, env, 10, snapshotInterval-2)
	w, engine := env.writer()
	engine.retypeBeforeTake = treeTypeBinary

	res, err := w.Place(context.Background(), placeRequest(testUserUUID(9000), nil))

	require.NoError(t, err)
	assert.Equal(t, []string{"take_snapshot for tree " + writerTree + " at version 1000 returned tree type binary, " +
		"and version 1 records unilevel; no snapshot was stored"}, res.Warnings)
	_, found, err := env.snapshots.Get(context.Background(), writerTree)
	require.NoError(t, err)
	assert.False(t, found)
}

func TestNewTreeWriter_RefusesANilSnapshotStore(t *testing.T) {
	env := newWriterEnv()

	assert.PanicsWithValue(t, "NewTreeWriter was given a nil SnapshotStore", func() {
		NewTreeWriter(env.events, env.store, nil, newFakeWriterEngine(), env.locker)
	})
}
