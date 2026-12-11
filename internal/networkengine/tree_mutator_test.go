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
	created       []string
	matrixCreated []matrixCreate
	roots         []string
	nodes         []string
	// applied counts the ApplyChange calls.
	applied int
}

// Compile-time check: stubMutator must satisfy TreeEngine, which embeds
// TreeMutator.
var _ TreeEngine = (*stubMutator)(nil)

// GetPosition reports that the stub holds no position.
func (s *stubMutator) GetPosition(_ context.Context, _, userID string) (*EnginePosition, error) {
	return nil, fmt.Errorf("stubMutator has no position for %s", userID)
}

// ApplyChange records the steps' users and reports each placed user at depth 1.
func (s *stubMutator) ApplyChange(_ context.Context, _ string, steps []ChangeStep, _ string) (ApplyChangeResult, error) {
	s.applied++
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
	return r, nil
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
	return nil
}

func (s *stubMutator) CreateMatrixTree(_ context.Context, structure string, width int, spillover string) error {
	s.matrixCreated = append(s.matrixCreated, matrixCreate{structure: structure, width: width, spillover: spillover})
	return nil
}

// totalCalls counts the create and apply calls the stub received.
func (s *stubMutator) totalCalls() int {
	return len(s.created) + len(s.matrixCreated) + s.applied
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
