package networkengine

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// agreementEngine is the surface the agreement cases drive.
type agreementEngine interface {
	CreateTree(ctx context.Context, structure, treeType string) error
	CreateMatrixTree(ctx context.Context, structure string, width int, spillover string) error
	AddRoot(ctx context.Context, structure, userID string, enrolledAt int64) error
	AddNode(ctx context.Context, structure, userID, parentID, sponsorID string, enrolledAt int64, opts ...AddNodeOption) error
	AddNodeAt(ctx context.Context, structure, userID, parentID, sponsorID string, position int, enrolledAt int64) error
	RemoveNode(ctx context.Context, structure, userID string) ([]Responsored, error)
	RemoveMatrixNode(ctx context.Context, structure, userID string, mode PruningMode) (*MatrixRemovalResult, error)
	CheckMutation(ctx context.Context, structure string, m Mutation) error
}

// agreementCase is one refused request, checked and then applied.
type agreementCase struct {
	name  string
	code  string
	setup func(*testing.T, agreementEngine)
	check Mutation
	apply func(agreementEngine) error
}

func agreementTree(treeType string) func(*testing.T, agreementEngine) {
	return func(t *testing.T, e agreementEngine) {
		if treeType == treeTypeMatrix {
			require.NoError(t, e.CreateMatrixTree(context.Background(), writerTree, 3, "breadth_first"))
			return
		}
		require.NoError(t, e.CreateTree(context.Background(), writerTree, treeType))
	}
}

func agreementRooted(treeType string) func(*testing.T, agreementEngine) {
	return func(t *testing.T, e agreementEngine) {
		agreementTree(treeType)(t, e)
		require.NoError(t, e.AddRoot(context.Background(), writerTree, writerRoot, 100))
	}
}

// agreementWithChild places writerChild under writerRoot, at slot 0 where the
// tree has slots.
func agreementWithChild(treeType string) func(*testing.T, agreementEngine) {
	return func(t *testing.T, e agreementEngine) {
		ctx := context.Background()
		agreementRooted(treeType)(t, e)
		switch treeType {
		case treeTypeMatrix:
			require.NoError(t, e.AddNodeAt(ctx, writerTree, writerChild, writerRoot, writerRoot, 0, 200))
		case treeTypeBinary:
			require.NoError(t, e.AddNode(ctx, writerTree, writerChild, writerRoot, writerRoot, 200, WithPosition(0)))
		default:
			require.NoError(t, e.AddNode(ctx, writerTree, writerChild, writerRoot, writerRoot, 200))
		}
	}
}

// agreementWithGrandchild places writerOther under writerChild.
func agreementWithGrandchild(treeType string) func(*testing.T, agreementEngine) {
	return func(t *testing.T, e agreementEngine) {
		agreementWithChild(treeType)(t, e)
		var opts []AddNodeOption
		if treeType == treeTypeBinary {
			opts = append(opts, WithPosition(0))
		}
		require.NoError(t, e.AddNode(context.Background(), writerTree, writerOther, writerChild, writerRoot, 300, opts...))
	}
}

// agreementTanked removes writerChild from a matrix in holding_tank mode, then
// places writerOther at slot 1.
func agreementTanked(t *testing.T, e agreementEngine) {
	t.Helper()
	ctx := context.Background()
	agreementWithChild(treeTypeMatrix)(t, e)
	_, err := e.RemoveMatrixNode(ctx, writerTree, writerChild, PruningHoldingTank)
	require.NoError(t, err)
	require.NoError(t, e.AddNodeAt(ctx, writerTree, writerOther, writerRoot, writerRoot, 1, 300))
}

func addNodeCase(name, code string, setup func(*testing.T, agreementEngine),
	user, parent, sponsor string, opts ...AddNodeOption) agreementCase {
	return agreementCase{name: name, code: code, setup: setup,
		check: CheckAddNode(user, parent, sponsor, 300, opts...),
		apply: func(e agreementEngine) error {
			return e.AddNode(context.Background(), writerTree, user, parent, sponsor, 300, opts...)
		}}
}

func addNodeAtCase(name, code string, setup func(*testing.T, agreementEngine),
	user, parent, sponsor string, position int) agreementCase {
	return agreementCase{name: name, code: code, setup: setup,
		check: CheckAddNodeAt(user, parent, sponsor, position, 300),
		apply: func(e agreementEngine) error {
			return e.AddNodeAt(context.Background(), writerTree, user, parent, sponsor, position, 300)
		}}
}

func addRootCase(name, code string, setup func(*testing.T, agreementEngine), user string) agreementCase {
	return agreementCase{name: name, code: code, setup: setup,
		check: CheckAddRoot(user, 100),
		apply: func(e agreementEngine) error {
			return e.AddRoot(context.Background(), writerTree, user, 100)
		}}
}

func removeNodeCase(name, code string, setup func(*testing.T, agreementEngine), user string) agreementCase {
	return agreementCase{name: name, code: code, setup: setup,
		check: CheckRemoveNode(user),
		apply: func(e agreementEngine) error {
			_, err := e.RemoveNode(context.Background(), writerTree, user)
			return err
		}}
}

func removeMatrixNodeCase(name, code string, setup func(*testing.T, agreementEngine), user string) agreementCase {
	return agreementCase{name: name, code: code, setup: setup,
		check: CheckRemoveMatrixNode(user, PruningPromoteEarliest),
		apply: func(e agreementEngine) error {
			_, err := e.RemoveMatrixNode(context.Background(), writerTree, user, PruningPromoteEarliest)
			return err
		}}
}

func agreementCases() []agreementCase {
	return []agreementCase{
		addNodeCase("unilevel add_node of a held user", engineCodeUserAlreadyExists,
			agreementWithChild(treeTypeUnilevel), writerChild, writerOther, writerAbsentSponsor),
		addNodeCase("unilevel add_node under an absent parent", engineCodeUserNotFound,
			agreementRooted(treeTypeUnilevel), writerOther, writerChild, writerAbsentSponsor),
		addNodeCase("unilevel add_node with an absent sponsor", "SPONSOR_NOT_FOUND",
			agreementRooted(treeTypeUnilevel), writerOther, writerRoot, writerAbsentSponsor),
		addRootCase("add_root with a root held", engineCodeRootAlreadyExists,
			agreementRooted(treeTypeUnilevel), writerOther),
		addRootCase("add_root of the held root", engineCodeRootAlreadyExists,
			agreementRooted(treeTypeUnilevel), writerRoot),
		removeNodeCase("remove_node of a user the tree does not hold", engineCodeUserNotFound,
			agreementRooted(treeTypeUnilevel), writerOther),
		removeNodeCase("remove_node of a unilevel parent", "HAS_CHILDREN",
			agreementWithGrandchild(treeTypeUnilevel), writerChild),
		removeNodeCase("remove_node of a binary parent", "HAS_CHILDREN",
			agreementWithGrandchild(treeTypeBinary), writerChild),
		removeNodeCase("remove_node of a lone unilevel root", "CANNOT_REMOVE_ROOT",
			agreementRooted(treeTypeUnilevel), writerRoot),
		removeNodeCase("remove_node of a unilevel root with a child", "CANNOT_REMOVE_ROOT",
			agreementWithChild(treeTypeUnilevel), writerRoot),
		removeNodeCase("remove_node of a lone binary root", "CANNOT_REMOVE_ROOT",
			agreementRooted(treeTypeBinary), writerRoot),
		removeNodeCase("remove_node of a binary root with a child", "CANNOT_REMOVE_ROOT",
			agreementWithChild(treeTypeBinary), writerRoot),
		addNodeCase("binary add_node at a held slot", "POSITION_OCCUPIED",
			agreementWithChild(treeTypeBinary), writerOther, writerRoot, writerRoot, WithPosition(0)),
		addNodeCase("binary add_node of a held user at a held slot", engineCodeUserAlreadyExists,
			agreementWithChild(treeTypeBinary), writerChild, writerRoot, writerRoot, WithPosition(0)),
		addNodeCase("binary add_node with an absent sponsor at a held slot", "SPONSOR_NOT_FOUND",
			agreementWithChild(treeTypeBinary), writerOther, writerRoot, writerAbsentSponsor, WithPosition(0)),
		addNodeCase("binary add_node under an absent parent", engineCodeUserNotFound,
			agreementRooted(treeTypeBinary), writerOther, writerOther, writerRoot, WithPosition(0)),
		addNodeCase("binary add_node of a held user at position 2", "INVALID_POSITION",
			agreementWithChild(treeTypeBinary), writerChild, writerRoot, writerRoot, WithPosition(2)),
		addNodeCase("binary add_node of a held user at a held slot with no position", "MISSING_PARAM",
			agreementWithChild(treeTypeBinary), writerChild, writerRoot, writerRoot),
		addNodeCase("binary add_node of a held user at a negative position", "MISSING_PARAM",
			agreementWithChild(treeTypeBinary), writerChild, writerRoot, writerRoot, WithPosition(-1)),
		addNodeAtCase("matrix add_node_at on an empty tree", "TREE_EMPTY",
			agreementTree(treeTypeMatrix), writerOther, writerRoot, writerAbsentSponsor, 3),
		addNodeAtCase("matrix add_node_at of a held user past the width", "INVALID_POSITION",
			agreementWithChild(treeTypeMatrix), writerChild, writerRoot, writerRoot, 3),
		addNodeAtCase("matrix add_node_at of a held user at a held slot", engineCodeUserAlreadyExists,
			agreementWithChild(treeTypeMatrix), writerChild, writerRoot, writerRoot, 0),
		addNodeAtCase("matrix add_node_at under an absent parent", engineCodeUserNotFound,
			agreementRooted(treeTypeMatrix), writerOther, writerOther, writerAbsentSponsor, 0),
		addNodeAtCase("matrix add_node_at with an absent sponsor at a held slot", "SPONSOR_NOT_FOUND",
			agreementWithChild(treeTypeMatrix), writerOther, writerRoot, writerAbsentSponsor, 0),
		addNodeAtCase("matrix add_node_at at a held slot", "POSITION_OCCUPIED",
			agreementWithChild(treeTypeMatrix), writerOther, writerRoot, writerRoot, 0),
		addNodeAtCase("add_node_at on a unilevel tree", "INVALID_PARAMS",
			agreementRooted(treeTypeUnilevel), writerOther, writerRoot, writerRoot, 0),
		addNodeAtCase("add_node_at on a binary tree", "INVALID_PARAMS",
			agreementRooted(treeTypeBinary), writerOther, writerRoot, writerRoot, 0),
		addNodeAtCase("add_node_at of a held user at a negative position on a unilevel tree", "MISSING_PARAM",
			agreementWithChild(treeTypeUnilevel), writerChild, writerRoot, writerRoot, -1),
		addNodeAtCase("matrix add_node_at of a held user at a negative position", "MISSING_PARAM",
			agreementWithChild(treeTypeMatrix), writerChild, writerRoot, writerRoot, -1),
		addNodeAtCase("matrix add_node_at at a negative position on an empty tree", "MISSING_PARAM",
			agreementTree(treeTypeMatrix), writerOther, writerRoot, writerRoot, -1),
		addNodeAtCase("add_node_at on an empty unilevel tree", "INVALID_PARAMS",
			agreementTree(treeTypeUnilevel), writerOther, writerRoot, writerRoot, 0),
		addNodeAtCase("matrix add_node_at of a held user beyond the width", "INVALID_POSITION",
			agreementWithChild(treeTypeMatrix), writerChild, writerRoot, writerRoot, 4),
		addNodeAtCase("matrix add_node_at of a held user at position -2", "MISSING_PARAM",
			agreementWithChild(treeTypeMatrix), writerChild, writerRoot, writerRoot, -2),
		addNodeAtCase("add_node_at of a held user at a negative position on a binary tree", "MISSING_PARAM",
			agreementWithChild(treeTypeBinary), writerChild, writerRoot, writerRoot, -1),
		addNodeAtCase("add_node_at on an empty binary tree", "INVALID_PARAMS",
			agreementTree(treeTypeBinary), writerOther, writerRoot, writerRoot, 0),
		addNodeAtCase("matrix add_node_at at a held slot sponsored by a leaf", "POSITION_OCCUPIED",
			agreementWithChild(treeTypeMatrix), writerOther, writerRoot, writerChild, 0),
		addNodeAtCase("matrix add_node_at beyond the width sponsored by a leaf", "INVALID_POSITION",
			agreementWithChild(treeTypeMatrix), writerOther, writerRoot, writerChild, 4),
		addNodeCase("binary add_node of a held user at position 3", "INVALID_POSITION",
			agreementWithChild(treeTypeBinary), writerChild, writerRoot, writerRoot, WithPosition(3)),
		removeMatrixNodeCase("matrix remove_node of the root", "CANNOT_REMOVE_ROOT",
			agreementWithChild(treeTypeMatrix), writerRoot),
		removeMatrixNodeCase("matrix remove_node of a user the tree does not hold", engineCodeUserNotFound,
			agreementRooted(treeTypeMatrix), writerOther),
		removeNodeCase("matrix remove_node of an absent user with no mode", "MISSING_PARAM",
			agreementRooted(treeTypeMatrix), writerOther),
		addNodeAtCase("matrix add_node_at of a tanked user", "USER_IN_HOLDING_TANK",
			agreementTanked, writerChild, writerRoot, writerRoot, 0),
		addNodeAtCase("matrix add_node_at of a tanked user past the width", "INVALID_POSITION",
			agreementTanked, writerChild, writerRoot, writerRoot, 3),
		addNodeAtCase("matrix add_node_at of a tanked user at a negative position", "MISSING_PARAM",
			agreementTanked, writerChild, writerRoot, writerRoot, -1),
		addNodeAtCase("matrix add_node_at of a tanked user under an absent parent", "USER_IN_HOLDING_TANK",
			agreementTanked, writerChild, writerRemoved, writerRoot, 0),
		addNodeAtCase("matrix add_node_at of a tanked user with an absent sponsor", "USER_IN_HOLDING_TANK",
			agreementTanked, writerChild, writerRoot, writerAbsentSponsor, 0),
		addNodeAtCase("matrix add_node_at of a tanked user at a held slot", "USER_IN_HOLDING_TANK",
			agreementTanked, writerChild, writerRoot, writerRoot, 1),
		addRootCase("add_root of a tanked user with a root held", engineCodeRootAlreadyExists,
			agreementTanked, writerChild),
		addNodeAtCase("matrix add_node_at at position 255", "INVALID_POSITION",
			agreementRooted(treeTypeMatrix), writerOther, writerRoot, writerRoot, 255),
		addNodeAtCase("matrix add_node_at at position 256", "INVALID_PARAMS",
			agreementRooted(treeTypeMatrix), writerOther, writerRoot, writerRoot, 256),
		addNodeAtCase("add_node_at on a unilevel tree at position 256", "INVALID_PARAMS",
			agreementRooted(treeTypeUnilevel), writerOther, writerRoot, writerRoot, 256),
		addNodeAtCase("add_node_at with no tree at position 256", "INVALID_PARAMS",
			agreementNoTree, writerOther, writerRoot, writerRoot, 256),
		addNodeAtCase("add_node_at with no tree at a negative position", "MISSING_PARAM",
			agreementNoTree, writerOther, writerRoot, writerRoot, -1),
		addNodeCase("unilevel add_node with a position", "INVALID_PARAMS",
			agreementRooted(treeTypeUnilevel), writerOther, writerRoot, writerRoot, WithPosition(7)),
		addNodeCase("unilevel add_node of a held user with a position", "INVALID_PARAMS",
			agreementWithChild(treeTypeUnilevel), writerChild, writerRoot, writerRoot, WithPosition(0)),
		addNodeCase("unilevel add_node under an absent parent with a position", "INVALID_PARAMS",
			agreementRooted(treeTypeUnilevel), writerOther, writerChild, writerRoot, WithPosition(0)),
		addNodeCase("unilevel add_node with an absent sponsor and a position", "INVALID_PARAMS",
			agreementRooted(treeTypeUnilevel), writerOther, writerRoot, writerAbsentSponsor, WithPosition(0)),
		addNodeCase("unilevel add_node of the nil user with a position", "INVALID_PARAMS",
			agreementRooted(treeTypeUnilevel), nilUserID, writerRoot, writerRoot, WithPosition(0)),
	}
}

// agreementNoTree creates nothing.
func agreementNoTree(*testing.T, agreementEngine) {}

func TestFakeWriterEngine_AnswersAsTheWorkerDoes(t *testing.T) {
	binary := findWorkerBinary(t)
	ctx := context.Background()
	for _, tc := range agreementCases() {
		t.Run(tc.name, func(t *testing.T) {
			require.NotEmpty(t, tc.code, "a case names the code the worker refuses with")
			client, err := NewEngineClient(ctx, binary)
			require.NoError(t, err)
			defer func() { _ = client.Stop() }()
			fake := newFakeWriterEngine()
			tc.setup(t, client)
			tc.setup(t, fake)

			workerCheck := client.CheckMutation(ctx, writerTree, tc.check)
			fakeCheck := fake.CheckMutation(ctx, writerTree, tc.check)
			workerApply := tc.apply(client)
			fakeApply := tc.apply(fake)

			require.Equal(t, tc.code, engineCodeOf(workerCheck), "the worker's check answer")
			assert.Equal(t, engineErrorOf(workerCheck), engineErrorOf(workerApply), "the worker's apply against its check")
			assert.Equal(t, engineErrorOf(workerCheck), engineErrorOf(fakeCheck), "check")
			assert.Equal(t, engineErrorOf(workerApply), engineErrorOf(fakeApply), "apply")
		})
	}
}

func TestFakeWriterEngine_CreatesMatrixTreesAsTheWorkerDoes(t *testing.T) {
	binary := findWorkerBinary(t)
	ctx := context.Background()
	cases := []struct {
		precreated bool
		width      int
		spillover  string
		code       string
	}{
		{false, 3, "breadth_first", ""},
		{false, 3, "depth_first", "UNSUPPORTED_SPILLOVER"},
		{false, 3, "foo", "INVALID_PARAMS"},
		{false, 3, "", "INVALID_PARAMS"},
		{false, 3, "Depth_First", "INVALID_PARAMS"},
		{false, 1, "breadth_first", "INVALID_WIDTH"},
		{false, 1, "depth_first", "INVALID_WIDTH"},
		{false, 1, "foo", "INVALID_PARAMS"},
		{false, 300, "breadth_first", "MISSING_PARAM"},
		{false, 300, "foo", "MISSING_PARAM"},
		{false, -1, "breadth_first", "MISSING_PARAM"},
		{false, 2, "breadth_first", ""},
		{false, 255, "breadth_first", ""},
		{false, 256, "breadth_first", "MISSING_PARAM"},
		{true, 300, "breadth_first", engineCodeTreeExists},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("precreated %t width %d spillover %q", tc.precreated, tc.width, tc.spillover), func(t *testing.T) {
			client, err := NewEngineClient(ctx, binary)
			require.NoError(t, err)
			defer func() { _ = client.Stop() }()
			fake := newFakeWriterEngine()
			if tc.precreated {
				require.NoError(t, client.CreateMatrixTree(ctx, writerTree, 3, "breadth_first"))
				require.NoError(t, fake.CreateMatrixTree(ctx, writerTree, 3, "breadth_first"))
			}

			workerErr := client.CreateMatrixTree(ctx, writerTree, tc.width, tc.spillover)
			fakeErr := fake.CreateMatrixTree(ctx, writerTree, tc.width, tc.spillover)

			require.Equal(t, tc.code, engineCodeOf(workerErr), "the worker's answer")
			assert.Equal(t, engineErrorOf(workerErr), engineErrorOf(fakeErr))
		})
	}
}
