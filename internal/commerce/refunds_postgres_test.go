package commerce

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mlmforge/mlmforge/internal/dec"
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
	// The lock makes the read of the chargebacks wait for the commit below.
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

func mustChargeBack(t *testing.T, s *PostgresRefunds, c OrderChargedBack) SavedChargeback {
	t.Helper()
	saved, already, err := s.SaveChargeback(context.Background(), c)
	require.NoError(t, err)
	require.False(t, already, "the alreadySaved result for chargeback %s", c.GatewayDisputeID)
	return saved
}

func countRefundRows(t *testing.T, pool *pgxpool.Pool) (refunds, items, chargebacks int) {
	t.Helper()
	require.NoError(t, pool.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM order_refunds),
		(SELECT count(*) FROM order_refund_items), (SELECT count(*) FROM order_chargebacks)`).Scan(&refunds, &items, &chargebacks))
	return refunds, items, chargebacks
}

func TestPostgresRefunds_ChargebackReadsBackEveryField(t *testing.T) {
	s, _, _ := newTestRefunds(t)

	saved := mustChargeBack(t, s, testChargeback("D-1"))

	want := testChargeback("D-1")
	want.UserID = alice
	assert.Equal(t, want, saved.Chargeback)
	assert.False(t, saved.SavedAt.IsZero())
	assert.Equal(t, []DistributorRefunds{{UserID: alice, Chargebacks: []SavedChargeback{saved}}}, listAll(t, s))
}

func TestPostgresRefunds_ResentChargebackChangesNothing(t *testing.T) {
	s, _, pool := newTestRefunds(t)
	saved := mustChargeBack(t, s, testChargeback("D-1"))

	for _, resent := range []OrderChargedBack{testChargeback("D-1"), saved.Chargeback} {
		again, already, err := s.SaveChargeback(context.Background(), resent)
		require.NoError(t, err)
		assert.True(t, already)
		assert.Equal(t, saved, again)
	}

	_, _, chargebacks := countRefundRows(t, pool)
	assert.Equal(t, 1, chargebacks, "rows in order_chargebacks")
	assert.Equal(t, []DistributorRefunds{{UserID: alice, Chargebacks: []SavedChargeback{saved}}}, listAll(t, s))
}

func TestPostgresRefunds_RefusesOtherContentUnderASavedDisputeID(t *testing.T) {
	s, orders, _ := newTestRefunds(t)
	mustSave(t, orders, testOrder("A-2"))
	saved := mustChargeBack(t, s, testChargeback("D-1"))
	for _, tc := range changedChargebacks() {
		changed := testChargeback("D-1")
		tc.change(&changed)

		_, _, err := s.SaveChargeback(context.Background(), changed)

		var conflict *RefundConflictError
		require.ErrorAs(t, err, &conflict, tc.name)
		assert.Equal(t, &RefundConflictError{Kind: "chargeback", ID: "D-1", ShopID: "web", Fields: tc.fields}, conflict, tc.name)
		assert.EqualError(t, err, conflict.Error(), tc.name)
	}
	for _, tc := range brokenChargebacks() {
		malformed := testChargeback("D-1")
		tc.change(&malformed)
		_, _, err := s.SaveChargeback(context.Background(), malformed)
		var refused *OrderRefusedError
		assert.ErrorAs(t, err, &refused, "%s, under a saved ID", tc.name)
	}
	assert.Equal(t, []DistributorRefunds{{UserID: alice, Chargebacks: []SavedChargeback{saved}}}, listAll(t, s))
}

func TestPostgresRefunds_RefusesAChargebackThatBreaksARule(t *testing.T) {
	s, _, pool := newTestRefunds(t)
	for _, tc := range append(brokenChargebacks(), mismatchedChargebacks()...) {
		c := testChargeback("D-1")
		tc.change(&c)

		_, _, err := s.SaveChargeback(context.Background(), c)

		assert.ErrorContains(t, err, tc.says, tc.name)
		var refused *OrderRefusedError
		assert.ErrorAs(t, err, &refused, tc.name)
	}
	ctx := context.Background()
	_, err := pool.Exec(ctx, "ALTER TABLE order_chargebacks ADD CONSTRAINT refuse_d1 CHECK (gateway_dispute_id <> 'D-1')")
	require.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		_, err := pool.Exec(ctx, "ALTER TABLE order_chargebacks DROP CONSTRAINT refuse_d1")
		assert.NoError(t, err)
	})
	_, _, err = s.SaveChargeback(ctx, testChargeback("D-1"))
	var refused *OrderRefusedError
	require.ErrorAs(t, err, &refused, "the error from saving a chargeback that breaks refuse_d1")
	assert.Contains(t, refused.Problem, `constraint "refuse_d1"`)

	_, _, chargebacks := countRefundRows(t, pool)
	assert.Equal(t, 0, chargebacks, "rows in order_chargebacks")
}

func TestPostgresRefunds_RefusesAChargebackWhoseOrderIsNotSaved(t *testing.T) {
	s, orders, _ := newTestRefunds(t)
	c := testChargeback("D-1")
	c.OrderID = "A-2"

	_, _, err := s.SaveChargeback(context.Background(), c)

	assert.ErrorIs(t, err, ErrOrderNotFound)
	assert.EqualError(t, err, `save chargeback "D-1" from shop "web": order "A-2": order not found`)
	mustSave(t, orders, testOrder("A-2"))
	mustChargeBack(t, s, c)

	c.OrderID = "A-3"
	_, _, err = s.SaveChargeback(context.Background(), c)
	var conflict *RefundConflictError
	assert.ErrorAs(t, err, &conflict, "a saved ID sent again for an order that is not saved")
}

func TestPostgresRefunds_TwoChargebacksAtOnce(t *testing.T) {
	otherOrder := testChargeback("D-1")
	otherOrder.OrderID = "A-2"
	for name, tc := range map[string]struct {
		second OrderChargedBack
		says   string // The end of the error. Empty when the second one is already saved
	}{
		"one chargeback twice":  {testChargeback("D-1"), ""},
		"one ID for two orders": {otherOrder, "already saved with other content in: OrderID"},
	} {
		t.Run(name, func(t *testing.T) {
			_, orders, pool := newTestRefunds(t)
			bobs := testOrder("A-2")
			bobs.UserID = bob
			mustSave(t, orders, bobs)
			ctx := context.Background()
			racing, app := racingRefunds(t, "repeatable read")
			tx, err := pool.Begin(ctx)
			require.NoError(t, err)
			t.Cleanup(func() { _ = tx.Rollback(ctx) })
			_, _, err = saveChargeback(ctx, tx, testChargeback("D-1"))
			require.NoError(t, err)

			type outcome struct {
				already bool
				err     error
			}
			done := make(chan outcome, 1)
			go func() {
				ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
				defer cancel()
				_, already, err := racing.SaveChargeback(ctx, tc.second)
				done <- outcome{already, err}
			}()
			requireOneWaiting(t, pool, app)
			require.NoError(t, tx.Commit(ctx))
			second := <-done

			if tc.says != "" {
				require.Error(t, second.err)
				assert.True(t, strings.HasSuffix(second.err.Error(), tc.says), "the error is %q; expected it to end with %q", second.err, tc.says)
			} else {
				require.NoError(t, second.err)
				assert.True(t, second.already, "the alreadySaved result")
			}
			_, _, chargebacks := countRefundRows(t, pool)
			assert.Equal(t, 1, chargebacks, "rows in order_chargebacks")
		})
	}
}

func TestPostgresRefunds_ALostDatabaseIsNotARefusedChargeback(t *testing.T) {
	s, _, pool := newTestRefunds(t)
	pool.Close()

	_, _, err := s.SaveChargeback(context.Background(), testChargeback("D-1"))

	require.Error(t, err)
	var refused *OrderRefusedError
	assert.False(t, errors.As(err, &refused), "SaveChargeback returned a refusal: %v", err)
	assert.NotErrorIs(t, err, ErrOrderNotFound)
}

func mustRefund(t *testing.T, s *PostgresRefunds, r OrderRefunded) SavedRefund {
	t.Helper()
	saved, already, err := s.SaveRefund(context.Background(), r)
	require.NoError(t, err)
	require.False(t, already, "the alreadySaved result for refund %s", r.RefundID)
	return saved
}

// moneyOnly returns a refund of an amount with no items.
func moneyOnly(id, amount string) OrderRefunded {
	r := testRefund(id)
	r.RefundAmount, r.Items = dec.MustParse(amount), nil
	return r
}

// unitsOnly returns a refund of units of line 1 with no money.
func unitsOnly(id string, units int) OrderRefunded {
	r := testRefund(id)
	r.RefundAmount = dec.MustParse("0")
	r.Items = []RefundItem{{Line: 1, ProductID: "p1", Quantity: units, Amount: dec.MustParse("0")}}
	return r
}

func TestPostgresRefunds_RefundReadsBackEveryField(t *testing.T) {
	s, _, pool := newTestRefunds(t)
	var before, after time.Time
	require.NoError(t, pool.QueryRow(context.Background(), "SELECT clock_timestamp()").Scan(&before))

	saved := mustRefund(t, s, testRefund("R-1"))

	require.NoError(t, pool.QueryRow(context.Background(), "SELECT clock_timestamp()").Scan(&after))
	assert.Equal(t, withOrderFields(testRefund("R-1")), saved.Refund)
	assert.False(t, saved.SavedAt.Before(before) || saved.SavedAt.After(after), "saved at %s; expected a time from %s to %s", saved.SavedAt, before, after)
	assert.Equal(t, []DistributorRefunds{{UserID: alice, Refunds: []SavedRefund{saved}}}, listAll(t, s))
}

func TestPostgresRefunds_ReadsTheItemsByLine(t *testing.T) {
	s, _, pool := newTestRefunds(t)
	ctx := context.Background()
	saved := mustRefund(t, s, testRefund("R-1"))
	require.Len(t, saved.Refund.Items, 2)
	// The update moves line 1 behind line 2 in the table.
	_, err := pool.Exec(ctx, "UPDATE order_refund_items SET quantity = quantity WHERE line_no = 1")
	require.NoError(t, err)
	// With these plans off, the rows come back in table order unless they are sorted.
	cfg, err := pgxpool.ParseConfig(pgContainer.DSN)
	require.NoError(t, err)
	for _, plan := range []string{"indexscan", "bitmapscan", "hashjoin", "mergejoin"} {
		cfg.ConnConfig.RuntimeParams["enable_"+plan] = "off"
	}
	tableOrder, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(tableOrder.Close)
	reader := NewPostgresRefunds(tableOrder)

	again, already, err := reader.SaveRefund(ctx, testRefund("R-1"))

	assert.NoError(t, err, "the refund sent again")
	assert.True(t, already, "the alreadySaved result")
	assert.Equal(t, saved, again, "the refund sent again")
	assert.Equal(t, []DistributorRefunds{{UserID: alice, Refunds: []SavedRefund{saved}}}, listAll(t, reader), "the list")
}

func TestPostgresRefunds_KeepsAnAmountExact(t *testing.T) {
	s, orders, _ := newTestRefunds(t)
	large := testOrder("A-2")
	large.Total = dec.MustParse("123456789012.0123456789")
	mustSave(t, orders, large)
	r := moneyOnly("R-1", "123456789012.0123456789")
	r.OrderID = "A-2"

	mustRefund(t, s, r)

	assert.Equal(t, "123456789012.0123456789", listAll(t, s)[0].Refunds[0].Refund.RefundAmount.String())
}

func TestPostgresRefunds_ResentRefundChangesNothing(t *testing.T) {
	whole := testRefund("R-1")
	whole.RefundAmount, whole.Items[0].Quantity = dec.MustParse("71.42"), 3
	asSaved := withOrderFields(whole)
	for name, resent := range map[string]OrderRefunded{"as first sent": whole, "as saved": asSaved} {
		t.Run(name, func(t *testing.T) {
			s, _, pool := newTestRefunds(t)
			saved := mustRefund(t, s, whole)

			again, already, err := s.SaveRefund(context.Background(), resent)

			require.NoError(t, err)
			assert.True(t, already)
			assert.Equal(t, saved, again)
			refunds, items, _ := countRefundRows(t, pool)
			assert.Equal(t, []int{1, 2}, []int{refunds, items}, "rows in order_refunds and order_refund_items")
			assert.Equal(t, []DistributorRefunds{{UserID: alice, Refunds: []SavedRefund{saved}}}, listAll(t, s))
		})
	}
}

func TestPostgresRefunds_RefusesOtherContentUnderASavedRefundID(t *testing.T) {
	for _, tc := range changedRefunds() {
		t.Run(tc.name, func(t *testing.T) {
			s, orders, _ := newTestRefunds(t)
			mustSave(t, orders, testOrder("A-2"))
			saved := mustRefund(t, s, testRefund("R-1"))
			changed := testRefund("R-1")
			tc.change(&changed)

			_, _, err := s.SaveRefund(context.Background(), changed)

			var conflict *RefundConflictError
			require.ErrorAs(t, err, &conflict)
			assert.Equal(t, &RefundConflictError{Kind: "refund", ID: "R-1", ShopID: "web", Fields: tc.fields}, conflict)
			assert.EqualError(t, err, conflict.Error())
			assert.Equal(t, []DistributorRefunds{{UserID: alice, Refunds: []SavedRefund{saved}}}, listAll(t, s))
		})
	}
}

func TestPostgresRefunds_RefusesARefundThatBreaksARule(t *testing.T) {
	s, _, pool := newTestRefunds(t)
	for _, tc := range append(brokenRefunds(), mismatchedRefunds()...) {
		r := testRefund("R-1")
		tc.change(&r)

		_, _, err := s.SaveRefund(context.Background(), r)

		assert.ErrorContains(t, err, tc.says, tc.name)
		var refused *OrderRefusedError
		assert.ErrorAs(t, err, &refused, tc.name)
		refunds, items, _ := countRefundRows(t, pool)
		assert.Equal(t, []int{0, 0}, []int{refunds, items}, "%s: rows in order_refunds and order_refund_items", tc.name)
	}

	mustRefund(t, s, testRefund("R-1"))
	for _, tc := range brokenRefunds() {
		r := testRefund("R-1")
		tc.change(&r)
		_, _, err := s.SaveRefund(context.Background(), r)
		var refused *OrderRefusedError
		assert.ErrorAs(t, err, &refused, "%s, under a saved ID", tc.name)
	}
}

func TestPostgresRefunds_RefusesARefundWhoseOrderIsNotSaved(t *testing.T) {
	s, orders, _ := newTestRefunds(t)
	ctx := context.Background()
	r := testRefund("R-1")
	r.OrderID = "A-2"

	_, _, err := s.SaveRefund(ctx, r)

	assert.ErrorIs(t, err, ErrOrderNotFound)
	assert.EqualError(t, err, `save refund "R-1" from shop "web": order "A-2": order not found`)
	var refused *OrderRefusedError
	assert.False(t, errors.As(err, &refused), "the error is an *OrderRefusedError: %v", err)
	mustSave(t, orders, testOrder("A-2"))
	mustRefund(t, s, r)

	r.OrderID = "A-3"
	_, _, err = s.SaveRefund(ctx, r)
	var conflict *RefundConflictError
	assert.ErrorAs(t, err, &conflict, "a saved ID sent again for an order that is not saved")
}

// txWithHook runs after once, when its first Exec returns.
type txWithHook struct {
	pgx.Tx
	after func()
}

func (tx *txWithHook) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tag, err := tx.Tx.Exec(ctx, sql, args...)
	if tx.after != nil {
		tx.after()
		tx.after = nil
	}
	return tag, err
}

func TestPostgresRefunds_RefusesARefundWhoseOrderIsSavedAfterTheLock(t *testing.T) {
	_, orders, pool := newTestRefunds(t)
	ctx := context.Background()
	r := moneyOnly("R-1", "1")
	r.OrderID = "A-2"
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	hooked := &txWithHook{Tx: tx, after: func() { mustSave(t, orders, testOrder("A-2")) }}

	_, _, err = saveRefund(ctx, hooked, r)

	assert.Nil(t, hooked.after, "the order was not saved during the refund")
	assert.ErrorIs(t, err, ErrOrderNotFound)
}

func TestPostgresRefunds_SavesEachShapeOfRefund(t *testing.T) {
	s, _, _ := newTestRefunds(t)
	keptProduct := testRefund("R-4")
	keptProduct.RefundAmount = dec.MustParse("1")
	keptProduct.Items = []RefundItem{{Line: 1, ProductID: "p1", Quantity: 0, Amount: dec.MustParse("1")}}

	for _, r := range []OrderRefunded{testRefund("R-1"), moneyOnly("R-2", "2.50"), unitsOnly("R-3", 1), keptProduct} {
		mustRefund(t, s, r)
	}

	got := listAll(t, s)[0].Refunds
	require.Len(t, got, 4)
	shapes := map[string][]int{}
	for _, saved := range got {
		units := 0
		for _, item := range saved.Refund.Items {
			units += item.Quantity
		}
		shapes[saved.Refund.RefundID+" "+saved.Refund.RefundAmount.String()] = []int{len(saved.Refund.Items), units}
	}
	assert.Equal(t, map[string][]int{"R-1 24.99": {2, 2}, "R-2 2.5": {0, 0}, "R-3 0": {1, 1}, "R-4 1": {1, 0}}, shapes, "items and units of each refund")
}

func TestPostgresRefunds_TakesTheCVFromTheLine(t *testing.T) {
	s, orders, _ := newTestRefunds(t)
	twice := testOrder("A-2")
	twice.Items[1].ProductID, twice.Items[1].CVPoints = "p1", dec.MustParse("4.5")
	mustSave(t, orders, twice)
	r := testRefund("R-1")
	r.OrderID = "A-2"
	r.Items = []RefundItem{{Line: 2, ProductID: "p1", Quantity: 1, Amount: dec.MustParse("5")}}

	saved := mustRefund(t, s, r)

	assert.Equal(t, "4.5", saved.Refund.Items[0].CVPoints.String())
	assert.Equal(t, "4.5", listAll(t, s)[0].Refunds[0].Refund.Items[0].CVPoints.String())
}

func TestPostgresRefunds_SavesNoRefundWhenAnItemIsRefused(t *testing.T) {
	s, _, pool := newTestRefunds(t)
	ctx := context.Background()
	_, err := pool.Exec(ctx, "ALTER TABLE order_refund_items ADD CONSTRAINT refuse_line_2 CHECK (line_no <> 2)")
	require.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		_, err := pool.Exec(ctx, "ALTER TABLE order_refund_items DROP CONSTRAINT refuse_line_2")
		assert.NoError(t, err)
	})

	_, _, err = s.SaveRefund(ctx, testRefund("R-1"))

	var refused *OrderRefusedError
	require.ErrorAs(t, err, &refused)
	assert.ErrorContains(t, err, `constraint "refuse_line_2"`)
	refunds, items, _ := countRefundRows(t, pool)
	assert.Equal(t, []int{0, 0}, []int{refunds, items}, "rows in order_refunds and order_refund_items")
}

func TestPostgresRefunds_TwoRefundsAtOnce(t *testing.T) {
	commit := func(tx pgx.Tx) error { return tx.Commit(context.Background()) }
	rollback := func(tx pgx.Tx) error { return tx.Rollback(context.Background()) }
	otherOrder := testRefund("R-1")
	otherOrder.OrderID = "A-2"
	for name, tc := range map[string]struct {
		first, second OrderRefunded
		finish        func(tx pgx.Tx) error
		says          string // The end of the error. Empty when the second refund is saved or already saved
		already       bool
	}{
		"units for one of them": {unitsOnly("R-1", 2), unitsOnly("R-2", 2), commit, "brings the units refunded on that line to 4; the order has 3", false},
		"the first rolls back":  {unitsOnly("R-1", 2), unitsOnly("R-2", 2), rollback, "", false},
		"money for one of them": {moneyOnly("R-1", "50"), moneyOnly("R-2", "50"), commit, "brings the refunds of the order to 100; its total is 71.42", false},
		"one refund twice":      {moneyOnly("R-1", "50"), moneyOnly("R-1", "50"), commit, "", true},
		"one ID for two orders": {testRefund("R-1"), otherOrder, commit, "already saved with other content in: OrderID", false},
	} {
		t.Run(name, func(t *testing.T) {
			_, orders, pool := newTestRefunds(t)
			bobs := testOrder("A-2")
			bobs.UserID, bobs.Items[0].CVPoints = bob, dec.MustParse("20")
			mustSave(t, orders, bobs)
			ctx := context.Background()
			racing, app := racingRefunds(t, "repeatable read")
			tx, err := pool.Begin(ctx)
			require.NoError(t, err)
			t.Cleanup(func() { _ = tx.Rollback(ctx) })
			_, _, err = saveRefund(ctx, tx, tc.first)
			require.NoError(t, err)

			type outcome struct {
				already bool
				err     error
			}
			done := make(chan outcome, 1)
			go func() {
				ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
				defer cancel()
				_, already, err := racing.SaveRefund(ctx, tc.second)
				done <- outcome{already, err}
			}()
			requireOneWaiting(t, pool, app)
			require.NoError(t, tc.finish(tx))
			second := <-done

			if tc.says != "" {
				require.Error(t, second.err)
				assert.True(t, strings.HasSuffix(second.err.Error(), tc.says), "the error is %q; expected it to end with %q", second.err, tc.says)
			} else {
				require.NoError(t, second.err)
				assert.Equal(t, tc.already, second.already, "the alreadySaved result")
			}
			refunds, _, _ := countRefundRows(t, pool)
			assert.Equal(t, 1, refunds, "rows in order_refunds")
		})
	}
}

func TestPostgresRefunds_ChargebackHasNoLimit(t *testing.T) {
	s, _, _ := newTestRefunds(t)
	whole := testRefund("R-1")
	whole.RefundAmount, whole.Items[0].Quantity = dec.MustParse("71.42"), 3
	mustRefund(t, s, whole)
	large := testChargeback("D-1")
	large.ChargebackAmount = dec.MustParse("150")

	mustChargeBack(t, s, large)
	mustChargeBack(t, s, testChargeback("D-2"))

	assert.Len(t, listAll(t, s)[0].Chargebacks, 2)
}

func TestPostgresRefunds_TouchOnlyTheOrderOfTheirShop(t *testing.T) {
	s, orders, _ := newTestRefunds(t)
	ctx := context.Background()
	web, phone := testOrder("1001"), testOrder("1001")
	phone.ShopID, phone.UserID = "phone", bob
	for _, o := range []OrderCompleted{web, phone} {
		mustSave(t, orders, o)
	}
	r, c := testRefund("R-1"), testChargeback("D-1")
	r.OrderID, r.ShopID, c.OrderID, c.ShopID = "1001", "phone", "1001", "phone"

	refund, chargeback := mustRefund(t, s, r), mustChargeBack(t, s, c)

	assert.Equal(t, []DistributorRefunds{{UserID: bob, Refunds: []SavedRefund{refund}, Chargebacks: []SavedChargeback{chargeback}}}, listAll(t, s))
	for _, o := range []OrderCompleted{web, phone} {
		got, err := orders.Get(ctx, o.ShopID, "1001")
		require.NoError(t, err)
		assert.Equal(t, o, got.Order)
	}
	r.ShopID, c.ShopID = "web", "web"
	webRefund, webChargeback := mustRefund(t, s, r), mustChargeBack(t, s, c)
	assert.Equal(t, []DistributorRefunds{
		{UserID: alice, Refunds: []SavedRefund{webRefund}, Chargebacks: []SavedChargeback{webChargeback}},
		{UserID: bob, Refunds: []SavedRefund{refund}, Chargebacks: []SavedChargeback{chargeback}},
	}, listAll(t, s), "the same IDs in two shops")
}

func TestPostgresRefunds_LeaveVolumeAlone(t *testing.T) {
	s, orders, _ := newTestRefunds(t)
	ctx := context.Background()
	before, err := orders.Volume(ctx, december, december.AddDate(0, 1, 0))
	require.NoError(t, err)
	require.Len(t, before, 1)

	mustRefund(t, s, testRefund("R-1"))
	mustChargeBack(t, s, testChargeback("D-1"))

	after, err := orders.Volume(ctx, december, december.AddDate(0, 1, 0))
	require.NoError(t, err)
	assert.Equal(t, before, after)
}

func TestPostgresRefunds_ALostDatabaseIsNotARefusedRefund(t *testing.T) {
	s, _, pool := newTestRefunds(t)
	pool.Close()

	_, _, err := s.SaveRefund(context.Background(), testRefund("R-1"))

	require.Error(t, err)
	var refused *OrderRefusedError
	assert.False(t, errors.As(err, &refused), "SaveRefund returned a refusal: %v", err)
	assert.NotErrorIs(t, err, ErrOrderNotFound)
}

func TestPostgresRefunds_RefusesMoreUnitsThanTheLineSold(t *testing.T) {
	s, orders, pool := newTestRefunds(t)
	mustRefund(t, s, unitsOnly("R-1", 1))
	mustRefund(t, s, unitsOnly("R-2", 2))

	_, _, err := s.SaveRefund(context.Background(), unitsOnly("R-3", 1))

	assert.EqualError(t, err, `save refund "R-3" from shop "web": line 1 Quantity 1 brings the units refunded on that line to 4; the order has 3`)
	var refused *OrderRefusedError
	assert.ErrorAs(t, err, &refused)
	refunds, items, _ := countRefundRows(t, pool)
	assert.Equal(t, []int{2, 2}, []int{refunds, items}, "rows in order_refunds and order_refund_items")

	mustSave(t, orders, testOrder("A-2"))
	first, second := testRefund("R-4"), testRefund("R-5")
	first.OrderID, second.OrderID = "A-2", "A-2"
	mustRefund(t, s, first)
	_, _, err = s.SaveRefund(context.Background(), second)
	assert.ErrorContains(t, err, "line 2 Quantity 1 brings the units refunded on that line to 2; the order has 1")
}

func TestPostgresRefunds_CountsOnlyTheRefundsOfTheSameOrder(t *testing.T) {
	s, orders, _ := newTestRefunds(t)
	phone := testOrder("A-1")
	phone.ShopID = "phone"
	for _, o := range []OrderCompleted{phone, testOrder("A-2")} {
		mustSave(t, orders, o)
	}
	for _, name := range [][2]string{{"web", "A-1"}, {"phone", "A-1"}, {"web", "A-2"}} {
		r := testRefund("R-" + name[1])
		r.ShopID, r.OrderID, r.RefundAmount, r.Items[0].Quantity = name[0], name[1], dec.MustParse("71.42"), 3
		mustRefund(t, s, r)
	}
}

func TestPostgresRefunds_RefusesMoreMoneyThanTheOrderTotal(t *testing.T) {
	s, _, pool := newTestRefunds(t)
	mustRefund(t, s, moneyOnly("R-1", "50"))
	mustRefund(t, s, moneyOnly("R-2", "21.42"))

	_, _, err := s.SaveRefund(context.Background(), moneyOnly("R-3", "0.01"))

	assert.EqualError(t, err, `save refund "R-3" from shop "web": RefundAmount 0.01 brings the refunds of the order to 71.43; its total is 71.42`)
	var refused *OrderRefusedError
	assert.ErrorAs(t, err, &refused)
	refunds, _, _ := countRefundRows(t, pool)
	assert.Equal(t, 2, refunds, "rows in order_refunds")
}

func TestPostgresRefunds_AddsUpTheLargestValues(t *testing.T) {
	s, orders, _ := newTestRefunds(t)
	o := orderAtTheLimits()
	mustSave(t, orders, o)
	whole := unitsOnly("R-1", math.MaxInt32)
	whole.ShopID, whole.OrderID, whole.RefundAmount, whole.RefundedAt = o.ShopID, o.OrderID, o.Total, o.CompletedAt
	whole.Items[0].ProductID = o.Items[0].ProductID
	mustRefund(t, s, whole)
	units, money := whole, whole
	units.RefundID, units.RefundAmount = "R-2", dec.MustParse("0")
	money.RefundID, money.RefundAmount, money.Items = "R-3", dec.MustParse("0.0000000001"), nil

	_, _, unitsErr := s.SaveRefund(context.Background(), units)
	_, _, moneyErr := s.SaveRefund(context.Background(), money)

	assert.ErrorContains(t, unitsErr, "brings the units refunded on that line to 4294967294; the order has 2147483647")
	assert.ErrorContains(t, moneyErr, "brings the refunds of the order to 1000000000000000; its total is 999999999999999.9999999999")
}

func TestPostgresRefunds_ARefundCountsNoChargeback(t *testing.T) {
	s, _, _ := newTestRefunds(t)
	mustChargeBack(t, s, testChargeback("D-1"))

	mustRefund(t, s, moneyOnly("R-1", "71.42"))
}
