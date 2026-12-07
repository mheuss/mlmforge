package networkengine

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// placeUnilevel places user under parent with sponsor through w, enrolled at
// writeTime plus after.
func placeUnilevel(t *testing.T, w *TreeWriter, tree, user, parent, sponsor string, after time.Duration) {
	t.Helper()
	res, err := w.Place(context.Background(), PlaceRequest{TreeID: tree, UserID: user, ParentID: parent,
		SponsorID: sponsor, EnrolledAt: writeTime.Add(after)})
	require.NoError(t, err, "placing %s", user)
	require.NoError(t, res.ProjectionErr, "projecting %s", user)
}

// unilevelWriterOver builds a TreeWriter over engine, the Postgres stores and a
// Postgres lock.
func (it *writerIntegration) unilevelWriterOver(engine TreeRebuilder) *TreeWriter {
	return NewTreeWriter(it.events, it.store, it.snapshots, engine, NewPostgresTreeLocker(it.dsn))
}

// loadUnilevel loads tree from Postgres into engine.
func (it *writerIntegration) loadUnilevel(t *testing.T, engine TreeRebuilder, tree string) LoadResult {
	t.Helper()
	loaded, err := it.unilevelWriterOver(engine).Load(context.Background(),
		LoadRequest{TreeID: tree, TreeType: treeTypeUnilevel})
	require.NoError(t, err)
	require.NoError(t, loaded.ReleaseErr)
	assert.Empty(t, loaded.Warnings)
	return loaded
}

func TestTreeWriter_AUnilevelPlacementReloadsAsTheSameTree(t *testing.T) {
	it := newWriterIntegration(t)
	tree := testTreeUUID(12391)
	root, a, b, c := testUserUUID(1), testUserUUID(2), testUserUUID(3), testUserUUID(4)
	it.addUnilevelRoot(t, tree, root)
	placeUnilevel(t, it.writer(t), tree, a, root, root, time.Hour)
	placeUnilevel(t, it.writer(t), tree, b, a, root, 2*time.Hour)
	writing := it.engine(t)
	placeUnilevel(t, it.unilevelWriterOver(writing), tree, c, a, a, 3*time.Hour)

	reloaded := it.engine(t)
	loaded := it.loadUnilevel(t, reloaded, tree)

	assert.Equal(t, 4, loaded.Nodes)
	requireSameTree(t, writing, reloaded, tree, root, treeTypeUnilevel)
	requireNode(t, reloaded, tree, root, treeTypeUnilevel,
		restoredNode{Depth: 0, EnrolledAt: writeTime.Unix()})
	requireNode(t, reloaded, tree, a, treeTypeUnilevel,
		restoredNode{Parent: ptr(root), Sponsor: ptr(root), Depth: 1, EnrolledAt: writeTime.Add(time.Hour).Unix()})
	requireNode(t, reloaded, tree, b, treeTypeUnilevel,
		restoredNode{Parent: ptr(a), Sponsor: ptr(root), Depth: 2, EnrolledAt: writeTime.Add(2 * time.Hour).Unix()})
	requireNode(t, reloaded, tree, c, treeTypeUnilevel,
		restoredNode{Parent: ptr(a), Sponsor: ptr(a), Depth: 2, EnrolledAt: writeTime.Add(3 * time.Hour).Unix()})
}
