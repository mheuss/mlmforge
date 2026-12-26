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
	older, latest := uuid.MustParse("7e000000-0000-4000-8000-00000000000a"), uuid.MustParse("7e000000-0000-4000-8000-00000000000b")
	const thirdPlanID config.PlanStructureID = "5a000000-0000-4000-8000-000000000003"
	used := func(run, saved uuid.UUID) StructureUse { return StructureUse{RunID: run, SavedID: saved} }
	pairs := `"Pairs" (` + string(firstPlanID) + `) used ` + firstTree.String()
	more := `"More pairs" (` + string(secondPlanID) + `) used ` + firstTree.String()
	wouldUse := " and would now use " + secondTree.String()
	for name, tc := range map[string]struct {
		latest          uuid.UUID
		nothingRecorded bool
		uses            StructureUses
		want            string
	}{
		"the same":              {latest, false, StructureUses{firstPlanID: used(older, secondTree), secondPlanID: used(latest, secondTree)}, ""},
		"none in both":          {latest, false, StructureUses{thirdPlanID: used(latest, firstTree)}, ""},
		"nothing recorded":      {latest, true, nil, "commission run " + latest.String() + " recorded no structures to compare with"},
		"nothing in evaluation": {uuid.Nil, true, nil, "the latest rank evaluation recorded no structures to compare with"},
		"two runs": {latest, false, StructureUses{firstPlanID: used(older, firstTree), secondPlanID: used(latest, firstTree)},
			pairs + " in commission run " + older.String() + wouldUse + "; " + more + " in commission run " + latest.String() + wouldUse},
		"evaluation": {uuid.Nil, false, StructureUses{firstPlanID: used(uuid.Nil, firstTree)}, pairs + " in an earlier rank evaluation" + wouldUse},
		"nothing recorded after a use": {latest, true, StructureUses{firstPlanID: used(older, firstTree)},
			"commission run " + latest.String() + " recorded no structures to compare with; " + pairs + " in commission run " + older.String() + wouldUse},
	} {
		t.Run(name, func(t *testing.T) {
			err := checkSameStructures("2026-01", tc.latest, tc.nothingRecorded, tc.uses, now)

			if tc.want == "" {
				assert.NoError(t, err)
				return
			}
			assert.EqualError(t, err, `period "2026-01": `+tc.want)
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
	assert.Equal(t, &StructuresChangedError{PeriodID: "2026-01", RunID: old, NothingRecorded: true}, changed)

	in.AcceptChangedStructures = true
	_, err = store.ReplaceRun(ctx, old, in)
	assert.NoError(t, err)
}

func TestPostgresCreateRun_AnEmptyLatestRunIsRefusedAfterARecordedOne(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	ctx := context.Background()
	pool := pgContainer.NewPool(t)
	store := NewPostgresCommissionRunStore(pool)
	in := runWith(validHash)
	recorded, err := store.CreateRun(ctx, "2026-01", in)
	require.NoError(t, err)
	require.NoError(t, store.VoidRun(ctx, recorded))
	empty := uuid.New()
	_, err = pool.Exec(ctx, insertRunSQL, empty, "2026-01", validHash)
	require.NoError(t, err)
	require.NoError(t, store.VoidRun(ctx, empty))

	_, err = store.CreateRun(ctx, "2026-01", in)

	assert.Equal(t, &StructuresChangedError{PeriodID: "2026-01", RunID: empty, NothingRecorded: true}, err)
}

func TestPostgresRunStore_UsesARunWithoutReadingCarriedPositions(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	ctx := context.Background()
	pool := pgContainer.NewPool(t)
	store := NewPostgresCommissionRunStore(pool)
	in := dropsAndKeeps(t)
	run, err := store.CreateRun(ctx, "2026-01", in)
	require.NoError(t, err)
	later, err := store.CreateRun(ctx, "2026-02", in)
	require.NoError(t, err)
	tag, err := pool.Exec(ctx, `UPDATE commission_run_structures SET carried_not_used = carried_not_used - 'kind'`)
	require.NoError(t, err)
	require.Equal(t, int64(4), tag.RowsAffected())
	_, err = store.GetRunStructures(ctx, run)
	require.ErrorContains(t, err, "has no kind", "control: the whole volume cannot be read")
	assert.ErrorContains(t, err, "carried_not_used: ")
	assert.NotContains(t, err.Error(), "carry_forward")

	require.NoError(t, store.SaveResults(ctx, run, firstPlanID, nil))
	require.ErrorContains(t, store.SaveResults(ctx, run, secondPlanID, nil), "records only dropped volume")
	got, err := store.NameMoves(ctx, later)
	require.NoError(t, err)
	assert.Equal(t, NameComparison{ComparedWith: &run}, got)
	_, err = store.ReplaceRun(ctx, run, in)
	assert.NoError(t, err)
}

func TestPostgresRunStore_AVolumeWithNoSavedStructureIsRefusedForItsOwnStructure(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	ctx := context.Background()
	pool := pgContainer.NewPool(t)
	store := NewPostgresCommissionRunStore(pool)
	in := dropsAndKeeps(t)
	run, err := store.CreateRun(ctx, "2026-01", in)
	require.NoError(t, err)
	for stored, want := range map[string]string{
		`{}`:                             "is missing or null",
		`{"saved_structure_id": null}`:   "is missing or null",
		`{"saved_structure_id": "tree"}`: "is not a UUID",
		`{"saved_structure_id": "00000000-0000-0000-0000-000000000000"}`: "is the nil UUID",
	} {
		_, err = pool.Exec(ctx, `UPDATE commission_run_structures SET carried_not_used = $2 WHERE plan_structure_id = $1`, string(secondPlanID), stored)
		require.NoError(t, err)

		assert.NoError(t, store.SaveResults(ctx, run, firstPlanID, nil), stored)
		assert.ErrorContains(t, store.SaveResults(ctx, run, secondPlanID, nil), want, stored)
		_, err = store.ReplaceRun(ctx, run, in)
		require.ErrorContains(t, err, want, stored)
		assert.ErrorContains(t, err, run.String(), stored)
		assert.ErrorContains(t, err, "carried_not_used: ", stored)
		assert.NotContains(t, err.Error(), "carry_forward", stored)
	}
}

func TestPostgresRunStore_AFailedComparisonNamesTheCall(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	ctx := context.Background()
	pool := pgContainer.NewPool(t)
	store := NewPostgresCommissionRunStore(pool)
	in := dropsAndKeeps(t)
	run, err := store.CreateRun(ctx, "2026-01", in)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE commission_run_structures SET carried_not_used = '{}' WHERE carried_choice = 'drop'`)
	require.NoError(t, err)

	_, err = store.ReplaceRun(ctx, run, in)
	require.ErrorContains(t, err, "replace commission run: get structures of the commission runs of period")
	require.NoError(t, store.VoidRun(ctx, run))
	_, err = store.CreateRun(ctx, "2026-01", in)
	assert.ErrorContains(t, err, "create commission run: get structures of the commission runs of period")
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
	assert.Equal(t, []SavedStructureChange{{PlanID: firstPlanID, Name: "Team", RunID: first, Before: firstTree, Now: secondTree}}, changed.Changes)
	assert.ErrorContains(t, err, firstTree.String())
	assert.ErrorContains(t, err, secondTree.String())

	uses, err := store.LastUses(ctx, "2026-01")
	require.NoError(t, err)
	second, err := store.ReplaceRun(ctx, first, resolved(resolver.ResolveRecorded(ctx, plan, uses.SavedIDs())))
	require.NoError(t, err)
	other := planWith(config.StructureConfig{ID: secondPlanID, Name: "Other", Type: "unilevel"})
	mustLink(t, links, linkTo(secondPlanID, secondTree))
	third, err := store.ReplaceRun(ctx, second, resolved(resolver.Resolve(ctx, other)))
	require.NoError(t, err)
	uses, err = store.LastUses(ctx, "2026-01")
	require.NoError(t, err)
	fourth, err := store.ReplaceRun(ctx, third, resolved(resolver.ResolveRecorded(ctx, plan, uses.SavedIDs())))
	require.NoError(t, err, "a structure that came back")
	rows, err := store.GetRunStructures(ctx, fourth)
	require.NoError(t, err)
	assert.Equal(t, firstTree, rows[0].SavedID)
}
