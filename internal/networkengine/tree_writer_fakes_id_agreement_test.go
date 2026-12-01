package networkengine

import (
	"context"
	"errors"
	"fmt"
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
	removeMode := func(treeType string) PruningMode {
		if treeType == treeTypeMatrix {
			return PruningPromoteEarliest
		}
		return ""
	}
	addNodeOpts := func(treeType string) []AddNodeOption {
		if treeType == treeTypeBinary {
			return []AddNodeOption{WithPosition(1)}
		}
		return nil
	}
	return []idOp{
		{"add_root", []string{"user"}, func(e idAgreementEngine, _ string, ids map[string]string) error {
			return e.AddRoot(ctx, writerTree, ids["user"], 100)
		}},
		{"add_node", []string{"user", "sponsor", "parent"}, func(e idAgreementEngine, tt string, ids map[string]string) error {
			return e.AddNode(ctx, writerTree, ids["user"], ids["parent"], ids["sponsor"], 300, addNodeOpts(tt)...)
		}},
		{"add_node_at", []string{"user", "sponsor", "parent"}, func(e idAgreementEngine, _ string, ids map[string]string) error {
			return e.AddNodeAt(ctx, writerTree, ids["user"], ids["parent"], ids["sponsor"], 1, 300)
		}},
		{"remove_node", []string{"target"}, func(e idAgreementEngine, tt string, ids map[string]string) error {
			_, err := removeUser(e, writerTree, ids["target"], removeMode(tt))
			return err
		}},
		{"get_position", []string{"target"}, func(e idAgreementEngine, _ string, ids map[string]string) error {
			_, err := e.GetPosition(ctx, writerTree, ids["target"])
			return err
		}},
		{"get_downline", []string{"target"}, func(e idAgreementEngine, _ string, ids map[string]string) error {
			_, err := e.GetDownline(ctx, writerTree, ids["target"], 0)
			return err
		}},
		{"check add_root", []string{"user"}, func(e idAgreementEngine, _ string, ids map[string]string) error {
			return e.CheckMutation(ctx, writerTree, CheckAddRoot(ids["user"], 100))
		}},
		{"check add_node", []string{"user", "sponsor", "parent"}, func(e idAgreementEngine, tt string, ids map[string]string) error {
			return e.CheckMutation(ctx, writerTree, CheckAddNode(ids["user"], ids["parent"], ids["sponsor"], 300, addNodeOpts(tt)...))
		}},
		{"check add_node_at", []string{"user", "sponsor", "parent"}, func(e idAgreementEngine, _ string, ids map[string]string) error {
			return e.CheckMutation(ctx, writerTree, CheckAddNodeAt(ids["user"], ids["parent"], ids["sponsor"], 1, 300))
		}},
		{"check remove_node", []string{"target"}, func(e idAgreementEngine, tt string, ids map[string]string) error {
			return e.CheckMutation(ctx, writerTree, removeCheck(ids["target"], removeMode(tt)))
		}},
		{"binary add_node at position 2", []string{"user"}, func(e idAgreementEngine, _ string, ids map[string]string) error {
			return e.AddNode(ctx, writerTree, ids["user"], ids["parent"], ids["sponsor"], 300, WithPosition(2))
		}},
		{"check binary add_node at position 2", []string{"user"}, func(e idAgreementEngine, _ string, ids map[string]string) error {
			return e.CheckMutation(ctx, writerTree, CheckAddNode(ids["user"], ids["parent"], ids["sponsor"], 300, WithPosition(2)))
		}},
	}
}

// requireIDAnswersAgree requires one code from both engines. An INVALID_UUID
// refusal must agree on the field it names; any other answer must agree in full.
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
		require.NoError(t, e.AddRoot(ctx, writerTree, root, 100))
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
				if !strings.Contains(strings.Join(op.fields, " "), pair[1]) {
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

func TestFakeWriterEngine_PlacesAMatrixAddNodeFromTheSponsorAsTheWorkerDoes(t *testing.T) {
	ctx := context.Background()
	client := startWorker(t)
	fake := newFakeWriterEngine()
	for _, e := range []idAgreementEngine{client, fake} {
		agreementWithChild(treeTypeMatrix)(t, e)
		require.NoError(t, e.AddNode(ctx, writerTree, writerOther, writerRoot, writerChild, 300))
		require.NoError(t, e.AddNode(ctx, writerTree, writerRemoved, "not-a-uuid", writerRoot, 400))
	}
	for user, want := range map[string]placement{
		writerOther:   {parent: writerChild, slot: 0, depth: 2},
		writerRemoved: {parent: writerRoot, slot: 1, depth: 1},
	} {
		assert.Equal(t, want, placementOf(t, client, user), "the worker's placement of %s", user)
		assert.Equal(t, want, placementOf(t, fake, user), "the fake's placement of %s", user)
	}
}

func TestFakeWriterEngine_SpillsAMatrixAddNodeBelowAFullSponsorAsTheWorkerDoes(t *testing.T) {
	ctx := context.Background()
	client := startWorker(t)
	fake := newFakeWriterEngine()
	third := testUserUUID(5)
	for _, e := range []idAgreementEngine{client, fake} {
		agreementWithChild(treeTypeMatrix)(t, e)
		require.NoError(t, e.AddNodeAt(ctx, writerTree, writerOther, writerRoot, writerRoot, 1, 300))
		require.NoError(t, e.AddNodeAt(ctx, writerTree, writerRemoved, writerRoot, writerRoot, 2, 400))
		require.NoError(t, e.AddNode(ctx, writerTree, third, writerRoot, writerRoot, 500))
	}
	want := placement{parent: writerChild, slot: 0, depth: 2}

	assert.Equal(t, want, placementOf(t, client, third), "the worker's placement")
	assert.Equal(t, want, placementOf(t, fake, third), "the fake's placement")
}

func TestFakeWriterEngine_RefusesAMatrixAddNodeOfAPlacedUserBeforeItsSponsor(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, want string
		setup      func(*testing.T, agreementEngine)
	}{
		{"held user", "USER_ALREADY_EXISTS: user " + writerChild + " already exists in tree", agreementWithChild(treeTypeMatrix)},
		{"tanked user", "USER_IN_HOLDING_TANK: user " + writerChild + " is in the holding tank", agreementTanked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := startWorker(t)
			fake := newFakeWriterEngine()
			tc.setup(t, client)
			tc.setup(t, fake)
			add := func(e agreementEngine) error {
				return e.AddNode(ctx, writerTree, writerChild, writerRoot, writerAbsentSponsor, 500)
			}

			workerErr := add(client)

			require.Equal(t, tc.want, engineErrorOf(workerErr), "the worker's answer")
			assert.Equal(t, engineErrorOf(workerErr), engineErrorOf(add(fake)), "the fake's answer")
		})
	}
}
