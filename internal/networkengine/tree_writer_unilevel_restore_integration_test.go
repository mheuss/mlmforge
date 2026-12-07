package networkengine

import (
	"context"
	"maps"
	"slices"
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
	require.NoError(t, res.ReleaseErr, "unlocking after %s", user)
	assert.Empty(t, res.Warnings, "warnings placing %s", user)
}

// removeUnilevel removes user from tree through w, at writeTime plus after.
func removeUnilevel(t *testing.T, w *TreeWriter, tree, user string, after time.Duration) WriteResult {
	t.Helper()
	res, err := w.Remove(context.Background(), RemoveRequest{TreeID: tree, UserID: user, RemovedAt: writeTime.Add(after)})
	require.NoError(t, err, "removing %s", user)
	require.NoError(t, res.ProjectionErr, "projecting the removal of %s", user)
	require.NoError(t, res.ReleaseErr, "unlocking after removing %s", user)
	assert.Empty(t, res.Warnings, "warnings removing %s", user)
	return res
}

// requireNoStoredSnapshot fails t if tree has a stored snapshot.
func (it *writerIntegration) requireNoStoredSnapshot(t *testing.T, tree string) {
	t.Helper()
	_, found, err := it.snapshots.Get(context.Background(), tree)
	require.NoError(t, err)
	require.False(t, found, "tree %s has a stored snapshot before the reload", tree)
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

// requireUnilevelMembers fails t unless engine holds exactly want in tree, from root down.
func requireUnilevelMembers(t *testing.T, engine treeStateReader, tree, root string, want ...string) {
	t.Helper()
	state, err := readTreeState(context.Background(), engine, tree, root, treeTypeUnilevel)
	require.NoError(t, err)
	require.ElementsMatch(t, want, slices.Collect(maps.Keys(state.Nodes)), "members of tree %s", tree)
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

	it.requireNoStoredSnapshot(t, tree)

	reloaded := it.engine(t)
	loaded := it.loadUnilevel(t, reloaded, tree)

	assert.Equal(t, 4, loaded.Nodes)
	requireUnilevelMembers(t, reloaded, tree, root, root, a, b, c)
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

func TestTreeWriter_AUnilevelRemovalReloadsAsTheSameTree(t *testing.T) {
	it := newWriterIntegration(t)
	tree := testTreeUUID(12392)
	root, s, a, b, c := testUserUUID(1), testUserUUID(2), testUserUUID(3), testUserUUID(4), testUserUUID(5)
	it.addUnilevelRoot(t, tree, root)
	placeUnilevel(t, it.writer(t), tree, s, root, root, time.Hour)
	placeUnilevel(t, it.writer(t), tree, a, root, s, 2*time.Hour)
	// Placed away from their sponsor a, so a has no children when it is removed below.
	placeUnilevel(t, it.writer(t), tree, b, s, a, 3*time.Hour)
	placeUnilevel(t, it.writer(t), tree, c, b, a, 4*time.Hour)
	writing := it.engine(t)
	removeUnilevel(t, it.unilevelWriterOver(writing), tree, a, 5*time.Hour)
	it.requireNoStoredSnapshot(t, tree)

	reloaded := it.engine(t)
	loaded := it.loadUnilevel(t, reloaded, tree)

	assert.Equal(t, 4, loaded.Nodes)
	requireUnilevelMembers(t, reloaded, tree, root, root, s, b, c)
	requireSameTree(t, writing, reloaded, tree, root, treeTypeUnilevel)
	requireAbsent(t, reloaded, tree, a)
	requireNode(t, reloaded, tree, b, treeTypeUnilevel,
		restoredNode{Parent: ptr(s), Sponsor: ptr(s), Depth: 2, EnrolledAt: writeTime.Add(3 * time.Hour).Unix()})
	requireNode(t, reloaded, tree, c, treeTypeUnilevel,
		restoredNode{Parent: ptr(b), Sponsor: ptr(s), Depth: 3, EnrolledAt: writeTime.Add(4 * time.Hour).Unix()})
}
