package networkengine

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// subtreePlacement is one placement in a removal layout.
type subtreePlacement struct {
	user, parent, sponsor string
	slot                  int
	enrolledAt            int64
}

var (
	tankS  = testUserUUID(51)
	tankT  = testUserUUID(52)
	tankX  = testUserUUID(53)
	tankG  = testUserUUID(54)
	tankC1 = testUserUUID(55)
	tankC0 = testUserUUID(56)
	tankO1 = testUserUUID(57)
	tankO2 = testUserUUID(58)
	tankO3 = testUserUUID(59)
)

// tankSubtreeLayout places X under S with C0 and C1 below it and G below C0.
// O1, O2 and O3 sit outside X's subtree, recruited by G, C1 and X.
var tankSubtreeLayout = []subtreePlacement{
	{tankS, writerRoot, writerRoot, 0, 200},
	{tankT, writerRoot, writerRoot, 1, 210},
	{tankX, tankS, tankS, 0, 300},
	{tankC1, tankX, tankT, 1, 400},
	{tankC0, tankX, tankX, 0, 600},
	{tankG, tankC0, tankC0, 0, 500},
	{tankO3, tankS, tankX, 1, 700},
	{tankO1, tankT, tankG, 0, 710},
	{tankO2, tankT, tankC1, 1, 720},
}

// writeLayout places each user in layout into the tree through a writer over env.
func writeLayout(t *testing.T, env *writerEnv, layout []subtreePlacement) {
	t.Helper()
	for _, p := range layout {
		slot := p.slot
		w, _ := env.writer()
		res, err := w.Place(context.Background(), PlaceRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: p.user, ParentID: p.parent,
			SponsorID: p.sponsor, Position: &slot, EnrolledAt: writeTime.Add(time.Duration(p.enrolledAt) * time.Second)})
		require.NoError(t, err, "placing %s", p.user)
		require.NoError(t, res.ProjectionErr, "projecting %s", p.user)
	}
}

func TestTreeWriterRemove_TombstonesEveryUserAHoldingTankRemovalTanks(t *testing.T) {
	ctx := context.Background()
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeMatrix)
	writeLayout(t, env, tankSubtreeLayout)
	w, _ := env.writer()

	res, err := w.Remove(ctx, RemoveRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: tankX, RemovedAt: writeTime,
		PruningMode: PruningHoldingTank})

	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	for _, user := range []string{tankC0, tankC1, tankG, tankX} {
		row, err := env.store.GetNodeIncludingRemoved(ctx, writerTree, user)
		require.NoError(t, err)
		require.NotNil(t, row, "the row of %s", user)
		require.NotNil(t, row.RemovedByEventID, "%s is still active", user)
		assert.Equal(t, res.EventID, *row.RemovedByEventID, "the event that removed %s", user)
	}
	for _, want := range []struct{ user, sponsor string }{
		{tankO3, tankS}, {tankO2, tankT}, {tankO1, tankS}, {tankS, writerRoot}, {tankT, writerRoot},
	} {
		row, err := env.store.GetNode(ctx, writerTree, want.user)
		require.NoError(t, err)
		require.NotNil(t, row, "the active row of %s", want.user)
		require.NotNil(t, row.SponsorID, "the sponsor of %s", want.user)
		assert.Equal(t, want.sponsor, *row.SponsorID, "the sponsor of %s", want.user)
	}
}

func TestTreeWriterRemove_MovesEveryRowAPromotionRelocates(t *testing.T) {
	ctx := context.Background()
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeMatrix)
	a, b, a0 := testUserUUID(61), testUserUUID(62), testUserUUID(63)
	writeLayout(t, env, []subtreePlacement{
		{writerChild, writerRoot, writerRoot, 0, 200},
		{a, writerChild, writerChild, 0, 400},
		{b, writerChild, writerChild, 1, 300},
		{a0, a, a, 0, 500},
	})
	unchanged := map[string]*TreeNodeRow{}
	for _, user := range []string{writerRoot, a0} {
		row, err := env.store.GetNode(ctx, writerTree, user)
		require.NoError(t, err)
		require.NotNil(t, row, "the row of %s before the removal", user)
		unchanged[user] = row
	}
	w, _ := env.writer()

	res, err := w.Remove(ctx, RemoveRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: writerChild, RemovedAt: writeTime,
		PruningMode: PruningPromoteEarliest})

	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	for _, want := range []struct {
		user, parent    string
		position, depth int
	}{
		{b, writerRoot, 0, 1},
		{a, b, 0, 2},
	} {
		row, err := env.store.GetNode(ctx, writerTree, want.user)
		require.NoError(t, err)
		require.NotNil(t, row, "the active row of %s", want.user)
		require.NotNil(t, row.ParentID, "the parent of %s", want.user)
		require.NotNil(t, row.Position, "the position of %s", want.user)
		assert.Equal(t, want.parent, *row.ParentID, "the parent of %s", want.user)
		assert.Equal(t, want.position, *row.Position, "the position of %s", want.user)
		assert.Equal(t, want.depth, row.Depth, "the depth of %s", want.user)
		require.NotNil(t, row.SponsorID, "the sponsor of %s", want.user)
		assert.Equal(t, writerRoot, *row.SponsorID, "the sponsor of %s", want.user)
	}
	for user, before := range unchanged {
		row, err := env.store.GetNode(ctx, writerTree, user)
		require.NoError(t, err)
		assert.Equal(t, before, row, "the row of %s", user)
	}
	removed, err := env.store.GetNodeIncludingRemoved(ctx, writerTree, writerChild)
	require.NoError(t, err)
	require.NotNil(t, removed)
	require.NotNil(t, removed.RemovedByEventID, "the removed user is still active")
	assert.Equal(t, res.EventID, *removed.RemovedByEventID)
}
