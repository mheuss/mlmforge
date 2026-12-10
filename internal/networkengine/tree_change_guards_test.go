package networkengine

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestChangeOutcome_KeepsEachUsersLastSponsorAndSkipsDetachedUsers(t *testing.T) {
	left, sponsored, moved := testUserUUID(71), testUserUUID(72), testUserUUID(73)
	steps := NewChangeSet().
		SetSponsor(sponsored, writerOther).
		SetSponsor(left, writerRoot).
		SetSponsor(sponsored, writerRoot).
		Move(moved, writerRoot, intPtr(1)).
		DetachLeaf(left).Steps()

	out := changeOutcome(steps, ApplyChangeResult{
		Tombstoned: []string{left},
		Moved:      []MovedNode{{UserID: moved, ParentID: writerRoot, Position: intPtr(1), Depth: 1}},
	})

	assert.Equal(t, engineOutcome{
		responsored: []Responsored{{UserID: sponsored, NewSponsorID: writerRoot}},
		relocated:   []RelocatedNode{{UserID: moved, ParentID: writerRoot, Position: intPtr(1), Depth: 1}},
		removed:     []string{left},
	}, out)
}

func TestTreeWriter_AMalformedNodesChangedIsUnprojectableAndRejectEventClearsIt(t *testing.T) {
	for name, tc := range map[string]struct {
		mutate func(*NodesChangedPayload)
		want   string
	}{
		"another tree": {func(p *NodesChangedPayload) { p.TreeID = uuid.NewString() }, "arrived on stream"},
		"bad shape":    {func(p *NodesChangedPayload) { p.Schema = 2 }, "has schema 2, not 1"},
	} {
		t.Run(name, func(t *testing.T) {
			env := newWriterEnv()
			ctx := context.Background()
			mustAddRoot(t, env, treeTypeUnilevel)
			mustPlace(t, env, writerChild, nil)
			payload := removalOf(writerChild)
			tc.mutate(&payload)
			bad := appendDirect(t, env.events, EventTypeNodesChanged, payload)
			w, _ := env.writer()

			_, err := w.Place(ctx, placeRequest(writerOther, nil))

			var caught *CatchUpFailedError
			require.ErrorAs(t, err, &caught)
			assert.Equal(t, bad.ID, caught.EventID)
			require.ErrorIs(t, err, ErrUnprojectableEvent)
			require.ErrorContains(t, err, tc.want)

			w, _ = env.writer()
			rejected, err := w.Reject(ctx, rejectRequest(bad.ID))
			require.NoError(t, err)
			require.NoError(t, rejected.ProjectionErr)
			assert.Equal(t, RejectOutcomeRejected, rejected.Outcome)
			w, _ = env.writer()
			placed, err := w.Place(ctx, placeRequest(writerOther, nil))
			require.NoError(t, err)
			require.NoError(t, placed.ProjectionErr)
		})
	}
}

func TestReplayStream_RefusesAMalformedNodesChanged(t *testing.T) {
	replayBad := func(t *testing.T, mutate func(*NodesChangedPayload)) *TreeReplayError {
		t.Helper()
		env := newReplayEnv(t)
		env.place(t, writerChild)
		payload := removalOf(writerChild)
		mutate(&payload)
		bad := appendDirect(t, env.events, EventTypeNodesChanged, payload)

		_, err := env.replay(1, 3)

		var replay *TreeReplayError
		require.ErrorAs(t, err, &replay)
		assert.Equal(t, bad.ID, replay.FailedEventID)
		assert.Equal(t, int64(3), replay.FailedVersion)
		return replay
	}

	t.Run("another tree", func(t *testing.T) {
		other := uuid.NewString()
		replay := replayBad(t, func(p *NodesChangedPayload) { p.TreeID = other })
		assert.Equal(t, "tree_id "+writerTree, replay.Expected)
		assert.Equal(t, "tree_id "+other, replay.Observed)
	})
	t.Run("bad shape", func(t *testing.T) {
		replay := replayBad(t, func(p *NodesChangedPayload) { p.Schema = 2 })
		assert.ErrorContains(t, replay, "has schema 2, not 1")
	})
}

func TestCheckNodesChangedShape_AcceptsEachDetachAndAMoveToTheLastSlot(t *testing.T) {
	for name, tc := range map[string]struct {
		treeType string
		steps    *ChangeSet
	}{
		"detach_node":             {treeTypeUnilevel, NewChangeSet().DetachNode(writerChild)},
		"detach_subtree":          {treeTypeMatrix, NewChangeSet().DetachSubtree(writerChild, true)},
		"binary move to slot 1":   {treeTypeBinary, NewChangeSet().DetachNode(writerChild).Move(writerOther, writerRoot, intPtr(1))},
		"matrix move to slot 255": {treeTypeMatrix, NewChangeSet().DetachNode(writerChild).Move(writerOther, writerRoot, intPtr(255))},
	} {
		t.Run(name, func(t *testing.T) {
			p := removalOf(writerChild)
			p.TreeType, p.Steps = tc.treeType, tc.steps.Steps()
			require.NoError(t, checkNodesChangedShape(p, tc.treeType))
		})
	}
}

// unusableApplyEngine ends the caller's context and reports the tree unusable
// when it is asked to place user.
type unusableApplyEngine struct {
	*fakeWriterEngine
	user        string
	cancel      context.CancelFunc
	dropCtxErrs []error
}

func (e *unusableApplyEngine) ApplyChange(ctx context.Context, structure string, steps []ChangeStep, eventID string) (ApplyChangeResult, error) {
	for _, step := range steps {
		if step.Kind == StepPlace && step.UserID == e.user {
			e.cancel()
			return ApplyChangeResult{}, fakeEngineError(engineCodeTreeUnusable, "the tree is unusable")
		}
	}
	return e.fakeWriterEngine.ApplyChange(ctx, structure, steps, eventID)
}

func (e *unusableApplyEngine) DropStructure(ctx context.Context, structure string) (bool, error) {
	e.dropCtxErrs = append(e.dropCtxErrs, ctx.Err())
	return e.fakeWriterEngine.DropStructure(ctx, structure)
}

// unlockRecorder records each release in the engine's call log.
type unlockRecorder struct {
	inner  TreeLocker
	engine *fakeWriterEngine
}

func (l unlockRecorder) Lock(ctx context.Context, treeID uuid.UUID) (func() error, error) {
	unlock, err := l.inner.Lock(ctx, treeID)
	if err != nil {
		return nil, err
	}
	return func() error {
		l.engine.calls = append(l.engine.calls, "unlock")
		return unlock()
	}, nil
}

func TestTreeWriter_AnUnusableTreeIsDroppedUnderTheLockAfterTheContextEnds(t *testing.T) {
	for name, call := range map[string]func(context.Context, *TreeWriter, string) error{
		"Place": func(ctx context.Context, w *TreeWriter, _ string) error {
			_, err := w.Place(ctx, placeRequest(writerOther, nil))
			return err
		},
		"Load": func(ctx context.Context, w *TreeWriter, _ string) error {
			_, err := w.Load(ctx, LoadRequest{TreeID: writerTree, TreeType: treeTypeUnilevel})
			return err
		},
		"Reject": func(ctx context.Context, w *TreeWriter, eventID string) error {
			_, err := w.Reject(ctx, rejectRequest(eventID))
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			env := newWriterEnv()
			mustAddRoot(t, env, treeTypeUnilevel)
			stuck := appendDirect(t, env.events, EventTypeNodePlaced, NodePlacedPayload{TreeID: writerTree,
				UserID: writerChild, ParentID: writerRoot, SponsorID: writerRoot, TreeType: treeTypeUnilevel, EnrolledAt: writeTime})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			engine := &unusableApplyEngine{fakeWriterEngine: newFakeWriterEngine(), user: writerChild, cancel: cancel}
			w := NewTreeWriter(env.events, env.store, env.snapshots, engine, unlockRecorder{env.locker, engine.fakeWriterEngine})

			err := call(ctx, w, stuck.ID)

			require.True(t, isEngineCode(err, engineCodeTreeUnusable), "%v", err)
			require.ErrorIs(t, ctx.Err(), context.Canceled)
			assert.NotContains(t, engine.trees, writerTree)
			assert.Equal(t, []error{nil}, engine.dropCtxErrs, "context error at each drop")
			require.GreaterOrEqual(t, len(engine.calls), 2)
			assert.Equal(t, []string{"drop_structure", "unlock"}, engine.calls[len(engine.calls)-2:])
			assert.Len(t, streamEvents(t, env.events, TreeStreamName(writerTree)), 2)
		})
	}
}
