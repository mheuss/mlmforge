package networkengine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

// sponsorLinesStore is a tree store and the sponsor lines it gives.
type sponsorLinesStore struct {
	TreeStore
	lines func(treeID string, recorded map[string]string) SponsorLines
}

func TestMemorySponsorLines(t *testing.T) {
	runSponsorLinesSuite(t, func(*testing.T) sponsorLinesStore {
		store := NewMemoryTreeStore()
		return sponsorLinesStore{store, func(treeID string, recorded map[string]string) SponsorLines {
			return newMemorySponsorLines(store, treeID, recordedIn(recorded))
		}}
	})
}

func TestPostgresSponsorLines(t *testing.T) {
	runSponsorLinesSuite(t, func(t *testing.T) sponsorLinesStore {
		store := newTestPostgresTreeStore(t)
		return sponsorLinesStore{store, func(treeID string, recorded map[string]string) SponsorLines {
			for person, sponsor := range recorded {
				recordSponsor(t, store.pool, person, sponsor)
			}
			return newPostgresSponsorLines(store.pool, treeID, boardStructure)
		}}
	})
}

// wholeLine is a sponsor line with everyone above read.
type wholeLine struct {
	InTree    bool
	SponsorID string
	Above     []string
}

// wholeLineOf reads everyone on a line.
func wholeLineOf(line SponsorLine) (wholeLine, error) {
	above, err := aboveOf(line)
	return wholeLine{InTree: line.InTree, SponsorID: line.SponsorID, Above: above}, err
}

// aboveOf reads everyone above a person.
func aboveOf(line SponsorLine) ([]string, error) {
	var above []string
	for sponsor, err := range line.Above {
		if err != nil {
			return nil, err
		}
		above = append(above, sponsor)
	}
	return above, nil
}

// recordSponsor stores an active member of boardStructure, with no sponsor when sponsor is empty.
func recordSponsor(t *testing.T, pool *pgxpool.Pool, person, sponsor string) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `INSERT INTO board_members (structure_id, user_id, joined_version, sponsor_id, joined_at)
		VALUES ($1, $2, 1, NULLIF($3, '')::uuid, now())`, boardStructure, person, sponsor)
	require.NoError(t, err)
}

func runSponsorLinesSuite(t *testing.T, newStore func(t *testing.T) sponsorLinesStore) {
	ctx := context.Background()
	tree := testTreeUUID(1)
	place := func(t *testing.T, s sponsorLinesStore, id, person, depth int, sponsor *string, version int64) {
		t.Helper()
		row := makeUUIDNode(testNodeUUID(id), tree, testUserUUID(person), depth, nil, sponsor, nil)
		if depth > 0 {
			row.ParentID = ptr(testUserUUID(1))
		}
		row.PlacedVersion = version
		require.NoError(t, insertRow(ctx, s.TreeStore, row))
	}
	// company places 1 at the top, 2 under 1, 3 under 2 and 4 under 3.
	company := func(t *testing.T) sponsorLinesStore {
		t.Helper()
		s := newStore(t)
		place(t, s, 1, 1, 0, nil, 1)
		for p := 2; p <= 4; p++ {
			place(t, s, p, p, p-1, ptr(testUserUUID(p-1)), int64(p))
		}
		return s
	}
	whole := func(t *testing.T, line SponsorLine) wholeLine {
		t.Helper()
		got, err := wholeLineOf(line)
		require.NoError(t, err)
		return got
	}
	linesOf := func(t *testing.T, lines SponsorLines, people ...int) []wholeLine {
		t.Helper()
		got, err := lines.LinesOf(ctx, users(people...)...)
		require.NoError(t, err)
		var all []wholeLine
		for _, line := range got {
			all = append(all, whole(t, line))
		}
		return all
	}
	// joinerLinesOf asks for each person's line as if they were joining.
	joinerLinesOf := func(t *testing.T, lines SponsorLines, people ...int) []wholeLine {
		t.Helper()
		var all []wholeLine
		for _, person := range users(people...) {
			line, err := lines.JoinerLine(ctx, person)
			require.NoError(t, err)
			all = append(all, whole(t, line))
		}
		return all
	}
	in := func(sponsor int, above ...int) wholeLine {
		line := wholeLine{InTree: true}
		if sponsor != 0 {
			line.SponsorID = testUserUUID(sponsor)
		}
		if len(above) > 0 {
			line.Above = users(above...)
		}
		return line
	}
	out := func(sponsor int, above ...int) wholeLine {
		line := in(sponsor, above...)
		line.InTree = false
		return line
	}

	t.Run("a line runs from the sponsor to the root", func(t *testing.T) {
		lines := company(t).lines(tree, nil)
		defer lines.Close(ctx)
		require.Equal(t, []wholeLine{in(3, 3, 2, 1), in(0), in(1, 1)}, joinerLinesOf(t, lines, 4, 1, 2))
	})
	t.Run("a person asked for twice gets the line twice", func(t *testing.T) {
		lines := company(t).lines(tree, nil)
		defer lines.Close(ctx)
		require.Equal(t, []wholeLine{in(1, 1), in(1, 1)}, joinerLinesOf(t, lines, 2, 2))
	})
	t.Run("a person the tree never held has no line", func(t *testing.T) {
		lines := company(t).lines(tree, nil)
		defer lines.Close(ctx)
		require.Equal(t, []wholeLine{out(0)}, joinerLinesOf(t, lines, 9))
	})
	t.Run("a person in another tree has no line", func(t *testing.T) {
		lines := company(t).lines(testTreeUUID(2), nil)
		defer lines.Close(ctx)
		require.Equal(t, []wholeLine{out(0)}, joinerLinesOf(t, lines, 4))
	})
	t.Run("a tree ID in upper case names the same tree", func(t *testing.T) {
		lines := company(t).lines(strings.ToUpper(tree), nil)
		defer lines.Close(ctx)
		require.Equal(t, []wholeLine{in(1, 1)}, joinerLinesOf(t, lines, 2))
	})
	t.Run("a root that sponsors itself has no sponsor", func(t *testing.T) {
		s := newStore(t)
		place(t, s, 1, 1, 0, ptr(testUserUUID(1)), 1)
		place(t, s, 2, 2, 1, ptr(testUserUUID(1)), 2)
		lines := s.lines(tree, nil)
		defer lines.Close(ctx)
		require.Equal(t, []wholeLine{in(0), in(1, 1)}, joinerLinesOf(t, lines, 1, 2))
	})
	t.Run("a line passes people who left", func(t *testing.T) {
		s := company(t)
		require.NoError(t, tombstoneUser(ctx, s.TreeStore, tree, testUserUUID(3)))
		require.NoError(t, tombstoneUser(ctx, s.TreeStore, tree, testUserUUID(2)))
		lines := s.lines(tree, nil)
		defer lines.Close(ctx)
		require.Equal(t, []wholeLine{in(3, 1), out(2, 1)}, joinerLinesOf(t, lines, 4, 3))
	})
	t.Run("a line stops at a sponsor the tree never held", func(t *testing.T) {
		s := company(t)
		place(t, s, 5, 5, 1, ptr(testUserUUID(9)), 5)
		lines := s.lines(tree, nil)
		defer lines.Close(ctx)
		require.Equal(t, []wholeLine{in(9)}, joinerLinesOf(t, lines, 5))
	})
	t.Run("a person who came back has their new sponsor", func(t *testing.T) {
		s := company(t)
		require.NoError(t, tombstoneUser(ctx, s.TreeStore, tree, testUserUUID(4)))
		place(t, s, 5, 4, 1, ptr(testUserUUID(1)), 5)
		lines := s.lines(tree, nil)
		defer lines.Close(ctx)
		require.Equal(t, []wholeLine{in(1, 1)}, joinerLinesOf(t, lines, 4))
	})
	t.Run("a person who left twice has their last sponsor", func(t *testing.T) {
		s := company(t)
		require.NoError(t, tombstoneUser(ctx, s.TreeStore, tree, testUserUUID(4)))
		place(t, s, 5, 4, 1, ptr(testUserUUID(1)), 5)
		require.NoError(t, tombstoneUser(ctx, s.TreeStore, tree, testUserUUID(4)))
		lines := s.lines(tree, nil)
		defer lines.Close(ctx)
		require.Equal(t, []wholeLine{out(1, 1)}, joinerLinesOf(t, lines, 4))
	})
	t.Run("a rejected placement does not count", func(t *testing.T) {
		s := company(t)
		require.NoError(t, tombstoneUser(ctx, s.TreeStore, tree, testUserUUID(4)))
		place(t, s, 5, 4, 1, ptr(testUserUUID(1)), 5)
		place(t, s, 6, 6, 1, ptr(testUserUUID(1)), 6)
		require.NoError(t, s.ProjectRejection(ctx, tree, testNodeUUID(5), testNodeUUID(90), 7))
		require.NoError(t, s.ProjectRejection(ctx, tree, testNodeUUID(6), testNodeUUID(91), 8))
		lines := s.lines(tree, nil)
		defer lines.Close(ctx)
		require.Equal(t, []wholeLine{out(3, 3, 2, 1), out(0)}, joinerLinesOf(t, lines, 4, 6))
	})
	t.Run("later requests see the tree as the first one did", func(t *testing.T) {
		s := company(t)
		lines := s.lines(tree, nil)
		defer lines.Close(ctx)
		joinerLinesOf(t, lines, 1)
		require.NoError(t, tombstoneUser(ctx, s.TreeStore, tree, testUserUUID(3)))
		require.Equal(t, []wholeLine{in(3, 3, 2, 1)}, joinerLinesOf(t, lines, 4))

		fresh := s.lines(tree, nil)
		defer fresh.Close(ctx)
		require.Equal(t, []wholeLine{in(3, 2, 1)}, joinerLinesOf(t, fresh, 4))
	})
	t.Run("a loop is an error", func(t *testing.T) {
		s := company(t)
		place(t, s, 5, 5, 1, ptr(testUserUUID(6)), 5)
		place(t, s, 6, 6, 1, ptr(testUserUUID(5)), 6)
		lines := s.lines(tree, nil)
		defer lines.Close(ctx)
		line, err := lines.JoinerLine(ctx, testUserUUID(5))
		require.NoError(t, err)
		_, err = aboveOf(line)
		require.EqualError(t, err, "the sponsor line of "+testUserUUID(5)+" reaches "+testUserUUID(6)+" twice")
	})
	t.Run("a line is climbed only as far as it is read", func(t *testing.T) {
		s := company(t)
		place(t, s, 5, 5, 1, ptr(testUserUUID(6)), 5)
		place(t, s, 6, 6, 1, ptr(testUserUUID(5)), 6)
		lines := s.lines(tree, nil)
		defer lines.Close(ctx)
		line, err := lines.JoinerLine(ctx, testUserUUID(5))
		require.NoError(t, err)
		for sponsor, err := range line.Above {
			require.NoError(t, err)
			require.Equal(t, testUserUUID(6), sponsor)
			break
		}
	})
	t.Run("a loop among people who left is an error", func(t *testing.T) {
		s := company(t)
		place(t, s, 5, 5, 1, ptr(testUserUUID(6)), 5)
		place(t, s, 6, 6, 1, ptr(testUserUUID(5)), 6)
		place(t, s, 7, 7, 1, ptr(testUserUUID(5)), 7)
		require.NoError(t, tombstoneUser(ctx, s.TreeStore, tree, testUserUUID(5)))
		require.NoError(t, tombstoneUser(ctx, s.TreeStore, tree, testUserUUID(6)))
		lines := s.lines(tree, nil)
		defer lines.Close(ctx)
		line, err := lines.JoinerLine(ctx, testUserUUID(7))
		require.NoError(t, err)
		_, err = aboveOf(line)
		require.EqualError(t, err, "the sponsor line of "+testUserUUID(7)+" reaches "+testUserUUID(5)+" twice")
	})
	t.Run("a seated person's line starts at their recorded sponsor", func(t *testing.T) {
		s := company(t)
		place(t, s, 5, 5, 1, ptr(testUserUUID(1)), 5)
		require.NoError(t, tombstoneUser(ctx, s.TreeStore, tree, testUserUUID(3)))
		lines := s.lines(tree, map[string]string{testUserUUID(4): testUserUUID(5), testUserUUID(5): testUserUUID(3), testUserUUID(2): "", testUserUUID(1): ""})
		defer lines.Close(ctx)
		require.Equal(t, []wholeLine{in(5, 5, 1), in(3, 2, 1), in(0), in(0)}, linesOf(t, lines, 4, 5, 2, 1))
	})
	t.Run("a person with no recorded sponsor entry is an error", func(t *testing.T) {
		lines := company(t).lines(tree, map[string]string{testUserUUID(4): testUserUUID(3)})
		defer lines.Close(ctx)
		_, err := lines.LinesOf(ctx, users(4, 2)...)
		require.EqualError(t, err, "read sponsor lines: person "+testUserUUID(2)+" has no recorded sponsor entry")
	})
	t.Run("a joiner keeps the tree's sponsor for the rest of the change", func(t *testing.T) {
		lines := company(t).lines(tree, nil)
		defer lines.Close(ctx)
		joinerLinesOf(t, lines, 3)
		require.Equal(t, []wholeLine{in(2, 2, 1)}, linesOf(t, lines, 3))
	})
	t.Run("a person with a line from their recorded sponsor cannot join", func(t *testing.T) {
		lines := company(t).lines(tree, map[string]string{testUserUUID(4): testUserUUID(1)})
		defer lines.Close(ctx)
		require.Equal(t, []wholeLine{in(1, 1)}, linesOf(t, lines, 4))
		_, err := lines.JoinerLine(ctx, testUserUUID(4))
		require.EqualError(t, err, "read sponsor lines: person "+testUserUUID(4)+" already has a line from their recorded sponsor")
		require.Equal(t, []wholeLine{in(1, 1)}, linesOf(t, lines, 4))
	})
	t.Run("a line passes the person it is for", func(t *testing.T) {
		lines := company(t).lines(tree, map[string]string{testUserUUID(2): testUserUUID(4)})
		defer lines.Close(ctx)
		require.Equal(t, []wholeLine{in(4, 4, 3, 1)}, linesOf(t, lines, 2))
	})
	t.Run("a line passes the person it is for when their recorded sponsor left", func(t *testing.T) {
		s := company(t)
		require.NoError(t, tombstoneUser(ctx, s.TreeStore, tree, testUserUUID(3)))
		lines := s.lines(tree, map[string]string{testUserUUID(2): testUserUUID(3)})
		defer lines.Close(ctx)
		require.Equal(t, []wholeLine{in(3, 1)}, linesOf(t, lines, 2))
	})
	t.Run("a recorded sponsor the tree never held gives no line", func(t *testing.T) {
		lines := company(t).lines(tree, map[string]string{testUserUUID(2): testUserUUID(9)})
		defer lines.Close(ctx)
		require.Equal(t, []wholeLine{in(9)}, linesOf(t, lines, 2))
	})
	t.Run("a joiner's sponsor the tree never held is reported once", func(t *testing.T) {
		s := company(t)
		place(t, s, 5, 5, 1, ptr(testUserUUID(9)), 5)
		lines := s.lines(tree, nil)
		defer lines.Close(ctx)
		joinerLinesOf(t, lines, 3, 5, 5)
		linesOf(t, lines, 5)
		require.Equal(t, []MissingSponsor{{UserID: testUserUUID(5), SponsorID: testUserUUID(9)}}, lines.MissingSponsors())
	})
	t.Run("a recorded sponsor the tree never held is reported once", func(t *testing.T) {
		s := company(t)
		require.NoError(t, tombstoneUser(ctx, s.TreeStore, tree, testUserUUID(3)))
		lines := s.lines(tree, map[string]string{testUserUUID(1): "", testUserUUID(2): testUserUUID(9), testUserUUID(4): testUserUUID(3)})
		linesOf(t, lines, 1, 2, 4, 2)
		lines.Close(ctx)
		require.Equal(t, []MissingSponsor{{UserID: testUserUUID(2), SponsorID: testUserUUID(9)}}, lines.MissingSponsors())
	})
	t.Run("a missing sponsor is reported once the line is climbed", func(t *testing.T) {
		lines := company(t).lines(tree, map[string]string{testUserUUID(2): testUserUUID(9)})
		defer lines.Close(ctx)
		_, err := lines.LinesOf(ctx, testUserUUID(2))
		require.NoError(t, err)
		require.Empty(t, lines.MissingSponsors())
		linesOf(t, lines, 2)
		require.Equal(t, []MissingSponsor{{UserID: testUserUUID(2), SponsorID: testUserUUID(9)}}, lines.MissingSponsors())
	})
	t.Run("a sponsor whose only placement was rejected is reported", func(t *testing.T) {
		s := company(t)
		place(t, s, 5, 5, 1, ptr(testUserUUID(1)), 5)
		require.NoError(t, s.ProjectRejection(ctx, tree, testNodeUUID(5), testNodeUUID(90), 6))
		lines := s.lines(tree, map[string]string{testUserUUID(2): testUserUUID(5)})
		defer lines.Close(ctx)
		linesOf(t, lines, 2)
		require.Equal(t, []MissingSponsor{{UserID: testUserUUID(2), SponsorID: testUserUUID(5)}}, lines.MissingSponsors())
	})
	t.Run("changing the missing sponsors changes only the copy", func(t *testing.T) {
		lines := company(t).lines(tree, map[string]string{testUserUUID(2): testUserUUID(9)})
		defer lines.Close(ctx)
		linesOf(t, lines, 2)
		lines.MissingSponsors()[0].UserID = "changed"
		require.Equal(t, testUserUUID(2), lines.MissingSponsors()[0].UserID)
	})
	t.Run("a read leaves out the people already known", func(t *testing.T) {
		lines := company(t).lines(tree, nil).(*cachedSponsorLines)
		defer lines.Close(ctx)
		rows, err := lines.source.readUp(ctx, users(4), users(2, 1))
		require.NoError(t, err)
		require.ElementsMatch(t, []sponsorRow{
			{userID: testUserUUID(4), sponsorID: testUserUUID(3), inTree: true},
			{userID: testUserUUID(3), sponsorID: testUserUUID(2), inTree: true},
		}, rows)
	})
	t.Run("lines that meet give each person one row", func(t *testing.T) {
		s := company(t)
		place(t, s, 5, 5, 2, ptr(testUserUUID(2)), 5)
		lines := s.lines(tree, nil).(*cachedSponsorLines)
		defer lines.Close(ctx)
		rows, err := lines.source.readUp(ctx, users(4, 5, 3), nil)
		require.NoError(t, err)
		require.Len(t, rows, 5)
	})
	t.Run("a cancelled read is an error", func(t *testing.T) {
		lines := company(t).lines(tree, nil)
		defer lines.Close(ctx)
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		_, err := lines.JoinerLine(cancelled, testUserUUID(1))
		require.ErrorIs(t, err, context.Canceled)
	})
	t.Run("a read after the lines are closed is an error", func(t *testing.T) {
		lines := company(t).lines(tree, map[string]string{testUserUUID(2): testUserUUID(1), testUserUUID(4): testUserUUID(3)})
		linesOf(t, lines, 2)
		lines.Close(ctx)
		for _, person := range users(2, 4) { // 2 was read before the close, and 4 was not
			_, err := lines.LinesOf(ctx, person)
			require.EqualError(t, err, "read sponsor lines: the lines are closed")
			_, err = lines.JoinerLine(ctx, person)
			require.EqualError(t, err, "read sponsor lines: the lines are closed")
		}
	})
	t.Run("a line given before the lines are closed can be climbed after", func(t *testing.T) {
		lines := company(t).lines(tree, nil)
		line, err := lines.JoinerLine(ctx, testUserUUID(4))
		require.NoError(t, err)
		lines.Close(ctx)
		require.Equal(t, in(3, 3, 2, 1), whole(t, line))
	})
	t.Run("lines nobody asked for can be closed", func(t *testing.T) {
		newStore(t).lines(tree, nil).Close(ctx)
	})
}

func TestPostgresSponsorLines_HoldOneConnectionUntilClosed(t *testing.T) {
	store := newTestPostgresTreeStore(t)
	ctx := context.Background()
	lines := newPostgresSponsorLines(store.pool, testTreeUUID(1), boardStructure)
	defer lines.Close(ctx)
	require.Zero(t, store.pool.Stat().AcquiredConns())
	for person := range 3 {
		_, err := lines.JoinerLine(ctx, testUserUUID(person+1))
		require.NoError(t, err)
		require.Equal(t, int32(1), store.pool.Stat().AcquiredConns())
	}
	_, err := lines.(*cachedSponsorLines).source.(*postgresSponsorRows).tx.Exec(ctx, "DELETE FROM tree_nodes")
	require.ErrorContains(t, err, "read-only transaction")
	lines.Close(ctx)
	require.Zero(t, store.pool.Stat().AcquiredConns())
}

func TestPostgresSponsorLines_TheRecordedReadOpensTheTreesTransaction(t *testing.T) {
	ctx := context.Background()
	store := newTestPostgresTreeStore(t)
	recordSponsor(t, store.pool, testUserUUID(2), testUserUUID(1))
	rows := newPostgresSponsorLines(store.pool, testTreeUUID(1), boardStructure).(*cachedSponsorLines).source.(*postgresSponsorRows)
	defer rows.close(ctx)

	recorded, err := rows.recordedSponsors(ctx, users(2, 3))
	require.NoError(t, err)
	require.Equal(t, map[string]string{testUserUUID(2): testUserUUID(1)}, recorded)
	require.Equal(t, int32(1), store.pool.Stat().AcquiredConns())

	require.NoError(t, insertRow(ctx, store, makeUUIDNode(testNodeUUID(1), testTreeUUID(1), testUserUUID(1), 0, nil, nil, nil)))
	read, err := rows.readUp(ctx, users(1), nil)
	require.NoError(t, err)
	require.Empty(t, read)
	require.Equal(t, int32(1), store.pool.Stat().AcquiredConns())
}

func TestPostgresBoardStore_SponsorLinesReadOneMomentOfTheTreeAndThePlan(t *testing.T) {
	ctx := context.Background()
	s := twoSeated(t)
	member := func(structureID string, person, sponsor int, reason *string) {
		t.Helper()
		_, err := s.pool.Exec(ctx, `INSERT INTO board_members (structure_id, user_id, joined_version, sponsor_id, joined_at, left_version, leave_reason)
			VALUES ($1, $2, 1, $3, now(), CASE WHEN $4::text IS NOT NULL THEN 2 END, $4)`, structureID, testUserUUID(person), testUserUUID(sponsor), reason)
		require.NoError(t, err)
	}
	member(boardStructure, 2, 7, ptr("removed"))
	member(boardStructure, 6, 7, ptr("removed"))
	member(otherBoardStructure, 2, 8, nil)
	require.NoError(t, insertRow(ctx, NewPostgresTreeStore(s.pool), makeUUIDNode(testNodeUUID(1), testTreeUUID(3), testUserUUID(5), 0, nil, nil, nil)))
	lines := s.SponsorLines(boardStructure, testTreeUUID(3))
	defer lines.Close(ctx)

	joiner, err := lines.JoinerLine(ctx, testUserUUID(5))
	require.NoError(t, err)
	require.True(t, joiner.InTree)
	_, err = s.pool.Exec(ctx, "UPDATE board_members SET sponsor_id = $2 WHERE user_id = $1 AND left_version IS NULL", testUserUUID(2), testUserUUID(9))
	require.NoError(t, err)

	got, err := lines.LinesOf(ctx, testUserUUID(2))
	require.NoError(t, err)
	require.Len(t, got, 1)
	line, err := wholeLineOf(got[0])
	require.NoError(t, err)
	require.Equal(t, wholeLine{SponsorID: testUserUUID(1)}, line)
	_, err = lines.LinesOf(ctx, testUserUUID(6))
	require.ErrorContains(t, err, "has no recorded sponsor entry")
	require.Equal(t, int32(1), s.pool.Stat().AcquiredConns())
	lines.Close(ctx)
	require.Zero(t, s.pool.Stat().AcquiredConns())
}

func TestCachedSponsorLines_ReadEachPersonOnce(t *testing.T) {
	var calls []string
	source := &heldSponsors{rows: sponsoredBy(map[int]int{1: 0, 2: 1, 3: 2, 4: 2, 5: 9}), calls: &calls, reads: map[string]int{}}
	asked := map[string]int{}
	lines := newCachedSponsorLines(source, func(_ context.Context, people []string) (map[string]string, error) {
		for _, p := range people {
			asked[p]++
		}
		return map[string]string{testUserUUID(2): testUserUUID(1), testUserUUID(3): testUserUUID(2), testUserUUID(4): testUserUUID(3),
			testUserUUID(5): testUserUUID(9), testUserUUID(8): "", testUserUUID(9): ""}, nil
	})
	for _, people := range [][]int{{3}, {4, 3}, {2}, {5, 8}, {8, 9, 5}} {
		_, err := lines.LinesOf(context.Background(), users(people...)...)
		require.NoError(t, err)
	}
	require.Len(t, calls, 3)
	for person, times := range source.reads {
		require.Equal(t, 1, times, "reads of %s", person)
	}
	require.Len(t, source.reads, 5)
	for person, times := range asked {
		require.Equal(t, 1, times, "requests for the recorded sponsor of %s", person)
	}
	require.Len(t, asked, 6)
}

func TestCachedSponsorLines_AFailedReadOfTheRecordedSponsorsIsAnError(t *testing.T) {
	broken := errors.New("broken")
	lines := newCachedSponsorLines(&heldSponsors{}, func(context.Context, []string) (map[string]string, error) { return nil, broken })
	_, err := lines.LinesOf(context.Background(), testUserUUID(1))
	require.ErrorIs(t, err, broken)
}

// recordedIn returns recorded sponsors from a map, which can change between requests.
func recordedIn(recorded map[string]string) RecordedSponsors {
	return func(_ context.Context, people []string) (map[string]string, error) {
		found := map[string]string{}
		for _, p := range people {
			if sponsor, seated := recorded[p]; seated {
				found[p] = sponsor
			}
		}
		return found, nil
	}
}

// heldSponsors is the sponsor rows of a company a test can set. It notes its calls in calls.
type heldSponsors struct {
	rows  map[string]sponsorRow
	calls *[]string
	reads map[string]int
}

func (h *heldSponsors) readUp(_ context.Context, people, known []string) ([]sponsorRow, error) {
	*h.calls = append(*h.calls, "read the sponsors")
	var out []sponsorRow
	for climb := slices.Clone(people); len(climb) > 0; climb = climb[1:] {
		row, found := h.rows[climb[0]]
		if !found || slices.Contains(known, row.userID) || slices.Contains(out, row) {
			continue
		}
		h.reads[row.userID]++
		out = append(out, row)
		climb = append(climb, row.sponsorID)
	}
	return out, nil
}

func (h *heldSponsors) close(context.Context) { *h.calls = append(*h.calls, "close the sponsors") }

// sponsoredBy returns a company where each key's sponsor is its value. A sponsor of 0 is none.
func sponsoredBy(sponsors map[int]int) map[string]sponsorRow {
	rows := map[string]sponsorRow{}
	for person, sponsor := range sponsors {
		row := sponsorRow{userID: testUserUUID(person), inTree: true}
		if sponsor != 0 {
			row.sponsorID = testUserUUID(sponsor)
		}
		rows[row.userID] = row
	}
	return rows
}

// users returns the IDs of numbered people.
func users(people ...int) []string {
	ids := make([]string, 0, len(people))
	for _, p := range people {
		ids = append(ids, testUserUUID(p))
	}
	return ids
}
