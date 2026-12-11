package networkengine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// idAgreementEngine is what the request ID agreement table calls on each engine.
type idAgreementEngine interface {
	agreementEngine
	GetPosition(ctx context.Context, structure, userID string) (*EnginePosition, error)
	GetDownline(ctx context.Context, structure, userID string, depth uint32) ([]EngineNode, error)
	DropStructure(ctx context.Context, structure string) (bool, error)
}

// idState is a tree state the request ID agreement table runs each request against.
type idState struct {
	name     string
	treeType string
	setup    func(*testing.T, agreementEngine)
}

// idOp is one request the request ID agreement table sends, with the ID fields it carries.
type idOp struct {
	name   string
	fields []string
	run    func(e idAgreementEngine, treeType string, ids map[string]string) error
}

// idValues are the spellings the table puts in one ID field, each built from the field's valid ID.
var idValues = []struct {
	name  string
	spell func(valid string) string
}{
	{"malformed", func(string) string { return "not-a-uuid" }},
	{"empty", func(string) string { return "" }},
	{"nil", func(string) string { return nilUserID }},
	{"braced", func(v string) string { return "{" + v + "}" }},
	{"simple", func(v string) string { return strings.ReplaceAll(v, "-", "") }},
	{"urn", func(v string) string { return "urn:uuid:" + v }},
	{"uppercase urn prefix", func(v string) string { return "URN:UUID:" + v }},
	{"parenthesised", func(v string) string { return "(" + v + ")" }},
	{"braced simple", func(v string) string { return "{" + strings.ReplaceAll(v, "-", "") + "}" }},
	{"urn simple", func(v string) string { return "urn:uuid:" + strings.ReplaceAll(v, "-", "") }},
	{"misplaced hyphen", func(v string) string { return v[:7] + "-" + v[7:8] + v[9:] }},
	{"leading space", func(v string) string { return " " + v }},
}

func idStates() []idState {
	return []idState{
		{"no tree", treeTypeUnilevel, func(*testing.T, agreementEngine) {}},
		{"empty unilevel", treeTypeUnilevel, agreementTree(treeTypeUnilevel)},
		{"empty binary", treeTypeBinary, agreementTree(treeTypeBinary)},
		{"empty matrix", treeTypeMatrix, agreementTree(treeTypeMatrix)},
		{"unilevel with child", treeTypeUnilevel, agreementWithChild(treeTypeUnilevel)},
		{"binary with child", treeTypeBinary, agreementWithChild(treeTypeBinary)},
		{"matrix with child", treeTypeMatrix, agreementWithChild(treeTypeMatrix)},
	}
}

func idOps(ctx context.Context) []idOp {
	position := func(treeType string) *int {
		if treeType == treeTypeUnilevel {
			return nil
		}
		return intPtr(1)
	}
	sets := []struct {
		name   string
		fields []string
		build  func(treeType string, ids map[string]string) *ChangeSet
	}{
		{"place_root", []string{"user"}, func(_ string, ids map[string]string) *ChangeSet {
			return NewChangeSet().Root(ids["user"], 100)
		}},
		{"place", []string{"user", "sponsor", "parent"}, func(tt string, ids map[string]string) *ChangeSet {
			return NewChangeSet().Place(ids["user"], ids["parent"], position(tt), ids["sponsor"], 300)
		}},
		{"move", []string{"target", "parent"}, func(tt string, ids map[string]string) *ChangeSet {
			return NewChangeSet().Move(ids["target"], ids["parent"], position(tt))
		}},
		{"detach_leaf", []string{"target"}, func(_ string, ids map[string]string) *ChangeSet {
			return NewChangeSet().DetachLeaf(ids["target"])
		}},
		{"set_sponsor", []string{"target", "sponsor"}, func(_ string, ids map[string]string) *ChangeSet {
			return NewChangeSet().SetSponsor(ids["target"], ids["sponsor"])
		}},
		{"binary place at position 2", []string{"user"}, func(_ string, ids map[string]string) *ChangeSet {
			return NewChangeSet().Place(ids["user"], ids["parent"], intPtr(2), ids["sponsor"], 300)
		}},
	}
	var ops []idOp
	for _, s := range sets {
		ops = append(ops,
			idOp{s.name, s.fields, func(e idAgreementEngine, tt string, ids map[string]string) error {
				_, err := e.ApplyChange(ctx, writerTree, s.build(tt, ids).Steps(), seedEvent)
				return err
			}},
			idOp{"check " + s.name, s.fields, func(e idAgreementEngine, tt string, ids map[string]string) error {
				return e.CheckChange(ctx, writerTree, s.build(tt, ids).Steps())
			}})
	}
	return append(ops,
		idOp{"get_position", []string{"target"}, func(e idAgreementEngine, _ string, ids map[string]string) error {
			_, err := e.GetPosition(ctx, writerTree, ids["target"])
			return err
		}},
		idOp{"get_downline", []string{"target"}, func(e idAgreementEngine, _ string, ids map[string]string) error {
			_, err := e.GetDownline(ctx, writerTree, ids["target"], 0)
			return err
		}})
}

// requireIDAnswersAgree requires one code from both engines. An INVALID_PARAMS
// refusal need agree on nothing more, and an INVALID_UUID refusal on the field it
// names. Any other answer must agree in full.
func requireIDAnswersAgree(t *testing.T, workerErr, fakeErr error) {
	t.Helper()
	if workerErr == nil || fakeErr == nil {
		require.Equal(t, engineErrorOf(workerErr), engineErrorOf(fakeErr))
		return
	}
	var workerRefusal, fakeRefusal *EngineError
	require.True(t, errors.As(workerErr, &workerRefusal), "the worker's answer: %v", workerErr)
	require.True(t, errors.As(fakeErr, &fakeRefusal), "the fake's answer: %v", fakeErr)
	require.Equal(t, workerRefusal.Code, fakeRefusal.Code, "code; the worker said %q, the fake %q",
		workerRefusal.Message, fakeRefusal.Message)
	if workerRefusal.Code == "INVALID_PARAMS" {
		return
	}
	if workerRefusal.Code != "INVALID_UUID" {
		assert.Equal(t, workerRefusal.Message, fakeRefusal.Message)
		return
	}
	workerField, _, _ := strings.Cut(workerRefusal.Message, ": ")
	fakeField, _, _ := strings.Cut(fakeRefusal.Message, ": ")
	assert.Equal(t, workerField, fakeField, "the field named; the worker said %q, the fake %q",
		workerRefusal.Message, fakeRefusal.Message)
}

func TestFakeWriterEngine_AcceptsTheIDSpellingsTheWorkerDoes(t *testing.T) {
	ctx := context.Background()
	client := startWorker(t)
	fake := newFakeWriterEngine()
	root := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	simple := strings.ReplaceAll(root, "-", "")
	for _, e := range []idAgreementEngine{client, fake} {
		require.NoError(t, e.CreateTree(ctx, writerTree, treeTypeUnilevel))
		require.NoError(t, seedRoot(ctx, e, writerTree, root, 100))
	}
	for _, spelling := range []string{
		root, strings.ToUpper(root), "AaAaAaAa-bBbB-cccc-DDDD-eeeeeeeeeeee",
		"{" + root + "}", "{" + strings.ToUpper(root) + "}", "{" + simple + "}",
		"urn:uuid:" + root, "urn:uuid:" + strings.ToUpper(root), "URN:UUID:" + root, "Urn:Uuid:" + root,
		"urn:uuid:" + simple, "urn:uuid:{" + root + "}", "{urn:uuid:" + root + "}",
		simple, strings.ToUpper(simple),
		" " + root, root + " ", "{" + root, root + "}", "(" + root + ")",
		"aaaaaaaabbbb-cccc-dddd-eeeeeeeeeeee", "aaaaaaaa-bbbbcccc-dddd-eeeeeeeeeeee",
		"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeeee", "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeee",
		"gaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", "urn:uuid:", "{}", "-",
	} {
		t.Run(fmt.Sprintf("%q", spelling), func(t *testing.T) {
			workerPos, workerErr := client.GetPosition(ctx, writerTree, spelling)
			fakePos, fakeErr := fake.GetPosition(ctx, writerTree, spelling)

			requireIDAnswersAgree(t, workerErr, fakeErr)
			if workerErr == nil {
				assert.Equal(t, root, workerPos.UserID, "the user ID the worker returns")
				assert.Equal(t, workerPos.UserID, fakePos.UserID, "the user ID the fake returns")
			}
		})
	}
}

func TestFakeWriterEngine_AnswersRequestIDsAsTheWorkerDoes(t *testing.T) {
	ctx := context.Background()
	client := startWorker(t)
	fake := newFakeWriterEngine()
	valid := map[string]string{"user": writerOther, "sponsor": writerRoot, "parent": writerRoot, "target": writerChild}
	type idCase struct {
		name  string
		op    idOp
		state idState
		ids   map[string]string
	}
	var cases []idCase
	for _, op := range idOps(ctx) {
		for _, st := range idStates() {
			if strings.HasPrefix(strings.TrimPrefix(op.name, "check "), "binary ") && st.treeType != treeTypeBinary {
				continue
			}
			cases = append(cases, idCase{op.name + " " + st.name + " valid ids", op, st, valid})
			for _, field := range op.fields {
				for _, v := range idValues {
					ids := map[string]string{}
					for k, id := range valid {
						ids[k] = id
					}
					ids[field] = v.spell(valid[field])
					cases = append(cases, idCase{fmt.Sprintf("%s %s %s %s", op.name, st.name, field, v.name), op, st, ids})
				}
			}
			for _, pair := range [][2]string{{"user", "sponsor"}, {"sponsor", "parent"}} {
				if !slices.Contains(op.fields, pair[0]) || !slices.Contains(op.fields, pair[1]) {
					continue
				}
				ids := map[string]string{}
				for k, id := range valid {
					ids[k] = id
				}
				ids[pair[0]], ids[pair[1]] = "not-a-uuid", ""
				cases = append(cases, idCase{fmt.Sprintf("%s %s %s and %s malformed", op.name, st.name, pair[0], pair[1]), op, st, ids})
			}
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, e := range []idAgreementEngine{client, fake} {
				_, _ = e.DropStructure(ctx, writerTree)
				tc.state.setup(t, e)
			}

			requireIDAnswersAgree(t, tc.op.run(client, tc.state.treeType, tc.ids), tc.op.run(fake, tc.state.treeType, tc.ids))
		})
	}
}
