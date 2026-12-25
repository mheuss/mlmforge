package networkengine

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPeriodLockKey_IsFixed(t *testing.T) {
	assert.Equal(t, int32(-1877167619), periodLockKey("2026-01"))
}

func TestPostgresCreateRun_SeesARunThatCommittedWhileItWaited(t *testing.T) {
	pool, app := repeatableReadPool(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	require.NoError(t, lockPeriod(ctx, tx, platform.CommissionPeriodLockNamespace, "2026-01"))
	other := uuid.New()
	_, err = tx.Exec(ctx, insertRunSQL, other, "2026-01", otherHash)
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() {
		_, err := NewPostgresCommissionRunStore(pool).CreateRun(ctx, "2026-01", runWith(validHash))
		done <- err
	}()
	waitForAppLockWaiters(t, pool, app, 1)
	require.NoError(t, tx.Commit(ctx))

	var live *LiveRunExistsError
	require.ErrorAs(t, receiveWithin(t, done, 10*time.Second, "CreateRun"), &live)
	assert.Equal(t, other, live.ExistingRunID)
}

func TestPostgresReplaceRun_SeesAVoidThatCommittedWhileItWaited(t *testing.T) {
	pool, app := repeatableReadPool(t)
	ctx := context.Background()
	store := NewPostgresCommissionRunStore(pool)
	old, err := store.CreateRun(ctx, "2026-01", runWith(validHash))
	require.NoError(t, err)
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	require.NoError(t, lockPeriod(ctx, tx, platform.CommissionPeriodLockNamespace, "2026-01"))
	_, err = tx.Exec(ctx, voidRunSQL, old)
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() {
		_, err := store.ReplaceRun(ctx, old, runWith(otherHash))
		done <- err
	}()
	waitForAppLockWaiters(t, pool, app, 1)
	require.NoError(t, tx.Commit(ctx))

	var notRunning *RunNotRunningError
	require.ErrorAs(t, receiveWithin(t, done, 10*time.Second, "ReplaceRun"), &notRunning)
	assert.Equal(t, RunStatusVoided, notRunning.Status)
}

func TestPostgresReplaceRun_WaitsForThePeriodLock(t *testing.T) {
	pool, app := repeatableReadPool(t)
	ctx := context.Background()
	store := NewPostgresCommissionRunStore(pool)
	old, err := store.CreateRun(ctx, "2026-01", runWith(validHash))
	require.NoError(t, err)
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	require.NoError(t, lockPeriod(ctx, tx, platform.CommissionPeriodLockNamespace, "2026-01"))

	done := make(chan error, 1)
	go func() {
		_, err := store.ReplaceRun(ctx, old, runWith(otherHash))
		done <- err
	}()
	waitForAppLockWaiters(t, pool, app, 1)
	require.NoError(t, tx.Commit(ctx))

	assert.NoError(t, receiveWithin(t, done, 10*time.Second, "ReplaceRun"))
}

func TestPostgresReplaceRun_SeesAVoidThatHoldsOnlyTheRow(t *testing.T) {
	pool, app := repeatableReadPool(t)
	ctx := context.Background()
	store := NewPostgresCommissionRunStore(pool)
	old, err := store.CreateRun(ctx, "2026-01", runWith(validHash))
	require.NoError(t, err)
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, voidRunSQL, old)
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() {
		_, err := store.ReplaceRun(ctx, old, runWith(otherHash))
		done <- err
	}()
	waitForAppLockWaiters(t, pool, app, 1)
	require.NoError(t, tx.Commit(ctx))

	var notRunning *RunNotRunningError
	require.ErrorAs(t, receiveWithin(t, done, 10*time.Second, "ReplaceRun"), &notRunning)
	active, err := store.GetActiveRun(ctx, "2026-01")
	require.NoError(t, err)
	assert.Nil(t, active, "the active run after ReplaceRun was refused")
}

func TestPostgresRunStore_ACallerCancelledWhileItWaitsChangesNothing(t *testing.T) {
	pool, app := repeatableReadPool(t)
	ctx := context.Background()
	store := NewPostgresCommissionRunStore(pool)
	old, err := store.CreateRun(ctx, "2026-01", runWith(validHash))
	require.NoError(t, err)
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	require.NoError(t, lockPeriod(ctx, tx, platform.CommissionPeriodLockNamespace, "2026-01"))

	cancelled, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 2)
	go func() {
		_, err := store.CreateRun(cancelled, "2026-01", runWith(otherHash))
		done <- err
	}()
	go func() {
		_, err := store.ReplaceRun(cancelled, old, runWith(otherHash))
		done <- err
	}()
	waitForAppLockWaiters(t, pool, app, 2)
	cancel()

	for range 2 {
		require.ErrorIs(t, receiveWithin(t, done, 10*time.Second, "a cancelled call"), context.Canceled)
	}
	waitForAppLockWaiters(t, pool, app, 0)
	require.NoError(t, tx.Commit(ctx))
	active, err := store.GetActiveRun(ctx, "2026-01")
	require.NoError(t, err)
	require.NotNil(t, active)
	assert.Equal(t, old, active.ID)
}

func TestPostgresCreateRun_DoesNotWaitForAnotherPeriod(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	pool := pgContainer.NewPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(context.Background()) }()
	require.NoError(t, lockPeriod(ctx, tx, platform.CommissionPeriodLockNamespace, "2026-01"))

	_, err = NewPostgresCommissionRunStore(pool).CreateRun(ctx, "2026-02", runWith(validHash))

	assert.NoError(t, err)
}
