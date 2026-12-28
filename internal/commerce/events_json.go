package commerce

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/mlmforge/mlmforge/internal/dec"
)

// requiredField holds a JSON value whose key has to be present and not null.
type requiredField[T any] struct {
	value T
	seen  bool
	err   error
}

// UnmarshalJSON records that the key was sent, and any decoding failure.
func (f *requiredField[T]) UnmarshalJSON(data []byte) error {
	f.seen = true
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		f.err = errors.New("got null")
		return nil
	}
	f.err = json.Unmarshal(data, &f.value)
	return nil
}

// check returns why the value under key cannot be used, or nil.
func (f *requiredField[T]) check(key string) error {
	if !f.seen {
		return fmt.Errorf("%s is missing", key)
	}
	if f.err != nil {
		return fmt.Errorf("%s: %w", key, f.err)
	}
	return nil
}

// UnmarshalJSON decodes an order and refuses a missing or null shop or
// total, and an empty shop.
func (o *OrderCompleted) UnmarshalJSON(data []byte) error {
	type plain OrderCompleted
	type orderJSON struct {
		plain
		ShopID requiredField[string]
		Total  requiredField[dec.Amount]
	}
	var in orderJSON
	if err := json.Unmarshal(data, &in); err != nil {
		return err
	}
	shopErr := in.ShopID.check("ShopID")
	if shopErr == nil && in.ShopID.value == "" {
		shopErr = errors.New("ShopID is empty")
	}
	if err := errors.Join(shopErr, in.Total.check("Total")); err != nil {
		return fmt.Errorf("order %q: %w", in.OrderID, err)
	}
	in.plain.ShopID, in.plain.Total = in.ShopID.value, in.Total.value
	*o = OrderCompleted(in.plain)
	return nil
}

// UnmarshalJSON decodes a line and refuses a missing or null quantity, price or CV.
func (i *OrderItem) UnmarshalJSON(data []byte) error {
	type plain OrderItem
	type lineJSON struct {
		plain
		Quantity requiredField[int]
		Price    requiredField[dec.Amount]
		CVPoints requiredField[dec.Amount]
	}
	var in lineJSON
	if err := json.Unmarshal(data, &in); err != nil {
		return err
	}
	if err := errors.Join(in.Quantity.check("Quantity"), in.Price.check("Price"), in.CVPoints.check("CVPoints")); err != nil {
		return fmt.Errorf("order line with product %q: %w", in.ProductID, err)
	}
	in.plain.Quantity, in.plain.Price, in.plain.CVPoints = in.Quantity.value, in.Price.value, in.CVPoints.value
	*i = OrderItem(in.plain)
	return nil
}
