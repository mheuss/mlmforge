package platform

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// eventSelectColumns is the SELECT column list for events queries.
// Order must match the scanEvents Scan call.
const eventSelectColumns = `global_position, id, stream, type, version, payload, metadata, timestamp`

const readStreamSQL = `SELECT ` + eventSelectColumns + ` FROM events WHERE stream = $1 AND version >= $2 ORDER BY version`
const readStreamLimitSQL = readStreamSQL + ` LIMIT $3`
const readLastEventSQL = `SELECT ` + eventSelectColumns + ` FROM events WHERE stream = $1 ORDER BY version DESC LIMIT 1`
const readEventSQL = `SELECT ` + eventSelectColumns + ` FROM events WHERE id = $1`
const readCategorySQL = `SELECT ` + eventSelectColumns + ` FROM events WHERE split_part(stream, '-', 1) = $1 AND global_position > $2 ORDER BY global_position`
const readCategoryLimitSQL = readCategorySQL + ` LIMIT $3`
const readRangeSQL = `SELECT ` + eventSelectColumns + ` FROM events WHERE split_part(stream, '-', 1) = ANY($1) AND global_position > $2 AND global_position <= $3 ORDER BY global_position`
const readRangeLimitSQL = readRangeSQL + ` LIMIT $4`
const highestPositionSQL = `SELECT COALESCE(MAX(global_position), 0) FROM events`
const streamVersionSQL = `SELECT COALESCE(MAX(version), 0) FROM events WHERE stream = $1`

// claimSQL takes a claim key for a stream and returns the stream that holds it.
// The update changes nothing. It is there so RETURNING gives the row when the key is already held.
const claimSQL = `INSERT INTO event_claims (claim_key, stream) VALUES ($1, $2)
	ON CONFLICT (claim_key) DO UPDATE SET stream = event_claims.stream RETURNING stream`

// streamVersionReadTimeout bounds the version read after a lost insert.
const streamVersionReadTimeout = 5 * time.Second

// appendLockTimeout is Postgres setting text. It limits the exclusive wait for
// the append lock and the exclusive holder's idle time.
const appendLockTimeout = "2s"

// Compile-time check: PostgresEventStore implements EventStore.
var _ EventStore = (*PostgresEventStore)(nil)

// Compile-time check: PostgresEventStore implements DeliverySource.
var _ DeliverySource = (*PostgresEventStore)(nil)

// PostgresEventStore is an EventStore backed by PostgreSQL.
// Events are stored in a single table with JSONB payloads.
type PostgresEventStore struct {
	postgresStreamReader
	pool *pgxpool.Pool
}

// NewPostgresEventStore creates a PostgreSQL-backed event store.
func NewPostgresEventStore(pool *pgxpool.Pool) *PostgresEventStore {
	return &PostgresEventStore{postgresStreamReader: postgresStreamReader{db: pool}, pool: pool}
}

// uniqueViolation is the SQLSTATE of a duplicate value in a unique index.
const uniqueViolation = "23505"

// streamVersionTakenError reports an insert at a stream version that is already taken.
type streamVersionTakenError struct {
	version int64
}

// Error names the version the insert found taken.
func (e *streamVersionTakenError) Error() string {
	return fmt.Sprintf("the insert at version %d hit the stream-version constraint", e.version)
}

// Append writes events to a stream atomically with optimistic concurrency.
func (s *PostgresEventStore) Append(ctx context.Context, stream string, expectedVersion int64, events []NewEvent) error {
	if err := ValidateStreamName(stream); err != nil {
		return err
	}
	if len(events) == 0 {
		return ErrEmptyAppend
	}
	for i, e := range events {
		if err := ValidateNewEvent(e, i); err != nil {
			return err
		}
	}
	claim, err := claimKeyOf(events)
	if err != nil {
		return err
	}

	for {
		err := s.appendOnce(ctx, stream, expectedVersion, claim, events)
		var taken *streamVersionTakenError
		if !errors.As(err, &taken) {
			return err
		}
		if expectedVersion >= 0 {
			return s.versionConflict(ctx, stream, expectedVersion, taken.version)
		}
	}
}

// appendOnce runs one append attempt in its own transaction.
func (s *PostgresEventStore) appendOnce(ctx context.Context, stream string, expectedVersion int64, claim string, events []NewEvent) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Lock before the version read. A version read first would be stale after the wait.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared($1, 0)`, AppendLockNamespace); err != nil {
		return fmt.Errorf("take the shared append lock: %w", err)
	}

	// Query current stream version once. Used for concurrency check (when
	// expectedVersion >= 0) and as the base for version numbering (when < 0).
	var currentVersion int64
	err = tx.QueryRow(ctx, streamVersionSQL, stream).Scan(&currentVersion)
	if err != nil {
		return err
	}

	if expectedVersion >= 0 && currentVersion != expectedVersion {
		return &ConcurrencyError{
			Stream:          stream,
			ExpectedVersion: expectedVersion,
			ActualVersion:   currentVersion,
		}
	}

	// Claim before the inserts. An append that waits for a claim then holds no
	// row that another append can wait for.
	if claim != "" {
		var holder string
		if err := tx.QueryRow(ctx, claimSQL, claim, stream).Scan(&holder); err != nil {
			return fmt.Errorf("take claim key %q for stream %q: %w", claim, stream, err)
		}
		if holder != stream {
			return &ClaimTakenError{Key: claim, Stream: holder}
		}
	}

	// When skipping version check, base versions on the current max.
	startVersion := expectedVersion
	if expectedVersion < 0 {
		startVersion = currentVersion
	}

	batch := &pgx.Batch{}
	for i, ne := range events {
		version := startVersion + int64(i) + 1
		batch.Queue(
			`INSERT INTO events (id, stream, type, version, payload, metadata)
			 VALUES ($1, $2, $3, $4, $5, $6)`,
			ne.ID, stream, ne.Type, version, ne.Payload, ne.Metadata,
		)
	}

	br := tx.SendBatch(ctx, batch)
	for i, ne := range events {
		_, err := br.Exec()
		if err != nil {
			_ = br.Close()
			var pgErr *pgconn.PgError
			// An index can also name its constraint when it refuses a value that is too large.
			if errors.As(err, &pgErr) && pgErr.Code == uniqueViolation {
				switch pgErr.ConstraintName {
				case "events_stream_version_key":
					return &streamVersionTakenError{version: startVersion + int64(i) + 1}
				case "events_id_key":
					return &DuplicateEventIDError{Index: i, EventID: ne.ID}
				}
			}
			return err
		}
	}
	if err := br.Close(); err != nil {
		return err
	}

	return tx.Commit(ctx)
}

// versionConflict builds the error for an append whose insert lost the stream-version race.
func (s *PostgresEventStore) versionConflict(ctx context.Context, stream string, expectedVersion, taken int64) error {
	// The insert's refusal is already known, so this read must not end with the caller's context.
	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), streamVersionReadTimeout)
	defer cancel()
	var actual int64
	if err := s.pool.QueryRow(readCtx, streamVersionSQL, stream).Scan(&actual); err != nil {
		return fmt.Errorf("append to stream %q at expected version %d: the insert at version %d hit the stream-version constraint, and reading the stream's version afterward failed: %w",
			stream, expectedVersion, taken, err)
	}
	return &ConcurrencyError{Stream: stream, ExpectedVersion: expectedVersion, ActualVersion: actual}
}

// rowQuerier runs one query. A pool and a transaction are both one.
type rowQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// postgresStreamReader reads streams through db.
type postgresStreamReader struct {
	db rowQuerier
}

// NewTxStreamReader returns a reader that reads streams inside tx.
func NewTxStreamReader(tx pgx.Tx) StreamReader {
	return postgresStreamReader{db: tx}
}

// ReadStream returns events from a single stream starting at fromVersion.
// Pass limit=0 to read all matching events.
func (r postgresStreamReader) ReadStream(ctx context.Context, stream string, fromVersion int64, limit int64) ([]Event, error) {
	if err := ValidateStreamName(stream); err != nil {
		return nil, err
	}

	if fromVersion < 1 {
		fromVersion = 1
	}

	var (
		rows pgx.Rows
		err  error
	)
	if limit > 0 {
		rows, err = r.db.Query(ctx, readStreamLimitSQL, stream, fromVersion, limit)
	} else {
		rows, err = r.db.Query(ctx, readStreamSQL, stream, fromVersion)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	return scanEvents(rows)
}

// ReadLastEvent returns the stream's last event, or nil for an empty stream.
func (r postgresStreamReader) ReadLastEvent(ctx context.Context, stream string) (*Event, error) {
	if err := ValidateStreamName(stream); err != nil {
		return nil, err
	}

	rows, err := r.db.Query(ctx, readLastEventSQL, stream)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	events, err := scanEvents(rows)
	if err != nil {
		return nil, err
	}
	if len(events) == 0 {
		return nil, nil
	}
	return &events[0], nil
}

// ReadEvent returns the event with an ID, or nil when no event has that ID.
func (s *PostgresEventStore) ReadEvent(ctx context.Context, id string) (*Event, error) {
	canonical, err := canonicalEventID(id)
	if err != nil {
		return nil, err
	}

	rows, err := s.pool.Query(ctx, readEventSQL, canonical)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	events, err := scanEvents(rows)
	if err != nil {
		return nil, err
	}
	if len(events) == 0 {
		return nil, nil
	}
	return &events[0], nil
}

// ReadCategory returns events across streams matching a category prefix.
// Pass limit=0 to read all matching events.
func (s *PostgresEventStore) ReadCategory(ctx context.Context, category string, afterPosition int64, limit int64) ([]Event, error) {
	if err := validateCategory(category); err != nil {
		return nil, err
	}
	var (
		rows pgx.Rows
		err  error
	)
	if limit > 0 {
		rows, err = s.pool.Query(ctx, readCategoryLimitSQL, category, afterPosition, limit)
	} else {
		rows, err = s.pool.Query(ctx, readCategorySQL, category, afterPosition)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	return scanEvents(rows)
}

// SafePosition returns the highest global position once every open append has finished.
func (s *PostgresEventStore) SafePosition(ctx context.Context) (int64, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockOutAppends(ctx, tx); err != nil {
		return 0, err
	}
	// Its own statement. Read in the lock's statement, the snapshot would
	// predate the wait and miss an append that finished during it.
	var position int64
	if err := tx.QueryRow(ctx, highestPositionSQL).Scan(&position); err != nil {
		return 0, fmt.Errorf("read the highest position: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit after reading the highest position: %w", err)
	}
	return position, nil
}

// lockOutAppends takes the append lock exclusively until tx ends.
func lockOutAppends(ctx context.Context, tx pgx.Tx) error {
	// Without the idle limit, a client that stalls after the lock is granted
	// keeps it until its connection dies.
	_, err := tx.Exec(ctx,
		`SELECT set_config('lock_timeout', $1, true), set_config('idle_in_transaction_session_timeout', $1, true)`,
		appendLockTimeout)
	if err != nil {
		return fmt.Errorf("limit the wait for the append lock to %s: %w", appendLockTimeout, err)
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, 0)`, AppendLockNamespace); err != nil {
		return fmt.Errorf("take the append lock with lock_timeout %s: %w", appendLockTimeout, err)
	}
	return nil
}

// ReadRange returns events in any of categories, in a range of global positions.
// Pass limit=0 to read all matching events.
func (s *PostgresEventStore) ReadRange(ctx context.Context, categories []string, after, upTo, limit int64) ([]Event, error) {
	for _, category := range categories {
		if err := validateCategory(category); err != nil {
			return nil, err
		}
	}
	var (
		rows pgx.Rows
		err  error
	)
	if limit > 0 {
		rows, err = s.pool.Query(ctx, readRangeLimitSQL, categories, after, upTo, limit)
	} else {
		rows, err = s.pool.Query(ctx, readRangeSQL, categories, after, upTo)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	return scanEvents(rows)
}

// scanEvents reads all rows into a slice of Event.
func scanEvents(rows pgx.Rows) ([]Event, error) {
	var events []Event
	for rows.Next() {
		var e Event
		err := rows.Scan(
			&e.GlobalPosition, &e.ID, &e.Stream, &e.Type,
			&e.Version, &e.Payload, &e.Metadata, &e.Timestamp,
		)
		if err != nil {
			return nil, err
		}
		events = append(events, e)
	}
	return events, rows.Err()
}
