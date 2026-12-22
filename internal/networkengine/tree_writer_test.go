package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func unilevelRootRequest() AddRootRequest {
	return AddRootRequest{
		Actor: testActor, Reason: testReason,
		TreeID: writerTree, UserID: writerRoot, SponsorID: writerRoot,
		TreeType: treeTypeUnilevel, EnrolledAt: writeTime,
	}
}

func TestTreeWriterAddRoot_AppendsAndProjectsTheRoot(t *testing.T) {
	env := newWriterEnv()
	w, engine := env.writer()

	res, err := w.AddRoot(context.Background(), unilevelRootRequest())

	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	require.NoError(t, res.ReleaseErr)
	assert.Equal(t, TreeStreamName(writerTree), res.Stream)
	assert.Equal(t, int64(1), res.Version)

	stored := streamEvents(t, env.events, res.Stream)
	require.Len(t, stored, 1)
	assert.Equal(t, res.EventID, stored[0].ID)
	assert.Equal(t, EventTypeRootAdded, stored[0].Type)
	assert.JSONEq(t, `{"tree_id":"`+writerTree+`","user_id":"`+writerRoot+`","sponsor_id":"`+writerRoot+`",
		"enrolled_at":"2026-09-23T12:00:00Z","tree_type":"unilevel"}`, string(stored[0].Payload))

	row, err := env.store.GetNode(context.Background(), writerTree, writerRoot)
	require.NoError(t, err)
	require.NotNil(t, row, "the root must be projected into the store")
	assert.Equal(t, [][]ChangeStep{NewChangeSet().Root(writerRoot, writeTime.Unix()).Steps()}, engine.checkedSteps)
}

func TestTreeWriterAddRoot_RecordsMatrixParameters(t *testing.T) {
	env := newWriterEnv()

	mustAddRoot(t, env, treeTypeMatrix)

	stored := streamEvents(t, env.events, TreeStreamName(writerTree))
	require.Len(t, stored, 1)
	var p RootAddedPayload
	require.NoError(t, json.Unmarshal(stored[0].Payload, &p))
	assert.Equal(t, treeTypeMatrix, p.TreeType)
	require.NotNil(t, p.MatrixWidth)
	assert.Equal(t, 3, *p.MatrixWidth)
	require.NotNil(t, p.MatrixSpillover)
	assert.Equal(t, "breadth_first", *p.MatrixSpillover)
}

func TestTreeWriterAddRoot_WritesEveryIDInCanonicalForm(t *testing.T) {
	env := newWriterEnv()
	w, _ := env.writer()
	req := unilevelRootRequest()
	req.TreeID, req.UserID, req.SponsorID = strings.ToUpper(writerTree), strings.ToUpper(writerRoot), strings.ToUpper(writerRoot)

	res, err := w.AddRoot(context.Background(), req)

	require.NoError(t, err)
	assert.Equal(t, TreeStreamName(writerTree), res.Stream)
	stored := streamEvents(t, env.events, TreeStreamName(writerTree))
	require.Len(t, stored, 1)
	var p RootAddedPayload
	require.NoError(t, json.Unmarshal(stored[0].Payload, &p))
	assert.Equal(t, writerTree, p.TreeID)
	assert.Equal(t, writerRoot, p.UserID)
	assert.Equal(t, writerRoot, p.SponsorID)
	row, err := env.store.GetNode(context.Background(), writerTree, writerRoot)
	require.NoError(t, err)
	assert.NotNil(t, row)
}

func TestTreeWriterAddRoot_RefusesBeforeTheLock(t *testing.T) {
	width := 3
	cases := []struct {
		name    string
		setup   bool
		edit    func(*AddRootRequest)
		wantErr string
	}{
		{"a tree ID that is not a UUID", false,
			func(r *AddRootRequest) { r.TreeID = "not-a-uuid" },
			`tree_id "not-a-uuid" is not a UUID: `},
		{"matrix parameters on a unilevel tree", false,
			func(r *AddRootRequest) { r.MatrixWidth = &width },
			`add root to tree ` + writerTree + `: matrix width and spillover apply only to matrix trees, and the request names "unilevel"`},
		{"a type that differs from version 1", true,
			func(r *AddRootRequest) { r.TreeType = treeTypeBinary },
			"add root to tree " + writerTree + ": stream " + TreeStreamName(writerTree) +
				" records tree type unilevel at version 1, and the request names binary"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newWriterEnv()
			if tc.setup {
				mustAddRoot(t, env, treeTypeUnilevel)
			}
			before := len(streamEvents(t, env.events, TreeStreamName(writerTree)))
			w := NewTreeWriter(env.events, env.store, env.snapshots, newFakeWriterEngine(), refusingLocker{t})
			req := unilevelRootRequest()
			tc.edit(&req)

			_, err := w.AddRoot(context.Background(), req)

			require.ErrorContains(t, err, tc.wantErr)
			assert.Len(t, streamEvents(t, env.events, TreeStreamName(writerTree)), before)
		})
	}
}

func TestTreeWriterAddRoot_TakesAnExistingTreesShapeFromVersion1(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeMatrix)
	w, engine := env.writer()
	req := unilevelRootRequest()
	req.UserID, req.SponsorID, req.TreeType = writerOther, writerOther, treeTypeMatrix

	_, err := w.AddRoot(context.Background(), req)

	requireStepRefusal(t, err, engineCodeRootAlreadyExists)
	assert.Equal(t, [][]ChangeStep{NewChangeSet().Root(writerOther, writeTime.Unix()).Steps()}, engine.checkedSteps)
	assert.Equal(t, []string{"create_matrix_tree 3 breadth_first", "check_change place_root"}, engine.calls)
}

func TestTreeWriterAddRoot_RefusesMatrixParametersThatDifferFromVersion1(t *testing.T) {
	width3, width5 := 3, 5
	breadth, depth := "breadth_first", "depth_first"
	prefix := "add root to tree " + writerTree + ": stream " + TreeStreamName(writerTree) + " records "
	cases := []struct {
		name      string
		recorded  string
		width     *int
		spillover *string
		wantErr   string
	}{
		{"a different width", treeTypeMatrix, &width5, nil,
			prefix + "matrix width 3 at version 1, and the request names 5"},
		{"a different spillover", treeTypeMatrix, nil, &depth,
			prefix + `matrix spillover "breadth_first" at version 1, and the request names "depth_first"`},
		{"a width on a unilevel tree", treeTypeUnilevel, &width3, nil,
			prefix + "no matrix width at version 1, and the request names 3"},
		{"a spillover on a unilevel tree", treeTypeUnilevel, nil, &breadth,
			prefix + `no matrix spillover at version 1, and the request names "breadth_first"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newWriterEnv()
			mustAddRoot(t, env, tc.recorded)
			w := NewTreeWriter(env.events, env.store, env.snapshots, newFakeWriterEngine(), refusingLocker{t})
			req := unilevelRootRequest()
			req.UserID, req.SponsorID, req.TreeType = writerOther, writerOther, tc.recorded
			req.MatrixWidth, req.MatrixSpillover = tc.width, tc.spillover

			_, err := w.AddRoot(context.Background(), req)

			require.EqualError(t, err, tc.wantErr)
			assert.Len(t, streamEvents(t, env.events, TreeStreamName(writerTree)), 1)
		})
	}
}

func TestTreeWriterAddRoot_AcceptsMatrixParametersThatMatchVersion1(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeMatrix)
	w, _ := env.writer()
	width, spillover := 3, "breadth_first"
	req := unilevelRootRequest()
	req.UserID, req.SponsorID, req.TreeType = writerOther, writerOther, treeTypeMatrix
	req.MatrixWidth, req.MatrixSpillover = &width, &spillover

	_, err := w.AddRoot(context.Background(), req)

	requireStepRefusal(t, err, engineCodeRootAlreadyExists)
}

func TestTreeWriterAddRoot_LocksThenCreatesThenChecks(t *testing.T) {
	cases := []struct {
		name     string
		treeType string
		create   string
	}{
		{"unilevel", treeTypeUnilevel, "create_tree unilevel"},
		{"binary", treeTypeBinary, "create_tree binary"},
		{"matrix", treeTypeMatrix, "create_matrix_tree 3 breadth_first"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newWriterEnv()
			engine := newFakeWriterEngine()
			w := NewTreeWriter(env.events, env.store, env.snapshots, engine, recordingLocker{inner: env.locker, engine: engine})
			req := unilevelRootRequest()
			req.TreeType = tc.treeType
			if tc.treeType == treeTypeMatrix {
				width, spillover := 3, "breadth_first"
				req.MatrixWidth, req.MatrixSpillover = &width, &spillover
			}

			_, err := w.AddRoot(context.Background(), req)

			require.NoError(t, err)
			assert.Equal(t, []string{"lock", tc.create, "check_change place_root"}, engine.calls)
		})
	}
}

func TestTreeWriterAddRoot_ReportsAProjectionFailureInTheResult(t *testing.T) {
	env := newWriterEnv()
	w, engine := env.writer()
	engine.failAdd[writerRoot] = errors.New("worker reply lost")

	res, err := w.AddRoot(context.Background(), unilevelRootRequest())

	require.NoError(t, err, "a confirmed append is a success")
	assert.Equal(t, int64(1), res.Version)
	require.Error(t, res.ProjectionErr)
	assert.Contains(t, res.ProjectionErr.Error(),
		"project event "+res.EventID+" at version 1 in stream "+res.Stream+": ")
	assert.Contains(t, res.ProjectionErr.Error(), "worker reply lost")
	assert.Len(t, streamEvents(t, env.events, res.Stream), 1)
}

func TestTreeWriterAddRoot_ReportsAReleaseFailureInTheResult(t *testing.T) {
	env := newWriterEnv()
	unlockErr := errors.New("pg_advisory_unlock for tree x returned false")
	w := NewTreeWriter(env.events, env.store, env.snapshots, newFakeWriterEngine(), releaseFailingLocker{err: unlockErr})

	res, err := w.AddRoot(context.Background(), unilevelRootRequest())

	require.NoError(t, err)
	assert.Equal(t, int64(1), res.Version)
	assert.Equal(t, unlockErr, res.ReleaseErr)
}

func TestTreeWriterAddRoot_ReportsAReleaseFailureAlongsideARefusal(t *testing.T) {
	env := newWriterEnv()
	unlockErr := errors.New("pg_advisory_unlock for tree x returned false")
	engine := newFakeWriterEngine()
	engine.checkErr = fakeHandlerPanic()
	w := NewTreeWriter(env.events, env.store, env.snapshots, engine, releaseFailingLocker{err: unlockErr})

	res, err := w.AddRoot(context.Background(), unilevelRootRequest())

	require.ErrorContains(t, err, "check_change in tree "+writerTree+" returned: ")
	assert.Equal(t, unlockErr, res.ReleaseErr)
	assert.Empty(t, streamEvents(t, env.events, TreeStreamName(writerTree)))
}

func TestTreeWriterAddRoot_ReportsAnEngineThatAlreadyHoldsTheTree(t *testing.T) {
	t.Run("when the store holds the tree", func(t *testing.T) {
		env := newWriterEnv()
		mustAddRoot(t, env, treeTypeUnilevel)
		engine := newFakeWriterEngine()
		require.NoError(t, engine.CreateTree(context.Background(), writerTree, treeTypeUnilevel))
		w := NewTreeWriter(env.events, env.store, env.snapshots, engine, env.locker)
		req := unilevelRootRequest()
		req.UserID = writerOther

		_, err := w.AddRoot(context.Background(), req)

		require.ErrorContains(t, err, "create tree "+writerTree+" in the engine; nothing was appended: ")
		require.ErrorContains(t, err, "TREE_EXISTS")
		var replay *TreeReplayError
		require.ErrorAs(t, err, &replay)
		assert.Equal(t, TreeReplayStageCreate, replay.Stage)
		assert.Len(t, streamEvents(t, env.events, TreeStreamName(writerTree)), 1)
	})
	t.Run("when the store is empty", func(t *testing.T) {
		env := newWriterEnv()
		engine := newFakeWriterEngine()
		require.NoError(t, engine.CreateTree(context.Background(), writerTree, treeTypeUnilevel))
		w := NewTreeWriter(env.events, env.store, env.snapshots, engine, env.locker)

		_, err := w.AddRoot(context.Background(), unilevelRootRequest())

		require.ErrorContains(t, err, "create tree "+writerTree+" in the engine; nothing was appended: ")
		var replay *TreeReplayError
		require.ErrorAs(t, err, &replay)
		assert.Equal(t, TreeReplayStageCreate, replay.Stage)
		assert.Empty(t, streamEvents(t, env.events, TreeStreamName(writerTree)))
	})
	t.Run("when a snapshot is stored", func(t *testing.T) {
		env := newWriterEnv()
		mustAddRoot(t, env, treeTypeUnilevel)
		seedSnapshot(t, env, 1)
		engine := newFakeWriterEngine()
		require.NoError(t, engine.CreateTree(context.Background(), writerTree, treeTypeUnilevel))
		w := NewTreeWriter(env.events, env.store, env.snapshots, engine, env.locker)
		req := unilevelRootRequest()
		req.UserID = writerOther

		_, err := w.AddRoot(context.Background(), req)

		require.ErrorContains(t, err, "load tree "+writerTree+"; nothing was appended: ")
		require.ErrorContains(t, err, "TREE_EXISTS")
		assert.NotContains(t, engine.calls, "drop_structure")
		assert.Len(t, streamEvents(t, env.events, TreeStreamName(writerTree)), 1)
	})
}

func TestTreeWriterLock_TimeoutStatesTheTreeAndTheWait(t *testing.T) {
	env := newWriterEnv()
	unlock, err := env.locker.Lock(context.Background(), uuid.MustParse(writerTree))
	require.NoError(t, err)
	defer func() { _ = unlock() }()
	w, _ := env.writer(WithLockWait(50 * time.Millisecond))

	_, err = w.AddRoot(context.Background(), unilevelRootRequest())

	require.EqualError(t, err, "waited 50ms for the lock on tree "+writerTree+
		" and did not acquire it; the locker returned: context deadline exceeded")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	var waitErr *TreeLockWaitError
	require.ErrorAs(t, err, &waitErr)
	assert.Empty(t, streamEvents(t, env.events, TreeStreamName(writerTree)))
}

func TestTreeWriterLock_TimeoutCarriesTheLockersOwnError(t *testing.T) {
	env := newWriterEnv()
	connReset := errors.New("conn reset")
	w := NewTreeWriter(env.events, env.store, env.snapshots, newFakeWriterEngine(), deadlineErrLocker{err: connReset},
		WithLockWait(30*time.Millisecond))

	_, err := w.AddRoot(context.Background(), unilevelRootRequest())

	require.EqualError(t, err, "waited 30ms for the lock on tree "+writerTree+
		" and did not acquire it; the locker returned: conn reset")
	require.ErrorIs(t, err, connReset)
	var waitErr *TreeLockWaitError
	require.ErrorAs(t, err, &waitErr)
	assert.Empty(t, streamEvents(t, env.events, TreeStreamName(writerTree)))
}

func TestTreeWriterLock_ReportsTheCallersDeadline(t *testing.T) {
	env := newWriterEnv()
	unlock, err := env.locker.Lock(context.Background(), uuid.MustParse(writerTree))
	require.NoError(t, err)
	defer func() { _ = unlock() }()
	w, _ := env.writer(WithLockWait(5 * time.Second))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()

	_, err = w.AddRoot(ctx, unilevelRootRequest())

	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Contains(t, err.Error(),
		"the lock on tree "+writerTree+" was not acquired; the caller's context ended after ")
	var waitErr *TreeLockWaitError
	assert.False(t, errors.As(err, &waitErr), "got a *TreeLockWaitError; want the caller's context error")
}

func TestTreeWriterLock_IgnoresANonPositiveWait(t *testing.T) {
	env := newWriterEnv()
	w, _ := env.writer(WithLockWait(0))

	res, err := w.AddRoot(context.Background(), unilevelRootRequest())

	require.NoError(t, err)
	assert.Equal(t, int64(1), res.Version)
}

func TestTreeWriterLock_ReportsTheCallersCancellation(t *testing.T) {
	env := newWriterEnv()
	unlock, err := env.locker.Lock(context.Background(), uuid.MustParse(writerTree))
	require.NoError(t, err)
	defer func() { _ = unlock() }()
	w, _ := env.writer(WithLockWait(5 * time.Second))
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(20*time.Millisecond, cancel)

	_, err = w.AddRoot(ctx, unilevelRootRequest())

	require.ErrorIs(t, err, context.Canceled)
	assert.Contains(t, err.Error(),
		"the lock on tree "+writerTree+" was not acquired; the caller's context ended after ")
	var waitErr *TreeLockWaitError
	assert.False(t, errors.As(err, &waitErr), "a cancellation is not a lock-wait timeout")
}

func placeRequest(user string, position *int) PlaceRequest {
	return PlaceRequest{
		Actor: testActor, Reason: testReason,
		TreeID: writerTree, UserID: user, ParentID: writerRoot, SponsorID: writerRoot,
		Position: position, EnrolledAt: writeTime,
	}
}

// rejectedMatrixRoot appends a matrix root with the nil user ID, then rejects it.
func rejectedMatrixRoot(t *testing.T, env *writerEnv) {
	t.Helper()
	width, spillover := 3, "breadth_first"
	root := appendDirect(t, env.events, EventTypeRootAdded, RootAddedPayload{
		TreeID: writerTree, UserID: uuid.Nil.String(), SponsorID: uuid.Nil.String(),
		TreeType: treeTypeMatrix, MatrixWidth: &width, MatrixSpillover: &spillover, EnrolledAt: writeTime,
	})
	w, _ := env.writer()
	res, err := w.Reject(context.Background(), RejectRequest{Actor: testActor, TreeID: writerTree, EventID: root.ID, Reason: "nil user id"})
	require.NoError(t, err)
	require.Equal(t, RejectOutcomeRejected, res.Outcome, "the retry returned %v", res.RetryErr)
}

func TestTreeWriterPlace_AppendsAndProjectsAPlacement(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	w, _ := env.writer()

	res, err := w.Place(context.Background(), placeRequest(writerChild, nil))

	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	assert.Equal(t, int64(2), res.Version)
	stored := streamEvents(t, env.events, res.Stream)
	require.Len(t, stored, 2)
	var p NodePlacedPayload
	require.NoError(t, json.Unmarshal(stored[1].Payload, &p))
	assert.Equal(t, treeTypeUnilevel, p.TreeType, "the type comes from version 1")
	row, err := env.store.GetNode(context.Background(), writerTree, writerChild)
	require.NoError(t, err)
	require.NotNil(t, row)
	assert.Equal(t, 1, row.Depth)
}

func TestTreeWriterPlace_ChecksTheEngineCallTheConsumerMakes(t *testing.T) {
	one, two := 1, 2
	cases := []struct {
		treeType string
		position *int
	}{
		{treeTypeUnilevel, nil},
		{treeTypeBinary, &one},
		{treeTypeMatrix, &two},
	}
	for _, tc := range cases {
		t.Run(tc.treeType, func(t *testing.T) {
			env := newWriterEnv()
			mustAddRoot(t, env, tc.treeType)
			w, engine := env.writer()

			res, err := w.Place(context.Background(), placeRequest(writerChild, tc.position))

			require.NoError(t, err)
			require.NoError(t, res.ProjectionErr)
			want := NewChangeSet().Place(writerChild, writerRoot, tc.position, writerRoot, writeTime.Unix()).Steps()
			assert.Equal(t, [][]ChangeStep{want}, engine.checkedSteps)
			root := NewChangeSet().Root(writerRoot, writeTime.Unix()).Steps()
			assert.Equal(t, [][]ChangeStep{root, want}, engine.appliedSteps)
		})
	}
}

func TestTreeWriterPlace_RefusesAnEmptyStreamBeforeTheLock(t *testing.T) {
	env := newWriterEnv()
	w := NewTreeWriter(env.events, env.store, env.snapshots, newFakeWriterEngine(), refusingLocker{t})

	_, err := w.Place(context.Background(), placeRequest(writerChild, nil))

	require.EqualError(t, err, "place "+writerChild+" in tree "+writerTree+": stream "+
		TreeStreamName(writerTree)+" has no events")
}

func TestTreeWriterRemove_RefusesAnEmptyStreamBeforeTheLock(t *testing.T) {
	env := newWriterEnv()
	w := NewTreeWriter(env.events, env.store, env.snapshots, newFakeWriterEngine(), refusingLocker{t})

	_, err := w.Remove(context.Background(), RemoveRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: writerChild, RemovedAt: writeTime})

	require.EqualError(t, err, "remove "+writerChild+" from tree "+writerTree+": stream "+
		TreeStreamName(writerTree)+" has no events")
}

func TestTreeWriterRemove_RefusesAMismatchedPruningModeBeforeTheLock(t *testing.T) {
	stream := TreeStreamName(writerTree)
	cases := []struct {
		name     string
		treeType string
		mode     PruningMode
		want     string
	}{
		{"a matrix tree with an unknown mode", treeTypeMatrix, "prune_all",
			"remove " + writerChild + " from tree " + writerTree + ": stream " + stream +
				` records tree type matrix at version 1, and the request names pruning mode "prune_all", which is not attach, promote_earliest or holding_tank`},
		{"a unilevel tree with promote_earliest", treeTypeUnilevel, PruningPromoteEarliest,
			"remove " + writerChild + " from tree " + writerTree + ": stream " + stream +
				` records tree type unilevel at version 1, and the request names pruning mode "promote_earliest", which is not attach`},
		{"a binary tree with holding_tank", treeTypeBinary, PruningHoldingTank,
			"remove " + writerChild + " from tree " + writerTree + ": stream " + stream +
				` records tree type binary at version 1, and the request names pruning mode "holding_tank", which is not attach`},
		{"a unilevel tree with an unknown mode", treeTypeUnilevel, "prune_all",
			"remove " + writerChild + " from tree " + writerTree + ": stream " + stream +
				` records tree type unilevel at version 1, and the request names pruning mode "prune_all", which is not attach`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newWriterEnv()
			mustAddRoot(t, env, tc.treeType)
			var position *int
			switch tc.treeType {
			case treeTypeMatrix:
				position = intPtr(2)
			case treeTypeBinary:
				position = intPtr(0)
			}
			mustPlace(t, env, writerChild, position)
			w := NewTreeWriter(env.events, env.store, env.snapshots, newFakeWriterEngine(), refusingLocker{t})

			_, err := w.Remove(context.Background(), RemoveRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: writerChild,
				RemovedAt: writeTime, PruningMode: tc.mode})

			require.EqualError(t, err, tc.want)
			assert.Len(t, streamEvents(t, env.events, stream), 2)
		})
	}
}

func TestTreeWriterRemove_RecordsTheModeItWasAskedFor(t *testing.T) {
	zero := 0
	for _, tc := range []struct {
		treeType string
		position *int
		mode     PruningMode
		want     RemovalMode
		steps    string
	}{
		{treeTypeUnilevel, nil, "", RemovalAttach, " detach_leaf"},
		{treeTypeUnilevel, nil, PruningAttach, RemovalAttach, " detach_leaf"},
		{treeTypeBinary, &zero, "", RemovalAttach, " detach_leaf"},
		{treeTypeBinary, &zero, PruningAttach, RemovalAttach, " detach_leaf"},
		{treeTypeMatrix, &zero, "", RemovalAttach, " detach_leaf"},
		{treeTypeMatrix, &zero, PruningAttach, RemovalAttach, " detach_leaf"},
		{treeTypeMatrix, &zero, PruningPromoteEarliest, RemovalPromoteEarliest, " detach_leaf"},
		{treeTypeMatrix, &zero, PruningHoldingTank, RemovalHoldingTank, " detach_subtree"},
	} {
		t.Run(fmt.Sprintf("%s %q", tc.treeType, tc.mode), func(t *testing.T) {
			env := newWriterEnv()
			mustAddRoot(t, env, tc.treeType)
			mustPlace(t, env, writerChild, tc.position)
			w, engine := env.writer()

			res, err := w.Remove(context.Background(), RemoveRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: writerChild,
				RemovedAt: writeTime, PruningMode: tc.mode})

			require.NoError(t, err)
			require.NoError(t, res.ProjectionErr)
			assert.Equal(t, int64(3), res.Version)
			events := streamEvents(t, env.events, TreeStreamName(writerTree))
			require.Len(t, events, 3)
			assert.Equal(t, EventTypeNodesChanged, events[2].Type)
			var payload NodesChangedPayload
			require.NoError(t, json.Unmarshal(events[2].Payload, &payload))
			assert.Equal(t, tc.steps, stepKinds(payload.Steps))
			assert.Equal(t, NodesChangedPayload{Schema: 1, TreeID: writerTree, TreeType: tc.treeType, ChangedAt: writeTime,
				Steps: payload.Steps, Reason: ChangeReason{Kind: "remove", UserID: writerChild, Mode: tc.want}, Policy: "v1"}, payload)
			assert.Equal(t, [][]ChangeStep{payload.Steps}, engine.checkedSteps)
			active, err := env.store.GetNode(context.Background(), writerTree, writerChild)
			require.NoError(t, err)
			assert.Nil(t, active)
			require.NotEmpty(t, res.EventID)
			assert.Equal(t, res.EventID, removalStamp(t, env.store, writerTree, writerChild), "removal stamp")
		})
	}
}

func TestTreeWriterPlace_EnforcesTheParentAndPositionRulesBeforeTheLock(t *testing.T) {
	zero := 0
	refused := "place " + writerChild + " in tree " + writerTree + ": placement policy refused [POSITION_REQUIRED]: "
	cases := []struct {
		name, treeType, parent string
		position               *int
		code, want             string
	}{
		{"a matrix parent with no position", treeTypeMatrix, writerRoot, nil, policyCodePositionRequired,
			refused + "the matrix placement request names parent " + writerRoot + " and no position"},
		{"a matrix position with no parent", treeTypeMatrix, "", &zero, policyCodePositionRequired,
			refused + "the matrix placement request names position 0 and no parent"},
		{"a binary parent with no position", treeTypeBinary, writerRoot, nil, policyCodePositionRequired,
			refused + "the binary placement request has no position"},
		{"a binary position with no parent", treeTypeBinary, "", &zero, policyCodePositionRequired,
			refused + "the binary placement request has no parent"},
		{"a binary request with neither", treeTypeBinary, "", nil, policyCodePositionRequired,
			refused + "the binary placement request has no parent"},
		{"a unilevel request with no parent", treeTypeUnilevel, "", nil, policyCodePositionRequired,
			refused + "the unilevel placement request has no parent"},
		{"a unilevel position", treeTypeUnilevel, writerRoot, &zero, "",
			"unilevel node_placed for " + writerChild + " in tree " + writerTree +
				" carries position 0; unilevel trees have no slots"},
		{"a unilevel parent that is not a UUID", treeTypeUnilevel, "not-a-uuid", nil, "",
			`parent_id "not-a-uuid" is not a UUID: `},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newWriterEnv()
			mustAddRoot(t, env, tc.treeType)
			w := NewTreeWriter(env.events, env.store, env.snapshots, newFakeWriterEngine(), refusingLocker{t})
			req := placeRequest(writerChild, tc.position)
			req.ParentID = tc.parent

			_, err := w.Place(context.Background(), req)

			require.ErrorContains(t, err, tc.want)
			if tc.code != "" {
				requireRefusal(t, err, tc.code)
				require.EqualError(t, err, tc.want)
			} else {
				var refusal *PolicyRefusal
				assert.False(t, errors.As(err, &refusal), "a plain error, not a policy refusal: %v", err)
			}
			assert.Len(t, streamEvents(t, env.events, TreeStreamName(writerTree)), 1)
		})
	}
}

func TestTreeWriterCheck_EveryRefusalCodeLeavesTheStreamUnchanged(t *testing.T) {
	zero := 0
	rooted := func(treeType string) func(*testing.T, *writerEnv) {
		return func(t *testing.T, env *writerEnv) { mustAddRoot(t, env, treeType) }
	}
	addOtherRoot := func(w *TreeWriter) (WriteResult, error) {
		req := unilevelRootRequest()
		req.UserID, req.SponsorID = writerOther, writerOther
		return w.AddRoot(context.Background(), req)
	}
	placeOther := func(w *TreeWriter) (WriteResult, error) {
		return w.Place(context.Background(), placeRequest(writerOther, &zero))
	}
	placed := func(treeType, user string, position int) func(*testing.T, *writerEnv) {
		return func(t *testing.T, env *writerEnv) {
			mustAddRoot(t, env, treeType)
			mustPlace(t, env, user, &position)
		}
	}
	placeAt := func(parent, sponsor string, position int) func(*TreeWriter) (WriteResult, error) {
		return func(w *TreeWriter) (WriteResult, error) {
			return w.Place(context.Background(), PlaceRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: writerOther,
				ParentID: parent, SponsorID: sponsor, Position: &position, EnrolledAt: writeTime})
		}
	}
	cases := []struct {
		mutation, code string
		setup          func(*testing.T, *writerEnv)
		run            func(*TreeWriter) (WriteResult, error)
		message        string
	}{
		{"place_root", "ROOT_ALREADY_EXISTS", rooted(treeTypeUnilevel), addOtherRoot, "tree already has a root node"},
		{"place", "USER_ALREADY_EXISTS", placed(treeTypeBinary, writerOther, 1), placeOther,
			"user " + writerOther + " already exists in tree"},
		{"place", "USER_NOT_FOUND", rejectedMatrixRoot, placeOther, "user " + writerRoot + " not found in tree"},
		{"place", "POSITION_OCCUPIED", placed(treeTypeBinary, writerChild, 0), placeOther,
			"position 0 already occupied for user " + writerRoot},
		{"place", "INVALID_POSITION", rooted(treeTypeMatrix), placeAt(writerRoot, writerRoot, 3),
			"position 3 out of range for user " + writerRoot + " (width 3)"},
		{"place", "SPONSOR_NOT_FOUND", rooted(treeTypeMatrix), placeAt(writerRoot, writerAbsentSponsor, 0),
			"sponsor " + writerAbsentSponsor + " not found in tree"},
	}
	for _, tc := range cases {
		t.Run(tc.mutation+" "+tc.code, func(t *testing.T) {
			env := newWriterEnv()
			tc.setup(t, env)
			before := readWritten(t, env.events, env.store)
			w, engine := env.writer()

			_, err := tc.run(w)

			var engineErr *EngineError
			require.ErrorAs(t, err, &engineErr)
			assert.Contains(t, err.Error(), "nothing was appended")
			assert.Equal(t, before, readWritten(t, env.events, env.store))
			assert.Equal(t, engineCodeChangeStepRefused, engineErr.Code)
			assert.Equal(t, "step 0 ("+tc.mutation+") refused: "+tc.code+": "+tc.message, engineErr.Message)
			assert.Len(t, engine.checkedSteps, 1)
		})
	}
}

func TestTreeWriterRemove_ARemovalThePolicyRefusesIsNotCheckedAndAppendsNothing(t *testing.T) {
	rooted := func(treeType string) func(*testing.T, *writerEnv) {
		return func(t *testing.T, env *writerEnv) { mustAddRoot(t, env, treeType) }
	}
	withChild := func(t *testing.T, env *writerEnv) {
		mustAddRoot(t, env, treeTypeUnilevel)
		mustPlace(t, env, writerChild, nil)
	}
	for _, tc := range []struct {
		name  string
		code  string
		mode  PruningMode
		user  string
		setup func(*testing.T, *writerEnv)
	}{
		{"a unilevel root with children", policyCodeCannotRemoveRoot, "", writerRoot, withChild},
		{"a lone unilevel root", policyCodeCannotRemoveRoot, "", writerRoot, rooted(treeTypeUnilevel)},
		{"a lone binary root", policyCodeCannotRemoveRoot, "", writerRoot, rooted(treeTypeBinary)},
		{"a matrix root", policyCodeCannotRemoveRoot, PruningPromoteEarliest, writerRoot, rooted(treeTypeMatrix)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newWriterEnv()
			tc.setup(t, env)
			before := readWritten(t, env.events, env.store)
			w, engine := env.writer()

			_, err := w.Remove(context.Background(), RemoveRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: tc.user, RemovedAt: writeTime, PruningMode: tc.mode})

			requireRefusal(t, err, tc.code)
			assert.ErrorContains(t, err, "plan the removal of "+tc.user+" from tree "+writerTree+": ")
			assert.ErrorContains(t, err, "nothing was appended")
			assert.Empty(t, engine.checkedSteps)
			assert.Equal(t, before, readWritten(t, env.events, env.store))
		})
	}
}

// storeSponsorCutSnapshot stores a snapshot of writerTree in which writerChild,
// writerOther's sponsor, names no sponsor.
func storeSponsorCutSnapshot(t *testing.T, env *writerEnv, treeType string) {
	t.Helper()
	mustAddRoot(t, env, treeType)
	var childSlot, otherSlot *int
	if treeType != treeTypeUnilevel {
		childSlot, otherSlot = intPtr(0), intPtr(1)
	}
	mustPlace(t, env, writerChild, childSlot)
	w, engine := env.writer()
	res, err := w.Place(context.Background(), PlaceRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: writerOther,
		ParentID: writerRoot, SponsorID: writerChild, Position: otherSlot, EnrolledAt: writeTime})
	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	taken, err := engine.TakeSnapshot(context.Background(), writerTree)
	require.NoError(t, err)
	snap := Snapshot{TreeID: writerTree, Version: res.Version, Format: taken.Format, TreeType: taken.TreeType}
	snap.Data = editFakeSnapshot(t, taken.Data, func(s *fakeSnapshot) {
		n := s.Nodes[writerChild]
		n.SponsorUserID = nil
		s.Nodes[writerChild] = n
		s.Sponsored[writerRoot] = slices.DeleteFunc(s.Sponsored[writerRoot],
			func(id string) bool { return id == writerChild })
	})
	requireStored(t, context.Background(), env.snapshots, snap)
}

func TestTreeWriterRemove_DropsAStoredSnapshotWithASponsorlessMemberAndRemovesFromTheReplay(t *testing.T) {
	for _, treeType := range []string{treeTypeUnilevel, treeTypeBinary, treeTypeMatrix} {
		t.Run(treeType, func(t *testing.T) {
			env := newWriterEnv()
			storeSponsorCutSnapshot(t, env, treeType)
			w, engine := env.writer()

			res, err := w.Remove(context.Background(), RemoveRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: writerChild, RemovedAt: writeTime})

			require.NoError(t, err)
			require.NoError(t, res.ProjectionErr)
			assert.Equal(t, 1, countCalls(engine, "drop_structure"))
			require.Len(t, res.Warnings, 1)
			assert.Contains(t, res.Warnings[0], "INCONSISTENT_SNAPSHOT")
			assert.Contains(t, res.Warnings[0], "node "+writerChild+" names no sponsor")
			assert.Equal(t, writerRoot, sponsorOf(t, engine, writerTree, writerOther), "writerOther's sponsor in the engine")
			recruit, err := env.store.GetNode(context.Background(), writerTree, writerOther)
			require.NoError(t, err)
			require.NotNil(t, recruit.SponsorID)
			assert.Equal(t, writerRoot, *recruit.SponsorID, "stored sponsor of %s", writerOther)
		})
	}
}

func TestTreeWriterRemove_AUserTheTreeDoesNotHoldIsNotPlannedAndAppendsNothing(t *testing.T) {
	for treeType, mode := range map[string]PruningMode{treeTypeUnilevel: "", treeTypeMatrix: PruningPromoteEarliest} {
		t.Run(treeType, func(t *testing.T) {
			env := newWriterEnv()
			mustAddRoot(t, env, treeType)
			w, engine := env.writer()

			_, err := w.Remove(context.Background(), RemoveRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: writerOther, RemovedAt: writeTime, PruningMode: mode})

			require.Equal(t, engineCodeUserNotFound, engineCodeOf(err), "%v", err)
			assert.ErrorContains(t, err, "nothing was appended")
			assert.Empty(t, engine.checkedSteps)
			assert.Len(t, streamEvents(t, env.events, TreeStreamName(writerTree)), 1)
		})
	}
}

func TestTreeWriterPlace_ReportsAProjectionFailureInTheResult(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	w, engine := env.writer()
	engine.failAdd[writerChild] = errors.New("worker reply lost")

	res, err := w.Place(context.Background(), placeRequest(writerChild, nil))

	require.NoError(t, err, "a confirmed append is a success")
	assert.Equal(t, int64(2), res.Version)
	require.ErrorContains(t, res.ProjectionErr, "worker reply lost")
	assert.Len(t, streamEvents(t, env.events, res.Stream), 2)
}

func TestTreeWriterPlace_ProjectsTheEventAtItsOwnVersion(t *testing.T) {
	env := newWriterEnv()
	scripted := &scriptedEvents{MemoryEventStore: platform.NewMemoryEventStore()}
	env.events = scripted
	mustAddRoot(t, env, treeTypeUnilevel)
	scripted.afterAppend = func() {
		appendDirect(t, scripted.MemoryEventStore, EventTypeNodePlaced, NodePlacedPayload{
			TreeID: writerTree, UserID: writerOther, ParentID: writerRoot, SponsorID: writerRoot,
			TreeType: treeTypeUnilevel, EnrolledAt: writeTime,
		})
	}
	w, _ := env.writer()

	res, err := w.Place(context.Background(), placeRequest(writerChild, nil))

	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	assert.Equal(t, int64(2), res.Version)
	own, err := env.store.GetNode(context.Background(), writerTree, writerChild)
	require.NoError(t, err)
	assert.NotNil(t, own, "the writer's own event must be projected")
	later, err := env.store.GetNode(context.Background(), writerTree, writerOther)
	require.NoError(t, err)
	assert.Nil(t, later, "the event appended after it must not be projected")
}

func TestTreeWriterPlace_ReportsAnotherEventAtItsVersionWithoutProjecting(t *testing.T) {
	env := newWriterEnv()
	scripted := &scriptedEvents{MemoryEventStore: platform.NewMemoryEventStore()}
	env.events = scripted
	mustAddRoot(t, env, treeTypeUnilevel)
	stream := TreeStreamName(writerTree)
	scripted.readAsVersion = 2
	scripted.readAs = &platform.Event{
		ID: "dddddddd-dddd-dddd-dddd-000000000001", Stream: stream,
		Type: EventTypeNodePlaced, Version: 2, Payload: json.RawMessage(`{}`),
	}
	w, _ := env.writer()

	res, err := w.Place(context.Background(), placeRequest(writerChild, nil))

	require.NoError(t, err)
	require.EqualError(t, res.ProjectionErr, "stream "+stream+
		" holds event dddddddd-dddd-dddd-dddd-000000000001 at version 2, where event "+res.EventID+
		" was appended; nothing was projected")
	row, err := env.store.GetNode(context.Background(), writerTree, writerChild)
	require.NoError(t, err)
	assert.Nil(t, row)
}

func TestTreeWriterPlace_ReportsAFailedReadBackWithoutProjecting(t *testing.T) {
	env, scripted := scriptedEnv(t)
	stream := TreeStreamName(writerTree)
	readErr := errors.New("read-back-marker")
	scripted.readAsVersion = 2
	scripted.afterAppend = func() { scripted.readAtErr = readErr }
	w, _ := env.writer()

	res, err := w.Place(context.Background(), placeRequest(writerChild, nil))

	require.NoError(t, err, "error from Place")
	require.EqualError(t, res.ProjectionErr, "read back event "+res.EventID+" at version 2 in stream "+stream+
		": read-back-marker")
	assert.ErrorIs(t, res.ProjectionErr, readErr)
	row, err := env.store.GetNode(context.Background(), writerTree, writerChild)
	require.NoError(t, err)
	assert.Nil(t, row)
}

func TestTreeWriterPlace_ReportsAnEmptyReadBackWithoutProjecting(t *testing.T) {
	env, scripted := scriptedEnv(t)
	stream := TreeStreamName(writerTree)
	scripted.readAsVersion = 2
	scripted.afterAppend = func() { scripted.readAtEmpty = true }
	w, _ := env.writer()

	res, err := w.Place(context.Background(), placeRequest(writerChild, nil))

	require.NoError(t, err, "error from Place")
	require.EqualError(t, res.ProjectionErr, "read back at version 2 in stream "+stream+
		" found no event; event "+res.EventID+" was not projected")
	row, err := env.store.GetNode(context.Background(), writerTree, writerChild)
	require.NoError(t, err)
	assert.Nil(t, row)
}

func TestTreeWriterPlace_ReportsAReadBackAtAnotherVersionWithoutProjecting(t *testing.T) {
	env, scripted := scriptedEnv(t)
	stream := TreeStreamName(writerTree)
	scripted.readAsVersion = 2
	scripted.afterAppend = func() {
		scripted.readAs = &platform.Event{
			ID: "dddddddd-dddd-dddd-dddd-000000000003", Stream: stream,
			Type: EventTypeNodePlaced, Version: 3, Payload: json.RawMessage(`{}`),
		}
	}
	w, _ := env.writer()

	res, err := w.Place(context.Background(), placeRequest(writerChild, nil))

	require.NoError(t, err, "error from Place")
	require.EqualError(t, res.ProjectionErr, "read back at version 2 in stream "+stream+
		" returned event dddddddd-dddd-dddd-dddd-000000000003 at version 3; event "+res.EventID+" was not projected")
	row, err := env.store.GetNode(context.Background(), writerTree, writerChild)
	require.NoError(t, err)
	assert.Nil(t, row)
}

func TestTreeWriterCatchUp_ProjectsAnUnprojectedLastEventBeforeAppending(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	unprojected := appendDirect(t, env.events, EventTypeNodePlaced, NodePlacedPayload{
		TreeID: writerTree, UserID: writerChild, ParentID: writerRoot, SponsorID: writerRoot,
		TreeType: treeTypeUnilevel, EnrolledAt: writeTime,
	})
	log := &orderLog{}
	w := NewTreeWriter(&loggingEvents{EventStore: env.events, log: log},
		&loggingStore{TreeStore: env.store, log: log, name: "w"}, env.snapshots,
		newFakeWriterEngine(), env.locker)

	res, err := w.Place(context.Background(), placeRequest(writerOther, nil))

	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	assert.Equal(t, &CaughtUpEvent{EventID: unprojected.ID, Version: 2, Type: EventTypeNodePlaced}, res.CaughtUp)
	assert.Equal(t, int64(3), res.Version)
	insert, appendNew := log.indexOf("w insert "+writerChild), log.indexOf("append at 3")
	require.GreaterOrEqual(t, insert, 0, "the unprojected placement was never inserted: %v", log.snapshot())
	assert.Less(t, insert, appendNew, "the earlier event must project before the new one is appended: %v", log.snapshot())
}

func TestTreeWriterCatchUp_ProjectsTheLastEventBeforeTheCheck(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	appendDirect(t, env.events, EventTypeNodePlaced, NodePlacedPayload{
		TreeID: writerTree, UserID: writerChild, ParentID: writerRoot, SponsorID: writerRoot,
		TreeType: treeTypeUnilevel, EnrolledAt: writeTime,
	})
	w, _ := env.writer()
	req := placeRequest(writerOther, nil)
	req.ParentID = writerChild

	res, err := w.Place(context.Background(), req)

	require.NoError(t, err, "parent %s exists only in the unprojected last event", writerChild)
	require.NoError(t, res.ProjectionErr)
	assert.Equal(t, int64(3), res.Version)
	require.NotNil(t, res.CaughtUp)
	assert.Equal(t, int64(2), res.CaughtUp.Version)
}

func TestTreeWriterCatchUp_SkipsAProjectedPlacement(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	mustPlace(t, env, writerChild, nil)
	w, engine := env.writer()

	res, err := w.Place(context.Background(), placeRequest(writerOther, nil))

	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	assert.Nil(t, res.CaughtUp)
	assert.Equal(t, []string{writerChild, writerOther}, placedUsers(engine))
}

func TestTreeWriterCatchUp_SkipsAProjectedRemoval(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	mustPlace(t, env, writerChild, nil)
	w, _ := env.writer()
	removed, err := w.Remove(context.Background(), RemoveRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: writerChild, RemovedAt: writeTime})
	require.NoError(t, err)
	require.NoError(t, removed.ProjectionErr)
	next, _ := env.writer()

	res, err := next.Place(context.Background(), placeRequest(writerOther, nil))

	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	assert.Nil(t, res.CaughtUp)
}

func TestTreeWriterCatchUp_RefusesALastEventOfAnotherType(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	foreign := appendDirect(t, env.events, "tree.renamed", map[string]string{"name": "x"})
	w, _ := env.writer()

	_, err := w.Place(context.Background(), placeRequest(writerChild, nil))

	require.EqualError(t, err, "stream "+TreeStreamName(writerTree)+" ends with event "+foreign.ID+
		` at version 2 of type "tree.renamed", which catch-up does not redeliver; nothing was appended`)
	assert.Len(t, streamEvents(t, env.events, TreeStreamName(writerTree)), 2)
}

func TestTreeWriterCatchUp_ReportsAFailedRedeliveryAndAppendsNothing(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	orphan := appendDirect(t, env.events, EventTypeNodePlaced, NodePlacedPayload{
		TreeID: writerTree, UserID: writerChild, ParentID: writerOther, SponsorID: writerRoot,
		TreeType: treeTypeUnilevel, EnrolledAt: writeTime,
	})
	w, _ := env.writer()

	_, err := w.Place(context.Background(), placeRequest(testUserUUID(4), nil))

	require.EqualError(t, err, "redelivering event "+orphan.ID+" (tree.node_placed) at version 2 in stream "+
		TreeStreamName(writerTree)+" returned: engine apply_change for "+writerChild+" in tree "+writerTree+
		": engine error [CHANGE_STEP_REFUSED]: step 0 (place) refused: USER_NOT_FOUND: user "+writerOther+
		" not found in tree; nothing was appended")
	var failed *CatchUpFailedError
	require.ErrorAs(t, err, &failed)
	assert.Equal(t, orphan.ID, failed.EventID)
	assert.Equal(t, int64(2), failed.Version)
	assert.Len(t, streamEvents(t, env.events, TreeStreamName(writerTree)), 2)
}

// scriptedEnv is a writerEnv with a unilevel root added through a scripted
// event store.
func scriptedEnv(t *testing.T) (*writerEnv, *scriptedEvents) {
	t.Helper()
	env := newWriterEnv()
	scripted := &scriptedEvents{MemoryEventStore: platform.NewMemoryEventStore()}
	env.events = scripted
	mustAddRoot(t, env, treeTypeUnilevel)
	return env, scripted
}

func TestTreeWriterCatchUp_LeavesNoRowForAnEventTheEngineRefused(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	refused := appendDirect(t, env.events, EventTypeNodePlaced, NodePlacedPayload{
		TreeID: writerTree, UserID: writerChild, ParentID: writerRoot, SponsorID: writerAbsentSponsor,
		TreeType: treeTypeUnilevel, EnrolledAt: writeTime,
	})
	w, _ := env.writer()

	_, err := w.Place(context.Background(), placeRequest(writerOther, nil))

	var failed *CatchUpFailedError
	require.ErrorAs(t, err, &failed)
	assert.Equal(t, refused.ID, failed.EventID)
	requireStepRefusal(t, err, "SPONSOR_NOT_FOUND")
	assert.Len(t, streamEvents(t, env.events, TreeStreamName(writerTree)), 2)
	row, err := env.store.GetNodeIncludingRemoved(context.Background(), writerTree, writerChild)
	require.NoError(t, err)
	assert.Nil(t, row)
}

func TestTreeWriterAppend_ConfirmsACommitWhoseReplyWasLost(t *testing.T) {
	env, scripted := scriptedEnv(t)
	scripted.appendErr, scripted.commitFirst = errors.New("connection reset by peer"), true
	w, _ := env.writer()

	res, err := w.Place(context.Background(), placeRequest(writerChild, nil))

	require.NoError(t, err, "the read found the event, so it was appended")
	require.NoError(t, res.ProjectionErr)
	assert.Equal(t, int64(2), res.Version)
	row, err := env.store.GetNode(context.Background(), writerTree, writerChild)
	require.NoError(t, err)
	assert.NotNil(t, row)
}

func TestTreeWriterAppend_ReportsACommitThatDidNotLand(t *testing.T) {
	env, scripted := scriptedEnv(t)
	appendErr := errors.New("connection reset by peer")
	scripted.appendErr = appendErr
	w, _ := env.writer()

	_, err := w.Place(context.Background(), placeRequest(writerChild, nil))

	require.ErrorIs(t, err, appendErr)
	require.Regexp(t, " at version 2 returned: connection reset by peer; a read of that version found no event$", err.Error())
	assert.Len(t, streamEvents(t, env.events, TreeStreamName(writerTree)), 1)
}

func TestTreeWriterAppend_ReportsAnotherEventAtItsVersion(t *testing.T) {
	env, scripted := scriptedEnv(t)
	scripted.appendErr = errors.New("connection reset by peer")
	var interloper string
	scripted.afterAppend = func() {
		interloper = appendDirect(t, scripted.MemoryEventStore, EventTypeNodePlaced, NodePlacedPayload{
			TreeID: writerTree, UserID: writerOther, ParentID: writerRoot, SponsorID: writerRoot,
			TreeType: treeTypeUnilevel, EnrolledAt: writeTime,
		}).ID
	}
	w, _ := env.writer()

	_, err := w.Place(context.Background(), placeRequest(writerChild, nil))

	require.Error(t, err)
	m := regexp.MustCompile("; a read of that version found event " + regexp.QuoteMeta(interloper) + ", so event ([0-9a-f-]{36}) was not appended$").
		FindStringSubmatch(err.Error())
	require.Len(t, m, 2, "error: %s", err)
	assert.NotEqual(t, interloper, m[1])
	assert.Contains(t, err.Error(), "append event "+m[1]+" to stream ")
	stored := streamEvents(t, env.events, TreeStreamName(writerTree))
	require.Len(t, stored, 2)
	assert.Equal(t, interloper, stored[1].ID)
}

func TestTreeWriterAppend_ConfirmsALostReplyAfterTheCallerCancels(t *testing.T) {
	env, scripted := scriptedEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	scripted.appendErr, scripted.commitFirst = context.Canceled, true
	scripted.afterAppend = cancel
	w, _ := env.writer()

	res, err := w.Place(ctx, placeRequest(writerChild, nil))

	require.NoError(t, err, "the append committed before the caller's context ended")
	assert.Equal(t, int64(2), res.Version)
	require.ErrorIs(t, res.ProjectionErr, context.Canceled)
}

func TestTreeWriterAppend_ReportsAnUnknownOutcomeWhenTheReadFails(t *testing.T) {
	env, scripted := scriptedEnv(t)
	appendErr, readErr := errors.New("connection reset by peer"), errors.New("read timed out")
	scripted.appendErr, scripted.readErr = appendErr, readErr
	w, _ := env.writer()

	_, err := w.Place(context.Background(), placeRequest(writerChild, nil))

	var unknown *AppendOutcomeUnknownError
	require.ErrorAs(t, err, &unknown)
	assert.Equal(t, TreeStreamName(writerTree), unknown.Stream)
	assert.Equal(t, int64(2), unknown.Version)
	require.EqualError(t, err, fmt.Sprintf(
		"append of event %s to stream %s at version 2 returned: connection reset by peer; "+
			"reading version 2 to confirm it returned: read timed out; whether the event was appended is unknown",
		unknown.EventID, TreeStreamName(writerTree)))
	assert.ErrorIs(t, err, appendErr)
	assert.ErrorIs(t, err, readErr)
	assert.Len(t, streamEvents(t, env.events, TreeStreamName(writerTree)), 1)
}

func TestTreeWriterAppend_StatesAConflictWithoutTheStoresVersion(t *testing.T) {
	env, scripted := scriptedEnv(t)
	stream := TreeStreamName(writerTree)
	scripted.appendErr = &platform.ConcurrencyError{Stream: stream, ExpectedVersion: 1, ActualVersion: 99}
	w, _ := env.writer()

	_, err := w.Place(context.Background(), placeRequest(writerChild, nil))

	require.EqualError(t, err, "append to stream "+stream+" at expected version 1 was refused with a concurrency conflict")
	var conflict *platform.ConcurrencyError
	assert.ErrorAs(t, err, &conflict)
}

func TestTreeWriterAddRoot_UsesTheTypeRecordedUnderTheLock(t *testing.T) {
	env := newWriterEnv()
	log := &orderLog{}
	locker := &hookLocker{inner: env.locker, before: func() {
		appendDirect(t, env.events, EventTypeRootAdded, RootAddedPayload{
			TreeID: writerTree, UserID: writerOther, SponsorID: writerOther,
			EnrolledAt: writeTime, TreeType: treeTypeBinary,
		})
	}}
	w := NewTreeWriter(env.events, &loggingStore{TreeStore: env.store, log: log, name: "w"}, env.snapshots,
		newFakeWriterEngine(), locker)

	_, err := w.AddRoot(context.Background(), unilevelRootRequest())

	require.EqualError(t, err, "add root to tree "+writerTree+": stream "+TreeStreamName(writerTree)+
		" records tree type binary at version 1, and the request names unilevel")
	assert.Equal(t, -1, log.indexOf("w load"), "the refusal must come before the load: %v", log.snapshot())
	assert.Len(t, streamEvents(t, env.events, TreeStreamName(writerTree)), 1)
}

func TestTreeWriterAddRoot_UsesTheMatrixShapeRecordedUnderTheLock(t *testing.T) {
	env := newWriterEnv()
	recordedWidth, spillover := 5, "breadth_first"
	locker := &hookLocker{inner: env.locker, before: func() {
		appendDirect(t, env.events, EventTypeRootAdded, RootAddedPayload{
			TreeID: writerTree, UserID: writerOther, SponsorID: writerOther,
			EnrolledAt: writeTime, TreeType: treeTypeMatrix,
			MatrixWidth: &recordedWidth, MatrixSpillover: &spillover,
		})
	}}
	w := NewTreeWriter(env.events, env.store, env.snapshots, newFakeWriterEngine(), locker)
	width := 3
	req := unilevelRootRequest()
	req.TreeType, req.MatrixWidth, req.MatrixSpillover = treeTypeMatrix, &width, &spillover

	_, err := w.AddRoot(context.Background(), req)

	require.EqualError(t, err, "add root to tree "+writerTree+": stream "+TreeStreamName(writerTree)+
		" records matrix width 5 at version 1, and the request names 3")
	assert.Len(t, streamEvents(t, env.events, TreeStreamName(writerTree)), 1)
}

func TestTreeWriterAddRoot_ChecksARootOfTheSameShapeThatLandedBeforeTheLock(t *testing.T) {
	env := newWriterEnv()
	locker := &hookLocker{inner: env.locker, before: func() {
		appendDirect(t, env.events, EventTypeRootAdded, RootAddedPayload{
			TreeID: writerTree, UserID: writerOther, SponsorID: writerOther,
			EnrolledAt: writeTime, TreeType: treeTypeUnilevel,
		})
	}}
	engine := newFakeWriterEngine()
	w := NewTreeWriter(env.events, env.store, env.snapshots, engine, locker)

	res, err := w.AddRoot(context.Background(), unilevelRootRequest())

	requireStepRefusal(t, err, engineCodeRootAlreadyExists)
	require.NotNil(t, res.CaughtUp)
	assert.Equal(t, int64(1), res.CaughtUp.Version)
	assert.Len(t, streamEvents(t, env.events, TreeStreamName(writerTree)), 1)
}

func TestTreeWriterAddRoot_ReportsAReleaseFailureAlongsideAnUnderLockRefusal(t *testing.T) {
	env := newWriterEnv()
	unlockErr := errors.New("pg_advisory_unlock for tree x returned false")
	locker := &hookLocker{inner: releaseFailingLocker{err: unlockErr}, before: func() {
		appendDirect(t, env.events, EventTypeRootAdded, RootAddedPayload{
			TreeID: writerTree, UserID: writerOther, SponsorID: writerOther,
			EnrolledAt: writeTime, TreeType: treeTypeBinary,
		})
	}}
	w := NewTreeWriter(env.events, env.store, env.snapshots, newFakeWriterEngine(), locker)

	res, err := w.AddRoot(context.Background(), unilevelRootRequest())

	require.ErrorContains(t, err, " records tree type binary at version 1, and the request names unilevel")
	assert.Equal(t, unlockErr, res.ReleaseErr)
}

func TestTreeWriterLock_KeepsAConnectTimeoutReachable(t *testing.T) {
	env := newWriterEnv()
	cte := &platform.ConnectTimeoutError{Hosts: "db:5432", Waited: time.Second, Err: context.DeadlineExceeded}
	w := NewTreeWriter(env.events, env.store, env.snapshots, newFakeWriterEngine(), immediateErrLocker{err: cte})

	_, err := w.AddRoot(context.Background(), unilevelRootRequest())

	var got *platform.ConnectTimeoutError
	require.ErrorAs(t, err, &got)
	require.Same(t, cte, got)
	assert.Empty(t, streamEvents(t, env.events, TreeStreamName(writerTree)))
}

func TestTreeWriterRemove_AUnilevelMemberWithChildrenAttachesThemToItsParent(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	mustPlace(t, env, writerChild, nil)
	grandchild := testUserUUID(4)
	w, _ := env.writer()
	req := placeRequest(writerOther, nil)
	req.ParentID, req.SponsorID = writerChild, writerChild
	_, err := w.Place(context.Background(), req)
	require.NoError(t, err)
	w, _ = env.writer()
	req = placeRequest(grandchild, nil)
	req.ParentID = writerChild
	_, err = w.Place(context.Background(), req)
	require.NoError(t, err)
	w, engine := env.writer()

	res, err := w.Remove(context.Background(), RemoveRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: writerChild, RemovedAt: writeTime})

	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	payload := lastChange(t, env.events)
	assert.Equal(t, " detach_node move move set_sponsor", stepKinds(payload.Steps))
	assert.Equal(t, RemovalAttach, payload.Reason.Mode)
	for _, user := range []string{writerOther, grandchild} {
		pos, err := engine.GetPosition(context.Background(), writerTree, user)
		require.NoError(t, err)
		assert.Equal(t, writerRoot, *pos.ParentUserID, "parent of %s", user)
		assert.Equal(t, uint32(1), pos.Depth, "depth of %s", user)
		row, err := env.store.GetNode(context.Background(), writerTree, user)
		require.NoError(t, err)
		assert.Equal(t, writerRoot, *row.ParentID, "stored parent of %s", user)
		assert.Equal(t, 1, row.Depth, "stored depth of %s", user)
	}
	recruit, err := env.store.GetNode(context.Background(), writerTree, writerOther)
	require.NoError(t, err)
	require.NotNil(t, recruit.SponsorID)
	assert.Equal(t, writerRoot, *recruit.SponsorID, "stored sponsor of %s", writerOther)
}

func TestTreeWriterRemove_ABinaryMemberWhoseChildrenDoNotFitIsRefusedAndAppendsNothing(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeBinary)
	mustPlace(t, env, writerChild, intPtr(0))
	a, b := testUserUUID(4), testUserUUID(5)
	for slot, user := range []string{a, b} {
		w, _ := env.writer()
		req := placeRequest(user, intPtr(slot))
		req.ParentID = writerChild
		_, err := w.Place(context.Background(), req)
		require.NoError(t, err)
	}
	before := readWritten(t, env.events, env.store)
	w, engine := env.writer()

	_, err := w.Remove(context.Background(), RemoveRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: writerChild, RemovedAt: writeTime})

	requireRefusal(t, err, policyCodeRemovalDownlineDoesNotFit,
		"cannot remove "+writerChild+": 2 children ("+a+" in slot 0, "+b+" in slot 1) need a slot under "+writerRoot+
			", "+writerChild+"'s placement parent; only "+writerChild+"'s freed slot 0 counts; "+writerRoot+
			" also has free slots [1]; shortfall 1")
	assert.ErrorContains(t, err, "nothing was appended")
	assert.Empty(t, engine.checkedSteps)
	assert.Equal(t, before, readWritten(t, env.events, env.store))
}

func TestTreeWriterRemove_AMatrixMemberWhoseChildrenDoNotFitIsRefusedWithNoMode(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeMatrix)
	mustPlace(t, env, writerChild, intPtr(2))
	a, b := testUserUUID(4), testUserUUID(5)
	for slot, user := range []string{a, b} {
		w, _ := env.writer()
		req := placeRequest(user, intPtr(slot))
		req.ParentID = writerChild
		_, err := w.Place(context.Background(), req)
		require.NoError(t, err)
	}
	before := readWritten(t, env.events, env.store)
	w, engine := env.writer()

	_, err := w.Remove(context.Background(), RemoveRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: writerChild, RemovedAt: writeTime})

	requireRefusal(t, err, policyCodeRemovalDownlineDoesNotFit,
		"cannot remove "+writerChild+": 2 children ("+a+" in slot 0, "+b+" in slot 1) need a slot under "+writerRoot+
			", "+writerChild+"'s placement parent; only "+writerChild+"'s freed slot 2 counts; "+writerRoot+
			" also has free slots [0 1]; shortfall 1")
	assert.Empty(t, engine.checkedSteps)
	assert.Equal(t, before, readWritten(t, env.events, env.store))
}
