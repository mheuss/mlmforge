package platform

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrDeliveryOvertaken is returned when a subscriber's saved progress is not
// what the run last read.
var ErrDeliveryOvertaken = errors.New("delivery: saved progress is not what the run last read")

const openParkedSQL = `SELECT event_id, ordering_key, position, state, last_error FROM event_deliveries_parked
WHERE subscriber = $1 AND state <> 'resolved' ORDER BY ordering_key, position`

const parkSQL = `INSERT INTO event_deliveries_parked (subscriber, event_id, ordering_key, position, state, last_error)
VALUES ($1, $2, $3, $4, $5, $6)`

const recordRetrySQL = `UPDATE event_deliveries_parked
SET state = $3::text,
    last_error = CASE WHEN $3::text = 'failed' THEN $4 ELSE last_error END,
    resolved_at = CASE WHEN $3::text = 'resolved' THEN clock_timestamp() END
WHERE subscriber = $1 AND event_id = $2 AND state <> 'resolved'`

// deliveryState saves how far each subscriber got.
type deliveryState struct {
	pool *pgxpool.Pool
}

// execReadCommitted runs one statement at READ COMMITTED, whatever the pool's default.
func (s *deliveryState) execReadCommitted(ctx context.Context, sql string, args ...any) error {
	return pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, sql, args...)
		return err
	})
}

// start creates the subscriber's row if it has none, and returns its saved position.
func (s *deliveryState) start(ctx context.Context, subscriber string) (int64, error) {
	err := s.execReadCommitted(ctx,
		`INSERT INTO event_subscriptions (subscriber, position) VALUES ($1, 0) ON CONFLICT (subscriber) DO NOTHING`, subscriber)
	if err != nil {
		return 0, fmt.Errorf("create the subscription row: %w", err)
	}
	var position int64
	if err := s.pool.QueryRow(ctx, `SELECT position FROM event_subscriptions WHERE subscriber = $1`, subscriber).Scan(&position); err != nil {
		return 0, fmt.Errorf("read the saved position: %w", err)
	}
	return position, nil
}

// open returns the subscriber's unresolved parked events, grouped by key and in position order within each key.
func (s *deliveryState) open(ctx context.Context, subscriber string) ([]ParkedEvent, error) {
	rows, err := s.pool.Query(ctx, openParkedSQL, subscriber)
	if err != nil {
		return nil, fmt.Errorf("read the parked events: %w", err)
	}
	open, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ParkedEvent, error) {
		var p ParkedEvent
		err := row.Scan(&p.EventID, &p.Key, &p.Position, &p.State, &p.LastError)
		return p, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the parked events: %w", err)
	}
	return open, nil
}

// advance moves the saved position from one value to the next and parks the event at the new position when parked is not nil.
func (s *deliveryState) advance(ctx context.Context, subscriber string, from, to int64, parked *ParkedEvent) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("begin the save of position %d: %w", to, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, `UPDATE event_subscriptions SET position = $3 WHERE subscriber = $1 AND position = $2`, subscriber, from, to)
	if err != nil {
		return fmt.Errorf("save position %d: %w", to, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: the saved position is not %d, so position %d was not saved", ErrDeliveryOvertaken, from, to)
	}
	if parked != nil {
		if _, err := tx.Exec(ctx, parkSQL, subscriber, parked.EventID, parked.Key, to, parked.State, parked.LastError); err != nil {
			return fmt.Errorf("park event %s: %w", parked.EventID, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit position %d: %w", to, err)
	}
	return nil
}

// recordRetry saves what a retry of a parked event returned.
func (s *deliveryState) recordRetry(ctx context.Context, subscriber, eventID string, state ParkedState, lastError string) error {
	// At REPEATABLE READ, a call that waits behind a newer save gets a
	// serialization error in place of a row count.
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, recordRetrySQL, subscriber, eventID, state, lastError)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("%w: the event has no unresolved row", ErrDeliveryOvertaken)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("save the retry of event %s: %w", eventID, err)
	}
	return nil
}

// LastDelivery returns when a run last reached its end for the subscriber, or
// nil when none has.
func LastDelivery(ctx context.Context, pool *pgxpool.Pool, subscriber string) (*time.Time, error) {
	var at *time.Time
	err := pool.QueryRow(ctx, `SELECT last_finished_at FROM event_subscriptions WHERE subscriber = $1`, subscriber).Scan(&at)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("read when events were last delivered to %s: %w", subscriber, err)
	}
	if at != nil {
		utc := at.UTC()
		at = &utc
	}
	return at, nil
}

// finish records that a run reached its end.
func (s *deliveryState) finish(ctx context.Context, subscriber string) error {
	err := s.execReadCommitted(ctx, `UPDATE event_subscriptions SET last_finished_at = clock_timestamp() WHERE subscriber = $1`, subscriber)
	if err != nil {
		return fmt.Errorf("save the time the run finished: %w", err)
	}
	return nil
}
