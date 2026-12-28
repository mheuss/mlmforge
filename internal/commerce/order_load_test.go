package commerce

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeOrders keeps orders in memory. A call that fail names returns that error.
// The name of a call is such as "Save 2" for order "2".
type fakeOrders struct {
	OrderStore
	saved map[[2]string]OrderCompleted
	calls []string
	fail  map[string]error
	hook  func(ctx context.Context, call string)
}

func (f *fakeOrders) called(ctx context.Context, call string) error {
	f.calls = append(f.calls, call)
	if f.hook != nil {
		f.hook(ctx, call)
	}
	return f.fail[call]
}

func (f *fakeOrders) Save(ctx context.Context, order OrderCompleted) (SaveResult, error) {
	if err := f.called(ctx, "Save "+order.OrderID); err != nil {
		return SaveResult{}, err
	}
	stored, already, err := f.compare(order)
	if err != nil {
		return SaveResult{}, fmt.Errorf("save: %w", err)
	}
	if f.saved == nil {
		f.saved = map[[2]string]OrderCompleted{}
	}
	f.saved[[2]string{stored.ShopID, stored.OrderID}] = stored
	return SaveResult{SavedOrder: SavedOrder{Order: stored}, AlreadySaved: already}, nil
}

func (f *fakeOrders) Check(ctx context.Context, order OrderCompleted) (bool, error) {
	if err := f.called(ctx, "Check "+order.OrderID); err != nil {
		return false, err
	}
	_, already, err := f.compare(order)
	return already, err
}

func (f *fakeOrders) HasOrders(ctx context.Context, shopID string) (bool, error) {
	if err := f.called(ctx, "HasOrders "+shopID); err != nil {
		return false, err
	}
	if err := checkID("ShopID", shopID); err != nil {
		return false, err
	}
	for id := range f.saved {
		if id[0] == shopID {
			return true, nil
		}
	}
	return false, nil
}

func (f *fakeOrders) compare(order OrderCompleted) (stored OrderCompleted, already bool, err error) {
	stored, err = prepareOrder(order)
	if err != nil {
		return stored, false, err
	}
	saved, already := f.saved[[2]string{stored.ShopID, stored.OrderID}]
	if !already {
		return stored, false, nil
	}
	if fields := differingFields(saved, stored); len(fields) > 0 {
		return stored, false, &OrderConflictError{OrderID: order.OrderID, ShopID: order.ShopID, Fields: fields}
	}
	return stored, true, nil
}

// newYear is the time on the clock of a test load.
var newYear = time.Date(2026, 12, 31, 17, 0, 0, 0, time.FixedZone("", -7*60*60))

// loadFrom loads a file and returns each refusal as its line and its reason.
func loadFrom(ctx context.Context, orders OrderStore, dryRun bool, file io.Reader) (load OrderLoad, refused []string, err error) {
	loader := OrderLoader{Orders: orders, Now: func() time.Time { return newYear }, DryRun: dryRun,
		Refused: func(line int, reason string) { refused = append(refused, strconv.Itoa(line)+": "+reason) }}
	load, err = loader.Load(ctx, NewOrderFile(file))
	return load, refused, err
}

func shopLine(shop, id string) string {
	return fileLine(id, map[string]string{"shop_id": strconv.Quote(shop)})
}

func TestOrderLoader_CountsAndNamesEachOrder(t *testing.T) {
	for name, dryRun := range map[string]bool{"load": false, "dry run": true} {
		t.Run(name, func(t *testing.T) {
			orders := &fakeOrders{}
			_, _, err := loadFrom(t.Context(), orders, false, strings.NewReader(shopLine("web", "1")+"\n"+shopLine("web", "2")))
			require.NoError(t, err)
			orders.calls = nil
			file := strings.Join([]string{
				shopLine("web", "1"),
				"",
				fileLine("3", map[string]string{"distributor_id": `"x"`}),
				fileLine("4", map[string]string{"paid_at": `"2026-12-31T23:00:00.0000019-01:00"`}),
				fileLine("2", map[string]string{"total": "1", "items": `[{"product_id":"p1","quantity":3,"unit_price":19.99,"unit_cv":10.1},{"product_id":"p2","quantity":1,"unit_price":6,"unit_cv":0}]`}),
				"nonsense",
				fileLine("1", map[string]string{"shop_id": `"Web"`, "paid_at": `"2026-12-02T11:00:00Z"`}),
				fileLine("5", map[string]string{"paid_at": `"2025-01-01T00:00:00Z"`, "market_id": `""`}),
				shopLine("web", "1"),
			}, "\n")

			load, refused, err := loadFrom(t.Context(), orders, dryRun, strings.NewReader(file))

			require.NoError(t, err)
			assert.Equal(t, OrderLoad{Read: 8, Saved: 2, AlreadySaved: 2, Refused: 4,
				FirstPaid: time.Date(2026, 12, 2, 11, 0, 0, 0, time.UTC), LastPaid: time.Date(2027, 1, 1, 0, 0, 0, 1000, time.UTC),
				Shops: []ShopOrders{{ShopID: "web", Orders: 3}, {ShopID: "Web", Orders: 1, New: true}}}, load)
			assert.Equal(t, load.Read, load.Saved+load.AlreadySaved+load.Refused+load.Unknown)
			assert.Equal(t, []string{
				`3: order "3" from shop "web": distributor_id "x" is not a UUID`,
				`5: order "2" from shop "web": already saved with other content in: item 2 unit_price, total`,
				"6: the line is not valid JSON at or after byte 2",
				`8: order "5" from shop "web": market_id is empty`,
			}, refused)
			call, other := "Save", "Check"
			if dryRun {
				call, other = other, call
			}
			assert.Contains(t, orders.calls, call+" 4")
			assert.NotContains(t, strings.Join(orders.calls, " "), other)
		})
	}
}

func TestOrderLoader_NamesANewShopWhenItsFirstSaveFails(t *testing.T) {
	for _, before := range []int{0, 41} {
		orders := &fakeOrders{fail: map[string]error{"Save 2": errors.New("connection reset by peer")}}
		file := append(shopLines(before), shopLine("Web", "2"))

		load, _, err := loadFrom(t.Context(), orders, false, strings.NewReader(strings.Join(file, "\n")))

		require.EqualError(t, err, fmt.Sprintf(`line %d: shop "Web" had no order saved before this load. The order may or may not be saved: connection reset by peer`, before+1))
		assert.Equal(t, 1, load.Unknown)
	}
}

func TestOrderLoader_StopsWhenASaveFails(t *testing.T) {
	lost := errors.New("connection reset by peer")
	orders := &fakeOrders{fail: map[string]error{"Save 2": lost}}

	load, refused, err := loadFrom(t.Context(), orders, false, strings.NewReader(strings.Join([]string{fileLine("1", nil), "", fileLine("2", nil), fileLine("3", nil)}, "\n")))

	require.ErrorIs(t, err, lost)
	assert.EqualError(t, err, "line 3: the order may or may not be saved: connection reset by peer")
	assert.Equal(t, []int{2, 1, 0, 0, 1}, []int{load.Read, load.Saved, load.AlreadySaved, load.Refused, load.Unknown}, "read, saved, already saved, refused, unknown")
	assert.Empty(t, refused)
	assert.Equal(t, []string{"HasOrders web", "Save 1", "Save 2"}, orders.calls)
}

func TestOrderLoader_CountsNoOrderWhoseQuestionFailed(t *testing.T) {
	lost := errors.New("connection reset by peer")
	for call, dryRun := range map[string]bool{"HasOrders phone": false, "Check 2": true} {
		orders := &fakeOrders{fail: map[string]error{call: lost}}

		load, refused, err := loadFrom(t.Context(), orders, dryRun, strings.NewReader(shopLine("web", "1")+"\n"+shopLine("phone", "2")))

		require.EqualError(t, err, "line 2: connection reset by peer", call)
		assert.Equal(t, []int{1, 1, 0, 0}, []int{load.Read, load.Saved, load.Refused, load.Unknown}, "%s: read, saved, refused, unknown", call)
		assert.Empty(t, refused, call)
	}
}

func TestOrderLoader_RefusesAPaymentTimeAfterTheClock(t *testing.T) {
	at := func(d time.Duration) string {
		return fileLine("1", map[string]string{"paid_at": strconv.Quote(newYear.Add(d).Format(time.RFC3339Nano))})
	}

	load, refused, err := loadFrom(t.Context(), &fakeOrders{}, false, strings.NewReader(at(5*time.Minute)))
	require.NoError(t, err)
	assert.Equal(t, 1, load.Saved)
	assert.Empty(t, refused)

	load, refused, err = loadFrom(t.Context(), &fakeOrders{}, false, strings.NewReader(at(5*time.Minute+time.Microsecond)))
	require.NoError(t, err)
	assert.Equal(t, 0, load.Saved)
	assert.Equal(t, []string{`1: order "1" from shop "web": paid_at 2027-01-01T00:05:00.000001Z is more than 5 minutes after this computer's clock, which says 2027-01-01T00:00:00Z`}, refused)
}

func TestOrderLoader_ARefusedOrdersShopTakesNoPlaceInTheList(t *testing.T) {
	var lines []string
	for i := range 25 {
		lines = append(lines, fileLine("1", map[string]string{"shop_id": `"bad ` + strconv.Itoa(i) + `"`, "total": "-1"}))
	}
	lines = append(lines, shopLine("web", "1"), shopLine("web", "2"))

	load, refused, err := loadFrom(t.Context(), &fakeOrders{}, false, strings.NewReader(strings.Join(lines, "\n")))

	require.NoError(t, err)
	assert.Len(t, refused, 25)
	assert.Equal(t, []ShopOrders{{ShopID: "web", Orders: 2, New: true}}, load.Shops)
	assert.Equal(t, 0, load.OtherShops)
}

// shopLines returns one line for each of n shops, "shop 0" and up.
func shopLines(n int) []string {
	lines := make([]string, n)
	for i := range lines {
		lines[i] = shopLine("shop "+strconv.Itoa(i), "1")
	}
	return lines
}

func TestOrderLoader_MarksANewShopAfterTheListIsFull(t *testing.T) {
	for name, dryRun := range map[string]bool{"load": false, "dry run": true} {
		t.Run(name, func(t *testing.T) {
			orders := &fakeOrders{}
			_, _, err := loadFrom(t.Context(), orders, false, strings.NewReader(strings.Join(shopLines(21), "\n")))
			require.NoError(t, err)
			file := append(shopLines(21), shopLine("Shop 3", "2"), shopLine("Shop 3", "3"))

			load, _, err := loadFrom(t.Context(), orders, dryRun, strings.NewReader(strings.Join(file, "\n")))

			require.NoError(t, err)
			require.Len(t, load.Shops, 21)
			assert.Equal(t, ShopOrders{ShopID: "shop 19", Orders: 1}, load.Shops[19])
			assert.Equal(t, ShopOrders{ShopID: "Shop 3", Orders: 2, New: true}, load.Shops[20])
			assert.Equal(t, 1, load.OtherShops)
			assert.False(t, load.OtherNew)
		})
	}
}

func TestOrderLoader_SaysWhenAShopItDoesNotListIsNew(t *testing.T) {
	known := shopLines(21)
	full := slices.Clone(known)
	for i := range 20 {
		full = append(full, shopLine("new "+strconv.Itoa(i), "1"))
	}
	full = append(full, shopLine("shop 20", "2"))
	for name, dryRun := range map[string]bool{"load": false, "dry run": true} {
		t.Run(name, func(t *testing.T) {
			for _, tc := range []struct {
				more             []string
				other, questions int
				otherNew         bool
			}{
				{nil, 2, 42, false},
				{[]string{shopLine("new 20", "1"), shopLine("new 21", "1"), shopLine("new 20", "2")}, 5, 45, true},
			} {
				orders := &fakeOrders{}
				_, _, err := loadFrom(t.Context(), orders, false, strings.NewReader(strings.Join(known, "\n")))
				require.NoError(t, err)
				orders.calls = nil

				load, _, err := loadFrom(t.Context(), orders, dryRun, strings.NewReader(strings.Join(slices.Concat(full, tc.more), "\n")))

				require.NoError(t, err)
				require.Len(t, load.Shops, 40)
				assert.Equal(t, ShopOrders{ShopID: "new 19", Orders: 1, New: true}, load.Shops[39])
				assert.Equal(t, tc.other, load.OtherShops)
				assert.Equal(t, tc.otherNew, load.OtherNew)
				assert.Equal(t, tc.questions, strings.Count(strings.Join(orders.calls, ","), "HasOrders"), "questions about a shop")
			}
		})
	}
}

func TestOrderLoader_MarksNoShopWhenAllHaveSavedOrders(t *testing.T) {
	orders := &fakeOrders{}
	file := strings.Join(shopLines(45), "\n")
	_, _, err := loadFrom(t.Context(), orders, false, strings.NewReader(file))
	require.NoError(t, err)

	load, _, err := loadFrom(t.Context(), orders, false, strings.NewReader(file))

	require.NoError(t, err)
	require.Len(t, load.Shops, 20)
	for _, shop := range load.Shops {
		assert.False(t, shop.New, shop.ShopID)
	}
	assert.Equal(t, 25, load.OtherShops)
	assert.False(t, load.OtherNew)
}

func TestOrderLoader_FinishesTheOrderInHandWhenItsContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	orders := &fakeOrders{hook: func(saveCtx context.Context, call string) {
		if call == "Save 2" {
			cancel()
			assert.NoError(t, saveCtx.Err(), "the context of the save")
		}
	}}

	load, _, err := loadFrom(ctx, orders, false, strings.NewReader(strings.Join([]string{fileLine("1", nil), fileLine("2", nil), fileLine("3", nil)}, "\n")))

	require.EqualError(t, err, "stopped before line 3: context canceled")
	assert.Equal(t, []int{2, 2, 0}, []int{load.Read, load.Saved, load.Unknown}, "read, saved, unknown")
	assert.NotContains(t, orders.calls, "Save 3")
}

func TestOrderLoader_KeepsItsCountsWhenTheFileCannotBeRead(t *testing.T) {
	file := io.MultiReader(strings.NewReader(fileLine("1", nil)+"\n"+fileLine("2", nil)+"\n"+fileLine("3", nil)), iotest.ErrReader(errors.New("input/output error")))
	orders := &fakeOrders{}

	load, _, err := loadFrom(t.Context(), orders, false, file)

	require.EqualError(t, err, "read the file after line 2: input/output error")
	assert.Equal(t, []int{2, 2}, []int{load.Read, load.Saved}, "read, saved")
	assert.NotContains(t, orders.calls, "Save 3")
}

func TestOrderLoader_AReadErrorThatWrapsEOFIsNotTheEndOfTheFile(t *testing.T) {
	file := io.MultiReader(strings.NewReader(fileLine("1", nil)+"\n"), iotest.ErrReader(fmt.Errorf("connection lost: %w", io.EOF)))

	load, _, err := loadFrom(t.Context(), &fakeOrders{}, false, file)

	require.EqualError(t, err, "read the file after line 1: connection lost: EOF")
	assert.Equal(t, 1, load.Saved)
}

func TestOrderLoader_AnEmptyFileHasNoOrders(t *testing.T) {
	load, refused, err := loadFrom(t.Context(), &fakeOrders{}, false, strings.NewReader("\n\n"))

	require.NoError(t, err)
	assert.Equal(t, OrderLoad{}, load)
	assert.Empty(t, refused)
}

func TestOrderLoader_AReasonStaysShortAndOnOneLine(t *testing.T) {
	long := strings.Repeat("é", 5000)
	refuse := &OrderRefusedError{Problem: "the database refused it:\nline\x1b[2J " + long}

	_, refused, err := loadFrom(t.Context(), &fakeOrders{fail: map[string]error{"Save 1": refuse}}, false, strings.NewReader(fileLine("1", nil)))
	require.NoError(t, err)
	require.Len(t, refused, 1)
	assert.True(t, strings.HasPrefix(refused[0], `1: order "1" from shop "web": the database refused it:\nline\x1b[2J éé`), refused[0])
	assert.Len(t, []rune(strings.TrimPrefix(refused[0], "1: ")), maxReasonRunes+3)

	_, refused, err = loadFrom(t.Context(), &fakeOrders{}, false, strings.NewReader(fileLine("1", map[string]string{"distributor_id": strconv.Quote(long)})))
	require.NoError(t, err)
	assert.Equal(t, []string{`1: order "1" from shop "web": distributor_id "` + strings.Repeat("é", 200) + `" is not a UUID`}, refused)

	_, refused, err = loadFrom(t.Context(), &fakeOrders{}, false, strings.NewReader(fileLine(long, nil)))
	require.NoError(t, err)
	assert.Equal(t, []string{`1: order "` + strings.Repeat("é", 200) + `" from shop "web": order_id "` + strings.Repeat("é", 20) + `"... is 10000 bytes long; the limit is 200`}, refused)

	_, refused, err = loadFrom(t.Context(), &fakeOrders{}, false, strings.NewReader(shopLine(long, "1")))
	require.NoError(t, err)
	assert.Equal(t, []string{`1: order "1" from shop "` + strings.Repeat("é", 200) + `": shop_id "` + strings.Repeat("é", 20) + `"... is 10000 bytes long; the limit is 200`}, refused)

	conflict := &OrderConflictError{Fields: slices.Repeat([]string{"Total"}, 12)}
	_, refused, err = loadFrom(t.Context(), &fakeOrders{fail: map[string]error{"Save 1": conflict}}, false, strings.NewReader(fileLine("1", nil)))
	require.NoError(t, err)
	assert.Equal(t, []string{`1: order "1" from shop "web": already saved with other content in: ` + strings.Repeat("total, ", 9) + "total and 2 more"}, refused)
}

func TestFileKey_KnowsEveryFieldTheStoreCanName(t *testing.T) {
	keys := map[string]bool{}
	for _, k := range append(orderKeys("1"), itemKeys("p", "1", "1", "1")...) {
		keys[k.key] = true
	}
	fields := []string{"OrderID", "ShopID"}
	for _, tc := range brokenOrders() {
		o := testOrder("A-1")
		tc.change(&o)
		_, err := prepareOrder(o)
		var refused *OrderRefusedError
		require.ErrorAs(t, err, &refused, tc.name)
		fields = append(fields, refused.Field)
		assert.NotRegexp(t, `OrderID|ShopID|UserID|CustomerID|MarketID|OrderType|CompletedAt|ProductID|CVPoints`, refused.Problem, tc.name)
	}
	for _, tc := range changedOrders() {
		fields = append(fields, tc.fields...)
	}
	for _, field := range fields {
		key := fileKey(field)
		if number, ok := strings.CutPrefix(field, "line "); ok {
			item := "item " + number[:1] + " "
			require.True(t, strings.HasPrefix(key, item), "%s became %s", field, key)
			key = strings.TrimPrefix(key, item)
		}
		assert.True(t, keys[key], "the field %q became %q, which is no key of the file", field, key)
	}
	assert.Equal(t, "item 2 unit_price", fileKey("line 2 Price"))
}
