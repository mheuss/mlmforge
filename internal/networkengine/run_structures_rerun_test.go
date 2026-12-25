package networkengine

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/config"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckSameStructures(t *testing.T) {
	now := runOn(t, pairsOn(firstPlanID, "Pairs", secondTree), pairsOn(secondPlanID, "More pairs", secondTree)).Resolved()
	run := uuid.MustParse("7e000000-0000-4000-8000-00000000000a")
	const thirdPlanID config.PlanStructureID = "5a000000-0000-4000-8000-000000000003"
	for name, tc := range map[string]struct {
		run      uuid.UUID
		recorded map[config.PlanStructureID]uuid.UUID
		want     string
	}{
		"the same":              {run, map[config.PlanStructureID]uuid.UUID{firstPlanID: secondTree, secondPlanID: secondTree}, ""},
		"none in both":          {run, map[config.PlanStructureID]uuid.UUID{thirdPlanID: firstTree}, ""},
		"nothing recorded":      {run, nil, `period "2026-01": commission run ` + run.String() + " recorded no structures to compare with"},
		"nothing in evaluation": {uuid.Nil, nil, `period "2026-01": the latest rank evaluation recorded no structures to compare with`},
		"both changed": {uuid.Nil, map[config.PlanStructureID]uuid.UUID{firstPlanID: firstTree, secondPlanID: firstTree},
			`period "2026-01": the latest rank evaluation used other saved structures: ` +
				`"Pairs" (` + string(firstPlanID) + `) used ` + firstTree.String() + " and would now use " + secondTree.String() + `; ` +
				`"More pairs" (` + string(secondPlanID) + `) used ` + firstTree.String() + " and would now use " + secondTree.String()},
	} {
		t.Run(name, func(t *testing.T) {
			err := checkSameStructures("2026-01", tc.run, tc.recorded, now)

			if tc.want == "" {
				assert.NoError(t, err)
				return
			}
			assert.EqualError(t, err, tc.want)
		})
	}
}

func TestPostgresCreateRun_ComparesWithARunThatCommittedWhileItWaited(t *testing.T) {
	pool, app := repeatableReadPool(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	require.NoError(t, lockPeriod(ctx, tx, platform.CommissionPeriodLockNamespace, "2026-01"))
	rows, err := runStructureRows(runOf(otherHash, runOn(t, pairsOn(firstPlanID, "Pairs", firstTree))))
	require.NoError(t, err)
	other, err := insertRun(ctx, tx, "2026-01", otherHash, rows)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, voidRunSQL, other)
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() {
		_, err := NewPostgresCommissionRunStore(pool).CreateRun(ctx, "2026-01", runOf(validHash, runOn(t, pairsOn(firstPlanID, "Pairs", secondTree))))
		done <- err
	}()
	waitForAppLockWaiters(t, pool, app, 1)
	require.NoError(t, tx.Commit(ctx))

	var changed *StructuresChangedError
	require.ErrorAs(t, receiveWithin(t, done, 10*time.Second, "CreateRun"), &changed)
	assert.Equal(t, other, changed.RunID)
}

func TestPostgresReplaceRun_ARunWithNoRecordedStructuresCountsAsDifferent(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	ctx := context.Background()
	pool := pgContainer.NewPool(t)
	store := NewPostgresCommissionRunStore(pool)
	old := uuid.New()
	_, err := pool.Exec(ctx, insertRunSQL, old, "2026-01", validHash)
	require.NoError(t, err)

	in := runWith(validHash)
	_, err = store.ReplaceRun(ctx, old, in)

	var changed *StructuresChangedError
	require.ErrorAs(t, err, &changed)
	assert.Equal(t, &StructuresChangedError{PeriodID: "2026-01", RunID: old}, changed)

	in.AcceptChangedStructures = true
	_, err = store.ReplaceRun(ctx, old, in)
	assert.NoError(t, err)
}

func TestRerun_AfterALinkIsReplaced(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	ctx := context.Background()
	pool := pgContainer.NewPool(t)
	links, store := NewPostgresStructureLinkStore(pool), NewPostgresCommissionRunStore(pool)
	resolver := NewStructureResolver(links)
	plan := planWith(config.StructureConfig{ID: firstPlanID, Name: "Team", Type: "unilevel"})
	resolved := func(r PlanResolution, err error) RunInputs {
		require.NoError(t, err)
		set, err := r.ForRun()
		require.NoError(t, err)
		return runOf(validHash, set)
	}
	mustLink(t, links, linkTo(firstPlanID, firstTree))
	first, err := store.CreateRun(ctx, "2026-01", resolved(resolver.Resolve(ctx, plan)))
	require.NoError(t, err)
	_, err = links.ReplaceLink(ctx, replaceWith(firstTree, secondTree))
	require.NoError(t, err)

	_, err = store.ReplaceRun(ctx, first, resolved(resolver.Resolve(ctx, plan)))

	var changed *StructuresChangedError
	require.ErrorAs(t, err, &changed)
	assert.Equal(t, []SavedStructureChange{{PlanID: firstPlanID, Name: "Team", Before: firstTree, Now: secondTree}}, changed.Changes)
	assert.ErrorContains(t, err, firstTree.String())
	assert.ErrorContains(t, err, secondTree.String())

	rows, err := store.GetRunStructures(ctx, first)
	require.NoError(t, err)
	second, err := store.ReplaceRun(ctx, first, resolved(resolver.ResolveRecorded(ctx, plan, RecordedStructures(rows))))
	require.NoError(t, err)
	rows, err = store.GetRunStructures(ctx, second)
	require.NoError(t, err)
	assert.Equal(t, firstTree, rows[0].SavedID)
}
