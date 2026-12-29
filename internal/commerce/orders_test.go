package commerce

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/mlmforge/mlmforge/internal/dec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	alice = "aaaaaaaa-0000-4000-8000-000000000001"
	bob   = "bbbbbbbb-0000-4000-8000-000000000002"
	carol = "cccccccc-0000-4000-8000-000000000003"
)

var december = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

// testOrder returns a valid store order in stored form.
func testOrder(id string) OrderCompleted {
	return OrderCompleted{
		OrderID: id, ShopID: "web", UserID: alice, MarketID: "us", OrderType: OrderTypeStore,
		Items: []OrderItem{
			{ProductID: "p1", Quantity: 3, Price: dec.MustParse("19.99"), Currency: "USD", CVPoints: dec.MustParse("10.1")},
			{ProductID: "p2", Quantity: 1, Price: dec.MustParse("5"), Currency: "USD", CVPoints: dec.MustParse("0")},
		},
		Total: dec.MustParse("71.42"), Currency: "USD", CompletedAt: december.Add(36*time.Hour + 123456*time.Microsecond),
	}
}

// orderAtTheLimits returns a valid order. Each limited value of the order and of
// its first line is as large as it can be.
func orderAtTheLimits() OrderCompleted {
	largest := dec.MustParse("999999999999999.9999999999")
	o := testOrder(strings.Repeat("é", 100))
	o.ShopID, o.MarketID, o.Total = strings.Repeat("ü", 100), strings.Repeat("m", 200), largest
	o.CompletedAt = time.Date(9999, 12, 31, 23, 59, 59, 999_999_000, time.UTC)
	o.Items[0].ProductID = strings.Repeat("p", 200)
	o.Items[0].Quantity, o.Items[0].Price, o.Items[0].CVPoints = math.MaxInt32, largest, largest
	return o
}

// changedOrder is a saved order, a change to it and the fields that then differ.
type changedOrder struct {
	name   string
	saved  OrderCompleted
	change func(o *OrderCompleted)
	fields []string
}

// changed returns the saved order with the change made to a copy.
func (c changedOrder) changed() OrderCompleted {
	o := c.saved
	o.Items = slices.Clone(o.Items)
	c.change(&o)
	return o
}

func changedOrders() []changedOrder {
	own := testOrder("A-1")
	customers := testOrder("A-1")
	customers.CustomerID = carol
	return []changedOrder{
		{"distributor", own, func(o *OrderCompleted) { o.UserID = bob }, []string{"UserID"}},
		{"customer set", own, func(o *OrderCompleted) { o.CustomerID = carol }, []string{"CustomerID"}},
		{"customer removed", customers, func(o *OrderCompleted) { o.CustomerID = "" }, []string{"CustomerID"}},
		{"another customer", customers, func(o *OrderCompleted) { o.CustomerID = bob }, []string{"CustomerID"}},
		{"market", own, func(o *OrderCompleted) { o.MarketID = "ca" }, []string{"MarketID"}},
		{"type", own, func(o *OrderCompleted) { o.OrderType = OrderTypeSignup }, []string{"OrderType"}},
		{"total", own, func(o *OrderCompleted) { o.Total = dec.MustParse("71.43") }, []string{"Total"}},
		{"currency", own, func(o *OrderCompleted) {
			o.Currency = "CAD"
			for i := range o.Items {
				o.Items[i].Currency = "CAD"
			}
		}, []string{"Currency"}},
		{"payment time", own, func(o *OrderCompleted) { o.CompletedAt = o.CompletedAt.Add(time.Microsecond) }, []string{"CompletedAt"}},
		{"product", own, func(o *OrderCompleted) { o.Items[1].ProductID = "p3" }, []string{"line 2 ProductID"}},
		{"quantity", own, func(o *OrderCompleted) { o.Items[0].Quantity = 4 }, []string{"line 1 Quantity"}},
		{"price", own, func(o *OrderCompleted) { o.Items[1].Price = dec.MustParse("6") }, []string{"line 2 Price"}},
		{"CV", own, func(o *OrderCompleted) { o.Items[1].CVPoints = dec.MustParse("1") }, []string{"line 2 CVPoints"}},
		{"line added", own, func(o *OrderCompleted) { o.Items = append(o.Items, o.Items[0]) }, []string{"Items"}},
		{"line removed", own, func(o *OrderCompleted) { o.Items = o.Items[:1] }, []string{"Items"}},
		{"lines in another order", own, func(o *OrderCompleted) { slices.Reverse(o.Items) },
			[]string{"line 1 ProductID", "line 1 Quantity", "line 1 Price", "line 1 CVPoints",
				"line 2 ProductID", "line 2 Quantity", "line 2 Price", "line 2 CVPoints"}},
		{"two fields", own, func(o *OrderCompleted) { o.Total, o.UserID = dec.MustParse("1"), bob }, []string{"UserID", "Total"}},
	}
}

// brokenOrder is a change that breaks one rule, and what the refusal says.
type brokenOrder struct {
	name   string
	change func(o *OrderCompleted)
	says   string
}

func brokenOrders() []brokenOrder {
	zero := uuid.Nil.String()
	long := strings.Repeat("x", 201)
	return []brokenOrder{
		{"no order ID", func(o *OrderCompleted) { o.OrderID = "" }, "OrderID is empty"},
		{"long order ID", func(o *OrderCompleted) { o.OrderID = long }, "OrderID \"xxxxxxxxxxxxxxxxxxxx\"... is 201 bytes long; the limit is 200"},
		{"order ID of 101 characters in 202 bytes", func(o *OrderCompleted) { o.OrderID = strings.Repeat("é", 101) }, "is 202 bytes long; the limit is 200"},
		{"space before order ID", func(o *OrderCompleted) { o.OrderID = " A-1" }, `OrderID " A-1" starts or ends with a space`},
		{"NUL in order ID", func(o *OrderCompleted) { o.OrderID = "A\x001" }, `OrderID "A\x001" holds a NUL byte`},
		{"invalid UTF-8 in order ID", func(o *OrderCompleted) { o.OrderID = "A\xff" }, `OrderID "A\xff" is not valid UTF-8`},
		{"no shop", func(o *OrderCompleted) { o.ShopID = "" }, "ShopID is empty"},
		{"long shop", func(o *OrderCompleted) { o.ShopID = long }, "ShopID \"xxxxxxxxxxxxxxxxxxxx\"... is 201 bytes long; the limit is 200"},
		{"space after shop", func(o *OrderCompleted) { o.ShopID = "web " }, `ShopID "web " starts or ends with a space`},
		{"NUL in shop", func(o *OrderCompleted) { o.ShopID = "w\x00eb" }, `ShopID "w\x00eb" holds a NUL byte`},
		{"invalid UTF-8 in shop", func(o *OrderCompleted) { o.ShopID = "web\xff" }, `ShopID "web\xff" is not valid UTF-8`},
		{"distributor is no UUID", func(o *OrderCompleted) { o.UserID = "alice" }, `UserID "alice" is not a UUID`},
		{"long distributor", func(o *OrderCompleted) { o.UserID = long }, `UserID "` + strings.Repeat("x", 200) + `" is not a UUID`},
		{"no distributor", func(o *OrderCompleted) { o.UserID = "" }, `UserID "" is not a UUID`},
		{"zero distributor", func(o *OrderCompleted) { o.UserID = zero }, "UserID is all zeros"},
		{"customer is no UUID", func(o *OrderCompleted) { o.CustomerID = "carol" }, `CustomerID "carol" is not a UUID`},
		{"zero customer", func(o *OrderCompleted) { o.CustomerID = zero }, "CustomerID is all zeros"},
		{"customer is the distributor", func(o *OrderCompleted) { o.CustomerID = strings.ToUpper(alice) }, "CustomerID " + alice + " is also the distributor"},
		{"no market", func(o *OrderCompleted) { o.MarketID = "" }, "MarketID is empty"},
		{"space after market", func(o *OrderCompleted) { o.MarketID = "us\t" }, `MarketID "us\t" starts or ends with a space`},
		{"long market", func(o *OrderCompleted) { o.MarketID = long }, "MarketID \"xxxxxxxxxxxxxxxxxxxx\"... is 201 bytes long; the limit is 200"},
		{"NUL in market", func(o *OrderCompleted) { o.MarketID = "u\x00s" }, `MarketID "u\x00s" holds a NUL byte`},
		{"unknown type", func(o *OrderCompleted) { o.OrderType = "Store" }, `OrderType "Store" is not signup, store or autoship`},
		{"long type", func(o *OrderCompleted) { o.OrderType = long }, `OrderType "` + strings.Repeat("x", 200) + `" is not signup, store or autoship`},
		{"long currency", func(o *OrderCompleted) { o.Currency = long }, `Currency "` + strings.Repeat("x", 200) + `" is not a known ISO 4217 code`},
		{"unknown currency", func(o *OrderCompleted) { o.Currency = "usd" }, `Currency "usd" is not a known ISO 4217 code`},
		{"negative total", func(o *OrderCompleted) { o.Total = dec.MustParse("-0.01") }, "Total -0.01 is negative"},
		{"total at the limit", func(o *OrderCompleted) { o.Total = dec.MustParse("1e15") }, "Total 1000000000000000 is not below 10^15"},
		{"total with 11 places", func(o *OrderCompleted) { o.Total = dec.MustParse("1.00000000000") }, "Total 1.00000000000 has 11 decimal places; the limit is 10"},
		{"no lines", func(o *OrderCompleted) { o.Items = nil }, "Items is empty"},
		{"no payment time", func(o *OrderCompleted) { o.CompletedAt = time.Time{} }, "CompletedAt is not set"},
		{"payment time that is cut to no time", func(o *OrderCompleted) { o.CompletedAt = time.Time{}.Add(999) }, "CompletedAt is not set"},
		{"payment in the year 10000 in UTC", func(o *OrderCompleted) {
			o.CompletedAt = time.Date(9999, 12, 31, 23, 0, 0, 0, time.FixedZone("UTC-5", -5*60*60))
		}, "CompletedAt is in the year 10000 in UTC; the year has to be from 1 to 9999"},
		{"payment in the year 0 in UTC", func(o *OrderCompleted) {
			o.CompletedAt = time.Date(1, 1, 1, 0, 0, 0, 0, time.FixedZone("UTC+5", 5*60*60))
		}, "CompletedAt is in the year 0 in UTC; the year has to be from 1 to 9999"},
		{"no product", func(o *OrderCompleted) { o.Items[1].ProductID = "" }, "line 2 ProductID is empty"},
		{"long product", func(o *OrderCompleted) { o.Items[1].ProductID = long }, "line 2 ProductID \"xxxxxxxxxxxxxxxxxxxx\"... is 201 bytes long; the limit is 200"},
		{"space after product", func(o *OrderCompleted) { o.Items[1].ProductID = "p2 " }, `line 2 ProductID "p2 " starts or ends with a space`},
		{"NUL in product", func(o *OrderCompleted) { o.Items[1].ProductID = "p\x002" }, `line 2 ProductID "p\x002" holds a NUL byte`},
		{"no quantity", func(o *OrderCompleted) { o.Items[1].Quantity = 0 }, "line 2 Quantity 0 is not from 1 to 2147483647"},
		{"negative quantity", func(o *OrderCompleted) { o.Items[1].Quantity = -1 }, "line 2 Quantity -1 is not from 1 to 2147483647"},
		{"quantity over the limit", func(o *OrderCompleted) { o.Items[1].Quantity = math.MaxInt32 + 1 }, "line 2 Quantity 2147483648 is not from 1 to 2147483647"},
		{"negative price", func(o *OrderCompleted) { o.Items[1].Price = dec.MustParse("-1") }, "line 2 Price -1 is negative"},
		{"price at the limit", func(o *OrderCompleted) { o.Items[1].Price = dec.MustParse("1e15") }, "line 2 Price 1000000000000000 is not below 10^15"},
		{"price with 11 places", func(o *OrderCompleted) { o.Items[1].Price = dec.MustParse("1.00000000001") }, "line 2 Price 1.00000000001 has 11 decimal places; the limit is 10"},
		{"CV at the limit", func(o *OrderCompleted) { o.Items[1].CVPoints = dec.MustParse("1e15") }, "line 2 CVPoints 1000000000000000 is not below 10^15"},
		{"CV with 11 places", func(o *OrderCompleted) { o.Items[1].CVPoints = dec.MustParse("1.00000000001") }, "line 2 CVPoints 1.00000000001 has 11 decimal places; the limit is 10"},
		{"negative CV", func(o *OrderCompleted) { o.Items[1].CVPoints = dec.MustParse("-1") }, "line 2 CVPoints -1 is negative"},
		{"long line currency", func(o *OrderCompleted) { o.Items[1].Currency = long }, `line 2 Currency "` + strings.Repeat("x", 200) + `" is not the order's currency, "USD"`},
		{"line in another currency", func(o *OrderCompleted) { o.Items[1].Currency = "CAD" }, `line 2 Currency "CAD" is not the order's currency, "USD"`},
	}
}

func TestPrepareOrder_ReturnsAValidOrderUnchanged(t *testing.T) {
	customers := testOrder("A-1")
	customers.CustomerID = carol
	signup, autoship, free, earliest := testOrder("A-1"), testOrder("A-1"), testOrder("A-1"), testOrder("A-1")
	earliest.CompletedAt = time.Date(1, 1, 1, 0, 0, 0, 1000, time.UTC)
	signup.OrderType, autoship.OrderType, free.Total = OrderTypeSignup, OrderTypeAutoship, dec.MustParse("0")
	for name, want := range map[string]OrderCompleted{
		"customer's order": customers, "values at their limits": orderAtTheLimits(),
		"signup": signup, "autoship": autoship, "zero total": free, "earliest payment time": earliest,
	} {
		got, err := prepareOrder(want)
		require.NoError(t, err, name)
		assert.Equal(t, want, got, name)
	}
}

func TestPrepareOrder_ReturnsTheStoredForm(t *testing.T) {
	want := testOrder("A-1")
	want.CustomerID = carol
	sent := want
	sent.UserID, sent.CustomerID = strings.ToUpper(alice), "{"+strings.ToUpper(carol)+"}"
	sent.CompletedAt = want.CompletedAt.Add(999 * time.Nanosecond).In(time.FixedZone("UTC-5", -5*60*60))
	sent.Total = dec.MustParse("71.4200")
	sent.Items = slices.Clone(want.Items)
	sent.Items[0].CVPoints, sent.Items[1].Price = dec.MustParse("10.10"), dec.MustParse("5.00")
	before := slices.Clone(sent.Items)

	got, err := prepareOrder(sent)

	require.NoError(t, err)
	assert.Equal(t, want, got)
	assert.Equal(t, before, sent.Items, "the caller's lines")
}

func TestPrepareOrder_RefusesAnOrderThatBreaksARule(t *testing.T) {
	for _, tc := range brokenOrders() {
		o := testOrder("A-1")
		tc.change(&o)
		_, err := prepareOrder(o)
		assert.ErrorContains(t, err, tc.says, tc.name)
		var refused *OrderRefusedError
		if assert.ErrorAs(t, err, &refused, tc.name) {
			assert.NotEmpty(t, refused.Field, tc.name)
		}
	}
}

func TestOrderRefusedError_WithNoFieldIsTheProblem(t *testing.T) {
	assert.EqualError(t, &OrderRefusedError{Field: "line 2 Price", Problem: "-1 is negative"}, "line 2 Price -1 is negative")
	assert.EqualError(t, &OrderRefusedError{Problem: "the database refused it"}, "the database refused it")
}

func TestDatabaseError_IsARefusalOnlyForAValueOrAConstraint(t *testing.T) {
	broken := &pgconn.PgError{Code: "23514", Message: "the row violates a check", Detail: "Failing row contains (secret)", ConstraintName: "one_check"}
	tooLong := &pgconn.PgError{Code: "22001", Message: "value too long"}
	for want, err := range map[string]error{
		`the database refused it: the row violates a check (constraint "one_check", SQLSTATE 23514)`: broken,
		"the database refused it: value too long (SQLSTATE 22001)":                                   fmt.Errorf("wrapped: %w", tooLong),
	} {
		var refused *OrderRefusedError
		require.ErrorAs(t, databaseError(err), &refused)
		assert.Equal(t, &OrderRefusedError{Problem: want}, refused)
	}
	for _, err := range []error{
		&pgconn.PgError{Code: "57014"}, &pgconn.PgError{Code: "55P03"}, &pgconn.PgError{Code: "40001"}, &pgconn.PgError{Code: "25006"},
		&pgconn.PgError{Code: "08006"}, context.DeadlineExceeded, context.Canceled, errors.New("connection reset by peer"),
	} {
		assert.Equal(t, err, databaseError(err))
	}
}

func TestOrderConflictError_NamesTheFirstTenFields(t *testing.T) {
	fields := []string{"f1", "f2", "f3", "f4", "f5", "f6", "f7", "f8", "f9", "f10", "f11"}
	const ten = `order "A-1" from shop "web" is already saved with other content in: f1, f2, f3, f4, f5, f6, f7, f8, f9, f10`

	assert.EqualError(t, &OrderConflictError{OrderID: "A-1", ShopID: "web", Fields: fields[:10]}, ten)
	assert.EqualError(t, &OrderConflictError{OrderID: "A-1", ShopID: "web", Fields: fields}, ten+" and 1 more")
}

func TestDifferingFields_NamesEachFieldInOrder(t *testing.T) {
	for _, tc := range changedOrders() {
		assert.Equal(t, tc.fields, differingFields(tc.saved, tc.changed()), tc.name)
	}
}

func TestDifferingFields_NamesTheOrderIDAndTheShop(t *testing.T) {
	saved := testOrder("A-1")
	sent := testOrder("A-2")
	sent.ShopID = "phone"

	assert.Equal(t, []string{"OrderID", "ShopID"}, differingFields(saved, sent))
}

func TestDifferingFields_ComparesAmountsByValueAndTimesByInstant(t *testing.T) {
	saved := testOrder("A-1")
	sent := saved
	sent.Total = dec.MustParse("71.420")
	sent.Items = slices.Clone(saved.Items)
	sent.Items[0].CVPoints, sent.Items[1].Price = dec.MustParse("10.10"), dec.MustParse("5.00")
	sent.CompletedAt = saved.CompletedAt.In(time.FixedZone("UTC-5", -5*60*60))

	assert.Empty(t, differingFields(saved, sent))
}
