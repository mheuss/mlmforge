package networkengine

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Compile-time check.
var _ SnapshotStore = (*PostgresSnapshotStore)(nil)

// PostgresSnapshotStore is a SnapshotStore backed by PostgreSQL.
type PostgresSnapshotStore struct {
	pool *pgxpool.Pool
}

func NewPostgresSnapshotStore(pool *pgxpool.Pool) *PostgresSnapshotStore {
	return &PostgresSnapshotStore{pool: pool}
}

// The WHERE clause is what keeps a put from lowering the version.
const putSnapshotSQL = `INSERT INTO tree_snapshots (tree_id, version, format, tree_type, data) VALUES ($1, $2, $3, $4, $5)
		 ON CONFLICT (tree_id) DO UPDATE
		    SET version = excluded.version, format = excluded.format, tree_type = excluded.tree_type,
		        data = excluded.data, taken_at = now()
		  WHERE excluded.version > tree_snapshots.version`

func (s *PostgresSnapshotStore) Get(ctx context.Context, treeID string) (Snapshot, bool, error) {
	snap := Snapshot{TreeID: treeID}
	err := s.pool.QueryRow(ctx, `SELECT version, format, tree_type, data FROM tree_snapshots WHERE tree_id = $1`, treeID).
		Scan(&snap.Version, &snap.Format, &snap.TreeType, &snap.Data)
	if errors.Is(err, pgx.ErrNoRows) {
		return Snapshot{}, false, nil
	}
	if err != nil {
		return Snapshot{}, false, err
	}
	return snap, true, nil
}

func (s *PostgresSnapshotStore) Put(ctx context.Context, snap Snapshot) (bool, error) {
	tag, err := s.pool.Exec(ctx, putSnapshotSQL, snap.TreeID, snap.Version, snap.Format, snap.TreeType, snap.Data)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func (s *PostgresSnapshotStore) Delete(ctx context.Context, treeID string, version int64) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM tree_snapshots WHERE tree_id = $1 AND version = $2`, treeID, version)
	return err
}

const recordAttemptSQL = `INSERT INTO tree_snapshot_attempts (tree_id, version, stored, observed) VALUES ($1, $2, $3, $4)
		 ON CONFLICT (tree_id) DO UPDATE
		    SET version = excluded.version, stored = excluded.stored,
		        observed = excluded.observed, attempted_at = now()
		  WHERE excluded.version >= tree_snapshot_attempts.version
		     OR (tree_snapshot_attempts.stored AND NOT excluded.stored)`

func (s *PostgresSnapshotStore) LastAttempt(ctx context.Context, treeID string) (SnapshotAttempt, bool, error) {
	a := SnapshotAttempt{TreeID: treeID}
	err := s.pool.QueryRow(ctx, `SELECT version, stored, observed FROM tree_snapshot_attempts WHERE tree_id = $1`, treeID).
		Scan(&a.Version, &a.Stored, &a.Observed)
	if errors.Is(err, pgx.ErrNoRows) {
		return SnapshotAttempt{}, false, nil
	}
	if err != nil {
		return SnapshotAttempt{}, false, err
	}
	return a, true, nil
}

func (s *PostgresSnapshotStore) RecordAttempt(ctx context.Context, a SnapshotAttempt) error {
	_, err := s.pool.Exec(ctx, recordAttemptSQL, a.TreeID, a.Version, a.Stored, a.Observed)
	return err
}
