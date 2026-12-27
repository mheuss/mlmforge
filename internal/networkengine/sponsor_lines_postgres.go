package networkengine

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// postgresSponsorRows reads a sponsor tree and a board plan's members in one
// read-only transaction, opened on the first read.
type postgresSponsorRows struct {
	pool        *pgxpool.Pool
	treeID      string
	structureID string
	tx          pgx.Tx
}

// newPostgresSponsorLines returns the sponsor lines of a unilevel tree, for the people of a board plan.
func newPostgresSponsorLines(pool *pgxpool.Pool, treeID, structureID string) SponsorLines {
	rows := &postgresSponsorRows{pool: pool, treeID: uuidKey(treeID), structureID: uuidKey(structureID)}
	return newCachedSponsorLines(rows, rows.recordedSponsors)
}

const recordedSponsorsSQL = `SELECT user_id::text, COALESCE(sponsor_id::text, '') FROM board_members
		 WHERE structure_id = $1 AND user_id = ANY($2::text[]::uuid[]) AND left_version IS NULL`

// begin opens the transaction, unless an earlier read did.
func (s *postgresSponsorRows) begin(ctx context.Context) error {
	if s.tx != nil {
		return nil
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	s.tx = tx
	return nil
}

// recordedSponsors returns the sponsor recorded for each of people who is in the board plan now.
func (s *postgresSponsorRows) recordedSponsors(ctx context.Context, people []string) (map[string]string, error) {
	if err := s.begin(ctx); err != nil {
		return nil, err
	}
	rows, err := s.tx.Query(ctx, recordedSponsorsSQL, s.structureID, people)
	if err != nil {
		return nil, err
	}
	recorded := map[string]string{}
	var person, sponsor string
	_, err = pgx.ForEachRow(rows, []any{&person, &sponsor}, func() error {
		recorded[person] = sponsor
		return nil
	})
	return recorded, err
}

// A person can have several rows. The last placement that was not rejected counts.
// A root's sponsor is not somebody above them, so it reads as none.
// The known people stay a subquery. A generic plan compares an array one entry at a time.
const (
	latestSponsorRowSQL = `SELECT CASE WHEN n.depth > 0 THEN n.sponsor_id END AS sponsor_id, n.removed_at IS NULL AS in_tree
		 FROM tree_nodes AS n
		 WHERE n.tree_id = $1 AND n.rejected_by_event_id IS NULL AND n.user_id = `
	latestSponsorRowOrderSQL = ` ORDER BY n.placed_version DESC LIMIT 1`

	sponsorRowsSQL = `WITH RECURSIVE climb(user_id, sponsor_id, in_tree) AS (
		   SELECT p.user_id, r.sponsor_id, r.in_tree
		   FROM unnest($2::text[]::uuid[]) AS p(user_id)
		   CROSS JOIN LATERAL (` + latestSponsorRowSQL + `p.user_id` + latestSponsorRowOrderSQL + `) AS r
		 UNION
		   SELECT c.sponsor_id, r.sponsor_id, r.in_tree
		   FROM climb AS c
		   CROSS JOIN LATERAL (` + latestSponsorRowSQL + `c.sponsor_id` + latestSponsorRowOrderSQL + `) AS r
		   WHERE c.sponsor_id NOT IN (SELECT unnest($3::text[]::uuid[]))
		 )
		 SELECT user_id::text, COALESCE(sponsor_id::text, ''), in_tree FROM climb`
)

func (s *postgresSponsorRows) readUp(ctx context.Context, people, known []string) ([]sponsorRow, error) {
	if err := s.begin(ctx); err != nil {
		return nil, err
	}
	rows, err := s.tx.Query(ctx, sponsorRowsSQL, s.treeID, people, nonNilList(known))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (sponsorRow, error) {
		var r sponsorRow
		err := row.Scan(&r.userID, &r.sponsorID, &r.inTree)
		return r, err
	})
}

func (s *postgresSponsorRows) close(ctx context.Context) {
	if s.tx != nil {
		_ = s.tx.Rollback(ctx)
		s.tx = nil
	}
}
