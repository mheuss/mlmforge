package networkengine

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSavedKind_StoredValues(t *testing.T) {
	assert.Equal(t, []SavedKind{"unilevel_tree", "binary_tree", "matrix_tree", "streamline", "board"},
		[]SavedKind{SavedUnilevelTree, SavedBinaryTree, SavedMatrixTree, SavedStreamline, SavedBoard})
}

func TestStructureLinksSchema(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	ctx := context.Background()
	pool := pgContainer.NewPool(t)
	// row holds a row's id, plan ID, saved ID, kind, replaces, metadata and reason.
	type row [7]any
	insert := func(r row) error {
		_, err := pool.Exec(ctx, `INSERT INTO structure_links
			(id, plan_structure_id, saved_structure_id, saved_kind, replaces, metadata, reason, linked_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, now())`, r[:]...)
		return err
	}
	good := func() row {
		return row{uuid.New(), uuid.New(), uuid.New(), "unilevel_tree", nil, `{}`, "r"}
	}

	t.Run("every saved kind is accepted", func(t *testing.T) {
		for _, kind := range []SavedKind{SavedUnilevelTree, SavedBinaryTree, SavedMatrixTree, SavedStreamline, SavedBoard} {
			r := good()
			r[3] = string(kind)
			assert.NoError(t, insert(r), kind)
		}
	})

	first := good()
	require.NoError(t, insert(first))
	for constraint, edit := range map[string]func(*row){
		"structure_links_plan_id_not_zero":   func(r *row) { r[1] = uuid.Nil },
		"structure_links_saved_id_not_zero":  func(r *row) { r[2] = uuid.Nil },
		"structure_links_known_kind":         func(r *row) { r[3] = "tree" },
		"structure_links_metadata_object":    func(r *row) { r[5] = `[]` },
		"structure_links_has_reason":         func(r *row) { r[6] = "" },
		"structure_links_not_its_own":        func(r *row) { r[4] = r[0] },
		"structure_links_replaces_same_plan": func(r *row) { r[4] = first[0] },
		"structure_links_active_idx":         func(r *row) { r[1], r[4] = first[1], first[0] },
	} {
		t.Run(constraint, func(t *testing.T) {
			r := good()
			edit(&r)

			var refused *pgconn.PgError
			require.ErrorAs(t, insert(r), &refused)
			assert.Equal(t, constraint, refused.ConstraintName)
		})
	}

	t.Run("an ended link makes room for one replacement and no more", func(t *testing.T) {
		_, err := pool.Exec(ctx, `UPDATE structure_links SET ended_at = now() WHERE id = $1`, first[0])
		require.NoError(t, err)
		next := good()
		next[1], next[4] = first[1], first[0]
		require.NoError(t, insert(next))

		_, err = pool.Exec(ctx, `UPDATE structure_links SET ended_at = now() WHERE id = $1`, next[0])
		require.NoError(t, err)
		for constraint, replaces := range map[string]any{
			"structure_links_first_idx":     nil,
			"structure_links_replaced_once": first[0],
		} {
			r := good()
			r[1], r[4] = first[1], replaces
			var refused *pgconn.PgError
			if assert.ErrorAs(t, insert(r), &refused, constraint) {
				assert.Equal(t, constraint, refused.ConstraintName)
			}
		}
	})
}
