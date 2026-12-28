package commerce

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PostgresRefunds keeps refunds and chargebacks in Postgres.
type PostgresRefunds struct {
	pool *pgxpool.Pool
}

// NewPostgresRefunds creates a refund store over pool.
func NewPostgresRefunds(pool *pgxpool.Pool) *PostgresRefunds {
	return &PostgresRefunds{pool: pool}
}

// One row per item, or one row with line 0 for a refund with no items.
const selectRefundsSQL = `SELECT r.shop_id, r.id, r.order_id, o.distributor_id::text, r.amount::text, r.currency, r.reason, r.refunded_at, r.saved_at,
	COALESCE(i.line_no, 0), COALESCE(l.product_id, ''), COALESCE(i.quantity, 0), COALESCE(i.amount, 0)::text, COALESCE(l.unit_cv, 0)::text
FROM order_refunds r
JOIN orders o ON o.shop_id = r.shop_id AND o.id = r.order_id
LEFT JOIN order_refund_items i ON i.shop_id = r.shop_id AND i.refund_id = r.id
LEFT JOIN order_items l ON l.shop_id = i.shop_id AND l.order_id = i.order_id AND l.line_no = i.line_no
`

const refundsBetweenSQL = selectRefundsSQL + `WHERE r.refunded_at >= $1 AND r.refunded_at < $2
ORDER BY r.refunded_at, r.shop_id, r.id, i.line_no`

const selectChargebacksSQL = `SELECT c.shop_id, c.gateway_dispute_id, c.order_id, o.distributor_id::text, c.amount::text, c.currency, c.reason,
	c.charged_back_at, c.saved_at
FROM order_chargebacks c JOIN orders o ON o.shop_id = c.shop_id AND o.id = c.order_id
`

const chargebacksBetweenSQL = selectChargebacksSQL + `WHERE c.charged_back_at >= $1 AND c.charged_back_at < $2
ORDER BY c.charged_back_at, c.shop_id, c.gateway_dispute_id`

// queryRefunds runs a query built on selectRefundsSQL.
func queryRefunds(ctx context.Context, tx pgx.Tx, sql string, args ...any) ([]SavedRefund, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("read refunds: %w", err)
	}
	defer rows.Close()
	var refunds []SavedRefund
	for rows.Next() {
		var saved SavedRefund
		var item RefundItem
		r := &saved.Refund
		if err := rows.Scan(&r.ShopID, &r.RefundID, &r.OrderID, &r.UserID, &r.RefundAmount, &r.Currency, &r.Reason, &r.RefundedAt, &saved.SavedAt,
			&item.Line, &item.ProductID, &item.Quantity, &item.Amount, &item.CVPoints); err != nil {
			return nil, fmt.Errorf("read refunds: %w", err)
		}
		if n := len(refunds); n == 0 || refunds[n-1].Refund.ShopID != r.ShopID || refunds[n-1].Refund.RefundID != r.RefundID {
			r.RefundedAt, saved.SavedAt = r.RefundedAt.UTC(), saved.SavedAt.UTC()
			refunds = append(refunds, saved)
		}
		if item.Line > 0 {
			last := &refunds[len(refunds)-1].Refund
			last.Items = append(last.Items, item)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read refunds: %w", err)
	}
	return refunds, nil
}

// queryChargebacks runs a query built on selectChargebacksSQL.
func queryChargebacks(ctx context.Context, tx pgx.Tx, sql string, args ...any) ([]SavedChargeback, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("read chargebacks: %w", err)
	}
	chargebacks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (SavedChargeback, error) {
		var saved SavedChargeback
		c := &saved.Chargeback
		err := row.Scan(&c.ShopID, &c.GatewayDisputeID, &c.OrderID, &c.UserID, &c.ChargebackAmount, &c.Currency, &c.DisputeReason,
			&c.ChargedBackAt, &saved.SavedAt)
		c.ChargedBackAt, saved.SavedAt = c.ChargedBackAt.UTC(), saved.SavedAt.UTC()
		return saved, err
	})
	if err != nil {
		return nil, fmt.Errorf("read chargebacks: %w", err)
	}
	return chargebacks, nil
}

// Refunds lists refunds and chargebacks by distributor.
func (s *PostgresRefunds) Refunds(ctx context.Context, start, end time.Time) ([]DistributorRefunds, error) {
	start, end, err := storedRange(start, end)
	if err != nil {
		return nil, fmt.Errorf("list refunds: %w", err)
	}
	// REPEATABLE READ, so that both queries see the same moment.
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("list refunds: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	refunds, err := queryRefunds(ctx, tx, refundsBetweenSQL, start, end)
	if err != nil {
		return nil, fmt.Errorf("list refunds: %w", err)
	}
	chargebacks, err := queryChargebacks(ctx, tx, chargebacksBetweenSQL, start, end)
	if err != nil {
		return nil, fmt.Errorf("list refunds: %w", err)
	}
	return groupByDistributor(refunds, chargebacks), nil
}

// groupByDistributor sorts by distributor and keeps the order of each list.
func groupByDistributor(refunds []SavedRefund, chargebacks []SavedChargeback) []DistributorRefunds {
	byUser := map[string]*DistributorRefunds{}
	entry := func(userID string) *DistributorRefunds {
		if byUser[userID] == nil {
			byUser[userID] = &DistributorRefunds{UserID: userID}
		}
		return byUser[userID]
	}
	for _, r := range refunds {
		d := entry(r.Refund.UserID)
		d.Refunds = append(d.Refunds, r)
	}
	for _, c := range chargebacks {
		d := entry(c.Chargeback.UserID)
		d.Chargebacks = append(d.Chargebacks, c)
	}
	list := make([]DistributorRefunds, 0, len(byUser))
	for _, d := range byUser {
		list = append(list, *d)
	}
	slices.SortFunc(list, func(a, b DistributorRefunds) int { return strings.Compare(a.UserID, b.UserID) })
	return list
}
