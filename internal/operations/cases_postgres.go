package operations

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mlmforge/mlmforge/internal/platform"
)

var _ CaseManager = (*PostgresCases)(nil)

// PostgresCases keeps cases in Postgres.
type PostgresCases struct {
	pool *pgxpool.Pool
}

// NewPostgresCases creates a case manager over pool.
func NewPostgresCases(pool *pgxpool.Pool) *PostgresCases {
	return &PostgresCases{pool: pool}
}

const caseColumns = `c.id::text, c.kind, c.tree_id::text, c.user_id::text, COALESCE(c.sponsor_id::text, ''), c.enrolled_at,
	COALESCE(c.code, ''), c.opened_at, c.opened_by_event_id::text, c.closed_at, COALESCE(c.closed_by_event_id::text, ''),
	COALESCE(c.outcome, ''), EXISTS (SELECT 1 FROM cases s
		WHERE s.tree_id = c.tree_id AND s.user_id = c.sponsor_id AND s.user_id <> c.user_id AND s.closed_at IS NULL)`

const listOpenCasesSQL = `SELECT ` + caseColumns + ` FROM cases c
WHERE c.closed_at IS NULL AND ($1::uuid IS NULL OR c.tree_id = $1) AND ($2::uuid IS NULL OR c.opened_by_event_id = $2)
ORDER BY c.opened_at, c.opened_position, c.user_id`

const getCaseSQL = `SELECT ` + caseColumns + ` FROM cases c WHERE c.id = $1`

const caseEntriesSQL = `SELECT kind, COALESCE(event_id::text, ''), happened_at, COALESCE(sponsor_id::text, ''), COALESCE(code, ''),
	actor_type, COALESCE(actor_id, ''), COALESCE(actor_verified, false), COALESCE(permission, ''), COALESCE(request_id, ''),
	COALESCE(reason, '')
FROM case_entries WHERE case_id = $1 ORDER BY id`

const openCaseSQL = `INSERT INTO cases (kind, tree_id, user_id, sponsor_id, enrolled_at, code, opened_at, opened_by_event_id, opened_position)
VALUES ($1, $2, $3, NULLIF($4, '')::uuid, $5, NULLIF($6, ''), $7, $8, $9)
ON CONFLICT (tree_id, user_id) WHERE closed_at IS NULL DO NOTHING RETURNING id::text`

const addEntrySQL = `INSERT INTO case_entries (case_id, user_id, kind, event_id, happened_at, sponsor_id, code,
	actor_type, actor_id, actor_verified, permission, request_id, reason)
VALUES ($1, $2, $3, NULLIF($4, '')::uuid, $5, NULLIF($6, '')::uuid, NULLIF($7, ''),
	$8, $9, $10, $11, $12, NULLIF($13, ''))
ON CONFLICT ON CONSTRAINT case_entries_one_per_notice DO NOTHING`

const markEventSQL = `INSERT INTO case_events AS e (event_id, undone) VALUES ($1, $2)
ON CONFLICT (event_id) DO UPDATE SET undone = e.undone OR excluded.undone RETURNING e.undone`

const (
	lockedColumns = `SELECT id::text, user_id::text, kind, COALESCE(outcome, ''), opened_position FROM cases `
	whereOpen     = `WHERE tree_id = $1 AND user_id = $2 AND closed_at IS NULL`
)

// lockedCase is what a change needs to know about the case row it holds.
type lockedCase struct {
	id       string
	userID   string
	kind     CaseKind
	outcome  CaseOutcome
	position int64 // of the event that opened it
}

// errChangesNothing rolls back a notice that changes no case.
var errChangesNothing = errors.New("the notice changes no case")

// Handle records what n says.
func (s *PostgresCases) Handle(ctx context.Context, n CaseNotice) error {
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		// This row comes before any case row, so a placement and its rejection
		// wait for each other here. The second one then reads what the first saved.
		undone, err := markEvent(ctx, tx, n)
		if err != nil {
			return err
		}
		if undone && n.Kind != EntryUndone {
			return errChangesNothing
		}
		c, err := caseFor(ctx, tx, n)
		if err != nil {
			return err
		}
		if c == nil && n.Kind == EntryUndone {
			// Commit the mark, for a placement or drop that is handled late.
			return nil
		}
		if c == nil {
			return errChangesNothing
		}
		// The entry shows whether the notice is new, so it is saved before the case
		// changes. A repeated notice also loses the case caseFor just opened for it.
		added, err := addEntry(ctx, tx, *c, n)
		if err != nil {
			return err
		}
		if !added {
			return errChangesNothing
		}
		return applyNotice(ctx, tx, *c, n)
	})
	if err != nil && !errors.Is(err, errChangesNothing) {
		return fmt.Errorf("record the %s notice of event %s: %w", n.Kind, n.EventID, err)
	}
	return nil
}

// markEvent locks the row of the event that n closes a case for or rejects, and
// reports whether that event is rejected. It returns false for any other notice.
func markEvent(ctx context.Context, tx pgx.Tx, n CaseNotice) (bool, error) {
	var eventID string
	switch n.Kind {
	case EntryPlaced, EntryDropped:
		eventID = n.EventID
	case EntryUndone:
		eventID = n.UndoneEventID
	default:
		return false, nil
	}
	var undone bool
	if err := tx.QueryRow(ctx, markEventSQL, eventID, n.Kind == EntryUndone).Scan(&undone); err != nil {
		return false, fmt.Errorf("mark event %s: %w", eventID, err)
	}
	return undone, nil
}

// caseFor locks and returns the case n belongs to, or nil when it belongs to
// none. It opens one for a notice that starts a wait.
func caseFor(ctx context.Context, tx pgx.Tx, n CaseNotice) (*lockedCase, error) {
	switch n.Kind {
	case EntryUndone:
		return lockCase(ctx, tx, `WHERE closed_by_event_id = $1`, n.UndoneEventID)
	case EntryPlaced, EntryDropped:
		c, err := lockCase(ctx, tx, whereOpen, n.TreeID, n.UserID)
		if c != nil && c.position >= n.EventPosition {
			// The wait began after this event, so the event did not end it.
			return nil, nil
		}
		return c, err
	case EntryTanked, EntryRefused:
		return openCase(ctx, tx, n)
	}
	return nil, fmt.Errorf("no case takes a notice of kind %q", n.Kind)
}

// openCase returns the person's open case, locked. It opens one when there is none.
func openCase(ctx context.Context, tx pgx.Tx, n CaseNotice) (*lockedCase, error) {
	kind := CaseTank
	if n.Kind == EntryRefused {
		kind = CaseRefusedPlacement
	}
	for {
		c, err := lockCase(ctx, tx, whereOpen, n.TreeID, n.UserID)
		if c != nil || err != nil {
			return c, err
		}
		var id string
		err = tx.QueryRow(ctx, openCaseSQL, kind, n.TreeID, n.UserID, n.SponsorID, n.EnrolledAt, n.Code, n.Since, n.EventID,
			n.EventPosition).Scan(&id)
		if err == nil {
			return &lockedCase{id: id, userID: n.UserID, kind: kind, position: n.EventPosition}, nil
		}
		// No row means another transaction opened one first. It can close
		// again before the next read, so this repeats.
		if !errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("open a case: %w", err)
		}
	}
}

// lockCase locks and returns the case that the where clause matches, or nil when none does.
func lockCase(ctx context.Context, tx pgx.Tx, where string, args ...any) (*lockedCase, error) {
	var c lockedCase
	err := tx.QueryRow(ctx, lockedColumns+where+` FOR UPDATE`, args...).Scan(&c.id, &c.userID, &c.kind, &c.outcome, &c.position)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("lock the case: %w", err)
	}
	return &c, nil
}

// addEntry adds n to c's history. It reports false when n is there already.
func addEntry(ctx context.Context, tx pgx.Tx, c lockedCase, n CaseNotice) (bool, error) {
	var actorType, actorID, permission, requestID *string
	var verified *bool
	if a := n.Actor; a != nil {
		actorType, actorID, verified, permission, requestID = &a.Type, &a.ID, &a.Verified, &a.Permission, &a.RequestID
	}
	tag, err := tx.Exec(ctx, addEntrySQL, c.id, c.userID, n.Kind, n.EventID, n.EventAt, n.SponsorID, n.Code,
		actorType, actorID, verified, permission, requestID, n.Reason)
	if err != nil {
		return false, fmt.Errorf("add to the history of case %s: %w", c.id, err)
	}
	return tag.RowsAffected() == 1, nil
}

// applyNotice changes c the way n's kind says.
func applyNotice(ctx context.Context, tx pgx.Tx, c lockedCase, n CaseNotice) error {
	var sql string
	args := []any{c.id}
	switch {
	case n.Kind == EntryPlaced, n.Kind == EntryDropped:
		sql = `UPDATE cases SET closed_at = $2, closed_by_event_id = $3, outcome = $4 WHERE id = $1`
		args = append(args, n.EventAt, n.EventID, n.Kind)
	case n.Kind == EntryUndone:
		// A newer open case keeps this one closed. The entry is saved either
		// way, so a repeat cannot reopen this case after the newer one closes.
		sql = `UPDATE cases SET closed_at = NULL, closed_by_event_id = NULL, outcome = NULL WHERE id = $1 AND NOT EXISTS (
			SELECT 1 FROM cases o WHERE o.tree_id = cases.tree_id AND o.user_id = cases.user_id AND o.closed_at IS NULL)`
	case n.Kind == EntryRefused && c.kind == CaseTank:
		sql = `UPDATE cases SET code = NULLIF($2, '') WHERE id = $1`
		args = append(args, n.Code)
	case n.Kind == EntryRefused:
		sql = `UPDATE cases SET code = NULLIF($2, ''), sponsor_id = NULLIF($3, '')::uuid, enrolled_at = $4 WHERE id = $1`
		args = append(args, n.Code, n.SponsorID, n.EnrolledAt)
	default:
		return nil
	}
	if _, err := tx.Exec(ctx, sql, args...); err != nil {
		return fmt.Errorf("update case %s: %w", c.id, err)
	}
	return nil
}

// ListOpen returns the open cases that match filter, oldest first.
func (s *PostgresCases) ListOpen(ctx context.Context, filter CaseFilter) ([]Case, error) {
	var ids [2]*string
	for i, f := range []struct{ name, value string }{{"tree ID", filter.TreeID}, {"event ID", filter.OpenedByEventID}} {
		if f.value == "" {
			continue
		}
		id, ok := platform.CanonicalUUID(f.value)
		if !ok {
			return nil, fmt.Errorf("list open cases: the %s %q is not a UUID", f.name, f.value)
		}
		ids[i] = &id
	}
	rows, err := s.pool.Query(ctx, listOpenCasesSQL, ids[0], ids[1])
	if err != nil {
		return nil, fmt.Errorf("list open cases: %w", err)
	}
	cases, err := pgx.CollectRows(rows, scanCase)
	if err != nil {
		return nil, fmt.Errorf("list open cases: %w", err)
	}
	return cases, nil
}

// Get returns one case and its history.
func (s *PostgresCases) Get(ctx context.Context, caseID string) (Case, []CaseEntry, error) {
	id, err := parseCaseID(caseID)
	if err != nil {
		return Case{}, nil, fmt.Errorf("read a case: %w", err)
	}
	var c Case
	var entries []CaseEntry
	// One snapshot, so the history matches the case it is shown with.
	err = pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if c, err = readCase(ctx, tx, id); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, caseEntriesSQL, id)
		if err != nil {
			return err
		}
		entries, err = pgx.CollectRows(rows, scanEntry)
		return err
	})
	if err != nil {
		return Case{}, nil, fmt.Errorf("read case %s: %w", id, err)
	}
	return c, entries, nil
}

// Withdraw closes a refused_placement case.
func (s *PostgresCases) Withdraw(ctx context.Context, caseID string, by CaseActor, reason string) (Case, error) {
	id, err := parseCaseID(caseID)
	if err != nil {
		return Case{}, fmt.Errorf("withdraw a case: %w", err)
	}
	n, err := withdrawal(by, reason)
	if err != nil {
		return Case{}, fmt.Errorf("withdraw case %s: %w", id, err)
	}
	var after Case
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		c, err := lockCase(ctx, tx, `WHERE id = $1`, id)
		if err != nil {
			return err
		}
		if c == nil {
			return ErrCaseNotFound
		}
		if c.outcome != "" || c.kind != CaseRefusedPlacement {
			return &CaseNotWithdrawableError{CaseID: id, Kind: c.kind, Outcome: c.outcome}
		}
		// Read the clock after the lock. The entry and the case share this time.
		if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&n.EventAt); err != nil {
			return fmt.Errorf("read the clock: %w", err)
		}
		if _, err := addEntry(ctx, tx, *c, n); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE cases SET closed_at = $2, outcome = $3 WHERE id = $1`, id, n.EventAt, CaseWithdrawn); err != nil {
			return fmt.Errorf("close the case: %w", err)
		}
		after, err = readCase(ctx, tx, id)
		return err
	})
	if err != nil {
		return Case{}, fmt.Errorf("withdraw case %s: %w", id, err)
	}
	return after, nil
}

// withdrawal checks who asks for a withdrawal and why, and returns its entry.
func withdrawal(by CaseActor, reason string) (CaseNotice, error) {
	if strings.TrimSpace(by.Type) == "" || strings.TrimSpace(by.ID) == "" {
		return CaseNotice{}, errors.New("the request names no admin")
	}
	id, ok := platform.CanonicalUUID(by.ID)
	if !ok {
		return CaseNotice{}, fmt.Errorf("the admin ID %q is not a UUID", by.ID)
	}
	if id == uuid.Nil.String() {
		return CaseNotice{}, errors.New("the admin ID is the nil UUID")
	}
	by.ID = id
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return CaseNotice{}, errors.New("the request gives no reason")
	}
	if problem := platform.TextProblem(reason); problem != "" {
		return CaseNotice{}, fmt.Errorf("the reason %q %s", reason, problem)
	}
	return CaseNotice{Kind: EntryWithdrawn, Actor: &by, Reason: reason}, nil
}

// inTx runs change in one READ COMMITTED transaction.
func (s *PostgresCases) inTx(ctx context.Context, change func(tx pgx.Tx) error) error {
	// At REPEATABLE READ, a change that waits for one that updates the case gets
	// a serialization error in place of the updated row.
	return pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, change)
}

func parseCaseID(caseID string) (string, error) {
	id, ok := platform.CanonicalUUID(caseID)
	if !ok {
		return "", fmt.Errorf("the case ID %q is not a UUID", caseID)
	}
	return id, nil
}

func readCase(ctx context.Context, tx pgx.Tx, id string) (Case, error) {
	rows, err := tx.Query(ctx, getCaseSQL, id)
	if err != nil {
		return Case{}, err
	}
	c, err := pgx.CollectExactlyOneRow(rows, scanCase)
	if errors.Is(err, pgx.ErrNoRows) {
		return Case{}, ErrCaseNotFound
	}
	return c, err
}

func scanCase(row pgx.CollectableRow) (Case, error) {
	var c Case
	var closedAt *time.Time
	err := row.Scan(&c.ID, &c.Kind, &c.TreeID, &c.UserID, &c.SponsorID, &c.EnrolledAt, &c.Code, &c.OpenedAt, &c.OpenedByEventID,
		&closedAt, &c.ClosedByEventID, &c.Outcome, &c.SponsorWaiting)
	c.EnrolledAt, c.OpenedAt = c.EnrolledAt.UTC(), c.OpenedAt.UTC()
	if closedAt != nil {
		c.ClosedAt = closedAt.UTC()
	}
	return c, err
}

func scanEntry(row pgx.CollectableRow) (CaseEntry, error) {
	var e CaseEntry
	var actorType *string
	var a CaseActor
	err := row.Scan(&e.Kind, &e.EventID, &e.HappenedAt, &e.SponsorID, &e.Code, &actorType, &a.ID, &a.Verified, &a.Permission, &a.RequestID, &e.Reason)
	e.HappenedAt = e.HappenedAt.UTC()
	if actorType != nil {
		a.Type = *actorType
		e.Actor = &a
	}
	return e, err
}
