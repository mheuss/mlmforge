package networkengine

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// removalStub answers RemoveNode and RemoveMatrixNode with fixed results and
// records each call.
type removalStub struct {
	TreeMutator
	moved  []Responsored
	matrix *MatrixRemovalResult
	calls  []string
}

func (s *removalStub) RemoveNode(_ context.Context, structure, userID string) ([]Responsored, error) {
	s.calls = append(s.calls, "remove_node "+structure+" "+userID)
	return s.moved, nil
}

func (s *removalStub) RemoveMatrixNode(_ context.Context, structure, userID string, mode PruningMode) (*MatrixRemovalResult, error) {
	s.calls = append(s.calls, "remove_matrix_node "+structure+" "+userID+" "+string(mode))
	return s.matrix, nil
}

func TestNodePlacedCall_SendsAMatrixPlacementAsAPlaceStep(t *testing.T) {
	engine := newFakeWriterEngine()
	require.NoError(t, engine.CreateMatrixTree(context.Background(), writerTree, 3, "breadth_first"))
	require.NoError(t, engine.AddRoot(context.Background(), writerTree, writerRoot, writeTime.Unix()))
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
	require.NoError(t, engine.AddRoot(context.Background(), writerTree, writerRoot, writeTime.Unix()))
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

func TestNodeRemovedCall_RefusesAMatrixPayloadWithNoMode(t *testing.T) {
	p := NodeRemovedPayload{TreeID: writerTree, UserID: writerChild, RemovedAt: writeTime}

	_, err := nodeRemovedCall(p, treeTypeMatrix)

	require.EqualError(t, err, "node_removed for "+writerChild+" in tree "+writerTree+
		": the caller names the tree matrix, and the payload carries no pruning mode")
}

func TestNodeRemovedCall_ReturnsTheRecruitsRemoveNodeMoved(t *testing.T) {
	stub := &removalStub{moved: []Responsored{{UserID: writerOther, NewSponsorID: writerRoot}}}
	p := NodeRemovedPayload{TreeID: writerTree, UserID: writerChild, RemovedAt: writeTime}

	call, err := nodeRemovedCall(p, "")
	require.NoError(t, err)
	out, err := call.apply(context.Background(), stub)

	require.NoError(t, err)
	assert.Equal(t, "remove_node", call.op)
	assert.Equal(t, []string{"remove_node " + writerTree + " " + writerChild}, stub.calls)
	assert.Equal(t, stub.moved, out.responsored)
	assert.Equal(t, []string{writerChild}, out.removed)
}

func TestNodeRemovedCall_SendsAPromoteEarliestRemovalThroughRemoveMatrixNode(t *testing.T) {
	stub := &removalStub{matrix: &MatrixRemovalResult{
		Removed:     writerChild,
		Relocated:   []Relocation{{UserID: writerOther, ParentID: writerRoot, Position: 0, Depth: 1}},
		Responsored: []Responsored{{UserID: writerOther, NewSponsorID: writerRoot}},
		MovedToTank: []string{},
	}}
	p := NodeRemovedPayload{TreeID: writerTree, UserID: writerChild, RemovedAt: writeTime,
		TreeType: treeTypeMatrix, PruningMode: PruningPromoteEarliest}

	call, err := nodeRemovedCall(p, treeTypeMatrix)
	require.NoError(t, err)
	out, err := call.apply(context.Background(), stub)

	require.NoError(t, err)
	assert.Equal(t, "remove_node", call.op)
	assert.Equal(t, []string{"remove_matrix_node " + writerTree + " " + writerChild + " promote_earliest"}, stub.calls)
	assert.Equal(t, engineOutcome{
		responsored: stub.matrix.Responsored,
		relocated:   []RelocatedNode{{UserID: writerOther, ParentID: writerRoot, Position: intPtr(0), Depth: 1}},
		removed:     []string{writerChild},
	}, out)
}

func TestNodeRemovedCall_ReportsAHoldingTankRemovalsWholeSetAsRemoved(t *testing.T) {
	stub := &removalStub{matrix: &MatrixRemovalResult{
		Removed:     writerChild,
		MovedToTank: []string{writerOther, writerChild},
		Relocated:   []Relocation{},
		Responsored: []Responsored{},
	}}
	p := NodeRemovedPayload{TreeID: writerTree, UserID: writerChild, RemovedAt: writeTime,
		TreeType: treeTypeMatrix, PruningMode: PruningHoldingTank}

	call, err := nodeRemovedCall(p, treeTypeMatrix)
	require.NoError(t, err)
	out, err := call.apply(context.Background(), stub)

	require.NoError(t, err)
	assert.Equal(t, []string{"remove_matrix_node " + writerTree + " " + writerChild + " holding_tank"}, stub.calls)
	assert.Equal(t, engineOutcome{
		responsored: stub.matrix.Responsored,
		removed:     []string{writerOther, writerChild},
	}, out)
}

func TestTreeConsumer_ARemovalStillLandsTheRecruitsTheEngineMoved(t *testing.T) {
	store := NewMemoryTreeStore()
	transport := newRecordingTransport()
	transport.response = json.RawMessage(`{"removed":true,"responsored":[{"user_id":"` + userRecruit + `","new_sponsor_id":"` + userRoot + `"}]}`)
	consumer := NewTreeEventConsumer(store, newEngineClientWithTransport(transport))
	ctx := context.Background()
	require.NoError(t, store.insertNode(ctx, makeNode(consumerTree, userRoot, 0, nil, ptr(userRoot), nil)))
	require.NoError(t, store.insertNode(ctx, makeNode(consumerTree, userLeaf, 1, ptr(userRoot), ptr(userRoot), nil)))
	require.NoError(t, store.insertNode(ctx, makeNode(consumerTree, userRecruit, 1, ptr(userRoot), ptr(userLeaf), nil)))

	err := deliver(ctx, consumer, makeEvent(EventTypeNodeRemoved, NodeRemovedPayload{
		TreeID: consumerTree, UserID: userLeaf, RemovedAt: time.Now(),
	}))

	require.NoError(t, err)
	recruit, err := store.GetNode(ctx, consumerTree, userRecruit)
	require.NoError(t, err)
	require.NotNil(t, recruit)
	require.NotNil(t, recruit.SponsorID)
	assert.Equal(t, userRoot, *recruit.SponsorID)
}
