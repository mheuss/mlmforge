package commerce

import (
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/dec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testRefund returns a valid refund in stored form, with no distributor and no CV.
func testRefund(id string) OrderRefunded {
	return OrderRefunded{
		RefundID: id, OrderID: "A-1", ShopID: "web", RefundAmount: dec.MustParse("24.99"), Currency: "USD",
		Items: []RefundItem{
			{Line: 1, ProductID: "p1", Quantity: 1, Amount: dec.MustParse("19.99"), CVPoints: dec.MustParse("0")},
			{Line: 2, ProductID: "p2", Quantity: 1, Amount: dec.MustParse("5"), CVPoints: dec.MustParse("0")},
		},
		Reason: "damaged", RefundedAt: december.Add(72*time.Hour + 654321*time.Microsecond),
	}
}

// withOrderFields returns r with the distributor and the CV filled in.
func withOrderFields(r OrderRefunded) OrderRefunded {
	r.UserID, r.Items = alice, slices.Clone(r.Items)
	r.Items[0].CVPoints = dec.MustParse("10.1")
	return r
}

// testChargeback returns a valid chargeback in stored form, with no distributor.
func testChargeback(id string) OrderChargedBack {
	return OrderChargedBack{
		OrderID: "A-1", ShopID: "web", ChargebackAmount: dec.MustParse("71.42"), Currency: "USD",
		DisputeReason: "fraudulent", GatewayDisputeID: id, ChargedBackAt: december.Add(96*time.Hour + 654321*time.Microsecond),
	}
}

// brokenRefund is a change that breaks one rule, and what the refusal says.
type brokenRefund struct {
	name   string
	change func(r *OrderRefunded)
	says   string
}

// brokenRefunds returns changes that are refused without a look at the order.
func brokenRefunds() []brokenRefund {
	long := strings.Repeat("x", 201)
	return []brokenRefund{
		{"no refund ID", func(r *OrderRefunded) { r.RefundID = "" }, "RefundID is empty"},
		{"long refund ID", func(r *OrderRefunded) { r.RefundID = long }, `RefundID "xxxxxxxxxxxxxxxxxxxx"... is 201 bytes long; the limit is 200`},
		{"no order ID", func(r *OrderRefunded) { r.OrderID = "" }, "OrderID is empty"},
		{"no shop", func(r *OrderRefunded) { r.ShopID = "" }, "ShopID is empty"},
		{"distributor is no UUID", func(r *OrderRefunded) { r.UserID = "alice" }, `UserID "alice" is not a UUID`},
		{"zero distributor", func(r *OrderRefunded) { r.UserID = uuid.Nil.String() }, "UserID is all zeros"},
		{"negative amount", func(r *OrderRefunded) { r.RefundAmount = dec.MustParse("-0.01") }, "RefundAmount -0.01 is negative"},
		{"amount with 11 places", func(r *OrderRefunded) { r.RefundAmount = dec.MustParse("1.00000000001") }, "RefundAmount 1.00000000001 has 11 decimal places; the limit is 10"},
		{"no money and no items", func(r *OrderRefunded) { r.RefundAmount, r.Items = dec.MustParse("0"), nil }, "RefundAmount is 0 and no item has a unit"},
		{"no money and no units", func(r *OrderRefunded) {
			r.RefundAmount, r.Items[0].Quantity, r.Items[1].Quantity = dec.MustParse("0"), 0, 0
		}, "RefundAmount is 0 and no item has a unit"},
		{"line 0", func(r *OrderRefunded) { r.Items[1].Line = 0 }, "item 2 Line 0 is below 1"},
		{"a line twice", func(r *OrderRefunded) { r.Items[1].Line = 1 }, "item 2 Line 1 is on an earlier item too"},
		{"no product", func(r *OrderRefunded) { r.Items[1].ProductID = "" }, "line 2 ProductID is empty"},
		{"negative quantity", func(r *OrderRefunded) { r.Items[1].Quantity = -1 }, "line 2 Quantity -1 is not from 0 to 2147483647"},
		{"quantity over the limit", func(r *OrderRefunded) { r.Items[1].Quantity = math.MaxInt32 + 1 }, "line 2 Quantity 2147483648 is not from 0 to 2147483647"},
		{"negative item amount", func(r *OrderRefunded) { r.Items[1].Amount = dec.MustParse("-1") }, "line 2 Amount -1 is negative"},
		{"item with no units and no money", func(r *OrderRefunded) { r.Items[1].Quantity, r.Items[1].Amount = 0, dec.MustParse("0") }, "line 2 Quantity is 0 and its Amount is 0"},
		{"negative CV", func(r *OrderRefunded) { r.Items[1].CVPoints = dec.MustParse("-1") }, "line 2 CVPoints -1 is negative"},
		{"long reason", func(r *OrderRefunded) { r.Reason = strings.Repeat("é", 501) }, "Reason is 1002 bytes long; the limit is 1000"},
		{"NUL in reason", func(r *OrderRefunded) { r.Reason = "a\x00b" }, "Reason holds a NUL byte"},
		{"no time", func(r *OrderRefunded) { r.RefundedAt = time.Time{} }, "RefundedAt is not set"},
		{"time in the year 10000", func(r *OrderRefunded) { r.RefundedAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC) },
			"RefundedAt is in the year 10000 in UTC; the year has to be from 1 to 9999"},
	}
}

// mismatchedRefunds returns changes that make a refund not fit its order.
func mismatchedRefunds() []brokenRefund {
	return []brokenRefund{
		{"another distributor", func(r *OrderRefunded) { r.UserID = bob }, "UserID " + bob + " is not the order's distributor, " + alice},
		{"another currency", func(r *OrderRefunded) { r.Currency = "CAD" }, `Currency "CAD" is not the order's currency, "USD"`},
		{"before the payment", func(r *OrderRefunded) { r.RefundedAt = testOrder("A-1").CompletedAt.Add(-time.Microsecond) },
			"RefundedAt 2026-12-02 12:00:00.123455 +0000 UTC is before the order's payment at 2026-12-02 12:00:00.123456 +0000 UTC"},
		{"a line the order doesn't have", func(r *OrderRefunded) { r.Items[1].Line = 3 }, "Items name line 3; the order has 2"},
		{"the product of another line", func(r *OrderRefunded) { r.Items[0].ProductID = "p2" }, `line 1 ProductID "p2" is not the product on that line of the order, "p1"`},
		{"another CV", func(r *OrderRefunded) { r.Items[0].CVPoints = dec.MustParse("10") }, "line 1 CVPoints 10 is not the CV on that line of the order, 10.1"},
	}
}

// brokenChargeback is a change that breaks one rule, and what the refusal says.
type brokenChargeback struct {
	name   string
	change func(c *OrderChargedBack)
	says   string
}

func brokenChargebacks() []brokenChargeback {
	return []brokenChargeback{
		{"no dispute ID", func(c *OrderChargedBack) { c.GatewayDisputeID = "" }, "GatewayDisputeID is empty"},
		{"no order ID", func(c *OrderChargedBack) { c.OrderID = "" }, "OrderID is empty"},
		{"no shop", func(c *OrderChargedBack) { c.ShopID = "" }, "ShopID is empty"},
		{"distributor is no UUID", func(c *OrderChargedBack) { c.UserID = "alice" }, `UserID "alice" is not a UUID`},
		{"negative amount", func(c *OrderChargedBack) { c.ChargebackAmount = dec.MustParse("-1") }, "ChargebackAmount -1 is negative"},
		{"no amount", func(c *OrderChargedBack) { c.ChargebackAmount = dec.MustParse("0") }, "ChargebackAmount is 0"},
		{"long reason", func(c *OrderChargedBack) { c.DisputeReason = strings.Repeat("x", 1001) }, "DisputeReason is 1001 bytes long; the limit is 1000"},
		{"invalid UTF-8 in reason", func(c *OrderChargedBack) { c.DisputeReason = "a\xff" }, "DisputeReason is not valid UTF-8"},
		{"no time", func(c *OrderChargedBack) { c.ChargedBackAt = time.Time{} }, "ChargedBackAt is not set"},
	}
}

func mismatchedChargebacks() []brokenChargeback {
	return []brokenChargeback{
		{"another distributor", func(c *OrderChargedBack) { c.UserID = bob }, "UserID " + bob + " is not the order's distributor, " + alice},
		{"another currency", func(c *OrderChargedBack) { c.Currency = "CAD" }, `Currency "CAD" is not the order's currency, "USD"`},
		{"before the payment", func(c *OrderChargedBack) { c.ChargedBackAt = testOrder("A-1").CompletedAt.Add(-time.Microsecond) },
			"ChargedBackAt 2026-12-02 12:00:00.123455 +0000 UTC is before the order's payment at 2026-12-02 12:00:00.123456 +0000 UTC"},
	}
}

func TestPrepareRefund_ReturnsTheStoredForm(t *testing.T) {
	want := testRefund("R-1")
	want.UserID, want.Items[0].CVPoints = alice, dec.MustParse("10.1")
	sent := want
	sent.UserID, sent.RefundAmount = strings.ToUpper(alice), dec.MustParse("24.990")
	sent.RefundedAt = want.RefundedAt.Add(999 * time.Nanosecond).In(time.FixedZone("UTC-5", -5*60*60))
	sent.Items = slices.Clone(want.Items)
	sent.Items[0].CVPoints, sent.Items[1].Amount = dec.MustParse("10.10"), dec.MustParse("5.00")
	slices.Reverse(sent.Items)
	before := slices.Clone(sent.Items)

	got, err := prepareRefund(sent)

	require.NoError(t, err)
	assert.Equal(t, want, got)
	assert.Equal(t, before, sent.Items, "the caller's items")
}

func TestPrepareRefund_AcceptsValuesAtTheirLimits(t *testing.T) {
	want := testRefund(strings.Repeat("r", 200))
	want.Reason = strings.Repeat("é", 500)
	want.RefundedAt = time.Date(9999, 12, 31, 23, 59, 59, 999_999_000, time.UTC)
	want.Items[0].Quantity = math.MaxInt32
	want.Items[1].Quantity = 0

	moneyOnly, unitsOnly := testRefund("R-1"), testRefund("R-1")
	moneyOnly.Items = nil
	unitsOnly.RefundAmount = dec.MustParse("0")
	unitsOnly.Items[0].Amount, unitsOnly.Items[1].Amount = dec.MustParse("0"), dec.MustParse("0")

	for name, want := range map[string]OrderRefunded{"longest and largest": want, "money and no items": moneyOnly, "units and no money": unitsOnly} {
		got, err := prepareRefund(want)

		require.NoError(t, err, name)
		assert.Equal(t, want, got, name)
	}
}

func TestPrepareRefund_RefusesARefundThatBreaksARule(t *testing.T) {
	for _, tc := range brokenRefunds() {
		r := testRefund("R-1")
		tc.change(&r)
		_, err := prepareRefund(r)
		assert.EqualError(t, err, tc.says, tc.name)
		var refused *OrderRefusedError
		assert.ErrorAs(t, err, &refused, tc.name)
	}
}

func TestMatchRefund_FillsInTheDistributorAndTheCV(t *testing.T) {
	empty, filled := testRefund("R-1"), testRefund("R-1")
	filled.UserID, filled.Items[0].CVPoints = alice, dec.MustParse("10.1")
	for name, sent := range map[string]OrderRefunded{"neither is sent": empty, "both are sent": filled} {
		sent.RefundedAt = testOrder("A-1").CompletedAt

		require.NoError(t, matchRefund(&sent, testOrder("A-1")), name)

		assert.Equal(t, alice, sent.UserID, name)
		assert.Equal(t, []string{"10.1", "0"}, []string{sent.Items[0].CVPoints.String(), sent.Items[1].CVPoints.String()}, name)
	}
}

func TestMatchRefund_RefusesARefundThatDoesNotFitTheOrder(t *testing.T) {
	for _, tc := range mismatchedRefunds() {
		r := testRefund("R-1")
		tc.change(&r)
		err := matchRefund(&r, testOrder("A-1"))
		assert.EqualError(t, err, tc.says, tc.name)
		var refused *OrderRefusedError
		assert.ErrorAs(t, err, &refused, tc.name)
	}
}

func TestPrepareChargeback_ReturnsTheStoredForm(t *testing.T) {
	want := testChargeback("D-1")
	want.UserID = alice
	sent := want
	sent.UserID, sent.ChargebackAmount = strings.ToUpper(alice), dec.MustParse("71.420")
	sent.ChargedBackAt = want.ChargedBackAt.Add(999 * time.Nanosecond).In(time.FixedZone("UTC-5", -5*60*60))

	got, err := prepareChargeback(sent)

	require.NoError(t, err)
	assert.Equal(t, want, got)

	want = testChargeback(strings.Repeat("d", 200))
	want.DisputeReason = strings.Repeat("é", 500)
	want.ChargedBackAt = time.Date(9999, 12, 31, 23, 59, 59, 999_999_000, time.UTC)
	got, err = prepareChargeback(want)
	require.NoError(t, err, "values at their limits")
	assert.Equal(t, want, got, "values at their limits")
}

func TestPrepareChargeback_RefusesAChargebackThatBreaksARule(t *testing.T) {
	for _, tc := range brokenChargebacks() {
		c := testChargeback("D-1")
		tc.change(&c)
		_, err := prepareChargeback(c)
		assert.EqualError(t, err, tc.says, tc.name)
		var refused *OrderRefusedError
		assert.ErrorAs(t, err, &refused, tc.name)
	}
}

// changedRefund is a change to a refund and the fields that then differ.
type changedRefund struct {
	name   string
	change func(r *OrderRefunded)
	fields []string
}

func changedRefunds() []changedRefund {
	return []changedRefund{
		{"order", func(r *OrderRefunded) { r.OrderID = "A-2" }, []string{"OrderID"}},
		{"distributor", func(r *OrderRefunded) { r.UserID = bob }, []string{"UserID"}},
		{"amount", func(r *OrderRefunded) { r.RefundAmount = dec.MustParse("25") }, []string{"RefundAmount"}},
		{"currency", func(r *OrderRefunded) { r.Currency = "CAD" }, []string{"Currency"}},
		{"item removed", func(r *OrderRefunded) { r.Items = r.Items[:1] }, []string{"Items"}},
		{"another line", func(r *OrderRefunded) { r.Items[1].Line = 3 }, []string{"Items"}},
		{"product", func(r *OrderRefunded) { r.Items[1].ProductID = "p3" }, []string{"line 2 ProductID"}},
		{"quantity", func(r *OrderRefunded) { r.Items[0].Quantity = 2 }, []string{"line 1 Quantity"}},
		{"item amount", func(r *OrderRefunded) { r.Items[1].Amount = dec.MustParse("4") }, []string{"line 2 Amount"}},
		{"CV", func(r *OrderRefunded) { r.Items[0].CVPoints = dec.MustParse("10") }, []string{"line 1 CVPoints"}},
		{"CV of a line saved with none", func(r *OrderRefunded) { r.Items[1].CVPoints = dec.MustParse("5") }, []string{"line 2 CVPoints"}},
		{"reason", func(r *OrderRefunded) { r.Reason = "late" }, []string{"Reason"}},
		{"time", func(r *OrderRefunded) { r.RefundedAt = r.RefundedAt.Add(time.Microsecond) }, []string{"RefundedAt"}},
		{"two fields", func(r *OrderRefunded) { r.Reason, r.OrderID = "late", "A-2" }, []string{"OrderID", "Reason"}},
	}
}

// changedChargeback is a change to a chargeback and the fields that then differ.
type changedChargeback struct {
	name   string
	change func(c *OrderChargedBack)
	fields []string
}

func changedChargebacks() []changedChargeback {
	return []changedChargeback{
		{"order", func(c *OrderChargedBack) { c.OrderID = "A-2" }, []string{"OrderID"}},
		{"distributor", func(c *OrderChargedBack) { c.UserID = bob }, []string{"UserID"}},
		{"amount", func(c *OrderChargedBack) { c.ChargebackAmount = dec.MustParse("1") }, []string{"ChargebackAmount"}},
		{"currency", func(c *OrderChargedBack) { c.Currency = "CAD" }, []string{"Currency"}},
		{"reason", func(c *OrderChargedBack) { c.DisputeReason = "duplicate" }, []string{"DisputeReason"}},
		{"time", func(c *OrderChargedBack) { c.ChargedBackAt = c.ChargedBackAt.Add(time.Microsecond) }, []string{"ChargedBackAt"}},
		{"two fields", func(c *OrderChargedBack) { c.DisputeReason, c.Currency = "duplicate", "CAD" }, []string{"Currency", "DisputeReason"}},
	}
}

func TestDifferingRefundFields_NamesEachFieldInOrder(t *testing.T) {
	saved := withOrderFields(testRefund("R-1"))
	for _, tc := range changedRefunds() {
		sent := testRefund("R-1")
		tc.change(&sent)
		assert.Equal(t, tc.fields, differingRefundFields(saved, sent), tc.name)
	}
	assert.Empty(t, differingRefundFields(saved, testRefund("R-1")), "sent with no distributor and no CV")
	assert.Empty(t, differingRefundFields(saved, saved), "sent as it was saved")
	same := withOrderFields(saved)
	same.RefundAmount, same.Items[0].Amount, same.Items[0].CVPoints = dec.MustParse("24.990"), dec.MustParse("19.990"), dec.MustParse("10.10")
	same.RefundedAt = saved.RefundedAt.In(time.FixedZone("UTC-5", -5*60*60))
	assert.Empty(t, differingRefundFields(saved, same), "the same amounts and time, written another way")
}

func TestDifferingChargebackFields_NamesEachFieldInOrder(t *testing.T) {
	saved := testChargeback("D-1")
	saved.UserID = alice
	for _, tc := range changedChargebacks() {
		sent := testChargeback("D-1")
		tc.change(&sent)
		assert.Equal(t, tc.fields, differingChargebackFields(saved, sent), tc.name)
	}
	assert.Empty(t, differingChargebackFields(saved, testChargeback("D-1")), "sent with no distributor")
	assert.Empty(t, differingChargebackFields(saved, saved), "sent as it was saved")
	same := saved
	same.ChargebackAmount, same.ChargedBackAt = dec.MustParse("71.420"), saved.ChargedBackAt.In(time.FixedZone("UTC-5", -5*60*60))
	assert.Empty(t, differingChargebackFields(saved, same), "the same amount and time, written another way")
}

func TestRefundConflictError_NamesTheRecordAndTheFields(t *testing.T) {
	assert.EqualError(t, &RefundConflictError{Kind: kindRefund, ID: "R-1", ShopID: "web", Fields: []string{"OrderID", "Reason"}},
		`refund "R-1" from shop "web" is already saved with other content in: OrderID, Reason`)
	assert.EqualError(t, &RefundConflictError{Kind: kindChargeback, ID: "D-1", ShopID: "web", Fields: strings.Split("a b c d e f g h i j k", " ")},
		`chargeback "D-1" from shop "web" is already saved with other content in: a, b, c, d, e, f, g, h, i, j and 1 more`)
}
