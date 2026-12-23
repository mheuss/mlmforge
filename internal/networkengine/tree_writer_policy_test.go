package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// plannedBy makes w decide every write with the policy edit returns for v1's.
func plannedBy(w *TreeWriter, edit func(p *Policy, h SponsorHistory)) {
	w.policy = func(shape treeShape, h SponsorHistory, s TakenSlots) Policy {
		p := resolvePolicy(shape, h, s)
		p.Name = "stub"
		edit(&p, h)
		return p
	}
}

// lastChange decodes the last event of writerTree's stream as a nodes_changed.
func lastChange(t *testing.T, events platform.EventStore) NodesChangedPayload {
	t.Helper()
	all := streamEvents(t, events, TreeStreamName(writerTree))
	last := all[len(all)-1]
	require.Equal(t, EventTypeNodesChanged, last.Type)
	var p NodesChangedPayload
	require.NoError(t, json.Unmarshal(last.Payload, &p))
	return p
}

// writtenState is one tree's stream, rows, holding tank and projected version.
type writtenState struct {
	events  []platform.Event
	rows    []TreeNodeRow
	tank    []tankRow
	version int64
}

func readWritten(t *testing.T, events platform.EventStore, store TreeStore) writtenState {
	t.Helper()
	return readWrittenTree(t, events, store, writerTree)
}

func readWrittenTree(t *testing.T, events platform.EventStore, store TreeStore, tree string) writtenState {
	t.Helper()
	rows, err := store.GetByTreeDepthOrdered(context.Background(), tree)
	require.NoError(t, err)
	version, _, err := store.ProjectedVersion(context.Background(), tree)
	require.NoError(t, err)
	return writtenState{events: streamEvents(t, events, TreeStreamName(tree)), rows: rows,
		tank: readTank(t, store, tree), version: version}
}

func removeChild() RemoveRequest {
	return RemoveRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: writerChild}
}

func TestTreeWriter_ASwappedRemovalPlannerDecidesTheEvent(t *testing.T) {
	zero, one := 0, 1
	for treeType, tc := range map[string]struct {
		first, second *int
		mode          PruningMode
	}{
		treeTypeUnilevel: {},
		treeTypeBinary:   {first: &zero, second: &one},
		treeTypeMatrix:   {first: &zero, second: &one, mode: PruningPromoteEarliest},
	} {
		t.Run(treeType, func(t *testing.T) {
			env := newWriterEnv()
			mustAddRoot(t, env, treeType)
			mustPlace(t, env, writerChild, tc.first)
			mustPlace(t, env, writerRemoved, tc.second)
			under := placeRequest(writerOther, tc.first)
			under.ParentID = writerRemoved
			placer, _ := env.writer()
			placed, err := placer.Place(context.Background(), under)
			require.NoError(t, err)
			require.NoError(t, placed.ProjectionErr)
			want := NewChangeSet().DetachLeaf(writerChild).Move(writerOther, writerRoot, tc.first).
				SetSponsor(writerOther, writerRemoved).Steps()
			w, _ := env.writer()
			plannedBy(w, func(p *Policy, _ SponsorHistory) { p.Removal = stubRemoval{steps: want, got: new(SponsorChooser)} })
			req := removeChild()
			req.PruningMode = tc.mode

			res, err := w.Remove(context.Background(), req)

			require.NoError(t, err)
			require.NoError(t, res.ProjectionErr)
			got := lastChange(t, env.events)
			assert.Equal(t, want, got.Steps)
			assert.Equal(t, "stub", got.Policy)
			row, err := env.store.GetNode(context.Background(), writerTree, writerOther)
			require.NoError(t, err)
			assert.Equal(t, writerRoot, *row.ParentID)
			assert.Equal(t, tc.first, row.Position)
			assert.Equal(t, writerRemoved, *row.SponsorID)
		})
	}
}

func TestTreeWriter_ASwappedSponsorChooserDecidesTheEvent(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	mustPlace(t, env, writerChild, nil)
	mustPlace(t, env, writerRemoved, nil)
	mustPlaceSponsoredBy(t, env, writerOther, writerChild)
	w, _ := env.writer()
	plannedBy(w, func(p *Policy, _ SponsorHistory) { p.Sponsors = stubSponsors{sponsor: writerRemoved} })

	res, err := w.Remove(context.Background(), removeChild())

	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	assert.Equal(t, NewChangeSet().DetachLeaf(writerChild).SetSponsor(writerOther, writerRemoved).Steps(), lastChange(t, env.events).Steps)
	assert.Equal(t, writerRemoved, activeSponsors(t, env.store, writerTree)[writerOther])
}

func TestTreeWriter_ASwappedTankOrderOrdersTheHoldingTankRead(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeMatrix)
	for n := range 3 {
		require.NoError(t, insertTank(context.Background(), env.store, makeTankRow(writerTree, testUserUUID(21+n), int64(n+5), nil)))
	}
	w, _ := env.writer()

	v1, err := w.HoldingTank(context.Background(), writerTree, nil)
	require.NoError(t, err)
	plannedBy(w, func(p *Policy, _ SponsorHistory) { p.Tank = reverseTank })
	swapped, err := w.HoldingTank(context.Background(), writerTree, nil)
	require.NoError(t, err)

	assert.Equal(t, []string{testUserUUID(21), testUserUUID(22), testUserUUID(23)}, tankUsers(v1))
	assert.Equal(t, []string{testUserUUID(23), testUserUUID(22), testUserUUID(21)}, tankUsers(swapped))
}

func TestTreeWriter_TheHoldingTankReadKeepsOneSponsorsEntries(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeMatrix)
	mine := makeTankRow(writerTree, testUserUUID(21), 5, nil)
	mine.sponsorID = &writerRoot
	require.NoError(t, insertTank(context.Background(), env.store, mine))
	require.NoError(t, insertTank(context.Background(), env.store, makeTankRow(writerTree, testUserUUID(22), 6, nil)))
	w, _ := env.writer()

	got, err := w.HoldingTank(context.Background(), writerTree, &writerRoot)

	require.NoError(t, err)
	assert.Equal(t, []string{testUserUUID(21)}, tankUsers(got))
}

func TestTreeWriter_TheHoldingTankReadRefusesATreeWithNoStream(t *testing.T) {
	w, _ := newWriterEnv().writer()

	_, err := w.HoldingTank(context.Background(), writerTree, nil)

	require.ErrorContains(t, err, "has no events")
}

func TestTreeWriter_ThePolicysSponsorHistoryReadsUnderTheWritesContext(t *testing.T) {
	w, _ := newWriterEnv().writer()
	var history SponsorHistory
	plannedBy(w, func(_ *Policy, h SponsorHistory) { history = h })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	w.policyFor(ctx, writerTree, unilevelShape)
	_, _, err := history.SponsorOf(writerRoot)

	require.ErrorIs(t, err, context.Canceled)
}

func TestTreeWriter_TheHoldingTankReadRefusesAnIDThatIsNotAUUID(t *testing.T) {
	w, _ := newWriterEnv().writer()
	bad := "nope"

	_, err := w.HoldingTank(context.Background(), bad, nil)
	require.ErrorContains(t, err, "tree_id")
	_, err = w.HoldingTank(context.Background(), writerTree, &bad)
	require.ErrorContains(t, err, "sponsor_id")
}

// historySponsors records what the history says of each recruit's departed
// sponsor, and chooses writerRoot.
type historySponsors struct{ read map[string]string }

func (s historySponsors) ChooseSponsor(_ TreeView, h SponsorHistory, recruitID string, _ map[string]bool) (string, error) {
	sponsor, _, err := h.SponsorOf(writerRemoved)
	s.read[recruitID] = sponsor
	return writerRoot, err
}

func TestTreeWriter_APlanReadsDepartedSponsorsFromItsOwnTree(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	mustPlace(t, env, writerChild, nil)
	mustPlaceSponsoredBy(t, env, writerOther, writerChild)
	mustPlaceSponsoredBy(t, env, writerRemoved, writerOther)
	req := removeChild()
	req.UserID = writerRemoved
	first, _ := env.writer()
	res, err := first.Remove(context.Background(), req)
	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	require.NoError(t, env.store.ProjectInsert(context.Background(),
		makeUUIDNode(testNodeUUID(70), testTreeUUID(2), writerRemoved, 0, nil, ptr(writerRemoved), nil), 1))
	read := map[string]string{}
	w, _ := env.writer()
	plannedBy(w, func(p *Policy, h SponsorHistory) {
		p.Removal, p.Sponsors = v1Removal{History: h}, historySponsors{read: read}
	})

	_, err = w.Remove(context.Background(), removeChild())

	require.NoError(t, err)
	assert.Equal(t, map[string]string{writerOther: writerOther}, read)
}

// sponsorReadFailingStore fails every SponsorOf.
type sponsorReadFailingStore struct{ TreeStore }

func (sponsorReadFailingStore) SponsorOf(context.Context, string, string) (string, bool, error) {
	return "", false, errors.New("connection reset by peer")
}

func TestTreeWriter_AFailedDepartedSponsorReadAppendsNothing(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	mustPlace(t, env, writerChild, nil)
	mustPlaceSponsoredBy(t, env, writerOther, writerChild)
	w := NewTreeWriter(env.events, sponsorReadFailingStore{env.store}, env.snapshots, newFakeWriterEngine(), env.locker)
	plannedBy(w, func(p *Policy, h SponsorHistory) {
		p.Removal, p.Sponsors = v1Removal{History: h}, historySponsors{read: map[string]string{}}
	})

	_, err := w.Remove(context.Background(), removeChild())

	require.ErrorContains(t, err, "connection reset by peer")
	require.ErrorContains(t, err, "nothing was appended")
	assert.Len(t, streamEvents(t, env.events, TreeStreamName(writerTree)), 3)
}

func TestTreeWriter_AStreamLoadsWithoutAskingAPolicy(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	mustPlace(t, env, writerChild, nil)
	mustPlaceSponsoredBy(t, env, writerOther, writerChild)
	first, _ := env.writer()
	_, err := first.Remove(context.Background(), removeChild())
	require.NoError(t, err)
	w, engine := env.writer()
	w.policy = func(treeShape, SponsorHistory, TakenSlots) Policy { panic("the load asked for a policy") }

	loaded, err := w.Load(context.Background(), loadRequest())

	require.NoError(t, err)
	assert.Equal(t, 2, loaded.Nodes)
	assert.Equal(t, []string{" place_root", " place", " place", " detach_leaf set_sponsor"}, appliedKinds(engine))
}

// appliedKinds lists the step kinds of each change set engine applied.
func appliedKinds(engine *fakeWriterEngine) []string {
	var out []string
	for _, steps := range engine.appliedSteps {
		out = append(out, stepKinds(steps))
	}
	return out
}

func TestTreeWriter_AStepAPolicyPlannedWrongIsRefusedAndAppendsNothing(t *testing.T) {
	it := newWriterIntegration(t)
	ctx := context.Background()
	it.addUnilevelRoot(t, writerTree, writerRoot)
	for _, p := range []struct{ user, sponsor string }{{writerChild, writerRoot}, {writerOther, writerChild}} {
		res, err := it.writer(t).Place(ctx, PlaceRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: p.user, ParentID: writerRoot,
			SponsorID: p.sponsor, EnrolledAt: writeTime})
		require.NoError(t, err)
		require.NoError(t, res.ProjectionErr)
	}
	before := readWritten(t, it.events, it.store)
	w := it.writer(t)
	plannedBy(w, func(p *Policy, _ SponsorHistory) {
		p.Removal = stubRemoval{steps: NewChangeSet().DetachLeaf(writerChild).Steps(), got: new(SponsorChooser)}
	})

	_, err := w.Remove(ctx, removeChild())

	require.Equal(t, engineCodeSponsorlessNonRoot, engineCodeOf(err), "%v", err)
	require.ErrorContains(t, err, "nothing was appended")
	assert.Equal(t, before, readWritten(t, it.events, it.store))
}

func TestTreeWriter_APlanWithAStepItMayNotRecordAppendsNothing(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	mustPlace(t, env, writerChild, nil)
	w, engine := env.writer()
	plannedBy(w, func(p *Policy, _ SponsorHistory) {
		p.Removal = stubRemoval{steps: NewChangeSet().DetachLeaf(writerChild).Place(writerOther, writerRoot, nil, writerRoot, 1).Steps(),
			got: new(SponsorChooser)}
	})

	_, err := w.Remove(context.Background(), removeChild())

	require.ErrorContains(t, err, "step 1 (place)")
	require.ErrorContains(t, err, "nothing was appended")
	assert.Empty(t, engine.checkedSteps)
	assert.Len(t, streamEvents(t, env.events, TreeStreamName(writerTree)), 2)
}

func TestTreeWriter_ARemovalWithNoTimeAppendsNothing(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	mustPlace(t, env, writerChild, nil)
	w, _ := env.writer(withClock(at(time.Time{})))

	_, err := w.Remove(context.Background(), removeChild())

	require.ErrorContains(t, err, "has no changed_at")
	assert.Len(t, streamEvents(t, env.events, TreeStreamName(writerTree)), 2)
}

func TestTreeWriter_APlacementOfATankedUserIsNotCheckedAndAppendsNothing(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeMatrix)
	mustPlace(t, env, writerChild, intPtr(0))
	remove, _ := env.writer()
	req := removeChild()
	req.PruningMode = PruningHoldingTank
	_, err := remove.Remove(context.Background(), req)
	require.NoError(t, err)
	w, engine := env.writer()

	_, err = w.Place(context.Background(), placeRequest(writerChild, intPtr(1)))

	requireRefusal(t, err, policyCodeUserInHoldingTank)
	require.ErrorContains(t, err, "nothing was appended")
	assert.Empty(t, engine.checkedSteps)
	assert.Len(t, streamEvents(t, env.events, TreeStreamName(writerTree)), 3)
}

func TestTreeWriter_AWriteIsDecidedFromTheCaughtUpTreeAndTank(t *testing.T) {
	remove := removeChild()
	remove.PruningMode = PruningHoldingTank
	for name, tc := range map[string]struct {
		write   func(*TreeWriter) (WriteResult, error)
		refused func(*testing.T, error)
	}{
		"a placement of the tanked user": {
			func(w *TreeWriter) (WriteResult, error) {
				return w.Place(context.Background(), placeRequest(writerChild, intPtr(1)))
			},
			func(t *testing.T, err error) { requireRefusal(t, err, policyCodeUserInHoldingTank) },
		},
		"a removal of the tanked user": {
			func(w *TreeWriter) (WriteResult, error) { return w.Remove(context.Background(), remove) },
			func(t *testing.T, err error) {
				require.Equal(t, engineCodeUserNotFound, engineCodeOf(err), "%v", err)
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			env := newWriterEnv()
			mustAddRoot(t, env, treeTypeMatrix)
			mustPlace(t, env, writerChild, intPtr(0))
			failing := NewTreeWriter(env.events, &failOnceRemovalStore{TreeStore: env.store}, env.snapshots,
				newFakeWriterEngine(), env.locker)
			removed, err := failing.Remove(context.Background(), remove)
			require.NoError(t, err)
			require.ErrorContains(t, removed.ProjectionErr, "first ProjectChange refused")
			require.Empty(t, heldUsers(t, env.store, writerTree))
			w, engine := env.writer()

			res, err := tc.write(w)

			tc.refused(t, err)
			require.NotNil(t, res.CaughtUp)
			assert.Equal(t, removed.EventID, res.CaughtUp.EventID)
			assert.Equal(t, []string{writerChild}, heldUsers(t, env.store, writerTree))
			assert.Empty(t, engine.checkedSteps)
			assert.Len(t, streamEvents(t, env.events, TreeStreamName(writerTree)), 3)
		})
	}
}

var errTankReadFailed = errors.New("connection reset by peer")

// tankReadFailingStore fails every InHoldingTank.
type tankReadFailingStore struct{ TreeStore }

func (tankReadFailingStore) InHoldingTank(context.Context, string, string) (bool, error) {
	return false, errTankReadFailed
}

func TestTreeWriter_AFailedTankReadAppendsNothing(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeMatrix)
	w := NewTreeWriter(env.events, tankReadFailingStore{env.store}, env.snapshots, newFakeWriterEngine(), env.locker)

	_, err := w.Place(context.Background(), placeRequest(writerChild, intPtr(1)))

	require.EqualError(t, err, "read the holding tank of tree "+writerTree+" for "+writerChild+
		": connection reset by peer; nothing was appended")
	assert.Len(t, streamEvents(t, env.events, TreeStreamName(writerTree)), 1)
}

func TestTreeWriter_EveryWriteAppendsADecisionEvent(t *testing.T) {
	zero := 0
	for treeType, tc := range map[string]struct {
		slot  *int
		modes []PruningMode
	}{
		treeTypeUnilevel: {nil, []PruningMode{""}},
		treeTypeBinary:   {&zero, []PruningMode{""}},
		treeTypeMatrix:   {&zero, []PruningMode{PruningPromoteEarliest, PruningHoldingTank}},
	} {
		for _, mode := range tc.modes {
			t.Run(treeType+" "+string(mode), func(t *testing.T) {
				env := newWriterEnv()
				mustAddRoot(t, env, treeType)
				mustPlace(t, env, writerChild, tc.slot)
				w, _ := env.writer()
				req := removeChild()
				req.PruningMode = mode
				_, err := w.Remove(context.Background(), req)
				require.NoError(t, err)

				var types []string
				for _, ev := range streamEvents(t, env.events, TreeStreamName(writerTree)) {
					types = append(types, ev.Type)
				}
				assert.Equal(t, []string{EventTypeRootAdded, EventTypeNodePlaced, EventTypeNodesChanged}, types)
			})
		}
	}
}

func TestTreeWriter_AStreamEndingInANodeRemovedIsRefused(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	mustPlace(t, env, writerChild, nil)
	removed := appendDirect(t, env.events, EventTypeNodeRemoved, map[string]string{"tree_id": writerTree, "user_id": writerChild})
	want := fmt.Sprintf("stream %s ends with event %s at version 3 of type %q, which catch-up does not redeliver; nothing was appended",
		TreeStreamName(writerTree), removed.ID, EventTypeNodeRemoved)

	w, _ := env.writer()
	_, writeErr := w.Place(context.Background(), placeRequest(writerOther, nil))
	l, _ := env.writer()
	_, loadErr := l.Load(context.Background(), loadRequest())
	r, _ := env.writer()
	_, rejectErr := r.Reject(context.Background(), rejectRequest(removed.ID))

	require.EqualError(t, writeErr, want)
	require.EqualError(t, loadErr, want)
	require.ErrorContains(t, rejectErr, EventTypeNodeRemoved)
	assert.Len(t, streamEvents(t, env.events, TreeStreamName(writerTree)), 3)
	row, err := env.store.GetNode(context.Background(), writerTree, writerChild)
	require.NoError(t, err)
	assert.NotNil(t, row)
}

func TestRejectionEvidence_APolicyRefusalCountsWhenItsCodeDoes(t *testing.T) {
	w, _ := newWriterEnv().writer()
	last := platform.Event{ID: testNodeUUID(5), Type: EventTypeNodesChanged, Version: 2}
	for code, want := range map[string]bool{
		policyCodeCannotRemoveRoot:          true,
		"HAS_CHILDREN":                      true,
		policyCodeRemovalDownlineDoesNotFit: false,
		policyCodeSponsorlessWithRecruits:   true,
		policyCodePositionRequired:          true,
		policyCodeUserInHoldingTank:         true,
		policyCodeSponsorNotInTree:          false,
		"A_CODE_NO_POLICY_HAS_A_REASON_FOR": false,
	} {
		t.Run(code, func(t *testing.T) {
			refusal := caughtUpFailure(last, fmt.Errorf("plan: %w", &PolicyRefusal{Code: code, Message: "refused"}))

			got, err := w.rejectionEvidence(context.Background(), writerTree, unilevelShape, last, refusal)

			require.NoError(t, err)
			assert.Equal(t, want, got)
		})
	}
}
