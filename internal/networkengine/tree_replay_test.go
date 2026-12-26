package networkengine

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// replayEnv is a unilevel stream on writerTree and a fresh fake engine.
type replayEnv struct {
	events *platform.MemoryEventStore
	engine *fakeWriterEngine
}

func newReplayEnv(t *testing.T) *replayEnv {
	t.Helper()
	env := &replayEnv{events: platform.NewMemoryEventStore(), engine: newFakeWriterEngine()}
	appendDirect(t, env.events, EventTypeRootAdded, RootAddedPayload{
		TreeID: writerTree, UserID: writerRoot, SponsorID: writerRoot, EnrolledAt: writeTime, TreeType: treeTypeUnilevel,
	})
	require.NoError(t, env.engine.CreateTree(context.Background(), writerTree, treeTypeUnilevel))
	return env
}

func (e *replayEnv) place(t *testing.T, user string) platform.Event {
	t.Helper()
	return appendDirect(t, e.events, EventTypeNodePlaced, childPlacedPayload(user))
}

func (e *replayEnv) placeSponsoredBy(t *testing.T, user, sponsor string) platform.Event {
	t.Helper()
	payload := childPlacedPayload(user)
	payload.SponsorID = sponsor
	return appendDirect(t, e.events, EventTypeNodePlaced, payload)
}

func (e *replayEnv) reject(t *testing.T, target platform.Event) platform.Event {
	t.Helper()
	return appendDirect(t, e.events, EventTypeEventRejected, EventRejectedPayload{
		TreeID: writerTree, RejectedEventID: target.ID, RejectedVersion: target.Version,
		RejectedType: target.Type, Reason: "test",
	})
}

func (e *replayEnv) replay(from, to int64) (replayResult, error) {
	return replayStream(context.Background(), e.events, e.engine, writerTree, unilevelShape, from, to, nil)
}

func (e *replayEnv) users() []string {
	t := e.engine.trees[writerTree]
	var out []string
	for id := range t.nodes {
		out = append(out, id)
	}
	return out
}

func requireReplayInvariant(t *testing.T, err error, expected, observed string) {
	t.Helper()
	var replay *TreeReplayError
	require.ErrorAs(t, err, &replay)
	assert.Equal(t, TreeReplayStageReplay, replay.Stage)
	assert.Equal(t, expected, replay.Expected)
	assert.Equal(t, observed, replay.Observed)
}

func TestTreeKind_ReportsTheProgressOfAReplay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		env := newReplayEnv(t)
		var got []string
		report := func(p ReplayProgress) { got = append(got, p.String()) }

		_, err := treeKind{events: slowReadEvents{env.events}, engine: env.engine}.replay(context.Background(), writerTree, unilevelShape, 1, 1, report)

		require.NoError(t, err)
		assert.Equal(t, []string{"replaying tree " + writerTree + ": reached version 0, target version 1"}, got)
	})
}

func TestReplayStream_AppliesEveryEventThroughTo(t *testing.T) {
	env := newReplayEnv(t)
	env.place(t, writerChild)
	env.place(t, writerOther)

	res, err := env.replay(1, 3)

	require.NoError(t, err)
	assert.Equal(t, replayResult{reached: 3, root: writerRoot}, res)
	assert.ElementsMatch(t, []string{writerRoot, writerChild, writerOther}, env.users())
}

func TestReplayStream_StopsAtTo(t *testing.T) {
	env := newReplayEnv(t)
	env.place(t, writerChild)
	env.place(t, writerOther)

	res, err := env.replay(1, 2)

	require.NoError(t, err)
	assert.Equal(t, int64(2), res.reached)
	assert.ElementsMatch(t, []string{writerRoot, writerChild}, env.users())
}

func TestReplayStream_MakesNoCallsForAnEmptyRange(t *testing.T) {
	env := newReplayEnv(t)
	env.engine = newFakeWriterEngine()

	res, err := env.replay(1, 0)

	require.NoError(t, err)
	assert.Equal(t, replayResult{reached: 0}, res)
	assert.Empty(t, env.engine.trees)
}

func TestReplayStream_SkipsAnEventARejectionInRangeNames(t *testing.T) {
	env := newReplayEnv(t)
	child := env.place(t, writerChild)
	env.reject(t, child)
	env.place(t, writerOther)

	res, err := env.replay(1, 4)

	require.NoError(t, err)
	assert.Equal(t, int64(4), res.reached)
	assert.ElementsMatch(t, []string{writerRoot, writerOther}, env.users())
}

func TestReplayStream_AppliesAnEventWhoseRejectionIsPastTo(t *testing.T) {
	env := newReplayEnv(t)
	child := env.place(t, writerChild)
	env.reject(t, child)

	_, err := env.replay(1, 2)

	require.NoError(t, err)
	assert.ElementsMatch(t, []string{writerRoot, writerChild}, env.users())
}

func TestReplayStream_LooksAheadAcrossAPageBoundary(t *testing.T) {
	env := newReplayEnv(t)
	var last platform.Event
	for i := 0; i < replayPageSize-1; i++ {
		last = env.place(t, testUserUUID(1000+i))
	}
	require.Equal(t, int64(replayPageSize), last.Version)
	env.reject(t, last)

	res, err := env.replay(1, replayPageSize+1)

	require.NoError(t, err)
	assert.Equal(t, int64(replayPageSize+1), res.reached)
	_, held := env.engine.trees[writerTree].nodes[testUserUUID(1000+replayPageSize-2)]
	assert.False(t, held, "the event the rejection on the next page names was applied")
}

func TestReplayStream_RefusesARejectionNamingAnEventItDidNotRead(t *testing.T) {
	env := newReplayEnv(t)
	child := env.place(t, writerChild)
	env.reject(t, child)

	_, err := env.replay(3, 3)

	requireReplayInvariant(t, err, "a held event for the rejection to name",
		"rejection at version 3 names version 2; no event is held")
}

func TestReplayStream_RefusesARejectionOfARejection(t *testing.T) {
	env := newReplayEnv(t)
	child := env.place(t, writerChild)
	first := env.reject(t, child)
	env.reject(t, first)

	_, err := env.replay(1, 4)

	requireReplayInvariant(t, err, "a held event for the rejection to name",
		"rejection at version 4 names version 3; no event is held")
}

func TestReplayStream_RefusesARejectionWhoseVersionOrTypeDiffers(t *testing.T) {
	cases := map[string]func(p *EventRejectedPayload){
		"another version": func(p *EventRejectedPayload) { p.RejectedVersion = 1 },
		"another type":    func(p *EventRejectedPayload) { p.RejectedType = EventTypeNodeRemoved },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			env := newReplayEnv(t)
			child := env.place(t, writerChild)
			p := EventRejectedPayload{TreeID: writerTree, RejectedEventID: child.ID, RejectedVersion: child.Version,
				RejectedType: child.Type, Reason: "test"}
			mutate(&p)
			appendDirect(t, env.events, EventTypeEventRejected, p)

			_, err := env.replay(1, 3)

			var replay *TreeReplayError
			require.ErrorAs(t, err, &replay)
			assert.Equal(t, TreeReplayStageReplay, replay.Stage)
			assert.Equal(t, "event "+child.ID+" (tree.node_placed) at version 2", replay.Expected)
		})
	}
}

func TestReplayStream_RefusesARejectionWhoseTargetDiffers(t *testing.T) {
	env := newReplayEnv(t)
	child := env.place(t, writerChild)
	rejectedID := uuid.NewString()
	appendDirect(t, env.events, EventTypeEventRejected, EventRejectedPayload{
		TreeID: writerTree, RejectedEventID: rejectedID, RejectedVersion: 2,
		RejectedType: EventTypeNodePlaced, Reason: "test",
	})

	_, err := env.replay(1, 3)

	requireReplayInvariant(t, err, "event "+child.ID+" (tree.node_placed) at version 2",
		"event "+rejectedID+" (tree.node_placed) at version 2")
}

func TestReplayStream_RefusesToEndShortOfTo(t *testing.T) {
	env := newReplayEnv(t)
	env.place(t, writerChild)

	_, err := env.replay(1, 5)

	requireReplayInvariant(t, err, "events through version 5", "events through version 2")
}

// gappedEvents drops one version from every read.
type gappedEvents struct {
	*platform.MemoryEventStore
	drop int64
}

func (g *gappedEvents) ReadStream(ctx context.Context, stream string, from, limit int64) ([]platform.Event, error) {
	got, err := g.MemoryEventStore.ReadStream(ctx, stream, from, limit)
	var out []platform.Event
	for _, ev := range got {
		if ev.Version != g.drop {
			out = append(out, ev)
		}
	}
	return out, err
}

func TestReplayStream_RefusesAGapInVersions(t *testing.T) {
	env := newReplayEnv(t)
	env.place(t, writerChild)
	env.place(t, writerOther)

	_, err := replayStream(context.Background(), &gappedEvents{MemoryEventStore: env.events, drop: 2}, env.engine, writerTree, unilevelShape, 1, 3, nil)

	requireReplayInvariant(t, err, "version 2", "version 3")
}

// failingReadEvents fails every ReadStream from version from, and only reads
// of size limit when limit is set.
type failingReadEvents struct {
	*platform.MemoryEventStore
	from  int64
	limit int64
	err   error
}

func (e *failingReadEvents) ReadStream(ctx context.Context, stream string, from, limit int64) ([]platform.Event, error) {
	if from == e.from && (e.limit == 0 || limit == e.limit) {
		return nil, e.err
	}
	return e.MemoryEventStore.ReadStream(ctx, stream, from, limit)
}

func TestReplayStream_SkipsARejectedEventWithABadPayload(t *testing.T) {
	one := 1
	wrongShape := childPlacedPayload(writerChild)
	wrongShape.TreeType, wrongShape.Position = treeTypeBinary, &one
	foreign := childPlacedPayload(writerChild)
	foreign.TreeID = testTreeUUID(2)
	unilevelWithPosition := childPlacedPayload(writerChild)
	unilevelWithPosition.Position = &one
	cases := map[string]any{
		"a payload for another tree":             foreign,
		"a placement of another shape":           wrongShape,
		"a placement that fails its shape check": unilevelWithPosition,
		"a malformed payload":                    "not an object",
	}
	for name, payload := range cases {
		t.Run(name, func(t *testing.T) {
			env := newReplayEnv(t)
			bad := appendDirect(t, env.events, EventTypeNodePlaced, payload)
			env.reject(t, bad)

			res, err := env.replay(1, 3)

			require.NoError(t, err)
			assert.Equal(t, int64(3), res.reached)
			assert.ElementsMatch(t, []string{writerRoot}, env.users())
		})
	}
}

func TestReplayStream_RefusesARejectedUnknownType(t *testing.T) {
	env := newReplayEnv(t)
	bad := appendDirect(t, env.events, "tree.something", map[string]string{"tree_id": writerTree})
	env.reject(t, bad)

	_, err := env.replay(1, 3)

	requireReplayInvariant(t, err, "a tree event type", `type "tree.something"`)
}

func TestReplayStream_ReplaysAStreamAfterRejectEventSkipsABadPlacement(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	one := 1
	bad := childPlacedPayload(writerChild)
	bad.Position = &one
	stuck := appendDirect(t, env.events, EventTypeNodePlaced, bad)
	w, _ := env.writer()
	rejected, err := w.Reject(context.Background(), rejectRequest(stuck.ID))
	require.NoError(t, err)
	require.Equal(t, RejectOutcomeRejected, rejected.Outcome)
	require.NoError(t, rejected.ProjectionErr)
	engine := newFakeWriterEngine()
	require.NoError(t, engine.CreateTree(context.Background(), writerTree, treeTypeUnilevel))

	res, err := replayStream(context.Background(), env.events, engine, writerTree, unilevelShape, 1, 3, nil)

	require.NoError(t, err)
	assert.Equal(t, int64(3), res.reached)
	assert.Equal(t, writerRoot, res.root)
}

func TestReplayStream_ReportsAFailedStreamRead(t *testing.T) {
	env := newReplayEnv(t)
	env.place(t, writerChild)
	cause := errors.New("connection reset")

	_, err := replayStream(context.Background(), &failingReadEvents{MemoryEventStore: env.events, from: 1, err: cause}, env.engine, writerTree, unilevelShape, 1, 2, nil)

	var replay *TreeReplayError
	require.ErrorAs(t, err, &replay)
	assert.Equal(t, TreeReplayStageReplay, replay.Stage)
	assert.Equal(t, int64(0), replay.ReachedVersion)
	assert.ErrorIs(t, err, cause)
	assert.Empty(t, env.users(), "the engine was changed before the failed read")
}

// unlimitedEvents ignores the limit on every read.
type unlimitedEvents struct {
	*platform.MemoryEventStore
}

func (e unlimitedEvents) ReadStream(ctx context.Context, stream string, from, _ int64) ([]platform.Event, error) {
	return e.MemoryEventStore.ReadStream(ctx, stream, from, 0)
}

func TestReplayStream_RefusesAnEventPastTo(t *testing.T) {
	env := newReplayEnv(t)
	env.place(t, writerChild)
	env.place(t, writerOther)

	_, err := replayStream(context.Background(), unlimitedEvents{env.events}, env.engine, writerTree, unilevelShape, 1, 2, nil)

	requireReplayInvariant(t, err, "events through version 2", "event at version 3")
	assert.NotContains(t, env.users(), writerOther)
}

func TestReplayStream_ReportsAnEngineRefusalBeforeTheLastEvent(t *testing.T) {
	env := newReplayEnv(t)
	env.placeSponsoredBy(t, writerChild, writerAbsentSponsor)
	env.place(t, writerOther)

	_, err := env.replay(1, 3)

	var replay *TreeReplayError
	require.ErrorAs(t, err, &replay)
	assert.Equal(t, int64(2), replay.FailedVersion)
	assert.Equal(t, int64(1), replay.ReachedVersion)
	requireStepRefusal(t, err, "SPONSOR_NOT_FOUND")
	assert.NotContains(t, env.users(), writerOther)
}

func TestReplayStream_StartsPartWayThroughAStream(t *testing.T) {
	env := newReplayEnv(t)
	env.place(t, writerChild)
	env.place(t, writerOther)
	require.NoError(t, seedRoot(context.Background(), env.engine, writerTree, writerRoot, writeTime.Unix()))

	res, err := env.replay(2, 3)

	require.NoError(t, err)
	assert.Equal(t, int64(3), res.reached)
	assert.ElementsMatch(t, []string{writerRoot, writerChild, writerOther}, env.users())
}

func TestReplayStream_ReportsReachedFromAPartWayStart(t *testing.T) {
	env := newReplayEnv(t)
	env.place(t, writerChild)
	env.placeSponsoredBy(t, writerOther, writerAbsentSponsor)
	require.NoError(t, seedRoot(context.Background(), env.engine, writerTree, writerRoot, writeTime.Unix()))

	_, err := env.replay(2, 3)

	var replay *TreeReplayError
	require.ErrorAs(t, err, &replay)
	assert.Equal(t, int64(2), replay.ReachedVersion)
	assert.Equal(t, int64(3), replay.FailedVersion)
	requireStepRefusal(t, err, "SPONSOR_NOT_FOUND")
}

func TestReplayStream_LeavesNoRootWhenTheRootIsRejected(t *testing.T) {
	events := platform.NewMemoryEventStore()
	root := appendDirect(t, events, EventTypeRootAdded, RootAddedPayload{
		TreeID: writerTree, UserID: writerRoot, SponsorID: writerRoot, EnrolledAt: writeTime, TreeType: treeTypeUnilevel,
	})
	appendDirect(t, events, EventTypeEventRejected, EventRejectedPayload{
		TreeID: writerTree, RejectedEventID: root.ID, RejectedVersion: 1, RejectedType: EventTypeRootAdded, Reason: "test",
	})
	engine := newFakeWriterEngine()
	require.NoError(t, engine.CreateTree(context.Background(), writerTree, treeTypeUnilevel))

	res, err := replayStream(context.Background(), events, engine, writerTree, unilevelShape, 1, 2, nil)

	require.NoError(t, err)
	assert.Equal(t, replayResult{reached: 2}, res)
	assert.Empty(t, engine.trees[writerTree].nodes, "the rejected root reached the engine")
}

func TestReplayStream_ReportsTheStartWhenTheFirstEventFails(t *testing.T) {
	env := newReplayEnv(t)
	env.placeSponsoredBy(t, writerChild, writerAbsentSponsor)
	env.place(t, writerOther)
	require.NoError(t, seedRoot(context.Background(), env.engine, writerTree, writerRoot, writeTime.Unix()))

	_, err := env.replay(2, 3)

	var replay *TreeReplayError
	require.ErrorAs(t, err, &replay)
	assert.Equal(t, int64(1), replay.ReachedVersion)
	assert.Equal(t, int64(2), replay.FailedVersion)
	requireStepRefusal(t, err, "SPONSOR_NOT_FOUND")
}

func TestReplayStream_RefusesAPayloadForAnotherTree(t *testing.T) {
	env := newReplayEnv(t)
	payload := childPlacedPayload(writerChild)
	payload.TreeID = testTreeUUID(2)
	appendDirect(t, env.events, EventTypeNodePlaced, payload)

	_, err := env.replay(1, 2)

	requireReplayInvariant(t, err, "tree_id "+writerTree, "tree_id "+testTreeUUID(2))
}

func TestReplayStream_RefusesAPlacementOfAnotherShape(t *testing.T) {
	env := newReplayEnv(t)
	one := 1
	payload := childPlacedPayload(writerChild)
	payload.TreeType, payload.Position = treeTypeBinary, &one
	placed := appendDirect(t, env.events, EventTypeNodePlaced, payload)

	_, err := env.replay(1, 2)

	requireReplayInvariant(t, err, "tree type unilevel", "tree type binary")
	var replay *TreeReplayError
	require.ErrorAs(t, err, &replay)
	assert.True(t, sameUUID(placed.ID, replay.FailedEventID), "replay named event %q, not %s", replay.FailedEventID, placed.ID)
}

func TestReplayStream_RefusesAnEventTypeItDoesNotReplay(t *testing.T) {
	for _, eventType := range []string{"tree.something", EventTypeNodeRemoved} {
		t.Run(eventType, func(t *testing.T) {
			env := newReplayEnv(t)
			appendDirect(t, env.events, eventType, map[string]string{"tree_id": writerTree, "user_id": writerRoot})

			_, err := env.replay(1, 2)

			requireReplayInvariant(t, err, "a tree event type", `type "`+eventType+`"`)
		})
	}
}

func TestReplayStream_ReportsTheEventAnEngineRefused(t *testing.T) {
	env := newReplayEnv(t)
	env.placeSponsoredBy(t, writerChild, writerAbsentSponsor)

	_, err := env.replay(1, 2)

	var replay *TreeReplayError
	require.ErrorAs(t, err, &replay)
	assert.Equal(t, int64(2), replay.FailedVersion)
	assert.Equal(t, int64(1), replay.ReachedVersion)
	placed := streamEvents(t, env.events, TreeStreamName(writerTree))[1]
	assert.True(t, sameUUID(placed.ID, replay.FailedEventID), "replay named event %q, not %s", replay.FailedEventID, placed.ID)
	requireStepRefusal(t, err, "SPONSOR_NOT_FOUND")
}

func TestReplayStream_ReportsARootRemovalTheEngineRefused(t *testing.T) {
	env := newReplayEnv(t)
	appendDirect(t, env.events, EventTypeNodesChanged, removalOf(writerRoot, NewChangeSet().DetachLeaf(writerRoot).Steps()...))

	_, err := env.replay(1, 2)

	var replay *TreeReplayError
	require.ErrorAs(t, err, &replay)
	assert.Equal(t, int64(2), replay.FailedVersion)
	assert.Equal(t, int64(1), replay.ReachedVersion)
	requireStepRefusal(t, err, "ROOT_CANNOT_DETACH")
}

func TestReplayStream_ReplaysAMatrixRemoval(t *testing.T) {
	events, engine, shape := removalStream(t, treeTypeMatrix)
	removal := removalIn(writerTree, treeTypeMatrix, writerChild)
	removal.Steps = NewChangeSet().DetachSubtree(writerChild, true).Steps()
	appendDirect(t, events, EventTypeNodesChanged, removal)

	res, err := replayStream(context.Background(), events, engine, writerTree, shape, 1, 3, nil)

	require.NoError(t, err)
	assert.Equal(t, int64(3), res.reached)
	assert.NotContains(t, engine.trees[writerTree].nodes, writerChild)
}

func TestEngineCalls_ConsumerAndReplayLeaveTheSameEngineState(t *testing.T) {
	env := newReplayEnv(t)
	env.place(t, writerChild)
	env.place(t, writerOther)
	appendDirect(t, env.events, EventTypeNodesChanged, removalOf(writerOther))
	stream := streamEvents(t, env.events, TreeStreamName(writerTree))

	consumed := newFakeWriterEngine()
	require.NoError(t, consumed.CreateTree(context.Background(), writerTree, treeTypeUnilevel))
	consumer := NewTreeEventConsumer(NewMemoryTreeStore(), consumed)
	for _, ev := range stream {
		require.NoError(t, deliver(context.Background(), consumer, ev), "event at version %d", ev.Version)
	}
	_, err := env.replay(1, int64(len(stream)))
	require.NoError(t, err)

	assert.Equal(t, consumed.trees[writerTree], env.engine.trees[writerTree])
}

// removalStream appends a root and one child placement in a tree of
// streamType. It returns the stream, an engine holding the created tree, and
// the stream's shape.
func removalStream(t *testing.T, streamType string) (platform.EventStore, *fakeWriterEngine, treeShape) {
	t.Helper()
	ctx := context.Background()
	events := platform.NewMemoryEventStore()
	engine := newFakeWriterEngine()
	root := RootAddedPayload{TreeID: writerTree, UserID: writerRoot, SponsorID: writerRoot,
		EnrolledAt: writeTime, TreeType: streamType}
	shape := treeShape{treeType: streamType}
	var position *int
	switch streamType {
	case treeTypeMatrix:
		width, spillover := 3, "breadth_first"
		root.MatrixWidth, root.MatrixSpillover = &width, &spillover
		shape.width, shape.spillover = width, spillover
		require.NoError(t, engine.CreateMatrixTree(ctx, writerTree, width, spillover))
		position = intPtr(0)
	case treeTypeBinary:
		require.NoError(t, engine.CreateTree(ctx, writerTree, streamType))
		position = intPtr(0)
	default:
		require.NoError(t, engine.CreateTree(ctx, writerTree, streamType))
	}
	appendDirect(t, events, EventTypeRootAdded, root)
	appendDirect(t, events, EventTypeNodePlaced, NodePlacedPayload{TreeID: writerTree, UserID: writerChild,
		ParentID: writerRoot, SponsorID: writerRoot, Position: position, TreeType: streamType, EnrolledAt: writeTime})
	return events, engine, shape
}

func TestReplayStream_RefusesANodesChangedItCannotApply(t *testing.T) {
	cases := []struct {
		name   string
		stream string
		mutate func(*NodesChangedPayload)
		want   string
	}{
		{"tree_type binary on a unilevel stream", treeTypeUnilevel, func(p *NodesChangedPayload) { p.TreeType = treeTypeBinary },
			`has tree_type "binary", and the stream records tree type unilevel`},
		{"no tree_type on a matrix stream", treeTypeMatrix, func(p *NodesChangedPayload) { p.TreeType = "" },
			`has tree_type "", and the stream records tree type matrix`},
		{"another schema", treeTypeBinary, func(p *NodesChangedPayload) { p.Schema = 2 }, "has schema 2, not 1"},
		{"no steps", treeTypeUnilevel, func(p *NodesChangedPayload) { p.Steps = nil }, "has 0 steps"},
		{"an operator move with two steps", treeTypeUnilevel, func(p *NodesChangedPayload) {
			p.Reason = ChangeReason{Kind: changeReasonOperatorMove, UserID: writerChild}
			p.Steps = NewChangeSet().Move(writerChild, writerRoot, nil).Move(writerChild, writerRoot, nil).Steps()
		}, `has reason kind "operator_move" and steps [move move], not one move`},
		{"an operator move of another user", treeTypeUnilevel, func(p *NodesChangedPayload) {
			p.Reason = ChangeReason{Kind: changeReasonOperatorMove, UserID: writerChild}
			p.Steps = NewChangeSet().Move(writerRoot, writerChild, nil).Steps()
		}, "has reason user_id " + writerChild + " and its move step moves " + writerRoot},
		{"an unknown reason kind", treeTypeUnilevel, func(p *NodesChangedPayload) { p.Reason.Kind = "promote" },
			`has reason kind "promote", which is neither "remove" nor "operator_move"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			events, engine, shape := removalStream(t, tc.stream)
			payload := removalIn(writerTree, tc.stream, writerChild)
			tc.mutate(&payload)
			removed := appendDirect(t, events, EventTypeNodesChanged, payload)

			_, err := replayStream(context.Background(), events, engine, writerTree, shape, 1, 3, nil)

			var replayErr *TreeReplayError
			require.ErrorAs(t, err, &replayErr)
			assert.Equal(t, TreeReplayStageReplay, replayErr.Stage)
			assert.Equal(t, int64(3), replayErr.FailedVersion)
			assert.ErrorContains(t, err, "event "+removed.ID+" at version 3 of type "+EventTypeNodesChanged+" failed")
			assert.ErrorContains(t, err, tc.want)
		})
	}
}

func TestReplayStream_RefusesAnIDThatIsNotCanonical(t *testing.T) {
	badSponsor := childPlacedPayload(writerChild)
	badSponsor.SponsorID = "nope"
	nilUser := childPlacedPayload(uuid.Nil.String())
	upperUser := childPlacedPayload("BBBBBBBB-BBBB-BBBB-BBBB-000000000001")
	cases := []struct {
		name      string
		eventType string
		payload   any
		want      string
	}{
		{"a placement whose sponsor is not a UUID", EventTypeNodePlaced, badSponsor,
			`node_placed in tree ` + writerTree + ` has sponsor_id "nope", which is not a canonical UUID`},
		{"a placement whose user is the nil UUID", EventTypeNodePlaced, nilUser,
			`node_placed in tree ` + writerTree + ` has the nil UUID as user_id`},
		{"a placement whose user is uppercase", EventTypeNodePlaced, upperUser,
			`node_placed in tree ` + writerTree + ` has user_id "BBBBBBBB-BBBB-BBBB-BBBB-000000000001", which is not a canonical UUID`},
		{"a removal whose user is empty", EventTypeNodesChanged, removalOf(""),
			`nodes_changed step 0 (detach_leaf) in tree ` + writerTree + ` has user_id "", which is not a canonical UUID`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			events := platform.NewMemoryEventStore()
			appendDirect(t, events, EventTypeRootAdded, RootAddedPayload{
				TreeID: writerTree, UserID: writerRoot, SponsorID: writerRoot, EnrolledAt: writeTime, TreeType: treeTypeUnilevel,
			})
			bad := appendDirect(t, events, c.eventType, c.payload)
			engine := &stubMutator{}

			_, err := replayStream(context.Background(), events, engine, writerTree, unilevelShape, 1, 2, nil)

			var replay *TreeReplayError
			require.ErrorAs(t, err, &replay)
			assert.Equal(t, TreeReplayStageReplay, replay.Stage)
			assert.Equal(t, int64(2), replay.FailedVersion)
			assert.True(t, sameUUID(bad.ID, replay.FailedEventID), "replay named event %q, not %s", replay.FailedEventID, bad.ID)
			assert.EqualError(t, replay.Err, c.want)
			assert.Equal(t, []string{writerRoot}, engine.roots)
			assert.Equal(t, 1, engine.totalCalls(), "engine calls beyond the root's placement")
		})
	}
}

func TestReplayStream_RefusesARootWhoseSponsorIsNotCanonical(t *testing.T) {
	events := platform.NewMemoryEventStore()
	bad := appendDirect(t, events, EventTypeRootAdded, RootAddedPayload{
		TreeID: writerTree, UserID: writerRoot, SponsorID: "", EnrolledAt: writeTime, TreeType: treeTypeUnilevel,
	})
	engine := &stubMutator{}

	_, err := replayStream(context.Background(), events, engine, writerTree, unilevelShape, 1, 1, nil)

	var replay *TreeReplayError
	require.ErrorAs(t, err, &replay)
	assert.Equal(t, TreeReplayStageReplay, replay.Stage)
	assert.Equal(t, int64(1), replay.FailedVersion)
	assert.True(t, sameUUID(bad.ID, replay.FailedEventID), "replay named event %q, not %s", replay.FailedEventID, bad.ID)
	assert.EqualError(t, replay.Err, `root_added in tree `+writerTree+` has sponsor_id "", which is not a canonical UUID`)
	assert.Zero(t, engine.totalCalls())
}

func TestReplayStream_AppliesARootWhoseSponsorIsTheNilUUID(t *testing.T) {
	events := platform.NewMemoryEventStore()
	appendDirect(t, events, EventTypeRootAdded, RootAddedPayload{
		TreeID: writerTree, UserID: writerRoot, SponsorID: uuid.Nil.String(), EnrolledAt: writeTime, TreeType: treeTypeUnilevel,
	})
	engine := &stubMutator{}

	res, err := replayStream(context.Background(), events, engine, writerTree, unilevelShape, 1, 1, nil)

	require.NoError(t, err)
	assert.Equal(t, replayResult{reached: 1, root: writerRoot}, res)
	assert.Equal(t, []string{writerRoot}, engine.roots)
}
