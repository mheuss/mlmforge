package platform

import (
	"context"
	"fmt"
	"testing"

	"github.com/mlmforge/mlmforge/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// requireDeliveryLock tries for subscriber's lock and requires the wanted outcome.
func requireDeliveryLock(t *testing.T, subscriber string, want bool) func() error {
	t.Helper()
	release, granted, err := tryDeliveryLock(context.Background(), pgContainer.DSN, subscriber)
	require.NoError(t, err)
	require.Equal(t, want, granted, "lock granted for %s", subscriber)
	return release
}

func TestTryDeliveryLock_ExcludesOnlyTheSameSubscriber(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	first := requireDeliveryLock(t, testSubscriber, true)
	other := requireDeliveryLock(t, "another-subscriber", true)

	require.Nil(t, requireDeliveryLock(t, testSubscriber, false), "release for a lock that was not granted")

	require.NoError(t, first())
	again := requireDeliveryLock(t, testSubscriber, true)
	require.NoError(t, again())
	require.NoError(t, other())
	testutil.RequireNoAdvisoryLocks(t, pgContainer.DSN)
	testutil.RequireNoSessionsNamed(t, pgContainer.DSN, deliveryLockApplicationName)
}

func TestTryDeliveryLock_ARefusedConnStringHoldsNoPassword(t *testing.T) {
	for _, tc := range testutil.ConnStringCases() {
		if tc.PgxStage == "" {
			continue
		}
		t.Run(tc.Name, func(t *testing.T) {
			testutil.IsolatePgxEnv(t)
			want := "parse the database URL for the subscriber lock: " + testutil.RefusalText(t, "pgx", tc.PgxStage)

			_, _, err := tryDeliveryLock(context.Background(), tc.ConnString, testSubscriber)

			require.Error(t, err)
			testutil.RequireNoPasswordWindow(t, fmt.Sprintf("%v\n%+v", err, err), tc.Password, want, tc.WithoutPassword())
			testutil.RequireNoDriverParseError(t, err)
			require.EqualError(t, err, want)
		})
	}
}

func TestDeliveryLockKey(t *testing.T) {
	// A changed key lets an old and a new binary run one subscriber at once.
	assert.Equal(t, int32(-1610233317), deliveryLockKey("operations-cases"))
	assert.Equal(t, int32(-1017190602), deliveryLockKey("test-subscriber"))
}
