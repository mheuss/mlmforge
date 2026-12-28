package main

import (
	"context"
	"fmt"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mlmforge/mlmforge/internal/commerce"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newOrdersEnv returns a pool to the test database, with no order in it.
func newOrdersEnv(t *testing.T) *pgxpool.Pool {
	t.Helper()
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	return pgContainer.NewPool(t)
}

// savedOrders returns the number of rows in orders and in order_items.
func savedOrders(t *testing.T, pool *pgxpool.Pool) [2]int {
	t.Helper()
	var rows [2]int
	require.NoError(t, pool.QueryRow(t.Context(), "SELECT (SELECT count(*) FROM orders), (SELECT count(*) FROM order_items)").Scan(&rows[0], &rows[1]))
	return rows
}

func TestOrdersLoad_PrintsRefusalsAndCounts(t *testing.T) {
	pool := newOrdersEnv(t)
	stdout, stderr, err := runRoot("orders", "load", "--file", orderFile(t, goodOrder("web", "1")))
	require.NoError(t, err, stderr)
	assert.Empty(t, stderr)
	assert.Equal(t, "orders read: 1\nsaved: 1\nalready saved: 0\nrefused: 0\npaid from 2026-12-01T21:03:00Z to 2026-12-01T21:03:00Z\n"+
		"shop \"web\": 1 order, none saved before this load\n", stdout)
	file := orderFile(t, goodOrder("web", "1"), "\n", orderLine("web", "2", "x", "1"), goodOrder("Web", "3"), orderLine("web", "1", testUserID(1), "72"), goodOrder("web", "4"))

	stdout, stderr, err = runRoot("orders", "load", "--file", file)

	require.EqualError(t, err, "2 of 5 orders refused")
	assert.Equal(t, 1, exitCode(err))
	assert.Equal(t, "Error: 2 of 5 orders refused\n", stderr)
	assert.Equal(t, `line 3 refused: order "2" from shop "web": distributor_id "x" is not a UUID
line 5 refused: order "1" from shop "web": already saved with other content in: total

orders read: 5
saved: 2
already saved: 1
refused: 2
paid from 2026-12-01T21:03:00Z to 2026-12-01T21:03:00Z
shop "web": 2 orders
shop "Web": 1 order, none saved before this load
`, stdout)
	assert.Equal(t, [2]int{3, 3}, savedOrders(t, pool), "rows in orders and order_items")
}

func TestOrdersLoad_MarksAMisspelledShopAfterTheFirstTwenty(t *testing.T) {
	newOrdersEnv(t)
	var known []string
	for i := range 21 {
		known = append(known, goodOrder(fmt.Sprintf("shop %d", i), "1"))
	}
	_, stderr, err := runRoot("orders", "load", "--file", orderFile(t, known...))
	require.NoError(t, err, stderr)
	file := orderFile(t, append(known, goodOrder("Shop 3", "1"))...)

	dryRun, stderr, err := runRoot("orders", "load", "--dry-run", "--file", file)
	require.NoError(t, err, stderr)
	load, stderr, err := runRoot("orders", "load", "--file", file)
	require.NoError(t, err, stderr)

	assert.True(t, strings.HasSuffix(dryRun, "shop \"shop 19\": 1 order\nshop \"Shop 3\": 1 order, none saved yet\nother shops: 1 order\n"), dryRun)
	assert.True(t, strings.HasSuffix(load, "shop \"shop 19\": 1 order\nshop \"Shop 3\": 1 order, none saved before this load\nother shops: 1 order\n"), load)
}

func TestOrdersLoad_AnEmptyFileExitsZero(t *testing.T) {
	newOrdersEnv(t)

	stdout, stderr, err := runRoot("orders", "load", "--file", orderFile(t))

	require.NoError(t, err, stderr)
	assert.Equal(t, "orders read: 0\nsaved: 0\nalready saved: 0\nrefused: 0\n", stdout)
}

func TestOrdersLoad_ADryRunWritesNothing(t *testing.T) {
	pool := newOrdersEnv(t)
	readOnly := pgContainer.DSN + "&default_transaction_read_only=on"
	file := orderFile(t, goodOrder("web", "1"), goodOrder("web", "2"))

	stdout, stderr, err := executeRootCaptured("orders", "load", "--dry-run", "--file", file, "--db-url", readOnly)

	require.NoError(t, err, stderr)
	assert.Equal(t, "dry run: nothing was saved\norders read: 2\nwould be saved: 2\nalready saved: 0\nrefused: 0\n"+
		"paid from 2026-12-01T21:03:00Z to 2026-12-01T21:03:00Z\nshop \"web\": 2 orders, none saved yet\n", stdout)
	assert.Equal(t, [2]int{0, 0}, savedOrders(t, pool), "rows in orders and order_items")

	_, _, err = executeRootCaptured("orders", "load", "--file", file, "--db-url", readOnly)
	require.ErrorContains(t, err, "SQLSTATE 25006", "control: a load in the same read-only sessions")
}

func TestOrdersLoad_ASignalFinishesTheOrderInHand(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			keepSignalAlive(t, sig)
			pool := newOrdersEnv(t)
			held, err := pool.Begin(t.Context())
			require.NoError(t, err)
			t.Cleanup(func() { _ = held.Rollback(context.Background()) })
			// Blocks an insert and lets a read through.
			_, err = held.Exec(t.Context(), "LOCK TABLE orders IN SHARE MODE")
			require.NoError(t, err)
			file := orderFile(t, goodOrder("web", "1"), goodOrder("web", "2"))
			var stdout, stderr syncBuffer
			root := newRootCmd()
			root.SetOut(&stdout)
			root.SetErr(&stderr)
			root.SetArgs([]string{"orders", "load", "--file", file, "--db-url", pgContainer.DSN + "&application_name=mlm1372"})
			done := make(chan error, 1)
			go func() { done <- root.Execute() }()
			for deadline, waiting := time.Now().Add(10*time.Second), 0; waiting != 1; time.Sleep(5 * time.Millisecond) {
				require.NoError(t, pool.QueryRow(t.Context(), `SELECT count(*) FROM pg_stat_activity
					WHERE application_name = 'mlm1372' AND wait_event_type = 'Lock'`).Scan(&waiting))
				require.True(t, waiting == 1 || time.Now().Before(deadline), "after 10 seconds, saves waiting on a lock: %d, expected 1", waiting)
			}

			require.NoError(t, syscall.Kill(syscall.Getpid(), sig))
			awaitText(t, &stderr, loadStoppingText)
			require.NoError(t, held.Rollback(t.Context()))
			err = awaitDone(t, done, 10*time.Second)

			require.EqualError(t, err, "stopped before line 2: context canceled")
			assert.Equal(t, "orders read: 1\nsaved: 1\nalready saved: 0\nrefused: 0\npaid from 2026-12-01T21:03:00Z to 2026-12-01T21:03:00Z\n"+
				"shop \"web\": 1 order, none saved before this load\n"+
				"The load stopped early. Load the same file again. It counts an order that is already saved as already saved.\n", stdout.String())
			assert.Equal(t, [2]int{1, 1}, savedOrders(t, pool), "rows in orders and order_items")
			_, err = commerce.NewPostgresOrders(pool).Get(t.Context(), "web", "1")
			assert.NoError(t, err)
		})
	}
}
