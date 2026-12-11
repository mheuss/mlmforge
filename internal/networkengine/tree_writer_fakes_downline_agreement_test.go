package networkengine

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	downM = testUserUUID(212)
	downP = testUserUUID(211)
	downQ = testUserUUID(213)
	downX = testUserUUID(219)
	downK = testUserUUID(222)
	downL = testUserUUID(221)
	downS = testUserUUID(232)
	downT = testUserUUID(231)
	downY = testUserUUID(241)
	downW = testUserUUID(242)
)

// downlineQuery names one GetDownline call.
type downlineQuery struct {
	start string
	depth uint32
}

// downlineQueries lists the start users and depths to compare.
var downlineQueries = []downlineQuery{{writerRoot, 0}, {writerRoot, 1}, {downM, 0}, {downM, 1}}

// downlineLayout holds a tree type's placements, the user removed after phase 0, and the
// downlines expected after each phase.
type downlineLayout struct {
	phases  [3][]countsPlacement
	removed string
	want    [3]map[downlineQuery][]string
}

// downlineLayouts holds each tree type's layout.
var downlineLayouts = map[string]downlineLayout{
	treeTypeUnilevel: {
		phases: [3][]countsPlacement{
			{{downM, writerRoot, 0}, {downX, writerRoot, 0}, {downP, writerRoot, 0},
				{downK, downM, 0}, {downL, downM, 0}, {downS, downK, 0}, {downT, downK, 0}},
			{{downY, writerRoot, 0}},
			{{downW, downM, 0}},
		},
		removed: downX,
		want: [3]map[downlineQuery][]string{
			{
				{writerRoot, 0}: {downM, downX, downP, downK, downL, downS, downT},
				{writerRoot, 1}: {downM, downX, downP},
				{downM, 0}:      {downK, downL, downS, downT},
				{downM, 1}:      {downK, downL},
			},
			{
				{writerRoot, 0}: {downM, downP, downY, downK, downL, downS, downT},
				{writerRoot, 1}: {downM, downP, downY},
				{downM, 0}:      {downK, downL, downS, downT},
				{downM, 1}:      {downK, downL},
			},
			{
				{writerRoot, 0}: {downM, downP, downY, downK, downL, downW, downS, downT},
				{writerRoot, 1}: {downM, downP, downY},
				{downM, 0}:      {downK, downL, downW, downS, downT},
				{downM, 1}:      {downK, downL, downW},
			},
		},
	},
	treeTypeBinary: {
		phases: [3][]countsPlacement{
			{{downM, writerRoot, 0}, {downP, writerRoot, 1}, {downK, downM, 0}, {downL, downM, 1},
				{downQ, downP, 1}, {downS, downK, 0}, {downT, downK, 1}, {downX, downL, 0}},
			{{downY, downL, 1}},
			{{downW, downL, 0}},
		},
		removed: downX,
		want: [3]map[downlineQuery][]string{
			{
				{writerRoot, 0}: {downM, downP, downK, downL, downQ, downS, downT, downX},
				{writerRoot, 1}: {downM, downP},
				{downM, 0}:      {downK, downL, downS, downT, downX},
				{downM, 1}:      {downK, downL},
			},
			{
				{writerRoot, 0}: {downM, downP, downK, downL, downQ, downS, downT, downY},
				{writerRoot, 1}: {downM, downP},
				{downM, 0}:      {downK, downL, downS, downT, downY},
				{downM, 1}:      {downK, downL},
			},
			{
				{writerRoot, 0}: {downM, downP, downK, downL, downQ, downS, downT, downW, downY},
				{writerRoot, 1}: {downM, downP},
				{downM, 0}:      {downK, downL, downS, downT, downW, downY},
				{downM, 1}:      {downK, downL},
			},
		},
	},
	treeTypeMatrix: {
		phases: [3][]countsPlacement{
			{{downM, writerRoot, 0}, {downP, writerRoot, 2}, {downK, downM, 0}, {downX, downM, 1},
				{downL, downM, 2}, {downS, downK, 1}, {downT, downK, 2}},
			{{downY, downP, 1}},
			{{downW, downM, 1}},
		},
		removed: downX,
		want: [3]map[downlineQuery][]string{
			{
				{writerRoot, 0}: {downM, downP, downK, downX, downL, downS, downT},
				{writerRoot, 1}: {downM, downP},
				{downM, 0}:      {downK, downX, downL, downS, downT},
				{downM, 1}:      {downK, downX, downL},
			},
			{
				{writerRoot, 0}: {downM, downP, downK, downL, downY, downS, downT},
				{writerRoot, 1}: {downM, downP},
				{downM, 0}:      {downK, downL, downS, downT},
				{downM, 1}:      {downK, downL},
			},
			{
				{writerRoot, 0}: {downM, downP, downK, downW, downL, downY, downS, downT},
				{writerRoot, 1}: {downM, downP},
				{downM, 0}:      {downK, downW, downL, downS, downT},
				{downM, 1}:      {downK, downW, downL},
			},
		},
	},
}

// sweepShort returns the part of a user ID that tells the test users apart.
func sweepShort(user string) string {
	if len(user) < 24 {
		return user
	}
	return user[24:]
}

// downlineIDs returns the user IDs in nodes, in order.
func downlineIDs(nodes []EngineNode) []string {
	ids := make([]string, 0, len(nodes))
	for _, n := range nodes {
		ids = append(ids, n.UserID)
	}
	return ids
}

// assertLevelsSeparate asserts that each level a query compares holds a parent whose
// children come out in a different order by user ID than by position.
func assertLevelsSeparate(t *testing.T, fake *fakeWriterEngine, treeType, checkpoint string) {
	t.Helper()
	nodes := fake.trees[writerTree].nodes
	byID := map[string][]string{}
	for _, id := range slices.Sorted(maps.Keys(nodes)) {
		if parent := nodes[id].ParentUserID; parent != nil {
			byID[*parent] = append(byID[*parent], id)
		}
	}
	for _, q := range downlineQueries {
		parents := []string{q.start}
		for level := uint32(1); q.depth == 0 || level <= q.depth; level++ {
			var next []string
			separated := false
			for _, p := range parents {
				byPosition := slices.Clone(byID[p])
				slices.SortFunc(byPosition, func(a, b string) int {
					return cmp.Compare(nodes[a].Position, nodes[b].Position)
				})
				if !slices.Equal(byID[p], byPosition) {
					separated = true
				}
				next = append(next, byPosition...)
			}
			if len(next) == 0 {
				break
			}
			require.True(t, separated,
				"%s, %s: level %d below %s, for depth %d, has no parent whose children differ between user-ID order and position order",
				treeType, checkpoint, level, sweepShort(q.start), q.depth)
			parents = next
		}
	}
}

// assertDownlinesAgree asserts the worker and the fake both list q's downline as want lists it,
// and return the same nodes.
func assertDownlinesAgree(t *testing.T, client *EngineClient, fake *fakeWriterEngine, treeType, checkpoint string, q downlineQuery, want []string) {
	t.Helper()
	ctx := context.Background()
	at := fmt.Sprintf("%s, %s: downline of %s at depth %d", treeType, checkpoint, sweepShort(q.start), q.depth)
	workerNodes, err := client.GetDownline(ctx, writerTree, q.start, q.depth)
	require.NoError(t, err, "the worker's %s", at)
	fakeNodes, err := fake.GetDownline(ctx, writerTree, q.start, q.depth)
	require.NoError(t, err, "the fake's %s", at)
	assert.Equal(t, want, downlineIDs(workerNodes), "the worker's %s", at)
	assert.Equal(t, want, downlineIDs(fakeNodes), "the fake's %s", at)
	assert.Equal(t, workerNodes, fakeNodes, "the fake's %s, as nodes against the worker's", at)
}

func TestFakeWriterEngine_ListsDownlinesAsTheWorkerDoes(t *testing.T) {
	for _, treeType := range []string{treeTypeUnilevel, treeTypeBinary, treeTypeMatrix} {
		t.Run(treeType, func(t *testing.T) {
			client := startWorker(t)
			fake := newFakeWriterEngine()
			engines := []removalAgreementEngine{client, fake}
			layout := downlineLayouts[treeType]
			place := func(phase []countsPlacement, enrolledAt int64) {
				for _, p := range phase {
					for _, e := range engines {
						placeInSlot(t, e, treeType, p.user, p.parent, writerRoot, p.slot, enrolledAt)
					}
				}
			}
			check := func(checkpoint string, want map[downlineQuery][]string) {
				t.Helper()
				assertLevelsSeparate(t, fake, treeType, checkpoint)
				for _, q := range downlineQueries {
					assertDownlinesAgree(t, client, fake, treeType, checkpoint, q, want[q])
				}
			}
			for _, e := range engines {
				agreementRooted(treeType)(t, e)
			}

			place(layout.phases[0], 200)
			check("placed", layout.want[0])
			for _, e := range engines {
				require.NoError(t, seedDetach(context.Background(), e, writerTree, layout.removed, ""))
			}
			place(layout.phases[1], 300)
			check("removed", layout.want[1])
			for _, e := range engines {
				roundTrip(t, e)
			}
			check("restored", layout.want[1])
			place(layout.phases[2], 400)
			check("grown", layout.want[2])
		})
	}
}
