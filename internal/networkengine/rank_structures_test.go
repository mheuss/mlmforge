package networkengine

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/config"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPostgresQualificationHistory_ComparesWithAnEvaluationThatCommittedWhileItWaited(t *testing.T) {
	pool, app := repeatableReadPool(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	require.NoError(t, lockPeriod(ctx, tx, platform.RankPeriodLockNamespace, "2026-05"))
	_, err = tx.Exec(ctx, `INSERT INTO rank_evaluation_structures (period_id, plan_structure_id, saved_structure_id, in_latest)
		VALUES ('2026-05', $1, $2, true)`, string(firstPlanID), firstTree)
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() {
		done <- NewPostgresQualificationHistoryStore(pool).SaveResult(ctx, "2026-05",
			RankEvaluation{Structures: runOn(t, pairsOn(firstPlanID, "Pairs", secondTree)).Resolved()})
	}()
	waitForAppLockWaiters(t, pool, app, 1)
	require.NoError(t, tx.Commit(ctx))

	var changed *StructuresChangedError
	require.ErrorAs(t, receiveWithin(t, done, 10*time.Second, "SaveResult"), &changed)
	assert.Equal(t, firstTree, changed.Changes[0].Before)
}

func TestRankDriver_RefusesAPeriodRankedOnAnotherSavedStructure(t *testing.T) {
	ctx := context.Background()
	const user = "00000000-0000-0000-0000-000000000001"
	client := newEngineClientWithTransport(&mockTransport{response: json.RawMessage(
		fmt.Sprintf(`{"ranks":{"%s":{"kind":"qualified","rank":"Director","ordinal":3}}}`, user))})
	provider := NewMemoryPeriodInputProvider()
	for _, p := range []string{"2026-01", "2026-02", "2026-03"} {
		provider.Set(p, qualifiedDirectorInputs(user))
	}
	on := func(saved uuid.UUID) ResolvedStructures {
		return runOn(t, pairsOn(firstPlanID, "Pairs", saved)).Resolved()
	}
	store := NewMemoryQualificationHistoryStore()
	driver, err := NewRankDriver(client, store, monthlyWindowPlan("2026-01-01", 1), provider)
	require.NoError(t, err)
	january, february, march := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	_, err = driver.EvaluatePeriod(ctx, on(firstTree), february)
	require.NoError(t, err)
	recorded := func(period string) map[config.PlanStructureID]uuid.UUID {
		got, err := store.GetStructures(ctx, period)
		require.NoError(t, err)
		return got
	}
	require.Equal(t, on(firstTree).savedIDs(), recorded("2026-02"))

	err = driver.Backfill(ctx, on(secondTree), january, march)

	var changed *StructuresChangedError
	require.ErrorAs(t, err, &changed)
	assert.Equal(t, "2026-02", changed.PeriodID)
	assert.ErrorContains(t, err, "backfill stopped at 2026-02")
	assert.Equal(t, on(secondTree).savedIDs(), recorded("2026-01"))
	assert.Equal(t, on(firstTree).savedIDs(), recorded("2026-02"))
	assert.Empty(t, recorded("2026-03"))
	_, err = driver.EvaluatePeriod(ctx, on(secondTree), february)
	require.ErrorAs(t, err, &changed)

	require.NoError(t, driver.Backfill(ctx, on(secondTree), january, march, AcceptingChangedStructures()))
	assert.Equal(t, on(secondTree).savedIDs(), recorded("2026-02"))
	_, err = driver.EvaluatePeriod(ctx, on(firstTree), february, AcceptingChangedStructures())
	require.NoError(t, err)

	other := NewMemoryQualificationHistoryStore()
	_, err = driver.EvaluatePeriod(ctx, on(firstTree), february, WithPersistence("2026-09", other))
	require.NoError(t, err)
	stray, err := other.GetStructures(ctx, "2026-09")
	require.NoError(t, err)
	assert.Empty(t, stray, "an option cannot send the ranks to another store")
}
