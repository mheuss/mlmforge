package networkengine

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNodePlacedCall_SendsAMatrixPlacementAsAPlaceStep(t *testing.T) {
	engine := newFakeWriterEngine()
	require.NoError(t, engine.CreateMatrixTree(context.Background(), writerTree, 3, "breadth_first"))
	require.NoError(t, seedRoot(context.Background(), engine, writerTree, writerRoot, writeTime.Unix()))
	engine.appliedSteps = nil
	two := 2
	p := NodePlacedPayload{TreeID: writerTree, UserID: writerChild, ParentID: writerRoot, SponsorID: writerRoot,
		Position: &two, TreeType: treeTypeMatrix, EnrolledAt: writeTime}

	call := nodePlacedCall(p, testNodeUUID(1))
	out, err := call.apply(context.Background(), engine)

	require.NoError(t, err)
	assert.Equal(t, []RelocatedNode{{UserID: writerChild, ParentID: writerRoot, Position: p.Position, Depth: 1}}, out.relocated)
	assert.Equal(t, "apply_change", call.op)
	assert.Equal(t, [][]ChangeStep{placedSteps(p)}, engine.appliedSteps)
}

func TestNodePlacedCall_SendsABinaryPlacementAsAPlaceStep(t *testing.T) {
	engine := newFakeWriterEngine()
	require.NoError(t, engine.CreateTree(context.Background(), writerTree, treeTypeBinary))
	require.NoError(t, seedRoot(context.Background(), engine, writerTree, writerRoot, writeTime.Unix()))
	engine.appliedSteps = nil
	one := 1
	p := NodePlacedPayload{TreeID: writerTree, UserID: writerChild, ParentID: writerRoot, SponsorID: writerRoot,
		Position: &one, TreeType: treeTypeBinary, EnrolledAt: writeTime}

	call := nodePlacedCall(p, testNodeUUID(1))
	out, err := call.apply(context.Background(), engine)

	require.NoError(t, err)
	assert.Equal(t, []RelocatedNode{{UserID: writerChild, ParentID: writerRoot, Position: p.Position, Depth: 1}}, out.relocated)
	assert.Equal(t, "apply_change", call.op)
	assert.Equal(t, [][]ChangeStep{placedSteps(p)}, engine.appliedSteps)
}

func TestChangeOutcome_ReportsEachListTheResultAndTheStepsCarry(t *testing.T) {
	left, kept, sponsored, moved := testUserUUID(61), testUserUUID(62), testUserUUID(63), testUserUUID(64)
	steps := NewChangeSet().
		DetachSubtree(left, true).
		DetachSubtree(kept, false).
		SetSponsor(sponsored, writerOther).
		SetSponsor(sponsored, writerRoot).
		SetSponsor(left, writerRoot).
		Move(moved, writerRoot, intPtr(1)).Steps()

	out := changeOutcome(steps, ApplyChangeResult{
		Tombstoned: []string{left, kept},
		Moved:      []MovedNode{{UserID: moved, ParentID: writerRoot, Position: intPtr(1), Depth: 1}},
		DetachedSubtrees: []DetachedSubtree{
			{StepIndex: 0, ToTank: true, Members: []DetachedMember{{UserID: left, SponsorID: &writerRoot, EnrolledAt: 7}}},
			{StepIndex: 1, ToTank: false, Members: []DetachedMember{{UserID: kept, EnrolledAt: 8}}},
		},
	})

	assert.Equal(t, engineOutcome{
		responsored: []Responsored{{UserID: sponsored, NewSponsorID: writerRoot}},
		relocated:   []RelocatedNode{{UserID: moved, ParentID: writerRoot, Position: intPtr(1), Depth: 1}},
		removed:     []string{left, kept},
		tanked:      []TankedUser{{UserID: left, SponsorID: &writerRoot, EnrolledAt: time.Unix(7, 0).UTC()}},
	}, out)
}

func TestTreeConsumer_ARemovalStillLandsTheRecruitsTheEngineMoved(t *testing.T) {
	store := NewMemoryTreeStore()
	transport := newRecordingTransport()
	consumer := NewTreeEventConsumer(store, newEngineClientWithTransport(transport))
	ctx := context.Background()
	require.NoError(t, store.insertNode(ctx, makeNode(consumerTree, userRoot, 0, nil, ptr(userRoot), nil)))
	require.NoError(t, store.insertNode(ctx, makeNode(consumerTree, userLeaf, 1, ptr(userRoot), ptr(userRoot), nil)))
	require.NoError(t, store.insertNode(ctx, makeNode(consumerTree, userRecruit, 1, ptr(userRoot), ptr(userLeaf), nil)))

	err := deliver(ctx, consumer, makeEvent(EventTypeNodesChanged,
		removalIn(consumerTree, treeTypeUnilevel, userLeaf, NewChangeSet().SetSponsor(userRecruit, userRoot).Steps()...)))

	require.NoError(t, err)
	recruit, err := store.GetNode(ctx, consumerTree, userRecruit)
	require.NoError(t, err)
	require.NotNil(t, recruit)
	require.NotNil(t, recruit.SponsorID)
	assert.Equal(t, userRoot, *recruit.SponsorID)
}
