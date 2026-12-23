package networkengine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Compile-time check.
var _ TreeStore = (*PostgresTreeStore)(nil)

// PostgresTreeStore is a TreeStore backed by PostgreSQL.
type PostgresTreeStore struct {
	pool *pgxpool.Pool
	// afterVersionRead runs between readTree's version read and its other reads when set.
	afterVersionRead func()
	// removalChunk caps the rows one removal statement writes.
	removalChunk int
}

// ON CONFLICT targets the primary key, which carries the event ID. A
// redelivered event is skipped and reports zero rows instead of raising, while
// the partial unique indexes still raise. Changing the arbiter changes which
// conflict is silent.
const insertNodeSQL = `INSERT INTO tree_nodes (id, tree_id, user_id, parent_id, sponsor_id, position, depth, enrolled_at, placed_version)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		 ON CONFLICT (id) DO NOTHING`

// tombstoneTime reads the clock once inside tx.
func tombstoneTime(ctx context.Context, tx pgx.Tx) (time.Time, error) {
	var at time.Time
	if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&at); err != nil {
		return time.Time{}, fmt.Errorf("read the tombstone time: %w", err)
	}
	return at, nil
}

// Partial unique index names on tree_nodes and holding_tank. pgx reports the
// index name in ConstraintName, which is what tells them apart.
const (
	activeUserIndex = "idx_tree_nodes_tree_user"
	activeSlotIndex = "idx_tree_nodes_tree_parent_position_active"
	activeRootIndex = "idx_tree_nodes_tree_root_active"
	activeTankIndex = "idx_holding_tank_tree_user_active"
)

// uniqueViolation is the SQLSTATE of a duplicate value in a unique index.
const uniqueViolation = "23505"

// conflictError maps a unique violation of one of the indexes above to its
// sentinel, and returns nil for anything else so the raw error surfaces.
func conflictError(err error) error {
	var pgErr *pgconn.PgError
	// An index can also name itself when it refuses a value that is too large.
	if !errors.As(err, &pgErr) || pgErr.Code != uniqueViolation {
		return nil
	}
	switch pgErr.ConstraintName {
	case activeUserIndex:
		return ErrActiveUserConflict
	case activeSlotIndex:
		return ErrSlotConflict
	case activeRootIndex:
		return ErrRootConflict
	case activeTankIndex:
		return ErrTankConflict
	default:
		return nil
	}
}

// treeNodeSelectColumns is the SELECT column list for tree_nodes queries.
// Order must match the scanTreeNode/scanTreeNodes Scan call.
const treeNodeSelectColumns = `id, tree_id, user_id, parent_id, sponsor_id, position, depth, enrolled_at, created_at, updated_at, removed_at, removed_by_event_id, placed_version, removed_version, rejected_by_event_id`

const getNodeSQL = `SELECT ` + treeNodeSelectColumns + ` FROM tree_nodes WHERE tree_id = $1 AND user_id = $2 AND removed_at IS NULL`
const getChildrenSQL = `SELECT ` + treeNodeSelectColumns + ` FROM tree_nodes WHERE tree_id = $1 AND parent_id = $2 AND removed_at IS NULL`
const getChildrenOrderedSQL = getChildrenSQL + ` ORDER BY position ASC NULLS LAST, enrolled_at ASC, user_id ASC`
const getByTreeSQL = `SELECT ` + treeNodeSelectColumns + ` FROM tree_nodes WHERE tree_id = $1 AND removed_at IS NULL`
const getByTreeDepthOrderedSQL = getByTreeSQL + ` ORDER BY depth ASC, enrolled_at ASC`

// DESC NULLS FIRST is one key doing both jobs: the active row sorts ahead of
// every tombstone, and the newest tombstone sorts ahead of older ones. Two
// keys on the same column cannot do this, because the second can only break
// ties the first already resolved. The id key breaks ties between rows that
// share a removed_at.
const getNodeIncludingRemovedSQL = `SELECT ` + treeNodeSelectColumns +
	` FROM tree_nodes WHERE tree_id = $1 AND user_id = $2
	  ORDER BY removed_at DESC NULLS FIRST, id DESC LIMIT 1`

const rowsByRemovalEventSQL = `SELECT ` + treeNodeSelectColumns +
	` FROM tree_nodes WHERE tree_id = $1 AND removed_by_event_id = $2`

func NewPostgresTreeStore(pool *pgxpool.Pool) *PostgresTreeStore {
	return &PostgresTreeStore{pool: pool}
}

// execer is the Exec method the store's writes need.
type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// insertNode inserts one row through db.
func insertNode(ctx context.Context, db execer, node TreeNodeRow) error {
	tag, err := db.Exec(ctx, insertNodeSQL,
		node.ID, node.TreeID, node.UserID, node.ParentID, node.SponsorID, node.Position, node.Depth, node.EnrolledAt,
		node.PlacedVersion,
	)
	if err != nil {
		if c := conflictError(err); c != nil {
			return fmt.Errorf("%w: this insert was for tree=%s user=%s id=%s", c, node.TreeID, node.UserID, node.ID)
		}
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: id=%s; this insert was for tree=%s user=%s",
			ErrNodeAlreadyProjected, node.ID, node.TreeID, node.UserID)
	}
	return nil
}

func (s *PostgresTreeStore) GetNode(ctx context.Context, treeID, userID string) (*TreeNodeRow, error) {
	row := s.pool.QueryRow(ctx, getNodeSQL, treeID, userID)
	return scanTreeNode(row)
}

func (s *PostgresTreeStore) GetNodeIncludingRemoved(ctx context.Context, treeID, userID string) (*TreeNodeRow, error) {
	row := s.pool.QueryRow(ctx, getNodeIncludingRemovedSQL, treeID, userID)
	return scanTreeNode(row)
}

func (s *PostgresTreeStore) GetChildren(ctx context.Context, treeID, parentUserID string) ([]TreeNodeRow, error) {
	rows, err := s.pool.Query(ctx, getChildrenSQL, treeID, parentUserID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTreeNodes(rows)
}

func (s *PostgresTreeStore) GetByTree(ctx context.Context, treeID string) ([]TreeNodeRow, error) {
	rows, err := s.pool.Query(ctx, getByTreeSQL, treeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTreeNodes(rows)
}

func (s *PostgresTreeStore) GetByTreeDepthOrdered(ctx context.Context, treeID string) ([]TreeNodeRow, error) {
	rows, err := s.pool.Query(ctx, getByTreeDepthOrderedSQL, treeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTreeNodes(rows)
}

// scanTreeNode scans a single tree node row. Returns nil if no row found.
func scanTreeNode(row pgx.Row) (*TreeNodeRow, error) {
	var n TreeNodeRow
	err := row.Scan(
		&n.ID, &n.TreeID, &n.UserID, &n.ParentID, &n.SponsorID,
		&n.Position, &n.Depth, &n.EnrolledAt, &n.CreatedAt, &n.UpdatedAt, &n.RemovedAt,
		&n.RemovedByEventID, &n.PlacedVersion, &n.RemovedVersion, &n.RejectedByEventID,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &n, nil
}

// scanTreeNodes scans multiple tree node rows.
func scanTreeNodes(rows pgx.Rows) ([]TreeNodeRow, error) {
	var nodes []TreeNodeRow
	for rows.Next() {
		var n TreeNodeRow
		err := rows.Scan(
			&n.ID, &n.TreeID, &n.UserID, &n.ParentID, &n.SponsorID,
			&n.Position, &n.Depth, &n.EnrolledAt, &n.CreatedAt, &n.UpdatedAt, &n.RemovedAt,
			&n.RemovedByEventID, &n.PlacedVersion, &n.RemovedVersion, &n.RejectedByEventID,
		)
		if err != nil {
			return nil, err
		}
		nodes = append(nodes, n)
	}
	return nodes, rows.Err()
}

// DO NOTHING leaves the transaction usable where a unique violation would
// abort it.
const (
	createProjectionSQL = `INSERT INTO tree_projections (tree_id, projected_version) VALUES ($1, 0)
		 ON CONFLICT (tree_id) DO NOTHING`
	lockProjectionSQL = `SELECT projected_version FROM tree_projections WHERE tree_id = $1 FOR UPDATE`
	setProjectionSQL  = `UPDATE tree_projections SET projected_version = $2, updated_at = clock_timestamp()
		 WHERE tree_id = $1`
)

func (s *PostgresTreeStore) ProjectedVersion(ctx context.Context, treeID string) (int64, bool, error) {
	var version int64
	err := s.pool.QueryRow(ctx, `SELECT projected_version FROM tree_projections WHERE tree_id = $1`, treeID).
		Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return version, true, nil
}

// readTree returns the tree's projected version and runs read, in one read-only
// snapshot.
func (s *PostgresTreeStore) readTree(ctx context.Context, treeID string, read func(tx pgx.Tx) error) (version int64, found bool, err error) {
	// One snapshot for every read. A projection committing between two
	// separate reads would pair an old version with newer rows.
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	found = true
	err = tx.QueryRow(ctx, `SELECT projected_version FROM tree_projections WHERE tree_id = $1`, treeID).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		found = false
	} else if err != nil {
		return 0, false, err
	}
	if s.afterVersionRead != nil {
		s.afterVersionRead()
	}
	if err := read(tx); err != nil {
		return 0, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, err
	}
	return version, found, nil
}

// queryTreeNodes runs one tree_nodes query in tx and scans every row.
func queryTreeNodes(ctx context.Context, tx pgx.Tx, sql string, args ...any) ([]TreeNodeRow, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTreeNodes(rows)
}

func (s *PostgresTreeStore) ProjectedRows(ctx context.Context, treeID string) (int64, bool, []TreeNodeRow, error) {
	var nodes []TreeNodeRow
	version, found, err := s.readTree(ctx, treeID, func(tx pgx.Tx) (err error) {
		nodes, err = queryTreeNodes(ctx, tx, getByTreeDepthOrderedSQL, treeID)
		return err
	})
	if err != nil {
		return 0, false, nil, err
	}
	return version, found, nodes, nil
}

const tankWaitSQL = `SELECT sponsor_id::text, entered_at FROM holding_tank WHERE tree_id = $1 AND user_id = $2 AND left_at IS NULL`

func (s *PostgresTreeStore) ReadPerson(ctx context.Context, treeID, userID string) (PersonRows, error) {
	var p PersonRows
	version, _, err := s.readTree(ctx, treeID, func(tx pgx.Tx) (err error) {
		if p.Node, err = scanTreeNode(tx.QueryRow(ctx, getNodeSQL, treeID, userID)); err != nil {
			return err
		}
		if p.Children, err = queryTreeNodes(ctx, tx, getChildrenOrderedSQL, treeID, userID); err != nil {
			return err
		}
		var wait TankWait
		err = tx.QueryRow(ctx, tankWaitSQL, treeID, userID).Scan(&wait.SponsorID, &wait.EnteredAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		wait.EnteredAt = wait.EnteredAt.UTC()
		p.Tank = &wait
		return nil
	})
	if err != nil {
		return PersonRows{}, err
	}
	p.Version = version
	return p, nil
}

func (s *PostgresTreeStore) ProjectInsert(ctx context.Context, node TreeNodeRow, eventVersion int64) error {
	if err := refuseRemovalFields(node); err != nil {
		return err
	}
	return s.project(ctx, node.TreeID, eventVersion, func(tx pgx.Tx) error {
		node.PlacedVersion = eventVersion
		if err := insertNode(ctx, tx, node); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, leaveTankSQL, node.TreeID, node.UserID, node.ID); err != nil {
			return fmt.Errorf("close the holding-tank entry of %s in tree %s: %w", node.UserID, node.TreeID, err)
		}
		return nil
	})
}

// tankReasonRemoval is the entry reason of a user a removal sent to the tank.
const tankReasonRemoval = "removal"

const (
	leaveTankSQL = `UPDATE holding_tank SET left_at = clock_timestamp(), left_by_event_id = $3
		 WHERE tree_id = $1 AND user_id = $2 AND left_at IS NULL`
	reopenTankSQL = `UPDATE holding_tank SET left_at = NULL, left_by_event_id = NULL
		 WHERE tree_id = $1 AND left_by_event_id = $2`
	// placed_version is the active row's. first_placed_version counts removed rows too.
	enterTankSQL = `INSERT INTO holding_tank (tree_id, user_id, entry_reason, sponsor_id, enrolled_at,
		   placed_version, first_placed_version, entered_version, entered_at, entered_by_event_id)
		 SELECT $1, m.user_id, '` + tankReasonRemoval + `', m.sponsor_id, m.enrolled_at,
		   max(n.placed_version) FILTER (WHERE n.removed_at IS NULL), min(n.placed_version), $5, $6, $7
		 FROM unnest($2::text[]::uuid[], $3::text[]::uuid[], $4::timestamptz[]) AS m(user_id, sponsor_id, enrolled_at)
		 JOIN tree_nodes AS n ON n.tree_id = $1 AND n.user_id = m.user_id AND n.rejected_by_event_id IS NULL
		 GROUP BY m.user_id, m.sponsor_id, m.enrolled_at
		 HAVING bool_or(n.removed_at IS NULL)`
	tankEnteredBySQL = `SELECT user_id::text FROM holding_tank WHERE tree_id = $1 AND entered_by_event_id = $2`
)

// enterTank adds a holding-tank row for each user r tanks who has an active
// row, and returns how many it added.
func enterTank(ctx context.Context, tx pgx.Tx, treeID string, r RemovalProjection, removalEventID string,
	eventVersion int64, chunk int) (int, error) {
	entered := 0
	for lo := 0; lo < len(r.Tanked); lo += chunk {
		hi := min(lo+chunk, len(r.Tanked))
		users := make([]string, hi-lo)
		sponsors := make([]*string, hi-lo)
		enrolled := make([]time.Time, hi-lo)
		for i, t := range r.Tanked[lo:hi] {
			users[i], sponsors[i], enrolled[i] = t.UserID, t.SponsorID, t.EnrolledAt
		}
		tag, err := tx.Exec(ctx, enterTankSQL, treeID, users, sponsors, enrolled, eventVersion, r.EnteredAt, removalEventID)
		if err != nil {
			where := chunkRange(lo, hi, len(r.Tanked))
			if c := conflictError(err); c != nil {
				return 0, fmt.Errorf("enter the holding tank of tree %s, %s: %w: %w", treeID, where, c, err)
			}
			return 0, fmt.Errorf("enter the holding tank of tree %s, %s: %w", treeID, where, err)
		}
		entered += int(tag.RowsAffected())
	}
	return entered, nil
}

// tankAlreadyHeld reports whether the users removalEventID entered in treeID's
// tank are exactly the ones r tanks.
func tankAlreadyHeld(ctx context.Context, tx pgx.Tx, treeID string, r RemovalProjection, removalEventID string) (bool, error) {
	entered, err := collectUserIDs(ctx, tx, tankEnteredBySQL, treeID, removalEventID)
	if err != nil {
		return false, fmt.Errorf("read the users removal event %s entered in the holding tank of tree %s: %w", removalEventID, treeID, err)
	}
	return sameUsers(entered, tankedIDs(r.Tanked)), nil
}

const (
	tombstoneRemovedSQL = `UPDATE tree_nodes SET removed_at = $4, updated_at = $4, removed_by_event_id = $3, removed_version = $5
		 WHERE tree_id = $1 AND user_id = ANY($2::text[]::uuid[]) AND removed_at IS NULL`
	responsorRemovedSQL = `UPDATE tree_nodes AS n SET sponsor_id = m.new_sponsor_id, updated_at = $4
		 FROM unnest($2::text[]::uuid[], $3::text[]::uuid[]) AS m(user_id, new_sponsor_id)
		 WHERE n.tree_id = $1 AND n.user_id = m.user_id AND n.removed_at IS NULL
		 RETURNING n.user_id::text`
	relocateSurvivorsSQL = `UPDATE tree_nodes AS n SET parent_id = r.parent_id, position = r.position, depth = r.depth, updated_at = $6
		 FROM unnest($2::text[]::uuid[], $3::text[]::uuid[], $4::int[], $5::int[]) AS r(user_id, parent_id, position, depth)
		 WHERE n.tree_id = $1 AND n.user_id = r.user_id AND n.removed_at IS NULL
		 RETURNING n.user_id::text`
	relocationsHeldSQL = `SELECT count(*) FROM tree_nodes AS n
		 JOIN unnest($2::text[]::uuid[], $3::text[]::uuid[], $4::int[], $5::int[]) AS r(user_id, parent_id, position, depth)
		   ON n.user_id = r.user_id
		 WHERE n.tree_id = $1 AND n.removed_at IS NULL AND n.parent_id = r.parent_id
		   AND n.position IS NOT DISTINCT FROM r.position AND n.depth = r.depth`
)

// defaultRemovalChunk is the default chunk size for a removal's statements.
const defaultRemovalChunk = 25_000

// chunk returns the most rows one removal statement writes.
func (s *PostgresTreeStore) chunk() int {
	if s.removalChunk <= 0 {
		return defaultRemovalChunk
	}
	return s.removalChunk
}

// chunkRange names rows lo+1 to hi of n.
func chunkRange(lo, hi, n int) string {
	return fmt.Sprintf("rows %d-%d of %d", lo+1, hi, n)
}

func (s *PostgresTreeStore) ProjectChange(
	ctx context.Context,
	treeID string,
	r RemovalProjection,
	removalEventID string,
	eventVersion int64,
) error {
	if err := checkChangeUsers(treeID, r); err != nil {
		return err
	}
	chunk := s.chunk()
	return s.project(ctx, treeID, eventVersion, func(tx pgx.Tx) error {
		return projectRemoval(ctx, tx, treeID, r, removalEventID, eventVersion, chunk)
	})
}

// projectRemoval runs a removal's steps in tx, in statements that write at most chunk rows.
func projectRemoval(ctx context.Context, tx pgx.Tx, treeID string, r RemovalProjection, removalEventID string,
	eventVersion int64, chunk int) error {
	// The tank before the tombstones, because an entry copies the live row's
	// placed version.
	entered, err := enterTank(ctx, tx, treeID, r, removalEventID, eventVersion, chunk)
	if err != nil {
		return err
	}
	// Tombstones before relocations. A relocation run before them collides with
	// the slot a removed row still holds.
	at, err := tombstoneTime(ctx, tx)
	if err != nil {
		return err
	}
	var tombstoned int64
	for lo := 0; lo < len(r.Users); lo += chunk {
		hi := min(lo+chunk, len(r.Users))
		tag, err := tx.Exec(ctx, tombstoneRemovedSQL, treeID, r.Users[lo:hi], removalEventID, at, eventVersion)
		if err != nil {
			return fmt.Errorf("tombstone removed users in tree %s, %s: %w", treeID, chunkRange(lo, hi, len(r.Users)), err)
		}
		tombstoned += tag.RowsAffected()
	}
	if tombstoned == 0 && len(r.Users) > 0 {
		held, err := removalAlreadyHeld(ctx, tx, treeID, r.Users, removalEventID)
		if err != nil {
			return err
		}
		tankHeld, err := tankAlreadyHeld(ctx, tx, treeID, r, removalEventID)
		if err != nil {
			return err
		}
		if held && tankHeld {
			if err := refuseNonUUID("project change", treeID, removalIDFields(r, removalEventID)...); err != nil {
				return err
			}
			return refuseNonInt4("project change", treeID, relocationIntFields(r)...)
		}
	}
	if len(r.Users) == 0 {
		if err := refuseNonUUID("project change", treeID, removalIDFields(r, removalEventID)...); err != nil {
			return err
		}
		if err := refuseNonInt4("project change", treeID, relocationIntFields(r)...); err != nil {
			return err
		}
		held, err := relocationsAlreadyHeld(ctx, tx, treeID, r.Relocated, chunk)
		if err != nil {
			return err
		}
		if held {
			return nil
		}
	}
	if tombstoned != int64(len(r.Users)) {
		return &RemovalMismatchError{TreeID: treeID, Users: r.Users, Matched: int(tombstoned)}
	}
	if entered != len(r.Tanked) {
		return &TankMismatchError{TreeID: treeID, Users: len(r.Tanked), Entered: entered}
	}

	if len(r.Responsored) > 0 {
		updated := make(map[string]struct{}, len(r.Responsored))
		for lo := 0; lo < len(r.Responsored); lo += chunk {
			hi := min(lo+chunk, len(r.Responsored))
			users := make([]string, hi-lo)
			sponsors := make([]string, hi-lo)
			for i, m := range r.Responsored[lo:hi] {
				users[i], sponsors[i] = m.UserID, m.NewSponsorID
			}
			ids, err := collectUserIDs(ctx, tx, responsorRemovedSQL, treeID, users, sponsors, at)
			if err != nil {
				return fmt.Errorf("re-sponsor recruits in tree %s, %s: %w", treeID, chunkRange(lo, hi, len(r.Responsored)), err)
			}
			for _, id := range ids {
				updated[id] = struct{}{}
			}
		}
		if len(updated) != len(r.Responsored) {
			return fmt.Errorf("re-sponsoring %d recruits in tree %s updated %d active rows",
				len(r.Responsored), treeID, len(updated))
		}
	}

	if len(r.Relocated) > 0 {
		moved := make(map[string]struct{}, len(r.Relocated))
		for lo := 0; lo < len(r.Relocated); lo += chunk {
			hi := min(lo+chunk, len(r.Relocated))
			users := make([]string, hi-lo)
			parents := make([]string, hi-lo)
			positions := make([]*int, hi-lo)
			depths := make([]int, hi-lo)
			for i, m := range r.Relocated[lo:hi] {
				users[i], parents[i], positions[i], depths[i] = m.UserID, m.ParentID, m.Position, m.Depth
			}
			ids, err := collectUserIDs(ctx, tx, relocateSurvivorsSQL, treeID, users, parents, positions, depths, at)
			if err != nil {
				where := chunkRange(lo, hi, len(r.Relocated))
				if c := conflictError(err); c != nil {
					return fmt.Errorf("relocate rows in tree %s, %s: %w: %w", treeID, where, c, err)
				}
				return fmt.Errorf("relocate rows in tree %s, %s: %w", treeID, where, err)
			}
			for _, id := range ids {
				moved[id] = struct{}{}
			}
		}
		if len(moved) != len(r.Relocated) {
			return fmt.Errorf("relocating %d rows in tree %s updated %d active rows",
				len(r.Relocated), treeID, len(moved))
		}
	}
	return nil
}

// relocationsAlreadyHeld reports whether every relocated row already holds its
// parent, slot and depth, reading at most chunk rows per statement.
func relocationsAlreadyHeld(ctx context.Context, tx pgx.Tx, treeID string, relocated []RelocatedNode, chunk int) (bool, error) {
	var held int64
	for lo := 0; lo < len(relocated); lo += chunk {
		hi := min(lo+chunk, len(relocated))
		users := make([]string, hi-lo)
		parents := make([]string, hi-lo)
		positions := make([]*int, hi-lo)
		depths := make([]int, hi-lo)
		for i, m := range relocated[lo:hi] {
			users[i], parents[i], positions[i], depths[i] = m.UserID, m.ParentID, m.Position, m.Depth
		}
		var n int64
		if err := tx.QueryRow(ctx, relocationsHeldSQL, treeID, users, parents, positions, depths).Scan(&n); err != nil {
			return false, fmt.Errorf("read held relocations in tree %s, %s: %w", treeID, chunkRange(lo, hi, len(relocated)), err)
		}
		held += n
	}
	return held == int64(len(relocated)), nil
}

// collectUserIDs runs sql, which returns one user id per row, and returns those ids.
func collectUserIDs(ctx context.Context, tx pgx.Tx, sql string, args ...any) ([]string, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// removalAlreadyHeld reports whether the rows removalEventID stamped in treeID
// are exactly users.
func removalAlreadyHeld(ctx context.Context, tx pgx.Tx, treeID string, users []string, removalEventID string) (bool, error) {
	rows, err := tx.Query(ctx, rowsByRemovalEventSQL, treeID, removalEventID)
	if err != nil {
		return false, fmt.Errorf("read the rows removal event %s stamped in tree %s: %w", removalEventID, treeID, err)
	}
	stamped, err := scanTreeNodes(rows)
	rows.Close()
	if err != nil {
		return false, fmt.Errorf("read the rows removal event %s stamped in tree %s: %w", removalEventID, treeID, err)
	}
	return stampsCoverExactly(stamped, users), nil
}

const softDeleteRejectedSQL = `UPDATE tree_nodes SET removed_at = $3, updated_at = $3, removed_version = $5, rejected_by_event_id = $4
		 WHERE tree_id = $1 AND id = $2 AND removed_at IS NULL`

func (s *PostgresTreeStore) ProjectRejection(ctx context.Context, treeID, rejectedEventID, rejectionEventID string,
	eventVersion int64) error {
	return s.project(ctx, treeID, eventVersion, func(tx pgx.Tx) error {
		at, err := tombstoneTime(ctx, tx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, softDeleteRejectedSQL, treeID, rejectedEventID, at, rejectionEventID, eventVersion); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, reopenTankSQL, treeID, rejectedEventID); err != nil {
			return fmt.Errorf("reopen the holding-tank entry event %s closed in tree %s: %w", rejectedEventID, treeID, err)
		}
		return nil
	})
}

const tankDropAppliedSQL = `SELECT EXISTS (SELECT 1 FROM holding_tank
		 WHERE tree_id = $1 AND user_id = $2 AND left_by_event_id = $3)`

func (s *PostgresTreeStore) ProjectTankDrop(ctx context.Context, treeID, userID, eventID string, eventVersion int64) error {
	return s.project(ctx, treeID, eventVersion, func(tx pgx.Tx) error {
		var applied bool
		if err := tx.QueryRow(ctx, tankDropAppliedSQL, treeID, userID, eventID).Scan(&applied); err != nil {
			return fmt.Errorf("look for the holding-tank entry event %s left for %s in tree %s: %w", eventID, userID, treeID, err)
		}
		if applied {
			return nil
		}
		tag, err := tx.Exec(ctx, leaveTankSQL, treeID, userID, eventID)
		if err != nil {
			return fmt.Errorf("close the holding-tank entry of %s in tree %s: %w", userID, treeID, err)
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("%w: user %s in tree %s, event %s", ErrNoActiveTankEntry, userID, treeID, eventID)
		}
		return nil
	})
}

const holdingTankSQL = `SELECT user_id::text, COALESCE(sponsor_id::text, ''), enrolled_at, first_placed_version, entered_version
		 FROM holding_tank
		 WHERE tree_id = $1 AND left_at IS NULL AND ($2::uuid IS NULL OR sponsor_id = $2::uuid)`

func (s *PostgresTreeStore) HoldingTank(ctx context.Context, treeID string, sponsorID *string, order TankOrder) ([]TankEntry, error) {
	if err := refuseNilOrder(treeID, order); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, holdingTankSQL, treeID, sponsorID)
	if err != nil {
		return nil, err
	}
	entries, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (TankEntry, error) {
		var e TankEntry
		var enrolledAt time.Time
		err := row.Scan(&e.UserID, &e.SponsorID, &enrolledAt, &e.FirstPlacedVersion, &e.EnteredVersion)
		e.EnrolledAt = enrolledAt.Unix()
		return e, err
	})
	if err != nil {
		return nil, err
	}
	return SortTank(entries, order), nil
}

const inHoldingTankSQL = `SELECT EXISTS (SELECT 1 FROM holding_tank WHERE tree_id = $1 AND user_id = $2 AND left_at IS NULL)`

func (s *PostgresTreeStore) InHoldingTank(ctx context.Context, treeID, userID string) (bool, error) {
	var held bool
	err := s.pool.QueryRow(ctx, inHoldingTankSQL, treeID, userID).Scan(&held)
	return held, err
}

const tankEnrollmentSQL = `SELECT enrolled_at FROM holding_tank WHERE tree_id = $1 AND user_id = $2 AND left_at IS NULL`

func (s *PostgresTreeStore) TankEnrollment(ctx context.Context, treeID, userID string) (time.Time, bool, error) {
	var at time.Time
	err := s.pool.QueryRow(ctx, tankEnrollmentSQL, treeID, userID).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	return at.UTC(), true, nil
}

const tankedBySQL = `SELECT user_id::text, sponsor_id::text, enrolled_at FROM holding_tank
		 WHERE tree_id = $1 AND entered_by_event_id = $2 ORDER BY holding_tank.user_id`

func (s *PostgresTreeStore) TankedBy(ctx context.Context, treeID, eventID string) ([]TankedUser, error) {
	rows, err := s.pool.Query(ctx, tankedBySQL, treeID, eventID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (TankedUser, error) {
		var u TankedUser
		err := row.Scan(&u.UserID, &u.SponsorID, &u.EnrolledAt)
		u.EnrolledAt = u.EnrolledAt.UTC()
		return u, err
	})
}

const sponsorOfSQL = `SELECT sponsor_id::text FROM (
		   (SELECT sponsor_id, 1 AS rank FROM tree_nodes
		     WHERE tree_id = $1 AND user_id = $2 AND rejected_by_event_id IS NULL
		     ORDER BY placed_version DESC LIMIT 1)
		   UNION ALL
		   SELECT sponsor_id, 2 AS rank FROM holding_tank
		     WHERE tree_id = $1 AND user_id = $2 AND left_at IS NULL
		 ) AS s WHERE sponsor_id IS NOT NULL ORDER BY rank LIMIT 1`

func (s *PostgresTreeStore) SponsorOf(ctx context.Context, treeID, userID string) (string, bool, error) {
	var sponsor string
	err := s.pool.QueryRow(ctx, sponsorOfSQL, treeID, userID).Scan(&sponsor)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return sponsor, true, nil
}

// project runs write in one transaction that refuses an event below the tree's
// projected version, and records eventVersion when it is higher.
func (s *PostgresTreeStore) project(ctx context.Context, treeID string, eventVersion int64, write func(pgx.Tx) error) error {
	if err := checkEventVersion(treeID, eventVersion); err != nil {
		return err
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Create the row, then lock it, so two first projections of one tree queue
	// on it. Without the lock, a lower version could commit after a higher one
	// and move the version back.
	if _, err := tx.Exec(ctx, createProjectionSQL, treeID); err != nil {
		return err
	}
	var projected int64
	if err := tx.QueryRow(ctx, lockProjectionSQL, treeID).Scan(&projected); err != nil {
		return err
	}
	if eventVersion < projected {
		return &ProjectionRefusedError{TreeID: treeID, EventVersion: eventVersion, ProjectedVersion: projected}
	}
	if err := write(tx); err != nil {
		return err
	}
	if eventVersion > projected {
		if _, err := tx.Exec(ctx, setProjectionSQL, treeID, eventVersion); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
