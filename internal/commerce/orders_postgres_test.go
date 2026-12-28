package commerce

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mlmforge/mlmforge/internal/dec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestOrders(t *testing.T) (*PostgresOrders, *pgxpool.Pool) {
	t.Helper()
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	pool := pgContainer.NewPool(t)
	return NewPostgresOrders(pool), pool
}

func mustSave(t *testing.T, s *PostgresOrders, o OrderCompleted) SaveResult {
	t.Helper()
	result, err := s.Save(context.Background(), o)
	require.NoError(t, err)
	return result
}

// assertSameOrder compares two orders field by field, and amounts by value.
func assertSameOrder(t *testing.T, want, got OrderCompleted) {
	t.Helper()
	assert.Empty(t, differingFields(want, got), "fields that differ")
	require.Len(t, got.Items, len(want.Items))
	for i := range want.Items {
		assert.Equal(t, want.Items[i].Currency, got.Items[i].Currency, "currency of line %d", i+1)
	}
}

func countRows(t *testing.T, pool *pgxpool.Pool) (orders, items int) {
	t.Helper()
	require.NoError(t, pool.QueryRow(context.Background(),
		"SELECT (SELECT count(*) FROM orders), (SELECT count(*) FROM order_items)").Scan(&orders, &items))
	return orders, items
}

func TestPostgresOrders_ReadsBackEveryField(t *testing.T) {
	for name, customer := range map[string]string{"own order": "", "customer's order": carol} {
		t.Run(name, func(t *testing.T) {
			s, pool := newTestOrders(t)
			want := testOrder("A-1")
			want.CustomerID = customer
			var before, after time.Time
			require.NoError(t, pool.QueryRow(context.Background(), "SELECT clock_timestamp()").Scan(&before))

			result := mustSave(t, s, want)

			require.NoError(t, pool.QueryRow(context.Background(), "SELECT clock_timestamp()").Scan(&after))
			assert.False(t, result.AlreadySaved)
			assertSameOrder(t, want, result.Order)
			got, err := s.Get(context.Background(), "web", "A-1")
			require.NoError(t, err)
			assertSameOrder(t, want, got.Order)
			assert.Equal(t, want.CompletedAt, got.Order.CompletedAt)
			assert.Equal(t, result.SavedAt, got.SavedAt)
			assert.False(t, got.SavedAt.Before(before) || got.SavedAt.After(after), "saved at %s; expected a time from %s to %s", got.SavedAt, before, after)
		})
	}
}

func TestPostgresOrders_SaveReturnsTheStoredForm(t *testing.T) {
	s, _ := newTestOrders(t)
	want := testOrder("A-1")
	sent := want
	sent.UserID = strings.ToUpper(alice)
	sent.CompletedAt = want.CompletedAt.Add(999 * time.Nanosecond)
	sent.Total = dec.MustParse("71.4200")

	result := mustSave(t, s, sent)

	assert.Equal(t, want, result.Order)
	got, err := s.Get(context.Background(), "web", "A-1")
	require.NoError(t, err)
	assert.Equal(t, result.SavedOrder, got)
}

func TestPostgresOrders_ReadsTheLinesByNumber(t *testing.T) {
	s, pool := newTestOrders(t)
	ctx := context.Background()
	mustSave(t, s, testOrder("A-1"))
	// The update moves line 1 behind line 2 in the table.
	_, err := pool.Exec(ctx, "UPDATE order_items SET quantity = quantity WHERE line_no = 1")
	require.NoError(t, err)
	// Without the index, the rows come back in table order unless they are sorted.
	cfg, err := pgxpool.ParseConfig(pgContainer.DSN)
	require.NoError(t, err)
	cfg.ConnConfig.RuntimeParams["enable_indexscan"] = "off"
	cfg.ConnConfig.RuntimeParams["enable_bitmapscan"] = "off"
	noIndex, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(noIndex.Close)

	got, err := NewPostgresOrders(noIndex).Get(ctx, "web", "A-1")

	require.NoError(t, err)
	require.Len(t, got.Order.Items, 2)
	assert.Equal(t, []string{"p1", "p2"}, []string{got.Order.Items[0].ProductID, got.Order.Items[1].ProductID})
}

func TestPostgresOrders_GetSaysWhenNoOrderHasTheID(t *testing.T) {
	s, _ := newTestOrders(t)

	_, err := s.Get(context.Background(), "web", "A-1")

	assert.ErrorIs(t, err, ErrOrderNotFound)
	assert.ErrorContains(t, err, `order "A-1" from shop "web"`)
}

func TestPostgresOrders_GetRefusesAnIDNoOrderCanHave(t *testing.T) {
	s, _ := newTestOrders(t)
	for says, id := range map[string][2]string{
		"ShopID is empty":                           {"", "A-1"},
		"OrderID is empty":                          {"web", ""},
		`ShopID " web" starts or ends with a space`: {" web", "A-1"},
	} {
		_, err := s.Get(context.Background(), id[0], id[1])
		assert.ErrorContains(t, err, says)
		assert.NotErrorIs(t, err, ErrOrderNotFound, says)
		var refused *OrderRefusedError
		assert.ErrorAs(t, err, &refused, says)
	}
}

func TestPostgresOrders_TwoShopsCanUseTheSameNumber(t *testing.T) {
	s, pool := newTestOrders(t)
	ctx := context.Background()
	web, phone := testOrder("A-1"), testOrder("A-1")
	phone.ShopID, phone.UserID, phone.Total = "phone", bob, dec.MustParse("7")
	phone.Items = []OrderItem{{ProductID: "p9", Quantity: 2, Price: dec.MustParse("3.5"), Currency: "USD", CVPoints: dec.MustParse("1")}}

	for _, o := range []OrderCompleted{web, phone} {
		assert.False(t, mustSave(t, s, o).AlreadySaved, "first save from %s", o.ShopID)
	}

	orders, items := countRows(t, pool)
	assert.Equal(t, []int{2, 3}, []int{orders, items}, "rows in orders and order_items")
	for _, o := range []OrderCompleted{web, phone} {
		got, err := s.Get(ctx, o.ShopID, "A-1")
		require.NoError(t, err)
		assert.Equal(t, o, got.Order)
		assert.True(t, mustSave(t, s, o).AlreadySaved, "resend from %s", o.ShopID)
	}
	capital := web
	capital.ShopID = "Web"
	assert.False(t, mustSave(t, s, capital).AlreadySaved, "the shop spelled with a capital")
	_, err := s.Get(ctx, "fair", "A-1")
	assert.ErrorIs(t, err, ErrOrderNotFound)
	phone.Total = dec.MustParse("8")
	_, err = s.Save(ctx, phone)
	assert.EqualError(t, err, `order "A-1" from shop "phone" is already saved with other content in: Total`)
}

func TestPostgresOrders_ResentOrderChangesNothing(t *testing.T) {
	first := testOrder("A-1")
	first.CustomerID = carol
	spelled := testOrder("A-1")
	spelled.UserID, spelled.CustomerID = strings.ToUpper(alice), "{"+strings.ToUpper(carol)+"}"
	spelled.CompletedAt = spelled.CompletedAt.Add(999 * time.Nanosecond).In(time.FixedZone("UTC-5", -5*60*60))
	spelled.Total = dec.MustParse("71.420")
	for name, resent := range map[string]OrderCompleted{"same": first, "spelled another way": spelled} {
		t.Run(name, func(t *testing.T) {
			s, pool := newTestOrders(t)
			saved := mustSave(t, s, first)

			again := mustSave(t, s, resent)

			assert.True(t, again.AlreadySaved)
			assert.Equal(t, saved.SavedAt, again.SavedAt)
			assertSameOrder(t, first, again.Order)
			orders, items := countRows(t, pool)
			assert.Equal(t, []int{1, 2}, []int{orders, items}, "rows in orders and order_items")
		})
	}
}

func TestPostgresOrders_RefusesOtherContentUnderASavedID(t *testing.T) {
	for _, tc := range changedOrders() {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newTestOrders(t)
			first := mustSave(t, s, tc.saved)

			_, err := s.Save(context.Background(), tc.changed())

			var conflict *OrderConflictError
			require.ErrorAs(t, err, &conflict)
			assert.Equal(t, &OrderConflictError{OrderID: "A-1", ShopID: "web", Fields: tc.fields}, conflict)
			for _, field := range tc.fields {
				assert.ErrorContains(t, err, field)
			}
			got, err := s.Get(context.Background(), "web", "A-1")
			require.NoError(t, err)
			assertSameOrder(t, tc.saved, got.Order)
			assert.Equal(t, first.SavedAt, got.SavedAt)
		})
	}
}

func TestPostgresOrders_RefusesAnOrderThatBreaksARule(t *testing.T) {
	s, pool := newTestOrders(t)
	for _, tc := range brokenOrders() {
		t.Run(tc.name, func(t *testing.T) {
			o := testOrder("A-1")
			tc.change(&o)

			_, err := s.Save(context.Background(), o)

			assert.ErrorContains(t, err, tc.says)
			var refused *OrderRefusedError
			assert.ErrorAs(t, err, &refused)
			orders, items := countRows(t, pool)
			assert.Equal(t, []int{0, 0}, []int{orders, items}, "rows in orders and order_items")
		})
	}

	t.Run("control: values at their limits are saved", func(t *testing.T) {
		o := orderAtTheLimits()
		mustSave(t, s, o)
		got, err := s.Get(context.Background(), o.ShopID, o.OrderID)
		require.NoError(t, err)
		assertSameOrder(t, o, got.Order)
	})
}

func TestPostgresOrders_CheckAnswersLikeSaveAndWritesNothing(t *testing.T) {
	s, pool := newTestOrders(t)
	ctx := context.Background()

	already, err := s.Check(ctx, testOrder("A-1"))

	require.NoError(t, err)
	assert.False(t, already, "before the save")
	orders, items := countRows(t, pool)
	assert.Equal(t, []int{0, 0}, []int{orders, items}, "rows in orders and order_items")
	mustSave(t, s, testOrder("A-1"))
	spelled := testOrder("A-1")
	spelled.UserID, spelled.Total = strings.ToUpper(alice), dec.MustParse("71.420")
	already, err = s.Check(ctx, spelled)
	require.NoError(t, err)
	assert.True(t, already, "after the save")

	changed := testOrder("A-1")
	changed.Total = dec.MustParse("1")
	_, saveErr := s.Save(ctx, changed)
	_, checkErr := s.Check(ctx, changed)
	require.Error(t, saveErr)
	assert.Equal(t, saveErr, checkErr)
	for _, tc := range brokenOrders() {
		o := testOrder("A-1")
		tc.change(&o)
		_, err := s.Check(ctx, o)
		var refused *OrderRefusedError
		assert.ErrorAs(t, err, &refused, tc.name)
		assert.ErrorContains(t, err, tc.says, tc.name)
	}
}

func TestPostgresOrders_HasOrdersAnswersForOneSpellingOfAShop(t *testing.T) {
	s, _ := newTestOrders(t)
	ctx := context.Background()
	mustSave(t, s, testOrder("A-1"))

	for shop, want := range map[string]bool{"web": true, "Web": false, "phone": false} {
		has, err := s.HasOrders(ctx, shop)
		require.NoError(t, err, shop)
		assert.Equal(t, want, has, shop)
	}
	for _, shop := range []string{"", "web ", strings.Repeat("x", 201), "w\x00eb"} {
		_, err := s.HasOrders(ctx, shop)
		var refused *OrderRefusedError
		require.ErrorAs(t, err, &refused, "%q", shop)
		assert.Equal(t, "ShopID", refused.Field)
	}
}

func TestPostgresOrders_ALostDatabaseIsNotARefusal(t *testing.T) {
	s, pool := newTestOrders(t)
	ctx := context.Background()
	pool.Close()

	_, saveErr := s.Save(ctx, testOrder("A-1"))
	_, checkErr := s.Check(ctx, testOrder("A-1"))
	_, hasErr := s.HasOrders(ctx, "web")

	for name, err := range map[string]error{"Save": saveErr, "Check": checkErr, "HasOrders": hasErr} {
		require.Error(t, err, name)
		var refused *OrderRefusedError
		assert.False(t, errors.As(err, &refused), "%s returned a refusal: %v", name, err)
	}
}

func TestPostgresOrders_SavesNoOrderWhenALineIsRefused(t *testing.T) {
	s, pool := newTestOrders(t)
	ctx := context.Background()
	_, err := pool.Exec(ctx, "ALTER TABLE order_items ADD CONSTRAINT refuse_p2 CHECK (product_id <> 'p2')")
	require.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		_, err := pool.Exec(ctx, "ALTER TABLE order_items DROP CONSTRAINT refuse_p2")
		assert.NoError(t, err)
	})

	_, err = s.Save(ctx, testOrder("A-1"))

	var refused *OrderRefusedError
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, &OrderRefusedError{Problem: `the database refused it: new row for relation "order_items" violates check constraint "refuse_p2"` +
		` (constraint "refuse_p2", SQLSTATE 23514)`}, refused)
	assert.EqualError(t, err, `save order "A-1" from shop "web": insert the lines: `+refused.Problem)
	orders, items := countRows(t, pool)
	assert.Equal(t, []int{0, 0}, []int{orders, items}, "rows in orders and order_items")
}

func TestPostgresOrders_TwoSavesOfOneNewOrderAtOnce(t *testing.T) {
	changed := testOrder("A-1")
	changed.Total = dec.MustParse("1")
	for name, tc := range map[string]struct {
		second   OrderCompleted
		finish   func(tx pgx.Tx) error
		already  bool
		conflict bool
	}{
		"same content, first commits":    {testOrder("A-1"), func(tx pgx.Tx) error { return tx.Commit(context.Background()) }, true, false},
		"other content, first commits":   {changed, func(tx pgx.Tx) error { return tx.Commit(context.Background()) }, false, true},
		"same content, first rolls back": {testOrder("A-1"), func(tx pgx.Tx) error { return tx.Rollback(context.Background()) }, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			_, plain := newTestOrders(t)
			ctx := context.Background()
			app := "mlm1371-" + uuid.NewString()
			cfg, err := pgxpool.ParseConfig(pgContainer.DSN)
			require.NoError(t, err)
			cfg.ConnConfig.RuntimeParams["application_name"] = app
			cfg.ConnConfig.RuntimeParams["default_transaction_isolation"] = "repeatable read"
			racing, err := pgxpool.NewWithConfig(ctx, cfg)
			require.NoError(t, err)
			t.Cleanup(racing.Close)
			var byDefault, begun string
			require.NoError(t, racing.QueryRow(ctx, "SHOW default_transaction_isolation").Scan(&byDefault))
			require.Equal(t, "repeatable read", byDefault, "SHOW default_transaction_isolation")
			noOptions, err := racing.Begin(ctx)
			require.NoError(t, err)
			t.Cleanup(func() { _ = noOptions.Rollback(ctx) })
			require.NoError(t, noOptions.QueryRow(ctx, "SHOW transaction_isolation").Scan(&begun))
			require.Equal(t, "repeatable read", begun, "SHOW transaction_isolation in a transaction begun with no options")
			require.NoError(t, noOptions.Rollback(ctx))
			first, err := plain.Begin(ctx)
			require.NoError(t, err)
			t.Cleanup(func() { _ = first.Rollback(ctx) })
			o := testOrder("A-1")
			_, err = first.Exec(ctx, insertOrderSQL, o.ShopID, o.OrderID, o.UserID, o.CustomerID, o.MarketID, o.OrderType, o.Currency, o.Total.String(), o.CompletedAt)
			require.NoError(t, err)
			require.NoError(t, insertItems(ctx, first, o))

			type outcome struct {
				result SaveResult
				err    error
			}
			done := make(chan outcome, 1)
			go func() {
				ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
				defer cancel()
				result, err := NewPostgresOrders(racing).Save(ctx, tc.second)
				done <- outcome{result, err}
			}()
			for deadline, waiting := time.Now().Add(10*time.Second), 0; waiting != 1; time.Sleep(5 * time.Millisecond) {
				require.NoError(t, plain.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
					WHERE application_name = $1 AND wait_event_type = 'Lock'`, app).Scan(&waiting))
				require.True(t, waiting == 1 || time.Now().Before(deadline),
					"after 10 seconds, sessions of the second save waiting on a lock: %d, expected 1", waiting)
			}
			require.NoError(t, tc.finish(first))
			second := <-done

			if tc.conflict {
				var conflict *OrderConflictError
				require.ErrorAs(t, second.err, &conflict)
				assert.Equal(t, []string{"Total"}, conflict.Fields)
			} else {
				require.NoError(t, second.err)
				assert.Equal(t, tc.already, second.result.AlreadySaved)
			}
			orders, items := countRows(t, plain)
			assert.Equal(t, []int{1, 2}, []int{orders, items}, "rows in orders and order_items")
			stored, err := NewPostgresOrders(plain).Get(ctx, "web", "A-1")
			require.NoError(t, err)
			assertSameOrder(t, o, stored.Order)
		})
	}
}
