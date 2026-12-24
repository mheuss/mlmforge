package networkengine

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// postgresSponsorRows reads tree_nodes in one read-only transaction, opened on the first read.
type postgresSponsorRows struct {
	pool   *pgxpool.Pool
	treeID string
	tx     pgx.Tx
}

// newPostgresSponsorLines returns the sponsor lines of a unilevel tree.
func newPostgresSponsorLines(pool *pgxpool.Pool, treeID string, recorded RecordedSponsors) SponsorLines {
	return newCachedSponsorLines(&postgresSponsorRows{pool: pool, treeID: uuidKey(treeID)}, recorded)
}

// A person can have several rows. The last placement that was not rejected counts.
// A root's sponsor is not somebody above them, so it reads as none.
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
		   WHERE c.sponsor_id <> ALL ($3::text[]::uuid[])
		 )
		 SELECT user_id::text, COALESCE(sponsor_id::text, ''), in_tree FROM climb`
)

func (s *postgresSponsorRows) readUp(ctx context.Context, people, known []string) ([]sponsorRow, error) {
	if s.tx == nil {
		tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			return nil, err
		}
		s.tx = tx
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
