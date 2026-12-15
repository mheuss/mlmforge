package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// lostApplyReplyEngine applies each change set and loses the reply.
type lostApplyReplyEngine struct{ *fakeWriterEngine }

var errLostReply = errors.New("read |0: i/o timeout")

func (e lostApplyReplyEngine) ApplyChange(ctx context.Context, structure string, steps []ChangeStep, eventID string) (ApplyChangeResult, error) {
	if _, err := e.fakeWriterEngine.ApplyChange(ctx, structure, steps, eventID); err != nil {
		return ApplyChangeResult{}, err
	}
	return ApplyChangeResult{}, errLostReply
}

func TestTreeWriter_ALostApplyReplyIsMadeOnceAndIsNotEvidence(t *testing.T) {
	env := newWriterEnv()
	ctx := context.Background()
	inner := newFakeWriterEngine()
	w := NewTreeWriter(env.events, env.store, env.snapshots, lostApplyReplyEngine{inner}, env.locker)

	res, err := w.AddRoot(ctx, unilevelRootRequest())

	require.NoError(t, err)
	require.ErrorIs(t, res.ProjectionErr, errLostReply)
	assert.Len(t, inner.appliedSteps, 1, "apply_change calls")
	row, err := env.store.GetNodeIncludingRemoved(ctx, writerTree, writerRoot)
	require.NoError(t, err)
	assert.Nil(t, row)

	inner = newFakeWriterEngine()
	_, err = NewTreeWriter(env.events, env.store, env.snapshots, lostApplyReplyEngine{inner}, env.locker).
		Reject(ctx, rejectRequest(res.EventID))
	require.ErrorIs(t, err, errLostReply)
	require.ErrorContains(t, err, "is not one reject-event accepts as evidence; nothing was appended")
	assert.Len(t, inner.appliedSteps, 1, "apply_change calls of the retry")

	w, _ = env.writer()
	_, err = w.Reject(ctx, rejectRequest(res.EventID))
	require.ErrorContains(t, err, "returned no error; nothing was appended")
	assert.Len(t, streamEvents(t, env.events, TreeStreamName(writerTree)), 1)
}

func TestTreeWriter_AWriteDoesNotRedeliverAnEventTheLoadReplayed(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	w, engine := env.writer()

	res, err := w.Place(context.Background(), placeRequest(writerChild, nil))

	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	assert.Nil(t, res.CaughtUp)
	require.Len(t, engine.appliedSteps, 2, "apply_change calls")
	assert.Equal(t, " place_root", stepKinds(engine.appliedSteps[0]))
	assert.Equal(t, " place", stepKinds(engine.appliedSteps[1]))
}

func TestTreeWriter_APlacementTheEngineRefusesStoresNothing(t *testing.T) {
	env := newWriterEnv()
	ctx := context.Background()
	mustAddRoot(t, env, treeTypeUnilevel)
	stuck := appendDirect(t, env.events, EventTypeNodePlaced, absentSponsorPlacement())
	w, _ := env.writer()

	_, err := w.Place(ctx, placeRequest(writerOther, nil))

	var caught *CatchUpFailedError
	require.ErrorAs(t, err, &caught)
	assert.Equal(t, stuck.ID, caught.EventID)
	requireStepRefusal(t, err, "SPONSOR_NOT_FOUND")
	row, err := env.store.GetNodeIncludingRemoved(ctx, writerTree, absentSponsorPlacement().UserID)
	require.NoError(t, err)
	assert.Nil(t, row)
	version, found, err := env.store.ProjectedVersion(ctx, writerTree)
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, int64(1), version)
}

// removalOf returns a nodes_changed that detaches user from writerTree, a
// unilevel tree, after steps.
func removalOf(user string, steps ...ChangeStep) NodesChangedPayload {
	return removalIn(writerTree, treeTypeUnilevel, user, steps...)
}

// storedLeafMode is the reason.mode a stored leaf removal carries.
const storedLeafMode RemovalMode = "leaf"

// removalIn returns a nodes_changed that detaches user from tree, after steps.
func removalIn(tree, treeType, user string, steps ...ChangeStep) NodesChangedPayload {
	return NodesChangedPayload{
		Schema: nodesChangedSchema, TreeID: tree, TreeType: treeType, ChangedAt: writeTime.Add(time.Hour),
		Steps:  append(steps, NewChangeSet().DetachLeaf(user).Steps()...),
		Reason: ChangeReason{Kind: changeReasonRemove, UserID: user, Mode: storedLeafMode},
		Policy: policyNameV1,
	}
}

// operatorMoveOf returns a nodes_changed that moves user under parent in
// writerTree, a unilevel tree.
func operatorMoveOf(user, parent string) NodesChangedPayload {
	return NodesChangedPayload{
		Schema: nodesChangedSchema, TreeID: writerTree, TreeType: treeTypeUnilevel, ChangedAt: writeTime.Add(time.Hour),
		Steps:  NewChangeSet().Move(user, parent, nil).Steps(),
		Reason: ChangeReason{Kind: changeReasonOperatorMove, UserID: user},
		Policy: policyNameOperator,
	}
}

func TestCheckNodesChangedShape_AcceptsAnOperatorMove(t *testing.T) {
	require.NoError(t, checkNodesChangedShape(operatorMoveOf(writerChild, writerOther), treeTypeUnilevel))
}

func TestCheckNodesChangedShape_RefusesAnOperatorMoveThatIsNotOneMoveOfItsUser(t *testing.T) {
	cases := []struct {
		name  string
		steps []ChangeStep
		want  string
	}{
		{"no steps", nil, `has reason kind "operator_move" and steps [], not one move`},
		{"two moves", NewChangeSet().Move(writerChild, writerOther, nil).Move(writerChild, writerRoot, nil).Steps(),
			`has reason kind "operator_move" and steps [move move], not one move`},
		{"a move and a detach", NewChangeSet().Move(writerChild, writerOther, nil).DetachLeaf(writerOther).Steps(),
			`has reason kind "operator_move" and steps [move detach_leaf], not one move`},
		{"a sponsor change", NewChangeSet().SetSponsor(writerChild, writerOther).Steps(),
			`has reason kind "operator_move" and steps [set_sponsor], not one move`},
		{"a move of another user", NewChangeSet().Move(writerOther, writerRoot, nil).Steps(),
			"has reason user_id " + writerChild + " and its move step moves " + writerOther},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := operatorMoveOf(writerChild, writerOther)
			p.Steps = tc.steps

			require.ErrorContains(t, checkNodesChangedShape(p, treeTypeUnilevel), tc.want)
		})
	}
}

func TestCheckNodesChangedShape_RefusesAReasonKindItDoesNotKnow(t *testing.T) {
	for name, base := range map[string]NodesChangedPayload{
		"removal steps": removalOf(writerChild),
		"move steps":    operatorMoveOf(writerChild, writerOther),
	} {
		for _, kind := range []string{"", "promote", "Remove"} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				p := base
				p.Reason.Kind = kind

				require.EqualError(t, checkNodesChangedShape(p, treeTypeUnilevel), fmt.Sprintf(
					"nodes_changed in tree %s has reason kind %q, which is neither %q nor %q",
					writerTree, kind, changeReasonRemove, changeReasonOperatorMove))
			})
		}
	}
}

func TestCheckNodesChangedShape_StillRefusesARemovalWithOnlyAMove(t *testing.T) {
	p := removalOf(writerChild)
	p.Steps = NewChangeSet().Move(writerChild, writerOther, nil).Steps()

	require.ErrorContains(t, checkNodesChangedShape(p, treeTypeUnilevel), "has 1 steps, and none detaches a user")
}

func TestChangeReason_AnOperatorMoveCarriesNoMode(t *testing.T) {
	data, err := json.Marshal(ChangeReason{Kind: changeReasonOperatorMove, UserID: writerChild})

	require.NoError(t, err)
	assert.JSONEq(t, `{"kind":"operator_move","user_id":"`+writerChild+`"}`, string(data))
}

// plannedRemoval returns the nodes_changed the resolved policy plans to remove
// user from tree as engine holds it.
func plannedRemoval(t *testing.T, engine treeReader, tree string, shape treeShape, user string, mode RemovalMode) NodesChangedPayload {
	t.Helper()
	view, err := loadTreeView(context.Background(), engine, tree, user, shape.width)
	require.NoError(t, err)
	p := removalIn(tree, shape.treeType, user)
	p.Reason.Mode = mode
	p.Steps, err = planRemoval(view, resolvePolicy(shape, nil, nil), user, mode)
	require.NoError(t, err)
	return p
}

// matrixShapeOf returns the shape of a matrix tree of width.
func matrixShapeOf(width int) treeShape {
	return treeShape{treeType: treeTypeMatrix, width: width, spillover: "breadth_first"}
}

func TestTreeWriter_ANodesChangedIsCaughtUpInTheStoreAndTheEngine(t *testing.T) {
	env := newWriterEnv()
	ctx := context.Background()
	mustAddRoot(t, env, treeTypeUnilevel)
	mustPlace(t, env, writerChild, nil)
	mustPlaceSponsoredBy(t, env, writerOther, writerChild)
	change := appendDirect(t, env.events, EventTypeNodesChanged,
		removalOf(writerChild, NewChangeSet().SetSponsor(writerOther, writerRoot).Steps()...))
	w, engine := env.writer()

	res, err := w.Load(ctx, LoadRequest{TreeID: writerTree, TreeType: treeTypeUnilevel})

	require.NoError(t, err)
	require.NotNil(t, res.CaughtUp)
	assert.Equal(t, CaughtUpEvent{EventID: change.ID, Version: 4, Type: EventTypeNodesChanged}, *res.CaughtUp)
	assert.Equal(t, map[string]string{writerRoot: writerRoot, writerOther: writerRoot}, activeSponsors(t, env.store, writerTree))
	assert.Equal(t, change.ID, removalStamp(t, env.store, writerTree, writerChild), "removal stamp")
	_, err = engine.GetPosition(ctx, writerTree, writerChild)
	assert.True(t, isEngineCode(err, engineCodeUserNotFound), "%v", err)

	again, _ := env.writer()
	reloaded, err := again.Load(ctx, LoadRequest{TreeID: writerTree, TreeType: treeTypeUnilevel})
	require.NoError(t, err)
	assert.Nil(t, reloaded.CaughtUp)
	assert.Equal(t, 2, reloaded.Nodes)
}

// mustPlaceSponsoredBy places user under writerRoot with sponsor.
func mustPlaceSponsoredBy(t *testing.T, env *writerEnv, user, sponsor string) {
	t.Helper()
	w, _ := env.writer()
	req := placeRequest(user, nil)
	req.SponsorID = sponsor
	res, err := w.Place(context.Background(), req)
	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
}

// badChange returns a nodes_changed whose step 1 detaches the root.
func badChange() NodesChangedPayload {
	return removalOf(writerRoot, NewChangeSet().SetSponsor(writerChild, writerRoot).Steps()...)
}

func TestTreeWriter_ANodesChangedTheEngineRefusesNamesItsStepAndRejectEventClearsIt(t *testing.T) {
	env := newWriterEnv()
	ctx := context.Background()
	mustAddRoot(t, env, treeTypeUnilevel)
	mustPlace(t, env, writerChild, nil)
	bad := appendDirect(t, env.events, EventTypeNodesChanged, badChange())
	before := activeSponsors(t, env.store, writerTree)
	w, _ := env.writer()

	_, err := w.Place(ctx, placeRequest(writerOther, nil))

	var caught *CatchUpFailedError
	require.ErrorAs(t, err, &caught)
	assert.Equal(t, bad.ID, caught.EventID)
	assert.ErrorContains(t, err, "[CHANGE_STEP_REFUSED]: step 1 (detach_leaf) refused: ROOT_CANNOT_DETACH")
	assert.Equal(t, before, activeSponsors(t, env.store, writerTree))
	version, _, verr := env.store.ProjectedVersion(ctx, writerTree)
	require.NoError(t, verr)
	assert.Equal(t, int64(2), version)

	w, _ = env.writer()
	rejected, err := w.Reject(ctx, rejectRequest(bad.ID))
	require.NoError(t, err)
	assert.Equal(t, RejectOutcomeRejected, rejected.Outcome)
	require.NoError(t, rejected.ProjectionErr)
	w, _ = env.writer()
	placed, err := w.Place(ctx, placeRequest(writerOther, nil))
	require.NoError(t, err)
	require.NoError(t, placed.ProjectionErr)
}

func TestReplayStream_ANodesChangedTheEngineRefusesNamesItsEventAndStep(t *testing.T) {
	env := newReplayEnv(t)
	env.place(t, writerChild)
	bad := appendDirect(t, env.events, EventTypeNodesChanged, badChange())

	_, err := env.replay(1, 3)

	var replay *TreeReplayError
	require.ErrorAs(t, err, &replay)
	assert.Equal(t, TreeReplayStageReplay, replay.Stage)
	assert.Equal(t, bad.ID, replay.FailedEventID)
	assert.Equal(t, int64(3), replay.FailedVersion)
	assert.ErrorContains(t, err, "[CHANGE_STEP_REFUSED]: step 1 (detach_leaf) refused: ROOT_CANNOT_DETACH")
	assert.False(t, replayRefusedPlacement(replay, bad))
}

func TestTreeWriter_AnUnusableTreeIsDroppedAndTheNextWriteRebuildsIt(t *testing.T) {
	unusable := fakeEngineError(engineCodeTreeUnusable, "the tree is unusable")
	for name, tc := range map[string]struct {
		breakIt  func(*fakeWriterEngine)
		appended int
	}{
		"check": {func(e *fakeWriterEngine) { e.checkErr = unusable }, 0},
		"apply": {func(e *fakeWriterEngine) { e.applyErr = unusable }, 1},
	} {
		t.Run(name, func(t *testing.T) {
			env := newWriterEnv()
			w, engine := env.writer()
			tc.breakIt(engine)

			res, err := w.AddRoot(context.Background(), unilevelRootRequest())

			require.ErrorIs(t, errors.Join(err, res.ProjectionErr), unusable)
			assert.Len(t, streamEvents(t, env.events, TreeStreamName(writerTree)), tc.appended)
			assert.NotContains(t, engine.trees, writerTree)
			assert.Equal(t, "drop_structure", engine.calls[len(engine.calls)-1])

			engine.checkErr, engine.applyErr = nil, nil
			if tc.appended == 0 {
				res, err = w.AddRoot(context.Background(), unilevelRootRequest())
			} else {
				res, err = w.Place(context.Background(), placeRequest(writerChild, nil))
			}
			require.NoError(t, err)
			require.NoError(t, res.ProjectionErr)
		})
	}
}

func TestTreeWriter_AFailedDropOfAnUnusableTreeIsReportedWithIt(t *testing.T) {
	unusable := fakeEngineError(engineCodeTreeUnusable, "the tree is unusable")
	dropErr := errors.New("write |1: broken pipe")
	env := newWriterEnv()
	w, engine := env.writer()
	engine.checkErr, engine.dropErr = unusable, dropErr

	_, err := w.AddRoot(context.Background(), unilevelRootRequest())

	require.ErrorIs(t, err, unusable)
	require.ErrorIs(t, err, dropErr)
	assert.ErrorContains(t, err, "dropping the structure of tree "+writerTree+" returned: write |1: broken pipe")
}

func TestCheckNodesChangedShape_RefusesWhatItCannotProject(t *testing.T) {
	pos := func(p int) *int { return &p }
	step := func(b *ChangeSet) func(*NodesChangedPayload) {
		return func(p *NodesChangedPayload) { p.Steps = append(b.Steps(), p.Steps...) }
	}
	matrix := func(p *NodesChangedPayload) { p.TreeType = treeTypeMatrix }
	cases := []struct {
		name   string
		stream string
		want   string
		mutate []func(*NodesChangedPayload)
	}{
		{"another schema", treeTypeUnilevel, "has schema 2, not 1", []func(*NodesChangedPayload){
			func(p *NodesChangedPayload) { p.Schema = 2 }}},
		{"no schema", treeTypeUnilevel, "has schema 0, not 1", []func(*NodesChangedPayload){
			func(p *NodesChangedPayload) { p.Schema = 0 }}},
		{"another tree type", treeTypeBinary, `has tree_type "unilevel", and the stream records tree type binary`, nil},
		{"no changed_at", treeTypeUnilevel, "has no changed_at", []func(*NodesChangedPayload){
			func(p *NodesChangedPayload) { p.ChangedAt = time.Time{} }}},
		{"no steps", treeTypeUnilevel, "has 0 steps, and none detaches a user", []func(*NodesChangedPayload){
			func(p *NodesChangedPayload) { p.Steps = nil }}},
		{"no detach", treeTypeUnilevel, "has 1 steps, and none detaches a user", []func(*NodesChangedPayload){
			func(p *NodesChangedPayload) { p.Steps = NewChangeSet().SetSponsor(writerOther, writerRoot).Steps() }}},
		{"a placement", treeTypeUnilevel, "step 0 (place) in tree", []func(*NodesChangedPayload){
			step(NewChangeSet().Place(writerOther, writerRoot, nil, writerRoot, 1))}},
		{"a root", treeTypeUnilevel, "step 0 (place_root) in tree", []func(*NodesChangedPayload){
			step(NewChangeSet().Root(writerOther, 1))}},
		{"a user that is not a UUID", treeTypeUnilevel, `user_id "x", which is not a canonical UUID`, []func(*NodesChangedPayload){
			step(NewChangeSet().DetachLeaf("x"))}},
		{"a nil sponsor", treeTypeUnilevel, "has the nil UUID as sponsor_id", []func(*NodesChangedPayload){
			step(NewChangeSet().SetSponsor(writerOther, nilUserID))}},
		{"a unilevel move with a position", treeTypeUnilevel, "unilevel trees have no slots", []func(*NodesChangedPayload){
			step(NewChangeSet().Move(writerOther, writerRoot, pos(0)))}},
		{"a matrix move with no position", treeTypeMatrix, "has no position", []func(*NodesChangedPayload){matrix,
			step(NewChangeSet().Move(writerOther, writerRoot, nil))}},
		{"a matrix move above the ceiling", treeTypeMatrix, "has position 256, outside 0 to 255", []func(*NodesChangedPayload){matrix,
			step(NewChangeSet().Move(writerOther, writerRoot, pos(256)))}},
		{"a subtree with no to_tank", treeTypeMatrix, "to_tank set=false", []func(*NodesChangedPayload){matrix,
			func(p *NodesChangedPayload) { p.Steps = []ChangeStep{{Kind: StepDetachSubtree, UserID: writerChild}} }}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := removalOf(writerChild)
			for _, mutate := range tc.mutate {
				mutate(&p)
			}
			require.ErrorContains(t, checkNodesChangedShape(p, tc.stream), tc.want)
		})
	}
	require.NoError(t, checkNodesChangedShape(removalOf(writerChild), treeTypeUnilevel))
}
