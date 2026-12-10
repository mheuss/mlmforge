package networkengine

import (
	"context"
	"fmt"
	"testing"
	"time"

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

// tankUsers lists the users of entries.
func tankUsers(entries []TankEntry) []string {
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.UserID
	}
	return out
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

		require.NoError(t, s.ProjectRemoval(ctx, tree, RemovalProjection{Users: []string{child}}, testNodeUUID(9), 3))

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
		assert.Equal(t, []TankEntry{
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

	t.Run("a departed user's sponsor reads back from their tombstone", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(1), tree, root, 0, nil, ptr(root), nil), 1))
		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(2), tree, child, 1, ptr(root), ptr(root), intPtr(0)), 2))
		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(3), tree, recruit, 2, ptr(child), ptr(child), intPtr(0)), 3))
		require.NoError(t, s.ProjectRemoval(ctx, tree, RemovalProjection{Users: []string{recruit}}, testNodeUUID(9), 4))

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
		require.NoError(t, s.ProjectRemoval(ctx, tree, RemovalProjection{Users: []string{recruit}}, testNodeUUID(9), 4))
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
