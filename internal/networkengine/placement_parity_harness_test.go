package networkengine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// parityOpKind names one generated tree write.
type parityOpKind string

const (
	parityPlace  parityOpKind = "place"
	paritySpill  parityOpKind = "spill"
	parityRemove parityOpKind = "remove"
)

// parityOp is one tree write, run on both workers.
type parityOp struct {
	kind       parityOpKind
	user       string
	parent     string
	position   *int
	sponsor    string
	enrolledAt int64
	mode       RemovalMode
}

func (o parityOp) String() string {
	switch o.kind {
	case parityRemove:
		return fmt.Sprintf("remove %s %s", o.user, o.mode)
	case paritySpill:
		return fmt.Sprintf("spill %s sponsor=%s enrolled=%d", o.user, o.sponsor, o.enrolledAt)
	}
	return fmt.Sprintf("place %s parent=%s pos=%s sponsor=%s enrolled=%d", o.user, o.parent, positionText(o.position), o.sponsor, o.enrolledAt)
}

// opRecorder counts the ops sent through a transport.
type opRecorder struct {
	inner EngineTransport
	ops   map[string]int
}

func (r *opRecorder) Call(ctx context.Context, op string, params json.RawMessage) (json.RawMessage, error) {
	r.ops[op]++
	return r.inner.Call(ctx, op, params)
}

func (r *opRecorder) Close() error { return r.inner.Close() }

// startParityWorkers starts the oracle worker, with its ops recorded, and the subject worker.
func startParityWorkers(t *testing.T) (oracle, subject *EngineClient, sent *opRecorder) {
	t.Helper()
	oracle = startWorker(t)
	sent = &opRecorder{inner: oracle.transport, ops: map[string]int{}}
	oracle.transport = sent
	return oracle, startWorker(t), sent
}

// parityPair runs each write as today's engine op on the oracle, and as a v1
// plan applied through apply_change on the subject.
type parityPair struct {
	treeType  string
	width     int
	oracle    *EngineClient
	subject   *EngineClient
	structure string
	root      string
	policy    Policy
	accepted  []parityOp
	tank      map[string]HoldingTankEntryDTO
	events    int
}

// newParityPair returns a pair for one structure. width is ignored outside matrix.
func newParityPair(treeType string, width int, oracle, subject *EngineClient, structure string) *parityPair {
	if treeType != treeTypeMatrix {
		width = 0
	}
	return &parityPair{treeType: treeType, width: width, oracle: oracle, subject: subject, structure: structure,
		root: testUserUUID(1), policy: resolvePolicy(treeShape{treeType: treeType, width: width}, nil),
		tank: map[string]HoldingTankEntryDTO{}}
}

// create makes the pair's structure on e, empty.
func (p *parityPair) create(e *EngineClient) error {
	if p.treeType == treeTypeMatrix {
		return e.CreateMatrixTree(context.Background(), p.structure, p.width, "breadth_first")
	}
	return e.CreateTree(context.Background(), p.structure, p.treeType)
}

// start creates the structure on both workers and places the root.
func (p *parityPair) start(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	if err := p.create(p.oracle); err != nil {
		t.Fatalf("create %s on the oracle: %v", p.structure, err)
	}
	if err := p.oracle.AddRoot(ctx, p.structure, p.root, 0); err != nil {
		t.Fatalf("add the root on the oracle: %v", err)
	}
	if err := p.create(p.subject); err != nil {
		t.Fatalf("create %s on the subject: %v", p.structure, err)
	}
	if _, err := p.subject.ApplyChange(ctx, p.structure, NewChangeSet().Root(p.root, 0).Steps(), "parity-root"); err != nil {
		t.Fatalf("place the root on the subject: %v", err)
	}
}

// drop removes the structure from both workers.
func (p *parityPair) drop(t *testing.T) {
	t.Helper()
	for _, e := range []*EngineClient{p.oracle, p.subject} {
		if _, err := e.DropStructure(context.Background(), p.structure); err != nil {
			t.Fatalf("drop %s: %v", p.structure, err)
		}
	}
}

// applyOracle runs op with today's engine ops.
func (p *parityPair) applyOracle(op parityOp) error {
	ctx := context.Background()
	switch {
	case op.kind == paritySpill:
		return p.oracle.AddMatrixNode(ctx, p.structure, op.user, op.sponsor, op.enrolledAt)
	case op.kind == parityPlace && p.treeType == treeTypeMatrix:
		return p.oracle.AddNodeAt(ctx, p.structure, op.user, op.parent, op.sponsor, *op.position, op.enrolledAt)
	case op.kind == parityPlace && p.treeType == treeTypeBinary:
		return p.oracle.AddNode(ctx, p.structure, op.user, op.parent, op.sponsor, op.enrolledAt, WithPosition(*op.position))
	case op.kind == parityPlace:
		return p.oracle.AddNode(ctx, p.structure, op.user, op.parent, op.sponsor, op.enrolledAt)
	case p.treeType == treeTypeMatrix:
		_, err := p.oracle.RemoveMatrixNode(ctx, p.structure, op.user, PruningMode(op.mode))
		return err
	default:
		_, err := p.oracle.RemoveNode(ctx, p.structure, op.user)
		return err
	}
}

// applySubject plans op with v1 where op needs a decision, and applies it through apply_change.
func (p *parityPair) applySubject(op parityOp) error {
	ctx := context.Background()
	var steps []ChangeStep
	switch op.kind {
	case parityPlace:
		steps = NewChangeSet().Place(op.user, op.parent, op.position, op.sponsor, op.enrolledAt).Steps()
	case paritySpill:
		v, err := loadTreeView(ctx, p.subject, p.structure, op.sponsor, p.width)
		if err != nil {
			return err
		}
		if steps, err = planPlacement(v, p.policy, op.user, op.sponsor, op.enrolledAt); err != nil {
			return err
		}
	case parityRemove:
		v, err := loadTreeView(ctx, p.subject, p.structure, op.user, p.width)
		if err != nil {
			return err
		}
		if steps, err = planRemoval(v, p.policy, op.user, op.mode); err != nil {
			return err
		}
	}
	return p.applySteps(steps)
}

// applySteps applies steps to the subject and records any members it sends to the tank.
func (p *parityPair) applySteps(steps []ChangeStep) error {
	p.events++
	res, err := p.subject.ApplyChange(context.Background(), p.structure, steps, fmt.Sprintf("parity-%d", p.events))
	if err != nil {
		return err
	}
	for _, d := range res.DetachedSubtrees {
		if !d.ToTank {
			continue
		}
		for _, m := range d.Members {
			p.tank[m.UserID] = HoldingTankEntryDTO{UserID: m.UserID, SponsorUserID: m.SponsorID, EnrolledAt: m.EnrolledAt}
		}
	}
	return nil
}

// refusalCode is the code a policy or engine refusal carries, or "" for any other error.
func refusalCode(err error) string {
	var pr *PolicyRefusal
	if errors.As(err, &pr) {
		return pr.Code
	}
	var ee *EngineError
	if errors.As(err, &ee) {
		return ee.Code
	}
	return ""
}

// step runs op on both workers and returns the refusal code both gave, or "" when both accepted it.
func (p *parityPair) step(t *testing.T, op parityOp, at string) string {
	t.Helper()
	if op.kind == parityPlace && (op.position == nil) != (p.treeType == treeTypeUnilevel) {
		t.Fatalf("%s: place %s has position %s on a %s tree", at, op.user, positionText(op.position), p.treeType)
	}
	oErr := p.applyOracle(op)
	sErr := p.applySubject(op)
	oCode, sCode := refusalCode(oErr), refusalCode(sErr)
	if oErr != nil && oCode == "" {
		t.Fatalf("%s: the oracle failed with no refusal code: %v", at, oErr)
	}
	if sErr != nil && sCode == "" {
		t.Fatalf("%s: the subject failed with no refusal code: %v", at, sErr)
	}
	if oCode != sCode {
		t.Fatalf("%s: refusal codes differ: oracle %q (%v), subject %q (%v)", at, oCode, oErr, sCode, sErr)
	}
	if oErr != nil {
		p.rebuildOracle(t, at)
		return oCode
	}
	p.accepted = append(p.accepted, op)
	return ""
}

// rebuildOracle recreates the oracle's structure from the root and the accepted ops.
func (p *parityPair) rebuildOracle(t *testing.T, at string) {
	t.Helper()
	ctx := context.Background()
	if _, err := p.oracle.DropStructure(ctx, p.structure); err != nil {
		t.Fatalf("%s: drop the oracle's structure: %v", at, err)
	}
	if err := p.create(p.oracle); err != nil {
		t.Fatalf("%s: recreate the oracle's structure: %v", at, err)
	}
	if err := p.oracle.AddRoot(ctx, p.structure, p.root, 0); err != nil {
		t.Fatalf("%s: add the oracle's root: %v", at, err)
	}
	for i, op := range p.accepted {
		if err := p.applyOracle(op); err != nil {
			t.Fatalf("%s: replay accepted op %d (%s) on the oracle: %v", at, i, op, err)
		}
	}
}

// compare fails unless both workers hold the same tree, snapshot and tank, and returns the subject's subtree.
func (p *parityPair) compare(t *testing.T, at string) []SubtreeNode {
	t.Helper()
	got, d := p.firstDifference(t, at)
	if d != "" {
		t.Fatalf("%s: %s", at, d)
	}
	return got
}

// firstDifference returns the subject's subtree and the first way the workers differ, or "" when they do not.
func (p *parityPair) firstDifference(t *testing.T, at string) ([]SubtreeNode, string) {
	t.Helper()
	ctx := context.Background()
	want, err := p.oracle.GetSubtree(ctx, p.structure, p.root)
	if err != nil {
		t.Fatalf("%s: oracle get_subtree: %v", at, err)
	}
	got, err := p.subject.GetSubtree(ctx, p.structure, p.root)
	if err != nil {
		t.Fatalf("%s: subject get_subtree: %v", at, err)
	}
	if !reflect.DeepEqual(got, want) {
		return got, "get_subtree differs: " + subtreeDiff(want, got)
	}
	wantSnap, gotSnap := p.snapshot(t, p.oracle, at), p.snapshot(t, p.subject, at)
	if !bytes.Equal(wantSnap, gotSnap) {
		return got, "canonical snapshots differ: " + bytesDiff(wantSnap, gotSnap)
	}
	if p.treeType != treeTypeMatrix {
		if len(p.tank) != 0 {
			return got, fmt.Sprintf("the subject's tank holds %s on a %s tree", tankText(p.tank), p.treeType)
		}
		return got, ""
	}
	return got, p.tankDifference(t, at)
}

// snapshot takes e's snapshot of the structure in canonical form.
func (p *parityPair) snapshot(t *testing.T, e *EngineClient, at string) []byte {
	t.Helper()
	s, err := e.TakeSnapshot(context.Background(), p.structure)
	if err != nil {
		t.Fatalf("%s: take_snapshot: %v", at, err)
	}
	b, err := paritySnapshot(s.Data)
	if err != nil {
		t.Fatalf("%s: canonical snapshot: %v", at, err)
	}
	return b
}

// tankDifference describes how the oracle's tank and the subject's tank differ, ignoring order, or returns "".
func (p *parityPair) tankDifference(t *testing.T, at string) string {
	t.Helper()
	entries, err := p.oracle.GetHoldingTank(context.Background(), p.structure, "")
	if err != nil {
		t.Fatalf("%s: oracle get_holding_tank: %v", at, err)
	}
	want := make(map[string]HoldingTankEntryDTO, len(entries))
	for _, e := range entries {
		want[e.UserID] = e
	}
	if len(want) != len(entries) {
		return fmt.Sprintf("the oracle's tank lists a user more than once: %v", entries)
	}
	return tankDiff(want, p.tank)
}

// tankDiff describes how two tanks differ, or returns "" when they hold the same entries.
func tankDiff(want, got map[string]HoldingTankEntryDTO) string {
	if reflect.DeepEqual(want, got) {
		return ""
	}
	return fmt.Sprintf("tank differs:\noracle:  %s\nsubject: %s", tankText(want), tankText(got))
}

// paritySnapshot drops the snapshot fields parity excludes and re-encodes the
// rest with every object's keys sorted. Arrays keep their order.
func paritySnapshot(data json.RawMessage) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v map[string]any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	delete(v, "holding_tank")
	delete(v, "spillover")
	return json.Marshal(v)
}

// subtreeDiff names the first entry where two subtree reads differ.
func subtreeDiff(want, got []SubtreeNode) string {
	for i := range max(len(want), len(got)) {
		var w, g string
		if i < len(want) {
			w = subtreeText(want[i])
		}
		if i < len(got) {
			g = subtreeText(got[i])
		}
		if w != g {
			return fmt.Sprintf("entry %d\noracle:  %s\nsubject: %s", i, w, g)
		}
	}
	return "no entry differs"
}

// subtreeText renders one subtree entry for a failure message.
func subtreeText(n SubtreeNode) string {
	return fmt.Sprintf("{user %s parent %s pos %s depth %d sponsor %s enrolled %d sponsored %v}",
		n.UserID, stringOrNil(n.ParentID), positionText(n.Position), n.Depth, stringOrNil(n.SponsorID), n.EnrolledAt, n.Sponsored)
}

// bytesDiff shows where two byte strings first differ, with context.
func bytesDiff(a, b []byte) string {
	i := 0
	for i < len(a) && i < len(b) && a[i] == b[i] {
		i++
	}
	lo := max(i-80, 0)
	return fmt.Sprintf("first difference at byte %d\noracle:  ...%s\nsubject: ...%s", i, a[lo:min(i+80, len(a))], b[lo:min(i+80, len(b))])
}

// tankText renders tank entries in user order for a failure message.
func tankText(tank map[string]HoldingTankEntryDTO) string {
	var b bytes.Buffer
	for _, id := range slices.Sorted(maps.Keys(tank)) {
		e := tank[id]
		fmt.Fprintf(&b, "{%s sponsor %s enrolled %d} ", id, stringOrNil(e.SponsorUserID), e.EnrolledAt)
	}
	return b.String()
}

func TestParitySnapshot_SortsObjectKeysAndKeepsArrayOrder(t *testing.T) {
	a := `{"arena":{"index":{"u2":1,"u1":0},"free_list":[3,2]},"slots":{"1":[null,2],"0":[1,null]},"holding_tank":[1],"spillover":"x"}`
	b := `{"slots":{"0":[1,null],"1":[null,2]},"arena":{"free_list":[3,2],"index":{"u1":0,"u2":1}},"holding_tank":[],"spillover":"y"}`
	reordered := `{"arena":{"index":{"u1":0,"u2":1},"free_list":[2,3]},"slots":{"0":[1,null],"1":[null,2]}}`

	ca, err := paritySnapshot(json.RawMessage(a))
	if err != nil {
		t.Fatal(err)
	}
	cb, err := paritySnapshot(json.RawMessage(b))
	if err != nil {
		t.Fatal(err)
	}
	cr, err := paritySnapshot(json.RawMessage(reordered))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(ca, cb) {
		t.Errorf("paritySnapshot gave different bytes for inputs that differ only in key order and excluded fields:\n%s\n%s", ca, cb)
	}
	if bytes.Equal(ca, cr) {
		t.Errorf("a reordered free_list compared equal: %s", cr)
	}
}

func TestParityHarness_RunsWritesOnBothWorkers(t *testing.T) {
	oracle, subject, sent := startParityWorkers(t)
	p := newParityPair(treeTypeMatrix, 2, oracle, subject, "parity-harness")
	p.start(t)
	defer p.drop(t)
	root, u2, u3, u4 := p.root, testUserUUID(2), testUserUUID(3), testUserUUID(4)

	ops := []parityOp{
		{kind: parityPlace, user: u2, parent: root, position: intPtr(0), sponsor: root, enrolledAt: 1},
		{kind: parityPlace, user: u3, parent: root, position: intPtr(1), sponsor: root, enrolledAt: 2},
		{kind: paritySpill, user: u4, sponsor: root, enrolledAt: 3},
		{kind: parityRemove, user: u2, mode: RemovalHoldingTank},
	}
	for i, op := range ops {
		at := fmt.Sprintf("op %d (%s)", i, op)
		if code := p.step(t, op, at); code != "" {
			t.Fatalf("%s: refused with %s", at, code)
		}
		p.compare(t, at)
	}
	if len(p.tank) == 0 {
		t.Fatal("the holding-tank removal left the subject's tank empty")
	}

	at := "remove the root"
	if code := p.step(t, parityOp{kind: parityRemove, user: root, mode: RemovalHoldingTank}, at); code != policyCodeCannotRemoveRoot {
		t.Fatalf("%s: refusal code = %q, want %q", at, code, policyCodeCannotRemoveRoot)
	}
	p.compare(t, at+", after the oracle rebuild")

	want := map[string]int{"add_root": 2, "add_node_at": 4, "add_node": 2, "remove_node": 3}
	for op, n := range want {
		if sent.ops[op] != n {
			t.Errorf("the oracle was sent %s %d times, want %d (all ops: %v)", op, sent.ops[op], n, sent.ops)
		}
	}
}

func TestParityHarness_EachComparisonSeesADifference(t *testing.T) {
	oracle, subject, _ := startParityWorkers(t)
	p := newParityPair(treeTypeMatrix, 2, oracle, subject, "parity-harness-diff")
	p.start(t)
	defer p.drop(t)
	root, u2, u3, u4 := p.root, testUserUUID(2), testUserUUID(3), testUserUUID(4)

	for i, op := range []parityOp{
		{kind: parityPlace, user: u2, parent: root, position: intPtr(0), sponsor: root, enrolledAt: 1},
		{kind: parityPlace, user: u3, parent: u2, position: intPtr(0), sponsor: root, enrolledAt: 2},
		{kind: parityRemove, user: u2, mode: RemovalHoldingTank},
	} {
		if code := p.step(t, op, fmt.Sprintf("op %d", i)); code != "" {
			t.Fatalf("op %d (%s): refused with %s", i, op, code)
		}
	}
	requireDifference(t, p, "")

	if len(p.tank) == 0 {
		t.Fatal("the holding-tank removal left the subject's tank empty")
	}
	full := maps.Clone(p.tank)
	delete(p.tank, slices.Sorted(maps.Keys(p.tank))[0])
	requireDifference(t, p, "tank differs:")
	p.tank = full

	subjectOnly(t, p, NewChangeSet().Place(u4, root, intPtr(1), root, 4))
	requireDifference(t, p, "get_subtree differs: entry ")
}

func TestParityHarness_AUnilevelPairSeesATankAndASnapshotDifference(t *testing.T) {
	oracle, subject, _ := startParityWorkers(t)
	p := newParityPair(treeTypeUnilevel, 0, oracle, subject, "parity-harness-unilevel")
	p.start(t)
	defer p.drop(t)
	u2, u3 := testUserUUID(2), testUserUUID(3)

	if code := p.step(t, parityOp{kind: parityPlace, user: u2, parent: p.root, sponsor: p.root, enrolledAt: 1}, "place"); code != "" {
		t.Fatalf("place: refused with %s", code)
	}
	requireDifference(t, p, "")

	p.tank[u2] = HoldingTankEntryDTO{UserID: u2, EnrolledAt: 1}
	requireDifference(t, p, "the subject's tank holds ")
	delete(p.tank, u2)

	subjectOnly(t, p, NewChangeSet().Place(u3, p.root, nil, p.root, 2).DetachLeaf(u3))
	requireDifference(t, p, "canonical snapshots differ: first difference at byte ")
}

// subjectOnly applies cs to the subject alone.
func subjectOnly(t *testing.T, p *parityPair, cs *ChangeSet) {
	t.Helper()
	p.events++
	if _, err := p.subject.ApplyChange(context.Background(), p.structure, cs.Steps(), fmt.Sprintf("subject-only-%d", p.events)); err != nil {
		t.Fatalf("subject-only change: %v", err)
	}
}

// requireDifference fails unless firstDifference reports want, or reports nothing when want is "".
func requireDifference(t *testing.T, p *parityPair, want string) {
	t.Helper()
	_, d := p.firstDifference(t, "self-test")
	if want == "" && d != "" {
		t.Fatalf("difference = %q, want none", d)
	}
	if want != "" && !strings.Contains(d, want) {
		t.Fatalf("difference = %q, want it to contain %q", d, want)
	}
}
