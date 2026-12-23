package networkengine

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var tankTime = time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)

// makeTankRow returns an active tank row for user, entered at enteredVersion.
func makeTankRow(tree, user string, enteredVersion int64, firstPlaced *int64) tankRow {
	return tankRow{
		treeID: tree, userID: user, entryReason: "removal",
		enrolledAt:         time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		placedVersion:      firstPlaced,
		firstPlacedVersion: firstPlaced,
		enteredVersion:     enteredVersion,
		enteredAt:          tankTime,
		enteredByEventID:   fmt.Sprintf("dddddddd-dddd-dddd-dddd-%012d", enteredVersion),
	}
}

// insertTank stores a tank row as given.
func insertTank(ctx context.Context, s TreeStore, row tankRow) error {
	switch store := s.(type) {
	case *MemoryTreeStore:
		row.sponsorID, row.leftByEventID = copyPointer(row.sponsorID), copyPointer(row.leftByEventID)
		row.placedVersion, row.firstPlacedVersion = copyPointer(row.placedVersion), copyPointer(row.firstPlacedVersion)
		row.leftAt = copyPointer(row.leftAt)
		store.tank = append(store.tank, row)
		return nil
	case *PostgresTreeStore:
		_, err := store.pool.Exec(ctx, `INSERT INTO holding_tank (tree_id, user_id, entry_reason, sponsor_id, enrolled_at,
			placed_version, first_placed_version, entered_version, entered_at, entered_by_event_id, left_at, left_by_event_id)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
			row.treeID, row.userID, row.entryReason, row.sponsorID, row.enrolledAt, row.placedVersion, row.firstPlacedVersion,
			row.enteredVersion, row.enteredAt, row.enteredByEventID, row.leftAt, row.leftByEventID)
		return err
	default:
		return fmt.Errorf("insertTank has no fixture write for store type %T", s)
	}
}

// readTank returns every tank row of tree, left ones included, ordered by entry.
func readTank(t *testing.T, s TreeStore, tree string) []tankRow {
	t.Helper()
	var out []tankRow
	switch store := s.(type) {
	case *MemoryTreeStore:
		for _, row := range store.tank {
			if row.treeID == uuidKey(tree) {
				out = append(out, row)
			}
		}
	case *PostgresTreeStore:
		rows, err := store.pool.Query(context.Background(), `SELECT tree_id::text, user_id::text, entry_reason, sponsor_id::text,
			enrolled_at, placed_version, first_placed_version, entered_version, entered_at, entered_by_event_id::text,
			left_at, left_by_event_id::text FROM holding_tank WHERE tree_id = $1`, tree)
		require.NoError(t, err)
		out, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (tankRow, error) {
			var r tankRow
			err := row.Scan(&r.treeID, &r.userID, &r.entryReason, &r.sponsorID, &r.enrolledAt, &r.placedVersion,
				&r.firstPlacedVersion, &r.enteredVersion, &r.enteredAt, &r.enteredByEventID, &r.leftAt, &r.leftByEventID)
			return r, err
		})
		require.NoError(t, err)
	default:
		require.FailNowf(t, "no tank read", "store type %T", s)
	}
	for i := range out {
		out[i].enrolledAt, out[i].enteredAt = out[i].enrolledAt.UTC(), out[i].enteredAt.UTC()
		if out[i].leftAt != nil {
			at := out[i].leftAt.UTC()
			out[i].leftAt = &at
		}
		out[i].sponsorID = copyPointer(out[i].sponsorID)
		out[i].placedVersion = copyPointer(out[i].placedVersion)
		out[i].firstPlacedVersion = copyPointer(out[i].firstPlacedVersion)
		out[i].leftByEventID = copyPointer(out[i].leftByEventID)
	}
	slices.SortFunc(out, func(a, b tankRow) int {
		return cmp.Or(cmp.Compare(a.enteredVersion, b.enteredVersion), cmp.Compare(a.userID, b.userID))
	})
	return out
}

// tankRowsOf returns user's tank rows in tree, left ones included.
func tankRowsOf(t *testing.T, s TreeStore, tree, user string) []tankRow {
	t.Helper()
	var out []tankRow
	for _, row := range readTank(t, s, tree) {
		if row.userID == uuidKey(user) {
			out = append(out, row)
		}
	}
	return out
}

// tankUsers lists the users of entries.
func tankUsers(entries []TankEntry) []string {
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.UserID
	}
	return out
}

// heldUsers returns the users in tree's tank, in v1's order.
func heldUsers(t *testing.T, s TreeStore, tree string) []string {
	t.Helper()
	entries, err := s.HoldingTank(context.Background(), tree, nil, v1TankOrder)
	require.NoError(t, err)
	return tankUsers(entries)
}

func runTreeTankSuite(t *testing.T, newStore func(t *testing.T) TreeStore) {
	t.Helper()
	tree, other := testTreeUUID(1), testTreeUUID(2)
	root, child, recruit := testUserUUID(1), testUserUUID(2), testUserUUID(3)
	ctx := context.Background()
	v := func(n int64) *int64 { return &n }

	t.Run("an insert records its event's version on the row", func(t *testing.T) {
		s := newStore(t)
		row := makeUUIDNode(testNodeUUID(1), tree, root, 0, nil, ptr(root), nil)
		row.PlacedVersion = 99

		require.NoError(t, s.ProjectInsert(ctx, row, 7))

		got, err := s.GetNode(ctx, tree, root)
		require.NoError(t, err)
		require.NotNil(t, got)
		assert.Equal(t, int64(7), got.PlacedVersion)
		assert.Nil(t, got.RemovedVersion)
		assert.Nil(t, got.RejectedByEventID)
	})

	t.Run("a removal records its version on the tombstone", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(1), tree, root, 0, nil, ptr(root), nil), 1))
		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(2), tree, child, 1, ptr(root), ptr(root), intPtr(0)), 2))

		require.NoError(t, s.ProjectChange(ctx, tree, RemovalProjection{Users: []string{child}}, testNodeUUID(9), 3))

		got, err := s.GetNodeIncludingRemoved(ctx, tree, child)
		require.NoError(t, err)
		require.NotNil(t, got)
		assert.Equal(t, int64(2), got.PlacedVersion)
		require.NotNil(t, got.RemovedVersion)
		assert.Equal(t, int64(3), *got.RemovedVersion)
		assert.Nil(t, got.RejectedByEventID)
	})

	t.Run("a rejection stamps its row with the rejection and its version", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(1), tree, root, 0, nil, ptr(root), nil), 1))
		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(2), tree, child, 1, ptr(root), ptr(root), intPtr(0)), 2))

		require.NoError(t, s.ProjectRejection(ctx, tree, testNodeUUID(2), testNodeUUID(90), 3))

		got, err := s.GetNodeIncludingRemoved(ctx, tree, child)
		require.NoError(t, err)
		require.NotNil(t, got)
		require.NotNil(t, got.RemovedVersion)
		assert.Equal(t, int64(3), *got.RemovedVersion)
		require.NotNil(t, got.RejectedByEventID)
		assert.Equal(t, testNodeUUID(90), *got.RejectedByEventID)
	})

	t.Run("the tank lists placed and never-placed users by the version that added them", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, insertTank(ctx, s, makeTankRow(tree, testUserUUID(14), 40, nil)))
		require.NoError(t, insertTank(ctx, s, makeTankRow(tree, testUserUUID(12), 50, v(45))))
		require.NoError(t, insertTank(ctx, s, makeTankRow(tree, testUserUUID(13), 60, v(3))))
		require.NoError(t, insertTank(ctx, s, makeTankRow(tree, testUserUUID(11), 70, v(41))))

		got, err := s.HoldingTank(ctx, tree, nil, v1TankOrder)

		require.NoError(t, err)
		assert.Equal(t, []string{testUserUUID(13), testUserUUID(14), testUserUUID(11), testUserUUID(12)}, tankUsers(got))
	})

	t.Run("two users one event added list by user ID", func(t *testing.T) {
		s := newStore(t)
		for _, n := range []int{22, 21, 23} {
			require.NoError(t, insertTank(ctx, s, makeTankRow(tree, testUserUUID(n), 5, nil)))
		}

		got, err := s.HoldingTank(ctx, tree, nil, v1TankOrder)

		require.NoError(t, err)
		assert.Equal(t, []string{testUserUUID(21), testUserUUID(22), testUserUUID(23)}, tankUsers(got))
	})

	t.Run("the tank lists in the order it is given", func(t *testing.T) {
		s := newStore(t)
		for _, n := range []int{22, 21, 23} {
			require.NoError(t, insertTank(ctx, s, makeTankRow(tree, testUserUUID(n), int64(n), nil)))
		}

		got, err := s.HoldingTank(ctx, tree, nil, func(a, b TankEntry) bool { return a.UserID > b.UserID })

		require.NoError(t, err)
		assert.Equal(t, []string{testUserUUID(23), testUserUUID(22), testUserUUID(21)}, tankUsers(got))
	})

	t.Run("the users one event tanked list by user ID, with those who left", func(t *testing.T) {
		s := newStore(t)
		left, leftBy := tankTime.Add(time.Hour), testNodeUUID(77)
		gone := makeTankRow(tree, testUserUUID(23), 5, v(2))
		gone.sponsorID, gone.leftAt, gone.leftByEventID = ptr(root), &left, &leftBy
		waiting := makeTankRow(tree, testUserUUID(21), 5, nil)
		waiting.enrolledAt = waiting.enrolledAt.Add(time.Minute).In(time.FixedZone("UTC+1", 3600))
		for _, row := range []tankRow{
			gone, waiting,
			makeTankRow(tree, testUserUUID(22), 6, nil),  // another event
			makeTankRow(other, testUserUUID(24), 5, nil), // another tree
		} {
			require.NoError(t, insertTank(ctx, s, row))
		}

		got, err := s.TankedBy(ctx, tree, gone.enteredByEventID)

		require.NoError(t, err)
		assert.Equal(t, []TankedUser{
			{UserID: testUserUUID(21), EnrolledAt: waiting.enrolledAt.UTC()},
			{UserID: testUserUUID(23), SponsorID: ptr(root), EnrolledAt: gone.enrolledAt},
		}, got)
		*got[1].SponsorID = "changed"
		again, err := s.TankedBy(ctx, tree, gone.enteredByEventID)
		require.NoError(t, err)
		assert.Equal(t, ptr(root), again[1].SponsorID, "after a caller changed the row it was given")
		none, err := s.TankedBy(ctx, tree, testNodeUUID(78))
		require.NoError(t, err)
		assert.Empty(t, none)
	})

	t.Run("a tank read given no order is refused", func(t *testing.T) {
		s := newStore(t)

		_, err := s.HoldingTank(ctx, tree, nil, nil)

		require.EqualError(t, err, "read the holding tank of tree "+tree+": the read was given no tank order")
	})

	t.Run("the tank read returns each entry's fields", func(t *testing.T) {
		s := newStore(t)
		row := makeTankRow(tree, child, 9, v(4))
		row.sponsorID = ptr(root)
		require.NoError(t, insertTank(ctx, s, row))
		require.NoError(t, insertTank(ctx, s, makeTankRow(tree, recruit, 8, nil)))

		got, err := s.HoldingTank(ctx, tree, nil, v1TankOrder)

		require.NoError(t, err)
		require.Equal(t, []TankEntry{
			{UserID: child, SponsorID: root, EnrolledAt: row.enrolledAt.Unix(), FirstPlacedVersion: v(4), EnteredVersion: 9},
			{UserID: recruit, EnrolledAt: row.enrolledAt.Unix(), EnteredVersion: 8},
		}, got)
		*got[0].FirstPlacedVersion = 99
		again, err := s.HoldingTank(ctx, tree, nil, v1TankOrder)
		require.NoError(t, err)
		assert.Equal(t, v(4), again[0].FirstPlacedVersion)
	})

	t.Run("the tank read skips left rows, other trees and other sponsors", func(t *testing.T) {
		s := newStore(t)
		left := makeTankRow(tree, testUserUUID(31), 4, nil)
		left.leftAt, left.leftByEventID, left.sponsorID = &tankTime, ptr(testNodeUUID(80)), ptr(root)
		mine := makeTankRow(tree, testUserUUID(32), 5, nil)
		mine.sponsorID = ptr(root)
		theirs := makeTankRow(tree, testUserUUID(33), 6, nil)
		theirs.sponsorID = ptr(child)
		none := makeTankRow(tree, testUserUUID(34), 7, nil)
		elsewhere := makeTankRow(other, testUserUUID(35), 8, nil)
		elsewhere.sponsorID = ptr(root)
		for _, row := range []tankRow{left, mine, theirs, none, elsewhere} {
			require.NoError(t, insertTank(ctx, s, row))
		}

		all, err := s.HoldingTank(ctx, tree, nil, v1TankOrder)
		require.NoError(t, err)
		sponsored, err := s.HoldingTank(ctx, tree, ptr(root), v1TankOrder)
		require.NoError(t, err)

		assert.Equal(t, []string{testUserUUID(32), testUserUUID(33), testUserUUID(34)}, tankUsers(all))
		assert.Equal(t, []string{testUserUUID(32)}, tankUsers(sponsored))
	})

	t.Run("a tank entry's enrollment reads back in UTC to the microsecond", func(t *testing.T) {
		s := newStore(t)
		row := makeTankRow(tree, child, 4, nil)
		row.enrolledAt = time.Date(2026, 1, 1, 1, 0, 0, 123456000, time.FixedZone("UTC+1", 3600))
		require.NoError(t, insertTank(ctx, s, row))

		at, found, err := s.TankEnrollment(ctx, tree, child)

		require.NoError(t, err)
		assert.True(t, found)
		assert.Equal(t, time.Date(2026, 1, 1, 0, 0, 0, 123456000, time.UTC), at)
	})

	t.Run("a user who left the tank and came back reads the active entry's enrollment", func(t *testing.T) {
		s := newStore(t)
		left := makeTankRow(tree, child, 4, nil)
		left.leftAt, left.leftByEventID = &tankTime, ptr(testNodeUUID(80))
		left.enrolledAt = time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
		active := makeTankRow(tree, child, 6, nil)
		active.enrolledAt = time.Date(2025, 7, 1, 0, 0, 0, 0, time.UTC)
		for _, row := range []tankRow{left, active} {
			require.NoError(t, insertTank(ctx, s, row))
		}

		at, found, err := s.TankEnrollment(ctx, tree, child)

		require.NoError(t, err)
		assert.True(t, found)
		assert.Equal(t, active.enrolledAt, at)
	})

	t.Run("a left entry, another tree's entry and an unknown user read no tank enrollment", func(t *testing.T) {
		s := newStore(t)
		left := makeTankRow(tree, child, 4, nil)
		left.leftAt, left.leftByEventID = &tankTime, ptr(testNodeUUID(80))
		require.NoError(t, insertTank(ctx, s, left))
		require.NoError(t, insertTank(ctx, s, makeTankRow(other, recruit, 5, nil)))

		for _, user := range []string{child, recruit, root} {
			_, found, err := s.TankEnrollment(ctx, tree, user)
			require.NoError(t, err)
			assert.False(t, found, "user %s", user)
		}
	})

	t.Run("a departed user's sponsor reads back from their tombstone", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(1), tree, root, 0, nil, ptr(root), nil), 1))
		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(2), tree, child, 1, ptr(root), ptr(root), intPtr(0)), 2))
		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(3), tree, recruit, 2, ptr(child), ptr(child), intPtr(0)), 3))
		require.NoError(t, s.ProjectChange(ctx, tree, RemovalProjection{Users: []string{recruit}}, testNodeUUID(9), 4))

		sponsor, found, err := s.SponsorOf(ctx, tree, recruit)

		require.NoError(t, err)
		assert.True(t, found)
		assert.Equal(t, child, sponsor)
	})

	t.Run("the latest placement's sponsor wins, and a rejected placement's does not", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(1), tree, root, 0, nil, ptr(root), nil), 1))
		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(2), tree, child, 1, ptr(root), ptr(root), intPtr(0)), 2))
		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(3), tree, recruit, 1, ptr(root), ptr(root), intPtr(1)), 3))
		require.NoError(t, s.ProjectChange(ctx, tree, RemovalProjection{Users: []string{recruit}}, testNodeUUID(9), 4))
		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(5), tree, recruit, 2, ptr(child), ptr(child), intPtr(0)), 5))

		sponsor, found, err := s.SponsorOf(ctx, tree, recruit)
		require.NoError(t, err)
		require.True(t, found)
		require.Equal(t, child, sponsor)

		require.NoError(t, s.ProjectRejection(ctx, tree, testNodeUUID(5), testNodeUUID(90), 6))

		sponsor, found, err = s.SponsorOf(ctx, tree, recruit)
		require.NoError(t, err)
		assert.True(t, found)
		assert.Equal(t, root, sponsor)
	})

	t.Run("a placement's sponsor wins over an active tank entry's", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(1), tree, root, 0, nil, ptr(root), nil), 1))
		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(2), tree, recruit, 1, ptr(root), ptr(root), intPtr(0)), 2))
		entry := makeTankRow(tree, recruit, 3, nil)
		entry.sponsorID = ptr(child)
		require.NoError(t, insertTank(ctx, s, entry))

		sponsor, found, err := s.SponsorOf(ctx, tree, recruit)

		require.NoError(t, err)
		assert.True(t, found)
		assert.Equal(t, root, sponsor)
	})

	t.Run("a user placed in two trees reads each tree's own sponsor", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(1), tree, root, 0, nil, ptr(root), nil), 1))
		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(2), tree, recruit, 1, ptr(root), ptr(root), intPtr(0)), 2))
		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(11), other, child, 0, nil, ptr(child), nil), 1))
		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(12), other, recruit, 1, ptr(child), ptr(child), intPtr(0)), 3))

		for id, want := range map[string]string{tree: root, other: child} {
			sponsor, found, err := s.SponsorOf(ctx, id, recruit)
			require.NoError(t, err)
			assert.True(t, found, "a sponsor in tree %s", id)
			assert.Equal(t, want, sponsor, "the sponsor in tree %s", id)
		}
	})

	t.Run("a user the tree never placed reads their tank entry's sponsor", func(t *testing.T) {
		s := newStore(t)
		left := makeTankRow(tree, recruit, 4, nil)
		left.leftAt, left.leftByEventID, left.sponsorID = &tankTime, ptr(testNodeUUID(80)), ptr(root)
		active := makeTankRow(tree, recruit, 5, nil)
		active.sponsorID = ptr(child)
		require.NoError(t, insertTank(ctx, s, left))
		require.NoError(t, insertTank(ctx, s, active))

		sponsor, found, err := s.SponsorOf(ctx, tree, recruit)
		require.NoError(t, err)
		assert.True(t, found)
		assert.Equal(t, child, sponsor)

		_, found, err = s.SponsorOf(ctx, other, recruit)
		require.NoError(t, err)
		assert.False(t, found, "SponsorOf found a sponsor in a tree that holds no row for the user")
	})
	t.Run("a tank drop leaves the user's active entry and records its version", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, insertTank(ctx, s, makeTankRow(tree, recruit, 3, v(2))))
		drop := testNodeUUID(41)

		require.NoError(t, s.ProjectTankDrop(ctx, tree, recruit, drop, 5))

		rows := readTank(t, s, tree)
		require.Len(t, rows, 1)
		require.NotNil(t, rows[0].leftAt)
		require.NotNil(t, rows[0].leftByEventID)
		assert.Equal(t, drop, *rows[0].leftByEventID)
		want := makeTankRow(tree, recruit, 3, v(2))
		want.leftAt, want.leftByEventID = rows[0].leftAt, rows[0].leftByEventID
		assert.Equal(t, want, rows[0])
		assert.Empty(t, heldUsers(t, s, tree))
		projected, found, err := s.ProjectedVersion(ctx, tree)
		require.NoError(t, err)
		assert.Equal(t, []any{int64(5), true}, []any{projected, found})
	})

	t.Run("a tank drop delivered again at its version changes nothing", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, insertTank(ctx, s, makeTankRow(tree, recruit, 3, v(2))))
		drop := testNodeUUID(41)
		require.NoError(t, s.ProjectTankDrop(ctx, tree, recruit, drop, 5))
		before := readTank(t, s, tree)

		require.NoError(t, s.ProjectTankDrop(ctx, tree, recruit, drop, 5))

		assert.Equal(t, before, readTank(t, s, tree))
		projected, _, err := s.ProjectedVersion(ctx, tree)
		require.NoError(t, err)
		assert.Equal(t, int64(5), projected)
	})

	t.Run("a tank drop for a user with no active entry is refused and records no version", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(1), tree, root, 0, nil, ptr(root), nil), 1))

		err := s.ProjectTankDrop(ctx, tree, recruit, testNodeUUID(41), 2)

		require.ErrorIs(t, err, ErrNoActiveTankEntry)
		projected, _, err := s.ProjectedVersion(ctx, tree)
		require.NoError(t, err)
		assert.Equal(t, int64(1), projected)
	})

	t.Run("a tank drop for a user whose only entry another drop closed is refused", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, insertTank(ctx, s, makeTankRow(tree, recruit, 3, v(2))))
		require.NoError(t, s.ProjectTankDrop(ctx, tree, recruit, testNodeUUID(30), 4))
		before := readTank(t, s, tree)

		err := s.ProjectTankDrop(ctx, tree, recruit, testNodeUUID(41), 5)

		require.ErrorIs(t, err, ErrNoActiveTankEntry)
		assert.Equal(t, before, readTank(t, s, tree))
		projected, _, err := s.ProjectedVersion(ctx, tree)
		require.NoError(t, err)
		assert.Equal(t, int64(4), projected)
	})

	t.Run("a tank drop's event on another user's row is no redelivery for this user", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, insertTank(ctx, s, makeTankRow(tree, recruit, 3, v(2))))
		drop := testNodeUUID(41)
		require.NoError(t, s.ProjectTankDrop(ctx, tree, recruit, drop, 5))
		before := readTank(t, s, tree)

		err := s.ProjectTankDrop(ctx, tree, child, drop, 5)

		require.ErrorIs(t, err, ErrNoActiveTankEntry)
		projected, _, err := s.ProjectedVersion(ctx, tree)
		require.NoError(t, err)
		assert.Equal(t, int64(5), projected)
		assert.Equal(t, before, readTank(t, s, tree))
	})

	t.Run("a rejection of a tank drop reopens the entry", func(t *testing.T) {
		s := newStore(t)
		row := makeTankRow(tree, recruit, 3, v(2))
		require.NoError(t, insertTank(ctx, s, row))
		drop := testNodeUUID(41)
		require.NoError(t, s.ProjectTankDrop(ctx, tree, recruit, drop, 5))

		require.NoError(t, s.ProjectRejection(ctx, tree, drop, testNodeUUID(42), 6))

		assert.Equal(t, []tankRow{row}, readTank(t, s, tree))
		assert.Equal(t, []string{recruit}, heldUsers(t, s, tree))
	})

	t.Run("a tank drop changes no other user's entry", func(t *testing.T) {
		target := makeTankRow(tree, recruit, 3, v(2))
		sibling := makeTankRow(tree, child, 4, v(3))
		elsewhere := makeTankRow(other, recruit, 9, v(2))
		orders := map[string][]tankRow{
			"target first": {target, sibling, elsewhere},
			"target last":  {elsewhere, sibling, target},
		}
		for name, rows := range orders {
			t.Run(name, func(t *testing.T) {
				s := newStore(t)
				for _, row := range rows {
					require.NoError(t, insertTank(ctx, s, row))
				}

				require.NoError(t, s.ProjectTankDrop(ctx, tree, recruit, testNodeUUID(41), 5))

				assert.Equal(t, []string{child}, heldUsers(t, s, tree))
				assert.Equal(t, []tankRow{sibling}, tankRowsOf(t, s, tree, child))
				assert.Equal(t, []tankRow{elsewhere}, readTank(t, s, other))
			})
		}
	})
}

// seedTankTree stores root over child over recruit, each sponsored by the user
// above, at versions 1 to 3.
func seedTankTree(t *testing.T, s TreeStore, tree, root, child, recruit string) {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(1), tree, root, 0, nil, ptr(root), nil), 1))
	require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(2), tree, child, 1, ptr(root), ptr(root), intPtr(0)), 2))
	require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(3), tree, recruit, 2, ptr(child), ptr(child), intPtr(0)), 3))
}

// runTreeTankMovesSuite covers how events move users into and out of the tank.
func runTreeTankMovesSuite(t *testing.T, newStore func(t *testing.T) TreeStore) {
	t.Helper()
	tree, root, child, recruit := testTreeUUID(1), testUserUUID(1), testUserUUID(2), testUserUUID(3)
	ctx := context.Background()
	v := func(n int64) *int64 { return &n }
	enrolled := time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)
	removal, placement := testNodeUUID(9), testNodeUUID(20)
	both := RemovalProjection{Users: []string{child, recruit}, EnteredAt: tankTime, Tanked: []TankedUser{
		{UserID: child, SponsorID: ptr(root), EnrolledAt: enrolled},
		{UserID: recruit, SponsorID: ptr(child), EnrolledAt: enrolled},
	}}
	entered := func(user, sponsor string, placed int64) tankRow {
		return tankRow{treeID: tree, userID: user, entryReason: "removal", sponsorID: ptr(sponsor), enrolledAt: enrolled,
			placedVersion: v(placed), firstPlacedVersion: v(placed), enteredVersion: 4, enteredAt: tankTime, enteredByEventID: removal}
	}
	tanked := func(t *testing.T) TreeStore {
		t.Helper()
		s := newStore(t)
		seedTankTree(t, s, tree, root, child, recruit)
		require.NoError(t, s.ProjectChange(ctx, tree, both, removal, 4))
		return s
	}
	requireHeld := func(t *testing.T, s TreeStore, user string, want bool) {
		t.Helper()
		held, err := s.InHoldingTank(ctx, tree, user)
		require.NoError(t, err)
		require.Equal(t, want, held, "InHoldingTank for %s", user)
	}

	t.Run("a change enters each user it tanks", func(t *testing.T) {
		s := tanked(t)

		assert.Equal(t, []tankRow{entered(child, root, 2), entered(recruit, child, 3)}, readTank(t, s, tree))
		requireHeld(t, s, child, true)
		requireHeld(t, s, root, false)
	})

	t.Run("the same change applied again writes nothing", func(t *testing.T) {
		s := tanked(t)
		before := readTank(t, s, tree)

		require.NoError(t, s.ProjectChange(ctx, tree, both, removal, 4))

		assert.Equal(t, before, readTank(t, s, tree))
	})

	for name, bad := range map[string]TankedUser{
		"user_id":    {UserID: notAUUID, SponsorID: ptr(root), EnrolledAt: enrolled},
		"sponsor_id": {UserID: child, SponsorID: ptr(notAUUID), EnrolledAt: enrolled},
	} {
		t.Run("the same change applied again with a non-UUID tanked "+name+" is refused", func(t *testing.T) {
			s := tanked(t)
			tank, rows := readTank(t, s, tree), readProjectionState(t, s, tree, root, child, recruit)
			change := both
			change.Tanked = []TankedUser{bad, both.Tanked[1]}

			require.Error(t, s.ProjectChange(ctx, tree, change, removal, 4))

			assert.Equal(t, tank, readTank(t, s, tree))
			assert.Equal(t, rows, readProjectionState(t, s, tree, root, child, recruit))
		})
	}

	t.Run("a change held with no tank rows is refused", func(t *testing.T) {
		s := newStore(t)
		seedTankTree(t, s, tree, root, child, recruit)
		require.NoError(t, s.ProjectChange(ctx, tree, RemovalProjection{Users: both.Users}, removal, 4))

		err := s.ProjectChange(ctx, tree, both, removal, 4)

		var mismatch *RemovalMismatchError
		require.ErrorAs(t, err, &mismatch)
		assert.Empty(t, readTank(t, s, tree))
	})

	t.Run("a tanked user with no active row is refused", func(t *testing.T) {
		s := newStore(t)
		seedTankTree(t, s, tree, root, child, recruit)
		change := both
		change.Users = []string{recruit}
		change.Tanked = append([]TankedUser{{UserID: testUserUUID(50), EnrolledAt: enrolled}}, both.Tanked[1])

		err := s.ProjectChange(ctx, tree, change, removal, 4)

		var mismatch *TankMismatchError
		require.ErrorAs(t, err, &mismatch)
		assert.Equal(t, TankMismatchError{TreeID: tree, Users: 2, Entered: 1}, *mismatch)
		assert.Empty(t, readTank(t, s, tree))
		active, err := s.GetNode(ctx, tree, recruit)
		require.NoError(t, err)
		assert.NotNil(t, active)
	})

	t.Run("a user already in the tank is refused", func(t *testing.T) {
		s := newStore(t)
		seedTankTree(t, s, tree, root, child, recruit)
		require.NoError(t, insertTank(ctx, s, makeTankRow(tree, recruit, 3, nil)))
		before := readTank(t, s, tree)

		err := s.ProjectChange(ctx, tree, both, removal, 4)

		require.ErrorIs(t, err, ErrTankConflict)
		assert.Equal(t, before, readTank(t, s, tree))
		active, err := s.GetNode(ctx, tree, recruit)
		require.NoError(t, err)
		assert.NotNil(t, active)
		version, _, err := s.ProjectedVersion(ctx, tree)
		require.NoError(t, err)
		assert.Equal(t, int64(3), version)
	})

	t.Run("a placement takes its user out of the tank once", func(t *testing.T) {
		s := tanked(t)
		row := makeUUIDNode(placement, tree, child, 1, ptr(root), ptr(root), intPtr(1))

		require.NoError(t, s.ProjectInsert(ctx, row, 5))

		requireHeld(t, s, child, false)
		requireHeld(t, s, recruit, true)
		after := readTank(t, s, tree)
		require.NotNil(t, after[0].leftAt)
		require.NotNil(t, after[0].leftByEventID)
		assert.Equal(t, placement, *after[0].leftByEventID)

		require.ErrorIs(t, s.ProjectInsert(ctx, row, 5), ErrNodeAlreadyProjected)
		assert.Equal(t, after, readTank(t, s, tree))
	})

	t.Run("a user tanked in two trees leaves the tank only in the tree that places them", func(t *testing.T) {
		s := tanked(t)
		other := testTreeUUID(2)
		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(31), other, root, 0, nil, ptr(root), nil), 1))
		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(32), other, child, 1, ptr(root), ptr(root), intPtr(0)), 2))
		require.NoError(t, s.ProjectChange(ctx, other, RemovalProjection{Users: []string{child}, EnteredAt: tankTime,
			Tanked: []TankedUser{{UserID: child, SponsorID: ptr(root), EnrolledAt: enrolled}}}, testNodeUUID(39), 3))
		before := readTank(t, s, tree)

		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(33), other, child, 1, ptr(root), ptr(root), intPtr(0)), 4))

		assert.Equal(t, before, readTank(t, s, tree))
		requireHeld(t, s, child, true)
		held, err := s.InHoldingTank(ctx, other, child)
		require.NoError(t, err)
		assert.False(t, held, "InHoldingTank in tree %s", other)
	})

	t.Run("a tank entry takes its versions from its own tree", func(t *testing.T) {
		s := newStore(t)
		earlier, later := testTreeUUID(2), testTreeUUID(3)
		seedTankTree(t, s, tree, root, child, recruit)
		for i, at := range []struct {
			tree    string
			version int64
		}{{earlier, 1}, {later, 8}} {
			require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(40+2*i), at.tree, root, 0, nil, ptr(root), nil), 1))
			require.NoError(t, s.ProjectInsert(ctx,
				makeUUIDNode(testNodeUUID(41+2*i), at.tree, child, 1, ptr(root), ptr(root), intPtr(0)), at.version))
		}

		require.NoError(t, s.ProjectChange(ctx, tree, both, removal, 4))

		assert.Equal(t, []tankRow{entered(child, root, 2), entered(recruit, child, 3)}, readTank(t, s, tree))
	})

	t.Run("a placement keeps its user's other tank rows", func(t *testing.T) {
		s := tanked(t)
		left := makeTankRow(tree, child, 2, nil)
		left.leftAt, left.leftByEventID = &tankTime, ptr(testNodeUUID(80))
		require.NoError(t, insertTank(ctx, s, left))

		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(placement, tree, child, 1, ptr(root), ptr(root), intPtr(1)), 5))

		rows := readTank(t, s, tree)
		require.Len(t, rows, 3)
		require.NotNil(t, rows[0].leftByEventID)
		require.NotNil(t, rows[1].leftByEventID)
		assert.Equal(t, testNodeUUID(80), *rows[0].leftByEventID)
		assert.Equal(t, placement, *rows[1].leftByEventID)
	})

	t.Run("rejecting the placement puts its user back in the tank, once", func(t *testing.T) {
		s := tanked(t)
		before := readTank(t, s, tree)
		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(placement, tree, child, 1, ptr(root), ptr(root), intPtr(1)), 5))

		require.NoError(t, s.ProjectRejection(ctx, tree, placement, testNodeUUID(90), 6))

		assert.Equal(t, before, readTank(t, s, tree))
		row, err := s.GetNodeIncludingRemoved(ctx, tree, child)
		require.NoError(t, err)

		require.NoError(t, s.ProjectRejection(ctx, tree, placement, testNodeUUID(90), 6))

		assert.Equal(t, before, readTank(t, s, tree))
		again, err := s.GetNodeIncludingRemoved(ctx, tree, child)
		require.NoError(t, err)
		assert.Equal(t, row, again)
	})

	t.Run("rejecting an event leaves the rows another event closed", func(t *testing.T) {
		s := tanked(t)
		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(placement, tree, child, 1, ptr(root), ptr(root), intPtr(1)), 5))
		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(21), tree, testUserUUID(60), 1, ptr(root), ptr(root), intPtr(0)), 6))
		before := readTank(t, s, tree)

		require.NoError(t, s.ProjectRejection(ctx, tree, testNodeUUID(21), testNodeUUID(90), 7))

		assert.Equal(t, before, readTank(t, s, tree))
	})

	t.Run("a user's first placement counts across removals, and a rejected one does not count", func(t *testing.T) {
		for name, tc := range map[string]struct {
			reject bool
			first  int64
		}{"removed": {false, 3}, "rejected": {true, 5}} {
			t.Run(name, func(t *testing.T) {
				s := newStore(t)
				seedTankTree(t, s, tree, root, child, recruit)
				if tc.reject {
					require.NoError(t, s.ProjectRejection(ctx, tree, testNodeUUID(3), testNodeUUID(90), 4))
				} else {
					require.NoError(t, s.ProjectChange(ctx, tree, RemovalProjection{Users: []string{recruit}}, testNodeUUID(8), 4))
				}
				require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(placement, tree, recruit, 1, ptr(root), ptr(root), intPtr(1)), 5))
				change := RemovalProjection{Users: []string{recruit}, EnteredAt: tankTime, Tanked: both.Tanked[1:]}

				require.NoError(t, s.ProjectChange(ctx, tree, change, removal, 6))

				rows := readTank(t, s, tree)
				require.Len(t, rows, 1)
				assert.Equal(t, v(5), rows[0].placedVersion)
				assert.Equal(t, v(tc.first), rows[0].firstPlacedVersion)
			})
		}
	})
}

func TestMemoryTreeStore_TankMovesSuite(t *testing.T) {
	runTreeTankMovesSuite(t, func(t *testing.T) TreeStore { return NewMemoryTreeStore() })
}

func TestPostgresTreeStore_TankMovesSuite(t *testing.T) {
	runTreeTankMovesSuite(t, func(t *testing.T) TreeStore { return newTestPostgresTreeStore(t) })
}

func TestPostgresTreeStore_TankMovesSuiteInChunksOfOne(t *testing.T) {
	runTreeTankMovesSuite(t, func(t *testing.T) TreeStore {
		s := newTestPostgresTreeStore(t)
		s.removalChunk = 1
		return s
	})
}

func TestMemoryTreeStore_TankSuite(t *testing.T) {
	runTreeTankSuite(t, func(t *testing.T) TreeStore { return NewMemoryTreeStore() })
}

func TestPostgresTreeStore_TankSuite(t *testing.T) {
	runTreeTankSuite(t, func(t *testing.T) TreeStore { return newTestPostgresTreeStore(t) })
}

func TestPostgresTreeStore_AUserHoldsOneActiveTankRow(t *testing.T) {
	s := newTestPostgresTreeStore(t)
	ctx := context.Background()
	tree, user := testTreeUUID(1), testUserUUID(1)
	require.NoError(t, insertTank(ctx, s, makeTankRow(tree, user, 4, nil)))

	err := insertTank(ctx, s, makeTankRow(tree, user, 5, nil))

	require.ErrorContains(t, err, "idx_holding_tank_tree_user_active")
}

func TestPostgresTreeStore_AnEventEntersAUserOnce(t *testing.T) {
	s := newTestPostgresTreeStore(t)
	ctx := context.Background()
	row := makeTankRow(testTreeUUID(1), testUserUUID(1), 4, nil)
	row.leftAt, row.leftByEventID = &tankTime, ptr(testNodeUUID(80))
	require.NoError(t, insertTank(ctx, s, row))

	err := insertTank(ctx, s, row)

	require.ErrorContains(t, err, "idx_holding_tank_entry")
}
