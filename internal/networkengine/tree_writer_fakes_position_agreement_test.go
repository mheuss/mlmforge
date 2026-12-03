package networkengine

import (
	"context"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	countsA = testUserUUID(71)
	countsB = testUserUUID(63)
	countsC = testUserUUID(67)
	countsD = testUserUUID(65)
	countsE = testUserUUID(61)
	countsF = testUserUUID(69)
	countsG = testUserUUID(73)
)

// countsPlacement places a user under a parent, in a slot where the tree has slots.
type countsPlacement struct {
	user, parent string
	slot         int
}

// countsLayouts holds three phases of placements for each tree type.
var countsLayouts = map[string][3][]countsPlacement{
	treeTypeUnilevel: {
		{{countsA, writerRoot, 0}, {countsB, writerRoot, 0}, {countsC, writerRoot, 0}, {countsD, countsC, 0},
			{countsG, countsD, 0}},
		{{countsE, writerRoot, 0}},
		{{countsF, writerRoot, 0}},
	},
	treeTypeBinary: {
		{{countsA, writerRoot, 1}, {countsB, writerRoot, 0}, {countsC, countsA, 0}, {countsD, countsC, 1}},
		{{countsE, writerRoot, 0}},
		{{countsF, countsD, 0}},
	},
	treeTypeMatrix: {
		{{countsA, writerRoot, 2}, {countsB, writerRoot, 0}, {countsC, writerRoot, 1}, {countsD, countsC, 0},
			{countsG, countsD, 0}},
		{{countsE, writerRoot, 0}},
		{{countsF, countsA, 0}},
	},
}

// countsRemoved holds the user each tree type removes, where it is not countsB.
// Unilevel removes its first child, so that two later siblings move up.
var countsRemoved = map[string]string{treeTypeUnilevel: countsA}

// countsRemovalModes holds the pruning mode each tree type removes its user with.
var countsRemovalModes = map[string]PruningMode{treeTypeMatrix: PruningPromoteEarliest}

// countsRootAtEnd holds the worker's root counts for each tree type.
var countsRootAtEnd = map[string]struct {
	childCount int
	downline   map[string]int
}{
	treeTypeUnilevel: {4, map[string]int{"0": 0, "1": 2, "2": 0, "3": 0}},
	treeTypeBinary:   {2, map[string]int{"0": 0, "1": 3}},
	treeTypeMatrix:   {3, map[string]int{"0": 0, "1": 2, "2": 1}},
}

// assertPositionsAgree asserts the worker and the fake report the same position for each user,
// and that the fake's child counts match its nodes.
func assertPositionsAgree(t *testing.T, client *EngineClient, fake *fakeWriterEngine, users []string) {
	t.Helper()
	ctx := context.Background()
	for _, user := range users {
		workerPos, err := client.GetPosition(ctx, writerTree, user)
		require.NoError(t, err, "the worker's position of %s", user)
		fakePos, err := fake.GetPosition(ctx, writerTree, user)
		require.NoError(t, err, "the fake's position of %s", user)
		assert.Equal(t, workerPos, fakePos, "the position of %s", user)
	}
	tree := fake.trees[writerTree]
	assert.Equal(t, countKids(tree.nodes), tree.kids, "the fake's child counts against its nodes")
}

func TestFakeWriterEngine_ReportsPositionsAsTheWorkerDoes(t *testing.T) {
	ctx := context.Background()
	for _, treeType := range []string{treeTypeUnilevel, treeTypeBinary, treeTypeMatrix} {
		t.Run(treeType, func(t *testing.T) {
			client := startWorker(t)
			fake := newFakeWriterEngine()
			engines := []removalAgreementEngine{client, fake}
			layout := countsLayouts[treeType]
			users := []string{writerRoot}
			place := func(phase []countsPlacement, enrolledAt int64) {
				for _, p := range phase {
					for _, e := range engines {
						placeInSlot(t, e, treeType, p.user, p.parent, writerRoot, p.slot, enrolledAt)
					}
					users = append(users, p.user)
				}
			}
			for _, e := range engines {
				agreementRooted(treeType)(t, e)
			}

			removed := countsB
			if user, set := countsRemoved[treeType]; set {
				removed = user
			}
			place(layout[0], 200)
			assertPositionsAgree(t, client, fake, users)
			for _, e := range engines {
				_, err := removeUser(e, writerTree, removed, countsRemovalModes[treeType])
				require.NoError(t, err)
			}
			users = slices.DeleteFunc(users, func(u string) bool { return u == removed })
			place(layout[1], 300)
			assertPositionsAgree(t, client, fake, users)
			for _, e := range engines {
				roundTrip(t, e)
			}
			assertPositionsAgree(t, client, fake, users)
			place(layout[2], 400)
			assertPositionsAgree(t, client, fake, users)

			root, err := client.GetPosition(ctx, writerTree, writerRoot)
			require.NoError(t, err)
			want := countsRootAtEnd[treeType]
			assert.Equal(t, want.childCount, root.ChildCount, "the worker's root child count")
			assert.Equal(t, want.downline, root.DownlineCounts, "the worker's root downline counts")
		})
	}
}
