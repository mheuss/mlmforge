package networkengine

import (
	"fmt"
	"testing"
	"time"

	"github.com/mlmforge/mlmforge/internal/commerce"
	"github.com/mlmforge/mlmforge/internal/dec"
	"github.com/mlmforge/mlmforge/internal/period"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPeriods_AnOrderAndABoardCycleAtOneTimeCountInTheSameDenverMonth(t *testing.T) {
	env := newCreatedBoards(t, bottomBoards())
	orders := commerce.NewPostgresOrders(env.pool)
	zones, err := period.NewZones([]period.ZoneChange{{Zone: "America/Denver"}})
	require.NoError(t, err)
	months, err := period.NewSequence("month", "2026-01-01")
	require.NoError(t, err)
	// October ends in Denver at 06:00 UTC on November 1.
	evening := time.Date(2026, 11, 1, 2, 0, 0, 0, time.UTC)
	midnight := time.Date(2026, 11, 1, 6, 0, 0, 0, time.UTC)
	// The third, fourth and fifth person to join each make a board cycle.
	requests := joining(1, 2, 3, 4, 5)
	for i, at := range []time.Time{evening, evening, evening, midnight, midnight} {
		requests[i].at = at.Unix()
	}
	env.run(t, requests...)
	// Each person who cycles also pays for an order at the time of the cycle.
	for i, at := range []time.Time{evening, midnight, midnight} {
		_, err := orders.Save(t.Context(), commerce.OrderCompleted{
			OrderID: fmt.Sprintf("A-%d", i+1), ShopID: "web", UserID: testUserUUID(i + 1), MarketID: "us", OrderType: commerce.OrderTypeStore,
			Items: []commerce.OrderItem{{ProductID: "p1", Quantity: 1, Price: dec.MustParse("10"), Currency: "USD", CVPoints: dec.MustParse("5")}},
			Total: dec.MustParse("10"), Currency: "USD", CompletedAt: at,
		})
		require.NoError(t, err)
	}

	for _, month := range []struct {
		label string
		at    time.Time
		want  []string
	}{
		{"2026-10", evening, []string{testUserUUID(1)}},
		{"2026-11", midnight, []string{testUserUUID(2), testUserUUID(3)}},
	} {
		date := zones.DateOf(month.at)
		require.Equal(t, month.label, months.Label(date))
		start, end := months.Bounds(date, zones)

		volumes, err := orders.Volume(t.Context(), start, end)
		require.NoError(t, err)
		cycles, err := env.writerAt(t, end).SavedCycles(t.Context(), boardStructure, start, end)
		require.NoError(t, err)

		var ordered, cycled []string
		for _, v := range volumes {
			ordered = append(ordered, v.UserID)
		}
		for _, c := range cycles {
			cycled = append(cycled, c.CycledMember)
		}
		assert.ElementsMatch(t, month.want, ordered, "people with an order in %s", month.label)
		assert.ElementsMatch(t, month.want, cycled, "people with a board cycle in %s", month.label)
	}
}
