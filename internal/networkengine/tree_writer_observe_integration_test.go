package networkengine

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// failingAddEngine refuses every placement and passes every other call through.
type failingAddEngine struct {
	TreeRebuilder
}

func (e failingAddEngine) ApplyChange(ctx context.Context, structure string, steps []ChangeStep, eventID string) (ApplyChangeResult, error) {
	if steps[0].Kind == StepPlace {
		return ApplyChangeResult{}, errors.New("failingAddEngine: placement refused")
	}
	return e.TreeRebuilder.ApplyChange(ctx, structure, steps, eventID)
}

func TestTreeWriter_ObservesTheStoreBehindWhenTheEngineRefusesThePlacement(t *testing.T) {
	it := newWriterIntegration(t)
	ctx := context.Background()
	tree, root, child := testTreeUUID(320), testUserUUID(1), testUserUUID(2)
	it.addUnilevelRoot(t, tree, root)
	w := NewTreeWriter(it.events, it.store, it.snapshots, failingAddEngine{TreeRebuilder: it.engine(t)},
		NewPostgresTreeLocker(it.dsn))

	res, err := w.Place(ctx, PlaceRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: child, ParentID: root, SponsorID: root, EnrolledAt: writeTime})

	require.NoError(t, err)
	require.ErrorContains(t, res.ProjectionErr, "failingAddEngine: placement refused")
	assert.Equal(t, &ProjectionObservation{Version: 1, Found: true}, res.Observed)
	row, err := it.store.GetNodeIncludingRemoved(ctx, tree, child)
	require.NoError(t, err)
	assert.Nil(t, row)
}
