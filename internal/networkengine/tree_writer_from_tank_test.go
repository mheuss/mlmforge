package networkengine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	fromTankS     = testUserUUID(121)
	fromTankX     = testUserUUID(122)
	fromTankY     = testUserUUID(123)
	fromTankZ     = testUserUUID(124)
	fromTankGhost = testUserUUID(125)
)

type stubTankSponsors struct{ sponsor string }

func (s stubTankSponsors) ChooseTankSponsor(TreeMembership, TankMembership, SponsorHistory, string, bool) (string, error) {
	return s.sponsor, nil
}

// enrollmentFailingStore fails every TankEnrollment with err.
type enrollmentFailingStore struct {
	*MemoryTreeStore
	err error
}

func (s *enrollmentFailingStore) TankEnrollment(context.Context, string, string) (time.Time, bool, error) {
	return time.Time{}, false, s.err
}

// tankSAndX places S under the root and X under S, sponsored by S, then removes
// S with holding-tank pruning.
func tankSAndX(t *testing.T, env *writerEnv) {
	t.Helper()
	mustAddRoot(t, env, treeTypeMatrix)
	writeLayout(t, env, []subtreePlacement{
		{fromTankS, writerRoot, writerRoot, 0, 100},
		{fromTankX, fromTankS, fromTankS, 0, 200},
	})
	mustRemoveMatrix(t, env, fromTankS, PruningHoldingTank)
}

// mustRemoveMatrix removes user from writerTree's matrix under mode through a writer.
func mustRemoveMatrix(t *testing.T, env *writerEnv, user string, mode PruningMode) {
	t.Helper()
	w, _ := env.writer()
	res, err := w.Remove(context.Background(), RemoveRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: user,
		PruningMode: mode})
	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
}

// fromTank asks for user to leave writerTree's holding tank, at parent and position when given.
func fromTank(user, parent string, position *int) PlaceFromTankRequest {
	return PlaceFromTankRequest{Actor: testActor, Reason: testReason, TreeID: writerTree, UserID: user, ParentID: parent, Position: position}
}

// requireInTank fails t unless user's active holding-tank entry in writerTree matches want.
func requireInTank(t *testing.T, env *writerEnv, user string, want bool) {
	t.Helper()
	held, err := env.store.InHoldingTank(context.Background(), writerTree, user)
	require.NoError(t, err)
	require.Equal(t, want, held, "active holding-tank entry of %s", user)
}

func TestTreeWriterPlaceFromTank_PlacesTheUserAtTheNamedSlotWithTheirRecordedSponsor(t *testing.T) {
	env := newWriterEnv()
	tankSAndX(t, env)
	tanked, held, err := env.store.TankEnrollment(context.Background(), writerTree, fromTankS)
	require.NoError(t, err)
	require.True(t, held)
	w, engine := env.writer()

	res, err := w.PlaceFromTank(context.Background(), fromTank(fromTankS, writerRoot, intPtr(2)))

	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	enrolled := writeTime.Add(100 * time.Second)
	require.Equal(t, enrolled, tanked, "enrolled_at of S's tank entry")
	assert.Equal(t, NodePlacedPayload{TreeID: writerTree, UserID: fromTankS, ParentID: writerRoot, SponsorID: writerRoot,
		Position: intPtr(2), TreeType: treeTypeMatrix, EnrolledAt: enrolled}, lastPlaced(t, env))
	want := NewChangeSet().Place(fromTankS, writerRoot, intPtr(2), writerRoot, enrolled.Unix()).Steps()
	assert.Equal(t, [][]ChangeStep{want}, engine.checkedSteps)
	requireInTank(t, env, fromTankS, false)
	requireInTank(t, env, fromTankX, true)
	row, err := env.store.GetNode(context.Background(), writerTree, fromTankS)
	require.NoError(t, err)
	require.NotNil(t, row)
	assert.Equal(t, writerRoot, *row.ParentID)
	assert.Equal(t, 2, *row.Position)
	assert.Equal(t, tanked, row.EnrolledAt.UTC(), "enrolled_at of S's placed row against its tank entry")
}

func TestTreeWriterPlaceFromTank_WithNeitherParentNorPositionTakesTheFirstOpenSlotBelowTheNewSponsor(t *testing.T) {
	env := newWriterEnv()
	tankSAndX(t, env)
	mustPlace(t, env, writerChild, intPtr(0))
	w, _ := env.writer()

	res, err := w.PlaceFromTank(context.Background(), fromTank(fromTankS, "", nil))

	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	got := lastPlaced(t, env)
	assert.Equal(t, writerRoot, got.SponsorID)
	assert.Equal(t, writerRoot, got.ParentID)
	assert.Equal(t, intPtr(1), got.Position)
	assert.Equal(t, &Placement{ParentID: writerRoot, Slot: intPtr(1)}, res.Placed)
	requireInTank(t, env, fromTankS, false)
}

func TestTreeWriterPlaceFromTank_RefusesWhileTheSponsorIsStillInTheTank(t *testing.T) {
	for name, req := range map[string]PlaceFromTankRequest{
		"at a slot the policy chooses": fromTank(fromTankX, "", nil),
		"at a named slot":              fromTank(fromTankX, writerRoot, intPtr(1)),
	} {
		t.Run(name, func(t *testing.T) {
			env := newWriterEnv()
			tankSAndX(t, env)
			before := readWritten(t, env.events, env.store)
			w, engine := env.writer()

			_, err := w.PlaceFromTank(context.Background(), req)

			requireRefusal(t, err, policyCodeSponsorInHoldingTank, "the recorded sponsor of user "+fromTankX+" is "+fromTankS+",")
			assert.ErrorContains(t, err, "nothing was appended")
			assert.Empty(t, engine.checkedSteps)
			assert.Equal(t, before, readWritten(t, env.events, env.store))
			requireInTank(t, env, fromTankX, true)
			requireInTank(t, env, fromTankS, true)
		})
	}
}

func TestTreeWriterPlaceFromTank_SkipWaitingSponsorClimbsPastASponsorInTheTank(t *testing.T) {
	env := newWriterEnv()
	tankSAndX(t, env)
	w, _ := env.writer()
	req := fromTank(fromTankX, writerRoot, intPtr(1))
	req.SkipWaitingSponsor = true

	res, err := w.PlaceFromTank(context.Background(), req)

	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	assert.Equal(t, writerRoot, lastPlaced(t, env).SponsorID, "sponsor of X")
	requireInTank(t, env, fromTankX, false)
	requireInTank(t, env, fromTankS, true)
}

func TestTreeWriterPlaceFromTank_ClimbsPastASponsorWhoLeftTheTree(t *testing.T) {
	ctx := context.Background()
	env := newWriterEnv()
	tankSAndX(t, env)
	w, _ := env.writer()
	res, err := w.PlaceFromTank(ctx, fromTank(fromTankS, "", nil))
	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	mustRemoveMatrix(t, env, fromTankS, PruningPromoteEarliest)
	w, _ = env.writer()

	res, err = w.PlaceFromTank(ctx, fromTank(fromTankX, "", nil))

	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	got := lastPlaced(t, env)
	assert.Equal(t, writerRoot, got.SponsorID, "sponsor of X")
	assert.Equal(t, writerRoot, got.ParentID)
	assert.Equal(t, intPtr(0), got.Position)
	w, _ = env.writer()
	res, err = w.Place(ctx, spillRequest(fromTankY, fromTankX))
	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	assert.Equal(t, map[string]string{writerRoot: writerRoot, fromTankX: writerRoot, fromTankY: fromTankX},
		activeSponsors(t, env.store, writerTree))
}

func TestTreeWriterPlaceFromTank_RefusesWhenNobodyUpTheSponsorHistoryIsInTheTree(t *testing.T) {
	ctx := context.Background()
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeMatrix)
	row := makeTankRow(writerTree, fromTankZ, 1, nil)
	row.sponsorID = ptr(fromTankGhost)
	require.NoError(t, insertTank(ctx, env.store, row))
	before := readWritten(t, env.events, env.store)
	w, _ := env.writer()

	_, err := w.PlaceFromTank(ctx, fromTank(fromTankZ, "", nil))

	requireRefusal(t, err, policyCodeNoSurvivingSponsor, "user "+fromTankZ+" has no sponsor in the tree",
		"the climb reached "+fromTankGhost+", which has no recorded sponsor")
	assert.ErrorContains(t, err, "plan the placement of "+fromTankZ+" from the holding tank of tree "+writerTree+": ")
	assert.ErrorContains(t, err, "nothing was appended")
	assert.Equal(t, before, readWritten(t, env.events, env.store))
	requireInTank(t, env, fromTankZ, true)
}

func TestTreeWriterPlaceFromTank_RefusesAUserWithNoActiveTankEntry(t *testing.T) {
	for name, user := range map[string]string{
		"a user the tree never held": writerOther,
		"a user in the tree":         writerChild,
		"a user already placed back": fromTankS,
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			env := newWriterEnv()
			tankSAndX(t, env)
			mustPlace(t, env, writerChild, intPtr(1))
			w, _ := env.writer()
			res, err := w.PlaceFromTank(ctx, fromTank(fromTankS, writerRoot, intPtr(0)))
			require.NoError(t, err)
			require.NoError(t, res.ProjectionErr)
			before := readWritten(t, env.events, env.store)
			w, _ = env.writer()

			_, err = w.PlaceFromTank(ctx, fromTank(user, "", nil))

			requireRefusal(t, err, policyCodeUserNotInHoldingTank, "user "+user+" has no active holding-tank entry")
			assert.ErrorContains(t, err, "nothing was appended")
			assert.Equal(t, before, readWritten(t, env.events, env.store))
		})
	}
}

func TestTreeWriterPlaceFromTank_AFailedTankReadIsNotARefusal(t *testing.T) {
	env := newWriterEnv()
	tankSAndX(t, env)
	before := readWritten(t, env.events, env.store)
	readErr := errors.New("connection reset")
	store := &enrollmentFailingStore{MemoryTreeStore: env.store, err: readErr}
	w := NewTreeWriter(env.events, store, env.snapshots, newFakeWriterEngine(), env.locker)

	_, err := w.PlaceFromTank(context.Background(), fromTank(fromTankS, "", nil))

	require.ErrorIs(t, err, readErr)
	var refusal *PolicyRefusal
	assert.False(t, errors.As(err, &refusal), "a policy refusal in %v", err)
	assert.ErrorContains(t, err, "read the holding-tank entry")
	assert.ErrorContains(t, err, "nothing was appended")
	assert.Equal(t, before, readWritten(t, env.events, env.store))
}

func TestTreeWriterPlaceFromTank_AFailedReadOfTheSponsorsTankEntryIsNotARefusal(t *testing.T) {
	env := newWriterEnv()
	tankSAndX(t, env)
	before := readWritten(t, env.events, env.store)
	w := NewTreeWriter(env.events, tankReadFailingStore{env.store}, env.snapshots, newFakeWriterEngine(), env.locker)

	_, err := w.PlaceFromTank(context.Background(), fromTank(fromTankX, "", nil))

	require.ErrorIs(t, err, errTankReadFailed)
	var refusal *PolicyRefusal
	assert.False(t, errors.As(err, &refusal), "a policy refusal in %v", err)
	assert.ErrorContains(t, err, "read whether "+fromTankS+" is in the holding tank")
	assert.ErrorContains(t, err, "nothing was appended")
	assert.Equal(t, before, readWritten(t, env.events, env.store))
}

func TestTreeWriterPlaceFromTank_RefusesOneOfParentAndPosition(t *testing.T) {
	for name, req := range map[string]PlaceFromTankRequest{
		"a parent and no position": fromTank(fromTankS, writerRoot, nil),
		"a position and no parent": fromTank(fromTankS, "", intPtr(0)),
	} {
		t.Run(name, func(t *testing.T) {
			env := newWriterEnv()
			tankSAndX(t, env)
			before := readWritten(t, env.events, env.store)
			w, _ := env.writer()

			_, err := w.PlaceFromTank(context.Background(), req)

			requireRefusal(t, err, policyCodePositionRequired)
			assert.Equal(t, before, readWritten(t, env.events, env.store))
			requireInTank(t, env, fromTankS, true)
		})
	}
}

func TestTreeWriterPlaceFromTank_RefusesAnOutOfRangePositionBeforeReadingTheTank(t *testing.T) {
	for name, tc := range map[string]struct {
		position int
		want     string
	}{
		"negative":           {-1, "has negative position -1"},
		"above the u8 slots": {300, "has position 300 above the 255 slot ceiling"},
	} {
		t.Run(name, func(t *testing.T) {
			env := newWriterEnv()
			tankSAndX(t, env)
			before := readWritten(t, env.events, env.store)
			engine := newFakeWriterEngine()
			w := NewTreeWriter(env.events, env.store, env.snapshots, engine, refusingLocker{t})

			_, err := w.PlaceFromTank(context.Background(), fromTank(fromTankS, writerRoot, intPtr(tc.position)))

			require.ErrorContains(t, err, tc.want)
			var refusal *PolicyRefusal
			assert.False(t, errors.As(err, &refusal), "refused as a policy refusal: %v", err)
			assert.Empty(t, engine.checkedSteps)
			assert.Equal(t, before, readWritten(t, env.events, env.store))
			requireInTank(t, env, fromTankS, true)
		})
	}
}

func TestTreeWriterPlaceFromTank_RefusesATreeThatIsNotAMatrix(t *testing.T) {
	for _, treeType := range []string{treeTypeUnilevel, treeTypeBinary} {
		t.Run(treeType, func(t *testing.T) {
			env := newWriterEnv()
			mustAddRoot(t, env, treeType)
			before := readWritten(t, env.events, env.store)
			w, _ := env.writer()

			_, err := w.PlaceFromTank(context.Background(), fromTank(writerChild, "", nil))

			require.EqualError(t, err, "place "+writerChild+" from the holding tank of tree "+writerTree+": stream "+
				TreeStreamName(writerTree)+" records tree type "+treeType+
				" at version 1, and a placement from the holding tank takes a matrix tree")
			assert.Equal(t, before, readWritten(t, env.events, env.store))
		})
	}
}

func TestTreeWriterPlaceFromTank_ReadsTheTankAfterCatchingUp(t *testing.T) {
	env := newWriterEnv()
	tankSAndX(t, env)
	unprojected := appendDirect(t, env.events, EventTypeNodePlaced, NodePlacedPayload{
		TreeID: writerTree, UserID: fromTankS, ParentID: writerRoot, SponsorID: writerRoot, Position: intPtr(0),
		TreeType: treeTypeMatrix, EnrolledAt: writeTime.Add(100 * time.Second),
	})
	requireInTank(t, env, fromTankS, true)
	w, engine := env.writer()

	_, err := w.PlaceFromTank(context.Background(), fromTank(fromTankS, "", nil))

	requireRefusal(t, err, policyCodeUserNotInHoldingTank, "user "+fromTankS+" has no active holding-tank entry")
	assert.Empty(t, engine.checkedSteps)
	requireInTank(t, env, fromTankS, false)
	stored, err := env.events.ReadLastEvent(context.Background(), TreeStreamName(writerTree))
	require.NoError(t, err)
	require.NotNil(t, stored)
	assert.Equal(t, unprojected.ID, stored.ID, "last event on the stream")
}

func TestTreeWriterPlaceFromTank_AnOccupiedSlotIsRefusedAndLeavesTheUserInTheTank(t *testing.T) {
	env := newWriterEnv()
	tankSAndX(t, env)
	mustPlace(t, env, writerChild, intPtr(0))
	before := readWritten(t, env.events, env.store)
	w, _ := env.writer()

	_, err := w.PlaceFromTank(context.Background(), fromTank(fromTankS, writerRoot, intPtr(0)))

	require.ErrorContains(t, err, "check_change in tree "+writerTree+" returned: ")
	assert.ErrorContains(t, err, "nothing was appended")
	assert.Equal(t, before, readWritten(t, env.events, env.store))
	requireInTank(t, env, fromTankS, true)
}

func TestTreeWriterPlaceFromTank_ASwappedTankSponsorChooserDecidesTheSponsor(t *testing.T) {
	env := newWriterEnv()
	tankSAndX(t, env)
	mustPlace(t, env, writerChild, intPtr(1))
	w, _ := env.writer()
	plannedBy(w, func(p *Policy, _ SponsorHistory) { p.TankSponsors = stubTankSponsors{sponsor: writerChild} })

	res, err := w.PlaceFromTank(context.Background(), fromTank(fromTankS, writerRoot, intPtr(2)))

	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	assert.Equal(t, writerChild, lastPlaced(t, env).SponsorID)
}

func TestTreeWriterPlaceFromTank_ASwappedSlotChooserDecidesTheSlot(t *testing.T) {
	env := newWriterEnv()
	tankSAndX(t, env)
	mustPlace(t, env, writerChild, intPtr(1))
	w, _ := env.writer()
	plannedBy(w, func(p *Policy, _ SponsorHistory) { p.Slots = stubSlots{parent: writerChild, position: 2} })

	res, err := w.PlaceFromTank(context.Background(), fromTank(fromTankS, "", nil))

	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	got := lastPlaced(t, env)
	assert.Equal(t, writerChild, got.ParentID)
	assert.Equal(t, intPtr(2), got.Position)
	assert.Equal(t, writerRoot, got.SponsorID)
}

func TestTreeWriterPlaceFromTank_ClimbsAfterCatchingUp(t *testing.T) {
	env := newWriterEnv()
	tankSAndX(t, env)
	appendDirect(t, env.events, EventTypeNodePlaced, NodePlacedPayload{
		TreeID: writerTree, UserID: fromTankS, ParentID: writerRoot, SponsorID: writerRoot, Position: intPtr(0),
		TreeType: treeTypeMatrix, EnrolledAt: writeTime.Add(100 * time.Second),
	})
	w, _ := env.writer()

	res, err := w.PlaceFromTank(context.Background(), fromTank(fromTankX, writerRoot, intPtr(1)))

	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	assert.Equal(t, fromTankS, lastPlaced(t, env).SponsorID, "sponsor of X")
}

func TestTreeWriterPlaceFromTank_RefusesANilIDBeforeTheLock(t *testing.T) {
	nilID := uuid.Nil.String()
	for name, tc := range map[string]struct {
		req     PlaceFromTankRequest
		wantErr string
	}{
		"a user who is nil":    {fromTank(nilID, "", nil), "node_placed in tree " + writerTree + " has the nil UUID as user_id"},
		"a parent that is nil": {fromTank(fromTankS, nilID, intPtr(0)), "node_placed in tree " + writerTree + " has the nil UUID as parent_id"},
	} {
		t.Run(name, func(t *testing.T) {
			env := newWriterEnv()
			mustAddRoot(t, env, treeTypeMatrix)
			w := NewTreeWriter(env.events, env.store, env.snapshots, newFakeWriterEngine(), refusingLocker{t})

			_, err := w.PlaceFromTank(context.Background(), tc.req)

			require.EqualError(t, err, tc.wantErr)
		})
	}
}
