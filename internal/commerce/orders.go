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
	return fmt.Sprintf("order %q from shop %q is already saved with other content in: %s", e.OrderID, e.ShopID, nameFields(e.Fields))
}

// nameFields lists the first fields and counts the rest.
func nameFields(fields []string) string {
	more := ""
	if n := len(fields) - maxNamedFields; n > 0 {
		fields, more = fields[:maxNamedFields], fmt.Sprintf(" and %d more", n)
	}
	return strings.Join(fields, ", ") + more
}

// OrderRefusedError reports an order, a refund or a chargeback, or a part of
// one, that can't be saved.
type OrderRefusedError struct {
	Field   string // Such as "Total" or "line 2 Price". Empty when no field is named
	Problem string // Follows Field in the error's text
}

func (e *OrderRefusedError) Error() string {
	if e.Field == "" {
		return e.Problem
	}
	return e.Field + " " + e.Problem
}

// refuse returns an OrderRefusedError for a field.
func refuse(field, format string, args ...any) error {
	return &OrderRefusedError{Field: field, Problem: fmt.Sprintf(format, args...)}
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
			return OrderCompleted{}, refuse("CustomerID", "%s is also the distributor", o.CustomerID)
		}
	}
	if err := checkID("MarketID", o.MarketID); err != nil {
		return OrderCompleted{}, err
	}
	switch o.OrderType {
	case OrderTypeSignup, OrderTypeStore, OrderTypeAutoship:
	default:
		return OrderCompleted{}, refuse("OrderType", "%.200q is not signup, store or autoship", o.OrderType)
	}
	if _, known := currency.MinorUnits(o.Currency); !known {
		return OrderCompleted{}, refuse("Currency", "%.200q is not a known ISO 4217 code", o.Currency)
	}
	if err := checkAmount("Total", o.Total); err != nil {
		return OrderCompleted{}, err
	}
	if len(o.Items) == 0 {
		return OrderCompleted{}, refuse("Items", "is empty")
	}
	o.Total = storedAmount(o.Total)
	o.Items = slices.Clone(o.Items)
	for i := range o.Items {
		item := &o.Items[i]
		if err := checkItem(fmt.Sprintf("line %d ", i+1), *item, o.Currency); err != nil {
			return OrderCompleted{}, err
		}
		item.Price, item.CVPoints = storedAmount(item.Price), storedAmount(item.CVPoints)
	}
	if o.CompletedAt, err = storedTime("CompletedAt", o.CompletedAt); err != nil {
		return OrderCompleted{}, err
	}
	return o, nil
}

// checkItem checks one line of an order. Each field it names starts with line.
func checkItem(line string, item OrderItem, orderCurrency string) error {
	if err := checkID(line+"ProductID", item.ProductID); err != nil {
		return err
	}
	if item.Quantity < 1 || item.Quantity > math.MaxInt32 {
		return refuse(line+"Quantity", "%d is not from 1 to %d", item.Quantity, math.MaxInt32)
	}
	if err := checkAmount(line+"Price", item.Price); err != nil {
		return err
	}
	if item.Currency != orderCurrency {
		return refuse(line+"Currency", "%.200q is not the order's currency, %q", item.Currency, orderCurrency)
	}
	return checkAmount(line+"CVPoints", item.CVPoints)
}

func checkID(field, id string) error {
	switch problem := platform.TextProblem(id); {
	case id == "":
		return refuse(field, "is empty")
	case len(id) > maxIDBytes:
		return refuse(field, "%.20q... is %d bytes long; the limit is %d", id, len(id), maxIDBytes)
	case problem != "":
		return refuse(field, "%q %s", id, problem)
	case strings.TrimSpace(id) != id:
		return refuse(field, "%q starts or ends with a space", id)
	}
	return nil
}

func checkAmount(field string, a dec.Amount) error {
	switch {
	case a.IsNegative():
		return refuse(field, "%s is negative", a)
	case a.GreaterThanOrEqual(amountLimit.Decimal):
		return refuse(field, "%s is not below 10^15", a)
	case a.Scale() > maxAmountPlaces:
		return refuse(field, "%s has %d decimal places; the limit is %d", a.StringFixed(a.Scale()), a.Scale(), maxAmountPlaces)
	}
	return nil
}

func checkYear(what string, at time.Time) error {
	if problem := yearProblem(at); problem != "" {
		return fmt.Errorf("%s %s", what, problem)
	}
	return nil
}

// yearProblem says why the year of at can't be saved, or returns "".
func yearProblem(at time.Time) string {
	if year := at.UTC().Year(); year < 1 || year > 9999 {
		return fmt.Sprintf("is in the year %d in UTC; the year has to be from 1 to 9999", year)
	}
	return ""
}

// storedTime returns at in UTC, cut to the microsecond.
func storedTime(field string, at time.Time) (time.Time, error) {
	at = at.Truncate(time.Microsecond).UTC()
	if at.IsZero() {
		return time.Time{}, refuse(field, "is not set")
	}
	if problem := yearProblem(at); problem != "" {
		return time.Time{}, refuse(field, "%s", problem)
	}
	return at, nil
}

// storedAmount returns a without trailing zeros after the point.
func storedAmount(a dec.Amount) dec.Amount {
	return dec.MustParse(a.String())
}

func storedUUID(field, id string) (string, error) {
	canonical, ok := platform.CanonicalUUID(id)
	if !ok {
		return "", refuse(field, "%.200q is not a UUID", id)
	}
	if canonical == uuid.Nil.String() {
		return "", refuse(field, "is all zeros")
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
