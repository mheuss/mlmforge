package platform

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// deliveryLockApplicationName names the lock connection in pg_stat_activity.
const deliveryLockApplicationName = "mlmforge-delivery-lock"

// deliveryUnlockTimeout bounds the unlock call, and separately the close.
const deliveryUnlockTimeout = 5 * time.Second

// deliveryLockKey derives the second advisory lock key from a subscriber name.
//
// Two binaries that derive different keys for one subscriber do not exclude
// each other, so this function must not change.
func deliveryLockKey(subscriber string) int32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(subscriber))
	return int32(h.Sum32())
}

// tryDeliveryLock tries once for the subscriber's session lock, on a connection
// of its own. release is nil unless the lock was granted.
func tryDeliveryLock(ctx context.Context, dbURL, subscriber string) (release func() error, granted bool, err error) {
	// The pool parser strips pool-only settings, which Postgres rejects on a
	// plain connection.
	cfg, err := pgxpool.ParseConfig(dbURL)
	if err != nil {
		return nil, false, fmt.Errorf("parse the database URL for the subscriber lock: %w", PgxConnStringError(err))
	}
	cfg.ConnConfig.RuntimeParams["application_name"] = deliveryLockApplicationName
	// This session sits idle while it holds the lock, and ending it drops the lock.
	cfg.ConnConfig.RuntimeParams["idle_session_timeout"] = "0"
	var conn *pgx.Conn
	err = TimeConnect(ctx, dbURL, func() error {
		var connErr error
		conn, connErr = pgx.ConnectConfig(ctx, cfg.ConnConfig)
		return connErr
	})
	if err != nil {
		return nil, false, fmt.Errorf("open the subscriber lock connection: %w", err)
	}
	key := deliveryLockKey(subscriber)
	err = conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1, $2)", DeliveryLockNamespace, key).Scan(&granted)
	if err != nil {
		_ = closeDeliveryLockConn(conn)
		return nil, false, fmt.Errorf("take the subscriber lock: %w", err)
	}
	if !granted {
		_ = closeDeliveryLockConn(conn)
		return nil, false, nil
	}
	return func() error { return releaseDeliveryLock(conn, key) }, true, nil
}

// releaseDeliveryLock unlocks key and closes conn.
func releaseDeliveryLock(conn *pgx.Conn, key int32) error {
	ctx, cancel := context.WithTimeout(context.Background(), deliveryUnlockTimeout)
	defer cancel()
	// Unlocked before the close. The server can hold the session open for a
	// moment after the client closes.
	var released bool
	unlockErr := conn.QueryRow(ctx, "SELECT pg_advisory_unlock($1, $2)", DeliveryLockNamespace, key).Scan(&released)
	if unlockErr == nil && !released {
		unlockErr = errors.New("pg_advisory_unlock returned false")
	}
	if unlockErr != nil {
		unlockErr = fmt.Errorf("unlock the subscriber lock: %w", unlockErr)
	}
	return errors.Join(unlockErr, closeDeliveryLockConn(conn))
}

// closeDeliveryLockConn closes conn.
func closeDeliveryLockConn(conn *pgx.Conn) error {
	ctx, cancel := context.WithTimeout(context.Background(), deliveryUnlockTimeout)
	defer cancel()
	if err := conn.Close(ctx); err != nil {
		return fmt.Errorf("close the subscriber lock connection: %w", err)
	}
	return nil
}
