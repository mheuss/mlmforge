package networkengine

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTreeWriter_TheEngineRefusesToMoveTheRoot(t *testing.T) {
	it := newWriterIntegration(t)
	for name, tc := range map[string]struct {
		tree    string
		sponsor string
	}{
		"sponsored by itself":             {testTreeUUID(12557), writerRoot},
		"sponsored from outside the tree": {testTreeUUID(12558), testUserUUID(99)},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			res, err := it.writer(t).AddRoot(ctx, AddRootRequest{
				TreeID: tc.tree, UserID: writerRoot, SponsorID: tc.sponsor, TreeType: treeTypeUnilevel, EnrolledAt: writeTime,
			})
			require.NoError(t, err)
			require.NoError(t, res.ProjectionErr)
			place := placeRequest(writerChild, nil)
			place.TreeID = tc.tree
			res, err = it.writer(t).Place(ctx, place)
			require.NoError(t, err)
			require.NoError(t, res.ProjectionErr)
			before := streamEvents(t, it.events, TreeStreamName(tc.tree))

			_, err = it.writer(t).Move(ctx, MoveRequest{TreeID: tc.tree, UserID: writerRoot, ParentID: writerChild, MovedAt: writeTime})

			require.Error(t, err)
			assert.Equal(t, engineCodeChangeStepRefused, engineCodeOf(err))
			assert.ErrorContains(t, err, "step 0 (move) refused: ROOT_CANNOT_MOVE")
			assert.Len(t, streamEvents(t, it.events, TreeStreamName(tc.tree)), len(before))
		})
	}
}
