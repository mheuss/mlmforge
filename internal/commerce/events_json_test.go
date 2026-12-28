package commerce

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mlmforge/mlmforge/internal/dec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// orderFields returns the JSON fields of a valid order with one line.
func orderFields() (order, line map[string]any) {
	line = map[string]any{"ProductID": "p1", "Quantity": 2, "Price": 19.99, "Currency": "USD", "CVPoints": 10.1}
	return map[string]any{"OrderID": "A-1", "ShopID": "web", "UserID": "u1", "CustomerID": "c1", "MarketID": "us", "OrderType": "store",
		"Items": []any{line}, "Total": 39.98, "Currency": "USD", "CompletedAt": "2026-12-01T10:00:00Z"}, line
}

func decodeOrder(t *testing.T, fields map[string]any) (OrderCompleted, error) {
	t.Helper()
	data, err := json.Marshal(fields)
	require.NoError(t, err)
	var order OrderCompleted
	err = json.Unmarshal(data, &order)
	return order, err
}

func TestOrderCompletedDecodesEveryField(t *testing.T) {
	fields, _ := orderFields()

	order, err := decodeOrder(t, fields)

	require.NoError(t, err)
	assert.Equal(t, OrderCompleted{
		OrderID: "A-1", ShopID: "web", UserID: "u1", CustomerID: "c1", MarketID: "us", OrderType: OrderTypeStore,
		Items: []OrderItem{{ProductID: "p1", Quantity: 2, Price: dec.MustParse("19.99"), Currency: "USD", CVPoints: dec.MustParse("10.1")}},
		Total: dec.MustParse("39.98"), Currency: "USD", CompletedAt: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
	}, order)
}

func TestOrderCompletedReadsBackItsOwnJSON(t *testing.T) {
	fields, _ := orderFields()
	want, err := decodeOrder(t, fields)
	require.NoError(t, err)

	data, err := json.Marshal(want)
	require.NoError(t, err)
	var got OrderCompleted
	require.NoError(t, json.Unmarshal(data, &got))

	assert.Equal(t, want, got)
}

func TestOrderCompletedRefusesAMissingOrNullAmount(t *testing.T) {
	for _, key := range []string{"Total", "Quantity", "Price", "CVPoints"} {
		change := func(apply func(fields map[string]any)) error {
			order, line := orderFields()
			target := line
			if key == "Total" {
				target = order
			}
			require.Contains(t, target, key)
			apply(target)
			_, err := decodeOrder(t, order)
			return err
		}
		t.Run(key, func(t *testing.T) {
			assert.ErrorContains(t, change(func(f map[string]any) { delete(f, key) }), key+" is missing")
			assert.ErrorContains(t, change(func(f map[string]any) { f[key] = nil }), key+": got null")
			assert.ErrorContains(t, change(func(f map[string]any) { f[key] = "2" }), key+": ")
		})
	}
}

func TestOrderCompletedRefusesNoShop(t *testing.T) {
	for says, change := range map[string]func(fields map[string]any){
		"ShopID is missing": func(f map[string]any) { delete(f, "ShopID") },
		"ShopID: got null":  func(f map[string]any) { f["ShopID"] = nil },
		"ShopID is empty":   func(f map[string]any) { f["ShopID"] = "" },
	} {
		fields, _ := orderFields()
		change(fields)
		_, err := decodeOrder(t, fields)
		assert.ErrorContains(t, err, says)
	}
}

func TestOrderCompletedAcceptsZeroAmounts(t *testing.T) {
	fields, line := orderFields()
	fields["Total"], line["Price"], line["CVPoints"] = 0, 0, 0

	order, err := decodeOrder(t, fields)

	require.NoError(t, err)
	assert.True(t, order.Total.IsZero() && order.Items[0].Price.IsZero() && order.Items[0].CVPoints.IsZero(), "%+v", order)
}

func TestOrderCompletedErrorsNameTheOrderOrTheProduct(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(order, line map[string]any)
		says   []string
	}{
		"order": {func(order, _ map[string]any) { order["ShopID"], order["Total"] = "", nil },
			[]string{`order "A-1": `, "ShopID is empty", "Total: got null"}},
		"line": {func(_, line map[string]any) { delete(line, "Price") }, []string{`order line with product "p1": Price is missing`}},
		"product that is a number": {func(_, line map[string]any) { line["ProductID"] = 7 },
			[]string{"cannot unmarshal number into Go struct field lineJSON", "ProductID"}},
	} {
		fields, line := orderFields()
		tc.change(fields, line)
		_, err := decodeOrder(t, fields)
		for _, says := range tc.says {
			assert.ErrorContains(t, err, says, name)
		}
	}
}

func TestOrderCompletedRefusesAnUnknownKey(t *testing.T) {
	order, _ := orderFields()
	order["CustomerNo"] = order["CustomerID"]
	delete(order, "CustomerID")
	_, err := decodeOrder(t, order)
	assert.EqualError(t, err, `unknown key "CustomerNo" in an order`)

	order, line := orderFields()
	line["CVPoint"] = line["CVPoints"]
	_, err = decodeOrder(t, order)
	assert.EqualError(t, err, `unknown key "CVPoint" in an order line`)
}

func TestOrderCompletedErrorsShortenLongText(t *testing.T) {
	long, cut := strings.Repeat("x", 1000), `"`+strings.Repeat("x", 200)+`"`
	for says, change := range map[string]func(order, line map[string]any){
		"order " + cut + ": Total is missing": func(order, _ map[string]any) {
			order["OrderID"] = long
			delete(order, "Total")
		},
		"order line with product " + cut + ": Price is missing": func(_, line map[string]any) {
			line["ProductID"] = long
			delete(line, "Price")
		},
		"unknown key " + cut + " in an order":      func(order, _ map[string]any) { order[long] = 1 },
		"unknown key " + cut + " in an order line": func(_, line map[string]any) { line[long] = 1 },
	} {
		fields, line := orderFields()
		change(fields, line)
		_, err := decodeOrder(t, fields)
		assert.EqualError(t, err, says)
	}
}

func TestOrderCompletedTakesNoCustomerAsTheDistributorsOwnOrder(t *testing.T) {
	missing, _ := orderFields()
	delete(missing, "CustomerID")
	null, _ := orderFields()
	null["CustomerID"] = nil
	for name, fields := range map[string]map[string]any{"missing": missing, "null": null} {
		order, err := decodeOrder(t, fields)
		require.NoError(t, err, name)
		assert.Empty(t, order.CustomerID, name)
	}
}
