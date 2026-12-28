package commerce

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mlmforge/mlmforge/internal/dec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOrderLoader_LoadingAFileTwiceCountsNoOrderTwice(t *testing.T) {
	s, pool := newTestOrders(t)
	ctx := t.Context()
	file := strings.Join([]string{fileLine("1", nil), fileLine("2", map[string]string{"customer_id": `"` + carol + `"`}), shopLine("phone", "1")}, "\n")

	first, refused, err := loadFrom(ctx, s, false, strings.NewReader(file))
	require.NoError(t, err)
	require.Empty(t, refused)
	before, err := s.Volume(ctx, december, december.AddDate(0, 1, 0))
	require.NoError(t, err)
	second, refused, err := loadFrom(ctx, s, false, strings.NewReader(file))
	require.NoError(t, err)
	require.Empty(t, refused)
	after, err := s.Volume(ctx, december, december.AddDate(0, 1, 0))
	require.NoError(t, err)

	assert.Equal(t, []int{3, 3, 0}, []int{first.Read, first.Saved, first.AlreadySaved}, "first load: read, saved, already saved")
	assert.Equal(t, []int{3, 0, 3}, []int{second.Read, second.Saved, second.AlreadySaved}, "second load: read, saved, already saved")
	require.Len(t, before, 1)
	assert.Equal(t, int64(2), before[0].Own.Store.Orders)
	assert.Equal(t, before, after)
	orders, _ := countRows(t, pool)
	assert.Equal(t, 3, orders, "rows in orders")
}

func TestOrderLoader_ABadOrderDoesNotStopTheNextOne(t *testing.T) {
	s, _ := newTestOrders(t)

	load, refused, err := loadFrom(t.Context(), s, false, strings.NewReader(strings.Join([]string{
		fileLine("1", nil), fileLine("2", map[string]string{"total": "-1"}), fileLine("3", nil)}, "\n")))

	require.NoError(t, err)
	assert.Equal(t, []int{3, 2, 1}, []int{load.Read, load.Saved, load.Refused}, "read, saved, refused")
	assert.Equal(t, []string{`2: order "2" from shop "web": total -1 is negative`}, refused)
	for _, id := range []string{"1", "3"} {
		got, err := s.Get(t.Context(), "web", id)
		require.NoError(t, err)
		assertSameOrder(t, testOrder(id), got.Order)
	}
}

func TestOrderLoader_RefusesAnOrderThatNamesNoShop(t *testing.T) {
	s, pool := newTestOrders(t)
	noShop := strings.Replace(fileLine("1", nil), `"shop_id":"web",`, "", 1)

	load, refused, err := loadFrom(t.Context(), s, false, strings.NewReader(strings.Join([]string{
		noShop, fileLine("2", map[string]string{"shop_id": "null"}), fileLine("3", map[string]string{"shop_id": `""`})}, "\n")))

	require.NoError(t, err)
	assert.Equal(t, 3, load.Refused)
	assert.Equal(t, []string{"1: shop_id is missing", "2: shop_id is null", `3: order "3" from shop "": shop_id is empty`}, refused)
	orders, _ := countRows(t, pool)
	assert.Equal(t, 0, orders, "rows in orders")
}

func TestOrderLoader_RefusesOtherContentUnderASavedID(t *testing.T) {
	s, _ := newTestOrders(t)
	saved := mustSave(t, s, testOrder("1"))
	changed := jsonObject(orderKeys("1", jsonObject(itemKeys("p1", "3", "19.99", "10.1")), jsonObject(itemKeys("p2", "1", "6", "0"))))
	changed = strings.Replace(changed, `"total":71.42`, `"total":72.42`, 1)

	load, refused, err := loadFrom(t.Context(), s, false, strings.NewReader(changed))

	require.NoError(t, err)
	assert.Equal(t, 1, load.Refused)
	assert.Equal(t, []string{`1: order "1" from shop "web": already saved with other content in: item 2 unit_price, total`}, refused)
	got, err := s.Get(t.Context(), "web", "1")
	require.NoError(t, err)
	assert.Equal(t, saved.SavedOrder, got)
}

func TestOrderLoader_SavesTheFirstOfTwoOrdersWithOneID(t *testing.T) {
	s, _ := newTestOrders(t)

	load, refused, err := loadFrom(t.Context(), s, false, strings.NewReader(fileLine("1", nil)+"\n"+fileLine("1", map[string]string{"market_id": `"ca"`})))

	require.NoError(t, err)
	assert.Equal(t, []int{1, 1}, []int{load.Saved, load.Refused}, "saved, refused")
	assert.Equal(t, []string{`2: order "1" from shop "web": already saved with other content in: market_id`}, refused)
	got, err := s.Get(t.Context(), "web", "1")
	require.NoError(t, err)
	assertSameOrder(t, testOrder("1"), got.Order)
}

func TestOrderLoader_MarksAShopWithNoSavedOrder(t *testing.T) {
	s, _ := newTestOrders(t)
	mustSave(t, s, testOrder("0"))

	load, _, err := loadFrom(t.Context(), s, false, strings.NewReader(strings.Join([]string{shopLine("web", "1"), shopLine("Web", "1"), shopLine("Web", "2")}, "\n")))

	require.NoError(t, err)
	assert.Equal(t, []ShopOrders{{ShopID: "web", Orders: 1}, {ShopID: "Web", Orders: 2, New: true}}, load.Shops)
}

func TestOrderLoader_SavesAnAmountExactly(t *testing.T) {
	s, _ := newTestOrders(t)

	_, refused, err := loadFrom(t.Context(), s, false, strings.NewReader(fileLine("1", map[string]string{"total": "123456789012.0123456789"})))

	require.NoError(t, err)
	require.Empty(t, refused)
	got, err := s.Get(t.Context(), "web", "1")
	require.NoError(t, err)
	assert.Equal(t, dec.MustParse("123456789012.0123456789"), got.Order.Total)
}

func TestOrderLoader_CountsABrokenConstraintAsARefusedOrder(t *testing.T) {
	s, pool := newTestOrders(t)
	_, err := pool.Exec(t.Context(), "ALTER TABLE order_items ADD CONSTRAINT refuse_p9 CHECK (product_id <> 'p9')")
	require.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, err := pool.Exec(ctx, "ALTER TABLE order_items DROP CONSTRAINT refuse_p9")
		assert.NoError(t, err)
	})
	refusedLine := jsonObject(orderKeys("1", jsonObject(itemKeys("p9", "1", "1", "1"))))

	load, refused, err := loadFrom(t.Context(), s, false, strings.NewReader(refusedLine+"\n"+fileLine("2", nil)))

	require.NoError(t, err)
	assert.Equal(t, []int{1, 1, 0}, []int{load.Saved, load.Refused, load.Unknown}, "saved, refused, unknown")
	assert.Equal(t, []string{`1: order "1" from shop "web": the database refused it: new row for relation "order_items" violates check constraint "refuse_p9"` +
		` (constraint "refuse_p9", SQLSTATE 23514)`}, refused)
	_, err = s.Get(t.Context(), "web", "1")
	assert.ErrorIs(t, err, ErrOrderNotFound)
}
