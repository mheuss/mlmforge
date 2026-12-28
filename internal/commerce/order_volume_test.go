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
	for name, tc := range map[string]struct {
		start, end time.Time
		says       string
	}{
		"no start":             {time.Time{}, january, "both have to be set"},
		"no end":               {december, time.Time{}, "both have to be set"},
		"end at the start":     {december, december, "is not after the start"},
		"end before the start": {january, december, "is not after the start"},
	} {
		_, err := s.Volume(context.Background(), tc.start, tc.end)
		assert.ErrorContains(t, err, tc.says, name)
	}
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
