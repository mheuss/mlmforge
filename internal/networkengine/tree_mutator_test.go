package networkengine

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stubMutator is a minimal TreeEngine that records what was called.
// It is not *EngineClient, verifying the interface indirection works.
type stubMutator struct {
	position      *EnginePosition
	created       []string
	matrixCreated []matrixCreate
	roots         []string
	nodes         []string
	failWith      error
}

// Compile-time check: stubMutator must satisfy TreeEngine, which embeds
// TreeMutator.
var _ TreeEngine = (*stubMutator)(nil)

// GetPosition answers from the configured position, or reports that the test
// did not set one. Returning a zero value instead would let a reconcile test
// pass while comparing against a position the engine never held.
func (s *stubMutator) GetPosition(_ context.Context, _, userID string) (*EnginePosition, error) {
	if s.position != nil && s.position.UserID == userID {
		return s.position, nil
	}
	return nil, fmt.Errorf("stubMutator has no position for %s", userID)
}

// ApplyChange records the steps' users and reports each placed user at depth 1.
func (s *stubMutator) ApplyChange(_ context.Context, _ string, steps []ChangeStep, _ string) (ApplyChangeResult, error) {
	var r ApplyChangeResult
	for _, step := range steps {
		if step.Kind == StepPlaceRoot {
			s.roots = append(s.roots, step.UserID)
		}
		if step.Kind == StepPlace {
			s.nodes = append(s.nodes, step.UserID)
			r.Moved = append(r.Moved, MovedNode{UserID: step.UserID, ParentID: *step.ParentID, Position: step.Position, Depth: 1})
		}
	}
	return r, s.failWith
}

// matrixCreate records the params of a CreateMatrixTree call so tests can
// assert that width and spillover were threaded through, not dropped.
type matrixCreate struct {
	structure string
	width     int
	spillover string
}

func (s *stubMutator) CreateTree(_ context.Context, structure, _ string) error {
	s.created = append(s.created, structure)
	return s.failWith
}

func (s *stubMutator) CreateMatrixTree(_ context.Context, structure string, width int, spillover string) error {
	s.matrixCreated = append(s.matrixCreated, matrixCreate{structure: structure, width: width, spillover: spillover})
	return s.failWith
}

// totalCalls counts every engine call the stub recorded. Preflight tests assert
// this is zero: the guarantee is that a rejected tree never reaches the engine,
// and counting one method at a time would miss a leak through another.
//
// Every method records before consulting failWith, so a call that the stub
// then fails still counts. Recording after the guard would let a test that
// sets failWith assert zero calls and pass vacuously — on the one assertion
// the whole atomicity guarantee rests on.
func (s *stubMutator) totalCalls() int {
	return len(s.created) + len(s.matrixCreated) + len(s.roots) + len(s.nodes)
}

// TestTreeMutator_ConsumerAcceptsInterface verifies that TreeEventConsumer
// accepts any TreeEngine, not just *EngineClient.
func TestTreeMutator_ConsumerAcceptsInterface(t *testing.T) {
	store := NewMemoryTreeStore()
	mutator := &stubMutator{}
	consumer := NewTreeEventConsumer(store, mutator)

	payload := RootAddedPayload{
		TreeID:     consumerTree,
		UserID:     userRoot,
		SponsorID:  userRoot,
		EnrolledAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	event := makeEvent(EventTypeRootAdded, payload)

	err := deliver(context.Background(), consumer, event)
	require.NoError(t, err)

	assert.Equal(t, []string{userRoot}, mutator.roots)
	assert.Empty(t, mutator.nodes)
	assert.Empty(t, mutator.created)
}
