package commerce

import (
	"bufio"
	"bytes"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mlmforge/mlmforge/internal/dec"
)

// maxOrderLineBytes is the longest line an order file can hold. A carriage
// return counts and the newline does not.
const maxOrderLineBytes = 1 << 20

var byteOrderMark = []byte("\xef\xbb\xbf")

// OrderFile reads a file that holds one JSON order on each line.
type OrderFile struct {
	in   *bufio.Reader
	line int    // The number of the last line read
	buf  []byte // The last line read. Empty after one too long or a read error
}

// NewOrderFile returns an OrderFile that reads from in.
func NewOrderFile(in io.Reader) *OrderFile {
	return &OrderFile{in: bufio.NewReaderSize(in, 64<<10)}
}

// readLine reads the next line into buf, without its newline. It keeps no part
// of a line that is too long.
func (f *OrderFile) readLine() (tooLong bool, err error) {
	f.buf = f.buf[:0]
	for first := true; ; first = false {
		part, err := f.in.ReadSlice('\n')
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) && err != io.EOF {
			f.buf = f.buf[:0]
			return false, fmt.Errorf("read the file after line %d: %w", f.line, err)
		}
		if err == io.EOF && first && len(part) == 0 {
			return false, io.EOF
		}
		if first && f.line == 0 {
			part = bytes.TrimPrefix(part, byteOrderMark)
		}
		part = bytes.TrimSuffix(part, []byte("\n"))
		if tooLong || len(f.buf)+len(part) > maxOrderLineBytes {
			tooLong, f.buf = true, f.buf[:0]
		} else {
			f.buf = append(f.buf, part...)
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			f.line++
			return tooLong, nil
		}
	}
}

// FileOrder is one line of an order file.
type FileOrder struct {
	Line    int
	Order   OrderCompleted
	Problem string // Why the line holds no order. Empty when it holds one
}

// Next returns the next line that is not blank. The error is io.EOF after the
// last one.
func (f *OrderFile) Next() (FileOrder, error) {
	for {
		tooLong, err := f.readLine()
		if err != nil {
			return FileOrder{}, err
		}
		if tooLong {
			return FileOrder{Line: f.line, Problem: fmt.Sprintf("the line is longer than %d bytes", maxOrderLineBytes)}, nil
		}
		if len(bytes.Trim(f.buf, " \t\r")) == 0 {
			continue
		}
		order, err := decodeOrderLine(f.buf)
		if err != nil {
			return FileOrder{Line: f.line, Problem: err.Error()}, nil
		}
		return FileOrder{Line: f.line, Order: order}, nil
	}
}

// orderLine is an order as the file spells it.
type orderLine struct {
	ShopID        jsontext.Value `json:"shop_id"`
	OrderID       jsontext.Value `json:"order_id"`
	DistributorID jsontext.Value `json:"distributor_id"`
	CustomerID    jsontext.Value `json:"customer_id"`
	MarketID      jsontext.Value `json:"market_id"`
	OrderType     jsontext.Value `json:"order_type"`
	Currency      jsontext.Value `json:"currency"`
	Total         jsontext.Value `json:"total"`
	PaidAt        jsontext.Value `json:"paid_at"`
	Items         jsontext.Value `json:"items"`
}

// orderLineItem is an item of an order as the file spells it.
type orderLineItem struct {
	ProductID jsontext.Value `json:"product_id"`
	Quantity  jsontext.Value `json:"quantity"`
	UnitPrice jsontext.Value `json:"unit_price"`
	UnitCV    jsontext.Value `json:"unit_cv"`
}

// decodeOrderLine reads one order. Its errors name the file's keys.
func decodeOrderLine(line []byte) (OrderCompleted, error) {
	if !utf8.Valid(line) {
		return OrderCompleted{}, errors.New("the line is not valid UTF-8 text")
	}
	var in orderLine
	if err := decodeObject(line, &in, "the line"); err != nil {
		return OrderCompleted{}, err
	}
	var absent absentKeys
	absent.check("shop_id", in.ShopID)
	absent.check("order_id", in.OrderID)
	absent.check("distributor_id", in.DistributorID)
	if in.CustomerID == nil {
		absent = append(absent, "customer_id is missing")
	}
	absent.check("market_id", in.MarketID)
	absent.check("order_type", in.OrderType)
	absent.check("currency", in.Currency)
	absent.check("total", in.Total)
	absent.check("paid_at", in.PaidAt)
	absent.check("items", in.Items)
	items, err := decodeItems(in.Items, &absent)
	if err != nil {
		return OrderCompleted{}, err
	}
	if len(absent) > 0 {
		return OrderCompleted{}, errors.New(strings.Join(absent, ", "))
	}

	var values fileValues
	order := OrderCompleted{
		ShopID:      values.text("shop_id", in.ShopID),
		OrderID:     values.text("order_id", in.OrderID),
		UserID:      values.text("distributor_id", in.DistributorID),
		CustomerID:  values.customer("customer_id", in.CustomerID),
		MarketID:    values.text("market_id", in.MarketID),
		OrderType:   values.text("order_type", in.OrderType),
		Currency:    values.text("currency", in.Currency),
		Total:       values.amount("total", in.Total),
		CompletedAt: values.time("paid_at", in.PaidAt),
	}
	for i, item := range items {
		key := fmt.Sprintf("item %d ", i+1)
		order.Items = append(order.Items, OrderItem{
			ProductID: values.text(key+"product_id", item.ProductID),
			Quantity:  values.wholeNumber(key+"quantity", item.Quantity),
			Price:     values.amount(key+"unit_price", item.UnitPrice),
			Currency:  order.Currency,
			CVPoints:  values.amount(key+"unit_cv", item.UnitCV),
		})
	}
	if values.err != nil {
		return OrderCompleted{}, values.err
	}
	return order, nil
}

// decodeItems splits the list of items and adds each absent key to absent.
func decodeItems(list jsontext.Value, absent *absentKeys) ([]orderLineItem, error) {
	switch list.Kind() {
	case jsontext.KindInvalid, jsontext.KindNull:
		return nil, nil
	case jsontext.KindBeginArray:
	default:
		return nil, fmt.Errorf("items is %s, not a list", kindName(list))
	}
	var values []jsontext.Value
	if err := json.Unmarshal(list, &values); err != nil {
		return nil, err
	}
	items := make([]orderLineItem, len(values))
	for i, value := range values {
		name := fmt.Sprintf("item %d", i+1)
		if err := decodeObject(value, &items[i], name); err != nil {
			return nil, err
		}
		absent.check(name+" product_id", items[i].ProductID)
		absent.check(name+" quantity", items[i].Quantity)
		absent.check(name+" unit_price", items[i].UnitPrice)
		absent.check(name+" unit_cv", items[i].UnitCV)
	}
	return items, nil
}

// decodeObject decodes a JSON object into v and refuses a key v has no field for.
func decodeObject(data jsontext.Value, v any, what string) error {
	err := json.Unmarshal(data, v, json.RejectUnknownMembers(true))
	if syntax, ok := errors.AsType[*jsontext.SyntacticError](err); ok {
		if errors.Is(err, jsontext.ErrDuplicateName) {
			return fmt.Errorf("%s has the key %.200q more than once", objectAt(syntax.JSONPointer.Parent(), what), syntax.JSONPointer.LastToken())
		}
		return fmt.Errorf("%s is not valid JSON at or after byte %d", what, syntax.ByteOffset+1)
	}
	if unknown, ok := errors.AsType[*json.SemanticError](err); ok && errors.Is(err, json.ErrUnknownName) {
		return fmt.Errorf("%s has the unknown key %.200q", what, unknown.JSONPointer.LastToken())
	}
	if data.Kind() != jsontext.KindBeginObject {
		return fmt.Errorf("%s is %s, not a JSON object", what, kindName(data))
	}
	return err
}

// objectAt names the object at a place in a line, or returns what when the
// place is not an item.
func objectAt(at jsontext.Pointer, what string) string {
	if i, err := strconv.Atoi(at.LastToken()); err == nil && at.Parent() == "/items" {
		return fmt.Sprintf("item %d", i+1)
	}
	return what
}

// maxAbsentKeys is how many absent keys a reason names.
const maxAbsentKeys = 100

// absentKeys holds what is wrong with the first keys that are missing or null.
type absentKeys []string

func (a *absentKeys) check(key string, value jsontext.Value) {
	if len(*a) >= maxAbsentKeys {
		return
	}
	switch value.Kind() {
	case jsontext.KindInvalid:
		*a = append(*a, key+" is missing")
	case jsontext.KindNull:
		*a = append(*a, key+" is null")
	}
}

// fileValues converts JSON values and keeps the first problem.
type fileValues struct {
	err error
}

func (f *fileValues) fail(format string, args ...any) {
	if f.err == nil {
		f.err = fmt.Errorf(format, args...)
	}
}

func (f *fileValues) text(key string, value jsontext.Value) string {
	if value.Kind() != jsontext.KindString {
		f.fail("%s is %s, not text", key, kindName(value))
		return ""
	}
	var text string
	if err := json.Unmarshal(value, &text); err != nil {
		f.fail("%s: %w", key, err)
	}
	return text
}

// customer returns "" for null, which stands for the distributor's own order.
func (f *fileValues) customer(key string, value jsontext.Value) string {
	if value.Kind() == jsontext.KindNull {
		return ""
	}
	id := f.text(key, value)
	if id == "" {
		f.fail("%s is empty; it has to be null when the distributor bought the order", key)
	}
	return id
}

func (f *fileValues) amount(key string, value jsontext.Value) dec.Amount {
	if value.Kind() != jsontext.KindNumber {
		f.fail("%s is %s, not a number", key, kindName(value))
		return dec.Amount{}
	}
	amount, err := dec.Parse(string(value))
	if err != nil {
		f.fail("%s: %w", key, err)
	}
	return amount
}

func (f *fileValues) wholeNumber(key string, value jsontext.Value) int {
	if value.Kind() != jsontext.KindNumber {
		f.fail("%s is %s, not a number", key, kindName(value))
		return 0
	}
	n, err := strconv.Atoi(string(value))
	if errors.Is(err, strconv.ErrRange) {
		f.fail("%s %.200s is out of range", key, value)
	} else if err != nil {
		f.fail("%s %.200s is not a whole number", key, value)
	}
	return n
}

func (f *fileValues) time(key string, value jsontext.Value) time.Time {
	text := f.text(key, value)
	var at time.Time
	if err := json.Unmarshal(value, &at); err != nil {
		f.fail("%s %.200q is not a time such as 2026-12-01T14:03:00Z or 2026-12-01T14:03:00-07:00", key, text)
	}
	return at
}

// kindName names the kind of a JSON value in plain words.
func kindName(value jsontext.Value) string {
	switch value.Kind() {
	case jsontext.KindNull:
		return "null"
	case jsontext.KindFalse, jsontext.KindTrue:
		return "true or false"
	case jsontext.KindString:
		return "text"
	case jsontext.KindNumber:
		return "a number"
	case jsontext.KindBeginArray:
		return "a list"
	case jsontext.KindBeginObject:
		return "an object"
	}
	return "not valid JSON"
}
