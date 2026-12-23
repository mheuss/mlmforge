package networkengine

import (
	"context"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeOf runs one request through w and returns its error.
type writeOf func(ctx context.Context, w *TreeWriter) error

func addRootOf(edit func(*AddRootRequest)) writeOf {
	return func(ctx context.Context, w *TreeWriter) error {
		r := unilevelRootRequest()
		edit(&r)
		_, err := w.AddRoot(ctx, r)
		return err
	}
}

func placeOf(r PlaceRequest) writeOf {
	return func(ctx context.Context, w *TreeWriter) error {
		_, err := w.Place(ctx, r)
		return err
	}
}

func placeUnderOf(user, parent, sponsor string, position *int) writeOf {
	r := placeRequest(user, position)
	r.ParentID, r.SponsorID = parent, sponsor
	return placeOf(r)
}

func fromTankOf(r PlaceFromTankRequest) writeOf {
	return func(ctx context.Context, w *TreeWriter) error {
		_, err := w.PlaceFromTank(ctx, r)
		return err
	}
}

func dropOf(user string) writeOf {
	return func(ctx context.Context, w *TreeWriter) error {
		_, err := w.DropFromTank(ctx, dropRequest(user))
		return err
	}
}

func removeOf(user string, mode PruningMode) writeOf {
	return func(ctx context.Context, w *TreeWriter) error {
		r := removeChild()
		r.UserID, r.PruningMode = user, mode
		_, err := w.Remove(ctx, r)
		return err
	}
}

func moveOf(user, parent string, position *int) writeOf {
	return func(ctx context.Context, w *TreeWriter) error {
		_, err := w.Move(ctx, moveRequest(user, parent, position))
		return err
	}
}

func rejectOf(eventID string) writeOf {
	return func(ctx context.Context, w *TreeWriter) error {
		_, err := w.Reject(ctx, rejectRequest(eventID))
		return err
	}
}

func readTankOf(tree string, sponsor *string) writeOf {
	return func(ctx context.Context, w *TreeWriter) error {
		_, err := w.HoldingTank(ctx, tree, sponsor)
		return err
	}
}

// setupOf changes env before a write.
type setupOf func(t *testing.T, env *writerEnv)

func emptyTree(*testing.T, *writerEnv) {}

func rootOf(treeType string) setupOf {
	return func(t *testing.T, env *writerEnv) { mustAddRoot(t, env, treeType) }
}

// chainOf places writerChild under the root and writerOther under writerChild.
func chainOf(treeType string) setupOf {
	return func(t *testing.T, env *writerEnv) {
		mustAddRoot(t, env, treeType)
		var first *int
		if treeType != treeTypeUnilevel {
			first = intPtr(0)
		}
		mustPlace(t, env, writerChild, first)
		placeUnder(t, env, writerOther, writerChild, first)
	}
}

type codeCase struct {
	setup setupOf
	write writeOf
	want  RefusalCode
}

func requireCodes(t *testing.T, cases map[string]codeCase) {
	t.Helper()
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			env := newWriterEnv()
			tc.setup(t, env)
			before := streamEvents(t, env.events, TreeStreamName(writerTree))
			w, _ := env.writer()

			err := tc.write(context.Background(), w)

			requireCode(t, err, tc.want)
			assert.Equal(t, before, streamEvents(t, env.events, TreeStreamName(writerTree)), "the tree's stream")
		})
	}
}

func TestTreeWriter_ARuleOrPolicyRefusalCarriesItsCode(t *testing.T) {
	spill := func(user, sponsor string) writeOf { return placeOf(spillRequest(user, sponsor)) }
	requireCodes(t, map[string]codeCase{
		"add a second root":                          {rootOf(treeTypeUnilevel), addRootOf(func(r *AddRootRequest) { r.UserID = writerChild }), "root_already_exists"},
		"place someone already placed":               {rootOf(treeTypeUnilevel), placeUnderOf(writerRoot, writerRoot, writerRoot, nil), "person_already_in_tree"},
		"place under an absent parent":               {rootOf(treeTypeUnilevel), placeUnderOf(writerChild, writerOther, writerRoot, nil), "person_not_in_tree"},
		"place under an absent sponsor":              {rootOf(treeTypeUnilevel), placeUnderOf(writerChild, writerRoot, writerOther, nil), "sponsor_not_in_tree"},
		"place in a taken slot":                      {chainOf(treeTypeBinary), placeUnderOf(writerRemoved, writerRoot, writerRoot, intPtr(0)), "position_taken"},
		"place past the matrix width":                {rootOf(treeTypeMatrix), placeUnderOf(writerChild, writerRoot, writerRoot, intPtr(3)), "invalid_position"},
		"place with no position":                     {rootOf(treeTypeBinary), placeUnderOf(writerChild, writerRoot, writerRoot, nil), "position_required"},
		"place on unilevel, no parent":               {rootOf(treeTypeUnilevel), placeUnderOf(writerChild, "", writerRoot, nil), "invalid_request"},
		"place on binary, no parent and no position": {rootOf(treeTypeBinary), placeUnderOf(writerChild, "", writerRoot, nil), "invalid_request"},
		"place on binary, a position and no parent":  {rootOf(treeTypeBinary), placeUnderOf(writerChild, "", writerRoot, intPtr(0)), "invalid_request"},
		"place on matrix, a position and no parent":  {rootOf(treeTypeMatrix), placeUnderOf(writerChild, "", writerRoot, intPtr(0)), "invalid_request"},
		"place on matrix, a parent and no position":  {rootOf(treeTypeMatrix), placeUnderOf(writerChild, writerRoot, writerRoot, nil), "position_required"},
		"place from tank, a position and no parent":  {tankSAndX, fromTankOf(fromTank(fromTankS, "", intPtr(0))), "invalid_request"},
		"place someone in the tank":                  {tankSAndX, spill(fromTankS, writerRoot), "person_in_tank"},
		"spill under an absent sponsor":              {rootOf(treeTypeMatrix), spill(writerChild, writerOther), "sponsor_not_in_tree"},
		"spill someone already placed":               {rootOf(treeTypeMatrix), spill(writerRoot, writerRoot), "person_already_in_tree"},
		"place from tank under an absent parent":     {tankSAndX, fromTankOf(fromTank(fromTankS, writerOther, intPtr(0))), "person_not_in_tree"},
		"place from tank in a taken slot": {func(t *testing.T, env *writerEnv) {
			tankSAndX(t, env)
			mustPlace(t, env, writerChild, intPtr(0))
		}, fromTankOf(fromTank(fromTankS, writerRoot, intPtr(0))), "position_taken"},
		"place from tank past the matrix width": {tankSAndX, fromTankOf(fromTank(fromTankS, writerRoot, intPtr(200))), "invalid_position"},
		"place from tank, not in it":            {rootOf(treeTypeMatrix), fromTankOf(fromTank(writerChild, "", nil)), "person_not_in_tank"},
		"place from tank, no position":          {tankSAndX, fromTankOf(fromTank(fromTankS, writerRoot, nil)), "position_required"},
		"place from tank, sponsor waits":        {tankSAndX, fromTankOf(fromTank(fromTankX, "", nil)), "sponsor_in_tank"},
		"place from tank, no sponsor left": {func(t *testing.T, env *writerEnv) {
			mustAddRoot(t, env, treeTypeMatrix)
			row := makeTankRow(writerTree, fromTankZ, 1, nil)
			row.sponsorID = ptr(fromTankGhost)
			require.NoError(t, insertTank(context.Background(), env.store, row))
		}, fromTankOf(fromTank(fromTankZ, "", nil)), "no_surviving_sponsor"},
		"drop someone not in the tank": {rootOf(treeTypeMatrix), dropOf(writerChild), "person_not_in_tank"},
		"remove the root":              {rootOf(treeTypeUnilevel), removeOf(writerRoot, ""), "root_cannot_leave"},
		"remove someone whose children do not fit": {func(t *testing.T, env *writerEnv) {
			chainOf(treeTypeBinary)(t, env)
			placeUnder(t, env, writerRemoved, writerChild, intPtr(1))
		}, removeOf(writerChild, ""), "downline_does_not_fit"},
		"move the root":                 {chainOf(treeTypeUnilevel), moveOf(writerRoot, writerChild, nil), "root_cannot_move"},
		"move under their own downline": {chainOf(treeTypeUnilevel), moveOf(writerChild, writerOther, nil), "target_is_below_person"},
		"move under an absent parent":   {chainOf(treeTypeUnilevel), moveOf(writerChild, writerRemoved, nil), "person_not_in_tree"},
	})
}

func TestTreeWriter_ARefusalTheRequestDidNotCauseCarriesNoCode(t *testing.T) {
	refuseStep := func(rule string) func(*TreeWriter, *fakeWriterEngine) {
		return func(_ *TreeWriter, engine *fakeWriterEngine) { engine.checkErr = stepRefused(rule) }
	}
	slots := func(s stubSlots) func(*TreeWriter, *fakeWriterEngine) {
		return func(w *TreeWriter, _ *fakeWriterEngine) {
			plannedBy(w, func(p *Policy, _ SponsorHistory) { p.Slots = s })
		}
	}
	noSlot := stubSlots{err: &PolicyRefusal{Code: policyCodePositionRequired, Message: "the view has width 0"}}
	rootAndChild := func(t *testing.T, env *writerEnv) {
		mustAddRoot(t, env, treeTypeMatrix)
		mustPlace(t, env, writerChild, intPtr(0))
	}
	for name, tc := range map[string]struct {
		setup setupOf
		rig   func(*TreeWriter, *fakeWriterEngine)
		write writeOf
		cause string
	}{
		"place, a stored sponsor the engine lacks": {rootOf(treeTypeUnilevel), refuseStep("SPONSOR_NOT_FOUND"),
			placeUnderOf(writerChild, writerRoot, writerRoot, nil), "SPONSOR_NOT_FOUND"},
		"place from tank, a chosen sponsor the engine lacks": {tankSAndX, func(w *TreeWriter, _ *fakeWriterEngine) {
			plannedBy(w, func(p *Policy, _ SponsorHistory) { p.TankSponsors = stubTankSponsors{sponsor: fromTankGhost} })
		}, fromTankOf(fromTank(fromTankS, writerRoot, intPtr(2))), "SPONSOR_NOT_FOUND"},
		"place from tank, someone also in the tree": {func(t *testing.T, env *writerEnv) {
			rootAndChild(t, env)
			row := makeTankRow(writerTree, writerChild, 1, nil)
			row.sponsorID = ptr(writerRoot)
			require.NoError(t, insertTank(context.Background(), env.store, row))
		}, func(*TreeWriter, *fakeWriterEngine) {}, fromTankOf(fromTank(writerChild, writerRoot, intPtr(1))), "USER_ALREADY_EXISTS"},
		"place from tank, a chosen slot that is taken": {tankSAndX, refuseStep("POSITION_OCCUPIED"),
			fromTankOf(fromTank(fromTankS, "", nil)), "POSITION_OCCUPIED"},
		"place from tank, no slot chosen": {tankSAndX, slots(noSlot), fromTankOf(fromTank(fromTankS, "", nil)), policyCodePositionRequired},
		"spill, a chosen slot that is taken": {rootAndChild, slots(stubSlots{parent: writerRoot, position: 0}),
			placeOf(spillRequest(writerOther, writerRoot)), "POSITION_OCCUPIED"},
		"spill, no slot chosen": {rootOf(treeTypeMatrix), slots(noSlot), placeOf(spillRequest(writerChild, writerRoot)), policyCodePositionRequired},
		"remove, a planned sponsor the engine lacks": {chainOf(treeTypeUnilevel), refuseStep("SPONSOR_NOT_FOUND"),
			removeOf(writerChild, ""), "SPONSOR_NOT_FOUND"},
	} {
		t.Run(name, func(t *testing.T) {
			env := newWriterEnv()
			tc.setup(t, env)
			before := streamEvents(t, env.events, TreeStreamName(writerTree))
			w, engine := env.writer()
			tc.rig(w, engine)

			err := tc.write(context.Background(), w)

			require.Error(t, err)
			var policy *PolicyRefusal
			var step *EngineError
			switch {
			case errors.As(err, &policy):
				require.Equal(t, tc.cause, policy.Code)
			case errors.As(err, &step):
				require.Equal(t, tc.cause, stepRule(step.Message), "%v", err)
			default:
				require.Fail(t, "err holds neither a *PolicyRefusal nor an *EngineError", "%v", err)
			}
			requireCode(t, err, "")
			assert.Equal(t, before, streamEvents(t, env.events, TreeStreamName(writerTree)), "the tree's stream")
		})
	}
}

func TestTreeWriter_AnUnreadPersonOrANoOpMoveCarriesItsCode(t *testing.T) {
	requireCodes(t, map[string]codeCase{
		"remove someone not in the tree":                {rootOf(treeTypeUnilevel), removeOf(writerChild, ""), "person_not_in_tree"},
		"move someone not in the tree":                  {rootOf(treeTypeUnilevel), moveOf(writerChild, writerRoot, nil), "person_not_in_tree"},
		"spill a placed person under an absent sponsor": {rootOf(treeTypeMatrix), placeOf(spillRequest(writerRoot, writerAbsentSponsor)), "sponsor_not_in_tree"},
		"move to the parent already held":               {chainOf(treeTypeUnilevel), moveOf(writerChild, writerRoot, nil), "already_there"},
		"move to the slot already held":                 {chainOf(treeTypeBinary), moveOf(writerChild, writerRoot, intPtr(0)), "already_there"},
	})
}

// noSubtreeEngine answers every GetSubtree with err.
type noSubtreeEngine struct {
	*fakeWriterEngine
	err error
}

func (e noSubtreeEngine) GetSubtree(context.Context, string, string) ([]SubtreeNode, error) {
	return nil, e.err
}

func TestTreeWriter_ATankSponsorOnlyTheEngineLacksCarriesNoCode(t *testing.T) {
	env := newWriterEnv()
	tankSAndX(t, env)
	engine := noSubtreeEngine{newFakeWriterEngine(), &EngineError{Code: engineCodeUserNotFound, Message: "user x not found in tree"}}
	w := NewTreeWriter(env.events, env.store, env.snapshots, engine, env.locker)

	err := fromTankOf(fromTank(fromTankS, "", nil))(context.Background(), w)

	require.ErrorIs(t, err, engine.err)
	require.ErrorContains(t, err, "load tree view of "+writerRoot)
	requireCode(t, err, "")
}

func TestTreeWriter_AViewTheEngineCannotGiveCarriesNoCode(t *testing.T) {
	unusable := &EngineError{Code: engineCodeTreeUnusable, Message: "the tree is unusable"}
	for name, call := range map[string]func(context.Context, *TreeWriter) error{
		"remove": removeOf(writerChild, ""),
		"move":   moveOf(writerChild, writerRoot, intPtr(0)),
		"spill":  placeOf(spillRequest(writerRoot, writerAbsentSponsor)),
	} {
		t.Run(name, func(t *testing.T) {
			env := newWriterEnv()
			mustAddRoot(t, env, treeTypeMatrix)
			w := NewTreeWriter(env.events, env.store, env.snapshots, noSubtreeEngine{newFakeWriterEngine(), unusable}, env.locker)

			err := call(context.Background(), w)

			require.ErrorIs(t, err, unusable)
			require.ErrorContains(t, err, "load tree view of ")
			requireCode(t, err, "")
		})
	}
}

// nodeFailingStore fails every GetNode for user with err.
type nodeFailingStore struct {
	*MemoryTreeStore
	user string
	err  error
}

func (s nodeFailingStore) GetNode(ctx context.Context, tree, user string) (*TreeNodeRow, error) {
	if user == s.user {
		return nil, s.err
	}
	return s.MemoryTreeStore.GetNode(ctx, tree, user)
}

func TestTreeWriter_ASpilloverSponsorTheEngineLacks(t *testing.T) {
	answer := &EngineError{Code: engineCodeUserNotFound, Message: "user x not found in tree"}
	readErr := errors.New("read timed out")
	for name, tc := range map[string]struct {
		user, sponsor string
		failRead      bool
		want          RefusalCode
	}{
		"the store lacks them too": {writerRoot, writerAbsentSponsor, false, "sponsor_not_in_tree"},
		"the store holds them":     {writerChild, writerRoot, false, ""},
		"the store cannot be read": {writerRoot, writerAbsentSponsor, true, ""},
	} {
		t.Run(name, func(t *testing.T) {
			env := newWriterEnv()
			mustAddRoot(t, env, treeTypeMatrix)
			var store TreeStore = env.store
			if tc.failRead {
				store = nodeFailingStore{env.store, tc.sponsor, readErr}
			}
			w := NewTreeWriter(env.events, store, env.snapshots, noSubtreeEngine{newFakeWriterEngine(), answer}, env.locker)

			err := placeOf(spillRequest(tc.user, tc.sponsor))(context.Background(), w)

			require.ErrorIs(t, err, answer)
			require.NotErrorIs(t, err, readErr)
			require.EqualError(t, err, "plan the placement of "+tc.user+" in tree "+writerTree+": load tree view of "+tc.sponsor+
				": "+answer.Error()+"; nothing was appended")
			requireCode(t, err, tc.want)
		})
	}
}

func TestTreeWriter_AMalformedOrMisfitRequestCarriesItsCode(t *testing.T) {
	nilID := uuid.Nil.String()
	width, narrow, spillover := 4, 1, "breadth_first"
	requireCodes(t, map[string]codeCase{
		"place, no events":           {emptyTree, placeOf(placeRequest(writerChild, nil)), "tree_not_found"},
		"place from tank, no events": {emptyTree, fromTankOf(fromTank(writerChild, "", nil)), "tree_not_found"},
		"drop, no events":            {emptyTree, dropOf(writerChild), "tree_not_found"},
		"remove, no events":          {emptyTree, removeOf(writerChild, ""), "tree_not_found"},
		"move, no events":            {emptyTree, moveOf(writerChild, writerRoot, nil), "tree_not_found"},
		"reject, no events":          {emptyTree, rejectOf(writerChild), "tree_not_found"},
		"read tank, no events":       {emptyTree, readTankOf(writerTree, nil), "tree_not_found"},

		"place from tank, unilevel":    {rootOf(treeTypeUnilevel), fromTankOf(fromTank(writerChild, "", nil)), "wrong_tree_type"},
		"drop, binary":                 {rootOf(treeTypeBinary), dropOf(writerChild), "wrong_tree_type"},
		"remove to the tank, unilevel": {rootOf(treeTypeUnilevel), removeOf(writerChild, PruningHoldingTank), "wrong_tree_type"},
		"remove by promotion, binary":  {rootOf(treeTypeBinary), removeOf(writerChild, PruningPromoteEarliest), "wrong_tree_type"},
		"remove, unknown mode, binary": {rootOf(treeTypeBinary), removeOf(writerChild, "banana"), "invalid_request"},
		"remove, unknown mode, matrix": {rootOf(treeTypeMatrix), removeOf(writerChild, "banana"), "invalid_request"},

		"add root, another type":                      {rootOf(treeTypeUnilevel), addRootOf(func(r *AddRootRequest) { r.TreeType = treeTypeBinary }), "wrong_tree_type"},
		"add root, a type no tree has, existing tree": {rootOf(treeTypeUnilevel), addRootOf(func(r *AddRootRequest) { r.TreeType = "banana" }), "invalid_request"},
		"add root, another width": {rootOf(treeTypeMatrix), addRootOf(func(r *AddRootRequest) {
			r.TreeType, r.MatrixWidth = treeTypeMatrix, &width
		}), "invalid_request"},
		"add root, width on a unilevel tree": {emptyTree, addRootOf(func(r *AddRootRequest) { r.MatrixWidth = &width }), "invalid_request"},
		"add root, width of 1": {emptyTree, addRootOf(func(r *AddRootRequest) {
			r.TreeType, r.MatrixWidth, r.MatrixSpillover = treeTypeMatrix, &narrow, &spillover
		}), "invalid_request"},
		"add root, unknown type": {emptyTree, addRootOf(func(r *AddRootRequest) { r.TreeType = "banana" }), "invalid_request"},

		"add root, bad tree ID":           {emptyTree, addRootOf(func(r *AddRootRequest) { r.TreeID = "x" }), "invalid_request"},
		"add root, bad user ID":           {emptyTree, addRootOf(func(r *AddRootRequest) { r.UserID = "x" }), "invalid_request"},
		"add root, bad sponsor ID":        {emptyTree, addRootOf(func(r *AddRootRequest) { r.SponsorID = "x" }), "invalid_request"},
		"add root, nil user":              {emptyTree, addRootOf(func(r *AddRootRequest) { r.UserID = nilID }), "invalid_request"},
		"place, bad user ID":              {rootOf(treeTypeUnilevel), placeUnderOf("x", writerRoot, writerRoot, nil), "invalid_request"},
		"place, bad parent ID":            {rootOf(treeTypeUnilevel), placeUnderOf(writerChild, "x", writerRoot, nil), "invalid_request"},
		"place, bad sponsor ID":           {rootOf(treeTypeUnilevel), placeUnderOf(writerChild, writerRoot, "x", nil), "invalid_request"},
		"place, nil parent":               {rootOf(treeTypeUnilevel), placeUnderOf(writerChild, nilID, writerRoot, nil), "invalid_request"},
		"spill, nil sponsor":              {rootOf(treeTypeMatrix), placeOf(spillRequest(writerChild, nilID)), "invalid_request"},
		"place from tank, bad user ID":    {rootOf(treeTypeMatrix), fromTankOf(fromTank("x", "", nil)), "invalid_request"},
		"place from tank, bad parent ID":  {rootOf(treeTypeMatrix), fromTankOf(fromTank(writerChild, "x", intPtr(0))), "invalid_request"},
		"place from tank, nil user":       {rootOf(treeTypeMatrix), fromTankOf(fromTank(nilID, "", nil)), "invalid_request"},
		"drop, bad user ID":               {rootOf(treeTypeMatrix), dropOf("x"), "invalid_request"},
		"drop, nil user":                  {rootOf(treeTypeMatrix), dropOf(nilID), "invalid_request"},
		"remove, bad user ID":             {rootOf(treeTypeUnilevel), removeOf("x", ""), "invalid_request"},
		"remove, nil user":                {rootOf(treeTypeUnilevel), removeOf(nilID, ""), "invalid_request"},
		"move, bad user ID":               {rootOf(treeTypeUnilevel), moveOf("x", writerRoot, nil), "invalid_request"},
		"move, bad parent ID":             {rootOf(treeTypeUnilevel), moveOf(writerChild, "x", nil), "invalid_request"},
		"move, nil user":                  {rootOf(treeTypeUnilevel), moveOf(nilID, writerRoot, nil), "invalid_request"},
		"move, nil parent and a position": {rootOf(treeTypeUnilevel), moveOf(writerChild, nilID, intPtr(0)), "invalid_request"},
		"reject, bad event ID":            {emptyTree, rejectOf("x"), "invalid_request"},
		"read tank, bad tree ID":          {emptyTree, readTankOf("x", nil), "invalid_request"},
		"read tank, bad sponsor ID":       {emptyTree, readTankOf(writerTree, ptr("x")), "invalid_request"},

		"place, position on unilevel":        {rootOf(treeTypeUnilevel), placeUnderOf(writerChild, writerRoot, writerRoot, intPtr(0)), "position_not_allowed"},
		"place, position 2 on binary":        {rootOf(treeTypeBinary), placeUnderOf(writerChild, writerRoot, writerRoot, intPtr(2)), "invalid_position"},
		"place, negative position":           {rootOf(treeTypeMatrix), placeUnderOf(writerChild, writerRoot, writerRoot, intPtr(-1)), "invalid_position"},
		"place from tank, negative position": {rootOf(treeTypeMatrix), fromTankOf(fromTank(writerChild, writerRoot, intPtr(-1))), "invalid_position"},
		"move, position on unilevel":         {chainOf(treeTypeUnilevel), moveOf(writerOther, writerRoot, intPtr(0)), "position_not_allowed"},
		"move, no position on binary":        {chainOf(treeTypeBinary), moveOf(writerOther, writerRoot, nil), "position_required"},
		"move, position 2 on binary":         {chainOf(treeTypeBinary), moveOf(writerOther, writerRoot, intPtr(2)), "invalid_position"},
	})
}

func TestTreeWriter_AMalformedTreeIDIsAnInvalidRequest(t *testing.T) {
	bad := func(write func(context.Context, *TreeWriter) (WriteResult, error)) codeCase {
		return codeCase{emptyTree, func(ctx context.Context, w *TreeWriter) error {
			_, err := write(ctx, w)
			return err
		}, "invalid_request"}
	}
	requireCodes(t, map[string]codeCase{
		"place": bad(func(ctx context.Context, w *TreeWriter) (WriteResult, error) {
			r := placeRequest(writerChild, nil)
			r.TreeID = "x"
			return w.Place(ctx, r)
		}),
		"place from tank": bad(func(ctx context.Context, w *TreeWriter) (WriteResult, error) {
			r := fromTank(writerChild, "", nil)
			r.TreeID = "x"
			return w.PlaceFromTank(ctx, r)
		}),
		"drop": bad(func(ctx context.Context, w *TreeWriter) (WriteResult, error) {
			r := dropRequest(writerChild)
			r.TreeID = "x"
			return w.DropFromTank(ctx, r)
		}),
		"remove": bad(func(ctx context.Context, w *TreeWriter) (WriteResult, error) {
			r := removeChild()
			r.TreeID = "x"
			return w.Remove(ctx, r)
		}),
		"move": bad(func(ctx context.Context, w *TreeWriter) (WriteResult, error) {
			r := moveRequest(writerChild, writerRoot, nil)
			r.TreeID = "x"
			return w.Move(ctx, r)
		}),
		"reject": {emptyTree, func(ctx context.Context, w *TreeWriter) error {
			r := rejectRequest(writerChild)
			r.TreeID = "x"
			_, err := w.Reject(ctx, r)
			return err
		}, "invalid_request"},
	})
}

func TestTreeWriter_ARejectionReasonThatCannotBeStoredIsAnInvalidRequest(t *testing.T) {
	w, _ := newWriterEnv().writer()
	r := rejectRequest(writerChild)
	r.Reason = "a\x00b"

	_, err := w.Reject(context.Background(), r)

	require.ErrorContains(t, err, "the request's reason")
	requireCode(t, err, "invalid_request")
}

func TestTreeWriter_ARootThatLandedBeforeTheLockIsTheWrongTreeType(t *testing.T) {
	env := newWriterEnv()
	locker := &hookLocker{inner: env.locker, before: func() {
		appendDirect(t, env.events, EventTypeRootAdded, RootAddedPayload{TreeID: writerTree, UserID: writerOther,
			SponsorID: writerOther, EnrolledAt: writeTime, TreeType: treeTypeBinary})
	}}
	w := NewTreeWriter(env.events, env.store, env.snapshots, newFakeWriterEngine(), locker)

	_, err := w.AddRoot(context.Background(), unilevelRootRequest())

	requireCode(t, err, "wrong_tree_type")
}

// farDate is a date JSON cannot hold.
var farDate = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)

func TestTreeWriter_AnEnrollmentDateJSONCannotHoldIsCodedOnlyWhenTheRequestNamesIt(t *testing.T) {
	place := func(r PlaceRequest) func(time.Time) writeOf {
		return func(at time.Time) writeOf {
			r.Reason, r.EnrolledAt = testReason, at
			return placeOf(r)
		}
	}
	for name, tc := range map[string]struct {
		setup setupOf
		write func(at time.Time) writeOf
		event string
	}{
		"add root": {emptyTree, func(at time.Time) writeOf {
			return addRootOf(func(r *AddRootRequest) { r.Reason, r.EnrolledAt = testReason, at })
		}, EventTypeRootAdded},
		"place with a parent": {rootOf(treeTypeUnilevel), place(placeRequest(writerChild, nil)), EventTypeNodePlaced},
		"place by spillover":  {rootOf(treeTypeMatrix), place(spillRequest(writerChild, writerRoot)), EventTypeNodePlaced},
	} {
		text := "marshal " + tc.event + " payload: json: error calling MarshalJSON for type *time.Time: year outside of range [0,9999]"
		t.Run(name+", named", func(t *testing.T) {
			env := newWriterEnv()
			tc.setup(t, env)
			w, _ := env.writer()

			err := tc.write(farDate)(context.Background(), w)

			require.EqualError(t, err, text)
			requireCode(t, err, "invalid_request")
		})
		t.Run(name+", from the clock", func(t *testing.T) {
			env := newWriterEnv()
			tc.setup(t, env)
			w, _ := env.writer()
			w.now = func() time.Time { return farDate }

			err := tc.write(time.Time{})(context.Background(), w)

			require.EqualError(t, err, text)
			requireCode(t, err, "")
		})
	}
}

func TestTreeWriter_AnEarlierRefusalWinsOverADateJSONCannotHold(t *testing.T) {
	r := spillRequest(fromTankS, writerRoot)
	r.Reason, r.EnrolledAt = testReason, farDate
	requireCodes(t, map[string]codeCase{"spill someone in the tank": {tankSAndX, placeOf(r), "person_in_tank"}})
}

// farDateStore answers TankEnrollment with farDate.
type farDateStore struct{ *MemoryTreeStore }

func (s farDateStore) TankEnrollment(ctx context.Context, tree, user string) (time.Time, bool, error) {
	_, held, err := s.MemoryTreeStore.TankEnrollment(ctx, tree, user)
	return farDate, held, err
}

func TestTreeWriter_AStoredEnrollmentDateJSONCannotHoldCarriesNoCode(t *testing.T) {
	env := newWriterEnv()
	tankSAndX(t, env)
	w := NewTreeWriter(env.events, farDateStore{env.store}, env.snapshots, newFakeWriterEngine(), env.locker)

	err := fromTankOf(fromTank(fromTankS, "", nil))(context.Background(), w)

	require.ErrorContains(t, err, "year outside of range [0,9999]")
	requireCode(t, err, "")
}

func TestTreeWriter_ABadActorOrReasonIsAnInvalidRequest(t *testing.T) {
	noID := testActor
	noID.ID = "x"
	noRequest := testActor
	noRequest.RequestID = "x"
	for name, setup := range treeWrites {
		for fault, actor := range map[string]Actor{"no actor": {}, "a bad actor ID": noID, "a bad request ID": noRequest} {
			t.Run(name+", "+fault, func(t *testing.T) {
				env := newWriterEnv()
				call := setup(t, env)
				w, _ := env.writer()

				requireCode(t, call(w, actor, testReason), "invalid_request")
			})
		}
		if name == "place from tank" {
			continue
		}
		t.Run(name+", a blank reason", func(t *testing.T) {
			env := newWriterEnv()
			call := setup(t, env)
			w, _ := env.writer()

			requireCode(t, call(w, testActor, " "), "invalid_request")
		})
	}
}

func TestTreeWriter_ARejectionRefusedForAnotherEventCarriesNoCode(t *testing.T) {
	env := newWriterEnv()
	mustAddRoot(t, env, treeTypeUnilevel)
	w, _ := env.writer()

	err := rejectOf(writerChild)(context.Background(), w)

	require.ErrorContains(t, err, "not event "+writerChild)
	requireCode(t, err, "")
}

func TestTreeWriter_AShapeMismatchDuringALoadCarriesNoCode(t *testing.T) {
	width := 4
	for name, tc := range map[string]struct {
		treeType string
		edit     func(*LoadRequest)
	}{
		"another type":               {treeTypeUnilevel, func(r *LoadRequest) { r.TreeType = treeTypeBinary }},
		"another width":              {treeTypeMatrix, func(r *LoadRequest) { r.TreeType, r.MatrixWidth = treeTypeMatrix, &width }},
		"a bad tree ID":              {treeTypeUnilevel, func(r *LoadRequest) { r.TreeID = "x" }},
		"a type no tree has":         {treeTypeUnilevel, func(r *LoadRequest) { r.TreeID, r.TreeType = testUserUUID(90), "banana" }},
		"a width on a unilevel tree": {treeTypeUnilevel, func(r *LoadRequest) { r.TreeID, r.MatrixWidth = testUserUUID(90), &width }},
		"a matrix with no width":     {treeTypeUnilevel, func(r *LoadRequest) { r.TreeID, r.TreeType = testUserUUID(90), treeTypeMatrix }},
	} {
		t.Run(name, func(t *testing.T) {
			env := newWriterEnv()
			mustAddRoot(t, env, tc.treeType)
			w, _ := env.writer()
			r := loadRequest()
			tc.edit(&r)

			_, err := w.Load(context.Background(), r)

			requireCode(t, err, "")
		})
	}
}

func TestTreeWriter_ARefusalThatWasNotRecordedKeepsItsCode(t *testing.T) {
	for name, want := range map[string]RefusalCode{
		"place with a parent": "sponsor_not_in_tree",
		"place by spillover":  "sponsor_not_in_tree",
		"place from tank":     "no_surviving_sponsor",
		"remove":              "downline_does_not_fit",
	} {
		t.Run(name, func(t *testing.T) {
			env := newWriterEnv()
			events := &lostSaveEvents{MemoryEventStore: platform.NewMemoryEventStore(),
				saveErr: errors.New("connection reset by peer"), readErr: errors.New("read timed out")}
			env.events = events
			write := refusedWrites[name](t, env)
			w, _ := env.writer()

			_, err := write.run(w, requester())

			var unrecorded *RefusalNotRecordedError
			require.ErrorAs(t, err, &unrecorded)
			requireCode(t, err, want)
		})
	}
}

// brokenTreeAnswers are errors for a load or catch-up to fail with.
var brokenTreeAnswers = map[string]error{
	"a refused step":   stepRefused("SPONSOR_NOT_FOUND"),
	"no such user":     &EngineError{Code: engineCodeUserNotFound, Message: "user x not found in tree"},
	"a policy refusal": &PolicyRefusal{Code: policyCodeUserInHoldingTank, Message: "why"},
}

func TestTreeWriter_AFailedLoadOrCatchUpCarriesNoCode(t *testing.T) {
	stuckUser := testUserUUID(77)
	stages := map[string]func(t *testing.T, env *writerEnv, answer error) *TreeWriter{
		"load": func(t *testing.T, env *writerEnv, answer error) *TreeWriter {
			w, engine := env.writer()
			engine.failAdd[writerRoot] = answer
			return w
		},
		"catch-up": func(t *testing.T, env *writerEnv, answer error) *TreeWriter {
			reader, _ := env.writer()
			shape, _, err := reader.readShape(context.Background(), TreeStreamName(writerTree))
			require.NoError(t, err)
			stuck := NodePlacedPayload{TreeID: writerTree, UserID: stuckUser, ParentID: writerRoot, SponsorID: writerRoot,
				TreeType: shape.treeType, EnrolledAt: writeTime}
			if shape.treeType != treeTypeUnilevel {
				stuck.Position = intPtr(2)
			}
			appendDirect(t, env.events, EventTypeNodePlaced, stuck)
			w, engine := env.writer()
			engine.failAdd[stuckUser] = answer
			return w
		},
	}
	writes := maps.Clone(treeWrites)
	writes["load"] = func(t *testing.T, env *writerEnv) treeCall {
		mustAddRoot(t, env, treeTypeUnilevel)
		return func(w *TreeWriter, _ Actor, _ string) error {
			_, err := w.Load(context.Background(), loadRequest())
			return err
		}
	}
	for name, setup := range writes {
		for stage, broken := range stages {
			if name == "reject" && stage == "catch-up" {
				continue
			}
			for said, answer := range brokenTreeAnswers {
				t.Run(name+", "+stage+", "+said, func(t *testing.T) {
					env := newWriterEnv()
					if name == "add root" {
						mustAddRoot(t, env, treeTypeUnilevel)
					}
					call := setup(t, env)
					w := broken(t, env, answer)

					err := call(w, testActor, testReason)

					require.ErrorIs(t, err, answer)
					var failed *CatchUpFailedError
					assert.Equal(t, stage == "catch-up", errors.As(err, &failed), "whether err is a *CatchUpFailedError: %v", err)
					requireCode(t, err, "")
				})
			}
		}
	}
}
