package commerce

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/mlmforge/mlmforge/internal/dec"
)

// DistributorVolume is one distributor's orders between two times.
type DistributorVolume struct {
	UserID    string
	Own       VolumeByType // Orders the distributor bought
	Customers VolumeByType // Orders their customers bought
}

// Ordered reports whether the distributor bought an order of any type.
func (v DistributorVolume) Ordered() bool {
	return v.Own.Signup.Orders+v.Own.Store.Orders+v.Own.Autoship.Orders > 0
}

// VolumeByType is a total for each order type.
type VolumeByType struct {
	Signup, Store, Autoship OrderTotal
}

// OrderTotal is a number of orders and the CV of all their lines.
type OrderTotal struct {
	Orders int64
	CV     dec.Amount
}

// Without the sort by distributor, one distributor could be listed twice.
const volumeSQL = `SELECT o.distributor_id::text, o.customer_id IS NOT NULL, o.order_type,
	count(DISTINCT (o.shop_id, o.id)), sum(i.unit_cv * i.quantity)::text
FROM orders o JOIN order_items i ON i.shop_id = o.shop_id AND i.order_id = o.id
WHERE o.completed_at >= $1 AND o.completed_at < $2
GROUP BY o.distributor_id, o.customer_id IS NOT NULL, o.order_type
ORDER BY o.distributor_id`

// storedRange checks a start and an end and returns both in UTC, cut to the
// microsecond.
func storedRange(start, end time.Time) (time.Time, time.Time, error) {
	start, end = start.Truncate(time.Microsecond).UTC(), end.Truncate(time.Microsecond).UTC()
	if start.IsZero() || end.IsZero() {
		return start, end, fmt.Errorf("the start is %s and the end is %s; both have to be set", start, end)
	}
	if err := errors.Join(checkYear("the start "+start.String(), start), checkYear("the end "+end.String(), end)); err != nil {
		return start, end, err
	}
	if !end.After(start) {
		return start, end, fmt.Errorf("the end %s is not after the start %s", end, start)
	}
	return start, end, nil
}

// Volume totals orders by distributor.
func (s *PostgresOrders) Volume(ctx context.Context, start, end time.Time) ([]DistributorVolume, error) {
	start, end, err := storedRange(start, end)
	if err != nil {
		return nil, fmt.Errorf("total volume: %w", err)
	}
	rows, err := s.pool.Query(ctx, volumeSQL, start, end)
	if err != nil {
		return nil, fmt.Errorf("total volume: %w", err)
	}
	defer rows.Close()
	volumes := []DistributorVolume{}
	for rows.Next() {
		var userID, orderType string
		var byCustomer bool
		var total OrderTotal
		if err := rows.Scan(&userID, &byCustomer, &orderType, &total.Orders, &total.CV); err != nil {
			return nil, fmt.Errorf("total volume: %w", err)
		}
		if n := len(volumes); n == 0 || volumes[n-1].UserID != userID {
			volumes = append(volumes, DistributorVolume{UserID: userID})
		}
		v := &volumes[len(volumes)-1]
		byType := &v.Own
		if byCustomer {
			byType = &v.Customers
		}
		switch orderType {
		case OrderTypeSignup:
			byType.Signup = total
		case OrderTypeStore:
			byType.Store = total
		case OrderTypeAutoship:
			byType.Autoship = total
		default:
			return nil, fmt.Errorf("total volume: distributor %s has an order of unknown type %q", userID, orderType)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("total volume: %w", err)
	}
	return volumes, nil
}
