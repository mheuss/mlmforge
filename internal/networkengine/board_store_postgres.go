package networkengine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Compile-time check.
var _ BoardStore = (*PostgresBoardStore)(nil)

// PostgresBoardStore is a BoardStore backed by PostgreSQL.
type PostgresBoardStore struct {
	pool *pgxpool.Pool
}

func NewPostgresBoardStore(pool *pgxpool.Pool) *PostgresBoardStore {
	return &PostgresBoardStore{pool: pool}
}

const (
	boardPlanRowSQL = `SELECT projected_version, width, height, re_entry_enabled, re_entry_position, max_cascade_depth,
		 max_seats_per_person, sponsor_tree_id::text, created_at, next_board_seq FROM board_plans WHERE structure_id = $1`
	openBoardsSQL = `SELECT board_id::text, seq, parent_board_id::text, created_at, last_activity_at FROM boards
		 WHERE structure_id = $1 AND closed_version IS NULL ORDER BY created_at, seq`
	activeBoardSeatsSQL = `SELECT board_id::text, user_id::text FROM board_seats
		 WHERE structure_id = $1 AND left_version IS NULL ORDER BY board_id, seated_version, seated_step, seated_index`
	activeBoardMembersSQL = `SELECT user_id::text, sponsor_id::text FROM board_members
		 WHERE structure_id = $1 AND left_version IS NULL ORDER BY board_members.user_id`

	savedBoardCyclesSQL = `SELECT structure_id, board_id::text, user_id::text, new_board_ids::text[], re_entry_board_id::text, outcome
		 FROM board_cycles WHERE structure_id = $1 AND cycled_at >= $2 AND cycled_at < $3 ORDER BY version, cycle_index`

	insertBoardPlanSQL = `INSERT INTO board_plans (structure_id, width, height, re_entry_enabled, re_entry_position, max_cascade_depth,
		 max_seats_per_person, sponsor_tree_id, next_board_seq, projected_version, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 1, 1, $9) ON CONFLICT (structure_id) DO NOTHING`
	insertBoardsSQL = `INSERT INTO boards (structure_id, board_id, seq, parent_board_id, created_at, last_activity_at, opened_version)
		 SELECT $1, b.board_id, b.seq, $4, $5, $5, $6 FROM unnest($2::text[]::uuid[], $3::bigint[]) AS b(board_id, seq)`
	touchBoardSQL = `UPDATE boards SET last_activity_at = $3
		 WHERE structure_id = $1 AND board_id = $2 AND closed_version IS NULL`
	closeBoardSQL = `UPDATE boards SET closed_version = $3, close_reason = $4
		 WHERE structure_id = $1 AND board_id = $2 AND closed_version IS NULL`
	nextBoardSeqSQL = `UPDATE board_plans SET next_board_seq = $2::bigint + $3::bigint
		 WHERE structure_id = $1 AND next_board_seq = $2::bigint`
	insertBoardSeatsSQL = `INSERT INTO board_seats (structure_id, board_id, seated_version, seated_step, seated_index, user_id)
		 SELECT $1, $2, $3, $4, p.place - 1, p.user_id FROM unnest($5::text[]::uuid[]) WITH ORDINALITY AS p(user_id, place)`
	leaveBoardSeatSQL = `UPDATE board_seats SET left_version = $4
		 WHERE structure_id = $1 AND board_id = $2 AND user_id = $3 AND left_version IS NULL`
	leaveBoardSQL = `UPDATE board_seats SET left_version = $3
		 WHERE structure_id = $1 AND board_id = $2 AND left_version IS NULL`
	insertBoardMemberSQL = `INSERT INTO board_members (structure_id, user_id, joined_version, sponsor_id, joined_at)
		 VALUES ($1, $2, $3, $4, $5)`
	leaveBoardMemberSQL = `UPDATE board_members SET left_version = $3, leave_reason = $4
		 WHERE structure_id = $1 AND user_id = $2 AND left_version IS NULL`
	insertBoardCycleSQL = `INSERT INTO board_cycles (structure_id, version, cycle_index, event_id, board_id, user_id, outcome,
		 re_entry_board_id, new_board_ids, cycled_at) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9::text[]::uuid[], $10)`
)

// The reasons a member row closes with.
const (
	leaveReasonRemoved    = "removed"
	leaveReasonCompressed = "compressed"
	leaveReasonFinished   = "finished"
)

func (s *PostgresBoardStore) ProjectedVersion(ctx context.Context, structureID string) (int64, bool, error) {
	var version int64
	err := s.pool.QueryRow(ctx, `SELECT projected_version FROM board_plans WHERE structure_id = $1`, structureID).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	return version, err == nil, err
}

func (s *PostgresBoardStore) CountMembers(ctx context.Context, structureID string) (int, error) {
	var count int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM board_members WHERE structure_id = $1 AND left_version IS NULL`, structureID).Scan(&count)
	return count, err
}

func (s *PostgresBoardStore) ProjectedRows(ctx context.Context, structureID string) (int64, *BoardPlanRows, error) {
	// One snapshot for every read. A projection committing between two separate
	// reads would pair an old version with newer rows.
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var version int64
	var rows BoardPlanRows
	var createdAt time.Time
	p := &rows.Settings
	err = tx.QueryRow(ctx, boardPlanRowSQL, structureID).Scan(&version, &p.Width, &p.Height, &p.Rules.ReEntryEnabled,
		&p.Rules.ReEntryPosition, &p.Rules.MaxCascadeDepth, &p.MaxSeatsPerPerson, &p.SponsorTreeID, &createdAt, &rows.NextBoardSeq)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil, nil
	}
	if err != nil {
		return 0, nil, err
	}
	p.CreatedAt = createdAt.Unix()
	if rows.Boards, err = readOpenBoards(ctx, tx, structureID); err != nil {
		return 0, nil, err
	}
	members, err := tx.Query(ctx, activeBoardMembersSQL, structureID)
	if err != nil {
		return 0, nil, err
	}
	if rows.Members, err = pgx.CollectRows(members, pgx.RowToStructByPos[BoardMember]); err != nil {
		return 0, nil, err
	}
	return version, &rows, tx.Commit(ctx)
}

// readOpenBoards reads the open boards and the people seated on them.
func readOpenBoards(ctx context.Context, tx pgx.Tx, structureID string) ([]BoardState, error) {
	open, err := tx.Query(ctx, openBoardsSQL, structureID)
	if err != nil {
		return nil, err
	}
	places := map[string]int{}
	boards, err := pgx.CollectRows(open, func(row pgx.CollectableRow) (BoardState, error) {
		var b BoardState
		var createdAt, activeAt time.Time
		err := row.Scan(&b.BoardID, &b.Seq, &b.ParentBoardID, &createdAt, &activeAt)
		b.CreatedAt, b.LastActivityAt = createdAt.Unix(), activeAt.Unix()
		places[b.BoardID] = len(places)
		return b, err
	})
	if err != nil {
		return nil, err
	}
	seats, err := tx.Query(ctx, activeBoardSeatsSQL, structureID)
	if err != nil {
		return nil, err
	}
	var boardID, userID string
	_, err = pgx.ForEachRow(seats, []any{&boardID, &userID}, func() error {
		at, found := places[boardID]
		if !found {
			return fmt.Errorf("%s has an active seat on board %s of board plan %s, and no open board has that ID", userID, boardID, structureID)
		}
		boards[at].UserIDs = append(boards[at].UserIDs, userID)
		return nil
	})
	return boards, err
}

func (s *PostgresBoardStore) ProjectCreated(ctx context.Context, structureID string, p boardPlanSettings) error {
	createdAt := time.Unix(p.CreatedAt, 0).UTC()
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, insertBoardPlanSQL, structureID, p.Width, p.Height, p.Rules.ReEntryEnabled, p.Rules.ReEntryPosition,
			p.Rules.MaxCascadeDepth, p.MaxSeatsPerPerson, p.SponsorTreeID, createdAt)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		_, err = tx.Exec(ctx, insertBoardsSQL, structureID, []string{p.FirstBoardID}, []int64{0}, nil, createdAt, 1)
		return err
	})
}

func (s *PostgresBoardStore) ProjectChange(ctx context.Context, structureID string, c storedBoardChange) error {
	// Whole seconds, so boards opened in the same second tie on time.
	c.at = time.Unix(c.at.Unix(), 0).UTC()
	statements, err := boardStatements(structureID, c)
	if err != nil {
		return fmt.Errorf("project the event at version %d in board plan %s: %w", c.version, structureID, err)
	}
	return s.project(ctx, structureID, c.version-1, c.version, func(tx pgx.Tx) error {
		for batch := range slices.Chunk(statements, boardBatchSize) {
			if err := runBoardStatements(ctx, tx, batch); err != nil {
				return fmt.Errorf("project the event at version %d in board plan %s: %w", c.version, structureID, err)
			}
		}
		return nil
	})
}

func (s *PostgresBoardStore) ProjectRejection(ctx context.Context, structureID string, eventVersion int64) error {
	// The rejected event wrote no rows, so the projected version is still the one before it.
	return s.project(ctx, structureID, eventVersion-2, eventVersion, func(pgx.Tx) error { return nil })
}

// project runs write in one transaction that moves the projected version from
// from to eventVersion. It changes nothing when eventVersion is already projected.
func (s *PostgresBoardStore) project(ctx context.Context, structureID string, from, eventVersion int64, write func(pgx.Tx) error) error {
	return pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var projected int64
		err := tx.QueryRow(ctx, `SELECT projected_version FROM board_plans WHERE structure_id = $1 FOR UPDATE`, structureID).Scan(&projected)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("board plan %s has no board_plans row; the event at version %d was not projected", structureID, eventVersion)
		}
		if err != nil {
			return err
		}
		if projected >= eventVersion {
			return nil
		}
		if projected != from {
			return fmt.Errorf("board plan %s has projected version %d, not %d; the event at version %d was not projected",
				structureID, projected, from, eventVersion)
		}
		if err := write(tx); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE board_plans SET projected_version = $2 WHERE structure_id = $1`, structureID, eventVersion)
		return err
	})
}

// boardBatchSize is how many statements one round trip carries.
const boardBatchSize = 500

// boardStatement is one statement of a projection, and how many rows it must change.
type boardStatement struct {
	part  string // the part of the event it stores
	table string
	want  int
	sql   string
	args  []any
}

// runBoardStatements sends statements in one batch, and refuses one that changed another number of rows than it must.
func runBoardStatements(ctx context.Context, tx pgx.Tx, statements []boardStatement) (err error) {
	batch := &pgx.Batch{}
	for _, s := range statements {
		batch.Queue(s.sql, s.args...)
	}
	results := tx.SendBatch(ctx, batch)
	defer func() {
		if closeErr := results.Close(); err == nil {
			err = closeErr
		}
	}()
	for _, s := range statements {
		tag, err := results.Exec()
		if err != nil {
			return fmt.Errorf("%s: %w", s.part, err)
		}
		if changed := tag.RowsAffected(); changed != int64(s.want) {
			return fmt.Errorf("%s: a statement changed %d %s rows, not %d", s.part, changed, s.table, s.want)
		}
	}
	return nil
}

// boardStatements returns the statements that store c, in order.
func boardStatements(structureID string, c storedBoardChange) ([]boardStatement, error) {
	p := boardProjection{structureID: structureID, c: c}
	// The joiner's row is written before any step that can close a member row.
	if j := c.change.Joined; j != nil {
		p.add("the joiner", "board_members", 1, insertBoardMemberSQL, structureID, j.UserID, c.version, j.SponsorID, c.at)
	}
	cycled := 0
	for i, step := range c.change.Steps {
		part := fmt.Sprintf("step %d (%s)", i, step.Kind)
		switch step.Kind {
		case BoardStepSeat:
			p.add(part, "boards", 1, touchBoardSQL, structureID, step.BoardID, c.at)
			p.add(part, "board_seats", 1, insertBoardSeatsSQL, structureID, step.BoardID, c.version, i, []string{step.UserID})
		case BoardStepUnseat:
			reason, err := unseatReason(c.operation)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", part, err)
			}
			p.add(part, "boards", 1, touchBoardSQL, structureID, step.BoardID, c.at)
			p.add(part, "board_seats", 1, leaveBoardSeatSQL, structureID, step.BoardID, step.UserID, c.version)
			p.add(part, "board_members", 1, leaveBoardMemberSQL, structureID, step.UserID, c.version, reason)
		case BoardStepSplit:
			if cycled == len(c.change.Cycles) || len(step.NewBoards) == 0 {
				return nil, fmt.Errorf("%s has %d new boards, and the event has %d cycles", part, len(step.NewBoards), len(c.change.Cycles))
			}
			if err := p.split(part, i, step, cycled, c.change.Cycles[cycled]); err != nil {
				return nil, err
			}
			cycled++
		case BoardStepDissolve:
			p.add(part, "boards", 1, closeBoardSQL, structureID, step.BoardID, c.version, "dissolved")
			p.add(part, "board_seats", len(step.UserIDs), leaveBoardSQL, structureID, step.BoardID, c.version)
		default:
			return nil, fmt.Errorf("the store has no rows for step kind %q", step.Kind)
		}
	}
	if cycled != len(c.change.Cycles) {
		return nil, fmt.Errorf("the steps split %d boards; the event has %d cycles", cycled, len(c.change.Cycles))
	}
	if p.opened > 0 {
		// First, so a stored number that disagrees is the error reported.
		p.statements = slices.Insert(p.statements, 0, boardStatement{part: "the new boards", table: "board_plans", want: 1,
			sql: nextBoardSeqSQL, args: []any{structureID, p.lastSeq - int64(p.opened) + 1, p.opened}})
	}
	return p.statements, nil
}

// unseatReason returns the reason a person taken off a board leaves with.
func unseatReason(operation string) (string, error) {
	switch operation {
	case BoardOperationLeave:
		return leaveReasonRemoved, nil
	case BoardOperationCompress:
		return leaveReasonCompressed, nil
	}
	return "", fmt.Errorf("operation %q has no reason for a member to leave", operation)
}

// boardProjection collects the statements that store one event.
type boardProjection struct {
	structureID string
	c           storedBoardChange
	statements  []boardStatement
	opened      int   // how many new boards the splits so far made
	lastSeq     int64 // the number of the last of them
}

func (p *boardProjection) add(part, table string, want int, sql string, args ...any) {
	p.statements = append(p.statements, boardStatement{part: part, table: table, want: want, sql: sql, args: args})
}

// split stores the split at step index at, and the cycle it records.
// It refuses new boards whose numbers do not run on by one.
func (p *boardProjection) split(part string, at int, step BoardStep, index int, cycle BoardCycle) error {
	version := p.c.version
	ids, seqs, people := make([]string, 0, len(step.NewBoards)), make([]int64, 0, len(step.NewBoards)), 1
	for _, b := range step.NewBoards {
		if p.opened > 0 && b.Seq != p.lastSeq+1 {
			return fmt.Errorf("%s: new board number %d follows %d", part, b.Seq, p.lastSeq)
		}
		p.opened, p.lastSeq = p.opened+1, b.Seq
		ids, seqs, people = append(ids, b.BoardID), append(seqs, b.Seq), people+len(b.UserIDs)
	}
	p.add(part, "boards", 1, closeBoardSQL, p.structureID, step.BoardID, version, "cycled")
	p.add(part, "board_seats", people, leaveBoardSQL, p.structureID, step.BoardID, version)
	p.add(part, "boards", len(ids), insertBoardsSQL, p.structureID, ids, seqs, step.BoardID, p.c.at, version)
	for _, b := range step.NewBoards {
		p.add(part, "board_seats", len(b.UserIDs), insertBoardSeatsSQL, p.structureID, b.BoardID, version, at, nonNilList(b.UserIDs))
	}
	if cycle.Outcome == CycledMemberFinished {
		p.add(part, "board_members", 1, leaveBoardMemberSQL, p.structureID, cycle.UserID, version, leaveReasonFinished)
	}
	p.add(part, "board_cycles", 1, insertBoardCycleSQL, p.structureID, version, index, p.c.eventID, cycle.BoardID, cycle.UserID,
		cycle.Outcome, cycle.ReEntryBoardID, ids, p.c.at)
	return nil
}

func (s *PostgresBoardStore) SavedCycles(ctx context.Context, structureID string, from, to time.Time) ([]SavedBoardCycle, error) {
	rows, err := s.pool.Query(ctx, savedBoardCyclesSQL, structureID, from, to)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (SavedBoardCycle, error) {
		var c SavedBoardCycle
		err := row.Scan(&c.StructureID, &c.BoardID, &c.CycledMember, &c.NewBoards, &c.ReEntryBoard, &c.CycledMemberOutcome)
		return c, err
	})
}

func (s *PostgresBoardStore) SponsorLines(structureID, sponsorTreeID string) SponsorLines {
	return newPostgresSponsorLines(s.pool, sponsorTreeID, structureID)
}
