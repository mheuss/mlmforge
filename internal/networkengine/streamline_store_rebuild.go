package networkengine

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mlmforge/mlmforge/internal/platform"
)

// startRebuildSQL locks the streamline's row, adding it when there is none, and
// resets it.
const startRebuildSQL = `INSERT INTO streamlines
		 (structure_id, assignment_mode, enrollment_stream_choice, freeze_on_demotion, next_stream_id, projected_version, created_at)
		 VALUES ($1, $2, $3, $4, 1, $6, $5)
		 ON CONFLICT (structure_id) DO UPDATE
		    SET assignment_mode = excluded.assignment_mode, enrollment_stream_choice = excluded.enrollment_stream_choice,
		        freeze_on_demotion = excluded.freeze_on_demotion, next_stream_id = excluded.next_stream_id,
		        projected_version = excluded.projected_version, created_at = excluded.created_at`

// streamlineTable is one table that holds a streamline's rows. key names the
// columns that tell those rows apart.
type streamlineTable struct{ name, key string }

var (
	streamlineRow        = streamlineTable{"streamlines", "structure_id"}
	streamlineRowsTables = []streamlineTable{
		{"streamline_streams", "stream_id"},
		{"streamline_seats", "stream_id, seated_version, seated_step"},
		{"streamline_members", "user_id, joined_version"},
	}
)

// read returns the streamline's rows in key order. suffix ends the statement.
func (t streamlineTable) read(ctx context.Context, tx pgx.Tx, structureID, suffix string) ([]keyedRow, error) {
	rows, err := tx.Query(ctx, fmt.Sprintf(`SELECT concat_ws('/', %[2]s), row_to_json(t)::text FROM %[1]s AS t
		 WHERE structure_id = $1 ORDER BY %[2]s %[3]s`, t.name, t.key, suffix), structureID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[keyedRow])
}

func (s *PostgresStreamlineStore) RebuildRows(ctx context.Context, r StreamlineRebuild) (bool, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	stored := map[string][]keyedRow{}
	if stored[streamlineRow.name], err = streamlineRow.read(ctx, tx, r.StructureID, "FOR UPDATE"); err != nil {
		return false, err
	}
	// Must stay before every other write and the reads below. Whoever else locks
	// the row waits from here on. The row must not be deleted and inserted, or
	// they find no row when they go on.
	if _, err := tx.Exec(ctx, startRebuildSQL, r.StructureID, r.Settings.AssignmentMode, r.Settings.EnrollmentStreamChoice,
		r.Settings.FreezeOnDemotion, r.CreatedAt, r.Version); err != nil {
		return false, err
	}
	for _, t := range streamlineRowsTables {
		if stored[t.name], err = t.read(ctx, tx, r.StructureID, ""); err != nil {
			return false, err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM `+t.name+` WHERE structure_id = $1`, r.StructureID); err != nil {
			return false, err
		}
	}
	if err := r.Refill(ctx, platform.NewTxStreamReader(tx), func(ctx context.Context, steps []StreamStep, eventVersion int64) error {
		return projectSteps(ctx, tx, r.StructureID, steps, eventVersion)
	}); err != nil {
		return false, err
	}
	_, rows, err := readStreamlineRows(ctx, tx, r.StructureID)
	if err != nil {
		return false, err
	}
	if err := r.Check(rows); err != nil {
		return false, err
	}
	var tables []TableDifferences
	differing := 0
	for _, t := range append([]streamlineTable{streamlineRow}, streamlineRowsTables...) {
		rebuilt, err := t.read(ctx, tx, r.StructureID, "")
		if err != nil {
			return false, err
		}
		d := compareTable(t.name, stored[t.name], rebuilt)
		tables = append(tables, d)
		differing += d.Total()
	}
	if differing == 0 {
		return false, nil
	}
	if err := r.Report(tables); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, &RebuildOutcomeUnknownError{Err: err}
	}
	return true, nil
}
