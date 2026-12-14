package main

import (
	"testing"

	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/require"
)

func TestTreePlace_AMatrixPlacementWithNoParentTakesTheFirstOpenSlot(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	worker := requireWorker(t)
	pool := pgContainer.NewPool(t)
	tree, root, first, second := testTreeID(1253), testUserID(1), testUserID(2), testUserID(3)
	conn := []string{"--db-url", pgContainer.DSN, "--worker", worker, "--tree-id", tree}
	addMatrixRoot(t, worker, tree)
	out, err := runTreeCmd(t, append([]string{"place", "--user-id", first, "--parent-id", root,
		"--sponsor-id", root, "--position", "0"}, conn...)...)
	require.NoError(t, err, out.stderr.String())

	out, err = runTreeCmd(t, append([]string{"place", "--user-id", second, "--sponsor-id", root}, conn...)...)

	require.NoError(t, err, out.stderr.String())
	row, err := networkengine.NewPostgresTreeStore(pool).GetNode(t.Context(), tree, second)
	require.NoError(t, err)
	require.NotNil(t, row, "the placement left no row for %s", second)
	require.NotNil(t, row.ParentID, "parent of %s", second)
	require.NotNil(t, row.Position, "position of %s", second)
	require.Equal(t, root, *row.ParentID)
	require.Equal(t, 1, *row.Position)
}

func TestTreePlace_RefusesAMatrixParentWithNoPosition(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	worker := requireWorker(t)
	pool := pgContainer.NewPool(t)
	tree, root, child := testTreeID(1254), testUserID(1), testUserID(2)
	conn := []string{"--db-url", pgContainer.DSN, "--worker", worker, "--tree-id", tree}
	addMatrixRoot(t, worker, tree)

	_, err := runTreeCmd(t, append([]string{"place", "--user-id", child, "--parent-id", root,
		"--sponsor-id", root}, conn...)...)

	require.Equal(t, 1, exitCode(err))
	require.ErrorContains(t, err, "placement policy refused [POSITION_REQUIRED]: the matrix placement request names parent "+root+" and no position")
	require.Equal(t, int64(1), streamLastVersion(t, platform.NewPostgresEventStore(pool), tree))
}

func TestTreePlace_RefusesAUnilevelPlacementWithNoParent(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	worker := requireWorker(t)
	pool := pgContainer.NewPool(t)
	tree, root, child := testTreeID(1255), testUserID(1), testUserID(2)
	conn := []string{"--db-url", pgContainer.DSN, "--worker", worker, "--tree-id", tree}
	out, err := runTreeCmd(t, append([]string{"add-root", "--user-id", root, "--sponsor-id", root,
		"--tree-type", "unilevel"}, conn...)...)
	require.NoError(t, err, out.stderr.String())

	_, err = runTreeCmd(t, append([]string{"place", "--user-id", child, "--sponsor-id", root}, conn...)...)

	require.Equal(t, 1, exitCode(err))
	require.ErrorContains(t, err, "placement policy refused [POSITION_REQUIRED]: the unilevel placement request has no parent")
	require.Equal(t, int64(1), streamLastVersion(t, platform.NewPostgresEventStore(pool), tree))
}
