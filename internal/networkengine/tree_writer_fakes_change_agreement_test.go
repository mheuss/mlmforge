package networkengine

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// changeAgreementCase is one change set, checked and then applied. rule is
// what a refusal contains, and is empty for one that applies.
type changeAgreementCase struct {
	name  string
	setup func(*testing.T, agreementEngine)
	steps []ChangeStep
	code  string
	rule  string
}

// agreementChain builds writerRoot over writerChild over writerOther and
// writerRemoved, with writerOther sponsored by writerChild and writerRemoved by
// writerOther.
func agreementChain(treeType string) func(*testing.T, agreementEngine) {
	return func(t *testing.T, e agreementEngine) {
		agreementWithChild(treeType)(t, e)
		placeInSlot(t, e, treeType, writerOther, writerChild, writerChild, 0, 300)
		placeInSlot(t, e, treeType, writerRemoved, writerChild, writerOther, 1, 301)
	}
}

func changeAgreementCases() []changeAgreementCase {
	slot := func(p int) *int { return &p }
	uni, bin, mat := treeTypeUnilevel, treeTypeBinary, treeTypeMatrix
	refused := engineCodeChangeStepRefused
	return []changeAgreementCase{
		{"a root on an empty tree", agreementTree(uni), NewChangeSet().Root(writerRoot, 1).Steps(), "", ""},
		{"a second root", agreementRooted(uni), NewChangeSet().Root(writerOther, 1).Steps(), refused, "ROOT_ALREADY_EXISTS"},
		{"a nil root", agreementTree(uni), NewChangeSet().Root(nilUserID, 1).Steps(), refused, "NIL_USER_ID"},
		{"a unilevel place", agreementWithChild(uni), NewChangeSet().Place(writerOther, writerChild, nil, writerRoot, 5).Steps(), "", ""},
		{"a unilevel place with a position", agreementRooted(uni),
			NewChangeSet().Place(writerOther, writerRoot, slot(0), writerRoot, 5).Steps(), refused, "POSITION_NOT_ALLOWED"},
		{"a binary place", agreementWithChild(bin), NewChangeSet().Place(writerOther, writerRoot, slot(1), writerRoot, 5).Steps(), "", ""},
		{"a binary place with no position", agreementRooted(bin),
			NewChangeSet().Place(writerOther, writerRoot, nil, writerRoot, 5).Steps(), refused, "POSITION_REQUIRED"},
		{"a binary place at slot 2", agreementRooted(bin),
			NewChangeSet().Place(writerOther, writerRoot, slot(2), writerRoot, 5).Steps(), refused, "INVALID_POSITION"},
		{"a matrix place at a held slot", agreementWithChild(mat),
			NewChangeSet().Place(writerOther, writerRoot, slot(0), writerRoot, 5).Steps(), refused, "POSITION_OCCUPIED"},
		{"a matrix place on an empty tree", agreementTree(mat),
			NewChangeSet().Place(writerOther, writerRoot, slot(0), writerRoot, 5).Steps(), refused, "USER_NOT_FOUND"},
		{"a place of a held user", agreementWithChild(uni),
			NewChangeSet().Place(writerChild, writerRoot, nil, writerRoot, 5).Steps(), refused, "USER_ALREADY_EXISTS"},
		{"a place of a user the set detached", agreementWithChild(uni),
			NewChangeSet().DetachLeaf(writerChild).Place(writerChild, writerRoot, nil, writerRoot, 5).Steps(), refused,
			"DETACHED_USER_CANNOT_BE_PLACED"},
		{"a place with an absent sponsor", agreementRooted(uni),
			NewChangeSet().Place(writerOther, writerRoot, nil, writerAbsentSponsor, 5).Steps(), refused, "SPONSOR_NOT_FOUND"},
		{"a place of a held user under an absent parent", agreementWithChild(uni),
			NewChangeSet().Place(writerChild, writerOther, nil, writerAbsentSponsor, 5).Steps(), refused, "USER_ALREADY_EXISTS"},
		{"a place under an absent parent with an absent sponsor", agreementRooted(uni),
			NewChangeSet().Place(writerOther, writerChild, nil, writerAbsentSponsor, 5).Steps(), refused, "USER_NOT_FOUND"},
		{"a matrix place at a held slot with an absent sponsor", agreementWithChild(mat),
			NewChangeSet().Place(writerOther, writerRoot, slot(0), writerAbsentSponsor, 5).Steps(), refused, "SPONSOR_NOT_FOUND"},
		{"a binary place at a held slot", agreementWithChild(bin),
			NewChangeSet().Place(writerOther, writerRoot, slot(0), writerRoot, 5).Steps(), refused, "POSITION_OCCUPIED"},
		{"a place at a negative position", agreementRooted(mat),
			NewChangeSet().Place(writerOther, writerRoot, slot(-1), writerRoot, 5).Steps(), "INVALID_PARAMS", ""},
		{"a place at a position past a u8", agreementRooted(mat),
			NewChangeSet().Place(writerOther, writerRoot, slot(256), writerRoot, 5).Steps(), "INVALID_PARAMS", ""},
		{"a leaf detached", agreementChain(uni),
			NewChangeSet().SetSponsor(writerRemoved, writerChild).DetachLeaf(writerOther).Steps(), "", ""},
		{"a parent detached as a leaf", agreementChain(uni), NewChangeSet().DetachLeaf(writerChild).Steps(), refused, "HAS_CHILDREN"},
		{"the root detached", agreementChain(uni), NewChangeSet().DetachLeaf(writerRoot).Steps(), refused, "ROOT_CANNOT_DETACH"},
		{"an absent user detached", agreementRooted(uni), NewChangeSet().DetachLeaf(writerOther).Steps(), refused, "USER_NOT_FOUND"},
		{"a leaf detached whose recruit keeps no sponsor", agreementChain(uni),
			NewChangeSet().DetachLeaf(writerOther).Steps(), engineCodeSponsorlessNonRoot, "is left with no live sponsor after step 0"},
		{"a node detached whose children stay behind", agreementChain(mat),
			NewChangeSet().DetachNode(writerChild).Steps(), engineCodeChangeFinalStateRefused, "orphan check"},
		{"a matrix promotion", agreementChain(mat), NewChangeSet().DetachNode(writerChild).
			Move(writerOther, writerRoot, slot(0)).Move(writerRemoved, writerOther, slot(0)).SetSponsor(writerOther, writerRoot).Steps(), "", ""},
		{"a matrix subtree detached", agreementChain(mat), NewChangeSet().DetachSubtree(writerChild, true).Steps(), "", ""},
		{"a parent moved down a level", agreementChain(mat),
			NewChangeSet().Place(writerAbsentSponsor, writerRoot, slot(1), writerRoot, 5).
				Move(writerChild, writerAbsentSponsor, slot(0)).Steps(), "", ""},
		{"a user moved under itself", agreementChain(mat),
			NewChangeSet().Move(writerChild, writerOther, slot(0)).Steps(), refused, "TARGET_INSIDE_OWN_SUBTREE"},
		{"a move into a held slot", agreementChain(mat),
			NewChangeSet().Move(writerOther, writerRoot, slot(0)).Steps(), refused, "POSITION_OCCUPIED"},
		{"the root moved", agreementChain(mat),
			NewChangeSet().Move(writerRoot, writerOther, slot(0)).Steps(), refused, "ROOT_CANNOT_MOVE"},
		{"a sponsor cycle", agreementChain(uni), NewChangeSet().SetSponsor(writerChild, writerRemoved).Steps(), refused, "SPONSOR_CYCLE_WOULD_FORM"},
		{"a user sponsoring itself", agreementChain(uni), NewChangeSet().SetSponsor(writerChild, writerChild).Steps(), refused, "SPONSOR_IS_SELF"},
		{"the root sponsored", agreementChain(uni), NewChangeSet().SetSponsor(writerRoot, writerChild).Steps(), refused, "ROOT_CANNOT_TAKE_SPONSOR"},
		{"no tree", agreementNoTree, NewChangeSet().Root(writerRoot, 1).Steps(), "STRUCTURE_NOT_FOUND", ""},
	}
}

func TestFakeWriterEngine_AnswersChangeSetsAsTheWorkerDoes(t *testing.T) {
	binary := findWorkerBinary(t)
	ctx := context.Background()
	for _, tc := range changeAgreementCases() {
		t.Run(tc.name, func(t *testing.T) {
			client, err := NewEngineClient(ctx, binary)
			require.NoError(t, err)
			defer func() { _ = client.Stop() }()
			fake := newFakeWriterEngine()
			type answer struct{ check, apply error }
			answers := map[string]answer{}
			results := map[string]ApplyChangeResult{}
			for name, e := range map[string]agreementEngine{"worker": client, "fake": fake} {
				tc.setup(t, e)
				checked := e.CheckChange(ctx, writerTree, tc.steps)
				result, applied := e.ApplyChange(ctx, writerTree, tc.steps, testNodeUUID(1))
				answers[name], results[name] = answer{checked, applied}, result
			}

			require.Equal(t, tc.code, engineCodeOf(answers["worker"].check), "the worker's check: %v", answers["worker"].check)
			if tc.rule != "" {
				require.ErrorContains(t, answers["worker"].check, tc.rule)
			}
			assert.Equal(t, engineCodeOf(answers["worker"].check), engineCodeOf(answers["worker"].apply), "the worker's apply against its check")
			assert.Equal(t, engineCodeOf(answers["worker"].check), engineCodeOf(answers["fake"].check), "check")
			assert.Equal(t, engineCodeOf(answers["worker"].apply), engineCodeOf(answers["fake"].apply), "apply")
			if tc.rule != "" {
				assert.ErrorContains(t, answers["fake"].check, tc.rule)
			}
			assert.Equal(t, results["worker"], results["fake"])
			assertSameView(t, client, fake)
		})
	}
}
