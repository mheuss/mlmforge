package networkengine

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDiffTreeStates_ReportsEachDifference(t *testing.T) {
	base := func() treeState {
		return treeState{
			Nodes: map[string]restoredNode{
				"r": {Depth: 0, EnrolledAt: 100},
				"a": {Parent: ptr("r"), Sponsor: ptr("r"), Depth: 1, Slot: intPtr(0), EnrolledAt: 200},
			},
		}
	}
	editNode := func(s *treeState, user string, edit func(*restoredNode)) {
		n := s.Nodes[user]
		edit(&n)
		s.Nodes[user] = n
	}
	cases := []struct {
		name string
		edit func(got *treeState)
		want []string
	}{
		{"identical", func(*treeState) {}, nil},
		{"extra user", func(s *treeState) {
			s.Nodes["x"] = restoredNode{Parent: ptr("r"), Sponsor: ptr("r"), Depth: 1, EnrolledAt: 400}
		}, []string{"user x: missing from want, in got"}},
		{"missing user", func(s *treeState) { delete(s.Nodes, "a") },
			[]string{"user a: in want, missing from got"}},
		{"changed parent", func(s *treeState) { editNode(s, "a", func(n *restoredNode) { n.Parent = ptr("x") }) },
			[]string{"user a: parent want r, got x"}},
		{"changed sponsor", func(s *treeState) { editNode(s, "a", func(n *restoredNode) { n.Sponsor = nil }) },
			[]string{"user a: sponsor want r, got none"}},
		{"changed depth", func(s *treeState) { editNode(s, "a", func(n *restoredNode) { n.Depth = 2 }) },
			[]string{"user a: depth want 1, got 2"}},
		{"changed slot", func(s *treeState) { editNode(s, "a", func(n *restoredNode) { n.Slot = intPtr(1) }) },
			[]string{"user a: slot want 0, got 1"}},
		{"slot on one side only", func(s *treeState) { editNode(s, "a", func(n *restoredNode) { n.Slot = nil }) },
			[]string{"user a: slot want 0, got none"}},
		{"changed enrolled_at", func(s *treeState) { editNode(s, "a", func(n *restoredNode) { n.EnrolledAt = 201 }) },
			[]string{"user a: enrolled_at want 200, got 201"}},
		{"two differences in a set order", func(s *treeState) {
			s.Nodes["x"] = restoredNode{Parent: ptr("r"), Sponsor: ptr("r"), Depth: 1, EnrolledAt: 400}
			editNode(s, "a", func(n *restoredNode) { n.EnrolledAt = 201 })
		}, []string{"user a: enrolled_at want 200, got 201", "user x: missing from want, in got"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want, got := base(), base()
			tc.edit(&got)
			assert.Equal(t, tc.want, diffTreeStates(want, got))
		})
	}
}

func TestReadTreeState_ReadsEachFieldTheWorkerHolds(t *testing.T) {
	worker := findWorkerBinary(t)
	ctx := context.Background()
	start := func(t *testing.T) *EngineClient {
		t.Helper()
		engine, err := NewEngineClient(ctx, worker)
		require.NoError(t, err)
		t.Cleanup(func() { _ = engine.Stop() })
		return engine
	}
	root, a, b := testUserUUID(1), testUserUUID(2), testUserUUID(3)

	t.Run("unilevel", func(t *testing.T) {
		engine := start(t)
		tree := testTreeUUID(12394)
		require.NoError(t, engine.CreateTree(ctx, tree, treeTypeUnilevel))
		require.NoError(t, seedRoot(ctx, engine, tree, root, 100))
		require.NoError(t, seedNode(ctx, engine, tree, a, root, root, 200))
		require.NoError(t, seedNode(ctx, engine, tree, b, a, root, 300))

		got, err := readTreeState(ctx, engine, tree, root, treeTypeUnilevel)

		require.NoError(t, err)
		assert.Equal(t, treeState{Nodes: map[string]restoredNode{
			root: {Depth: 0, EnrolledAt: 100},
			a:    {Parent: ptr(root), Sponsor: ptr(root), Depth: 1, EnrolledAt: 200},
			b:    {Parent: ptr(a), Sponsor: ptr(root), Depth: 2, EnrolledAt: 300},
		}}, got)
	})

	t.Run("binary", func(t *testing.T) {
		engine := start(t)
		tree := testTreeUUID(12397)
		require.NoError(t, engine.CreateTree(ctx, tree, treeTypeBinary))
		require.NoError(t, seedRoot(ctx, engine, tree, root, 100))
		require.NoError(t, seedNodeAt(ctx, engine, tree, a, root, root, 1, 200))

		got, err := readTreeState(ctx, engine, tree, root, treeTypeBinary)

		require.NoError(t, err)
		assert.Equal(t, treeState{Nodes: map[string]restoredNode{
			root: {Depth: 0, Slot: intPtr(0), EnrolledAt: 100},
			a:    {Parent: ptr(root), Sponsor: ptr(root), Depth: 1, Slot: intPtr(1), EnrolledAt: 200},
		}}, got)
	})

	t.Run("matrix", func(t *testing.T) {
		engine := start(t)
		tree := testTreeUUID(12395)
		require.NoError(t, engine.CreateMatrixTree(ctx, tree, 2, "breadth_first"))
		require.NoError(t, seedRoot(ctx, engine, tree, root, 100))
		require.NoError(t, seedNodeAt(ctx, engine, tree, a, root, root, 1, 200))

		got, err := readTreeState(ctx, engine, tree, root, treeTypeMatrix)

		require.NoError(t, err)
		assert.Equal(t, treeState{
			Nodes: map[string]restoredNode{
				root: {Depth: 0, Slot: intPtr(0), EnrolledAt: 100},
				a:    {Parent: ptr(root), Sponsor: ptr(root), Depth: 1, Slot: intPtr(1), EnrolledAt: 200},
			},
		}, got)
	})
}

func TestRequireSameTree_PassesOnTwoEnginesHoldingOneTree(t *testing.T) {
	worker := findWorkerBinary(t)
	ctx := context.Background()
	tree := testTreeUUID(12396)
	root, a, b, never := testUserUUID(1), testUserUUID(2), testUserUUID(3), testUserUUID(9)
	build := func(t *testing.T) *EngineClient {
		t.Helper()
		engine, err := NewEngineClient(ctx, worker)
		require.NoError(t, err)
		t.Cleanup(func() { _ = engine.Stop() })
		require.NoError(t, engine.CreateTree(ctx, tree, treeTypeUnilevel))
		require.NoError(t, seedRoot(ctx, engine, tree, root, 100))
		require.NoError(t, seedNode(ctx, engine, tree, a, root, root, 200))
		require.NoError(t, seedNode(ctx, engine, tree, b, a, root, 300))
		return engine
	}
	first, second := build(t), build(t)

	requireSameTree(t, first, second, tree, root, treeTypeUnilevel)
	requireNode(t, second, tree, b, treeTypeUnilevel,
		restoredNode{Parent: ptr(a), Sponsor: ptr(root), Depth: 2, EnrolledAt: 300})
	requireAbsent(t, second, tree, never)
}

// failureRecorder stands in for a test, and keeps its failures instead of reporting them.
type failureRecorder struct {
	messages []string
	failed   bool
}

func (r *failureRecorder) Helper() {}

func (r *failureRecorder) Errorf(format string, args ...any) {
	r.messages = append(r.messages, fmt.Sprintf(format, args...))
}

func (r *failureRecorder) FailNow() { r.failed = true }

func TestRequireSameTree_FailsWhenTheTwoEnginesDiffer(t *testing.T) {
	worker := findWorkerBinary(t)
	ctx := context.Background()
	tree := testTreeUUID(12398)
	root, a, extra := testUserUUID(1), testUserUUID(2), testUserUUID(3)
	build := func(t *testing.T, aEnrolledAt int64) *EngineClient {
		t.Helper()
		engine, err := NewEngineClient(ctx, worker)
		require.NoError(t, err)
		t.Cleanup(func() { _ = engine.Stop() })
		require.NoError(t, engine.CreateTree(ctx, tree, treeTypeUnilevel))
		require.NoError(t, seedRoot(ctx, engine, tree, root, 100))
		require.NoError(t, seedNode(ctx, engine, tree, a, root, root, aEnrolledAt))
		return engine
	}
	want, got := build(t, 200), build(t, 201)
	require.NoError(t, seedNode(ctx, got, tree, extra, a, root, 300))
	recorder := &failureRecorder{}

	requireSameTree(recorder, want, got, tree, root, treeTypeUnilevel)

	require.True(t, recorder.failed, "requireSameTree did not fail; messages: %v", recorder.messages)
	require.Len(t, recorder.messages, 1)
	assert.Contains(t, recorder.messages[0], "user "+a+": enrolled_at want 200, got 201")
	assert.Contains(t, recorder.messages[0], "user "+extra+": missing from want, in got")
}

func TestRequireSameTree_RefusesAMisusedCall(t *testing.T) {
	worker := findWorkerBinary(t)
	ctx := context.Background()
	tree := testTreeUUID(12399)
	root, a := testUserUUID(1), testUserUUID(2)
	build := func(t *testing.T) *EngineClient {
		t.Helper()
		engine, err := NewEngineClient(ctx, worker)
		require.NoError(t, err)
		t.Cleanup(func() { _ = engine.Stop() })
		require.NoError(t, engine.CreateTree(ctx, tree, treeTypeUnilevel))
		require.NoError(t, seedRoot(ctx, engine, tree, root, 100))
		require.NoError(t, seedNode(ctx, engine, tree, a, root, root, 200))
		return engine
	}
	first, second := build(t), build(t)

	t.Run("the same engine on both sides", func(t *testing.T) {
		recorder := &failureRecorder{}

		requireSameTree(recorder, first, first, tree, root, treeTypeUnilevel)

		require.True(t, recorder.failed, "requireSameTree did not fail; messages: %v", recorder.messages)
		require.Len(t, recorder.messages, 1)
		assert.Contains(t, recorder.messages[0], "want and got are the same engine")
	})

	t.Run("a root that has a parent", func(t *testing.T) {
		recorder := &failureRecorder{}

		requireSameTree(recorder, first, second, tree, a, treeTypeUnilevel)

		require.True(t, recorder.failed, "requireSameTree did not fail; messages: %v", recorder.messages)
		require.Len(t, recorder.messages, 1)
		assert.Contains(t, recorder.messages[0], "has a parent, so it is not the root")
	})
}
