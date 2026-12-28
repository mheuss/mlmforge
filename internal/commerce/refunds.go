package commerce

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/mlmforge/mlmforge/internal/platform"
)

// SavedRefund is a refund as it was stored, and when.
type SavedRefund struct {
	Refund  OrderRefunded
	SavedAt time.Time
}

// SavedChargeback is a chargeback as it was stored, and when.
type SavedChargeback struct {
	Chargeback OrderChargedBack
	SavedAt    time.Time
}

// DistributorRefunds is one distributor's refunds and chargebacks. Each list is
// in order of time, then shop, then ID.
type DistributorRefunds struct {
	UserID      string
	Refunds     []SavedRefund
	Chargebacks []SavedChargeback
}

// The kinds in a RefundConflictError.
const (
	kindRefund     = "refund"
	kindChargeback = "chargeback"
)

// RefundConflictError reports a refund or chargeback whose shop and ID are saved
// with other content.
type RefundConflictError struct {
	Kind   string // "refund" or "chargeback"
	ID     string
	ShopID string
	Fields []string // The fields that differ, such as "RefundAmount" or "line 2 Quantity"
}

func (e *RefundConflictError) Error() string {
	return fmt.Sprintf("%s %q from shop %q is already saved with other content in: %s", e.Kind, e.ID, e.ShopID, nameFields(e.Fields))
}

const maxReasonBytes = 1000

// prepareRefund checks what can be checked without the order. It returns the
// refund in its stored form. It does not fill in UserID or CVPoints.
func prepareRefund(r OrderRefunded) (OrderRefunded, error) {
	var err error
	if err := checkID("RefundID", r.RefundID); err != nil {
		return OrderRefunded{}, err
	}
	if r.UserID, err = prepareNames(r.OrderID, r.ShopID, r.UserID); err != nil {
		return OrderRefunded{}, err
	}
	if err := checkAmount("RefundAmount", r.RefundAmount); err != nil {
		return OrderRefunded{}, err
	}
	r.RefundAmount = storedAmount(r.RefundAmount)
	if r.Items, err = prepareRefundItems(r.Items); err != nil {
		return OrderRefunded{}, err
	}
	hasUnits := slices.ContainsFunc(r.Items, func(i RefundItem) bool { return i.Quantity > 0 })
	if r.RefundAmount.IsZero() && !hasUnits {
		return OrderRefunded{}, refuse("RefundAmount", "is 0 and no item has a unit")
	}
	if err := checkReason("Reason", r.Reason); err != nil {
		return OrderRefunded{}, err
	}
	if r.RefundedAt, err = storedTime("RefundedAt", r.RefundedAt); err != nil {
		return OrderRefunded{}, err
	}
	return r, nil
}

// prepareChargeback checks what can be checked without the order. It returns the
// chargeback in its stored form. It does not fill in UserID.
func prepareChargeback(c OrderChargedBack) (OrderChargedBack, error) {
	var err error
	if err := checkID("GatewayDisputeID", c.GatewayDisputeID); err != nil {
		return OrderChargedBack{}, err
	}
	if c.UserID, err = prepareNames(c.OrderID, c.ShopID, c.UserID); err != nil {
		return OrderChargedBack{}, err
	}
	if err := checkAmount("ChargebackAmount", c.ChargebackAmount); err != nil {
		return OrderChargedBack{}, err
	}
	if c.ChargebackAmount.IsZero() {
		return OrderChargedBack{}, refuse("ChargebackAmount", "is 0")
	}
	c.ChargebackAmount = storedAmount(c.ChargebackAmount)
	if err := checkReason("DisputeReason", c.DisputeReason); err != nil {
		return OrderChargedBack{}, err
	}
	if c.ChargedBackAt, err = storedTime("ChargedBackAt", c.ChargedBackAt); err != nil {
		return OrderChargedBack{}, err
	}
	return c, nil
}

// prepareNames checks an order ID, a shop ID and a distributor. It returns the
// distributor in its stored form, or "" when none was sent.
func prepareNames(orderID, shopID, userID string) (string, error) {
	if err := checkID("OrderID", orderID); err != nil {
		return "", err
	}
	if err := checkID("ShopID", shopID); err != nil {
		return "", err
	}
	if userID == "" {
		return "", nil
	}
	return storedUUID("UserID", userID)
}

// prepareRefundItems returns the items in their stored form, sorted by line.
func prepareRefundItems(sent []RefundItem) ([]RefundItem, error) {
	var items []RefundItem
	seen := map[int]bool{}
	for i, item := range sent {
		if item.Line < 1 {
			return nil, refuse(fmt.Sprintf("item %d Line", i+1), "%d is below 1", item.Line)
		}
		if seen[item.Line] {
			return nil, refuse(fmt.Sprintf("item %d Line", i+1), "%d is on an earlier item too", item.Line)
		}
		seen[item.Line] = true
		line := fmt.Sprintf("line %d ", item.Line)
		if err := checkID(line+"ProductID", item.ProductID); err != nil {
			return nil, err
		}
		if item.Quantity < 0 || item.Quantity > math.MaxInt32 {
			return nil, refuse(line+"Quantity", "%d is not from 0 to %d", item.Quantity, math.MaxInt32)
		}
		if err := checkAmount(line+"Amount", item.Amount); err != nil {
			return nil, err
		}
		if item.Quantity == 0 && item.Amount.IsZero() {
			return nil, refuse(line+"Quantity", "is 0 and its Amount is 0")
		}
		if err := checkAmount(line+"CVPoints", item.CVPoints); err != nil {
			return nil, err
		}
		item.Amount, item.CVPoints = storedAmount(item.Amount), storedAmount(item.CVPoints)
		items = append(items, item)
	}
	slices.SortFunc(items, func(a, b RefundItem) int { return cmp.Compare(a.Line, b.Line) })
	return items, nil
}

// checkReason leaves the text out of its errors, because it can hold personal
// data.
func checkReason(field, reason string) error {
	if len(reason) > maxReasonBytes {
		return refuse(field, "is %d bytes long; the limit is %d", len(reason), maxReasonBytes)
	}
	if problem := platform.TextProblem(reason); problem != "" {
		return refuse(field, "%s", problem)
	}
	return nil
}

// matchRefund checks a prepared refund against its order and fills in the
// distributor and the CV.
func matchRefund(r *OrderRefunded, order OrderCompleted) error {
	if err := matchOrder(&r.UserID, r.Currency, "RefundedAt", r.RefundedAt, order); err != nil {
		return err
	}
	for i := range r.Items {
		item := &r.Items[i]
		if item.Line > len(order.Items) {
			return refuse("Items", "name line %d; the order has %d", item.Line, len(order.Items))
		}
		sold, line := order.Items[item.Line-1], fmt.Sprintf("line %d ", item.Line)
		if item.ProductID != sold.ProductID {
			return refuse(line+"ProductID", "%q is not the product on that line of the order, %q", item.ProductID, sold.ProductID)
		}
		if !item.CVPoints.IsZero() && !item.CVPoints.Equal(sold.CVPoints.Decimal) {
			return refuse(line+"CVPoints", "%s is not the CV on that line of the order, %s", item.CVPoints, sold.CVPoints)
		}
		item.CVPoints = sold.CVPoints
	}
	return nil
}

// matchOrder checks a distributor, a currency and a time against the order, and
// fills in the distributor.
func matchOrder(userID *string, currency, timeField string, at time.Time, order OrderCompleted) error {
	if *userID != "" && *userID != order.UserID {
		return refuse("UserID", "%s is not the order's distributor, %s", *userID, order.UserID)
	}
	*userID = order.UserID
	if currency != order.Currency {
		return refuse("Currency", "%.200q is not the order's currency, %q", currency, order.Currency)
	}
	if at.Before(order.CompletedAt) {
		return refuse(timeField, "%s is before the order's payment at %s", at, order.CompletedAt)
	}
	return nil
}

// differingRefundFields names the fields in which a prepared refund differs from
// the saved one. It compares UserID and CVPoints only when they were sent.
func differingRefundFields(saved, sent OrderRefunded) []string {
	var fields []string
	add := func(differs bool, field string) {
		if differs {
			fields = append(fields, field)
		}
	}
	add(saved.OrderID != sent.OrderID, "OrderID")
	add(sent.UserID != "" && saved.UserID != sent.UserID, "UserID")
	add(!saved.RefundAmount.Equal(sent.RefundAmount.Decimal), "RefundAmount")
	add(saved.Currency != sent.Currency, "Currency")
	if !slices.EqualFunc(saved.Items, sent.Items, func(a, b RefundItem) bool { return a.Line == b.Line }) {
		add(true, "Items")
	} else {
		for i, a := range saved.Items {
			b, line := sent.Items[i], fmt.Sprintf("line %d ", a.Line)
			add(a.ProductID != b.ProductID, line+"ProductID")
			add(a.Quantity != b.Quantity, line+"Quantity")
			add(!a.Amount.Equal(b.Amount.Decimal), line+"Amount")
			add(!b.CVPoints.IsZero() && !a.CVPoints.Equal(b.CVPoints.Decimal), line+"CVPoints")
		}
	}
	add(saved.Reason != sent.Reason, "Reason")
	add(!saved.RefundedAt.Equal(sent.RefundedAt), "RefundedAt")
	return fields
}

// differingChargebackFields names the fields in which a prepared chargeback
// differs from the saved one. It compares UserID only when it was sent.
func differingChargebackFields(saved, sent OrderChargedBack) []string {
	var fields []string
	for _, f := range []struct {
		differs bool
		name    string
	}{
		{saved.OrderID != sent.OrderID, "OrderID"},
		{sent.UserID != "" && saved.UserID != sent.UserID, "UserID"},
		{!saved.ChargebackAmount.Equal(sent.ChargebackAmount.Decimal), "ChargebackAmount"},
		{saved.Currency != sent.Currency, "Currency"},
		{saved.DisputeReason != sent.DisputeReason, "DisputeReason"},
		{!saved.ChargedBackAt.Equal(sent.ChargedBackAt), "ChargedBackAt"},
	} {
		if f.differs {
			fields = append(fields, f.name)
		}
	}
	return fields
}
