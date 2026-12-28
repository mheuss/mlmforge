package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/mlmforge/mlmforge/internal/commerce"
	"github.com/mlmforge/mlmforge/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// orderLine returns one line of an order file.
func orderLine(shop, id, distributor, total string) string {
	return fmt.Sprintf(`{"shop_id":%q,"order_id":%q,"distributor_id":%q,"customer_id":null,"market_id":"US","order_type":"store","currency":"USD",`+
		`"total":%s,"paid_at":"2026-12-01T14:03:00-07:00","items":[{"product_id":"P1","quantity":3,"unit_price":20.00,"unit_cv":10.10}]}`+"\n",
		shop, id, distributor, total)
}

// goodOrder returns the line of an order that breaks no rule.
func goodOrder(shop, id string) string { return orderLine(shop, id, testUserID(1), "71.42") }

// orderFile writes lines to a new file and returns its path.
func orderFile(t *testing.T, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "orders.jsonl")
	require.NoError(t, os.WriteFile(path, []byte(strings.Join(lines, "")), 0o600))
	return path
}

// stubOrders saves every order, except that it returns err for the order called failAt.
type stubOrders struct {
	commerce.OrderStore
	failAt   string
	err      error
	newShops bool
}

func (s stubOrders) HasOrders(context.Context, string) (bool, error) { return !s.newShops, nil }

func (s stubOrders) Check(_ context.Context, order commerce.OrderCompleted) (bool, error) {
	return false, s.errFor(order)
}

func (s stubOrders) Save(_ context.Context, order commerce.OrderCompleted) (commerce.SaveResult, error) {
	return commerce.SaveResult{}, s.errFor(order)
}

func (s stubOrders) errFor(order commerce.OrderCompleted) error {
	if order.OrderID == s.failAt {
		return s.err
	}
	return nil
}

func TestLoadOrders_ListsTheFirstHundredRefusals(t *testing.T) {
	for refused, more := range map[int]string{100: "", 150: "50 more were refused and are not listed\n"} {
		var out bytes.Buffer

		err := loadOrders(t.Context(), &out, stubOrders{}, strings.NewReader(strings.Repeat("{}\n", refused)), false)

		require.EqualError(t, err, fmt.Sprintf("%d of %d orders refused", refused, refused))
		assert.Equal(t, 100, strings.Count(out.String(), " refused: shop_id is missing"), "refusals listed")
		assert.Contains(t, out.String(), "line 100 refused: ")
		assert.NotContains(t, out.String(), "line 101 refused: ")
		assert.True(t, strings.HasSuffix(out.String(), fmt.Sprintf("items is missing\n%s\norders read: %d\nsaved: 0\nalready saved: 0\nrefused: %d\n", more, refused, refused)), out.String())
	}
}

func TestLoadOrders_PrintsTheCountsWhenItStopsEarly(t *testing.T) {
	lost := errors.New("connection reset by peer")
	good := goodOrder("web", "1")
	const paid = "paid from 2026-12-01T21:03:00Z to 2026-12-01T21:03:00Z\nshop \"web\": 1 order\n"
	const loadAgain = "The load stopped early. Load the same file again. It counts an order that is already saved as already saved.\n"
	for name, tc := range map[string]struct {
		file         io.Reader
		dryRun       bool
		out, wantErr string
	}{
		"a save fails": {strings.NewReader(good + goodOrder("web", "2")), false,
			"orders read: 2\nsaved: 1\nalready saved: 0\nrefused: 0\nresult unknown: 1\n" + paid + loadAgain,
			"line 2: the order may or may not be saved: connection reset by peer"},
		"a check fails": {strings.NewReader(good + goodOrder("web", "2")), true,
			"dry run: nothing was saved\norders read: 1\nwould be saved: 1\nalready saved: 0\nrefused: 0\n" + paid + "The dry run stopped early. Run it again with the same file.\n",
			"line 2: connection reset by peer"},
		"the file fails after a refusal": {io.MultiReader(strings.NewReader(good+"{\n"+good), iotest.ErrReader(errors.New("input/output error"))), false,
			"line 2 refused: the line is not valid JSON at or after byte 2\n\norders read: 3\nsaved: 2\nalready saved: 0\nrefused: 1\n" +
				strings.Replace(paid, "1 order", "2 orders", 1) + loadAgain,
			"read the file after line 3: input/output error\n1 of 3 orders refused"},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer

			err := loadOrders(t.Context(), &out, stubOrders{failAt: "2", err: lost}, tc.file, tc.dryRun)

			require.EqualError(t, err, tc.wantErr)
			assert.Equal(t, 1, exitCode(err))
			assert.Equal(t, tc.out, out.String())
		})
	}
}

func TestLoadOrders_CountsTheOrdersOfShopsItDoesNotList(t *testing.T) {
	var lines strings.Builder
	for i := range 23 {
		lines.WriteString(goodOrder(fmt.Sprintf("shop %d", i), "1"))
	}
	var out bytes.Buffer

	require.NoError(t, loadOrders(t.Context(), &out, stubOrders{}, strings.NewReader(lines.String()), false))

	assert.Equal(t, 20, strings.Count(out.String(), "shop \"shop "), "shops listed")
	assert.True(t, strings.HasSuffix(out.String(), "shop \"shop 19\": 1 order\nother shops: 3 orders\n"), out.String())
}

func TestLoadOrders_SaysWhenAShopItDoesNotListIsNew(t *testing.T) {
	var lines strings.Builder
	for i := range 41 {
		lines.WriteString(goodOrder(fmt.Sprintf("shop %d", i), "1"))
	}
	for dryRun, want := range map[bool]string{
		false: "shop \"shop 39\": 1 order, none saved before this load\nother shops: 1 order\n" +
			"At least one of the other shops had no order saved before this load.\n",
		true: "shop \"shop 39\": 1 order, none saved yet\nother shops: 1 order\n" +
			"At least one of the other shops has no order saved yet.\n",
	} {
		var out bytes.Buffer

		require.NoError(t, loadOrders(t.Context(), &out, stubOrders{newShops: true}, strings.NewReader(lines.String()), dryRun))

		assert.True(t, strings.HasSuffix(out.String(), want), out.String())
	}
}

func TestLoadText_PrintsBothPaymentTimesOfOrdersAlreadySaved(t *testing.T) {
	first := time.Date(2026, 12, 1, 21, 3, 0, 500_000_000, time.UTC)

	text := loadText(commerce.OrderLoad{Read: 2, AlreadySaved: 2, FirstPaid: first, LastPaid: first.Add(36*time.Hour + time.Microsecond)}, false, false)

	assert.Equal(t, "orders read: 2\nsaved: 0\nalready saved: 2\nrefused: 0\npaid from 2026-12-01T21:03:00.5Z to 2026-12-03T09:03:00.500001Z\n", text)
}

func TestOrdersLoad_RefusesAFileItCannotReadBeforeTheDatabase(t *testing.T) {
	dir := t.TempDir()
	absent := filepath.Join(dir, "absent.jsonl")
	likeURL := filepath.Join(dir, "a=b@c")
	require.NoError(t, os.Mkdir(likeURL, 0o700))
	unprintable := filepath.Join(dir, "a\nb\x1b")
	require.NoError(t, os.Mkdir(unprintable, 0o700))
	for want, args := range map[string][]string{
		`required flag(s) "file" not set`:                                   nil,
		"read the orders: open " + absent + ": no such file or directory":   {"--file", absent},
		"read the orders: " + dir + " is a directory":                       {"--file", dir},
		"read the orders: " + likeURL + " is a directory":                   {"--file", likeURL},
		"read the orders: open : no such file or directory":                 {"--file", ""},
		"read the orders: " + dir + `/a\nb\x1b is a directory`:              {"--file", unprintable},
		"read the orders: open " + dir + `/a\nb: no such file or directory`: {"--file", filepath.Join(dir, "a\nb")},
	} {
		stdout, _, err := executeRootCaptured(append([]string{"orders", "load", "--db-url", "postgres://x"}, args...)...)

		require.EqualError(t, err, want)
		assert.Equal(t, 1, exitCode(err))
		assert.Empty(t, stdout)
	}
}

func TestOrdersLoad_RefusesASecondFileBeforeItOpensOne(t *testing.T) {
	absent := filepath.Join(t.TempDir(), "absent.jsonl")
	for _, other := range []string{absent, "", "date=2026/b.jsonl", "postgres://user:secret@host/db"} {
		for _, files := range [][2]string{{absent, other}, {other, absent}} {
			stdout, stderr, err := executeRootCaptured("orders", "load", "--db-url", "postgres://x", "--file", files[0], "--file", files[1])

			require.EqualError(t, err, "--file was given more than once", files)
			assert.Equal(t, "Error: --file was given more than once\n", stderr)
			assert.Empty(t, stdout)
		}
	}
}

func TestOrdersLoad_CompletesFlagsAfterTheFile(t *testing.T) {
	stdout, stderr, err := executeRootCaptured("__complete", "orders", "load", "--file", "a", "--dry")

	require.NoError(t, err, stderr)
	assert.Contains(t, stdout, "--dry-run")
}

func TestOrdersLoad_ARefusedConnStringPrintsNoPassword(t *testing.T) {
	file := orderFile(t)
	ran := 0
	for _, tc := range testutil.ConnStringCases() {
		if tc.PgxStage == "" || tc.ResolveStage != "" {
			continue
		}
		ran++
		t.Run(tc.Name, func(t *testing.T) {
			testutil.IsolatePgxEnv(t)
			want := "open database pool: " + testutil.RefusalText(t, "pgx", tc.PgxStage)

			stdout, stderr, err := executeRootCaptured("orders", "load", "--file", file, "--db-url", tc.ConnString)

			requireRefusalPrinted(t, tc, want, stdout, stderr, err)
		})
	}
	assert.Positive(t, ran, "connection strings tried")
}

func TestOrdersLoad_HelpStatesTheLimitOnRealOrders(t *testing.T) {
	stdout, _, err := executeRootCaptured("orders", "load", "--help")

	require.NoError(t, err)
	assert.Contains(t, stdout, "NO REAL ORDERS MAY BE LOADED until MLM-1380 is settled.")
	assert.Contains(t, stdout, "A dry run does not compare two orders in the same file with each other.")
	assert.Contains(t, stdout, "It also can't find a refusal that only the database makes.")
	assert.Contains(t, stdout, fmt.Sprintf("up to the first %d.", maxListedRefusals))
}
