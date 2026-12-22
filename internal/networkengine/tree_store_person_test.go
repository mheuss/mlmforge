package networkengine

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func runReadPersonSuite(t *testing.T, newStore func(t *testing.T) TreeStore) {
	t.Helper()
	tree, other := testTreeUUID(1), testTreeUUID(2)
	root, child := testUserUUID(1), testUserUUID(2)
	ctx := context.Background()
	read := func(t *testing.T, s TreeStore, tree, user string) PersonRows {
		t.Helper()
		p, err := s.ReadPerson(ctx, tree, user)
		require.NoError(t, err)
		return p
	}

	t.Run("a placed person comes with the version and their children by slot", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(1), tree, root, 0, nil, ptr(root), nil), 1))
		for i, slot := range []int{2, 0, 1} {
			row := makeUUIDNode(testNodeUUID(2+i), tree, testUserUUID(2+i), 1, ptr(root), ptr(root), intPtr(slot))
			row.EnrolledAt = row.EnrolledAt.Add(-time.Duration(slot) * time.Hour) // the lowest slot enrolled last
			require.NoError(t, s.ProjectInsert(ctx, row, int64(2+i)))
		}

		p := read(t, s, tree, root)

		assert.Equal(t, int64(4), p.Version)
		require.NotNil(t, p.Node)
		assert.Equal(t, root, p.Node.UserID)
		assert.Equal(t, []string{testUserUUID(3), testUserUUID(4), testUserUUID(2)}, nodeUserIDs(p.Children))
		assert.Nil(t, p.Tank)
	})

	t.Run("children with no slot come by enrollment time, then user ID", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(1), tree, root, 0, nil, ptr(root), nil), 1))
		early, late := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
		for i, c := range []struct {
			user int
			at   time.Time
		}{{3, late}, {5, early}, {4, early}} {
			row := makeUUIDNode(testNodeUUID(2+i), tree, testUserUUID(c.user), 1, ptr(root), ptr(root), nil)
			row.EnrolledAt = c.at
			require.NoError(t, s.ProjectInsert(ctx, row, int64(2+i)))
		}

		assert.Equal(t, []string{testUserUUID(4), testUserUUID(5), testUserUUID(3)}, nodeUserIDs(read(t, s, tree, root).Children))
	})

	t.Run("a child with no slot comes after one with a slot", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(1), tree, root, 0, nil, ptr(root), nil), 1))
		unslotted := makeUUIDNode(testNodeUUID(2), tree, testUserUUID(2), 1, ptr(root), ptr(root), nil)
		unslotted.EnrolledAt = unslotted.EnrolledAt.Add(-time.Hour)
		require.NoError(t, s.ProjectInsert(ctx, unslotted, 2))
		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(3), tree, testUserUUID(3), 1, ptr(root), ptr(root), intPtr(0)), 3))

		assert.Equal(t, []string{testUserUUID(3), testUserUUID(2)}, nodeUserIDs(read(t, s, tree, root).Children))
	})

	t.Run("a removed person and a removed child are left out", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(1), tree, root, 0, nil, ptr(root), nil), 1))
		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(2), tree, child, 1, ptr(root), ptr(root), intPtr(0)), 2))
		require.NoError(t, stampRemoval(ctx, s, tree, child, testNodeUUID(9), 3))

		assert.Equal(t, PersonRows{Version: 3}, read(t, s, tree, child))
		assert.Empty(t, read(t, s, tree, root).Children)
	})

	t.Run("a tree the store does not hold is empty", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(1), tree, root, 0, nil, ptr(root), nil), 1))
		require.NoError(t, insertTank(ctx, s, makeTankRow(tree, child, 1, nil)))

		assert.Equal(t, PersonRows{}, read(t, s, other, root))
		assert.Equal(t, PersonRows{}, read(t, s, other, child))
	})

	t.Run("a row with no projection row reads as version 0", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, insertRow(ctx, s, makeUUIDNode(testNodeUUID(1), tree, root, 0, nil, ptr(root), nil)))

		p := read(t, s, tree, root)

		assert.Zero(t, p.Version)
		assert.NotNil(t, p.Node)
	})

	t.Run("a waiting person comes with their sponsor and entry time", func(t *testing.T) {
		s := newStore(t)
		left := makeTankRow(tree, child, 3, nil)
		left.sponsorID, left.enteredAt = ptr(testUserUUID(8)), tankTime.Add(-time.Hour)
		left.leftAt, left.leftByEventID = ptrTo(tankTime.Add(-time.Minute)), ptr(testNodeUUID(30))
		held := makeTankRow(tree, child, 5, nil)
		held.sponsorID = ptr(root)
		require.NoError(t, insertTank(ctx, s, left))
		require.NoError(t, insertTank(ctx, s, held))

		p := read(t, s, tree, child)

		assert.Nil(t, p.Node)
		assert.Equal(t, &TankWait{SponsorID: ptr(root), EnteredAt: tankTime}, p.Tank)
	})

	t.Run("a tank entry that was left is not a wait", func(t *testing.T) {
		s := newStore(t)
		row := makeTankRow(tree, child, 3, nil)
		row.leftAt, row.leftByEventID = ptrTo(tankTime.Add(time.Hour)), ptr(testNodeUUID(30))
		require.NoError(t, insertTank(ctx, s, row))

		assert.Nil(t, read(t, s, tree, child).Tank)
	})

	t.Run("a tank entry with no sponsor reads as none", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, insertTank(ctx, s, makeTankRow(tree, child, 3, nil)))

		assert.Equal(t, &TankWait{EnteredAt: tankTime}, read(t, s, tree, child).Tank)
	})

	t.Run("changing a returned row changes nothing stored", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(1), tree, root, 0, nil, ptr(root), nil), 1))
		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(2), tree, child, 1, ptr(root), ptr(root), intPtr(0)), 2))
		held := makeTankRow(tree, testUserUUID(3), 2, nil)
		held.sponsorID = ptr(root)
		require.NoError(t, insertTank(ctx, s, held))

		below := read(t, s, tree, root).Children[0]
		*below.ParentID, *below.SponsorID, *below.Position = "changed", "changed", 7
		placed := read(t, s, tree, child).Node
		*placed.ParentID, *placed.SponsorID, *placed.Position = "changed", "changed", 7
		*read(t, s, tree, testUserUUID(3)).Tank.SponsorID = "changed"

		after := read(t, s, tree, child).Node
		assert.Equal(t, []any{ptr(root), ptr(root), intPtr(0)}, []any{after.ParentID, after.SponsorID, after.Position})
		assert.Equal(t, []string{child}, nodeUserIDs(read(t, s, tree, root).Children))
		assert.Equal(t, ptr(root), read(t, s, tree, testUserUUID(3)).Tank.SponsorID)
	})

	t.Run("another spelling of the IDs finds the same person", func(t *testing.T) {
		s := newStore(t)
		tree, user := "abcdefab-cdef-abcd-efab-cdefabcdefab", "fedcbafe-dcba-fedc-bafe-dcbafedcbafe"
		require.NoError(t, s.ProjectInsert(ctx, makeUUIDNode(testNodeUUID(1), tree, user, 0, nil, ptr(user), nil), 1))

		p := read(t, s, strings.ToUpper(tree), strings.ToUpper(user))

		assert.Equal(t, int64(1), p.Version)
		require.NotNil(t, p.Node)
		assert.Equal(t, user, p.Node.UserID)
	})

	t.Run("a cancelled context is refused", func(t *testing.T) {
		cancelled, cancel := context.WithCancel(ctx)
		cancel()

		_, err := newStore(t).ReadPerson(cancelled, tree, root)

		assert.ErrorIs(t, err, context.Canceled)
	})
}

func TestMemoryTreeStore_ReadPerson(t *testing.T) {
	runReadPersonSuite(t, func(t *testing.T) TreeStore { return NewMemoryTreeStore() })
}

func TestPostgresTreeStore_ReadPerson(t *testing.T) {
	runReadPersonSuite(t, func(t *testing.T) TreeStore { return newTestPostgresTreeStore(t) })
}

func TestPostgresTreeStore_ReadPersonIgnoresAWriteBetweenItsReads(t *testing.T) {
	store := newTestPostgresTreeStore(t)
	other := NewPostgresTreeStore(store.pool)
	ctx := context.Background()
	tree, root, child, recruit := testTreeUUID(1), testUserUUID(1), testUserUUID(2), testUserUUID(3)
	seedTankTree(t, store, tree, root, child, recruit)
	store.afterVersionRead = func() {
		require.NoError(t, other.ProjectChange(ctx, tree, RemovalProjection{Users: []string{child, recruit}, EnteredAt: tankTime,
			Tanked: []TankedUser{
				{UserID: child, SponsorID: ptr(root), EnrolledAt: tankTime},
				{UserID: recruit, SponsorID: ptr(child), EnrolledAt: tankTime},
			}}, testNodeUUID(9), 4))
	}

	p, err := store.ReadPerson(ctx, tree, child)

	require.NoError(t, err)
	assert.Equal(t, int64(3), p.Version)
	assert.NotNil(t, p.Node, "the person's row, read after the other store's removal")
	assert.Equal(t, []string{recruit}, nodeUserIDs(p.Children))
	assert.Nil(t, p.Tank, "the tank entry the other store's removal wrote")
	store.afterVersionRead = nil
	after, err := store.ReadPerson(ctx, tree, child)
	require.NoError(t, err)
	assert.Equal(t, int64(4), after.Version, "the version after the other store's removal")
	assert.Nil(t, after.Node)
	assert.NotNil(t, after.Tank)
}
