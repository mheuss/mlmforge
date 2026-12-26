package networkengine

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const otherBoardStructure = "7e000000-0000-4000-8000-000000000002"

func newTestBoardStore(t *testing.T) *PostgresBoardStore {
	t.Helper()
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	return NewPostgresBoardStore(pgContainer.NewPool(t))
}

func storedChange(version int64, operation string, c BoardChange) storedBoardChange {
	return storedBoardChange{version: version, eventID: nextEventUUID(), at: writeTime, operation: operation, change: c}
}

func storedJoin(version int64, person int, sponsor *string, position uint32) storedBoardChange {
	return storedChange(version, BoardOperationJoin, BoardChange{
		Steps:  []BoardStep{{Kind: BoardStepSeat, BoardID: numberedBoard(0), UserID: testUserUUID(person), Position: &position}},
		Joined: &BoardJoined{UserID: testUserUUID(person), SponsorID: sponsor},
	})
}

// twoSeated stores a board plan with people 1 and 2 on its first board, at version 3.
func twoSeated(t *testing.T) *PostgresBoardStore {
	t.Helper()
	ctx := context.Background()
	s := newTestBoardStore(t)
	settings := savedBoardSettings()
	require.NoError(t, s.ProjectCreated(ctx, boardStructure, settings))
	settings.FirstBoardID = numberedBoard(8)
	require.NoError(t, s.ProjectCreated(ctx, otherBoardStructure, settings))
	require.NoError(t, s.ProjectChange(ctx, boardStructure, storedJoin(2, 1, nil, 0)))
	require.NoError(t, s.ProjectChange(ctx, boardStructure, storedJoin(3, 2, ptr(testUserUUID(1)), 1)))
	return s
}

// boardRowsOf returns the projected version, the boards in short form, and the members' IDs.
func boardRowsOf(t *testing.T, s *PostgresBoardStore) (int64, []string, []string) {
	t.Helper()
	version, rows, err := s.ProjectedRows(context.Background(), boardStructure)
	require.NoError(t, err)
	members := []string{}
	for _, m := range rows.Members {
		members = append(members, m.UserID)
	}
	return version, boardLists(rows.state()), members
}

func leaveReasons(t *testing.T, s *PostgresBoardStore) map[string]string {
	t.Helper()
	rows, err := s.pool.Query(context.Background(),
		`SELECT user_id::text, leave_reason FROM board_members WHERE structure_id = $1 AND leave_reason IS NOT NULL`, boardStructure)
	require.NoError(t, err)
	reasons := map[string]string{}
	var user, reason string
	_, err = pgx.ForEachRow(rows, []any{&user, &reason}, func() error { reasons[user] = reason; return nil })
	require.NoError(t, err)
	return reasons
}

func countOf(t *testing.T, s *PostgresBoardStore, sql string) int {
	t.Helper()
	var n int
	require.NoError(t, s.pool.QueryRow(context.Background(), sql, boardStructure).Scan(&n))
	return n
}

func TestPostgresBoardStore_ANewPlanHasOneEmptyBoard(t *testing.T) {
	s := newTestBoardStore(t)
	ctx := context.Background()
	_, rows, err := s.ProjectedRows(ctx, boardStructure)
	require.NoError(t, err)
	require.Nil(t, rows)
	require.NoError(t, s.ProjectCreated(ctx, boardStructure, savedBoardSettings()))
	require.NoError(t, s.ProjectCreated(ctx, boardStructure, savedBoardSettings()), "a second delivery")

	version, rows, err := s.ProjectedRows(ctx, boardStructure)

	require.NoError(t, err)
	want := savedBoardSettings()
	want.FirstBoardID = ""
	assert.Equal(t, int64(1), version)
	assert.Equal(t, want, rows.Settings)
	assert.Equal(t, int64(1), rows.NextBoardSeq)
	assert.Equal(t, []string{"#0[]"}, boardLists(rows.state()))
	assert.Empty(t, rows.Members)
}

func TestPostgresBoardStore_ACycleSplitsTheBoard(t *testing.T) {
	s := twoSeated(t)
	require.NoError(t, s.ProjectChange(context.Background(), boardStructure, storedChange(4, BoardOperationJoin, cyclingChange())))

	version, boards, members := boardRowsOf(t, s)

	assert.Equal(t, int64(4), version)
	assert.Equal(t, []string{"#1[2 1]", "#2[3]"}, boards)
	assert.Equal(t, users(1, 2, 3), members)
	assert.Empty(t, leaveReasons(t, s))
	assert.Equal(t, 1, countOf(t, s, `SELECT count(*) FROM boards WHERE structure_id = $1 AND close_reason = 'cycled' AND closed_version = 4`))
	assert.Equal(t, 1, countOf(t, s, `SELECT count(*) FROM board_cycles WHERE structure_id = $1 AND version = 4 AND cycle_index = 0
		AND outcome = 'reentered' AND cardinality(new_board_ids) = 2`))
	assert.Zero(t, countOf(t, s, `SELECT count(*) FROM board_seats AS s JOIN boards AS b USING (structure_id, board_id)
		WHERE s.structure_id = $1 AND s.left_version IS NULL AND b.closed_version IS NOT NULL`))
}

func TestPostgresBoardStore_ASplitKeepsTheOrderOnATallerBoard(t *testing.T) {
	ctx := context.Background()
	s := newTestBoardStore(t)
	settings := savedBoardSettings()
	settings.Height = 2
	require.NoError(t, s.ProjectCreated(ctx, boardStructure, settings))
	require.NoError(t, s.ProjectChange(ctx, boardStructure, storedJoin(2, 1, nil, 0)))
	for person := 2; person <= 6; person++ {
		require.NoError(t, s.ProjectChange(ctx, boardStructure,
			storedJoin(int64(person+1), person, ptr(testUserUUID(1)), uint32(person-1))))
	}
	last, back := uint32(6), uint32(3)

	require.NoError(t, s.ProjectChange(ctx, boardStructure, storedChange(8, BoardOperationJoin, BoardChange{
		Steps: []BoardStep{
			{Kind: BoardStepSeat, BoardID: numberedBoard(0), UserID: testUserUUID(7), Position: &last},
			{Kind: BoardStepSplit, BoardID: numberedBoard(0), CycledUserID: testUserUUID(1), NewBoards: []NewBoard{
				{BoardID: numberedBoard(1), Seq: 1, UserIDs: users(2, 4, 5)}, {BoardID: numberedBoard(2), Seq: 2, UserIDs: users(3, 6, 7)}}},
			{Kind: BoardStepSeat, BoardID: numberedBoard(1), UserID: testUserUUID(1), Position: &back},
		},
		Cycles: []BoardCycle{{BoardID: numberedBoard(0), UserID: testUserUUID(1), Outcome: CycledMemberReentered, ReEntryBoardID: ptr(numberedBoard(1))}},
		Joined: &BoardJoined{UserID: testUserUUID(7), SponsorID: ptr(testUserUUID(1))},
	})))

	_, boards, members := boardRowsOf(t, s)
	assert.Equal(t, []string{"#1[2 4 5 1]", "#2[3 6 7]"}, boards)
	assert.Equal(t, users(1, 2, 3, 4, 5, 6, 7), members)
}

func TestPostgresBoardStore_LeaversKeepTheirReason(t *testing.T) {
	unseat := func(person int) BoardChange {
		return BoardChange{Steps: []BoardStep{{Kind: BoardStepUnseat, BoardID: numberedBoard(0), UserID: testUserUUID(person)}}}
	}
	finish := cyclingChange()
	finish.Steps, finish.Cycles[0].Outcome, finish.Cycles[0].ReEntryBoardID = finish.Steps[:2], CycledMemberFinished, nil
	for name, tc := range map[string]struct {
		change storedBoardChange
		person int
		want   string
	}{
		"a leave":       {storedChange(4, BoardOperationLeave, unseat(2)), 2, "removed"},
		"a compression": {storedChange(4, BoardOperationCompress, unseat(2)), 2, "compressed"},
		"a finish":      {storedChange(4, BoardOperationJoin, finish), 1, "finished"},
	} {
		t.Run(name, func(t *testing.T) {
			s := twoSeated(t)
			require.NoError(t, s.ProjectChange(context.Background(), boardStructure, tc.change))
			assert.Equal(t, map[string]string{testUserUUID(tc.person): tc.want}, leaveReasons(t, s))
		})
	}
}

func TestPostgresBoardStore_ADissolveSeatsPeopleAgain(t *testing.T) {
	ctx := context.Background()
	s := twoSeated(t)
	require.NoError(t, s.ProjectChange(ctx, boardStructure, storedChange(4, BoardOperationJoin, cyclingChange())))
	position := uint32(2)
	require.NoError(t, s.ProjectChange(ctx, boardStructure, storedChange(5, BoardOperationDissolve, BoardChange{Steps: []BoardStep{
		{Kind: BoardStepDissolve, BoardID: numberedBoard(2), UserIDs: users(3)},
		{Kind: BoardStepSeat, BoardID: numberedBoard(1), UserID: testUserUUID(3), Position: &position},
	}})))

	_, boards, members := boardRowsOf(t, s)

	assert.Equal(t, []string{"#1[2 1 3]"}, boards)
	assert.Equal(t, users(1, 2, 3), members)
	assert.Equal(t, 1, countOf(t, s, `SELECT count(*) FROM boards WHERE structure_id = $1 AND close_reason = 'dissolved'`))
}

func TestPostgresBoardStore_RefusesWhatDoesNotMatchItsRows(t *testing.T) {
	ctx := context.Background()
	s := twoSeated(t)
	leaver := storedChange(4, BoardOperationLeave, BoardChange{
		Steps: []BoardStep{{Kind: BoardStepUnseat, BoardID: numberedBoard(0), UserID: testUserUUID(9)}}})

	assert.ErrorContains(t, s.ProjectChange(ctx, boardStructure, leaver), "changed 0 board_seats rows, not 1")
	assert.ErrorContains(t, s.ProjectChange(ctx, boardStructure, storedJoin(5, 3, nil, 2)), "has projected version 3, not 4")
	assert.ErrorContains(t, s.ProjectChange(ctx, testTreeUUID(9), storedJoin(2, 3, nil, 0)), "has no board_plans row")
	require.NoError(t, s.ProjectChange(ctx, boardStructure, storedJoin(3, 3, nil, 2)), "a version already projected")

	version, boards, _ := boardRowsOf(t, s)
	assert.Equal(t, int64(3), version)
	assert.Equal(t, []string{"#0[1 2]"}, boards)
}

func TestPostgresBoardStore_ARejectionMovesOnlyTheVersion(t *testing.T) {
	ctx := context.Background()
	s := twoSeated(t)
	require.NoError(t, s.ProjectRejection(ctx, boardStructure, 5))
	require.ErrorContains(t, s.ProjectRejection(ctx, boardStructure, 6), "has projected version 5, not 4")

	version, boards, members := boardRowsOf(t, s)
	assert.Equal(t, int64(5), version)
	assert.Equal(t, []string{"#0[1 2]"}, boards)
	assert.Equal(t, users(1, 2), members)
	other, _, err := s.ProjectedVersion(ctx, otherBoardStructure)
	require.NoError(t, err)
	assert.Equal(t, int64(1), other)
}
