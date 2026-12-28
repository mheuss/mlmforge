package commerce

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newTestRefunds returns a refund store over a database that holds testOrder("A-1").
func newTestRefunds(t *testing.T) (*PostgresRefunds, *PostgresOrders, *pgxpool.Pool) {
	t.Helper()
	orders, pool := newTestOrders(t)
	mustSave(t, orders, testOrder("A-1"))
	return NewPostgresRefunds(pool), orders, pool
}

// listAll reads the refunds and chargebacks of the year that starts at december.
func listAll(t *testing.T, s *PostgresRefunds) []DistributorRefunds {
	t.Helper()
	list, err := s.Refunds(context.Background(), december, december.AddDate(1, 0, 0))
	require.NoError(t, err)
	return list
}

// execer runs a statement on a pool or in a transaction.
type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// addRefundRow writes a refund of 1 USD without the store.
func addRefundRow(t *testing.T, db execer, shop, order, id string, at time.Time) {
	t.Helper()
	_, err := db.Exec(context.Background(), `INSERT INTO order_refunds (shop_id, id, order_id, amount, currency, reason, refunded_at)
		VALUES ($1, $2, $3, 1, 'USD', '', $4)`, shop, id, order, at)
	require.NoError(t, err)
}

// addChargebackRow writes a chargeback of 1 USD without the store.
func addChargebackRow(t *testing.T, db execer, shop, order, id string, at time.Time) {
	t.Helper()
	_, err := db.Exec(context.Background(), `INSERT INTO order_chargebacks (shop_id, gateway_dispute_id, order_id, amount, currency, reason, charged_back_at)
		VALUES ($1, $2, $3, 1, 'USD', '', $4)`, shop, id, order, at)
	require.NoError(t, err)
}

// idsOf names each record in list as distributor, shop and ID. A distributor is
// named by the first letter of the UUID.
func idsOf(list []DistributorRefunds) (refunds, chargebacks []string) {
	for _, d := range list {
		for _, r := range d.Refunds {
			refunds = append(refunds, d.UserID[:1]+" "+r.Refund.ShopID+" "+r.Refund.RefundID)
		}
		for _, c := range d.Chargebacks {
			chargebacks = append(chargebacks, d.UserID[:1]+" "+c.Chargeback.ShopID+" "+c.Chargeback.GatewayDisputeID)
		}
	}
	return refunds, chargebacks
}

// racingRefunds returns a store whose sessions carry a name. They are at the given
// isolation level unless a transaction asks for another one.
func racingRefunds(t *testing.T, isolation string) (*PostgresRefunds, string) {
	t.Helper()
	ctx := context.Background()
	app := "mlm1373-" + uuid.NewString()
	cfg, err := pgxpool.ParseConfig(pgContainer.DSN)
	require.NoError(t, err)
	cfg.ConnConfig.RuntimeParams["application_name"] = app
	cfg.ConnConfig.RuntimeParams["default_transaction_isolation"] = isolation
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	var level string
	require.NoError(t, pool.QueryRow(ctx, "SHOW transaction_isolation").Scan(&level))
	require.Equal(t, isolation, level, "SHOW transaction_isolation")
	return NewPostgresRefunds(pool), app
}

// requireOneWaiting returns when one session named app waits for a lock.
func requireOneWaiting(t *testing.T, pool *pgxpool.Pool, app string) {
	t.Helper()
	for deadline, waiting := time.Now().Add(10*time.Second), 0; waiting != 1; time.Sleep(5 * time.Millisecond) {
		require.NoError(t, pool.QueryRow(context.Background(), `SELECT count(*) FROM pg_stat_activity
			WHERE application_name = $1 AND wait_event_type = 'Lock'`, app).Scan(&waiting))
		require.True(t, waiting == 1 || time.Now().Before(deadline), "after 10 seconds, sessions named %q waiting on a lock: %d, expected 1", app, waiting)
	}
}

func TestPostgresRefunds_ListsByDistributorThenTimeThenShopThenID(t *testing.T) {
	s, orders, pool := newTestRefunds(t)
	bobs, carols, phone := testOrder("B-1"), testOrder("C-1"), testOrder("A-1")
	bobs.UserID, carols.UserID, phone.UserID, phone.ShopID = bob, carol, bob, "phone"
	for _, o := range []OrderCompleted{bobs, carols, phone} {
		mustSave(t, orders, o)
	}
	at := december.AddDate(0, 0, 5)
	for _, row := range []struct {
		shop, order, id string
		at              time.Time
	}{
		{"web", "C-1", "8", at.Add(-3 * time.Hour)}, {"web", "B-1", "7", at.Add(-2 * time.Hour)}, {"phone", "A-1", "9", at.Add(-2 * time.Hour)},
		{"web", "A-1", "2", at}, {"web", "A-1", "3", at}, {"web", "A-1", "1", at}, {"web", "A-1", "4", at.Add(-time.Hour)},
		{"web", "B-1", "5", at}, {"phone", "A-1", "1", at},
	} {
		addRefundRow(t, pool, row.shop, row.order, row.id, row.at)
		addChargebackRow(t, pool, row.shop, row.order, row.id, row.at)
	}

	refunds, chargebacks := idsOf(listAll(t, s))

	want := []string{"a web 4", "a web 1", "a web 2", "a web 3", "b phone 9", "b web 7", "b phone 1", "b web 5", "c web 8"}
	assert.Equal(t, want, refunds)
	assert.Equal(t, want, chargebacks)
}

func TestPostgresRefunds_ListsADistributorWithOneKind(t *testing.T) {
	s, orders, pool := newTestRefunds(t)
	bobs := testOrder("B-1")
	bobs.UserID = bob
	mustSave(t, orders, bobs)
	addRefundRow(t, pool, "web", "B-1", "R-1", december.AddDate(0, 0, 5))
	addChargebackRow(t, pool, "web", "A-1", "D-1", december.AddDate(0, 0, 5))

	list := listAll(t, s)

	require.Len(t, list, 2)
	refunds, chargebacks := idsOf(list)
	assert.Equal(t, []string{"b web R-1"}, refunds)
	assert.Equal(t, []string{"a web D-1"}, chargebacks)
}

func TestPostgresRefunds_ListIncludesTheStartAndNotTheEnd(t *testing.T) {
	s, _, pool := newTestRefunds(t)
	start, end := december.AddDate(0, 0, 10), december.AddDate(0, 0, 20)
	for id, at := range map[string]time.Time{"before": start.Add(-time.Microsecond), "start": start, "last": end.Add(-time.Microsecond), "end": end} {
		addRefundRow(t, pool, "web", "A-1", id, at)
		addChargebackRow(t, pool, "web", "A-1", id, at)
	}

	list, err := s.Refunds(context.Background(), start, end)

	require.NoError(t, err)
	refunds, chargebacks := idsOf(list)
	assert.Equal(t, []string{"a web start", "a web last"}, refunds)
	assert.Equal(t, []string{"a web start", "a web last"}, chargebacks)
	none, err := s.Refunds(context.Background(), end.Add(time.Hour), end.Add(2*time.Hour))
	require.NoError(t, err)
	assert.Equal(t, []DistributorRefunds{}, none)
}

func TestPostgresRefunds_ListRefusesABadRange(t *testing.T) {
	s, _, _ := newTestRefunds(t)
	for says, times := range map[string][2]time.Time{
		"both have to be set": {{}, december},
		"is not after":        {december, december},
		"the year has to be":  {december, time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)},
	} {
		_, err := s.Refunds(context.Background(), times[0], times[1])
		assert.ErrorContains(t, err, "list refunds: ")
		assert.ErrorContains(t, err, says)
	}
}

func TestPostgresRefunds_ListShowsOneMoment(t *testing.T) {
	s, _, pool := newTestRefunds(t)
	ctx := context.Background()
	addRefundRow(t, pool, "web", "A-1", "R-1", december.AddDate(0, 0, 5))
	racing, app := racingRefunds(t, "read committed")
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	// The lock stops the read between its two queries.
	_, err = tx.Exec(ctx, "LOCK TABLE order_chargebacks IN ACCESS EXCLUSIVE MODE")
	require.NoError(t, err)

	type outcome struct {
		list []DistributorRefunds
		err  error
	}
	done := make(chan outcome, 1)
	go func() {
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		list, err := racing.Refunds(ctx, december, december.AddDate(1, 0, 0))
		done <- outcome{list, err}
	}()
	requireOneWaiting(t, pool, app)
	addChargebackRow(t, tx, "web", "A-1", "D-1", december.AddDate(0, 0, 5))
	require.NoError(t, tx.Commit(ctx))
	read := <-done

	require.NoError(t, read.err)
	refunds, chargebacks := idsOf(read.list)
	assert.Equal(t, []string{"a web R-1"}, refunds)
	assert.Empty(t, chargebacks, "chargebacks in a read that started before the commit")
	_, chargebacks = idsOf(listAll(t, s))
	assert.Equal(t, []string{"a web D-1"}, chargebacks, "chargebacks in a read that starts after the commit")
}
