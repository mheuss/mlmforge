package commerce

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mlmforge/mlmforge/internal/dec"
)

var _ RefundStore = (*PostgresRefunds)(nil)

// PostgresRefunds keeps refunds and chargebacks in Postgres.
type PostgresRefunds struct {
	pool *pgxpool.Pool
}

// NewPostgresRefunds creates a refund store over pool.
func NewPostgresRefunds(pool *pgxpool.Pool) *PostgresRefunds {
	return &PostgresRefunds{pool: pool}
}

const lockOrderSQL = `SELECT 1 FROM orders WHERE shop_id = $1 AND id = $2 FOR NO KEY UPDATE`

const insertRefundSQL = `INSERT INTO order_refunds (shop_id, id, order_id, amount, currency, reason, refunded_at)
VALUES ($1, $2, $3, $4::text::numeric, $5, $6, $7)
ON CONFLICT (shop_id, id) DO NOTHING RETURNING saved_at`

const insertRefundItemsSQL = `INSERT INTO order_refund_items (shop_id, refund_id, order_id, line_no, quantity, amount)
SELECT $1, $2, $3, line_no, quantity, amount::numeric
FROM unnest($4::int[], $5::int[], $6::text[]) AS items (line_no, quantity, amount)`

const refundedUnitsSQL = `SELECT line_no, sum(quantity) FROM order_refund_items
WHERE shop_id = $1 AND order_id = $2 GROUP BY line_no`

const refundedMoneySQL = `SELECT sum(amount)::text FROM order_refunds WHERE shop_id = $1 AND order_id = $2`

// One row per item, or one row with line 0 for a refund with no items.
const selectRefundsSQL = `SELECT r.shop_id, r.id, r.order_id, o.distributor_id::text, r.amount::text, r.currency, r.reason, r.refunded_at, r.saved_at,
	COALESCE(i.line_no, 0), COALESCE(l.product_id, ''), COALESCE(i.quantity, 0), COALESCE(i.amount, 0)::text, COALESCE(l.unit_cv, 0)::text
FROM order_refunds r
JOIN orders o ON o.shop_id = r.shop_id AND o.id = r.order_id
LEFT JOIN order_refund_items i ON i.shop_id = r.shop_id AND i.refund_id = r.id
LEFT JOIN order_items l ON l.shop_id = i.shop_id AND l.order_id = i.order_id AND l.line_no = i.line_no
`

const getRefundSQL = selectRefundsSQL + `WHERE r.shop_id = $1 AND r.id = $2 ORDER BY i.line_no`

const refundsBetweenSQL = selectRefundsSQL + `WHERE r.refunded_at >= $1 AND r.refunded_at < $2
ORDER BY r.refunded_at, r.shop_id, r.id, i.line_no`

const insertChargebackSQL = `INSERT INTO order_chargebacks (shop_id, gateway_dispute_id, order_id, amount, currency, reason, charged_back_at)
VALUES ($1, $2, $3, $4::text::numeric, $5, $6, $7)
ON CONFLICT (shop_id, gateway_dispute_id) DO NOTHING RETURNING saved_at`

const selectChargebacksSQL = `SELECT c.shop_id, c.gateway_dispute_id, c.order_id, o.distributor_id::text, c.amount::text, c.currency, c.reason,
	c.charged_back_at, c.saved_at
FROM order_chargebacks c JOIN orders o ON o.shop_id = c.shop_id AND o.id = c.order_id
`

const getChargebackSQL = selectChargebacksSQL + `WHERE c.shop_id = $1 AND c.gateway_dispute_id = $2`

const chargebacksBetweenSQL = selectChargebacksSQL + `WHERE c.charged_back_at >= $1 AND c.charged_back_at < $2
ORDER BY c.charged_back_at, c.shop_id, c.gateway_dispute_id`

// SaveRefund stores a refund of a saved order.
func (s *PostgresRefunds) SaveRefund(ctx context.Context, sent OrderRefunded) (saved SavedRefund, alreadySaved bool, err error) {
	refund, err := prepareRefund(sent)
	if err == nil {
		err = s.inTx(ctx, func(tx pgx.Tx) error {
			saved, alreadySaved, err = saveRefund(ctx, tx, refund)
			return err
		})
	}
	if err != nil {
		return SavedRefund{}, false, saveError(kindRefund, sent.RefundID, sent.ShopID, err)
	}
	return saved, alreadySaved, nil
}

// SaveChargeback stores a chargeback of a saved order.
func (s *PostgresRefunds) SaveChargeback(ctx context.Context, sent OrderChargedBack) (saved SavedChargeback, alreadySaved bool, err error) {
	chargeback, err := prepareChargeback(sent)
	if err == nil {
		err = s.inTx(ctx, func(tx pgx.Tx) error {
			saved, alreadySaved, err = saveChargeback(ctx, tx, chargeback)
			return err
		})
	}
	if err != nil {
		return SavedChargeback{}, false, saveError(kindChargeback, sent.GatewayDisputeID, sent.ShopID, err)
	}
	return saved, alreadySaved, nil
}

// inTx runs save in a transaction and commits it when save returns no error.
func (s *PostgresRefunds) inTx(ctx context.Context, save func(tx pgx.Tx) error) error {
	// READ COMMITTED whatever the default is. At a stricter level, a save that
	// waited for another one can't see what that one saved.
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := save(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

// saveError names the record in err. A conflict names it already.
func saveError(kind, id, shopID string, err error) error {
	if conflict, ok := errors.AsType[*RefundConflictError](err); ok {
		return conflict
	}
	return fmt.Errorf("save %s %.200q from shop %.200q: %w", kind, id, shopID, databaseError(err))
}

// saveRefund stores a prepared refund in tx.
func saveRefund(ctx context.Context, tx pgx.Tx, refund OrderRefunded) (SavedRefund, bool, error) {
	if saved, err := findRefund(ctx, tx, refund); !errors.Is(err, pgx.ErrNoRows) {
		return saved, err == nil, err
	}
	// Refunds of one order take turns here. Each one sees what was saved before it.
	locked, err := tx.Exec(ctx, lockOrderSQL, refund.ShopID, refund.OrderID)
	if err != nil {
		return SavedRefund{}, false, fmt.Errorf("lock the order: %w", err)
	}
	// A read could find an order that was committed after the lock found none.
	if locked.RowsAffected() == 0 {
		return SavedRefund{}, false, fmt.Errorf("order %q: %w", refund.OrderID, ErrOrderNotFound)
	}
	order, err := getOrder(ctx, tx, refund.ShopID, refund.OrderID)
	if err != nil {
		return SavedRefund{}, false, fmt.Errorf("order %q: %w", refund.OrderID, err)
	}
	// A saved refund has to be compared with this one as it was sent.
	sent := refund
	refund.Items = slices.Clone(refund.Items)
	if err := matchRefund(&refund, order.Order); err != nil {
		return SavedRefund{}, false, err
	}
	var savedAt time.Time
	err = tx.QueryRow(ctx, insertRefundSQL, refund.ShopID, refund.RefundID, refund.OrderID, refund.RefundAmount.String(), refund.Currency,
		refund.Reason, refund.RefundedAt).Scan(&savedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		saved, err := findRefund(ctx, tx, sent)
		return saved, err == nil, err
	}
	if err != nil {
		return SavedRefund{}, false, fmt.Errorf("insert the refund: %w", err)
	}
	if err := insertRefundItems(ctx, tx, refund); err != nil {
		return SavedRefund{}, false, fmt.Errorf("insert the items: %w", err)
	}
	if err := checkUnitLimit(ctx, tx, refund, order.Order); err != nil {
		return SavedRefund{}, false, err
	}
	if err := checkMoneyLimit(ctx, tx, refund, order.Order); err != nil {
		return SavedRefund{}, false, err
	}
	return SavedRefund{Refund: refund, SavedAt: savedAt.UTC()}, false, nil
}

// findRefund returns the saved refund with the shop and ID of refund. The error is
// pgx.ErrNoRows when there is none, and a *RefundConflictError when its content
// differs.
func findRefund(ctx context.Context, tx pgx.Tx, refund OrderRefunded) (SavedRefund, error) {
	refunds, err := queryRefunds(ctx, tx, getRefundSQL, refund.ShopID, refund.RefundID)
	if err != nil {
		return SavedRefund{}, err
	}
	if len(refunds) == 0 {
		return SavedRefund{}, pgx.ErrNoRows
	}
	if fields := differingRefundFields(refunds[0].Refund, refund); len(fields) > 0 {
		return SavedRefund{}, &RefundConflictError{Kind: kindRefund, ID: refund.RefundID, ShopID: refund.ShopID, Fields: fields}
	}
	return refunds[0], nil
}

func insertRefundItems(ctx context.Context, tx pgx.Tx, refund OrderRefunded) error {
	n := len(refund.Items)
	lines, quantities, amounts := make([]int, n), make([]int, n), make([]string, n)
	for i, item := range refund.Items {
		lines[i], quantities[i], amounts[i] = item.Line, item.Quantity, item.Amount.String()
	}
	_, err := tx.Exec(ctx, insertRefundItemsSQL, refund.ShopID, refund.RefundID, refund.OrderID, lines, quantities, amounts)
	return err
}

// checkUnitLimit refuses a refund that is in tx when the refunds of its order
// have more units of one of its lines than the order sold.
func checkUnitLimit(ctx context.Context, tx pgx.Tx, refund OrderRefunded, order OrderCompleted) error {
	rows, err := tx.Query(ctx, refundedUnitsSQL, refund.ShopID, refund.OrderID)
	if err != nil {
		return fmt.Errorf("count the units refunded: %w", err)
	}
	refunded := map[int]int64{}
	var line int
	var units int64
	if _, err := pgx.ForEachRow(rows, []any{&line, &units}, func() error {
		refunded[line] = units
		return nil
	}); err != nil {
		return fmt.Errorf("count the units refunded: %w", err)
	}
	for _, item := range refund.Items {
		if sold := order.Items[item.Line-1].Quantity; refunded[item.Line] > int64(sold) {
			return refuse(fmt.Sprintf("line %d Quantity", item.Line), "%d brings the units refunded on that line to %d; the order has %d",
				item.Quantity, refunded[item.Line], sold)
		}
	}
	return nil
}

// checkMoneyLimit refuses a refund that is in tx when the refunds of its order
// come to more than the order's total.
func checkMoneyLimit(ctx context.Context, tx pgx.Tx, refund OrderRefunded, order OrderCompleted) error {
	var refunded dec.Amount
	if err := tx.QueryRow(ctx, refundedMoneySQL, refund.ShopID, refund.OrderID).Scan(&refunded); err != nil {
		return fmt.Errorf("add up the money refunded: %w", err)
	}
	if refunded.GreaterThan(order.Total.Decimal) {
		return refuse("RefundAmount", "%s brings the refunds of the order to %s; its total is %s", refund.RefundAmount, refunded, order.Total)
	}
	return nil
}

// saveChargeback stores a prepared chargeback in tx.
func saveChargeback(ctx context.Context, tx pgx.Tx, chargeback OrderChargedBack) (SavedChargeback, bool, error) {
	if saved, err := findChargeback(ctx, tx, chargeback); !errors.Is(err, pgx.ErrNoRows) {
		return saved, err == nil, err
	}
	order, err := getOrder(ctx, tx, chargeback.ShopID, chargeback.OrderID)
	if err != nil {
		return SavedChargeback{}, false, fmt.Errorf("order %q: %w", chargeback.OrderID, err)
	}
	// A saved chargeback has to be compared with this one as it was sent.
	sent := chargeback
	if err := matchOrder(&chargeback.UserID, chargeback.Currency, "ChargedBackAt", chargeback.ChargedBackAt, order.Order); err != nil {
		return SavedChargeback{}, false, err
	}
	var savedAt time.Time
	err = tx.QueryRow(ctx, insertChargebackSQL, chargeback.ShopID, chargeback.GatewayDisputeID, chargeback.OrderID,
		chargeback.ChargebackAmount.String(), chargeback.Currency, chargeback.DisputeReason, chargeback.ChargedBackAt).Scan(&savedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		saved, err := findChargeback(ctx, tx, sent)
		return saved, err == nil, err
	}
	if err != nil {
		return SavedChargeback{}, false, fmt.Errorf("insert the chargeback: %w", err)
	}
	return SavedChargeback{Chargeback: chargeback, SavedAt: savedAt.UTC()}, false, nil
}

// findChargeback returns the saved chargeback with the shop and dispute ID of
// chargeback. The error is pgx.ErrNoRows when there is none, and a
// *RefundConflictError when its content differs.
func findChargeback(ctx context.Context, tx pgx.Tx, chargeback OrderChargedBack) (SavedChargeback, error) {
	chargebacks, err := queryChargebacks(ctx, tx, getChargebackSQL, chargeback.ShopID, chargeback.GatewayDisputeID)
	if err != nil {
		return SavedChargeback{}, err
	}
	if len(chargebacks) == 0 {
		return SavedChargeback{}, pgx.ErrNoRows
	}
	if fields := differingChargebackFields(chargebacks[0].Chargeback, chargeback); len(fields) > 0 {
		return SavedChargeback{}, &RefundConflictError{Kind: kindChargeback, ID: chargeback.GatewayDisputeID, ShopID: chargeback.ShopID, Fields: fields}
	}
	return chargebacks[0], nil
}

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
