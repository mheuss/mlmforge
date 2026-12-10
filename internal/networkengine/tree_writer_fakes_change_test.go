package networkengine

import (
	"context"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// CheckChange answers as ApplyChange would, and changes nothing.
func (f *fakeWriterEngine) CheckChange(_ context.Context, structure string, steps []ChangeStep) error {
	f.calls = append(f.calls, "check_change"+stepKinds(steps))
	f.checkedSteps = append(f.checkedSteps, steps)
	t, err := f.tree(structure)
	if err != nil {
		return err
	}
	if _, err := t.clone().runChange(steps); err != nil {
		return err
	}
	return f.checkErr
}

// ApplyChange applies steps whole, or refuses and changes nothing.
func (f *fakeWriterEngine) ApplyChange(_ context.Context, structure string, steps []ChangeStep, eventID string) (ApplyChangeResult, error) {
	f.appliedSteps = append(f.appliedSteps, steps)
	for _, step := range steps {
		if step.Kind != StepPlaceRoot && step.Kind != StepPlace {
			continue
		}
		if err, ok := f.failAddOnce[step.UserID]; ok {
			delete(f.failAddOnce, step.UserID)
			return ApplyChangeResult{}, err
		}
		if err, ok := f.failAdd[step.UserID]; ok {
			return ApplyChangeResult{}, err
		}
	}
	if f.applyErr != nil {
		return ApplyChangeResult{}, f.applyErr
	}
	t, err := f.tree(structure)
	if err != nil {
		return ApplyChangeResult{}, err
	}
	if strings.TrimSpace(eventID) == "" {
		return ApplyChangeResult{}, fakeEngineError("INVALID_PARAMS", "apply_change got event_id %q; it must be non-empty", eventID)
	}
	// One add checks everything before it writes, so it needs no copy to fall back on.
	if len(steps) == 1 && (steps[0].Kind == StepPlace || steps[0].Kind == StepPlaceRoot) {
		return t.runChange(steps)
	}
	next := t.clone()
	result, err := next.runChange(steps)
	if err != nil {
		return ApplyChangeResult{}, err
	}
	*t = *next
	return result, nil
}

// stepKinds lists the kinds of steps, each after a space.
func stepKinds(steps []ChangeStep) string {
	var b strings.Builder
	for _, step := range steps {
		b.WriteString(" " + step.Kind)
	}
	return b.String()
}

// clone returns a copy of the tree that shares no map or list with it.
func (t *fakeEngineTree) clone() *fakeEngineTree {
	c := *t
	c.nodes, c.kids, c.tank = maps.Clone(t.nodes), maps.Clone(t.kids), slices.Clone(t.tank)
	c.sponsored = make(map[string][]string, len(t.sponsored))
	for id, list := range t.sponsored {
		c.sponsored[id] = slices.Clone(list)
	}
	return &c
}

// changeRun is one change set part way through.
type changeRun struct {
	t *fakeEngineTree
	// before holds each node a step changed, as the change set found it.
	before map[string]EnginePosition
	// subjects are the users a step placed or moved.
	subjects map[string]bool
	// touched holds each user a step placed, moved, re-sponsored or orphaned,
	// with the last such step.
	touched map[string]int
	// lost holds each user left with no sponsor, with the step that did it.
	lost   map[string]int
	result ApplyChangeResult
}

// runChange runs steps on t. A refusal leaves t part way through.
func (t *fakeEngineTree) runChange(steps []ChangeStep) (ApplyChangeResult, error) {
	r := &changeRun{t: t, before: map[string]EnginePosition{}, subjects: map[string]bool{}, touched: map[string]int{},
		lost:   map[string]int{},
		result: ApplyChangeResult{Tombstoned: []string{}, Moved: []MovedNode{}, DetachedSubtrees: []DetachedSubtree{}}}
	for i, step := range steps {
		parsed, err := canonicalStep(step)
		if err != nil {
			return ApplyChangeResult{}, err
		}
		if err := r.run(i, parsed); err != nil {
			return ApplyChangeResult{}, fakeEngineError(engineCodeChangeStepRefused, "step %d (%s) refused: %s", i, step.Kind, err)
		}
	}
	r.recomputeDepths()
	if err := r.finalChecks(); err != nil {
		return ApplyChangeResult{}, err
	}
	r.reportMoved()
	return r.result, nil
}

// canonicalStep returns step with its IDs in canonical form, or refuses a step
// whose IDs or position the worker cannot parse.
func canonicalStep(step ChangeStep) (ChangeStep, error) {
	var err error
	if step.UserID, err = parseRequestUUID("user_id", step.UserID); err != nil {
		return step, fakeEngineError("INVALID_PARAMS", "%s", err)
	}
	for _, id := range []**string{&step.ParentID, &step.SponsorID} {
		if *id == nil {
			continue
		}
		canonical, err := parseRequestUUID("id", **id)
		if err != nil {
			return step, fakeEngineError("INVALID_PARAMS", "%s", err)
		}
		*id = &canonical
	}
	if step.Position != nil && (*step.Position < 0 || *step.Position > math.MaxUint8) {
		return step, fakeEngineError("INVALID_PARAMS", "position %d is not a u8", *step.Position)
	}
	return step, nil
}

// stepRefusal is the rule one step broke.
func stepRefusal(rule, format string, args ...any) error {
	return fmt.Errorf("%s: %s", rule, fmt.Sprintf(format, args...))
}

func (r *changeRun) run(i int, step ChangeStep) error {
	switch step.Kind {
	case StepPlaceRoot:
		return r.placeRoot(i, step)
	case StepPlace:
		return r.place(i, step)
	case StepMove:
		return r.move(i, step)
	case StepDetachLeaf, StepDetachNode, StepDetachSubtree:
		return r.detach(i, step)
	case StepSetSponsor:
		return r.setSponsor(i, step)
	}
	panic("fakeWriterEngine has no rule for step kind " + step.Kind)
}

// checkNewUser refuses a user the tree cannot take.
func (r *changeRun) checkNewUser(user string) error {
	if user == nilUserID {
		return stepRefusal("NIL_USER_ID", "user id is the nil UUID")
	}
	if _, held := r.t.nodes[user]; held {
		return stepRefusal("USER_ALREADY_EXISTS", "user %s already exists in tree", user)
	}
	if slices.Contains(r.result.Tombstoned, user) {
		return stepRefusal("DETACHED_USER_CANNOT_BE_PLACED", "cannot place user %s, which an earlier step of this change set detached", user)
	}
	if r.t.tanked(user) {
		return stepRefusal("USER_IN_HOLDING_TANK", "user %s is in the holding tank", user)
	}
	return nil
}

// checkPlaced refuses a user the tree does not hold.
func (r *changeRun) checkPlaced(user string) error {
	if _, held := r.t.nodes[user]; !held {
		return stepRefusal(engineCodeUserNotFound, "user %s not found in tree", user)
	}
	return nil
}

// checkSponsor refuses a sponsor the tree does not hold.
func (r *changeRun) checkSponsor(sponsor string) error {
	if _, held := r.t.nodes[sponsor]; !held {
		return stepRefusal("SPONSOR_NOT_FOUND", "sponsor %s not found in tree", sponsor)
	}
	return nil
}

// checkSlot refuses a slot under parent the tree type does not have or that is taken.
func (r *changeRun) checkSlot(parent string, position *int) error {
	if r.t.treeType == treeTypeUnilevel {
		if position != nil {
			return stepRefusal("POSITION_NOT_ALLOWED", "position %d under %s", *position, parent)
		}
		return nil
	}
	width := 2
	if r.t.treeType == treeTypeMatrix {
		width = r.t.width
	}
	switch {
	case position == nil:
		return stepRefusal("POSITION_REQUIRED", "no position under %s", parent)
	case *position >= width:
		return stepRefusal("INVALID_POSITION", "position %d out of range for user %s (width %d)", *position, parent, width)
	case r.t.slotTaken(parent, *position):
		return stepRefusal("POSITION_OCCUPIED", "position %d already occupied for user %s", *position, parent)
	}
	return nil
}

func (r *changeRun) placeRoot(i int, step ChangeStep) error {
	if step.UserID == nilUserID {
		return stepRefusal("NIL_USER_ID", "user id is the nil UUID")
	}
	if r.t.root != "" {
		return stepRefusal("ROOT_ALREADY_EXISTS", "tree already has a root node")
	}
	if err := r.checkNewUser(step.UserID); err != nil {
		return err
	}
	r.t.root = step.UserID
	r.t.setNode(step.UserID, EnginePosition{UserID: step.UserID, EnrolledAt: *step.EnrolledAt})
	r.subjects[step.UserID], r.touched[step.UserID] = true, i
	delete(r.lost, step.UserID)
	return nil
}

func (r *changeRun) place(i int, step ChangeStep) error {
	parent, sponsor := *step.ParentID, *step.SponsorID
	if err := r.checkNewUser(step.UserID); err != nil {
		return err
	}
	if err := r.checkPlaced(parent); err != nil {
		return err
	}
	if err := r.checkSponsor(sponsor); err != nil {
		return err
	}
	if err := r.checkSlot(parent, step.Position); err != nil {
		return err
	}
	r.t.setNode(step.UserID, EnginePosition{UserID: step.UserID, ParentUserID: &parent, SponsorUserID: &sponsor,
		Position: r.slot(parent, step.Position), Depth: r.t.nodes[parent].Depth + 1, EnrolledAt: *step.EnrolledAt})
	r.t.sponsored[sponsor] = append(r.t.sponsored[sponsor], step.UserID)
	r.subjects[step.UserID], r.touched[step.UserID] = true, i
	delete(r.lost, step.UserID)
	return nil
}

// slot returns the position a node takes under parent.
func (r *changeRun) slot(parent string, position *int) int {
	if position == nil {
		return r.t.childCount(parent)
	}
	return *position
}

// record keeps userID's node as the change set found it.
func (r *changeRun) record(userID string) {
	if _, kept := r.before[userID]; !kept {
		r.before[userID] = r.t.nodes[userID]
	}
}

// unlink takes userID out of its parent's children.
func (r *changeRun) unlink(userID string) {
	r.record(userID)
	r.t.closeSiblingGap(userID)
	node := r.t.nodes[userID]
	node.ParentUserID = nil
	r.t.setNode(userID, node)
}

func (r *changeRun) move(i int, step ChangeStep) error {
	parent := *step.ParentID
	for _, user := range []string{step.UserID, parent} {
		if err := r.checkPlaced(user); err != nil {
			return err
		}
	}
	if r.t.root == step.UserID {
		return stepRefusal("ROOT_CANNOT_MOVE", "user %s is the root", step.UserID)
	}
	for at := &parent; at != nil; at = r.t.nodes[*at].ParentUserID {
		if *at == step.UserID {
			return stepRefusal("TARGET_INSIDE_OWN_SUBTREE", "user %s is above %s", step.UserID, parent)
		}
	}
	r.unlink(step.UserID)
	if err := r.checkSlot(parent, step.Position); err != nil {
		return err
	}
	slot := r.slot(parent, step.Position)
	r.t.setSlot(step.UserID, parent, slot)
	r.subjects[step.UserID], r.touched[step.UserID] = true, i
	return nil
}

func (r *changeRun) detach(i int, step ChangeStep) error {
	if err := r.checkPlaced(step.UserID); err != nil {
		return err
	}
	if r.t.root == step.UserID {
		return stepRefusal("ROOT_CANNOT_DETACH", "user %s is the root", step.UserID)
	}
	children := r.t.childrenBySlot(step.UserID)
	leaving := []string{step.UserID}
	switch step.Kind {
	case StepDetachLeaf:
		if len(children) > 0 {
			return stepRefusal("HAS_CHILDREN", "user %s has %d children", step.UserID, len(children))
		}
	case StepDetachNode:
		for _, child := range children {
			r.unlink(child)
			r.touched[child] = i
		}
	case StepDetachSubtree:
		leaving = append(r.t.descendants(step.UserID), step.UserID)
		sub := DetachedSubtree{StepIndex: i, ToTank: *step.ToTank}
		for _, user := range leaving {
			node := r.t.nodes[user]
			sub.Members = append(sub.Members, DetachedMember{UserID: user, SponsorID: copyPointer(node.SponsorUserID),
				EnrolledAt: node.EnrolledAt})
		}
		r.result.DetachedSubtrees = append(r.result.DetachedSubtrees, sub)
	}
	r.unlink(step.UserID)
	for _, user := range leaving {
		r.tombstone(i, user)
	}
	return nil
}

// tombstone removes user, whose parent link is already handled.
func (r *changeRun) tombstone(i int, user string) {
	if sponsor := r.t.nodes[user].SponsorUserID; sponsor != nil {
		r.t.dropRecruit(*sponsor, user)
	}
	for _, recruit := range r.t.sponsored[user] {
		r.record(recruit)
		node := r.t.nodes[recruit]
		node.SponsorUserID = nil
		r.t.setNode(recruit, node)
		r.touched[recruit] = i
		if _, known := r.lost[recruit]; !known {
			r.lost[recruit] = i
		}
	}
	delete(r.t.sponsored, user)
	r.t.deleteNode(user)
	delete(r.touched, user)
	delete(r.lost, user)
	delete(r.subjects, user)
	r.result.Tombstoned = append(r.result.Tombstoned, user)
}

func (r *changeRun) setSponsor(i int, step ChangeStep) error {
	user, sponsor := step.UserID, *step.SponsorID
	if err := r.checkPlaced(user); err != nil {
		return err
	}
	if err := r.checkSponsor(sponsor); err != nil {
		return err
	}
	if user == sponsor {
		return stepRefusal("SPONSOR_IS_SELF", "user %s", user)
	}
	if r.t.root == user {
		return stepRefusal("ROOT_CANNOT_TAKE_SPONSOR", "user %s is the root", user)
	}
	for at := &sponsor; at != nil; at = r.t.nodes[*at].SponsorUserID {
		if *at == user {
			return stepRefusal("SPONSOR_CYCLE_WOULD_FORM", "sponsor %s of user %s", sponsor, user)
		}
	}
	r.record(user)
	node := r.t.nodes[user]
	if node.SponsorUserID != nil {
		r.t.dropRecruit(*node.SponsorUserID, user)
	}
	node.SponsorUserID = &sponsor
	r.t.setNode(user, node)
	r.t.sponsored[sponsor] = append(r.t.sponsored[sponsor], user)
	r.touched[user] = i
	delete(r.lost, user)
	return nil
}

// recomputeDepths sets the depth of every placed or moved node and of its descendants.
func (r *changeRun) recomputeDepths() {
	for user := range r.subjects {
		hops := uint32(0)
		at := user
		for r.t.nodes[at].ParentUserID != nil {
			at = *r.t.nodes[at].ParentUserID
			hops++
		}
		if at != r.t.root {
			continue
		}
		if r.t.childCount(user) == 0 {
			r.setDepth(user, hops)
			continue
		}
		for _, id := range append([]string{user}, r.t.descendants(user)...) {
			depth := hops
			if id != user {
				depth = r.t.nodes[*r.t.nodes[id].ParentUserID].Depth + 1
			}
			r.setDepth(id, depth)
		}
	}
}

func (r *changeRun) setDepth(user string, depth uint32) {
	if node := r.t.nodes[user]; node.Depth != depth {
		r.record(user)
		node.Depth = depth
		r.t.setNode(user, node)
	}
}

// finalChecks refuses a state that leaves a touched user with no parent or no sponsor.
func (r *changeRun) finalChecks() error {
	var orphans, sponsorless []string
	for user := range r.touched {
		if user == r.t.root {
			continue
		}
		if r.t.nodes[user].ParentUserID == nil {
			orphans = append(orphans, user)
		}
		if r.t.nodes[user].SponsorUserID == nil {
			sponsorless = append(sponsorless, user)
		}
	}
	if len(orphans) > 0 {
		slices.Sort(orphans)
		return fakeEngineError(engineCodeChangeFinalStateRefused, "the final state fails the orphan check for users [%s]",
			strings.Join(orphans, ", "))
	}
	if len(sponsorless) == 0 {
		return nil
	}
	user := slices.Min(sponsorless)
	step := r.touched[user]
	if at, ok := r.lost[user]; ok {
		step = at
	}
	return fakeEngineError(engineCodeSponsorlessNonRoot, "user %s is left with no live sponsor after step %d", user, step)
}

// reportMoved lists each live non-root node a step placed or moved, or whose parent or depth changed.
func (r *changeRun) reportMoved() {
	changed := maps.Clone(r.subjects)
	for user, was := range r.before {
		now, live := r.t.nodes[user]
		if !live {
			continue
		}
		if now.Depth != was.Depth || (now.ParentUserID == nil) != (was.ParentUserID == nil) ||
			now.ParentUserID != nil && *now.ParentUserID != *was.ParentUserID {
			changed[user] = true
		}
	}
	for _, user := range slices.Sorted(maps.Keys(changed)) {
		node := r.t.nodes[user]
		if node.ParentUserID == nil {
			continue
		}
		m := MovedNode{UserID: user, ParentID: *node.ParentUserID, Depth: node.Depth}
		if r.t.treeType != treeTypeUnilevel {
			m.Position = &node.Position
		}
		r.result.Moved = append(r.result.Moved, m)
	}
}

// requireStepRefusal requires err to carry the engine's refusal of a step for rule.
func requireStepRefusal(t *testing.T, err error, rule string) {
	t.Helper()
	var refusal *EngineError
	require.ErrorAs(t, err, &refusal)
	require.Equal(t, engineCodeChangeStepRefused, refusal.Code)
	require.Contains(t, refusal.Message, ") refused: "+rule+": ")
}

// placedUsers returns the user each applied place step named, in order.
func placedUsers(engine *fakeWriterEngine) []string {
	var out []string
	for _, steps := range engine.appliedSteps {
		for _, step := range steps {
			if step.Kind == StepPlace {
				out = append(out, step.UserID)
			}
		}
	}
	return out
}
