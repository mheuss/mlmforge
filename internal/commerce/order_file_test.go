package commerce

import (
	"errors"
	"fmt"
	"io"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/mlmforge/mlmforge/internal/dec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// readLines reads every line of in and returns each with its number.
func readLines(in io.Reader) ([]string, error) {
	file := NewOrderFile(in)
	var lines []string
	for {
		tooLong, err := file.readLine()
		if err != nil {
			return lines, err
		}
		text := string(file.buf)
		if tooLong {
			text = "too long" + text
		}
		lines = append(lines, strconv.Itoa(file.line)+":"+text)
	}
}

func TestOrderFile_ReadsLines(t *testing.T) {
	for name, tc := range map[string]struct {
		file string
		want []string
	}{
		"empty":                       {"", nil},
		"last line with no newline":   {"a\nb", []string{"1:a", "2:b"}},
		"last line with a newline":    {"a\nb\n", []string{"1:a", "2:b"}},
		"blank lines":                 {"\na\n\n \nb\n", []string{"1:", "2:a", "3:", "4: ", "5:b"}},
		"Windows line endings":        {"a\r\nb\r\n", []string{"1:a\r", "2:b\r"}},
		"byte order mark":             {"\ufeffa\n\ufeffb\n", []string{"1:a", "2:\ufeffb"}},
		"only a byte order mark":      {"\ufeff", []string{"1:"}},
		"a line longer than a buffer": {strings.Repeat("x", 200_000) + "\nb", []string{"1:" + strings.Repeat("x", 200_000), "2:b"}},
	} {
		t.Run(name, func(t *testing.T) {
			lines, err := readLines(strings.NewReader(tc.file))

			require.ErrorIs(t, err, io.EOF)
			assert.Equal(t, tc.want, lines)
		})
	}
}

func TestOrderFile_KeepsNoPartOfALineOverTheLimit(t *testing.T) {
	limit := strings.Repeat("x", maxOrderLineBytes)
	for name, tc := range map[string]struct{ line, want string }{
		"at the limit":                         {limit, "1:" + limit},
		"at the limit with a carriage return":  {limit[1:] + "\r", "1:" + limit[1:] + "\r"},
		"at the limit after a byte order mark": {"\ufeff" + limit, "1:" + limit},
		"a byte over":                          {limit + "x", "1:too long"},
		"over by a carriage return":            {limit + "\r", "1:too long"},
		"many times the limit":                 {strings.Repeat(limit, 20), "1:too long"},
	} {
		t.Run(name, func(t *testing.T) {
			lines, err := readLines(strings.NewReader(tc.line + "\nb"))

			require.ErrorIs(t, err, io.EOF)
			require.Len(t, lines, 2)
			assert.True(t, tc.want == lines[0], "line 1 has %d bytes; expected %d", len(lines[0]), len(tc.want))
			assert.Equal(t, "2:b", lines[1])
		})
	}
}

func TestOrderFile_MemoryDoesNotGrowWithALongLine(t *testing.T) {
	in := strings.NewReader(strings.Repeat("x", 20*maxOrderLineBytes) + "\nb")
	file := NewOrderFile(in)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)

	tooLong, err := file.readLine()

	runtime.ReadMemStats(&after)
	require.NoError(t, err)
	assert.True(t, tooLong)
	assert.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(8*maxOrderLineBytes), "bytes allocated for a line of %d", 20*maxOrderLineBytes)
}

func TestOrderFile_AReadErrorThatWrapsEOFIsNotTheEndOfTheFile(t *testing.T) {
	cut := fmt.Errorf("connection lost: %w", io.EOF)
	file := NewOrderFile(io.MultiReader(strings.NewReader("a\n"+strings.Repeat("x", 100_000)), iotest.ErrReader(cut)))

	_, err := file.readLine()
	require.NoError(t, err)
	_, err = file.readLine()

	assert.EqualError(t, err, "read the file after line 1: connection lost: EOF")
	assert.Empty(t, file.buf, "bytes kept of the line that was cut")
}

func TestOrderFile_AReadErrorNamesTheLastLineRead(t *testing.T) {
	broken := errors.New("input/output error")

	lines, err := readLines(io.MultiReader(strings.NewReader("a\nb\nhalf"), iotest.ErrReader(broken)))

	require.ErrorIs(t, err, broken)
	assert.EqualError(t, err, "read the file after line 2: input/output error")
	assert.Equal(t, []string{"1:a", "2:b"}, lines)
}

// jsonKey is one key of a JSON object, and its value as JSON text.
type jsonKey struct{ key, value string }

// orderKeys returns the keys of a valid order.
func orderKeys(id string, items ...string) []jsonKey {
	if items == nil {
		items = []string{jsonObject(itemKeys("p1", "3", "19.99", "10.1")), jsonObject(itemKeys("p2", "1", "5", "0"))}
	}
	return []jsonKey{
		{"shop_id", `"web"`}, {"order_id", strconv.Quote(id)}, {"distributor_id", `"` + alice + `"`}, {"customer_id", "null"},
		{"market_id", `"us"`}, {"order_type", `"store"`}, {"currency", `"USD"`}, {"total", "71.42"},
		{"paid_at", `"2026-12-02T12:00:00.123456Z"`}, {"items", "[" + strings.Join(items, ",") + "]"},
	}
}

func itemKeys(product, quantity, price, cv string) []jsonKey {
	return []jsonKey{{"product_id", strconv.Quote(product)}, {"quantity", quantity}, {"unit_price", price}, {"unit_cv", cv}}
}

func jsonObject(keys []jsonKey) string {
	pairs := make([]string, len(keys))
	for i, k := range keys {
		pairs[i] = strconv.Quote(k.key) + ":" + k.value
	}
	return "{" + strings.Join(pairs, ",") + "}"
}

// fileLine returns a line for an order, with other values for some keys.
func fileLine(id string, change map[string]string) string {
	keys := orderKeys(id)
	for i := range keys {
		if value, ok := change[keys[i].key]; ok {
			keys[i].value = value
		}
	}
	return jsonObject(keys)
}

// problemOf returns why the one line of a file holds no order.
func problemOf(t *testing.T, line string) string {
	t.Helper()
	next, err := NewOrderFile(strings.NewReader(line)).Next()
	require.NoError(t, err)
	return next.Problem
}

func TestOrderFile_ReadsEveryField(t *testing.T) {
	file := NewOrderFile(strings.NewReader(
		`{"shop_id":"web","order_id":"1001","distributor_id":"` + alice + `","customer_id":null,"market_id":"US","order_type":"store","currency":"USD",` +
			`"total":71.42,"paid_at":"2026-12-01T14:03:00-07:00","items":[{"product_id":"P1","quantity":3,"unit_price":20.00,"unit_cv":10.10}]}` + "\n\n \t\r\n" +
			fileLine("A-2", map[string]string{"customer_id": `"` + carol + `"`, "order_type": `"signup"`, "total": "123456789012.0123456789"})))

	first, err := file.Next()
	require.NoError(t, err)
	second, err := file.Next()
	require.NoError(t, err)
	_, end := file.Next()

	assert.Equal(t, 1, first.Line)
	assert.Empty(t, first.Problem)
	assertSameOrder(t, OrderCompleted{OrderID: "1001", ShopID: "web", UserID: alice, MarketID: "US", OrderType: OrderTypeStore,
		Items: []OrderItem{{ProductID: "P1", Quantity: 3, Price: dec.MustParse("20"), Currency: "USD", CVPoints: dec.MustParse("10.1")}},
		Total: dec.MustParse("71.42"), Currency: "USD", CompletedAt: time.Date(2026, 12, 1, 21, 3, 0, 0, time.UTC)}, first.Order)
	want := testOrder("A-2")
	want.CustomerID, want.OrderType, want.Total = carol, OrderTypeSignup, dec.MustParse("123456789012.0123456789")
	assert.Equal(t, 4, second.Line)
	assert.Empty(t, second.Problem)
	assertSameOrder(t, want, second.Order)
	assert.ErrorIs(t, end, io.EOF)
}

func TestOrderFile_RefusesAKeyThatIsMissingNullRepeatedOrUnknown(t *testing.T) {
	check := func(prefix, object string, keys []jsonKey, line func(keys []jsonKey) string) {
		for i, k := range keys {
			with := func(changed ...jsonKey) string { return line(slices.Concat(keys[:i], changed, keys[i+1:])) }
			capital := strings.ToUpper(k.key[:1]) + k.key[1:]
			assert.Equal(t, prefix+k.key+" is missing", problemOf(t, with()))
			assert.Equal(t, object+` has the key "`+k.key+`" more than once`, problemOf(t, with(k, k)))
			assert.Equal(t, object+` has the unknown key "`+capital+`"`, problemOf(t, with(jsonKey{capital, k.value})))
			assert.Equal(t, object+` has the unknown key "extra"`, problemOf(t, with(k, jsonKey{"extra", "1"})))
			if k.key != "customer_id" {
				assert.Equal(t, prefix+k.key+" is null", problemOf(t, with(jsonKey{k.key, "null"})))
			}
		}
	}
	check("", "the line", orderKeys("A-1"), jsonObject)
	check("item 2 ", "item 2", itemKeys("p2", "1", "5", "0"), func(keys []jsonKey) string {
		return jsonObject(orderKeys("A-1", jsonObject(itemKeys("p1", "3", "19.99", "10.1")), jsonObject(keys)))
	})
}

func TestOrderFile_NamesEveryAbsentKeyAtOnce(t *testing.T) {
	assert.Equal(t, "shop_id is missing, order_id is missing, distributor_id is missing, customer_id is missing, market_id is missing, "+
		"order_type is missing, currency is missing, total is missing, paid_at is missing, items is missing", problemOf(t, "{}"))
	assert.Equal(t, "total is null, item 1 product_id is missing, item 1 quantity is missing, item 1 unit_price is missing, item 1 unit_cv is missing",
		problemOf(t, fileLine("A-1", map[string]string{"total": "null", "items": "[{}]"})))
}

func TestOrderFile_RefusesAValueOfTheWrongKind(t *testing.T) {
	item := func(product, quantity, price, cv string) map[string]string {
		return map[string]string{"items": `[{"product_id":` + product + `,"quantity":` + quantity + `,"unit_price":` + price + `,"unit_cv":` + cv + `}]`}
	}
	for says, change := range map[string]map[string]string{
		"shop_id is a number, not text":                                                 {"shop_id": "7"},
		"order_id is a number, not text":                                                {"order_id": "1001"},
		"distributor_id is true or false, not text":                                     {"distributor_id": "true"},
		"customer_id is a number, not text":                                             {"customer_id": "5"},
		"market_id is a list, not text":                                                 {"market_id": "[]"},
		"order_type is an object, not text":                                             {"order_type": "{}"},
		"currency is a number, not text":                                                {"currency": "840"},
		"total is text, not a number":                                                   {"total": `"71.42"`},
		"paid_at is a number, not text":                                                 {"paid_at": "1764597780"},
		"items is an object, not a list":                                                {"items": "{}"},
		"item 1 is a number, not a JSON object":                                         {"items": "[5]"},
		"item 1 is null, not a JSON object":                                             {"items": "[null]"},
		"item 1 product_id is a number, not text":                                       item("5", "1", "1", "1"),
		"item 1 quantity is text, not a number":                                         item(`"p"`, `"1"`, "1", "1"),
		"item 1 quantity 1.0 is not a whole number":                                     item(`"p"`, "1.0", "1", "1"),
		"item 1 quantity 1e2 is not a whole number":                                     item(`"p"`, "1e2", "1", "1"),
		"item 1 quantity 99999999999999999999 is out of range":                          item(`"p"`, "99999999999999999999", "1", "1"),
		"item 1 quantity -99999999999999999999 is out of range":                         item(`"p"`, "-99999999999999999999", "1", "1"),
		"item 1 unit_price is text, not a number":                                       item(`"p"`, "1", `"1"`, "1"),
		"item 1 unit_cv is true or false, not a number":                                 item(`"p"`, "1", "1", "false"),
		"customer_id is empty; it has to be null when the distributor bought the order": {"customer_id": `""`},
		`total: decimal "1e70": the exponent is outside ±60`:                            {"total": "1e70"},
	} {
		assert.Equal(t, says, problemOf(t, fileLine("A-1", change)))
	}
}

func TestOrderFile_RefusesAPaymentTimeThatIsNotRFC3339(t *testing.T) {
	for text, want := range map[string]time.Time{
		"2026-12-01T14:03:00Z":        time.Date(2026, 12, 1, 14, 3, 0, 0, time.UTC),
		"2026-12-01T14:03:00-06:00":   time.Date(2026, 12, 1, 20, 3, 0, 0, time.UTC),
		"2026-12-01T14:03:00.5+05:30": time.Date(2026, 12, 1, 8, 33, 0, 500_000_000, time.UTC),
	} {
		next, err := NewOrderFile(strings.NewReader(fileLine("A-1", map[string]string{"paid_at": strconv.Quote(text)}))).Next()
		require.NoError(t, err)
		assert.Empty(t, next.Problem)
		assert.True(t, want.Equal(next.Order.CompletedAt), "%s was read as %s", text, next.Order.CompletedAt)
	}
	for _, text := range []string{
		"2026-12-01T14:03:00", "2026-12-01 14:03:00Z", "2026-12-01", "", "2026-13-01T00:00:00Z", "12/01/2026",
		"2026-12-01T14:03:00+24:00", "2026-12-01T14:03:00+05:60", "2026-12-01T4:03:00Z", "2026-12-01T14:03:00,5Z",
	} {
		assert.Equal(t, `paid_at "`+text+`" is not a time such as 2026-12-01T14:03:00Z or 2026-12-01T14:03:00-07:00`,
			problemOf(t, fileLine("A-1", map[string]string{"paid_at": strconv.Quote(text)})))
	}
}

func TestOrderFile_CutsALongValueInAReason(t *testing.T) {
	long, cut := strings.Repeat("é", 300), strings.Repeat("é", 200)
	quantity := func(value string) string {
		return jsonObject(orderKeys("A-1", jsonObject(itemKeys("p1", value, "1", "1"))))
	}
	for says, line := range map[string]string{
		`the line has the unknown key "` + cut + `"`:                                                    jsonObject(append(orderKeys("A-1"), jsonKey{long, "1"})),
		`the line has the key "` + cut + `" more than once`:                                             fileLine("A-1", map[string]string{"shop_id": `{"` + long + `":1,"` + long + `":1}`}),
		`paid_at "` + cut + `" is not a time such as 2026-12-01T14:03:00Z or 2026-12-01T14:03:00-07:00`: fileLine("A-1", map[string]string{"paid_at": strconv.Quote(long)}),
		"item 1 quantity " + strings.Repeat("9", 200) + " is out of range":                              quantity(strings.Repeat("9", 300)),
		"item 1 quantity 1." + strings.Repeat("0", 198) + " is not a whole number":                      quantity("1." + strings.Repeat("0", 300)),
	} {
		assert.Equal(t, says, problemOf(t, line))
	}
}

func TestOrderFile_ListsAHundredAbsentKeysAtMost(t *testing.T) {
	problem := problemOf(t, fileLine("A-1", map[string]string{"items": "[{}" + strings.Repeat(",{}", 200) + "]"}))

	assert.Equal(t, 100, strings.Count(problem, " is missing"), "keys listed")
	assert.True(t, strings.HasSuffix(problem, ", item 25 unit_cv is missing"), problem)
}

func TestOrderFile_RefusesALineThatIsNotOneObject(t *testing.T) {
	good := fileLine("A-1", nil)
	for line, says := range map[string]string{
		"null":                          "the line is null, not a JSON object",
		"5":                             "the line is a number, not a JSON object",
		"[" + good + "]":                "the line is a list, not a JSON object",
		"order_id,total":                "the line is not valid JSON at or after byte 1",
		good[:len(good)-1]:              "the line is not valid JSON at or after byte " + strconv.Itoa(len(good)),
		good + good:                     "the line is not valid JSON at or after byte " + strconv.Itoa(len(good)+1),
		`{"shop_id":"w` + "\xff" + `"}`: "the line is not valid UTF-8 text",
	} {
		assert.Equal(t, says, problemOf(t, line), line)
	}
}

func TestOrderFile_GoesOnAfterALineOverTheLimit(t *testing.T) {
	good := fileLine("A-1", nil)
	padded := good + strings.Repeat(" ", maxOrderLineBytes-len(good))
	file := NewOrderFile(strings.NewReader(padded + "\n" + padded + " \n" + good + "\n"))

	for line, problem := range []string{"", "the line is longer than 1048576 bytes", ""} {
		next, err := file.Next()
		require.NoError(t, err)
		assert.Equal(t, line+1, next.Line)
		assert.Equal(t, problem, next.Problem)
	}
	_, err := file.Next()
	assert.ErrorIs(t, err, io.EOF)
}
