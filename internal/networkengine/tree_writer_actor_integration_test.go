package networkengine

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTreeWriter_ATreeLoadsTheSameWithItsMetadataAndWithout(t *testing.T) {
	it := newWriterIntegration(t)
	ctx := context.Background()
	tree := testTreeUUID(1311)
	it.matrixBuild(t, tree)
	it.matrixRemove(t, it.engine(t), NewMemorySnapshotStore(), tree, PruningHoldingTank)
	with, without := it.engine(t), it.engine(t)
	it.matrixLoad(t, with, NewMemorySnapshotStore(), tree)

	cleared, err := it.pool.Exec(ctx, `UPDATE events SET metadata = NULL WHERE stream = $1 AND metadata IS NOT NULL`,
		TreeStreamName(tree))
	require.NoError(t, err)
	require.Equal(t, int64(matrixFixtureVersion+1), cleared.RowsAffected(), "events that held metadata")

	it.matrixLoad(t, without, NewMemorySnapshotStore(), tree)
	requireSameTree(t, with, without, tree, matrixRoot, treeTypeMatrix)
	it.matrixFromTank(t, it.engine(t), tree, matrixA, "", nil, false, matrixFixtureVersion+2)
}
