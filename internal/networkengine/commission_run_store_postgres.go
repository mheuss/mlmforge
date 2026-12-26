package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mlmforge/mlmforge/internal/config"
	"github.com/mlmforge/mlmforge/internal/dec"
	"github.com/mlmforge/mlmforge/internal/platform"
)

// Compile-time check.
var _ CommissionRunStore = (*PostgresCommissionRunStore)(nil)

// PostgresCommissionRunStore is a CommissionRunStore backed by Postgres.
type PostgresCommissionRunStore struct {
	pool *pgxpool.Pool
}

func NewPostgresCommissionRunStore(pool *pgxpool.Pool) *PostgresCommissionRunStore {
	return &PostgresCommissionRunStore{pool: pool}
}

const runColumns = `id, run_number, period_id, plan_hash, status, carry_forward,
                    started_at, completed_at, voided_at, superseded_by`

// started_at is set explicitly rather than left to the column DEFAULT. The
// default is now(), which is transaction_timestamp() — stamped at BEGIN,
// before ReplaceRun's SELECT ... FOR UPDATE can block on a held run lock.
// Measured 1.95s early behind a bulk write, which puts the replacement's
// start before its predecessor's voided_at and makes the lifecycle read
// backwards in a table that exists to be an audit record. Same reason
// completed_at and voided_at use clock_timestamp().
const insertRunSQL = `INSERT INTO commission_runs (id, period_id, plan_hash, status, started_at)
                      VALUES ($1, $2, $3, 'running', clock_timestamp())`

const getRunSQL = `SELECT ` + runColumns + ` FROM commission_runs WHERE id = $1`

const getActiveRunSQL = `SELECT ` + runColumns + `
                         FROM commission_runs
                         WHERE period_id = $1 AND status <> 'voided'`

const latestRunSQL = `SELECT ` + runColumns + `
                      FROM commission_runs
                      WHERE period_id = $1
                      ORDER BY run_number DESC LIMIT 1`

const latestRunIDSQL = `SELECT id
                        FROM commission_runs
                        WHERE period_id = $1
                        ORDER BY run_number DESC LIMIT 1`

const runOfEarlierPeriodSQL = `WITH periods AS (
                                   SELECT period_id, min(run_number) AS first_run
                                   FROM commission_runs
                                   GROUP BY period_id
                               )
                               SELECT r.id
                               FROM commission_runs r
                               JOIN periods p ON p.period_id = r.period_id
                               WHERE r.status <> 'voided'
                                 AND p.first_run < (SELECT first_run FROM periods WHERE period_id = $1)
                               ORDER BY p.first_run DESC LIMIT 1`

const runStatusSQL = `SELECT status FROM commission_runs WHERE id = $1`

const runStructuresSQL = `SELECT plan_structure_id, name, saved_structure_id, saved_kind, carried_choice, carried_not_used
                          FROM commission_run_structures
                          WHERE run_id = $1
                          ORDER BY plan_structure_id`

// The volume can hold an entry for each position, so these columns take only its
// saved structure ID.
const structureUseColumns = `s.run_id, s.plan_structure_id, s.name, s.saved_structure_id, s.saved_kind, s.carried_choice,
                             s.carried_not_used->>'saved_structure_id'`

const runUsesSQL = `SELECT ` + structureUseColumns + `
                    FROM commission_run_structures s
                    WHERE s.run_id = $1`

const structureUseSQL = runUsesSQL + ` AND s.plan_structure_id = $2`

const periodStructuresSQL = `SELECT ` + structureUseColumns + `
                             FROM commission_run_structures s
                             JOIN commission_runs r ON r.id = s.run_id
                             WHERE r.period_id = $1
                             ORDER BY r.run_number DESC`

// runReader is a pool or a transaction.
type runReader interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// CreateRun inserts a run and the structures it uses while it holds the
// period's lock.
func (s *PostgresCommissionRunStore) CreateRun(ctx context.Context, periodID string, in RunInputs) (uuid.UUID, error) {
	if err := validateRunInput(periodID, in.PlanHash); err != nil {
		return uuid.Nil, err
	}
	rows, err := runStructureRows(in)
	if err != nil {
		return uuid.Nil, err
	}
	// Under REPEATABLE READ, the read of the active run would miss a run that
	// committed while this call waited for the lock.
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return uuid.Nil, fmt.Errorf("create commission run: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	if err := lockPeriod(ctx, tx, platform.CommissionPeriodLockNamespace, periodID); err != nil {
		return uuid.Nil, fmt.Errorf("create commission run: %w", err)
	}
	active, err := optionalRun(ctx, tx, getActiveRunSQL, periodID)
	if err != nil {
		return uuid.Nil, fmt.Errorf("create commission run: read the active run: %w", err)
	}
	if active != nil {
		return uuid.Nil, &LiveRunExistsError{PeriodID: periodID, ExistingRunID: active.ID}
	}
	if err := checkLastUses(ctx, tx, "create commission run", periodID, in); err != nil {
		return uuid.Nil, err
	}
	id, err := insertRun(ctx, tx, periodID, in.PlanHash, rows)
	if err != nil {
		return uuid.Nil, fmt.Errorf("create commission run: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return uuid.Nil, fmt.Errorf("create commission run: commit: %w", err)
	}
	return id, nil
}

// checkLastUses compares in with the period's earlier runs, unless in accepts
// changes. A failed read names call. tx must hold the period's lock.
func checkLastUses(ctx context.Context, tx pgx.Tx, call, periodID string, in RunInputs) error {
	if in.AcceptChangedStructures {
		return nil
	}
	var latest uuid.UUID
	err := tx.QueryRow(ctx, latestRunIDSQL, periodID).Scan(&latest)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%s: read the latest run: %w", call, err)
	}
	uses, err := readLastUses(ctx, tx, periodID)
	if err != nil {
		return fmt.Errorf("%s: %w", call, err)
	}
	return checkSameStructures(periodID, latest, !uses.inRun(latest), uses, in.Structures.Resolved())
}

// insertRun stores a new run and the structures it uses.
func insertRun(ctx context.Context, tx pgx.Tx, periodID, planHash string, structures []RunStructure) (uuid.UUID, error) {
	id := uuid.New()
	if _, err := tx.Exec(ctx, insertRunSQL, id, periodID, planHash); err != nil {
		return uuid.Nil, fmt.Errorf("insert the run: %w", err)
	}
	rows := make([][]any, len(structures))
	for i, s := range structures {
		planID, err := planStructureUUID(s.PlanID)
		if err != nil {
			return uuid.Nil, fmt.Errorf("structure %q: %w", s.Name, err)
		}
		var choice *string
		var notUsed json.RawMessage
		if s.Carry != nil {
			text := string(s.Carry.Choice)
			choice = &text
			if notUsed, err = marshalCarried(s.Carry.NotUsed); err != nil {
				return uuid.Nil, err
			}
		}
		rows[i] = []any{id, planID, s.Name, s.SavedID, string(s.SavedKind), choice, notUsed}
	}
	columns := []string{"run_id", "plan_structure_id", "name", "saved_structure_id", "saved_kind", "carried_choice", "carried_not_used"}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"commission_run_structures"}, columns, pgx.CopyFromRows(rows)); err != nil {
		return uuid.Nil, fmt.Errorf("insert the run's structures: %w", err)
	}
	return id, nil
}

// optionalRun reads one run, or nil when the query matches none.
func optionalRun(ctx context.Context, db runReader, sql string, arg any) (*CommissionRun, error) {
	run, err := scanCommissionRun(db.QueryRow(ctx, sql, arg))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return run, err
}

// LatestRun returns the run created last for the period, or (nil, nil).
func (s *PostgresCommissionRunStore) LatestRun(ctx context.Context, periodID string) (*CommissionRun, error) {
	run, err := optionalRun(ctx, s.pool, latestRunSQL, periodID)
	if err != nil {
		return nil, fmt.Errorf("get latest commission run: %w", err)
	}
	return run, nil
}

// GetRunStructures returns what a run recorded for each plan structure.
func (s *PostgresCommissionRunStore) GetRunStructures(ctx context.Context, runID uuid.UUID) ([]RunStructure, error) {
	if _, err := s.GetRun(ctx, runID); err != nil {
		return nil, err
	}
	return readRunStructures(ctx, s.pool, runID)
}

// NameMoves finds the structure names that moved to another plan structure ID.
func (s *PostgresCommissionRunStore) NameMoves(ctx context.Context, runID uuid.UUID) (NameComparison, error) {
	var periodID string
	err := s.pool.QueryRow(ctx, runPeriodSQL, runID).Scan(&periodID)
	if errors.Is(err, pgx.ErrNoRows) {
		return NameComparison{}, &RunNotFoundError{RunID: runID}
	}
	if err != nil {
		return NameComparison{}, fmt.Errorf("get the period of commission run %s: %w", runID, err)
	}
	var before uuid.UUID
	err = s.pool.QueryRow(ctx, runOfEarlierPeriodSQL, periodID).Scan(&before)
	if errors.Is(err, pgx.ErrNoRows) {
		return NameComparison{}, nil
	}
	if err != nil {
		return NameComparison{}, fmt.Errorf("get the run to compare commission run %s with: %w", runID, err)
	}
	was, err := readStructureUses(ctx, s.pool, runUsesSQL, before)
	if err != nil {
		return NameComparison{}, fmt.Errorf("get structures of commission run %s: %w", before, err)
	}
	now, err := readStructureUses(ctx, s.pool, runUsesSQL, runID)
	if err != nil {
		return NameComparison{}, fmt.Errorf("get structures of commission run %s: %w", runID, err)
	}
	return NameComparison{ComparedWith: &before, Moves: nameMoves(was, now)}, nil
}

func readRunStructures(ctx context.Context, db runReader, runID uuid.UUID) ([]RunStructure, error) {
	rows, err := db.Query(ctx, runStructuresSQL, runID)
	if err != nil {
		return nil, fmt.Errorf("get structures of commission run %s: %w", runID, err)
	}
	structures, err := pgx.CollectRows(rows, scanRunStructure)
	if err != nil {
		return nil, fmt.Errorf("get structures of commission run %s: %w", runID, err)
	}
	return structures, nil
}

// LastUses returns the last use of each plan structure in the period's runs.
func (s *PostgresCommissionRunStore) LastUses(ctx context.Context, periodID string) (StructureUses, error) {
	return readLastUses(ctx, s.pool, periodID)
}

func readLastUses(ctx context.Context, db runReader, periodID string) (StructureUses, error) {
	rows, err := db.Query(ctx, periodStructuresSQL, periodID)
	if err != nil {
		return nil, fmt.Errorf("get structures of the commission runs of period %q: %w", periodID, err)
	}
	defer rows.Close()
	uses := StructureUses{}
	for rows.Next() {
		runID, structure, err := scanStructureUse(rows)
		if err != nil {
			return nil, fmt.Errorf("get structures of the commission runs of period %q: %w", periodID, err)
		}
		uses.addOlder(runID, structure)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get structures of the commission runs of period %q: %w", periodID, err)
	}
	return uses, nil
}

// readStructureUses reads the rows of a query for structureUseColumns.
func readStructureUses(ctx context.Context, db runReader, sql string, args ...any) ([]RunStructure, error) {
	rows, err := db.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (RunStructure, error) {
		_, structure, err := scanStructureUse(row)
		return structure, err
	})
}

// scanStructureUse reads structureUseColumns. It returns the run's ID, and a
// structure with no carried positions.
func scanStructureUse(row pgx.CollectableRow) (uuid.UUID, RunStructure, error) {
	var s RunStructure
	var runID, planID uuid.UUID
	var kind string
	var choice *string
	var volumeOn *string
	if err := row.Scan(&runID, &planID, &s.Name, &s.SavedID, &kind, &choice, &volumeOn); err != nil {
		return uuid.Nil, RunStructure{}, err
	}
	s.PlanID, s.SavedKind = config.PlanStructureID(planID.String()), SavedKind(kind)
	if choice == nil {
		return runID, s, nil
	}
	what := carryEntryLabel(s.PlanID) + " saved_structure_id"
	if volumeOn == nil {
		return uuid.Nil, RunStructure{}, fmt.Errorf("run %s: carried_not_used: %s is missing or null", runID, what)
	}
	if err := checkCarryUUID(what, *volumeOn); err != nil {
		return uuid.Nil, RunStructure{}, fmt.Errorf("run %s: carried_not_used: %w", runID, err)
	}
	s.Carry = &CarryDecision{Choice: CarryChoice(*choice), NotUsed: CarriedVolume{SavedStructureID: uuid.MustParse(*volumeOn)}}
	return runID, s, nil
}

func scanRunStructure(row pgx.CollectableRow) (RunStructure, error) {
	var s RunStructure
	var planID uuid.UUID
	var kind string
	var choice *string
	var notUsed json.RawMessage
	if err := row.Scan(&planID, &s.Name, &s.SavedID, &kind, &choice, &notUsed); err != nil {
		return RunStructure{}, err
	}
	s.PlanID, s.SavedKind = config.PlanStructureID(planID.String()), SavedKind(kind)
	if choice == nil {
		return s, nil
	}
	volume, err := parseCarriedVolume(s.PlanID, notUsed)
	if err != nil {
		return RunStructure{}, fmt.Errorf("carried_not_used: %w", err)
	}
	s.Carry = &CarryDecision{Choice: CarryChoice(*choice), NotUsed: volume}
	return s, nil
}

func (s *PostgresCommissionRunStore) GetRun(ctx context.Context, runID uuid.UUID) (*CommissionRun, error) {
	run, err := scanCommissionRun(s.pool.QueryRow(ctx, getRunSQL, runID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, &RunNotFoundError{RunID: runID}
	}
	if err != nil {
		return nil, fmt.Errorf("get commission run: %w", err)
	}
	return run, nil
}

// GetActiveRun returns (nil, nil) when the period has no non-voided run.
// The partial unique index guarantees at most one row matches.
func (s *PostgresCommissionRunStore) GetActiveRun(ctx context.Context, periodID string) (*CommissionRun, error) {
	run, err := optionalRun(ctx, s.pool, getActiveRunSQL, periodID)
	if err != nil {
		return nil, fmt.Errorf("get active commission run: %w", err)
	}
	return run, nil
}

// scanCommissionRun reads status into a plain string and converts, rather
// than scanning straight into CommissionRunStatus. No other store in this
// codebase scans a named string type, so the driver's handling of one is
// unproven here. The conversion costs nothing and removes the question.
//
// The nullable columns scan into pointer-to-pointer, which is the same shape
// qualification_history uses for its nullable rank and ordinal.
func scanCommissionRun(row pgx.Row) (*CommissionRun, error) {
	var r CommissionRun
	var status string
	err := row.Scan(&r.ID, &r.RunNumber, &r.PeriodID, &r.PlanHash, &status, &r.CarryForward,
		&r.StartedAt, &r.CompletedAt, &r.VoidedAt, &r.SupersededBy)
	if err != nil {
		return nil, err
	}
	r.Status = CommissionRunStatus(status)
	return &r, nil
}

// clock_timestamp(), not now(). now() is transaction_timestamp(), captured
// before the statement blocks on SaveResults' row lock — measured 3 seconds
// early behind a held lock, and behind a real million-row write that gap is
// the whole bulk-write duration. Nothing depends on the value, but an audit
// timestamp that predates rows written during the wait is a bad record.
const completeRunSQL = `UPDATE commission_runs
                        SET status = 'complete', completed_at = clock_timestamp(), carry_forward = $2
                        WHERE id = $1 AND status = 'running'`

// CompleteRun flips the run's visibility. The WHERE clause carries the guard,
// so a concurrent complete or void makes this a zero-row update rather than a
// lost write.
func (s *PostgresCommissionRunStore) CompleteRun(ctx context.Context, runID uuid.UUID, carryForward json.RawMessage) error {
	if len(carryForward) > 0 {
		if err := s.checkCarryForward(ctx, runID, carryForward); err != nil {
			return err
		}
	}
	// cloneRaw, not carryForward directly. pgx encodes only a nil slice as
	// SQL NULL; an empty non-nil one is sent as an empty payload and fails
	// the jsonb insert. cloneRaw collapses empty to nil, which is the
	// normalization the interface promises — nil and empty mean the same
	// thing and both read back as nil.
	tag, err := s.pool.Exec(ctx, completeRunSQL, runID, cloneRaw(carryForward))
	if err != nil {
		return fmt.Errorf("complete commission run: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return s.explainRunGuardFailure(ctx, runID)
	}
	return nil
}

// checkCarryForward refuses a run that is not running, then a carry-forward that
// the run's structures do not account for.
func (s *PostgresCommissionRunStore) checkCarryForward(ctx context.Context, runID uuid.UUID, carryForward json.RawMessage) error {
	var status string
	err := s.pool.QueryRow(ctx, runStatusSQL, runID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return &RunNotFoundError{RunID: runID}
	}
	if err != nil {
		return fmt.Errorf("complete commission run: read the run's status: %w", err)
	}
	if status := CommissionRunStatus(status); status != RunStatusRunning {
		return &RunNotRunningError{RunID: runID, Status: status}
	}
	// A run's structures never change, so they can be read outside the update.
	structures, err := readStructureUses(ctx, s.pool, runUsesSQL, runID)
	if err != nil {
		return fmt.Errorf("complete commission run: get structures of commission run %s: %w", runID, err)
	}
	return checkCarriedByRun(runID, structures, carryForward)
}

// explainRunGuardFailure turns a zero-row update into the right typed error.
// The extra read only happens on the failure path.
//
// Rows-affected alone cannot tell the two apart: an unknown run and a run in
// the wrong state both update zero rows, and the suite asserts each
// separately.
//
// The re-read races the state it is reporting on, and that is fine because
// status is monotone per id: running goes to complete or voided, complete
// goes to voided, and voided is terminal. Ids are never reused — CreateRun
// and ReplaceRun both mint a fresh one. So the read can never come back
// `running` after a genuine guard failure, which is the only self-
// contradictory answer available. The worst reachable divergence is
// reporting `voided` when the update actually lost to a `complete`, still a
// truthful RunNotRunningError. Task 8 owns VoidRun and ReplaceRun; keep
// status monotone there or this reasoning stops holding.
func (s *PostgresCommissionRunStore) explainRunGuardFailure(ctx context.Context, runID uuid.UUID) error {
	run, err := s.GetRun(ctx, runID)
	if err != nil {
		var notFound *RunNotFoundError
		if errors.As(err, &notFound) {
			return err // the caller's answer, already typed
		}
		// Any other failure loses the operation's name without this.
		return fmt.Errorf("complete commission run: reading run state after a rejected update: %w", err)
	}
	return &RunNotRunningError{RunID: runID, Status: run.Status}
}

// voidRunSQL never touches superseded_by. Only linkSupersededBySQL does, and
// only from inside ReplaceRun's transaction, where the old run's row is
// locked and its period_id has been read. Keeping the link out of the general
// void path is what makes the same-period rule enforceable in one place.
//
// clock_timestamp() for the same reason as completed_at: now() is the
// transaction timestamp, taken before this statement can block on a
// concurrent SaveResults holding the run's row lock.
const voidRunSQL = `UPDATE commission_runs
                    SET status = 'voided', voided_at = clock_timestamp()
                    WHERE id = $1 AND status <> 'voided'`

// VoidRun marks a run voided, without a replacement. Voiding an
// already-voided run is a no-op returning nil, so a retry after an uncertain
// commit is safe. Only a missing run is an error.
func (s *PostgresCommissionRunStore) VoidRun(ctx context.Context, runID uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, voidRunSQL, runID)
	if err != nil {
		return fmt.Errorf("void commission run: %w", err)
	}
	if tag.RowsAffected() == 0 {
		// Either the run is missing or it was already voided. Only the
		// first is an error.
		if _, err := s.GetRun(ctx, runID); err != nil {
			var notFound *RunNotFoundError
			if errors.As(err, &notFound) {
				return err // the caller's answer, already typed
			}
			// Without this a transient read failure gets logged under
			// GetRun's name rather than VoidRun's.
			return fmt.Errorf("void commission run: reading run state after a no-op update: %w", err)
		}
		return nil // already voided, so the retry is a no-op
	}
	return nil
}

const runPeriodSQL = `SELECT period_id FROM commission_runs WHERE id = $1`

const linkSupersededBySQL = `UPDATE commission_runs SET superseded_by = $2 WHERE id = $1`

// ReplaceRun voids oldRunID and opens its replacement for the same period,
// in one transaction. This is ADR-013 scenario 2.
//
// The statement order is forced by two constraints pulling in opposite
// directions. The partial unique index on (period_id) WHERE status <>
// 'voided' means the replacement cannot be inserted while the old run is
// still active, so the void must come first. The superseded_by foreign key
// means the old run cannot point at the replacement before it exists, so the
// link must come last. Hence: lock, void, insert, link.
func (s *PostgresCommissionRunStore) ReplaceRun(ctx context.Context, oldRunID uuid.UUID, in RunInputs) (uuid.UUID, error) {
	// Before the transaction opens, so bad input never starts one.
	if err := validatePlanHashOnly(in.PlanHash); err != nil {
		return uuid.Nil, err
	}
	rows, err := runStructureRows(in)
	if err != nil {
		return uuid.Nil, err
	}

	// READ COMMITTED explicitly, not the session default. The loser of a
	// concurrent replace reads the old run after the winner commits and sees
	// 'voided', which is what produces *RunNotRunningError. Under REPEATABLE
	// READ the FOR UPDATE below raises 40001 instead, and the typed error the
	// interface promises turns into a generic wrapped failure.
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return uuid.Nil, fmt.Errorf("replace commission run: begin tx: %w", err)
	}
	// WithoutCancel, not ctx. On a cancelled caller context Rollback fails
	// immediately and pgx destroys the connection instead of returning it to
	// the pool — so cancellation load leaks pool capacity. No-op after Commit.
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	// 1. Lock the period, then the old run. A caller that locked them in the
	//    other order could deadlock with this one. A run's period_id never
	//    changes, so it can be read before the period is locked.
	var periodID string
	if err := tx.QueryRow(ctx, runPeriodSQL, oldRunID).Scan(&periodID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, &RunNotFoundError{RunID: oldRunID}
		}
		return uuid.Nil, fmt.Errorf("replace commission run: read the old run's period: %w", err)
	}
	if err := lockPeriod(ctx, tx, platform.CommissionPeriodLockNamespace, periodID); err != nil {
		return uuid.Nil, fmt.Errorf("replace commission run: %w", err)
	}
	var rawStatus string // plain string then convert, matching scanCommissionRun
	if err := tx.QueryRow(ctx, lockRunSQL, oldRunID).Scan(&rawStatus); err != nil {
		return uuid.Nil, fmt.Errorf("replace commission run: lock old run: %w", err)
	}
	// An allow-list, not "reject voided". Equivalent today under the status
	// CHECK, but a status added later would otherwise be silently accepted
	// and voided, contradicting this function's own contract.
	status := CommissionRunStatus(rawStatus)
	if status != RunStatusRunning && status != RunStatusComplete {
		// Allowed is set because ReplaceRun takes a complete run too. A bare
		// "not running" would send an operator looking for the wrong state.
		return uuid.Nil, &RunNotRunningError{
			RunID:   oldRunID,
			Status:  status,
			Allowed: []CommissionRunStatus{RunStatusRunning, RunStatusComplete},
		}
	}

	if err := checkLastUses(ctx, tx, "replace commission run", periodID, in); err != nil {
		return uuid.Nil, err
	}

	// 2. Void the old run. The index needs this to happen before the insert.
	//    voidRunSQL never writes superseded_by; step 4 does that.
	if _, err := tx.Exec(ctx, voidRunSQL, oldRunID); err != nil {
		return uuid.Nil, fmt.Errorf("replace commission run: void old run: %w", err)
	}

	// 3. Insert the replacement for the same period.
	newID, err := insertRun(ctx, tx, periodID, in.PlanHash, rows)
	if err != nil {
		return uuid.Nil, fmt.Errorf("replace commission run: %w", err)
	}

	// 4. Link, now that the target exists. The foreign key needs this last.
	if _, err := tx.Exec(ctx, linkSupersededBySQL, oldRunID, newID); err != nil {
		return uuid.Nil, fmt.Errorf("replace commission run: link superseded_by: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return uuid.Nil, fmt.Errorf("replace commission run: commit: %w", err)
	}
	return newID, nil
}

// copyChunkSize bounds the row count of one CopyFrom statement. It is not a
// memory control: pgx streams CopyFrom through a 64 KB pipe, so a single call
// over a million rows never buffers the batch either way.
const copyChunkSize = 50_000

const deleteStructureResultsSQL = `DELETE FROM commission_results
                                   WHERE run_id = $1 AND plan_structure_id = $2`

const lockRunSQL = `SELECT status FROM commission_runs WHERE id = $1 FOR UPDATE`

// SaveResults replaces every row for (runID, planID) inside one
// transaction. The run is locked first so it cannot complete or be voided
// while rows are landing under it.
func (s *PostgresCommissionRunStore) SaveResults(ctx context.Context, runID uuid.UUID, planID config.PlanStructureID, results []CommissionResultInput) error {
	// Validate before opening a transaction, so a malformed batch never
	// starts one. The copy source repeats the checks as a last line of
	// defense on the write path itself.
	if err := validateResultInputs(planID, results); err != nil {
		return err
	}
	id, err := planStructureUUID(planID)
	if err != nil {
		return fmt.Errorf("save commission results: %w", err)
	}
	// READ COMMITTED explicitly, for the same reason as ReplaceRun: the
	// FOR UPDATE below depends on re-reading the row after a concurrent
	// writer commits, which REPEATABLE READ turns into a 40001 instead.
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("save commission results: begin tx: %w", err)
	}
	// WithoutCancel for the same reason as ReplaceRun: a cancelled caller
	// context would make Rollback fail and cost the pool a connection.
	// No-op after Commit.
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	// Plain string then convert, matching scanCommissionRun.
	var rawStatus string
	if err := tx.QueryRow(ctx, lockRunSQL, runID).Scan(&rawStatus); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return &RunNotFoundError{RunID: runID}
		}
		return fmt.Errorf("save commission results: lock run: %w", err)
	}
	if status := CommissionRunStatus(rawStatus); status != RunStatusRunning {
		return &RunNotRunningError{RunID: runID, Status: status}
	}

	structures, err := readStructureUses(ctx, tx, structureUseSQL, runID, id)
	if err != nil {
		return fmt.Errorf("save commission results: get structure %s: %w", planID, err)
	}
	name, err := structureForResults(runID, structures, planID)
	if err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, deleteStructureResultsSQL, runID, id); err != nil {
		return fmt.Errorf("save commission results: clear prior rows: %w", err)
	}

	columns := []string{"run_id", "structure", "earner_id", "dollar_amount", "detail", "plan_structure_id"}
	for start := 0; start < len(results); start += copyChunkSize {
		end := min(start+copyChunkSize, len(results))
		src := newCommissionResultCopySource(runID, id, name, results[start:end])
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"commission_results"}, columns, src); err != nil {
			return fmt.Errorf("save commission results: copy from: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("save commission results: commit: %w", err)
	}
	return nil
}

// commissionResultCopySource is a pgx.CopyFromSource over result inputs.
// It follows qualificationHistoryCopySource, the reference adapter for bulk
// writes in this package.
//
// DollarAmount is written as its exact decimal text.
type commissionResultCopySource struct {
	runID   uuid.UUID
	planID  uuid.UUID
	name    string
	results []CommissionResultInput
	idx     int
}

func newCommissionResultCopySource(runID, planID uuid.UUID, name string, results []CommissionResultInput) *commissionResultCopySource {
	return &commissionResultCopySource{runID: runID, planID: planID, name: name, results: results, idx: -1}
}

func (s *commissionResultCopySource) Next() bool {
	s.idx++
	return s.idx < len(s.results)
}

// Values re-checks a subset of what validateResultInputs rejects.
// This is the bypass guard: the copy path is where bytes reach the money
// table, and a future caller building this source directly must fail loudly
// rather than write a silent default.
//
// Note the returned error does not reach the caller as-is. pgx sends CopyFail
// and the server answers with its own error, so SaveResults surfaces a
// *pgconn.PgError carrying this text. Loud enough for a guard, but errors.As
// on a typed error here would not work, which is why these are plain.
func (s *commissionResultCopySource) Values() ([]any, error) {
	r := s.results[s.idx]
	if r.EarnerID == uuid.Nil {
		return nil, fmt.Errorf("row %d: earner id must not be nil", s.idx)
	}
	// Not defaulted to {}. detail is NOT NULL with a jsonb_typeof = 'object'
	// CHECK, and substituting an empty object here would turn a caller bug
	// into a persisted row that looks deliberate.
	if len(r.Detail) == 0 {
		return nil, fmt.Errorf("earner %s: detail must be a JSON object, got nothing", r.EarnerID)
	}
	return []any{
		s.runID,
		s.name,
		r.EarnerID,
		r.DollarAmount.String(),
		r.Detail,
		s.planID,
	}, nil
}

func (s *commissionResultCopySource) Err() error { return nil }

const getResultsSQL = `SELECT id, run_id, plan_structure_id, structure, earner_id,
                              dollar_amount::text, detail
                       FROM commission_results
                       WHERE run_id = $1
                       ORDER BY id ASC`

// GetResults returns a run's rows ordered by id ascending, whatever the run's
// status. A voided run's results stay readable for audit.
func (s *PostgresCommissionRunStore) GetResults(ctx context.Context, runID uuid.UUID) ([]CommissionResult, error) {
	// Resolve the run first so an unknown id is *RunNotFoundError rather than
	// an empty slice. A run with no rows is a different answer.
	if _, err := s.GetRun(ctx, runID); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, getResultsSQL, runID)
	if err != nil {
		return nil, fmt.Errorf("get commission results: %w", err)
	}
	defer rows.Close()
	return scanCommissionResults(rows)
}

// scanCommissionResults reads dollar_amount as text and parses it as an exact
// decimal, rather than letting the driver map NUMERIC to a float.
func scanCommissionResults(rows pgx.Rows) ([]CommissionResult, error) {
	var out []CommissionResult
	for rows.Next() {
		var r CommissionResult
		var planID uuid.UUID
		var amount string
		if err := rows.Scan(&r.ID, &r.RunID, &planID, &r.Structure, &r.EarnerID, &amount, &r.Detail); err != nil {
			return nil, fmt.Errorf("scan commission_results row: %w", err)
		}
		r.PlanStructureID = config.PlanStructureID(planID.String())
		v, err := dec.Parse(amount)
		if err != nil {
			return nil, fmt.Errorf("scan commission_results row %d: dollar_amount %q: %w", r.ID, amount, err)
		}
		r.DollarAmount = v
		out = append(out, r)
	}
	return out, rows.Err()
}

// getLiveResultsSQL resolves the period's completed, non-voided run and reads
// its rows in one statement. Two statements would let a replacement land
// between them, and a paged reader that re-resolved between pages could
// return rows from two runs.
//
// status = 'complete' carries the non-voided condition implicitly: a run is
// in exactly one state, so a voided run is excluded by the same predicate.
const getLiveResultsSQL = `SELECT r.id, r.run_id, r.plan_structure_id, r.structure, r.earner_id,
                                  r.dollar_amount::text, r.detail
                           FROM commission_results r
                           JOIN commission_runs run ON run.id = r.run_id
                           WHERE run.period_id = $1 AND run.status = 'complete'
                           ORDER BY r.id ASC`

// GetLiveResults returns the period's current results, empty when the period
// has no run, its run is still running, or its run is voided.
func (s *PostgresCommissionRunStore) GetLiveResults(ctx context.Context, periodID string) ([]CommissionResult, error) {
	rows, err := s.pool.Query(ctx, getLiveResultsSQL, periodID)
	if err != nil {
		return nil, fmt.Errorf("get live commission results: %w", err)
	}
	defer rows.Close()
	return scanCommissionResults(rows)
}
