package commerce

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// maxPaidAhead is how far after the clock a payment time can be.
	maxPaidAhead   = 5 * time.Minute
	maxFirstShops  = 20
	maxListedShops = maxFirstShops + 20
	maxReasonRunes = 1000
)

// OrderLoader saves the orders of a file.
type OrderLoader struct {
	Orders  OrderStore
	Now     func() time.Time
	DryRun  bool                          // Checks each order and saves none
	Refused func(line int, reason string) // Receives each refused order
}

// OrderLoad is what a load did. Read is the sum of Saved, AlreadySaved, Refused
// and Unknown.
type OrderLoad struct {
	Read         int
	Saved        int // In a dry run, the orders that passed the check
	AlreadySaved int
	Refused      int
	Unknown      int // Orders whose save failed, so they may be saved or not

	// These cover the orders in Saved and AlreadySaved.
	FirstPaid, LastPaid time.Time
	Shops               []ShopOrders // The first shops, then only new ones, in the order of the file
	OtherShops          int          // Orders of the shops not listed
	OtherNew            bool         // A shop in OtherShops had no order saved when the load asked
}

// ShopOrders counts one shop's orders in a load.
type ShopOrders struct {
	ShopID string
	Orders int
	New    bool // No order was saved for the shop when the load asked
}

// Load saves each order of a file and says what it did, also when it returns an
// error. It goes on after a refused order. It stops at any other failure, and
// before the next order when ctx ends.
func (l *OrderLoader) Load(ctx context.Context, file *OrderFile) (OrderLoad, error) {
	var load OrderLoad
	for {
		next, err := file.Next()
		if err == io.EOF {
			return load, nil
		}
		if err != nil {
			return load, err
		}
		if err := ctx.Err(); err != nil {
			return load, fmt.Errorf("stopped before line %d: %w", next.Line, err)
		}
		reason := next.Problem
		if reason == "" {
			// The end of ctx must not interrupt a save.
			reason, err = l.loadOrder(context.WithoutCancel(ctx), next.Order, &load)
		}
		if err != nil {
			return load, fmt.Errorf("line %d: %w", next.Line, err)
		}
		if reason != "" {
			load.Read++
			load.Refused++
			l.Refused(next.Line, oneLine(reason))
		}
	}
}

// loadOrder saves one order and counts it. For a refused order it returns the
// reason and counts nothing.
func (l *OrderLoader) loadOrder(ctx context.Context, order OrderCompleted, load *OrderLoad) (refused string, err error) {
	name := fmt.Sprintf("order %.200q from shop %.200q: ", order.OrderID, order.ShopID)
	if now := l.Now(); order.CompletedAt.After(now.Add(maxPaidAhead)) {
		return name + fmt.Sprintf("%s %s is more than %.0f minutes after this computer's clock, which says %s", fileKey("CompletedAt"),
			order.CompletedAt.UTC().Format(time.RFC3339Nano), maxPaidAhead.Minutes(), now.UTC().Format(time.RFC3339)), nil
	}
	newShop := false
	// Asked before the save, because the save would change the answer.
	if load.shop(order.ShopID) == nil && !load.OtherNew {
		has, err := l.Orders.HasOrders(ctx, order.ShopID)
		if reason := refusal(err); reason != "" {
			return name + reason, nil
		}
		if err != nil {
			return "", err
		}
		newShop = !has
	}
	already, err := l.save(ctx, order)
	if reason := refusal(err); reason != "" {
		return name + reason, nil
	}
	if err != nil && !l.DryRun {
		load.Read++
		load.Unknown++
		if newShop {
			return "", fmt.Errorf("the order may or may not be saved, and shop %.200q had no order saved before this load: %w", order.ShopID, err)
		}
		return "", fmt.Errorf("the order may or may not be saved: %w", err)
	}
	if err != nil {
		return "", err
	}
	load.count(order, already, newShop)
	return "", nil
}

// save saves an order, or only checks it in a dry run.
func (l *OrderLoader) save(ctx context.Context, order OrderCompleted) (alreadySaved bool, err error) {
	if l.DryRun {
		return l.Orders.Check(ctx, order)
	}
	result, err := l.Orders.Save(ctx, order)
	return result.AlreadySaved, err
}

// count adds an order that was not refused.
func (l *OrderLoad) count(order OrderCompleted, already, newShop bool) {
	l.Read++
	if already {
		l.AlreadySaved++
	} else {
		l.Saved++
	}
	paid := order.CompletedAt.Truncate(time.Microsecond).UTC()
	if l.FirstPaid.IsZero() || paid.Before(l.FirstPaid) {
		l.FirstPaid = paid
	}
	if paid.After(l.LastPaid) {
		l.LastPaid = paid
	}
	switch shop := l.shop(order.ShopID); {
	case shop != nil:
		shop.Orders++
	case len(l.Shops) < maxFirstShops || newShop && len(l.Shops) < maxListedShops:
		l.Shops = append(l.Shops, ShopOrders{ShopID: order.ShopID, Orders: 1, New: newShop})
	default:
		l.OtherShops++
		l.OtherNew = l.OtherNew || newShop
	}
}

// shop returns the entry of a listed shop, or nil.
func (l *OrderLoad) shop(id string) *ShopOrders {
	i := slices.IndexFunc(l.Shops, func(s ShopOrders) bool { return s.ShopID == id })
	if i < 0 {
		return nil
	}
	return &l.Shops[i]
}

// refusal says why an order was refused, with the file's keys. It returns "" for
// any other error.
func refusal(err error) string {
	if refused, ok := errors.AsType[*OrderRefusedError](err); ok {
		if refused.Field == "" {
			return refused.Problem
		}
		return fileKey(refused.Field) + " " + refused.Problem
	}
	if conflict, ok := errors.AsType[*OrderConflictError](err); ok {
		keys := make([]string, len(conflict.Fields))
		for i, field := range conflict.Fields {
			keys[i] = fileKey(field)
		}
		return "already saved with other content in: " + nameFields(keys)
	}
	return ""
}

// fileKeys maps each field of an order to its key in an order file.
var fileKeys = map[string]string{
	"ShopID": "shop_id", "OrderID": "order_id", "UserID": "distributor_id", "CustomerID": "customer_id", "MarketID": "market_id",
	"OrderType": "order_type", "Currency": "currency", "Total": "total", "CompletedAt": "paid_at", "Items": "items",
	"ProductID": "product_id", "Quantity": "quantity", "Price": "unit_price", "CVPoints": "unit_cv",
}

// fileKey returns the file's name for a field.
func fileKey(field string) string {
	// A line of an order is called an item, because "line" means a line of the file.
	if line, ok := strings.CutPrefix(field, "line "); ok {
		number, name, _ := strings.Cut(line, " ")
		return "item " + number + " " + fileKey(name)
	}
	if key, ok := fileKeys[field]; ok {
		return key
	}
	return field
}

// oneLine escapes what does not print, and cuts a long text.
func oneLine(text string) string {
	var b strings.Builder
	n := 0
	for _, r := range text {
		shown := string(r)
		if !strconv.IsPrint(r) {
			shown = strings.Trim(strconv.QuoteRune(r), "'")
		}
		if n += utf8.RuneCountInString(shown); n > maxReasonRunes {
			return b.String() + "..."
		}
		b.WriteString(shown)
	}
	return b.String()
}
