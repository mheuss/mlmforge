package networkengine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Compile-time check.
var _ StreamlineStore = (*PostgresStreamlineStore)(nil)

// PostgresStreamlineStore is a StreamlineStore backed by PostgreSQL.
type PostgresStreamlineStore struct {
	pool *pgxpool.Pool
}

func NewPostgresStreamlineStore(pool *pgxpool.Pool) *PostgresStreamlineStore {
	return &PostgresStreamlineStore{pool: pool}
}

func (s *PostgresStreamlineStore) ProjectedVersion(ctx context.Context, structureID string) (int64, bool, error) {
	var version int64
	err := s.pool.QueryRow(ctx, `SELECT projected_version FROM streamlines WHERE structure_id = $1`, structureID).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	return version, err == nil, err
}

func (s *PostgresStreamlineStore) CountMembers(ctx context.Context, structureID string) (int, error) {
	var count int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM streamline_members WHERE structure_id = $1 AND left_version IS NULL`, structureID).Scan(&count)
	return count, err
}

const (
	streamlineRowSQL = `SELECT projected_version, assignment_mode, enrollment_stream_choice, freeze_on_demotion, next_stream_id
		 FROM streamlines WHERE structure_id = $1`
	openStreamRowsSQL = `SELECT stream_id, owner_id::text, frozen, created_at FROM streamline_streams
		 WHERE structure_id = $1 AND closed_version IS NULL ORDER BY stream_id`
	activeSeatsSQL = `SELECT stream_id, user_id::text, enrolled_at FROM streamline_seats
		 WHERE structure_id = $1 AND left_version IS NULL ORDER BY stream_id, seated_version, seated_step`
	activeMembersSQL = `SELECT user_id::text, sponsor_id::text FROM streamline_members
		 WHERE structure_id = $1 AND left_version IS NULL ORDER BY streamline_members.user_id`
)

func (s *PostgresStreamlineStore) ProjectedRows(ctx context.Context, structureID string) (int64, *StreamlineRows, error) {
	// One snapshot for every read. A projection committing between two separate
	// reads would pair an old version with newer rows.
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	version, rows, err := readStreamlineRows(ctx, tx, structureID)
	if err != nil || rows == nil {
		return 0, nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, nil, err
	}
	return version, rows, nil
}

// readStreamlineRows reads the streamline's projected version and rows. rows is
// nil when it has no streamlines row.
func readStreamlineRows(ctx context.Context, tx pgx.Tx, structureID string) (int64, *StreamlineRows, error) {
	var version int64
	var rows StreamlineRows
	err := tx.QueryRow(ctx, streamlineRowSQL, structureID).Scan(&version, &rows.Settings.AssignmentMode,
		&rows.Settings.EnrollmentStreamChoice, &rows.Settings.FreezeOnDemotion, &rows.NextStreamID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil, nil
	}
	if err != nil {
		return 0, nil, err
	}
	if rows.Streams, err = readStreams(ctx, tx, structureID); err != nil {
		return 0, nil, err
	}
	members, err := tx.Query(ctx, activeMembersSQL, structureID)
	if err != nil {
		return 0, nil, err
	}
	if rows.Members, err = pgx.CollectRows(members, pgx.RowToStructByPos[StreamlineMember]); err != nil {
		return 0, nil, err
	}
	return version, &rows, nil
}

// readStreams reads the open streams and the people seated in them.
func readStreams(ctx context.Context, tx pgx.Tx, structureID string) ([]StreamState, error) {
	open, err := tx.Query(ctx, openStreamRowsSQL, structureID)
	if err != nil {
		return nil, err
	}
	streams, err := pgx.CollectRows(open, func(row pgx.CollectableRow) (StreamState, error) {
		var stream StreamState
		var createdAt time.Time
		err := row.Scan(&stream.ID, &stream.OwnerID, &stream.Frozen, &createdAt)
		stream.CreatedAt = createdAt.Unix()
		return stream, err
	})
	if err != nil {
		return nil, err
	}
	seats, err := tx.Query(ctx, activeSeatsSQL, structureID)
	if err != nil {
		return nil, err
	}
	var streamID uint32
	var userID string
	var enrolledAt time.Time
	next := 0
	_, err = pgx.ForEachRow(seats, []any{&streamID, &userID, &enrolledAt}, func() error {
		for next < len(streams) && streams[next].ID < streamID {
			next++
		}
		if next == len(streams) || streams[next].ID != streamID {
			return &storedRowsError{fmt.Errorf("%s has an active seat in stream %d of streamline %s, and no open stream has that ID", userID, streamID, structureID)}
		}
		streams[next].People = append(streams[next].People, StreamPerson{UserID: userID, EnrolledAt: enrolledAt.Unix()})
		return nil
	})
	return streams, err
}

func (s *PostgresStreamlineStore) ProjectCreated(ctx context.Context, structureID string, settings StreamlineSettings, createdAt time.Time) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO streamlines
		 (structure_id, assignment_mode, enrollment_stream_choice, freeze_on_demotion, next_stream_id, projected_version, created_at)
		 VALUES ($1, $2, $3, $4, 1, 1, $5) ON CONFLICT (structure_id) DO NOTHING`,
		structureID, settings.AssignmentMode, settings.EnrollmentStreamChoice, settings.FreezeOnDemotion, createdAt)
	return err
}

func (s *PostgresStreamlineStore) ProjectChange(ctx context.Context, structureID string, steps []StreamStep, eventVersion int64) error {
	return s.project(ctx, structureID, eventVersion-1, eventVersion, func(tx pgx.Tx) error {
		return projectSteps(ctx, tx, structureID, steps, eventVersion)
	})
}

// projectSteps stores what the steps of the event at eventVersion do.
func projectSteps(ctx context.Context, tx pgx.Tx, structureID string, steps []StreamStep, eventVersion int64) error {
	for i, step := range steps {
		p := stepProjection{tx: tx, structureID: structureID, version: eventVersion, index: i}
		if err := p.project(ctx, step); err != nil {
			return fmt.Errorf("project step %d (%s) of the event at version %d in streamline %s: %w", i, step.Kind, eventVersion, structureID, err)
		}
	}
	return nil
}

func (s *PostgresStreamlineStore) ProjectRejection(ctx context.Context, structureID string, eventVersion int64) error {
	// Skips the rejected event's version, which is expected to have no rows.
	return s.project(ctx, structureID, eventVersion-2, eventVersion, func(pgx.Tx) error { return nil })
}

// project runs write in one transaction that moves the projected version from
// from to eventVersion. It changes nothing when eventVersion is already projected.
func (s *PostgresStreamlineStore) project(ctx context.Context, structureID string, from, eventVersion int64, write func(pgx.Tx) error) error {
	if eventVersion < 1 {
		return fmt.Errorf("streamline %s was given event version %d, below 1; nothing was written", structureID, eventVersion)
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var projected int64
	err = tx.QueryRow(ctx, `SELECT projected_version FROM streamlines WHERE structure_id = $1 FOR UPDATE`, structureID).Scan(&projected)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("streamline %s has no streamlines row; the event at version %d was not projected", structureID, eventVersion)
	}
	if err != nil {
		return err
	}
	if projected >= eventVersion {
		return nil
	}
	if projected != from {
		return fmt.Errorf("streamline %s has projected version %d, not %d; the event at version %d was not projected",
			structureID, projected, from, eventVersion)
	}
	if err := write(tx); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE streamlines SET projected_version = $2 WHERE structure_id = $1`, structureID, eventVersion); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// stepProjection stores one step of the event at version. index is the step's
// place in the event.
type stepProjection struct {
	tx          pgx.Tx
	structureID string
	version     int64
	index       int
}

const (
	// A person can join, leave and join again in one event. The second join takes over
	// the row the first one wrote.
	addMemberSQL = `INSERT INTO streamline_members AS m (structure_id, user_id, joined_version, sponsor_id, joined_at)
		 VALUES ($1, $2, $3, $4, $5)
		 ON CONFLICT (structure_id, user_id, joined_version) DO UPDATE
		    SET sponsor_id = excluded.sponsor_id, joined_at = excluded.joined_at, left_version = NULL
		  WHERE m.left_version IS NOT NULL`
	isMemberSQL = `SELECT EXISTS (SELECT 1 FROM streamline_members
		 WHERE structure_id = $1 AND user_id = $2 AND left_version IS NULL)`
	openStreamsSQL = `INSERT INTO streamline_streams (structure_id, stream_id, owner_id, frozen, created_at, opened_version)
		 SELECT $1, id, $4, false, $5, $6 FROM generate_series($2::bigint, $2::bigint + $3::bigint - 1) AS id`
	seatOwnerSQL = `INSERT INTO streamline_seats (structure_id, stream_id, seated_version, seated_step, user_id, enrolled_at)
		 SELECT $1, id, $6, $7, $4, $5 FROM generate_series($2::bigint, $2::bigint + $3::bigint - 1) AS id`
	seatSQL = `INSERT INTO streamline_seats (structure_id, stream_id, seated_version, seated_step, user_id, enrolled_at)
		 VALUES ($1, $2, $3, $4, $5, $6)`
	leaveSeatsSQL = `UPDATE streamline_seats SET left_version = $3
		 WHERE structure_id = $1 AND user_id = $2 AND left_version IS NULL`
	leaveMemberSQL = `UPDATE streamline_members SET left_version = $3
		 WHERE structure_id = $1 AND user_id = $2 AND left_version IS NULL`
	setSponsorSQL = `UPDATE streamline_members SET sponsor_id = $3
		 WHERE structure_id = $1 AND user_id = ANY($2::text[]::uuid[]) AND left_version IS NULL`
	setOwnerSQL = `UPDATE streamline_streams SET owner_id = $3
		 WHERE structure_id = $1 AND stream_id = ANY($2::bigint[]) AND closed_version IS NULL`
	setFrozenSQL = `UPDATE streamline_streams SET frozen = $3
		 WHERE structure_id = $1 AND stream_id = ANY($2::bigint[]) AND closed_version IS NULL`
	closeStreamsSQL = `UPDATE streamline_streams SET closed_version = $3
		 WHERE structure_id = $1 AND stream_id = ANY($2::bigint[]) AND closed_version IS NULL`
)

func (p stepProjection) project(ctx context.Context, step StreamStep) error {
	switch step.Kind {
	case StreamStepOpenStreams:
		return p.openStreams(ctx, step)
	case StreamStepJoin:
		at := time.Unix(step.EnrolledAt, 0).UTC()
		if err := p.exec(ctx, "streamline_seats", 1, seatSQL, p.structureID, step.StreamID, p.version, p.index, step.UserID, at); err != nil {
			return err
		}
		return p.exec(ctx, "streamline_members", 1, addMemberSQL, p.structureID, step.UserID, p.version, step.SponsorID, at)
	case StreamStepLeave:
		tag, err := p.tx.Exec(ctx, leaveSeatsSQL, p.structureID, step.UserID, p.version)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("%s has no active seat", step.UserID)
		}
		return p.exec(ctx, "streamline_members", 1, leaveMemberSQL, p.structureID, step.UserID, p.version)
	case StreamStepSetSponsor:
		return p.exec(ctx, "streamline_members", len(step.UserIDs), setSponsorSQL, p.structureID, step.UserIDs, step.SponsorID)
	case StreamStepSetOwner:
		return p.exec(ctx, "streamline_streams", len(step.StreamIDs), setOwnerSQL, p.structureID, step.StreamIDs, step.OwnerID)
	case StreamStepFreeze, StreamStepUnfreeze:
		return p.exec(ctx, "streamline_streams", len(step.StreamIDs), setFrozenSQL, p.structureID, step.StreamIDs, step.Kind == StreamStepFreeze)
	case StreamStepCloseStreams:
		return p.exec(ctx, "streamline_streams", len(step.StreamIDs), closeStreamsSQL, p.structureID, step.StreamIDs, p.version)
	default:
		return fmt.Errorf("the store has no rows for step kind %q", step.Kind)
	}
}

// openStreams stores new streams with their owner seated in each.
func (p stepProjection) openStreams(ctx context.Context, step StreamStep) error {
	at, count := time.Unix(step.CreatedAt, 0).UTC(), int(step.Count)
	if err := p.exec(ctx, "streamline_streams", count, openStreamsSQL, p.structureID, step.FirstStreamID, step.Count, step.OwnerID, at, p.version); err != nil {
		return err
	}
	if err := p.exec(ctx, "streamline_seats", count, seatOwnerSQL, p.structureID, step.FirstStreamID, step.Count, step.OwnerID, at, p.version, p.index); err != nil {
		return err
	}
	var member bool
	if err := p.tx.QueryRow(ctx, isMemberSQL, p.structureID, step.OwnerID).Scan(&member); err != nil {
		return err
	}
	if !member {
		if err := p.exec(ctx, "streamline_members", 1, addMemberSQL, p.structureID, step.OwnerID, p.version, nil, at); err != nil {
			return err
		}
	}
	return p.exec(ctx, "streamlines", 1, `UPDATE streamlines SET next_stream_id = $2::bigint + $3::bigint WHERE structure_id = $1`,
		p.structureID, step.FirstStreamID, step.Count)
}

// exec runs one statement on table, and refuses it when it changed another number of rows than want.
func (p stepProjection) exec(ctx context.Context, table string, want int, sql string, args ...any) error {
	tag, err := p.tx.Exec(ctx, sql, args...)
	if err != nil {
		return err
	}
	if changed := tag.RowsAffected(); changed != int64(want) {
		return fmt.Errorf("a statement changed %d %s rows, not %d", changed, table, want)
	}
	return nil
}
