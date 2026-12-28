package commerce

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/currency"
	"github.com/mlmforge/mlmforge/internal/dec"
	"github.com/mlmforge/mlmforge/internal/platform"
)

// SavedOrder is an order as it was stored, and when.
type SavedOrder struct {
	Order   OrderCompleted
	SavedAt time.Time
}

// SaveResult is the stored order. AlreadySaved is true when an earlier save
// stored it.
type SaveResult struct {
	SavedOrder
	AlreadySaved bool
}

// ErrOrderNotFound reports that a shop has no saved order with an ID.
var ErrOrderNotFound = errors.New("order not found")

// OrderConflictError reports an order whose shop and ID are saved with other content.
type OrderConflictError struct {
	OrderID string
	ShopID  string
	Fields  []string // The fields that differ, such as "Total" or "line 2 CVPoints"
}

func (e *OrderConflictError) Error() string {
	fields, more := e.Fields, ""
	if n := len(fields) - maxNamedFields; n > 0 {
		fields, more = fields[:maxNamedFields], fmt.Sprintf(" and %d more", n)
	}
	return fmt.Sprintf("order %q from shop %q is already saved with other content in: %s%s", e.OrderID, e.ShopID, strings.Join(fields, ", "), more)
}

const (
	maxIDBytes      = 200
	maxAmountPlaces = 10
	maxNamedFields  = 10
)

// amountLimit is the first amount too large to save.
var amountLimit = dec.MustParse("1e15")

// prepareOrder checks an order and returns it in its stored form.
func prepareOrder(o OrderCompleted) (OrderCompleted, error) {
	var err error
	if err := checkID("OrderID", o.OrderID); err != nil {
		return OrderCompleted{}, err
	}
	if err := checkID("ShopID", o.ShopID); err != nil {
		return OrderCompleted{}, err
	}
	if o.UserID, err = storedUUID("UserID", o.UserID); err != nil {
		return OrderCompleted{}, err
	}
	if o.CustomerID != "" {
		if o.CustomerID, err = storedUUID("CustomerID", o.CustomerID); err != nil {
			return OrderCompleted{}, err
		}
		if o.CustomerID == o.UserID {
			return OrderCompleted{}, fmt.Errorf("CustomerID and UserID are both %s", o.UserID)
		}
	}
	if err := checkID("MarketID", o.MarketID); err != nil {
		return OrderCompleted{}, err
	}
	switch o.OrderType {
	case OrderTypeSignup, OrderTypeStore, OrderTypeAutoship:
	default:
		return OrderCompleted{}, fmt.Errorf("OrderType %.200q is not signup, store or autoship", o.OrderType)
	}
	if _, known := currency.MinorUnits(o.Currency); !known {
		return OrderCompleted{}, fmt.Errorf("the Currency %.200q is not a known ISO 4217 code", o.Currency)
	}
	if err := checkAmount("Total", o.Total); err != nil {
		return OrderCompleted{}, err
	}
	if len(o.Items) == 0 {
		return OrderCompleted{}, errors.New("the order has no Items")
	}
	o.Total = storedAmount(o.Total)
	o.Items = slices.Clone(o.Items)
	for i := range o.Items {
		item := &o.Items[i]
		if err := checkItem(*item, o.Currency); err != nil {
			return OrderCompleted{}, fmt.Errorf("line %d: %w", i+1, err)
		}
		item.Price, item.CVPoints = storedAmount(item.Price), storedAmount(item.CVPoints)
	}
	o.CompletedAt = o.CompletedAt.Truncate(time.Microsecond).UTC()
	if o.CompletedAt.IsZero() {
		return OrderCompleted{}, errors.New("CompletedAt is not set")
	}
	if err := checkYear("CompletedAt", o.CompletedAt); err != nil {
		return OrderCompleted{}, err
	}
	return o, nil
}

func checkItem(item OrderItem, orderCurrency string) error {
	if err := checkID("ProductID", item.ProductID); err != nil {
		return err
	}
	if item.Quantity < 1 || item.Quantity > math.MaxInt32 {
		return fmt.Errorf("the Quantity %d is not from 1 to %d", item.Quantity, math.MaxInt32)
	}
	if err := checkAmount("Price", item.Price); err != nil {
		return err
	}
	if item.Currency != orderCurrency {
		return fmt.Errorf("the Currency %.200q is not the order's Currency %q", item.Currency, orderCurrency)
	}
	return checkAmount("CVPoints", item.CVPoints)
}

func checkID(field, id string) error {
	switch problem := platform.TextProblem(id); {
	case id == "":
		return fmt.Errorf("%s is empty", field)
	case len(id) > maxIDBytes:
		return fmt.Errorf("%s %.20q... is %d bytes long; the limit is %d", field, id, len(id), maxIDBytes)
	case problem != "":
		return fmt.Errorf("%s %q %s", field, id, problem)
	case strings.TrimSpace(id) != id:
		return fmt.Errorf("%s %q starts or ends with a space", field, id)
	}
	return nil
}

func checkAmount(field string, a dec.Amount) error {
	switch {
	case a.IsNegative():
		return fmt.Errorf("%s %s is negative", field, a)
	case a.GreaterThanOrEqual(amountLimit.Decimal):
		return fmt.Errorf("%s %s is not below 10^15", field, a)
	case a.Scale() > maxAmountPlaces:
		return fmt.Errorf("%s %s has %d decimal places; the limit is %d", field, a.StringFixed(a.Scale()), a.Scale(), maxAmountPlaces)
	}
	return nil
}

func checkYear(what string, at time.Time) error {
	if year := at.UTC().Year(); year < 1 || year > 9999 {
		return fmt.Errorf("%s is in the year %d in UTC; the year has to be from 1 to 9999", what, year)
	}
	return nil
}

// storedAmount returns a without trailing zeros after the point.
func storedAmount(a dec.Amount) dec.Amount {
	return dec.MustParse(a.String())
}

func storedUUID(field, id string) (string, error) {
	canonical, ok := platform.CanonicalUUID(id)
	if !ok {
		return "", fmt.Errorf("%s %.200q is not a UUID", field, id)
	}
	if canonical == uuid.Nil.String() {
		return "", fmt.Errorf("%s is all zeros", field)
	}
	return canonical, nil
}

// differingFields names the fields in which two orders in stored form differ.
// It does not compare the currency of each line.
func differingFields(saved, sent OrderCompleted) []string {
	var fields []string
	add := func(differs bool, field string) {
		if differs {
			fields = append(fields, field)
		}
	}
	add(saved.OrderID != sent.OrderID, "OrderID")
	add(saved.ShopID != sent.ShopID, "ShopID")
	add(saved.UserID != sent.UserID, "UserID")
	add(saved.CustomerID != sent.CustomerID, "CustomerID")
	add(saved.MarketID != sent.MarketID, "MarketID")
	add(saved.OrderType != sent.OrderType, "OrderType")
	if len(saved.Items) != len(sent.Items) {
		add(true, "Items")
	} else {
		for i, a := range saved.Items {
			b, line := sent.Items[i], fmt.Sprintf("line %d ", i+1)
			add(a.ProductID != b.ProductID, line+"ProductID")
			add(a.Quantity != b.Quantity, line+"Quantity")
			add(!a.Price.Equal(b.Price.Decimal), line+"Price")
			add(!a.CVPoints.Equal(b.CVPoints.Decimal), line+"CVPoints")
		}
	}
	add(!saved.Total.Equal(sent.Total.Decimal), "Total")
	add(saved.Currency != sent.Currency, "Currency")
	add(!saved.CompletedAt.Equal(sent.CompletedAt), "CompletedAt")
	return fields
}
