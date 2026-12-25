package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mlmforge/mlmforge/internal/config"
)

var _ StructureLinkStore = (*PostgresStructureLinkStore)(nil)

// PostgresStructureLinkStore is a StructureLinkStore backed by Postgres.
type PostgresStructureLinkStore struct {
	pool *pgxpool.Pool
}

// NewPostgresStructureLinkStore returns a store that reads and writes through pool.
func NewPostgresStructureLinkStore(pool *pgxpool.Pool) *PostgresStructureLinkStore {
	return &PostgresStructureLinkStore{pool: pool}
}

const (
	activeLinkIndex = "structure_links_active_idx"
	firstLinkIndex  = "structure_links_first_idx"

	linkColumns = `id, plan_structure_id, saved_structure_id, saved_kind, replaces, metadata, reason, linked_at, ended_at`

	insertLinkSQL = `INSERT INTO structure_links
		(id, plan_structure_id, saved_structure_id, saved_kind, replaces, metadata, reason, linked_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, COALESCE($8::timestamptz, clock_timestamp()))
		RETURNING ` + linkColumns

	activeLinksSQL = `SELECT ` + linkColumns + ` FROM structure_links
		WHERE plan_structure_id = ANY($1) AND ended_at IS NULL`

	lockFirstLinkSQL = `SELECT id FROM structure_links
		WHERE plan_structure_id = $1 AND replaces IS NULL FOR UPDATE`

	lockActiveLinkSQL = `SELECT ` + linkColumns + ` FROM structure_links
		WHERE plan_structure_id = $1 AND ended_at IS NULL FOR UPDATE`

	endLinkSQL = `UPDATE structure_links SET ended_at = clock_timestamp() WHERE id = $1 RETURNING ended_at`

	linkHistorySQL = `WITH RECURSIVE chain AS (
			SELECT l.*, 1 AS place FROM structure_links l WHERE plan_structure_id = $1 AND replaces IS NULL
			UNION ALL
			SELECT l.*, chain.place + 1 FROM structure_links l JOIN chain ON l.replaces = chain.id
		)
		SELECT ` + linkColumns + ` FROM chain ORDER BY place`
)

// Link implements StructureLinkStore.
func (s *PostgresStructureLinkStore) Link(ctx context.Context, l NewStructureLink) (StructureLink, error) {
	link, metadata, err := prepareLink(l)
	if err != nil {
		return StructureLink{}, fmt.Errorf("link plan structure %q: %w", l.PlanID, err)
	}
	stored, err := insertLink(ctx, s.pool, link, metadata, nil)
	if err == nil {
		return stored, nil
	}
	// A second first link breaks both indexes, and Postgres names only one.
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != uniqueViolation ||
		pgErr.ConstraintName != activeLinkIndex && pgErr.ConstraintName != firstLinkIndex {
		return StructureLink{}, fmt.Errorf("link plan structure %s: %w", l.PlanID, err)
	}
	active, err := s.ActiveLinks(ctx, []config.PlanStructureID{l.PlanID})
	if err != nil {
		return StructureLink{}, fmt.Errorf("link plan structure %s: it has a link, and reading that link failed: %w", l.PlanID, err)
	}
	current, ok := active[l.PlanID]
	if !ok {
		return StructureLink{}, fmt.Errorf("link plan structure %s: %s refused the insert, and a read then found no active link", l.PlanID, pgErr.ConstraintName)
	}
	return existingLink(current, link)
}

// ReplaceLink implements StructureLinkStore.
func (s *PostgresStructureLinkStore) ReplaceLink(ctx context.Context, r LinkReplacement) (StructureLink, error) {
	link, metadata, err := prepareReplacement(r)
	if err != nil {
		return StructureLink{}, fmt.Errorf("replace the link of plan structure %q: %w", r.PlanID, err)
	}
	fail := func(step string, err error) (StructureLink, error) {
		return StructureLink{}, fmt.Errorf("replace the link of plan structure %s: %s: %w", r.PlanID, step, err)
	}
	// Under REPEATABLE READ, a replacement that waited for another gets SQLSTATE
	// 40001 in place of a *LinkChangedError.
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fail("begin", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	// Replacements queue on the first link's row, which stays the first link. One
	// that queued on the active row would find it ended, and match no row.
	first, err := tx.Exec(ctx, lockFirstLinkSQL, string(r.PlanID))
	if err != nil {
		return fail("lock the first link", err)
	}
	if first.RowsAffected() == 0 {
		return StructureLink{}, &LinkNotFoundError{PlanID: r.PlanID}
	}
	current, err := scanLink(tx.QueryRow(ctx, lockActiveLinkSQL, string(r.PlanID)))
	if err != nil {
		return fail("lock the active link", err)
	}
	if current.SavedID != r.Expected {
		return StructureLink{}, &LinkChangedError{Expected: r.Expected, Current: current}
	}
	var ended time.Time
	if err := tx.QueryRow(ctx, endLinkSQL, current.ID).Scan(&ended); err != nil {
		return fail("end the active link", err)
	}
	link.Replaces = &current.ID
	stored, err := insertLink(ctx, tx, link, metadata, &ended)
	if err != nil {
		return fail("insert the new link", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fail("commit", err)
	}
	return stored, nil
}

// ActiveLinks implements StructureLinkStore.
func (s *PostgresStructureLinkStore) ActiveLinks(ctx context.Context, ids []config.PlanStructureID) (map[config.PlanStructureID]StructureLink, error) {
	parsed, err := planStructureUUIDs(ids)
	if err != nil {
		return nil, fmt.Errorf("read active links: %w", err)
	}
	links, err := s.queryLinks(ctx, activeLinksSQL, parsed)
	if err != nil {
		return nil, fmt.Errorf("read active links: %w", err)
	}
	active := make(map[config.PlanStructureID]StructureLink, len(links))
	for _, link := range links {
		active[link.PlanID] = link
	}
	return active, nil
}

// LinkHistory implements StructureLinkStore.
func (s *PostgresStructureLinkStore) LinkHistory(ctx context.Context, id config.PlanStructureID) ([]StructureLink, error) {
	if _, err := planStructureUUID(id); err != nil {
		return nil, fmt.Errorf("read link history: %w", err)
	}
	links, err := s.queryLinks(ctx, linkHistorySQL, string(id))
	if err != nil {
		return nil, fmt.Errorf("read link history of plan structure %s: %w", id, err)
	}
	return links, nil
}

func (s *PostgresStructureLinkStore) queryLinks(ctx context.Context, sql string, arg any) ([]StructureLink, error) {
	rows, err := s.pool.Query(ctx, sql, arg)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (StructureLink, error) { return scanLink(row) })
}

// insertLink stores link and returns the stored row. A nil linkedAt means the
// database's clock.
func insertLink(ctx context.Context, db interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, link StructureLink, metadata json.RawMessage, linkedAt *time.Time) (StructureLink, error) {
	return scanLink(db.QueryRow(ctx, insertLinkSQL, uuid.New(), string(link.PlanID), link.SavedID, string(link.SavedKind),
		link.Replaces, metadata, link.Reason, linkedAt))
}

func scanLink(row pgx.Row) (StructureLink, error) {
	var l StructureLink
	var planID uuid.UUID
	var kind string
	var metadata []byte
	if err := row.Scan(&l.ID, &planID, &l.SavedID, &kind, &l.Replaces, &metadata, &l.Reason, &l.LinkedAt, &l.EndedAt); err != nil {
		return StructureLink{}, err
	}
	l.PlanID, l.SavedKind = config.PlanStructureID(planID.String()), SavedKind(kind)
	var err error
	l.Actor, err = decodeActor(metadata)
	return l, err
}
