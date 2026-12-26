package networkengine

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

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
	first, second := uint32(1), uint32(2)
	require.NoError(t, s.ProjectChange(ctx, boardStructure, storedChange(5, BoardOperationDissolve, BoardChange{Steps: []BoardStep{
		{Kind: BoardStepDissolve, BoardID: numberedBoard(1), UserIDs: users(2, 1)},
		{Kind: BoardStepSeat, BoardID: numberedBoard(2), UserID: testUserUUID(1), Position: &first},
		{Kind: BoardStepSeat, BoardID: numberedBoard(2), UserID: testUserUUID(2), Position: &second},
	}})))

	_, boards, members := boardRowsOf(t, s)

	assert.Equal(t, []string{"#2[3 1 2]"}, boards)
	assert.Equal(t, users(1, 2, 3), members)
	assert.Equal(t, 1, countOf(t, s, `SELECT count(*) FROM boards WHERE structure_id = $1 AND close_reason = 'dissolved'`))
}

func TestPostgresBoardStore_RefusesWhatDoesNotMatchItsRows(t *testing.T) {
	ctx := context.Background()
	s := twoSeated(t)
	leaver := storedChange(4, BoardOperationLeave, BoardChange{
		Steps: []BoardStep{{Kind: BoardStepUnseat, BoardID: numberedBoard(0), UserID: testUserUUID(9)}}})
	leaver.at = writeTime.Add(time.Hour)
	_, before, err := s.ProjectedRows(ctx, boardStructure)
	require.NoError(t, err)

	assert.ErrorContains(t, s.ProjectChange(ctx, boardStructure, leaver), "changed 0 board_seats rows, not 1")
	assert.ErrorContains(t, s.ProjectChange(ctx, boardStructure, storedJoin(5, 3, nil, 2)), "has projected version 3, not 4")
	assert.ErrorContains(t, s.ProjectChange(ctx, testTreeUUID(9), storedJoin(2, 3, nil, 0)), "has no board_plans row")
	require.NoError(t, s.ProjectChange(ctx, boardStructure, storedJoin(3, 3, nil, 2)), "a version already projected")

	version, after, err := s.ProjectedRows(ctx, boardStructure)
	require.NoError(t, err)
	assert.Equal(t, int64(3), version)
	assert.Equal(t, before, after)
}

func TestPostgresBoardStore_SavedCyclesAreTheOnesInTheTimesGiven(t *testing.T) {
	ctx, start, end := context.Background(), writeTime, writeTime.Add(time.Hour)
	s := newTestBoardStore(t)
	require.NoError(t, s.ProjectCreated(ctx, boardStructure, savedBoardSettings()))
	insert := func(structureID string, version int64, index, board, person int, outcome CycledMemberOutcome, reEntry *string, at time.Time) {
		t.Helper()
		_, err := s.pool.Exec(ctx, insertBoardCycleSQL, structureID, version, index, nextEventUUID(), numberedBoard(board), testUserUUID(person),
			outcome, reEntry, []string{numberedBoard(board + 100), numberedBoard(board + 200)}, at)
		require.NoError(t, err)
	}
	settings := savedBoardSettings()
	settings.FirstBoardID = numberedBoard(8)
	require.NoError(t, s.ProjectCreated(ctx, otherBoardStructure, settings))
	insert(boardStructure, 5, 0, 5, 5, CycledMemberFinished, nil, end)
	insert(boardStructure, 4, 1, 2, 2, CycledMemberFinished, nil, end.Add(-time.Second))
	insert(boardStructure, 4, 0, 4, 4, CycledMemberReentered, ptr(numberedBoard(104)), end.Add(-time.Second))
	insert(boardStructure, 3, 0, 3, 3, CycledMemberFinished, nil, start)
	insert(boardStructure, 2, 0, 1, 1, CycledMemberFinished, nil, start.Add(-time.Second))
	insert(otherBoardStructure, 2, 0, 6, 6, CycledMemberFinished, nil, start)
	saved := func(board int, outcome CycledMemberOutcome, reEntry *string) SavedBoardCycle {
		return SavedBoardCycle{StructureID: firstTree, CycleEventDTO: CycleEventDTO{BoardID: numberedBoard(board), CycledMember: testUserUUID(board),
			NewBoards: []string{numberedBoard(board + 100), numberedBoard(board + 200)}, ReEntryBoard: reEntry, CycledMemberOutcome: outcome}}
	}

	got, err := s.SavedCycles(ctx, boardStructure, start, end)

	require.NoError(t, err)
	require.Equal(t, []SavedBoardCycle{
		saved(3, CycledMemberFinished, nil),
		saved(4, CycledMemberReentered, ptr(numberedBoard(104))),
		saved(2, CycledMemberFinished, nil),
	}, got)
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
	other, found, err := s.ProjectedVersion(ctx, otherBoardStructure)
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, int64(1), other)
	_, found, err = s.ProjectedVersion(ctx, testTreeUUID(9))
	require.NoError(t, err)
	assert.False(t, found)
	for id, want := range map[string]int{boardStructure: 2, otherBoardStructure: 0} {
		count, err := s.CountMembers(ctx, id)
		require.NoError(t, err)
		assert.Equal(t, want, count, "members of %s", id)
	}
}

func TestPostgresBoardStore_KeepsEachMembersSponsor(t *testing.T) {
	ctx := context.Background()
	s := newTestBoardStore(t)
	require.NoError(t, s.ProjectCreated(ctx, boardStructure, savedBoardSettings()))
	require.NoError(t, s.ProjectChange(ctx, boardStructure, storedJoin(2, 2, nil, 0)))
	require.NoError(t, s.ProjectChange(ctx, boardStructure, storedJoin(3, 1, ptr(testUserUUID(2)), 1)))

	_, rows, err := s.ProjectedRows(ctx, boardStructure)

	require.NoError(t, err)
	require.Equal(t, []BoardMember{{UserID: testUserUUID(1), SponsorID: ptr(testUserUUID(2))}, {UserID: testUserUUID(2)}}, rows.Members)
}

func TestPostgresBoardStore_StoresAChangeOfSeveralBatches(t *testing.T) {
	s := twoSeated(t)
	var change BoardChange
	want := users(1, 2)
	for person := 3; person <= boardBatchSize; person++ {
		at := uint32(person - 1)
		change.Steps = append(change.Steps, BoardStep{Kind: BoardStepSeat, BoardID: numberedBoard(0), UserID: testUserUUID(person), Position: &at})
		want = append(want, testUserUUID(person))
	}
	statements, err := boardStatements(boardStructure, storedChange(4, BoardOperationDissolve, change))
	require.NoError(t, err)
	require.Greater(t, len(statements), boardBatchSize)

	refused := change
	refused.Steps = append(slices.Clone(change.Steps), BoardStep{Kind: BoardStepDissolve, BoardID: numberedBoard(9)})
	later := storedChange(4, BoardOperationDissolve, refused)
	later.at = writeTime.Add(time.Hour)
	_, before, err := s.ProjectedRows(context.Background(), boardStructure)
	require.NoError(t, err)
	require.ErrorContains(t, s.ProjectChange(context.Background(), boardStructure, later), "changed 0 boards rows, not 1")
	_, after, err := s.ProjectedRows(context.Background(), boardStructure)
	require.NoError(t, err)
	require.Equal(t, before, after)

	require.NoError(t, s.ProjectChange(context.Background(), boardStructure, storedChange(4, BoardOperationDissolve, change)))

	_, rows, err := s.ProjectedRows(context.Background(), boardStructure)
	require.NoError(t, err)
	require.Equal(t, want, rows.Boards[0].UserIDs)
}

func TestPostgresBoardStore_OrdersBoardsByTheSecondTheyOpened(t *testing.T) {
	for name, tc := range map[string]struct {
		first, second time.Duration
		want          []string
	}{
		"a clock that stepped back":    {10 * time.Second, 0, []string{"#3[1]", "#4[]", "#2[3]"}},
		"two times in the same second": {900 * time.Millisecond, 100 * time.Millisecond, []string{"#2[3]", "#3[1]", "#4[]"}},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s := twoSeated(t)
			split := storedChange(4, BoardOperationJoin, cyclingChange())
			split.at = writeTime.Add(tc.first)
			require.NoError(t, s.ProjectChange(ctx, boardStructure, split))
			again := storedChange(5, BoardOperationCycleOne, BoardChange{
				Steps: []BoardStep{{Kind: BoardStepSplit, BoardID: numberedBoard(1), CycledUserID: testUserUUID(2), NewBoards: []NewBoard{
					{BoardID: numberedBoard(3), Seq: 3, UserIDs: users(1)}, {BoardID: numberedBoard(4), Seq: 4}}}},
				Cycles: []BoardCycle{{BoardID: numberedBoard(1), UserID: testUserUUID(2), Outcome: CycledMemberFinished}},
			})
			again.at = writeTime.Add(tc.second)
			require.NoError(t, s.ProjectChange(ctx, boardStructure, again))

			_, boards, _ := boardRowsOf(t, s)

			require.Equal(t, tc.want, boards)
		})
	}
}

func TestBoardStatements_RefusesACycleWithNoSplit(t *testing.T) {
	change := cyclingChange()
	change.Cycles = append(change.Cycles, change.Cycles[0])

	_, err := boardStatements(boardStructure, storedChange(4, BoardOperationJoin, change))

	require.ErrorContains(t, err, "the steps split 1 boards; the event has 2 cycles")
}

// splitsInto is a change that splits boards 0, 1 and so on. Each split makes boards with one list of numbers.
func splitsInto(numbers ...[]int64) BoardChange {
	var c BoardChange
	for i, seqs := range numbers {
		step := BoardStep{Kind: BoardStepSplit, BoardID: numberedBoard(i), CycledUserID: testUserUUID(i + 1)}
		for _, seq := range seqs {
			step.NewBoards = append(step.NewBoards, NewBoard{BoardID: numberedBoard(int(seq)), Seq: seq, UserIDs: []string{}})
		}
		c.Steps = append(c.Steps, step)
		c.Cycles = append(c.Cycles, BoardCycle{BoardID: numberedBoard(i), UserID: testUserUUID(i + 1), Outcome: CycledMemberFinished})
	}
	return c
}

func TestBoardStatements_RefusesNewBoardNumbersThatDoNotRunOn(t *testing.T) {
	for name, tc := range map[string]struct {
		numbers [][]int64
		want    string
	}{
		"a gap inside a split":          {[][]int64{{1, 3}}, "step 0 (split): new board number 3 follows 1"},
		"a gap between two splits":      {[][]int64{{1, 2}, {4, 5}}, "step 1 (split): new board number 4 follows 2"},
		"a number twice in a split":     {[][]int64{{1, 1}}, "step 0 (split): new board number 1 follows 1"},
		"a second split that goes back": {[][]int64{{3, 4}, {1, 2}}, "step 1 (split): new board number 1 follows 4"},
		"a gap inside the second split": {[][]int64{{1, 2}, {3, 5}}, "step 1 (split): new board number 5 follows 3"},
	} {
		t.Run(name, func(t *testing.T) {
			statements, err := boardStatements(boardStructure, storedChange(4, BoardOperationJoin, splitsInto(tc.numbers...)))

			require.ErrorContains(t, err, tc.want)
			require.Empty(t, statements)
		})
	}
}

func TestBoardStatements_MovesTheNextBoardNumberOnce(t *testing.T) {
	updates := func(change BoardChange) [][]any {
		statements, err := boardStatements(boardStructure, storedChange(4, BoardOperationJoin, change))
		require.NoError(t, err)
		var found [][]any
		for _, s := range statements {
			if s.table == "board_plans" {
				require.Equal(t, 1, s.want)
				found = append(found, s.args)
			}
		}
		return found
	}
	require.Equal(t, [][]any{{boardStructure, int64(3), 6}}, updates(splitsInto([]int64{3, 4}, []int64{5, 6}, []int64{7, 8})))
	require.Empty(t, updates(storedJoin(4, 3, nil, 2).change))
}

func TestPostgresBoardStore_ReportsTheNextNumberBeforeANumberInUse(t *testing.T) {
	ctx := context.Background()
	s := twoSeated(t)
	require.NoError(t, s.ProjectChange(ctx, boardStructure, storedChange(4, BoardOperationJoin, cyclingChange())))
	numberInUse := BoardChange{
		Steps: []BoardStep{{Kind: BoardStepSplit, BoardID: numberedBoard(1), CycledUserID: testUserUUID(2), NewBoards: []NewBoard{
			{BoardID: numberedBoard(7), Seq: 2, UserIDs: users(1)}, {BoardID: numberedBoard(8), Seq: 3}}}},
		Cycles: []BoardCycle{{BoardID: numberedBoard(1), UserID: testUserUUID(2), Outcome: CycledMemberFinished}},
	}

	err := s.ProjectChange(ctx, boardStructure, storedChange(5, BoardOperationCycleOne, numberInUse))

	require.ErrorContains(t, err, "the new boards: a statement changed 0 board_plans rows, not 1")
}

func nextBoardNumber(t *testing.T, s *PostgresBoardStore) int {
	t.Helper()
	return countOf(t, s, `SELECT next_board_seq FROM board_plans WHERE structure_id = $1`)
}

func TestPostgresBoardStore_KeepsTheNextBoardNumber(t *testing.T) {
	ctx := context.Background()
	s := twoSeated(t)
	require.Equal(t, 1, nextBoardNumber(t, s), "after two joins that split nothing")

	require.NoError(t, s.ProjectChange(ctx, boardStructure, storedChange(4, BoardOperationJoin, cyclingChange())))

	require.Equal(t, 3, nextBoardNumber(t, s))
	at := uint32(1)
	require.NoError(t, s.ProjectChange(ctx, boardStructure, storedChange(5, BoardOperationJoin, BoardChange{
		Steps:  []BoardStep{{Kind: BoardStepSeat, BoardID: numberedBoard(2), UserID: testUserUUID(4), Position: &at}},
		Joined: &BoardJoined{UserID: testUserUUID(4)},
	})))
	require.Equal(t, 3, nextBoardNumber(t, s), "after a join that split nothing")
}

func TestPostgresBoardStore_RefusesASplitWhenTheStoredNextNumberDisagrees(t *testing.T) {
	for _, stored := range []int{2, 5} {
		t.Run(fmt.Sprintf("stored as %d", stored), func(t *testing.T) {
			ctx := context.Background()
			s := twoSeated(t)
			_, err := s.pool.Exec(ctx, `UPDATE board_plans SET next_board_seq = $2 WHERE structure_id = $1`, boardStructure, stored)
			require.NoError(t, err)

			err = s.ProjectChange(ctx, boardStructure, storedChange(4, BoardOperationJoin, cyclingChange()))

			require.ErrorContains(t, err, "the new boards: a statement changed 0 board_plans rows, not 1")
			version, boards, _ := boardRowsOf(t, s)
			require.Equal(t, int64(3), version)
			require.Equal(t, []string{"#0[1 2]"}, boards)
			require.Equal(t, stored, nextBoardNumber(t, s))
		})
	}
}
