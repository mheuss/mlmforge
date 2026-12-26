package networkengine

import (
	"context"
	"fmt"
	"hash/fnv"

	"github.com/jackc/pgx/v5"
)

// periodLockKey derives the second advisory lock key from a period ID.
//
// Two binaries that derive different keys for one period do not exclude each
// other, so this function must not change.
func periodLockKey(periodID string) int32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(periodID))
	return int32(h.Sum32())
}

// lockPeriod waits for the period's lock in namespace. tx holds it until tx ends.
func lockPeriod(ctx context.Context, tx pgx.Tx, namespace int32, periodID string) error {
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1, $2)", namespace, periodLockKey(periodID)); err != nil {
		return fmt.Errorf("lock period %q: %w", periodID, err)
	}
	return nil
}
