package networkengine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mlmforge/mlmforge/internal/config"
)

// PlanHash's doc makes two factual claims about a different package: that
// stage-5 pipeline output is always a JSON object, and that it is byte-stable
// for a given plan. Both hold today, and nothing enforced either. A
// translateToEngine that returned a top-level array, or gained a map-to-slice
// conversion without a sort, would break PlanHash at runtime with every test
// still green.
//
// This runs real plan fixtures through the actual pipeline rather than
// asserting on hand-written JSON, because the claim is about the pipeline.
func TestPlanHashOverRealPipelineOutput(t *testing.T) {
	root := filepath.Join("..", "..")
	pipeline, err := config.NewPipeline(filepath.Join(root, "schemas", "compensation-plan.schema.json"))
	if err != nil {
		t.Fatalf("NewPipeline: %v", err)
	}

	dir := filepath.Join(root, "internal", "config", "testdata", "valid")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read fixtures: %v", err)
	}
	var ran int
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".yaml") {
			continue
		}
		t.Run(e.Name(), func(t *testing.T) {
			yamlBytes, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				t.Fatalf("read %s: %v", e.Name(), err)
			}

			first, hash := hashPipelineOutput(t, pipeline, yamlBytes)
			// Same input, fresh pipeline run: the hash must not move. A map
			// iterated without sorting would show up here.
			second, again := hashPipelineOutput(t, pipeline, yamlBytes)
			if hash != again {
				t.Fatalf("hash moved across runs of identical input:\n%s\n%s", hash, again)
			}
			if string(first) != string(second) {
				t.Fatal("pipeline output bytes are not stable for identical input")
			}
			if err := validatePlanHashOnly(hash); err != nil {
				t.Fatalf("hash of real pipeline output failed the store's validator: %v", err)
			}
		})
		ran++
	}
	if ran == 0 {
		t.Fatal("no plan fixtures found; this test would pass vacuously")
	}
}

// hashPipelineOutput runs one plan through stage 5 and hashes the result,
// failing on any validation error so a fixture that stops being valid cannot
// quietly skip the assertion.
func hashPipelineOutput(t *testing.T, p *config.Pipeline, yamlBytes []byte) ([]byte, string) {
	t.Helper()
	engineJSON, verrs, err := p.LoadAndValidate(yamlBytes)
	if err != nil {
		t.Fatalf("LoadAndValidate: %v", err)
	}
	for _, ve := range verrs {
		if ve.Severity == config.SeverityError {
			t.Fatalf("fixture failed validation: %+v", ve)
		}
	}
	hash, err := PlanHash(engineJSON)
	if err != nil {
		t.Fatalf("PlanHash over real pipeline output: %v", err)
	}
	return engineJSON, hash
}

func TestPlanHashIsStableForIdenticalBytes(t *testing.T) {
	in := json.RawMessage(`{"name":"demo","version":1}`)

	first, err := PlanHash(in)
	if err != nil {
		t.Fatalf("PlanHash: %v", err)
	}
	second, err := PlanHash(in)
	if err != nil {
		t.Fatalf("PlanHash: %v", err)
	}
	if first != second {
		t.Fatalf("hash is not stable: %q vs %q", first, second)
	}
}

func TestPlanHashChangesWithContent(t *testing.T) {
	a, err := PlanHash(json.RawMessage(`{"name":"demo","version":1}`))
	if err != nil {
		t.Fatalf("PlanHash a: %v", err)
	}
	b, err := PlanHash(json.RawMessage(`{"name":"demo","version":2}`))
	if err != nil {
		t.Fatalf("PlanHash b: %v", err)
	}
	if a == b {
		t.Fatal("a changed plan must produce a different hash")
	}
}

func TestPlanHashFormat(t *testing.T) {
	got, err := PlanHash(json.RawMessage(`{"name":"demo"}`))
	if err != nil {
		t.Fatalf("PlanHash: %v", err)
	}
	if !strings.HasPrefix(got, "sha256:") {
		t.Fatalf("hash = %q, want a sha256: prefix", got)
	}
	// "sha256:" plus 64 hex characters.
	if len(got) != 7+64 {
		t.Fatalf("len = %d, want 71", len(got))
	}
}

// The format is defined twice more — by planHashPattern, which both stores
// validate against, and by the plan_hash CHECK in migration 000005. A hash
// this function produces has to satisfy them, or CreateRun rejects its own
// caller's input.
func TestPlanHashOutputPassesValidation(t *testing.T) {
	got, err := PlanHash(json.RawMessage(`{"name":"demo"}`))
	if err != nil {
		t.Fatalf("PlanHash: %v", err)
	}
	if err := validatePlanHashOnly(got); err != nil {
		t.Fatalf("PlanHash output was rejected by the store's own validator: %v", err)
	}
}

// TestPlanHashGolden pins the exact digest for a fixed input. It fails if the
// algorithm, the prefix, or the encoding ever changes, which would silently
// re-identify every future run.
func TestPlanHashGolden(t *testing.T) {
	// printf '%s' '{"name":"demo"}' | sha256sum
	const want = "sha256:d7d234f759ec34fd6298b7e32318614760070aaef9f4e92ced928324b49a0602"

	got, err := PlanHash(json.RawMessage(`{"name":"demo"}`))
	if err != nil {
		t.Fatalf("PlanHash: %v", err)
	}
	if got != want {
		t.Fatalf("PlanHash = %q, want %q", got, want)
	}
}

// Identity is over the exact bytes, deliberately — there is no
// canonicalization step. Two payloads that a JSON parser would call equal
// hash differently if their bytes differ. This looks like a bug from the
// outside, so it is pinned as intent: the pipeline emits deterministically,
// and a binary that formats differently may also calculate differently.
func TestPlanHashIsOverExactBytesNotSemantics(t *testing.T) {
	compact, err := PlanHash(json.RawMessage(`{"a":1,"b":2}`))
	if err != nil {
		t.Fatalf("PlanHash compact: %v", err)
	}
	spaced, err := PlanHash(json.RawMessage(`{"a": 1, "b": 2}`))
	if err != nil {
		t.Fatalf("PlanHash spaced: %v", err)
	}
	if compact == spaced {
		t.Fatal("whitespace-different payloads hashed alike; a canonicalization step crept in")
	}

	reordered, err := PlanHash(json.RawMessage(`{"b":2,"a":1}`))
	if err != nil {
		t.Fatalf("PlanHash reordered: %v", err)
	}
	if compact == reordered {
		t.Fatal("key-reordered payloads hashed alike; a canonicalization step crept in")
	}
}

func TestPlanHashRejectsEmptyInput(t *testing.T) {
	if _, err := PlanHash(nil); err == nil {
		t.Fatal("expected an error for empty input")
	}
	if _, err := PlanHash(json.RawMessage{}); err == nil {
		t.Fatal("expected an error for an empty non-nil slice")
	}
}

func TestPlanHashRejectsInvalidJSON(t *testing.T) {
	cases := []string{
		`{not json`,
		`{"a":1}{"b":2}`, // two values, not one payload
		`{"a":1} trailing`,
		`"a string"`, // valid JSON, but a plan is an object
		`[1,2]`,      // valid JSON, but a plan is an object
	}
	for _, tc := range cases {
		t.Run(tc, func(t *testing.T) {
			if _, err := PlanHash(json.RawMessage(tc)); err == nil {
				t.Fatalf("expected an error for %q", tc)
			}
		})
	}
}

// Changing an entry asserts that plan's hash has changed.
var pinnedPlanHashes = map[string]string{
	"binary-cycle-step-plan.yaml":    "sha256:2eeb0ad98da3a30e95005cf19f44ca7ea46400224c06fbdbae841e90c81f6add",
	"binary-plan.yaml":               "sha256:9adb1923be35f7f6695f3d06486bc89274f0ac69fa7249ad9ed1ee1ad63e6445",
	"board-plan.yaml":                "sha256:4ef7e772d9441752de8a4753be17250a7509d890d05f63a3369d10309ff9aa02",
	"full-unilevel.yaml":             "sha256:310ef1c3bf540c06718c5c2bf6c023a40d29cf5d10d5a1f58ae5d9efd7cb2020",
	"generation-plan.yaml":           "sha256:5586e43f045d568a201fc946dba4841e2e47ed440ef56ecb73a2880ccb392fca",
	"hybrid-plan.yaml":               "sha256:b9d92ea4448b624437ed614977dad2a277a2a687dd9d1147030a5266bc66c7ef",
	"leg-cap-fraction-plan.yaml":     "sha256:a070abf34bc0009abaa0fde1d8d8d161757ce3461bac2d548729aed55f35c79e",
	"leg-quality-plan.yaml":          "sha256:9488357a1cc83e9da25c268f74bafeca263ef99655204b048387c0711bfb7ebd",
	"matrix-plan.yaml":               "sha256:21db581fa2ea9878967af3220e8e33edf06f7a4fc44f4f97884be821f054e379",
	"minimal-unilevel.yaml":          "sha256:a23fb85a6a3414b83b007ea91f2f9024df32cf0eb7580096a61db0ff0d9b632b",
	"multi-tier-stairstep-plan.yaml": "sha256:6c92f100987c57650cfadfe98b8356d76b036357cf67e8ebed6e5f68f3d92d12",
	"stairstep-plan.yaml":            "sha256:9fad702240f730e837dc2c9eecb3d17bbce02811e2a821e51a5bec47a4b52c00",
	"streamline-plan.yaml":           "sha256:180324dc14d5a6f8cf3fd2155bd6069b85bd0c886add06c381bef8357ef21396",
	"tenure-rank-plan.yaml":          "sha256:eaa9b93e3704d54cf2bda185bb3c0e49af6def1e5cd0101e6b18d3f2d343288b",
	"windowed-rank-plan.yaml":        "sha256:b0d77f1bad8efb6cb524040bd6f83a35cdcbdb6caa7f49d1664307b43c36da99",
}

func TestPlanHashOfEachCommittedPlanIsPinned(t *testing.T) {
	root := filepath.Join("..", "..")
	pipeline, err := config.NewPipeline(filepath.Join(root, "schemas", "compensation-plan.schema.json"))
	if err != nil {
		t.Fatalf("NewPipeline: %v", err)
	}
	dir := filepath.Join(root, "internal", "config", "testdata", "valid")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read fixtures: %v", err)
	}
	var seen int
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".yaml") {
			continue
		}
		seen++
		t.Run(e.Name(), func(t *testing.T) {
			yamlBytes, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				t.Fatalf("read %s: %v", e.Name(), err)
			}
			_, hash := hashPipelineOutput(t, pipeline, yamlBytes)
			want, ok := pinnedPlanHashes[e.Name()]
			if !ok {
				t.Fatalf("no pinned hash for %s; the pipeline produced %s", e.Name(), hash)
			}
			if hash != want {
				t.Fatalf("plan hash for %s: pinned %s, the pipeline produced %s", e.Name(), want, hash)
			}
		})
	}
	if seen != len(pinnedPlanHashes) {
		t.Fatalf("%d plan fixtures on disk, %d pinned", seen, len(pinnedPlanHashes))
	}
}
