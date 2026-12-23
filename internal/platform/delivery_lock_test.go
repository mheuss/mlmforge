package platform

import (
	"context"
	"fmt"
	"runtime/debug"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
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

// deliveryLockSessions counts the sessions that carry the lock connection's name.
func deliveryLockSessions(t *testing.T) int {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), pgContainer.DSN)
	require.NoError(t, err)
	defer func() { _ = conn.Close(context.Background()) }()
	var n int
	require.NoError(t, conn.QueryRow(context.Background(), `SELECT count(*) FROM pg_stat_activity
		WHERE application_name = $1 AND datname = current_database()`, deliveryLockApplicationName).Scan(&n))
	return n
}

// stopCollecting turns the garbage collector off for the test. A collected
// connection closes itself, which would hide a missing Close.
func stopCollecting(t *testing.T) {
	t.Helper()
	old := debug.SetGCPercent(-1)
	t.Cleanup(func() { debug.SetGCPercent(old) })
}

func TestTryDeliveryLock_ExcludesOnlyTheSameSubscriber(t *testing.T) {
	stopCollecting(t)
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

func TestTryDeliveryLock_HoldsItsKeyUntilReleasedEvenWhenItsContextEnds(t *testing.T) {
	stopCollecting(t)
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	key := deliveryLockKey(testSubscriber)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	release, granted, err := tryDeliveryLock(ctx, pgContainer.DSN, testSubscriber)
	require.NoError(t, err)
	require.True(t, granted)
	require.False(t, testutil.TryAdvisoryLock(t, pgContainer.DSN, DeliveryLockNamespace, key), "a second try got the key after tryDeliveryLock reported it granted")
	require.Positive(t, deliveryLockSessions(t), "sessions named "+deliveryLockApplicationName)

	cancel()

	require.NoError(t, release())
	testutil.RequireNoAdvisoryLocks(t, pgContainer.DSN)
	testutil.RequireNoSessionsNamed(t, pgContainer.DSN, deliveryLockApplicationName)
}

func TestTryDeliveryLock_OutlivesAnIdleSessionTimeout(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	release, granted, err := tryDeliveryLock(context.Background(), pgContainer.DSN+"&idle_session_timeout=200", testSubscriber)
	require.NoError(t, err)
	require.True(t, granted)

	time.Sleep(time.Second)

	requireDeliveryLock(t, testSubscriber, false)
	require.NoError(t, release())
}

func TestReleaseDeliveryLock_ReportsALockTheSessionDoesNotHold(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	conn, err := pgx.Connect(context.Background(), pgContainer.DSN)
	require.NoError(t, err)

	require.EqualError(t, releaseDeliveryLock(conn, deliveryLockKey(testSubscriber)), "unlock the subscriber lock: pg_advisory_unlock returned false")
	assert.True(t, conn.IsClosed(), "conn.IsClosed() after the release")
}

func TestTryDeliveryLock_AFailedLockQueryLeavesNoSession(t *testing.T) {
	stopCollecting(t)
	dsn := newResetDatabase(t)
	conn, err := pgx.Connect(context.Background(), dsn)
	require.NoError(t, err)
	defer func() { _ = conn.Close(context.Background()) }()
	_, err = conn.Exec(context.Background(), `CREATE SCHEMA shadow;
		CREATE FUNCTION shadow.pg_try_advisory_lock(integer, integer) RETURNS boolean LANGUAGE plpgsql
		AS $$ BEGIN RAISE EXCEPTION 'forced lock error'; END $$`)
	require.NoError(t, err)

	release, granted, err := tryDeliveryLock(context.Background(), dsn+"&options=-c%20search_path%3Dshadow%2Cpg_catalog", testSubscriber)

	require.ErrorContains(t, err, "take the subscriber lock: ERROR: forced lock error")
	assert.Nil(t, release)
	assert.False(t, granted)
	testutil.RequireNoSessionsNamed(t, dsn, deliveryLockApplicationName)
}

func TestTryDeliveryLock_ReportsAConnectTimeout(t *testing.T) {
	testutil.ClearTimeoutEnv(t)
	addr := testutil.SilentListener(t)

	_, _, err := tryDeliveryLock(context.Background(), "postgres://app:s3cret@"+addr+"/app?sslmode=disable&connect_timeout=1", testSubscriber)

	var timeout *ConnectTimeoutError
	require.ErrorAs(t, err, &timeout)
	assert.Equal(t, addr, timeout.Hosts)
	require.ErrorContains(t, err, "open the subscriber lock connection")
	assert.NotContains(t, err.Error(), "s3cret")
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
