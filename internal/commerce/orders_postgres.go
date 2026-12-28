package commerce

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var _ OrderStore = (*PostgresOrders)(nil)

// PostgresOrders keeps orders in Postgres.
type PostgresOrders struct {
	pool *pgxpool.Pool
}

// NewPostgresOrders creates an order store over pool.
func NewPostgresOrders(pool *pgxpool.Pool) *PostgresOrders {
	return &PostgresOrders{pool: pool}
}

const insertOrderSQL = `INSERT INTO orders (shop_id, id, distributor_id, customer_id, market_id, order_type, currency, total, completed_at)
VALUES ($1, $2, $3, NULLIF($4, '')::uuid, $5, $6, $7, $8::text::numeric, $9)
ON CONFLICT (shop_id, id) DO NOTHING RETURNING saved_at`

const insertItemsSQL = `INSERT INTO order_items (shop_id, order_id, line_no, product_id, quantity, unit_price, unit_cv)
SELECT $1, $2, line_no, product_id, quantity, unit_price::numeric, unit_cv::numeric
FROM unnest($3::text[], $4::int[], $5::text[], $6::text[]) WITH ORDINALITY
	AS lines (product_id, quantity, unit_price, unit_cv, line_no)`

const getOrderSQL = `SELECT shop_id, id, distributor_id::text, COALESCE(customer_id::text, ''), market_id, order_type, currency,
	total::text, completed_at, saved_at FROM orders WHERE shop_id = $1 AND id = $2`

const getItemsSQL = `SELECT product_id, quantity, unit_price::text, unit_cv::text
FROM order_items WHERE shop_id = $1 AND order_id = $2 ORDER BY line_no`

const hasOrdersSQL = `SELECT EXISTS (SELECT 1 FROM orders WHERE shop_id = $1)`

// Save stores a completed order.
func (s *PostgresOrders) Save(ctx context.Context, sent OrderCompleted) (SaveResult, error) {
	order, err := prepareOrder(sent)
	if err != nil {
		return SaveResult{}, fmt.Errorf("save order %.200q from shop %.200q: %w", sent.OrderID, sent.ShopID, err)
	}
	fail := func(step string, err error) (SaveResult, error) {
		return SaveResult{}, fmt.Errorf("save order %q from shop %q: %s: %w", order.OrderID, order.ShopID, step, databaseError(err))
	}
	// READ COMMITTED whatever the default is. At a stricter level, a save that
	// waited for another save of the same new order gets SQLSTATE 40001 when the
	// other one commits.
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fail("begin", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	var savedAt time.Time
	err = tx.QueryRow(ctx, insertOrderSQL, order.ShopID, order.OrderID, order.UserID, order.CustomerID, order.MarketID,
		order.OrderType, order.Currency, order.Total.String(), order.CompletedAt).Scan(&savedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		saved, err := getOrder(ctx, tx, order.ShopID, order.OrderID)
		if err != nil {
			return fail("read the order already saved", err)
		}
		if fields := differingFields(saved.Order, order); len(fields) > 0 {
			return SaveResult{}, &OrderConflictError{OrderID: order.OrderID, ShopID: order.ShopID, Fields: fields}
		}
		return SaveResult{SavedOrder: saved, AlreadySaved: true}, nil
	}
	if err != nil {
		return fail("insert the order", err)
	}
	if err := insertItems(ctx, tx, order); err != nil {
		return fail("insert the lines", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fail("commit", err)
	}
	return SaveResult{SavedOrder: SavedOrder{Order: order, SavedAt: savedAt.UTC()}}, nil
}

// databaseError returns an OrderRefusedError when Postgres refused a value or a
// constraint was broken, and err itself otherwise.
func databaseError(err error) error {
	var pgErr *pgconn.PgError
	// Class 22 is a value that can't be stored. Class 23 is a broken constraint.
	if !errors.As(err, &pgErr) || (!strings.HasPrefix(pgErr.Code, "22") && !strings.HasPrefix(pgErr.Code, "23")) {
		return err
	}
	constraint := ""
	if pgErr.ConstraintName != "" {
		constraint = fmt.Sprintf("constraint %q, ", pgErr.ConstraintName)
	}
	// The detail is left out because it can hold the whole row.
	return &OrderRefusedError{Problem: fmt.Sprintf("the database refused it: %s (%sSQLSTATE %s)", pgErr.Message, constraint, pgErr.Code)}
}

func insertItems(ctx context.Context, tx pgx.Tx, order OrderCompleted) error {
	n := len(order.Items)
	products, quantities := make([]string, n), make([]int, n)
	prices, cvs := make([]string, n), make([]string, n)
	for i, item := range order.Items {
		products[i], quantities[i] = item.ProductID, item.Quantity
		prices[i], cvs[i] = item.Price.String(), item.CVPoints.String()
	}
	_, err := tx.Exec(ctx, insertItemsSQL, order.ShopID, order.OrderID, products, quantities, prices, cvs)
	return err
}

// Check says whether an order is already saved.
func (s *PostgresOrders) Check(ctx context.Context, sent OrderCompleted) (bool, error) {
	order, err := prepareOrder(sent)
	if err != nil {
		return false, fmt.Errorf("check order %.200q from shop %.200q: %w", sent.OrderID, sent.ShopID, err)
	}
	saved, err := getOrder(ctx, s.pool, order.ShopID, order.OrderID)
	if errors.Is(err, ErrOrderNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check order %q from shop %q: %w", order.OrderID, order.ShopID, databaseError(err))
	}
	if fields := differingFields(saved.Order, order); len(fields) > 0 {
		return false, &OrderConflictError{OrderID: order.OrderID, ShopID: order.ShopID, Fields: fields}
	}
	return true, nil
}

// HasOrders says whether any order is saved for a shop.
func (s *PostgresOrders) HasOrders(ctx context.Context, shopID string) (bool, error) {
	if err := checkID("ShopID", shopID); err != nil {
		return false, fmt.Errorf("look for orders: %w", err)
	}
	var has bool
	if err := s.pool.QueryRow(ctx, hasOrdersSQL, shopID).Scan(&has); err != nil {
		return false, fmt.Errorf("look for orders from shop %q: %w", shopID, databaseError(err))
	}
	return has, nil
}

// Get returns one saved order.
func (s *PostgresOrders) Get(ctx context.Context, shopID, orderID string) (SavedOrder, error) {
	if err := errors.Join(checkID("ShopID", shopID), checkID("OrderID", orderID)); err != nil {
		return SavedOrder{}, fmt.Errorf("get order: %w", err)
	}
	saved, err := getOrder(ctx, s.pool, shopID, orderID)
	if err != nil {
		return SavedOrder{}, fmt.Errorf("get order %q from shop %q: %w", orderID, shopID, err)
	}
	return saved, nil
}

// getOrder reads one order.
func getOrder(ctx context.Context, db interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, shopID, orderID string) (SavedOrder, error) {
	var saved SavedOrder
	o := &saved.Order
	err := db.QueryRow(ctx, getOrderSQL, shopID, orderID).Scan(&o.ShopID, &o.OrderID, &o.UserID, &o.CustomerID, &o.MarketID, &o.OrderType,
		&o.Currency, &o.Total, &o.CompletedAt, &saved.SavedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return SavedOrder{}, ErrOrderNotFound
	}
	if err != nil {
		return SavedOrder{}, err
	}
	o.CompletedAt, saved.SavedAt = o.CompletedAt.UTC(), saved.SavedAt.UTC()
	rows, err := db.Query(ctx, getItemsSQL, shopID, orderID)
	if err != nil {
		return SavedOrder{}, fmt.Errorf("read the lines: %w", err)
	}
	o.Items, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (OrderItem, error) {
		item := OrderItem{Currency: o.Currency}
		err := row.Scan(&item.ProductID, &item.Quantity, &item.Price, &item.CVPoints)
		return item, err
	})
	if err != nil {
		return SavedOrder{}, fmt.Errorf("read the lines: %w", err)
	}
	return saved, nil
}
