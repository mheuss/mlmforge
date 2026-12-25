package platform

import (
	"testing"

	"github.com/mlmforge/mlmforge/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAdvisoryLockNamespaces_HoldTheirFixedValues(t *testing.T) {
	assert.Equal(t, int32(1953654117), TreeLockNamespace)
	assert.Equal(t, int32(1835624306), MigrateLockNamespace)
	assert.Equal(t, int32(1634758756), AppendLockNamespace)
	assert.Equal(t, int32(1684829810), DeliveryLockNamespace)
	assert.Equal(t, int32(1668246893), CommissionPeriodLockNamespace)
	assert.Equal(t, int32(1918987883), RankPeriodLockNamespace)
}

func TestAdvisoryLocks_TheSameKeyInTwoDatabasesDoesNotConflict(t *testing.T) {
	first, second := newResetDatabase(t), newResetDatabase(t)
	_, release := testutil.HoldAdvisoryLock(t, first, MigrateLockNamespace, 0)
	defer release()

	assert.False(t, testutil.TryAdvisoryLock(t, first, MigrateLockNamespace, 0), "control: the key is held in the first database")
	assert.True(t, testutil.TryAdvisoryLock(t, second, MigrateLockNamespace, 0), "the key held in one database must be free in another")
}

func TestAdvisoryLockNamespaces_AreDistinct(t *testing.T) {
	seen := map[int32]bool{}
	for _, ns := range advisoryLockNamespaces {
		require.False(t, seen[ns], "namespace %#x is listed twice", ns)
		seen[ns] = true
	}
	assert.True(t, seen[TreeLockNamespace])
	assert.True(t, seen[MigrateLockNamespace])
	assert.True(t, seen[AppendLockNamespace])
	assert.True(t, seen[DeliveryLockNamespace])
	assert.True(t, seen[CommissionPeriodLockNamespace])
	assert.True(t, seen[RankPeriodLockNamespace])
}
