package networkengine

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// moveRequest moves user under parent in writerTree.
func moveRequest(user, parent string, position *int) MoveRequest {
	return MoveRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: user, ParentID: parent, Position: position}
}

// placeUnder places user under parent, sponsored by parent, through a writer of its own.
func placeUnder(t *testing.T, env *writerEnv, user, parent string, position *int) {
	t.Helper()
	w, _ := env.writer()
	req := placeRequest(user, position)
	req.ParentID, req.SponsorID = parent, parent
	res, err := w.Place(context.Background(), req)
	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
}

func TestTreeWriterMove_MovesAUnilevelMemberAndItsDownline(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	mustPlace(t, env, writerChild, nil)
	mustPlace(t, env, writerOther, nil)
	grand := testUserUUID(4)
	placeUnder(t, env, grand, writerOther, nil)
	w, engine := env.writer(withClock(at(writeTime)))

	res, err := w.Move(context.Background(), moveRequest(writerOther, writerChild, nil))

	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	payload := lastChange(t, env.events)
	assert.Equal(t, NewChangeSet().Move(writerOther, writerChild, nil).Steps(), payload.Steps)
	assert.Equal(t, ChangeReason{Kind: changeReasonOperatorMove, UserID: writerOther}, payload.Reason)
	assert.Equal(t, policyNameOperator, payload.Policy)
	assert.Equal(t, writeTime, payload.ChangedAt)
	for user, want := range map[string]struct {
		parent string
		depth  int
	}{writerOther: {writerChild, 2}, grand: {writerOther, 3}} {
		pos, err := engine.GetPosition(context.Background(), writerTree, user)
		require.NoError(t, err)
		assert.Equal(t, want.parent, *pos.ParentUserID, "parent of %s", user)
		assert.Equal(t, uint32(want.depth), pos.Depth, "depth of %s", user)
		row, err := env.store.GetNode(context.Background(), writerTree, user)
		require.NoError(t, err)
		require.NotNil(t, row)
		require.NotNil(t, row.ParentID)
		assert.Equal(t, want.parent, *row.ParentID, "stored parent of %s", user)
		assert.Equal(t, want.depth, row.Depth, "stored depth of %s", user)
	}
}

func TestTreeWriterMove_AsksNoPolicy(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	mustPlace(t, env, writerChild, nil)
	mustPlace(t, env, writerOther, nil)
	w, _ := env.writer()
	w.policy = func(treeShape, SponsorHistory, TakenSlots) Policy { panic("Move asked for a policy") }

	res, err := w.Move(context.Background(), moveRequest(writerOther, writerChild, nil))

	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
}

func TestTreeWriterMove_LeavesEverySponsorAsItWas(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeBinary)
	mustPlace(t, env, writerChild, intPtr(0))
	mustPlace(t, env, writerOther, intPtr(1))
	grand := testUserUUID(4)
	placeUnder(t, env, grand, writerOther, intPtr(0))
	w, _ := env.writer()

	_, err := w.Move(context.Background(), moveRequest(writerOther, writerChild, intPtr(1)))

	require.NoError(t, err)
	assert.Len(t, lastChange(t, env.events).Steps, 1)
	for user, sponsor := range map[string]string{writerOther: writerRoot, grand: writerOther} {
		row, err := env.store.GetNode(context.Background(), writerTree, user)
		require.NoError(t, err)
		require.NotNil(t, row.SponsorID)
		assert.Equal(t, sponsor, *row.SponsorID, "stored sponsor of %s", user)
	}
}

func TestTreeWriterMove_RefusesAMoveToWhereTheMemberIsAndAppendsNothing(t *testing.T) {
	cases := []struct {
		name     string
		treeType string
		position *int
		want     string
	}{
		{"unilevel, same parent", treeTypeUnilevel, nil, writerChild + " is already under " + writerRoot},
		{"binary, same slot", treeTypeBinary, intPtr(0), writerChild + " is already in slot 0 under " + writerRoot},
		{"matrix, same slot", treeTypeMatrix, intPtr(0), writerChild + " is already in slot 0 under " + writerRoot},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newWriterEnv()
			mustAddRoot(t, env, tc.treeType)
			mustPlace(t, env, writerChild, tc.position)
			before := streamEvents(t, env.events, TreeStreamName(writerTree))
			w, _ := env.writer()

			_, err := w.Move(context.Background(), moveRequest(writerChild, writerRoot, tc.position))

			require.EqualError(t, err, "plan the move of "+writerChild+" in tree "+writerTree+": "+tc.want+"; nothing was appended")
			var refusal *PolicyRefusal
			assert.NotErrorAs(t, err, &refusal)
			assert.Len(t, streamEvents(t, env.events, TreeStreamName(writerTree)), len(before))
		})
	}
}

func TestTreeWriterMove_AMoveToAnotherSlotOfTheSameParentIsAllowed(t *testing.T) {
	for treeType, slot := range map[string]int{treeTypeBinary: 1, treeTypeMatrix: 2} {
		t.Run(treeType, func(t *testing.T) {
			env := newWriterEnv()
			mustAddRoot(t, env, treeType)
			mustPlace(t, env, writerChild, intPtr(0))
			w, _ := env.writer()

			res, err := w.Move(context.Background(), moveRequest(writerChild, writerRoot, intPtr(slot)))

			require.NoError(t, err)
			require.NoError(t, res.ProjectionErr)
			row, err := env.store.GetNode(context.Background(), writerTree, writerChild)
			require.NoError(t, err)
			require.NotNil(t, row.Position)
			assert.Equal(t, slot, *row.Position)
		})
	}
}

func TestTreeWriterMove_TheEngineRefusesToMoveTheRoot(t *testing.T) {
	for name, sponsor := range map[string]string{
		"sponsored by itself":             writerRoot,
		"sponsored from outside the tree": testUserUUID(99),
	} {
		t.Run(name, func(t *testing.T) {
			env := newWriterEnv()
			w, _ := env.writer()
			res, err := w.AddRoot(context.Background(), AddRootRequest{
				Actor: testActor, Reason: testReason,
				TreeID: writerTree, UserID: writerRoot, SponsorID: sponsor, TreeType: treeTypeUnilevel, EnrolledAt: writeTime,
			})
			require.NoError(t, err)
			require.NoError(t, res.ProjectionErr)
			mustPlace(t, env, writerChild, nil)
			before := streamEvents(t, env.events, TreeStreamName(writerTree))
			w, _ = env.writer()

			_, err = w.Move(context.Background(), moveRequest(writerRoot, writerChild, nil))

			require.Error(t, err)
			assert.Equal(t, engineCodeChangeStepRefused, engineCodeOf(err))
			assert.ErrorContains(t, err, "step 0 (move) refused: ROOT_CANNOT_MOVE")
			assert.Len(t, streamEvents(t, env.events, TreeStreamName(writerTree)), len(before))
		})
	}
}

func TestTreeWriterMove_RefusesAPositionRuleBreakAndAppendsNothing(t *testing.T) {
	cases := []struct {
		name     string
		treeType string
		place    *int
		move     *int
		want     string
	}{
		{"unilevel with a position", treeTypeUnilevel, nil, intPtr(0), "unilevel trees have no slots"},
		{"binary with no position", treeTypeBinary, intPtr(0), nil, "has no position"},
		{"matrix with no position", treeTypeMatrix, intPtr(0), nil, "has no position"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newWriterEnv()
			mustAddRoot(t, env, tc.treeType)
			mustPlace(t, env, writerChild, tc.place)
			before := streamEvents(t, env.events, TreeStreamName(writerTree))
			w, _ := env.writer()

			_, err := w.Move(context.Background(), moveRequest(writerChild, writerRoot, tc.move))

			require.ErrorContains(t, err, tc.want)
			require.ErrorContains(t, err, "nothing was appended")
			assert.Len(t, streamEvents(t, env.events, TreeStreamName(writerTree)), len(before))
		})
	}
}

func TestTreeWriterMove_AnEngineRefusalNamesTheStepAndRuleAndAppendsNothing(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	mustPlace(t, env, writerChild, nil)
	placeUnder(t, env, writerOther, writerChild, nil)
	before := streamEvents(t, env.events, TreeStreamName(writerTree))
	w, _ := env.writer()

	_, err := w.Move(context.Background(), moveRequest(writerChild, writerOther, nil))

	require.Error(t, err)
	assert.Equal(t, engineCodeChangeStepRefused, engineCodeOf(err))
	assert.ErrorContains(t, err, "step 0 (move) refused: TARGET_INSIDE_OWN_SUBTREE")
	assert.ErrorContains(t, err, "nothing was appended")
	assert.Len(t, streamEvents(t, env.events, TreeStreamName(writerTree)), len(before))
}

func TestTreeWriterMove_RefusesATakenSlotAndAppendsNothing(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeBinary)
	mustPlace(t, env, writerChild, intPtr(0))
	mustPlace(t, env, writerOther, intPtr(1))
	grand := testUserUUID(4)
	placeUnder(t, env, grand, writerOther, intPtr(0))
	before := streamEvents(t, env.events, TreeStreamName(writerTree))
	w, _ := env.writer()

	_, err := w.Move(context.Background(), moveRequest(grand, writerRoot, intPtr(0)))

	require.Error(t, err)
	assert.Equal(t, engineCodeChangeStepRefused, engineCodeOf(err))
	assert.ErrorContains(t, err, "step 0 (move) refused: POSITION_OCCUPIED")
	assert.ErrorContains(t, err, "nothing was appended")
	assert.Len(t, streamEvents(t, env.events, TreeStreamName(writerTree)), len(before))
}

func TestTreeWriterMove_RefusesATreeWithNoEvents(t *testing.T) {
	env := newWriterEnv()
	w, _ := env.writer()

	_, err := w.Move(context.Background(), moveRequest(writerChild, writerRoot, nil))

	require.EqualError(t, err, "move "+writerChild+" in tree "+writerTree+": stream "+TreeStreamName(writerTree)+" has no events")
}

func TestTreeWriterMove_NamesTheMoveWhenItsProjectionFails(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	mustPlace(t, env, writerChild, nil)
	mustPlace(t, env, writerOther, nil)
	w := NewTreeWriter(env.events, failingRemovalStore{env.store}, env.snapshots, newFakeWriterEngine(), env.locker)

	res, err := w.Move(context.Background(), moveRequest(writerOther, writerChild, nil))

	require.NoError(t, err)
	require.ErrorContains(t, res.ProjectionErr, "project the move of "+writerOther+": failingRemovalStore: ProjectChange refused")
}
