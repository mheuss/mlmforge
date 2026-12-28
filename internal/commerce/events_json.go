package commerce

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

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

// decodeKnownKeys decodes JSON into v and refuses a key that v has no field for.
func decodeKnownKeys(data []byte, v any, what string) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	err := decoder.Decode(v)
	if err == nil {
		return nil
	}
	// The json package has no error type for an unknown key, only this text.
	if quoted, found := strings.CutPrefix(err.Error(), "json: unknown field "); found {
		if key, unquoteErr := strconv.Unquote(quoted); unquoteErr == nil {
			return fmt.Errorf("unknown key %.200q in %s", key, what)
		}
	}
	return err
}

// UnmarshalJSON decodes an order and refuses an unknown key, a missing or null
// shop or total, and an empty shop.
func (o *OrderCompleted) UnmarshalJSON(data []byte) error {
	type plain OrderCompleted
	type orderJSON struct {
		plain
		ShopID requiredField[string]
		Total  requiredField[dec.Amount]
	}
	var in orderJSON
	if err := decodeKnownKeys(data, &in, "an order"); err != nil {
		return err
	}
	shopErr := in.ShopID.check("ShopID")
	if shopErr == nil && in.ShopID.value == "" {
		shopErr = errors.New("ShopID is empty")
	}
	if err := errors.Join(shopErr, in.Total.check("Total")); err != nil {
		return fmt.Errorf("order %.200q: %w", in.OrderID, err)
	}
	in.plain.ShopID, in.plain.Total = in.ShopID.value, in.Total.value
	*o = OrderCompleted(in.plain)
	return nil
}

// UnmarshalJSON decodes a line and refuses an unknown key and a missing or null
// quantity, price or CV.
func (i *OrderItem) UnmarshalJSON(data []byte) error {
	type plain OrderItem
	type lineJSON struct {
		plain
		Quantity requiredField[int]
		Price    requiredField[dec.Amount]
		CVPoints requiredField[dec.Amount]
	}
	var in lineJSON
	if err := decodeKnownKeys(data, &in, "an order line"); err != nil {
		return err
	}
	if err := errors.Join(in.Quantity.check("Quantity"), in.Price.check("Price"), in.CVPoints.check("CVPoints")); err != nil {
		return fmt.Errorf("order line with product %.200q: %w", in.ProductID, err)
	}
	in.plain.Quantity, in.plain.Price, in.plain.CVPoints = in.Quantity.value, in.Price.value, in.CVPoints.value
	*i = OrderItem(in.plain)
	return nil
}
