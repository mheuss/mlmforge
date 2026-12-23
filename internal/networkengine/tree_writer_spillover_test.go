package networkengine

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// spillRequest asks for user, sponsored by sponsor, with no parent and no position.
func spillRequest(user, sponsor string) PlaceRequest {
	return PlaceRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: user, SponsorID: sponsor, EnrolledAt: writeTime}
}

// lastPlaced decodes the last event of writerTree's stream as a node_placed.
func lastPlaced(t *testing.T, env *writerEnv) NodePlacedPayload {
	t.Helper()
	all := streamEvents(t, env.events, TreeStreamName(writerTree))
	last := all[len(all)-1]
	require.Equal(t, EventTypeNodePlaced, last.Type)
	var p NodePlacedPayload
	require.NoError(t, json.Unmarshal(last.Payload, &p))
	return p
}

func TestTreeWriterPlace_AMatrixPlacementWithNoPositionTakesTheFirstOpenSlotBelowTheSponsor(t *testing.T) {
	third, placed := testUserUUID(5), testUserUUID(6)
	for name, tc := range map[string]struct {
		under      []string // placed under writerRoot at slots 0, 1, ...
		wantParent string
		wantSlot   int
	}{
		"an open slot under the sponsor": {[]string{writerChild}, writerRoot, 1},
		"the sponsor's slots are full":   {[]string{writerChild, writerOther, third}, writerChild, 0},
	} {
		t.Run(name, func(t *testing.T) {
			env := newWriterEnv()
			mustAddRoot(t, env, treeTypeMatrix)
			for slot, user := range tc.under {
				mustPlace(t, env, user, intPtr(slot))
			}
			w, engine := env.writer()

			res, err := w.Place(context.Background(), spillRequest(placed, writerRoot))

			require.NoError(t, err)
			require.NoError(t, res.ProjectionErr)
			assert.Equal(t, NodePlacedPayload{TreeID: writerTree, UserID: placed, ParentID: tc.wantParent,
				SponsorID: writerRoot, Position: intPtr(tc.wantSlot), TreeType: treeTypeMatrix, EnrolledAt: writeTime},
				lastPlaced(t, env))
			assert.Equal(t, &Placement{ParentID: tc.wantParent, Slot: intPtr(tc.wantSlot)}, res.Placed)
			want := NewChangeSet().Place(placed, tc.wantParent, intPtr(tc.wantSlot), writerRoot, writeTime.Unix()).Steps()
			assert.Equal(t, [][]ChangeStep{want}, engine.checkedSteps)
			row, err := env.store.GetNode(context.Background(), writerTree, placed)
			require.NoError(t, err)
			require.NotNil(t, row)
			assert.Equal(t, tc.wantParent, *row.ParentID)
			assert.Equal(t, tc.wantSlot, *row.Position)
		})
	}
}

func TestTreeWriterPlace_ASwappedSlotChooserDecidesTheSpilloverPlacement(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeMatrix)
	mustPlace(t, env, writerChild, intPtr(0))
	w, _ := env.writer()
	plannedBy(w, func(p *Policy, _ SponsorHistory) { p.Slots = stubSlots{parent: writerChild, position: 2} })

	res, err := w.Place(context.Background(), spillRequest(writerOther, writerRoot))

	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	got := lastPlaced(t, env)
	assert.Equal(t, writerChild, got.ParentID)
	assert.Equal(t, intPtr(2), got.Position)
}

func TestTreeWriterPlace_ASpilloverIsPlannedFromTheCaughtUpTree(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeMatrix)
	unprojected := appendDirect(t, env.events, EventTypeNodePlaced, NodePlacedPayload{TreeID: writerTree,
		UserID: writerChild, ParentID: writerRoot, SponsorID: writerRoot, Position: intPtr(0),
		TreeType: treeTypeMatrix, EnrolledAt: writeTime})
	w, _ := env.writer()

	res, err := w.Place(context.Background(), spillRequest(writerOther, writerRoot))

	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	assert.Equal(t, &CaughtUpEvent{EventID: unprojected.ID, Version: 2, Type: EventTypeNodePlaced}, res.CaughtUp)
	assert.Equal(t, intPtr(1), lastPlaced(t, env).Position, "position of the spilled node")
}

func TestTreeWriterPlace_ASpilloverOfATankedUserReadsNoTreeAndAppendsNothing(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeMatrix)
	mustPlace(t, env, writerChild, intPtr(0))
	remove, _ := env.writer()
	req := removeChild()
	req.PruningMode = PruningHoldingTank
	_, err := remove.Remove(context.Background(), req)
	require.NoError(t, err)
	before := readWritten(t, env.events, env.store)
	w, engine := env.writer()

	_, err = w.Place(context.Background(), spillRequest(writerChild, writerRoot))

	requireRefusal(t, err, policyCodeUserInHoldingTank)
	require.ErrorContains(t, err, "nothing was appended")
	assert.NotContains(t, engine.calls, "get_subtree")
	assert.Empty(t, engine.checkedSteps)
	assert.Equal(t, before, readWritten(t, env.events, env.store), "stream, rows, tank and projected version")
}

func TestTreeWriterPlace_ASpilloverWhoseTankReadFailsReadsNoTreeAndAppendsNothing(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeMatrix)
	engine := newFakeWriterEngine()
	w := NewTreeWriter(env.events, tankReadFailingStore{env.store}, env.snapshots, engine, env.locker)

	_, err := w.Place(context.Background(), spillRequest(writerChild, writerRoot))

	require.EqualError(t, err, "read the holding tank of tree "+writerTree+" for "+writerChild+
		": connection reset by peer; nothing was appended")
	assert.NotContains(t, engine.calls, "get_subtree")
	assert.Empty(t, engine.checkedSteps)
	assert.Len(t, streamEvents(t, env.events, TreeStreamName(writerTree)), 1)
}

func TestTreeWriterPlace_ASpilloverBelowASponsorTheTreeDoesNotHoldAppendsNothing(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeMatrix)
	before := readWritten(t, env.events, env.store)
	w, engine := env.writer()

	_, err := w.Place(context.Background(), spillRequest(writerChild, writerOther))

	requireRefusal(t, err, policyCodeSponsorNotInTree)
	require.EqualError(t, err, "place "+writerChild+" in tree "+writerTree+": placement policy refused [SPONSOR_NOT_IN_TREE]: sponsor "+
		writerOther+" is not in the tree; nothing was appended to stream "+TreeStreamName(writerTree))
	assert.Empty(t, engine.checkedSteps)
	assert.Equal(t, before, readWritten(t, env.events, env.store), "stream, rows, tank and projected version")
}

func TestTreeWriterPlace_ASpilloverWithANilIDIsRefusedBeforeTheLock(t *testing.T) {
	for field, req := range map[string]PlaceRequest{
		"user_id":    spillRequest(uuid.Nil.String(), writerRoot),
		"sponsor_id": spillRequest(writerChild, uuid.Nil.String()),
	} {
		t.Run(field, func(t *testing.T) {
			env := newWriterEnv()
			mustAddRoot(t, env, treeTypeMatrix)
			w := NewTreeWriter(env.events, env.store, env.snapshots, newFakeWriterEngine(), refusingLocker{t})

			_, err := w.Place(context.Background(), req)

			require.EqualError(t, err, "node_placed in tree "+writerTree+" has the nil UUID as "+field)
			assert.Len(t, streamEvents(t, env.events, TreeStreamName(writerTree)), 1)
		})
	}
}

func TestSpilloverSlot_RefusesAPlanThatIsNotOnePlaceStep(t *testing.T) {
	parent := writerRoot
	place := ChangeStep{Kind: StepPlace, UserID: writerOther, ParentID: &parent, Position: intPtr(0)}
	sponsor := ChangeStep{Kind: StepSetSponsor, UserID: writerOther, SponsorID: &parent}
	for name, tc := range map[string]struct {
		steps []ChangeStep
		want  string
	}{
		"no steps":           {nil, "the placement plan holds 0 steps, of kinds []"},
		"two steps":          {[]ChangeStep{place, sponsor}, "the placement plan holds 2 steps, of kinds [place set_sponsor]"},
		"one non-place step": {[]ChangeStep{sponsor}, "the placement plan holds 1 steps, of kinds [set_sponsor]"},
		"a place step with no parent": {[]ChangeStep{{Kind: StepPlace, UserID: writerOther, Position: intPtr(0)}},
			"the placement plan's place step for " + writerOther + " names no parent"},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := spilloverSlot(tc.steps)

			require.EqualError(t, err, tc.want)
		})
	}
}

func TestSpilloverSlot_ReturnsTheSlotOfOnePlaceStep(t *testing.T) {
	parent := writerRoot
	got, position, err := spilloverSlot([]ChangeStep{{Kind: StepPlace, UserID: writerOther, ParentID: &parent, Position: intPtr(1)}})

	require.NoError(t, err)
	assert.Equal(t, writerRoot, got)
	assert.Equal(t, intPtr(1), position)
}

func TestTreeWriterPlace_ASpilloverRefusesASlotThatFailsTheEventChecks(t *testing.T) {
	for name, tc := range map[string]struct {
		slots stubSlots
		want  string
	}{
		"a nil parent": {stubSlots{parent: uuid.Nil.String()},
			"node_placed in tree " + writerTree + " has the nil UUID as parent_id"},
		"a parent that is not canonical": {stubSlots{parent: "urn:uuid:" + writerChild},
			"node_placed in tree " + writerTree + ` has parent_id "urn:uuid:` + writerChild + `", which is not a canonical UUID`},
		"a negative position": {stubSlots{parent: writerChild, position: -1},
			"node_placed for " + writerOther + " in tree " + writerTree + " has negative position -1"},
	} {
		t.Run(name, func(t *testing.T) {
			env := newWriterEnv()
			mustAddRoot(t, env, treeTypeMatrix)
			mustPlace(t, env, writerChild, intPtr(0))
			before := readWritten(t, env.events, env.store)
			w, engine := env.writer()
			plannedBy(w, func(p *Policy, _ SponsorHistory) { p.Slots = tc.slots })

			_, err := w.Place(context.Background(), spillRequest(writerOther, writerRoot))

			require.ErrorContains(t, err, "plan the placement of "+writerOther+" in tree "+writerTree+": ")
			require.ErrorContains(t, err, tc.want)
			require.ErrorContains(t, err, "nothing was appended")
			assert.Empty(t, engine.checkedSteps)
			assert.Equal(t, before, readWritten(t, env.events, env.store), "stream, rows, tank and projected version")
		})
	}
}

func TestTreeWriterPlace_ASpilloverKeepsTheSlotChoosersRefusal(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeMatrix)
	before := readWritten(t, env.events, env.store)
	w, engine := env.writer()
	plannedBy(w, func(p *Policy, _ SponsorHistory) {
		p.Slots = stubSlots{err: &PolicyRefusal{Code: policyCodePositionRequired, Message: "no slot"}}
	})

	_, err := w.Place(context.Background(), spillRequest(writerChild, writerRoot))

	requireRefusal(t, err, policyCodePositionRequired)
	require.EqualError(t, err, "plan the placement of "+writerChild+" in tree "+writerTree+
		": placement policy refused [POSITION_REQUIRED]: no slot; nothing was appended")
	assert.Empty(t, engine.checkedSteps)
	assert.Equal(t, before, readWritten(t, env.events, env.store), "stream, rows, tank and projected version")
}

func TestTreeWriterPlace_ASpilloverTheEngineRefusesAppendsNothing(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeMatrix)
	mustPlace(t, env, writerChild, intPtr(0))
	before := readWritten(t, env.events, env.store)
	w, engine := env.writer()

	_, err := w.Place(context.Background(), spillRequest(writerChild, writerRoot))

	require.Equal(t, engineCodeChangeStepRefused, engineCodeOf(err), "%v", err)
	require.ErrorContains(t, err, "check_change in tree "+writerTree+" returned: ")
	require.ErrorContains(t, err, "refused: "+engineCodeUserAlreadyExists+": ")
	require.ErrorContains(t, err, "nothing was appended")
	require.Len(t, engine.checkedSteps, 1)
	assert.Len(t, engine.appliedSteps, 2, "apply_change calls")
	assert.NotContains(t, engine.appliedSteps, engine.checkedSteps[0], "apply_change calls")
	assert.Equal(t, before, readWritten(t, env.events, env.store), "stream, rows, tank and projected version")
}
