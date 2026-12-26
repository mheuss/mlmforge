package networkengine

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/mlmforge/mlmforge/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// refusedBy checks that err is a Postgres refusal that names constraint.
func refusedBy(t *testing.T, err error, constraint string) {
	t.Helper()
	var refused *pgconn.PgError
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, constraint, refused.ConstraintName)
}

func TestCommissionRunStructuresSchema(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	ctx := context.Background()
	pool := pgContainer.NewPool(t)
	run := uuid.New()
	_, err := pool.Exec(ctx, insertRunSQL, run, "2026-01", validHash)
	require.NoError(t, err)
	// row holds a row's run, plan ID, name, saved ID, kind, choice and volume.
	type row [7]any
	insert := func(r row) error {
		_, err := pool.Exec(ctx, `INSERT INTO commission_run_structures
			(run_id, plan_structure_id, name, saved_structure_id, saved_kind, carried_choice, carried_not_used)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`, r[:]...)
		return err
	}
	good := func() row { return row{run, uuid.New(), "Team", uuid.New(), "unilevel_tree", nil, nil} }

	for _, kind := range []SavedKind{SavedUnilevelTree, SavedBinaryTree, SavedMatrixTree, SavedStreamline, SavedBoard} {
		r := good()
		r[4] = string(kind)
		assert.NoError(t, insert(r), kind)
	}
	for _, choice := range []CarryChoice{CarryKeep, CarryDrop} {
		r := good()
		r[5], r[6] = string(choice), `{}`
		assert.NoError(t, insert(r), choice)
	}
	first := good()
	require.NoError(t, insert(first))
	for constraint, edit := range map[string]func(*row){
		"commission_run_structures_pkey":        func(r *row) { r[1] = first[1] },
		"commission_run_structures_run_id_fkey": func(r *row) { r[0] = uuid.New() },
		"run_structures_plan_id_not_zero":       func(r *row) { r[1] = uuid.Nil },
		"run_structures_has_name":               func(r *row) { r[2] = "" },
		"run_structures_saved_id_not_zero":      func(r *row) { r[3] = uuid.Nil },
		"run_structures_known_kind":             func(r *row) { r[4] = "tree" },
		"run_structures_known_choice":           func(r *row) { r[5], r[6] = "hold", `{}` },
		"run_structures_choice_with_volume":     func(r *row) { r[5] = "drop" },
		"run_structures_volume_object":          func(r *row) { r[5], r[6] = "drop", `[]` },
	} {
		t.Run(constraint, func(t *testing.T) {
			r := good()
			edit(&r)
			refusedBy(t, insert(r), constraint)
		})
	}
	t.Run("volume with no choice", func(t *testing.T) {
		r := good()
		r[6] = `{}`
		refusedBy(t, insert(r), "run_structures_choice_with_volume")
	})
}

func TestRankEvaluationStructuresSchema(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	ctx := context.Background()
	pool := pgContainer.NewPool(t)
	insert := func(period string, planID, savedID uuid.UUID) error {
		_, err := pool.Exec(ctx, `INSERT INTO rank_evaluation_structures (period_id, plan_structure_id, saved_structure_id, in_latest)
			VALUES ($1, $2, $3, true)`, period, planID, savedID)
		return err
	}
	planID := uuid.New()
	require.NoError(t, insert("2026-01", planID, uuid.New()))
	require.NoError(t, insert("2026-02", planID, uuid.New()))

	refusedBy(t, insert("2026-01", planID, uuid.New()), "rank_evaluation_structures_pkey")
	refusedBy(t, insert("", uuid.New(), uuid.New()), "rank_structures_has_period")
	refusedBy(t, insert("2026-01", uuid.Nil, uuid.New()), "rank_structures_plan_id_not_zero")
	refusedBy(t, insert("2026-01", uuid.New(), uuid.Nil), "rank_structures_saved_id_not_zero")
}

func TestCommissionRunsSchema_NumbersRunsInOrder(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	ctx := context.Background()
	pool := pgContainer.NewPool(t)
	for _, period := range []string{"2026-02", "2026-01"} {
		_, err := pool.Exec(ctx, insertRunSQL, uuid.New(), period, validHash)
		require.NoError(t, err)
	}
	var periods []string
	require.NoError(t, pool.QueryRow(ctx, `SELECT array_agg(period_id ORDER BY run_number) FROM commission_runs`).Scan(&periods))
	assert.Equal(t, []string{"2026-02", "2026-01"}, periods)

	_, err := pool.Exec(ctx, `UPDATE commission_runs SET run_number = 1`)
	var refused *pgconn.PgError
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, "428C9", refused.Code, "the error code for setting run_number")

	_, err = pool.Exec(ctx, `INSERT INTO commission_runs (id, period_id, plan_hash, status, run_number)
		OVERRIDING SYSTEM VALUE
		SELECT $1, '2026-03', plan_hash, status, run_number FROM commission_runs WHERE period_id = '2026-01'`, uuid.New())
	refusedBy(t, err, "commission_runs_run_number")
}

func TestPostgresGetRunStructures_SortsRowsByPlanStructureID(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	ctx := context.Background()
	pool := pgContainer.NewPool(t)
	run := uuid.New()
	_, err := pool.Exec(ctx, insertRunSQL, run, "2026-01", validHash)
	require.NoError(t, err)
	for _, id := range []config.PlanStructureID{secondPlanID, firstPlanID} {
		_, err := pool.Exec(ctx, `INSERT INTO commission_run_structures
			(run_id, plan_structure_id, name, saved_structure_id, saved_kind) VALUES ($1, $2, 'Team', $3, 'board')`,
			run, string(id), firstTree)
		require.NoError(t, err)
	}

	rows, err := NewPostgresCommissionRunStore(pool).GetRunStructures(ctx, run)

	require.NoError(t, err)
	require.Len(t, rows, 2)
	assert.Equal(t, []config.PlanStructureID{firstPlanID, secondPlanID}, []config.PlanStructureID{rows[0].PlanID, rows[1].PlanID})
}
