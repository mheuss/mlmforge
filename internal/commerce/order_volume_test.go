package commerce

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mlmforge/mlmforge/internal/dec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var january = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

func mustVolume(t *testing.T, s *PostgresOrders) []DistributorVolume {
	t.Helper()
	volumes, err := s.Volume(context.Background(), december, january)
	require.NoError(t, err)
	return volumes
}

func assertTotal(t *testing.T, orders int64, cv string, got OrderTotal, what string) {
	t.Helper()
	assert.Equal(t, orders, got.Orders, "%s: number of orders", what)
	assert.True(t, got.CV.Equal(dec.MustParse(cv).Decimal), "%s: want %s CV, got %s", what, cv, got.CV)
}

func TestPostgresOrders_VolumeSplitsByBuyerAndType(t *testing.T) {
	s, _ := newTestOrders(t)
	save := func(id, user, customer, orderType, cv string) {
		o := testOrder(id)
		o.UserID, o.CustomerID, o.OrderType = user, customer, orderType
		o.Items = o.Items[:1]
		o.Items[0].Quantity, o.Items[0].CVPoints = 1, dec.MustParse(cv)
		mustSave(t, s, o)
	}
	save("1", bob, "", OrderTypeSignup, "1")
	save("2", bob, "", OrderTypeStore, "10.10")
	save("3", bob, "", OrderTypeStore, "20.20")
	save("4", bob, "", OrderTypeAutoship, "3")
	save("5", bob, carol, OrderTypeSignup, "4")
	save("6", bob, carol, OrderTypeStore, "5")
	save("7", bob, carol, OrderTypeAutoship, "6")
	save("8", alice, carol, OrderTypeStore, "7")

	volumes := mustVolume(t, s)

	require.Len(t, volumes, 2)
	assert.Equal(t, []string{alice, bob}, []string{volumes[0].UserID, volumes[1].UserID})
	b := volumes[1]
	assertTotal(t, 1, "1", b.Own.Signup, "Bob's own signup orders")
	assertTotal(t, 2, "30.30", b.Own.Store, "Bob's own store orders")
	assertTotal(t, 1, "3", b.Own.Autoship, "Bob's own autoship orders")
	assertTotal(t, 1, "4", b.Customers.Signup, "Bob's customers' signup orders")
	assertTotal(t, 1, "5", b.Customers.Store, "Bob's customers' store orders")
	assertTotal(t, 1, "6", b.Customers.Autoship, "Bob's customers' autoship orders")
	a := volumes[0]
	assert.Equal(t, VolumeByType{}, a.Own)
	assertTotal(t, 1, "7", a.Customers.Store, "Alice's customers' store orders")
	assert.False(t, a.Ordered(), "Alice, whose customer ordered")
	assert.True(t, b.Ordered(), "Bob")
}

func TestDistributorVolume_OrderedCountsEachTypeOfOwnOrder(t *testing.T) {
	one := OrderTotal{Orders: 1}
	for name, own := range map[string]VolumeByType{"signup": {Signup: one}, "store": {Store: one}, "autoship": {Autoship: one}} {
		assert.True(t, DistributorVolume{Own: own}.Ordered(), name)
		assert.False(t, DistributorVolume{Customers: own}.Ordered(), "a customer's %s order", name)
	}
}

func TestPostgresOrders_VolumeCountsUnitsAndCountsAnOrderOnce(t *testing.T) {
	s, _ := newTestOrders(t)
	mustSave(t, s, testOrder("A-1"))

	volumes := mustVolume(t, s)

	require.Len(t, volumes, 1)
	assertTotal(t, 1, "30.30", volumes[0].Own.Store, "one order with a line of 3 units at 10.10 CV and a line of 0 CV")
}

func TestPostgresOrders_VolumeCountsAnOrderWithNoCV(t *testing.T) {
	s, _ := newTestOrders(t)
	o := testOrder("A-1")
	o.Items = o.Items[1:]
	mustSave(t, s, o)

	volumes := mustVolume(t, s)

	require.Len(t, volumes, 1)
	assertTotal(t, 1, "0", volumes[0].Own.Store, "one order with no CV")
	assert.True(t, volumes[0].Ordered())
}

func TestPostgresOrders_VolumeIncludesTheStartAndNotTheEnd(t *testing.T) {
	s, _ := newTestOrders(t)
	for i, paid := range []time.Time{december.Add(-time.Microsecond), december, january.Add(-time.Microsecond), january} {
		o := testOrder(fmt.Sprint(i))
		o.CompletedAt = paid
		o.Items = o.Items[:1]
		o.Items[0].Quantity, o.Items[0].CVPoints = 1, dec.MustParse(fmt.Sprintf("1e%d", i))
		mustSave(t, s, o)
	}

	volumes := mustVolume(t, s)

	require.Len(t, volumes, 1)
	assertTotal(t, 2, "110", volumes[0].Own.Store, "orders paid at the start and just before the end")
}

func TestPostgresOrders_VolumeWithNoOrdersIsAnEmptyList(t *testing.T) {
	s, _ := newTestOrders(t)

	volumes := mustVolume(t, s)

	assert.NotNil(t, volumes)
	assert.Empty(t, volumes)
}

func TestPostgresOrders_VolumeRefusesTimesThatMakeNoRange(t *testing.T) {
	s, _ := newTestOrders(t)
	largest := time.Unix(1<<63-62135596801, 999999999)
	year := func(y int) time.Time { return time.Date(y, 6, 1, 0, 0, 0, 0, time.UTC) }
	for name, tc := range map[string]struct {
		start, end time.Time
		says       string
	}{
		"no start":                {time.Time{}, january, "both have to be set"},
		"no end":                  {december, time.Time{}, "both have to be set"},
		"start in the year 0":     {year(0), january, "the start 0000-06-01 00:00:00 +0000 UTC is in the year 0 in UTC"},
		"start in the year 10000": {year(10000), january, "the start 10000-06-01 00:00:00 +0000 UTC is in the year 10000 in UTC"},
		"end in the year 0":       {december, year(0), "the end 0000-06-01 00:00:00 +0000 UTC is in the year 0 in UTC"},
		"end in the year 10000 in UTC": {december, time.Date(9999, 12, 31, 23, 0, 0, 0, time.FixedZone("UTC-5", -5*60*60)),
			"the end 10000-01-01 04:00:00 +0000 UTC is in the year 10000 in UTC"},
		"end at Go's largest time":    {december, largest, "is in the year 292277024627 in UTC; the year has to be from 1 to 9999"},
		"end at the start":            {december, december, "is not after the start"},
		"end in the same microsecond": {december, december.Add(999 * time.Nanosecond), "is not after the start"},
		"end before the start":        {january, december, "is not after the start"},
	} {
		volumes, err := s.Volume(context.Background(), tc.start, tc.end)
		assert.ErrorContains(t, err, tc.says, name)
		assert.ErrorContains(t, err, "total volume: the ", name)
		assert.Nil(t, volumes, name)
	}
	_, err := s.Volume(context.Background(), time.Date(1, 1, 1, 0, 0, 0, 1000, time.UTC), time.Date(9999, 12, 31, 23, 59, 59, 999_999_000, time.UTC))
	assert.NoError(t, err, "control: the widest range")
}

// queryCounter counts the Query, QueryRow and Exec calls on a connection.
type queryCounter struct{ n int }

func (c *queryCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	c.n++
	return ctx
}

func (c *queryCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestPostgresOrders_VolumeSendsOneStatementThatCanUseTheIndex(t *testing.T) {
	_, plain := newTestOrders(t)
	ctx := context.Background()
	cfg, err := pgxpool.ParseConfig(pgContainer.DSN)
	require.NoError(t, err)
	counter := &queryCounter{}
	cfg.ConnConfig.Tracer = counter
	traced, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(traced.Close)

	mustVolume(t, NewPostgresOrders(traced))

	assert.Equal(t, 1, counter.n, "statements sent")
	tx, err := plain.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	_, err = tx.Exec(ctx, "SET LOCAL enable_seqscan = off")
	require.NoError(t, err)
	rows, err := tx.Query(ctx, "EXPLAIN "+volumeSQL, december, january)
	require.NoError(t, err)
	plan, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	assert.Contains(t, strings.Join(plan, "\n"), "orders_completed_at_idx")
	assert.Regexp(t, `Index Cond: \(\(completed_at >= .*\) AND \(completed_at < `, strings.Join(plan, "\n"))
}

// dropConstraint drops a constraint. When the test ends, it empties the order
// tables and every table that references them. Then it puts the constraint back.
func dropConstraint(t *testing.T, pool *pgxpool.Pool, table, constraint string) {
	t.Helper()
	ctx := context.Background()
	var definition string
	require.NoError(t, pool.QueryRow(ctx, "SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname = $1", constraint).Scan(&definition))
	_, err := pool.Exec(ctx, "ALTER TABLE "+table+" DROP CONSTRAINT "+constraint)
	require.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		_, err := pool.Exec(ctx, "TRUNCATE orders, order_items CASCADE")
		assert.NoError(t, err)
		_, err = pool.Exec(ctx, "ALTER TABLE "+table+" ADD CONSTRAINT "+constraint+" "+definition)
		assert.NoError(t, err)
	})
}

func TestPostgresOrders_VolumeGivesNoListWhenTheReadFailsPartWay(t *testing.T) {
	s, pool := newTestOrders(t)
	dropConstraint(t, pool, "order_items", "order_items_unit_cv_in_range")
	mustSave(t, s, testOrder("A-1"))
	second := testOrder("B-1")
	second.UserID = bob
	mustSave(t, s, second)
	// The read has to fail after Alice's row, so Bob's total is too large for NUMERIC.
	_, err := pool.Exec(context.Background(), "UPDATE order_items SET unit_cv = 1e131071, quantity = 100 WHERE order_id = 'B-1'")
	require.NoError(t, err)

	volumes, err := s.Volume(context.Background(), december, january)

	assert.ErrorContains(t, err, "SQLSTATE 22003")
	assert.Nil(t, volumes)
}

func TestPostgresOrders_VolumeRefusesAnUnknownOrderType(t *testing.T) {
	s, pool := newTestOrders(t)
	dropConstraint(t, pool, "orders", "orders_known_type")
	mustSave(t, s, testOrder("A-1"))
	_, err := pool.Exec(context.Background(), "UPDATE orders SET order_type = 'gift'")
	require.NoError(t, err)

	volumes, err := s.Volume(context.Background(), december, january)

	assert.EqualError(t, err, "total volume: distributor "+alice+` has an order of unknown type "gift"`)
	assert.Nil(t, volumes)
}

func TestPostgresOrders_VolumeCountsAResentOrderOnce(t *testing.T) {
	s, _ := newTestOrders(t)
	mustSave(t, s, testOrder("A-1"))
	before := mustVolume(t, s)

	mustSave(t, s, testOrder("A-1"))

	assert.Equal(t, before, mustVolume(t, s))
}

func TestPostgresOrders_VolumeAddsUpTheSameNumberFromTwoShops(t *testing.T) {
	s, _ := newTestOrders(t)
	web, phone := testOrder("A-1"), testOrder("A-1")
	phone.ShopID = "phone"
	phone.Items = []OrderItem{{ProductID: "p1", Quantity: 1, Price: dec.MustParse("1"), Currency: "USD", CVPoints: dec.MustParse("0.7")}}
	for _, o := range []OrderCompleted{web, phone, web, phone} {
		mustSave(t, s, o)
	}

	volumes := mustVolume(t, s)

	require.Len(t, volumes, 1)
	assertTotal(t, 2, "31", volumes[0].Own.Store, "order A-1 from two shops, each sent twice")
}

func TestPostgresOrders_VolumeIsExactForTheLargestOrder(t *testing.T) {
	s, _ := newTestOrders(t)
	o := orderAtTheLimits()
	o.CompletedAt = december
	mustSave(t, s, o)

	volumes := mustVolume(t, s)

	require.Len(t, volumes, 1)
	assertTotal(t, 1, "2147483646999999999999999.7852516353", volumes[0].Own.Store, "2147483647 units at the largest CV")
}
