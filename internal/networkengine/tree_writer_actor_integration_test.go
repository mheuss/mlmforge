package networkengine

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTreeWriter_ATreeLoadsTheSameWithItsMetadataAndWithout(t *testing.T) {
	it := newWriterIntegration(t)
	ctx := context.Background()
	tree := testTreeUUID(1311)
	it.matrixBuild(t, tree)
	it.matrixRemove(t, it.engine(t), NewMemorySnapshotStore(), tree, PruningHoldingTank)
	downline := func() []EngineNode {
		engine := it.engine(t)
		it.matrixLoad(t, engine, NewMemorySnapshotStore(), tree)
		nodes, err := engine.GetDownline(ctx, tree, matrixRoot, 0)
		require.NoError(t, err)
		return nodes
	}
	with := downline()
	require.NotEmpty(t, with)

	cleared, err := it.pool.Exec(ctx, `UPDATE events SET metadata = NULL WHERE stream = $1 AND metadata IS NOT NULL`,
		TreeStreamName(tree))
	require.NoError(t, err)
	require.Equal(t, int64(matrixFixtureVersion+1), cleared.RowsAffected(), "events that held metadata")

	assert.Equal(t, with, downline())
	res, err := it.matrixWriterOver(it.engine(t), NewMemorySnapshotStore()).
		PlaceFromTank(ctx, PlaceFromTankRequest{TreeID: tree, UserID: matrixA, Actor: testActor})
	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
}
