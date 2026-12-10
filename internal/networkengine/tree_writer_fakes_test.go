package networkengine

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeTime is the enrollment and removal time the writer tests use.
var writeTime = time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)

// Identifiers the writer unit tests share.
var (
	writerTree          = testTreeUUID(1)
	writerRoot          = testUserUUID(1)
	writerChild         = testUserUUID(2)
	writerOther         = testUserUUID(3)
	writerRemoved       = testUserUUID(4)
	writerAbsentSponsor = testUserUUID(9)
)

// fakeWriterEngine stands in for the engine in writer tests.
type fakeWriterEngine struct {
	trees    map[string]*fakeEngineTree
	checkErr error
	checks   []Mutation
	// calls logs the requests made, in order.
	calls []string
	// placements holds each placement call, in the form of its check.
	placements []Mutation
	// checkedSteps and appliedSteps hold the steps of each change set checked
	// and applied, in order.
	checkedSteps [][]ChangeStep
	appliedSteps [][]ChangeStep
	// applyErr is what every ApplyChange returns.
	applyErr error
	// failAdd fails every add of the keyed user.
	failAdd map[string]error
	// downlineErr is what every GetDownline returns.
	downlineErr error
	// downlineErrOnce is what the next GetDownline returns, once.
	downlineErrOnce error
	// positionErr is what every GetPosition returns.
	positionErr error
	// failAddOnce fails the keyed user's next add, then forgets it.
	failAddOnce map[string]error
	// takeErr is what every TakeSnapshot returns.
	takeErr error
	// retypeBeforeTake, when set, makes TakeSnapshot drop the structure and
	// create it again as this type before reading it.
	retypeBeforeTake string
	// restoreErr is what every RestoreSnapshot returns.
	restoreErr error
	// dropErr is what every DropStructure returns.
	dropErr error
	// dropReportsAbsent makes DropStructure report no structure, as if another
	// call had dropped it first.
	dropReportsAbsent bool
}

const (
	engineCodeUserNotFound      = "USER_NOT_FOUND"
	engineCodeUserAlreadyExists = "USER_ALREADY_EXISTS"
	engineCodeRootAlreadyExists = "ROOT_ALREADY_EXISTS"
)

type fakeEngineTree struct {
	treeType string
	width    int
	root     string
	nodes    map[string]EnginePosition
	// kids counts each parent's children, and holds no parent with none.
	kids map[string]int
	// sponsored lists each sponsor's recruits in the order they were attached.
	sponsored map[string][]string
	tank      []HoldingTankEntryDTO
}

// tanked reports whether userID waits in the holding tank.
func (t *fakeEngineTree) tanked(userID string) bool {
	return slices.ContainsFunc(t.tank, func(e HoldingTankEntryDTO) bool { return e.UserID == userID })
}

// checkRoot refuses a root this tree cannot take.
func (t *fakeEngineTree) checkRoot(userID string) error {
	if userID == nilUserID {
		return fakeEngineError("NIL_USER_ID", "user id is the nil UUID")
	}
	if t.root != "" {
		return fakeEngineError(engineCodeRootAlreadyExists, "tree already has a root node")
	}
	if _, ok := t.nodes[userID]; ok {
		return fakeEngineError(engineCodeUserAlreadyExists, "user %s already exists in tree", userID)
	}
	if t.tanked(userID) {
		return fakeEngineError("USER_IN_HOLDING_TANK", "user %s is in the holding tank", userID)
	}
	return nil
}

// checkMatrixAddNode refuses a matrix add_node this tree cannot take.
func (t *fakeEngineTree) checkMatrixAddNode(userID, sponsorID string) error {
	if userID == nilUserID {
		return fakeEngineError("NIL_USER_ID", "user id is the nil UUID")
	}
	if t.root == "" {
		return fakeEngineError("TREE_EMPTY", "tree has no root node")
	}
	if _, ok := t.nodes[userID]; ok {
		return fakeEngineError(engineCodeUserAlreadyExists, "user %s already exists in tree", userID)
	}
	if t.tanked(userID) {
		return fakeEngineError("USER_IN_HOLDING_TANK", "user %s is in the holding tank", userID)
	}
	if _, ok := t.nodes[sponsorID]; !ok {
		return fakeEngineError("SPONSOR_NOT_FOUND", "sponsor %s not found in tree", sponsorID)
	}
	return nil
}

// checkPlacement refuses a placement this tree cannot take.
func (t *fakeEngineTree) checkPlacement(op, userID, parentID, sponsorID string, position int, hasPosition bool) error {
	binary := op == "add_node" && t.treeType == treeTypeBinary
	at := op == "add_node_at"
	switch {
	case at && t.treeType != treeTypeMatrix:
		return fakeEngineError("INVALID_PARAMS", "add_node_at is only supported for matrix trees")
	case op == "add_node" && t.treeType == treeTypeUnilevel && hasPosition:
		return fakeEngineError("INVALID_PARAMS", "unilevel add_node carries position %d; unilevel trees have no slots", position)
	case binary && (!hasPosition || position < 0):
		return fakeEngineError("MISSING_PARAM", "missing position (required for binary)")
	case userID == nilUserID:
		return fakeEngineError("NIL_USER_ID", "user id is the nil UUID")
	case at && t.root == "":
		return fakeEngineError("TREE_EMPTY", "tree has no root node")
	case at && position >= t.width:
		return fakeEngineError("INVALID_POSITION", "position %d out of range for user %s (width %d)",
			position, parentID, t.width)
	case binary && position > 1:
		return fakeEngineError("INVALID_POSITION", "position %d out of range for user %s (width 2)",
			position, parentID)
	}
	if _, ok := t.nodes[userID]; ok {
		return fakeEngineError(engineCodeUserAlreadyExists, "user %s already exists in tree", userID)
	}
	if t.tanked(userID) {
		return fakeEngineError("USER_IN_HOLDING_TANK", "user %s is in the holding tank", userID)
	}
	if _, ok := t.nodes[parentID]; !ok {
		return fakeEngineError(engineCodeUserNotFound, "user %s not found in tree", parentID)
	}
	if _, ok := t.nodes[sponsorID]; !ok {
		return fakeEngineError("SPONSOR_NOT_FOUND", "sponsor %s not found in tree", sponsorID)
	}
	if (binary || at) && t.slotTaken(parentID, position) {
		return fakeEngineError("POSITION_OCCUPIED", "position %d already occupied for user %s", position, parentID)
	}
	return nil
}

// nilUserID is the canonical spelling of the nil UUID.
const nilUserID = "00000000-0000-0000-0000-000000000000"

// parseRequestUUID refuses a request ID field that is not a UUID, or returns its
// canonical lowercase hyphenated spelling.
func parseRequestUUID(field, value string) (string, error) {
	s := value
	switch {
	case len(s) == 45 && strings.HasPrefix(s, "urn:uuid:"):
		s = s[9:]
	case len(s) == 38 && s[0] == '{' && s[37] == '}':
		s = s[1:37]
	}
	if len(s) == 36 {
		if s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
			return "", fakeEngineError("INVALID_UUID", "invalid %s: %q is not a UUID", field, value)
		}
		s = s[:8] + s[9:13] + s[14:18] + s[19:23] + s[24:]
	}
	if len(s) != 32 || strings.IndexFunc(s, func(r rune) bool {
		return !strings.ContainsRune("0123456789abcdefABCDEF", r)
	}) >= 0 {
		return "", fakeEngineError("INVALID_UUID", "invalid %s: %q is not a UUID", field, value)
	}
	s = strings.ToLower(s)
	return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:], nil
}

// checkAddNodeAtPosition refuses an add_node_at position below 0 or above a u8.
func checkAddNodeAtPosition(position int) error {
	switch {
	case position < 0:
		return fakeEngineError("MISSING_PARAM", "missing position (required for add_node_at)")
	case position > math.MaxUint8:
		return fakeEngineError("INVALID_PARAMS", "position %d exceeds u8 limit", position)
	}
	return nil
}

func (t *fakeEngineTree) slotTaken(parentID string, position int) bool {
	for _, node := range t.nodes {
		if node.ParentUserID != nil && *node.ParentUserID == parentID && node.Position == position {
			return true
		}
	}
	return false
}

// checkRemoval refuses a unilevel or binary removal this tree cannot make.
func (t *fakeEngineTree) checkRemoval(userID string) error {
	if _, ok := t.nodes[userID]; !ok {
		return fakeEngineError(engineCodeUserNotFound, "user %s not found in tree", userID)
	}
	if t.root == userID {
		return fakeEngineError("CANNOT_REMOVE_ROOT", "cannot remove root node")
	}
	if n := t.childCount(userID); n > 0 {
		return fakeEngineError("HAS_CHILDREN", "cannot remove user %s: has %d children (must remove children first)", userID, n)
	}
	return t.checkSponsorless(userID)
}

// checkMatrixRemoval refuses a matrix removal this tree cannot make in mode.
func (t *fakeEngineTree) checkMatrixRemoval(userID string, mode PruningMode) error {
	if _, ok := t.nodes[userID]; !ok {
		return fakeEngineError(engineCodeUserNotFound, "user %s not found in tree", userID)
	}
	if t.root == userID {
		return fakeEngineError("CANNOT_REMOVE_ROOT", "cannot remove root node")
	}
	if err := t.checkSponsorsSurvive(t.removalSet(userID, mode)); err != nil {
		return err
	}
	if t.childCount(userID) > 0 &&
		(t.treeType != treeTypeMatrix || (mode != PruningHoldingTank && mode != PruningPromoteEarliest)) {
		return fmt.Errorf("fakeWriterEngine does not model a %s removal of %s, which has children, from a %s tree",
			mode, userID, t.treeType)
	}
	return nil
}

// removalSet returns userID, followed in holding_tank mode on a matrix by
// every node below it, breadth first.
func (t *fakeEngineTree) removalSet(userID string, mode PruningMode) []string {
	if t.treeType == treeTypeMatrix && mode == PruningHoldingTank {
		return append([]string{userID}, t.descendants(userID)...)
	}
	return []string{userID}
}

// childrenBySlot returns userID's children in slot order.
func (t *fakeEngineTree) childrenBySlot(userID string) []string {
	var kids []string
	for id, node := range t.nodes {
		if node.ParentUserID != nil && *node.ParentUserID == userID {
			kids = append(kids, id)
		}
	}
	slices.SortFunc(kids, t.compareSlots)
	return kids
}

// compareSlots orders two of the tree's users by position, then by user ID.
func (t *fakeEngineTree) compareSlots(a, b string) int {
	return cmp.Or(cmp.Compare(t.nodes[a].Position, t.nodes[b].Position), cmp.Compare(a, b))
}

// descendants returns every node placed below userID, breadth first in slot order.
func (t *fakeEngineTree) descendants(userID string) []string {
	var found []string
	queue := t.childrenBySlot(userID)
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		found = append(found, id)
		queue = append(queue, t.childrenBySlot(id)...)
	}
	return found
}

// survivingSponsor returns the nearest sponsor up userID's chain that is not
// in removed, or "" when the chain ends first.
func (t *fakeEngineTree) survivingSponsor(userID string, removed map[string]bool) string {
	sponsor := t.nodes[userID].SponsorUserID
	for sponsor != nil && removed[*sponsor] {
		sponsor = t.nodes[*sponsor].SponsorUserID
	}
	if sponsor == nil {
		return ""
	}
	return *sponsor
}

// checkSponsorsSurvive refuses the removal of set when a member has a recruit
// outside set and no surviving sponsor. It names the first such member.
func (t *fakeEngineTree) checkSponsorsSurvive(set []string) error {
	removed := make(map[string]bool, len(set))
	for _, id := range set {
		removed[id] = true
	}
	for _, id := range set {
		outlive := 0
		for _, recruit := range t.sponsored[id] {
			if !removed[recruit] {
				outlive++
			}
		}
		if outlive > 0 && t.survivingSponsor(id, removed) == "" {
			return sponsorlessError(id, outlive)
		}
	}
	return nil
}

// tankSubtree moves userID and every node below it into the holding tank, and
// returns what the removal changed.
func (t *fakeEngineTree) tankSubtree(userID string) *MatrixRemovalResult {
	set := t.removalSet(userID, PruningHoldingTank)
	removed := make(map[string]bool, len(set))
	for _, id := range set {
		removed[id] = true
	}
	responsored := []Responsored{}
	for _, id := range set {
		target := t.survivingSponsor(id, removed)
		for _, recruit := range t.sponsored[id] {
			if removed[recruit] {
				continue
			}
			pos := t.nodes[recruit]
			newSponsor := target
			pos.SponsorUserID = &newSponsor
			t.setNode(recruit, pos)
			t.sponsored[target] = append(t.sponsored[target], recruit)
			responsored = append(responsored, Responsored{UserID: recruit, NewSponsorID: target})
		}
	}
	moved := append(slices.Clone(set[1:]), userID)
	for _, id := range moved {
		node := t.nodes[id]
		entry := HoldingTankEntryDTO{UserID: id, EnrolledAt: node.EnrolledAt}
		if node.SponsorUserID != nil {
			sponsor := *node.SponsorUserID
			entry.SponsorUserID = &sponsor
		}
		t.tank = append(t.tank, entry)
	}
	for _, id := range set {
		if sponsor := t.nodes[id].SponsorUserID; sponsor != nil && !removed[*sponsor] {
			t.dropRecruit(*sponsor, id)
		}
		delete(t.sponsored, id)
		t.deleteNode(id)
	}
	return &MatrixRemovalResult{Removed: userID, Repositioned: []string{}, MovedToTank: moved,
		Relocated: []Relocation{}, Responsored: responsored}
}

// setSlot places userID at slot under parentID.
func (t *fakeEngineTree) setSlot(userID, parentID string, slot int) {
	node := t.nodes[userID]
	parent := parentID
	node.ParentUserID, node.Position = &parent, slot
	t.setNode(userID, node)
}

// freeSlot returns the first empty slot in start's subtree, breadth first and
// left to right.
func (t *fakeEngineTree) freeSlot(start string) (string, int) {
	queue := []string{start}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		kids := t.childrenBySlot(id)
		taken := make(map[int]bool, len(kids))
		for _, kid := range kids {
			taken[t.nodes[kid].Position] = true
		}
		for slot := range t.width {
			if !taken[slot] {
				return id, slot
			}
		}
		queue = append(queue, kids...)
	}
	panic(fmt.Sprintf("fakeWriterEngine found no empty slot below %s at width %d", start, t.width))
}

// recomputeDepths sets the depth of start and every node below it.
func (t *fakeEngineTree) recomputeDepths(start string) {
	node := t.nodes[start]
	node.Depth = t.nodes[*node.ParentUserID].Depth + 1
	t.setNode(start, node)
	for _, id := range t.descendants(start) {
		child := t.nodes[id]
		child.Depth = t.nodes[*child.ParentUserID].Depth + 1
		t.setNode(id, child)
	}
}

// relocations lists start and each node below it whose parent, slot or depth
// differs from before, breadth first in slot order.
func (t *fakeEngineTree) relocations(start string, before map[string]EnginePosition) []Relocation {
	moved := []Relocation{}
	for _, id := range append([]string{start}, t.descendants(start)...) {
		now, was := t.nodes[id], before[id]
		if *now.ParentUserID == *was.ParentUserID && now.Position == was.Position && now.Depth == was.Depth {
			continue
		}
		moved = append(moved, Relocation{UserID: id, ParentID: *now.ParentUserID, Position: now.Position,
			Depth: int(now.Depth)})
	}
	return moved
}

// promoteEarliest removes userID, which has children, and returns what the removal changed.
func (t *fakeEngineTree) promoteEarliest(userID string) *MatrixRemovalResult {
	removedNode := t.nodes[userID]
	kids := t.childrenBySlot(userID)
	promoted := kids[0]
	for _, kid := range kids[1:] {
		if t.nodes[kid].EnrolledAt < t.nodes[promoted].EnrolledAt {
			promoted = kid
		}
	}
	before := map[string]EnginePosition{}
	for _, id := range t.descendants(userID) {
		before[id] = t.nodes[id]
	}
	t.setSlot(promoted, *removedNode.ParentUserID, removedNode.Position)
	repositioned := []string{}
	for _, kid := range kids {
		if kid == promoted {
			continue
		}
		parent, slot := t.freeSlot(promoted)
		t.setSlot(kid, parent, slot)
		repositioned = append(repositioned, kid)
	}
	responsored := t.moveRecruits(userID)
	t.deleteNode(userID)
	t.recomputeDepths(promoted)
	return &MatrixRemovalResult{Removed: userID, Promoted: &promoted, Repositioned: repositioned,
		MovedToTank: []string{}, Relocated: t.relocations(promoted, before), Responsored: responsored}
}

// checkSponsorless refuses the removal of a user who has recruits and no sponsor.
func (t *fakeEngineTree) checkSponsorless(userID string) error {
	return t.sponsorlessWith(userID, len(t.sponsored[userID]))
}

// sponsorlessWith refuses the removal of a user with no sponsor whose removal
// leaves outlive of its recruits behind.
func (t *fakeEngineTree) sponsorlessWith(userID string, outlive int) error {
	if outlive > 0 && t.nodes[userID].SponsorUserID == nil {
		return sponsorlessError(userID, outlive)
	}
	return nil
}

// sponsorlessError refuses a removal that strands outlive recruits of userID.
func sponsorlessError(userID string, outlive int) error {
	return fakeEngineError("SPONSORLESS_WITH_RECRUITS",
		"cannot remove user %s: no node in its sponsor chain survives this removal. Recruits that outlive it: %d",
		userID, outlive)
}

func fakeMissingPruningMode() error {
	return fakeEngineError("MISSING_PARAM", `missing pruning_mode (must be "promote_earliest" or "holding_tank")`)
}

func (t *fakeEngineTree) childCount(userID string) int {
	return t.kids[userID]
}

// countKids returns the number of children each parent in nodes has.
func countKids(nodes map[string]EnginePosition) map[string]int {
	kids := map[string]int{}
	for _, node := range nodes {
		if node.ParentUserID != nil {
			kids[*node.ParentUserID]++
		}
	}
	return kids
}

// setNode stores pos as userID's node and keeps the child counts in step.
func (t *fakeEngineTree) setNode(userID string, pos EnginePosition) {
	t.uncount(userID)
	if pos.ParentUserID != nil {
		t.kids[*pos.ParentUserID]++
	}
	t.nodes[userID] = pos
}

// deleteNode removes userID's node and keeps the child counts in step.
func (t *fakeEngineTree) deleteNode(userID string) {
	t.uncount(userID)
	delete(t.nodes, userID)
}

// uncount takes userID's current node out of its parent's child count.
func (t *fakeEngineTree) uncount(userID string) {
	old, ok := t.nodes[userID]
	if !ok || old.ParentUserID == nil {
		return
	}
	if t.kids[*old.ParentUserID]--; t.kids[*old.ParentUserID] == 0 {
		delete(t.kids, *old.ParentUserID)
	}
}

// closeSiblingGap moves each later unilevel sibling of userID up one position.
func (t *fakeEngineTree) closeSiblingGap(userID string) {
	gone := t.nodes[userID]
	if t.treeType != treeTypeUnilevel || gone.ParentUserID == nil {
		return
	}
	for _, id := range slices.Sorted(maps.Keys(t.nodes)) {
		node := t.nodes[id]
		if node.ParentUserID != nil && *node.ParentUserID == *gone.ParentUserID && node.Position > gone.Position {
			node.Position--
			t.setNode(id, node)
		}
	}
}

// downlineCounts returns the number of nodes below each child of userID, keyed by the child's position.
func (t *fakeEngineTree) downlineCounts(userID string) map[string]int {
	slots := map[string]int{treeTypeBinary: 2, treeTypeMatrix: t.width}[t.treeType]
	counts := make(map[string]int, slots)
	for slot := range slots {
		counts[strconv.Itoa(slot)] = 0
	}
	kids := map[string][]string{}
	for id, node := range t.nodes {
		if node.ParentUserID != nil {
			kids[*node.ParentUserID] = append(kids[*node.ParentUserID], id)
		}
	}
	var below func(string) int
	below = func(id string) int {
		n := 0
		for _, kid := range kids[id] {
			n += 1 + below(kid)
		}
		return n
	}
	for _, child := range t.childrenBySlot(userID) {
		counts[strconv.Itoa(t.nodes[child].Position)] = below(child)
	}
	return counts
}

// moveRecruits takes userID off its sponsor's recruit list and moves its own
// recruits onto that sponsor, in list order.
func (t *fakeEngineTree) moveRecruits(userID string) []Responsored {
	moved := []Responsored{}
	sponsor := t.nodes[userID].SponsorUserID
	if sponsor == nil {
		delete(t.sponsored, userID)
		return moved
	}
	target := *sponsor
	t.dropRecruit(target, userID)
	for _, recruit := range t.sponsored[userID] {
		newSponsor := target
		pos := t.nodes[recruit]
		pos.SponsorUserID = &newSponsor
		t.setNode(recruit, pos)
		t.sponsored[target] = append(t.sponsored[target], recruit)
		moved = append(moved, Responsored{UserID: recruit, NewSponsorID: target})
	}
	delete(t.sponsored, userID)
	return moved
}

// dropRecruit takes userID off sponsorID's recruit list.
func (t *fakeEngineTree) dropRecruit(sponsorID, userID string) {
	list := slices.DeleteFunc(t.sponsored[sponsorID], func(id string) bool { return id == userID })
	if len(list) == 0 {
		delete(t.sponsored, sponsorID)
		return
	}
	t.sponsored[sponsorID] = list
}

var _ TreeRebuilder = (*fakeWriterEngine)(nil)

func newFakeWriterEngine() *fakeWriterEngine {
	return &fakeWriterEngine{trees: map[string]*fakeEngineTree{}, failAdd: map[string]error{}, failAddOnce: map[string]error{}}
}

func fakeEngineError(code, format string, args ...any) error {
	return &EngineError{Code: code, Message: fmt.Sprintf(format, args...)}
}

func fakeHandlerPanic() error {
	return fakeEngineError("INTERNAL_ERROR", "handler panicked unexpectedly")
}

func (f *fakeWriterEngine) tree(structure string) (*fakeEngineTree, error) {
	t, ok := f.trees[structure]
	if !ok {
		return nil, fakeEngineError("STRUCTURE_NOT_FOUND", "structure '%s' not found", structure)
	}
	return t, nil
}

func (f *fakeWriterEngine) CreateTree(_ context.Context, structure, treeType string) error {
	f.calls = append(f.calls, "create_tree "+treeType)
	if _, held := f.trees[structure]; !held && treeType == treeTypeMatrix {
		return fakeEngineError("MISSING_PARAM", "missing or invalid width (must be integer >= 2)")
	}
	return f.createTree(structure, treeType)
}

func (f *fakeWriterEngine) createTree(structure, treeType string) error {
	if _, ok := f.trees[structure]; ok {
		return fakeEngineError(engineCodeTreeExists, "tree '%s' already exists", structure)
	}
	f.trees[structure] = &fakeEngineTree{treeType: treeType, nodes: map[string]EnginePosition{}, kids: map[string]int{},
		sponsored: map[string][]string{}}
	return nil
}

func (f *fakeWriterEngine) CreateMatrixTree(_ context.Context, structure string, width int, spillover string) error {
	f.calls = append(f.calls, fmt.Sprintf("create_matrix_tree %d %s", width, spillover))
	if _, ok := f.trees[structure]; ok {
		return fakeEngineError(engineCodeTreeExists, "tree '%s' already exists", structure)
	}
	switch {
	case width < 0 || width > math.MaxUint8:
		return fakeEngineError("MISSING_PARAM", "missing or invalid width (must be integer >= 2)")
	case spillover != "breadth_first" && spillover != "depth_first":
		return fakeEngineError("INVALID_PARAMS", "unsupported spillover: %s", spillover)
	case width < 2:
		return fakeEngineError("INVALID_WIDTH", "invalid matrix width %d: must be at least 2", width)
	case spillover == "depth_first":
		return fakeEngineError("UNSUPPORTED_SPILLOVER", "spillover direction not supported")
	}
	if err := f.createTree(structure, treeTypeMatrix); err != nil {
		return err
	}
	f.trees[structure].width = width
	return nil
}

func (f *fakeWriterEngine) AddRoot(_ context.Context, structure, userID string, enrolledAt int64) error {
	if err, ok := f.failAddOnce[userID]; ok {
		delete(f.failAddOnce, userID)
		return err
	}
	if err, ok := f.failAdd[userID]; ok {
		return err
	}
	userID, err := parseRequestUUID("user_id", userID)
	if err != nil {
		return err
	}
	t, err := f.tree(structure)
	if err != nil {
		return err
	}
	if err := t.checkRoot(userID); err != nil {
		return err
	}
	t.root = userID
	t.setNode(userID, EnginePosition{UserID: userID, EnrolledAt: enrolledAt})
	return nil
}

func (f *fakeWriterEngine) place(op, structure, userID, parentID, sponsorID string, position int, hasPosition bool, enrolledAt int64) error {
	if err, ok := f.failAddOnce[userID]; ok {
		delete(f.failAddOnce, userID)
		return err
	}
	if err, ok := f.failAdd[userID]; ok {
		return err
	}
	t, userID, parentID, sponsorID, err := f.placementTree(op, structure, userID, parentID, sponsorID, position)
	if err != nil {
		return err
	}
	if op == "add_node" && t.treeType == treeTypeMatrix {
		if err := t.checkMatrixAddNode(userID, sponsorID); err != nil {
			return err
		}
		parentID, position = t.freeSlot(sponsorID)
	} else if err := t.checkPlacement(op, userID, parentID, sponsorID, position, hasPosition); err != nil {
		return err
	}
	if t.treeType == treeTypeUnilevel {
		position = t.childCount(parentID)
	}
	p, s := parentID, sponsorID
	t.setNode(userID, EnginePosition{
		UserID: userID, ParentUserID: &p, SponsorUserID: &s,
		Position: position, Depth: t.nodes[parentID].Depth + 1, EnrolledAt: enrolledAt,
	})
	t.sponsored[sponsorID] = append(t.sponsored[sponsorID], userID)
	return nil
}

// placementTree parses a placement's IDs and looks up its tree, and returns the
// tree with the IDs in their canonical spelling.
func (f *fakeWriterEngine) placementTree(op, structure, userID, parentID, sponsorID string, position int) (*fakeEngineTree, string, string, string, error) {
	var err error
	if userID, err = parseRequestUUID("user_id", userID); err != nil {
		return nil, "", "", "", err
	}
	if sponsorID, err = parseRequestUUID("sponsor_id", sponsorID); err != nil {
		return nil, "", "", "", err
	}
	if op == "add_node_at" {
		if parentID, err = parseRequestUUID("parent_id", parentID); err != nil {
			return nil, "", "", "", err
		}
		if err := checkAddNodeAtPosition(position); err != nil {
			return nil, "", "", "", err
		}
	}
	t, err := f.tree(structure)
	if err != nil {
		return nil, "", "", "", err
	}
	// A matrix add_node leaves its parent unparsed, so a malformed one is not refused here.
	if op == "add_node" && t.treeType != treeTypeMatrix {
		if parentID, err = parseRequestUUID("parent_id", parentID); err != nil {
			return nil, "", "", "", err
		}
	}
	return t, userID, parentID, sponsorID, nil
}

func (f *fakeWriterEngine) AddNode(_ context.Context, structure, userID, parentID, sponsorID string, enrolledAt int64, opts ...AddNodeOption) error {
	params := map[string]any{}
	for _, opt := range opts {
		opt(params)
	}
	position, hasPosition := params["position"].(int)
	f.placements = append(f.placements, CheckAddNode(userID, parentID, sponsorID, enrolledAt, opts...))
	return f.place("add_node", structure, userID, parentID, sponsorID, position, hasPosition, enrolledAt)
}

func (f *fakeWriterEngine) AddNodeAt(_ context.Context, structure, userID, parentID, sponsorID string, position int, enrolledAt int64) error {
	f.placements = append(f.placements, CheckAddNodeAt(userID, parentID, sponsorID, position, enrolledAt))
	return f.place("add_node_at", structure, userID, parentID, sponsorID, position, true, enrolledAt)
}

func (f *fakeWriterEngine) RemoveNode(_ context.Context, structure, userID string) ([]Responsored, error) {
	userID, err := parseRequestUUID("user_id", userID)
	if err != nil {
		return nil, err
	}
	t, err := f.tree(structure)
	if err != nil {
		return nil, err
	}
	if t.treeType == treeTypeMatrix {
		return nil, fakeMissingPruningMode()
	}
	if err := t.checkRemoval(userID); err != nil {
		return nil, err
	}
	moved := t.moveRecruits(userID)
	t.closeSiblingGap(userID)
	t.deleteNode(userID)
	return moved, nil
}

// RemoveMatrixNode removes a matrix node in mode.
func (f *fakeWriterEngine) RemoveMatrixNode(_ context.Context, structure, userID string, mode PruningMode) (*MatrixRemovalResult, error) {
	userID, err := parseRequestUUID("user_id", userID)
	if err != nil {
		return nil, err
	}
	t, err := f.tree(structure)
	if err != nil {
		return nil, err
	}
	if err := t.checkMatrixRemoval(userID, mode); err != nil {
		return nil, err
	}
	if mode == PruningHoldingTank && t.treeType == treeTypeMatrix {
		return t.tankSubtree(userID), nil
	}
	if mode == PruningPromoteEarliest && t.treeType == treeTypeMatrix && t.childCount(userID) > 0 {
		return t.promoteEarliest(userID), nil
	}
	moved := t.moveRecruits(userID)
	t.closeSiblingGap(userID)
	t.deleteNode(userID)
	result := &MatrixRemovalResult{Removed: userID, Repositioned: []string{}, MovedToTank: []string{},
		Relocated: []Relocation{}, Responsored: moved}
	if mode == PruningHoldingTank {
		result.MovedToTank = []string{userID}
	}
	return result, nil
}

func (f *fakeWriterEngine) GetPosition(_ context.Context, structure, userID string) (*EnginePosition, error) {
	if f.positionErr != nil {
		return nil, f.positionErr
	}
	userID, err := parseRequestUUID("user_id", userID)
	if err != nil {
		return nil, err
	}
	t, err := f.tree(structure)
	if err != nil {
		return nil, err
	}
	pos, ok := t.nodes[userID]
	if !ok {
		return nil, fakeEngineError(engineCodeUserNotFound, "user %s not found in tree", userID)
	}
	pos.ChildCount = t.childCount(userID)
	pos.DownlineCounts = t.downlineCounts(userID)
	return &pos, nil
}

// GetDownline returns the fake's nodes below userID, breadth first, with each
// parent's children in position order. It returns up to depth levels, or every
// level when depth is 0.
func (f *fakeWriterEngine) GetDownline(_ context.Context, structure, userID string, depth uint32) ([]EngineNode, error) {
	if err := f.downlineErrOnce; err != nil {
		f.downlineErrOnce = nil
		return nil, err
	}
	if f.downlineErr != nil {
		return nil, f.downlineErr
	}
	userID, err := parseRequestUUID("user_id", userID)
	if err != nil {
		return nil, err
	}
	t, err := f.tree(structure)
	if err != nil {
		return nil, err
	}
	if _, ok := t.nodes[userID]; !ok {
		return nil, fakeEngineError(engineCodeUserNotFound, "user %s not found in tree", userID)
	}
	// A children index avoids a scan of every node per level.
	children := map[string][]string{}
	for _, id := range slices.Sorted(maps.Keys(t.nodes)) {
		if parent := t.nodes[id].ParentUserID; parent != nil {
			children[*parent] = append(children[*parent], id)
		}
	}
	for _, kids := range children {
		slices.SortFunc(kids, t.compareSlots)
	}
	type visit struct {
		id    string
		level uint32
	}
	var out []EngineNode
	queue := []visit{{id: userID}}
	for len(queue) > 0 {
		v := queue[0]
		queue = queue[1:]
		if depth != 0 && v.level >= depth {
			continue
		}
		for _, child := range children[v.id] {
			pos := t.nodes[child]
			out = append(out, EngineNode{UserID: child, Depth: pos.Depth, EnrolledAt: pos.EnrolledAt})
			queue = append(queue, visit{id: child, level: v.level + 1})
		}
	}
	return out, nil
}

func (f *fakeWriterEngine) CheckMutation(_ context.Context, structure string, m Mutation) error {
	f.calls = append(f.calls, "check "+m.op)
	f.checks = append(f.checks, m)
	user, _ := m.params["user_id"].(string)
	if m.op == "add_node" || m.op == "add_node_at" {
		parent, _ := m.params["parent_id"].(string)
		sponsor, _ := m.params["sponsor_id"].(string)
		position, hasPosition := m.params["position"].(int)
		t, user, parent, sponsor, err := f.placementTree(m.op, structure, user, parent, sponsor, position)
		if err != nil {
			return err
		}
		if m.op == "add_node" && t.treeType == treeTypeMatrix {
			return fakeEngineError("UNSUPPORTED_OP", "check_mutation does not cover add_node on matrix trees")
		}
		if err := t.checkPlacement(m.op, user, parent, sponsor, position, hasPosition); err != nil {
			return err
		}
		return f.checkErr
	}
	user, err := parseRequestUUID("user_id", user)
	if err != nil {
		return err
	}
	t, err := f.tree(structure)
	if err != nil {
		return err
	}
	switch m.op {
	case "add_root":
		if err := t.checkRoot(user); err != nil {
			return err
		}
	case "remove_node":
		if t.treeType == treeTypeMatrix {
			mode, ok := m.params["pruning_mode"].(string)
			if !ok {
				return fakeMissingPruningMode()
			}
			if err := t.checkMatrixRemoval(user, PruningMode(mode)); err != nil {
				return err
			}
		} else if err := t.checkRemoval(user); err != nil {
			return err
		}
	}
	return f.checkErr
}

// writerEnv holds the stores one test's writes share.
type writerEnv struct {
	events    platform.EventStore
	store     *MemoryTreeStore
	snapshots *MemorySnapshotStore
	locker    *MemoryTreeLocker
}

func newWriterEnv() *writerEnv {
	return &writerEnv{
		events:    platform.NewMemoryEventStore(),
		store:     NewMemoryTreeStore(),
		snapshots: NewMemorySnapshotStore(),
		locker:    NewMemoryTreeLocker(),
	}
}

// writer builds a TreeWriter over a fresh engine.
func (e *writerEnv) writer(opts ...TreeWriterOption) (*TreeWriter, *fakeWriterEngine) {
	engine := newFakeWriterEngine()
	return NewTreeWriter(e.events, e.store, e.snapshots, engine, e.locker, opts...), engine
}

// mustAddRoot adds writerRoot as the root of writerTree through a writer.
func mustAddRoot(t *testing.T, env *writerEnv, treeType string) {
	t.Helper()
	req := AddRootRequest{
		TreeID: writerTree, UserID: writerRoot, SponsorID: writerRoot,
		TreeType: treeType, EnrolledAt: writeTime,
	}
	if treeType == treeTypeMatrix {
		width, spillover := 3, "breadth_first"
		req.MatrixWidth, req.MatrixSpillover = &width, &spillover
	}
	w, _ := env.writer()
	res, err := w.AddRoot(context.Background(), req)
	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
}

// streamEvents reads a whole stream.
func streamEvents(t *testing.T, events platform.EventStore, stream string) []platform.Event {
	t.Helper()
	got, err := events.ReadStream(context.Background(), stream, 1, 0)
	require.NoError(t, err)
	return got
}

// refusingLocker fails the test if the writer asks it for a lock.
type refusingLocker struct{ t *testing.T }

func (l refusingLocker) Lock(_ context.Context, treeID uuid.UUID) (func() error, error) {
	l.t.Errorf("Lock was called for tree %s", treeID)
	return nil, errors.New("refusingLocker: Lock was called")
}

// recordingLocker records each lock request in the engine's call log.
type recordingLocker struct {
	inner  TreeLocker
	engine *fakeWriterEngine
}

func (l recordingLocker) Lock(ctx context.Context, treeID uuid.UUID) (func() error, error) {
	l.engine.calls = append(l.engine.calls, "lock")
	return l.inner.Lock(ctx, treeID)
}

// deadlineErrLocker waits for its context to end, then returns err.
type deadlineErrLocker struct{ err error }

func (l deadlineErrLocker) Lock(ctx context.Context, _ uuid.UUID) (func() error, error) {
	<-ctx.Done()
	return nil, l.err
}

// releaseFailingLocker grants every lock and fails every release.
type releaseFailingLocker struct{ err error }

func (l releaseFailingLocker) Lock(context.Context, uuid.UUID) (func() error, error) {
	return func() error { return l.err }, nil
}

// scriptedEvents is a MemoryEventStore whose Append and ReadStream a test can
// script once its setup is done.
type scriptedEvents struct {
	*platform.MemoryEventStore
	// afterAppend runs once, after the next Append, failed or not.
	afterAppend func()
	// readAs replaces what ReadStream returns when read from readAsVersion.
	readAs        *platform.Event
	readAsVersion int64
	// readAtErr and readAtEmpty make a ReadStream from readAsVersion return
	// that error, or no events. They take precedence over readAs.
	readAtErr   error
	readAtEmpty bool
	// appendErr is what the next Append returns. commitFirst writes its events
	// to the inner store before returning it.
	appendErr   error
	commitFirst bool
	// readErr is what the first ReadStream after a scripted Append failure
	// returns.
	readErr error
	failed  bool
}

func (s *scriptedEvents) Append(ctx context.Context, stream string, expected int64, events []platform.NewEvent) error {
	if s.appendErr != nil {
		err := s.appendErr
		s.appendErr, s.failed = nil, true
		if s.commitFirst {
			if innerErr := s.MemoryEventStore.Append(ctx, stream, expected, events); innerErr != nil {
				return innerErr
			}
		}
		s.runAfterAppend()
		return err
	}
	if err := s.MemoryEventStore.Append(ctx, stream, expected, events); err != nil {
		return err
	}
	s.runAfterAppend()
	return nil
}

func (s *scriptedEvents) runAfterAppend() {
	if s.afterAppend != nil {
		hook := s.afterAppend
		s.afterAppend = nil
		hook()
	}
}

func (s *scriptedEvents) ReadStream(ctx context.Context, stream string, from, limit int64) ([]platform.Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.failed && s.readErr != nil {
		err := s.readErr
		s.readErr = nil
		return nil, err
	}
	if s.readAtErr != nil && from == s.readAsVersion {
		return nil, s.readAtErr
	}
	if s.readAtEmpty && from == s.readAsVersion {
		return nil, nil
	}
	if s.readAs != nil && from == s.readAsVersion {
		return []platform.Event{*s.readAs}, nil
	}
	return s.MemoryEventStore.ReadStream(ctx, stream, from, limit)
}

// mustPlace places user under writerRoot through a writer.
func mustPlace(t *testing.T, env *writerEnv, user string, position *int) WriteResult {
	t.Helper()
	w, _ := env.writer()
	res, err := w.Place(context.Background(), PlaceRequest{
		TreeID: writerTree, UserID: user, ParentID: writerRoot, SponsorID: writerRoot,
		Position: position, EnrolledAt: writeTime,
	})
	require.NoError(t, err)
	require.NoError(t, res.ProjectionErr)
	return res
}

// appendDirect appends one event to writerTree's stream without projecting it.
func appendDirect(t *testing.T, events platform.EventStore, eventType string, payload any) platform.Event {
	t.Helper()
	ctx := context.Background()
	stream := TreeStreamName(writerTree)
	last, err := events.ReadLastEvent(ctx, stream)
	require.NoError(t, err)
	var expected int64
	if last != nil {
		expected = last.Version
	}
	data, err := json.Marshal(payload)
	require.NoError(t, err)
	require.NoError(t, events.Append(ctx, stream, expected, []platform.NewEvent{{
		ID: uuid.NewString(), Type: eventType, Payload: data,
	}}))
	stored, err := events.ReadStream(ctx, stream, expected+1, 1)
	require.NoError(t, err)
	require.Len(t, stored, 1)
	return stored[0]
}

// orderLog records calls across wrapped stores in the order they happen.
type orderLog struct {
	mu      sync.Mutex
	entries []string
}

func (l *orderLog) add(entry string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, entry)
}

func (l *orderLog) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.entries)
}

// indexOf returns the position of the first matching entry, or -1.
func (l *orderLog) indexOf(entry string) int {
	return slices.Index(l.snapshot(), entry)
}

// waitFor reports whether the entry appeared within timeout.
func (l *orderLog) waitFor(entry string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if l.indexOf(entry) >= 0 {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

// loggingStore records each insert and each full-tree load.
type loggingStore struct {
	TreeStore
	log  *orderLog
	name string
}

func (s *loggingStore) ProjectInsert(ctx context.Context, node TreeNodeRow, eventVersion int64) error {
	s.log.add(s.name + " insert " + node.UserID)
	return s.TreeStore.ProjectInsert(ctx, node, eventVersion)
}

func (s *loggingStore) ProjectedRows(ctx context.Context, treeID string) (int64, bool, []TreeNodeRow, error) {
	s.log.add(s.name + " load")
	return s.TreeStore.ProjectedRows(ctx, treeID)
}

// loggingEvents records each append by the version it asks for.
type loggingEvents struct {
	platform.EventStore
	log *orderLog
}

func (e *loggingEvents) Append(ctx context.Context, stream string, expected int64, events []platform.NewEvent) error {
	e.log.add(fmt.Sprintf("append at %d", expected+1))
	return e.EventStore.Append(ctx, stream, expected, events)
}

// hookLocker runs before once, then asks inner for the lock.
type hookLocker struct {
	inner  TreeLocker
	before func()
}

func (l *hookLocker) Lock(ctx context.Context, treeID uuid.UUID) (func() error, error) {
	if l.before != nil {
		hook := l.before
		l.before = nil
		hook()
	}
	return l.inner.Lock(ctx, treeID)
}

// immediateErrLocker returns err without waiting.
type immediateErrLocker struct{ err error }

func (l immediateErrLocker) Lock(context.Context, uuid.UUID) (func() error, error) {
	return nil, l.err
}

func TestFakeWriterEngine_GetDownlineReturnsEveryDescendant(t *testing.T) {
	engine := newFakeWriterEngine()
	ctx := context.Background()
	require.NoError(t, engine.CreateTree(ctx, writerTree, treeTypeUnilevel))
	require.NoError(t, engine.AddRoot(ctx, writerTree, writerRoot, 1))
	require.NoError(t, engine.AddNode(ctx, writerTree, writerChild, writerRoot, writerRoot, 2))
	require.NoError(t, engine.AddNode(ctx, writerTree, writerOther, writerChild, writerChild, 3))

	got, err := engine.GetDownline(ctx, writerTree, writerRoot, 0)

	require.NoError(t, err)
	assert.Equal(t, []EngineNode{
		{UserID: writerChild, Depth: 1, EnrolledAt: 2},
		{UserID: writerOther, Depth: 2, EnrolledAt: 3},
	}, got)
}

func TestFakeWriterEngine_GetDownlineStopsAtTheDepthAsked(t *testing.T) {
	engine := newFakeWriterEngine()
	ctx := context.Background()
	require.NoError(t, engine.CreateTree(ctx, writerTree, treeTypeUnilevel))
	require.NoError(t, engine.AddRoot(ctx, writerTree, writerRoot, 1))
	require.NoError(t, engine.AddNode(ctx, writerTree, writerChild, writerRoot, writerRoot, 2))
	require.NoError(t, engine.AddNode(ctx, writerTree, writerOther, writerChild, writerChild, 3))

	got, err := engine.GetDownline(ctx, writerTree, writerRoot, 1)

	require.NoError(t, err)
	assert.Equal(t, []EngineNode{{UserID: writerChild, Depth: 1, EnrolledAt: 2}}, got)
}

func TestFakeWriterEngine_ListsRecruitsInTheOrderTheyArePlaced(t *testing.T) {
	engine := newRootedFakeEngine(t, treeTypeUnilevel)
	ctx := context.Background()
	require.NoError(t, engine.AddNode(ctx, writerTree, writerChild, writerRoot, writerRoot, 2))
	require.NoError(t, engine.AddNode(ctx, writerTree, writerOther, writerRoot, writerChild, 3))
	require.NoError(t, engine.AddNode(ctx, writerTree, writerRemoved, writerRoot, writerRoot, 4))

	assert.Equal(t, map[string][]string{
		writerRoot:  {writerChild, writerRemoved},
		writerChild: {writerOther},
	}, engine.trees[writerTree].sponsored)
}

func TestFakeWriterEngine_PlacesIntoARestoredRootOnlyTree(t *testing.T) {
	engine := newFakeWriterEngine()
	ctx := context.Background()
	data := `{"root":"` + writerRoot + `","nodes":{"` + writerRoot + `":{"user_id":"` + writerRoot +
		`","depth":0,"enrolled_at":1}}}`
	require.NoError(t, engine.RestoreSnapshot(ctx, writerTree, treeTypeUnilevel, json.RawMessage(data)))

	require.NoError(t, engine.AddNode(ctx, writerTree, writerChild, writerRoot, writerRoot, 2))

	assert.Equal(t, []string{writerChild}, engine.trees[writerTree].sponsored[writerRoot])
}

// fakeSnapshot is the fake engine's snapshot payload.
type fakeSnapshot struct {
	Width       int                       `json:"width,omitempty"`
	Root        string                    `json:"root"`
	Nodes       map[string]EnginePosition `json:"nodes"`
	Sponsored   map[string][]string       `json:"sponsored,omitempty"`
	HoldingTank []HoldingTankEntryDTO     `json:"holding_tank,omitempty"`
	Slots       json.RawMessage           `json:"slots,omitempty"`
	Spillover   string                    `json:"spillover,omitempty"`
}

// marshalFakeSnapshot encodes snap, writing holding_tank even when it is empty if withTank is set.
func marshalFakeSnapshot(snap fakeSnapshot, withTank bool) ([]byte, error) {
	if !withTank {
		return json.Marshal(snap)
	}
	tank := snap.HoldingTank
	if tank == nil {
		tank = []HoldingTankEntryDTO{}
	}
	return json.Marshal(struct {
		fakeSnapshot
		HoldingTank []HoldingTankEntryDTO `json:"holding_tank"`
	}{snap, tank})
}

func (f *fakeWriterEngine) TakeSnapshot(ctx context.Context, structure string) (*SnapshotResultDTO, error) {
	f.calls = append(f.calls, "take_snapshot")
	if f.takeErr != nil {
		return nil, f.takeErr
	}
	if _, held := f.trees[structure]; !held {
		return nil, fakeEngineError("STRUCTURE_NOT_FOUND", "structure '%s' not found", structure)
	}
	if f.retypeBeforeTake != "" {
		if _, err := f.DropStructure(ctx, structure); err != nil {
			return nil, err
		}
		if err := f.CreateTree(ctx, structure, f.retypeBeforeTake); err != nil {
			return nil, err
		}
	}
	t, err := f.tree(structure)
	if err != nil {
		return nil, err
	}
	snap := fakeSnapshot{Width: t.width, Root: t.root, Nodes: t.nodes, Sponsored: t.sponsored, HoldingTank: t.tank}
	if t.treeType == treeTypeBinary || t.treeType == treeTypeMatrix {
		snap.Slots = json.RawMessage(`{}`)
	}
	if t.treeType == treeTypeMatrix {
		snap.Spillover = "breadth_first"
	}
	data, err := marshalFakeSnapshot(snap, t.treeType == treeTypeMatrix)
	if err != nil {
		return nil, err
	}
	return &SnapshotResultDTO{TreeType: t.treeType, Data: data}, nil
}

// workerTreeFields holds the top-level fields of each worker tree snapshot's data.
var workerTreeFields = map[string][]string{
	treeTypeUnilevel: {"arena"},
	treeTypeBinary:   {"arena", "slots"},
	treeTypeMatrix:   {"arena", "holding_tank", "slots", "spillover", "width"},
}

// foreignTreeFields names the fields in data that another worker tree type owns and treeType does not, sorted.
func foreignTreeFields(treeType string, data json.RawMessage) []string {
	own, ok := workerTreeFields[treeType]
	if !ok {
		return nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil
	}
	var foreign []string
	for _, owned := range workerTreeFields {
		for _, name := range owned {
			if _, held := fields[name]; held && !slices.Contains(own, name) && !slices.Contains(foreign, name) {
				foreign = append(foreign, name)
			}
		}
	}
	slices.Sort(foreign)
	return foreign
}

// workerSnapshotLabels names each structure type a restore accepts, as its refusals spell it.
var workerSnapshotLabels = map[string]string{
	treeTypeUnilevel: "unilevel",
	treeTypeBinary:   "binary",
	treeTypeMatrix:   "matrix",
	"board_plan":     "board plan",
	"streamline":     "streamline",
}

func (f *fakeWriterEngine) RestoreSnapshot(_ context.Context, structure, treeType string, data json.RawMessage) error {
	f.calls = append(f.calls, "restore_snapshot")
	if f.restoreErr != nil {
		return f.restoreErr
	}
	if _, ok := f.trees[structure]; ok {
		return fakeEngineError(engineCodeTreeExists,
			"structure '%s' already exists; drop it with drop_structure before restoring", structure)
	}
	label, known := workerSnapshotLabels[treeType]
	if known && bytes.HasPrefix(bytes.TrimLeft(data, " \t\r\n"), []byte("[")) {
		return fakeEngineError("INVALID_PARAMS", "%s snapshot data is a JSON array, not an object", label)
	}
	if foreign := foreignTreeFields(treeType, data); len(foreign) > 0 {
		return fakeEngineError("INVALID_PARAMS", "snapshot data carries fields a %s snapshot does not have: %s",
			treeType, strings.Join(foreign, ", "))
	}
	if !known {
		return fakeEngineError("INVALID_PARAMS", "unknown tree_type: %s", treeType)
	}
	if err := checkSnapshotNodes(treeType, data); err != nil {
		return err
	}
	if err := checkNoNullRecruitList(treeType, data); err != nil {
		return err
	}
	var snap fakeSnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return fakeEngineError("INVALID_PARAMS", "%s", err)
	}
	decoded := snap
	snap, err := canonicalSnapshot(treeType, snap)
	if err != nil {
		return err
	}
	if err := checkSnapshotFields(treeType, data); err != nil {
		return err
	}
	if snap.HoldingTank, err = canonicalTank(treeType, snap.HoldingTank); err != nil {
		return err
	}
	if err := checkSnapshotFieldsPresent(treeType, data); err != nil {
		return err
	}
	if treeType == treeTypeMatrix && snap.Width < 2 {
		return fakeEngineError("INCONSISTENT_SNAPSHOT", "the tree declares a width of %d; a matrix width is at least 2", snap.Width)
	}
	if treeType == treeTypeMatrix && snap.Spillover == "depth_first" {
		return fakeEngineError("INCONSISTENT_SNAPSHOT", "the tree declares depth-first spillover; this engine places breadth-first")
	}
	if err := checkOneSpellingPerUser(decoded); err != nil {
		return err
	}
	if snap.Nodes == nil {
		snap.Nodes = map[string]EnginePosition{}
	}
	if snap.Sponsored == nil {
		snap.Sponsored = map[string][]string{}
	}
	if err := checkRestored(snap); err != nil {
		return err
	}
	if treeType == treeTypeUnilevel {
		if err := checkUnilevelSiblingPositions(snap); err != nil {
			return err
		}
	}
	f.trees[structure] = &fakeEngineTree{treeType: treeType, width: snap.Width, root: snap.Root, nodes: snap.Nodes,
		kids: countKids(snap.Nodes), sponsored: snap.Sponsored, tank: snap.HoldingTank}
	return nil
}

// checkNoNullRecruitList refuses snapshot data whose sponsored map holds a null list.
func checkNoNullRecruitList(treeType string, data json.RawMessage) error {
	var fields struct {
		Sponsored map[string]json.RawMessage `json:"sponsored"`
	}
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil
	}
	for _, list := range fields.Sponsored {
		if string(list) == "null" {
			return fakeDecodeError(treeType, "invalid type: null, expected a sequence")
		}
	}
	return nil
}

// checkSnapshotNodes refuses the first decode fault in the snapshot's root, nodes and recruit lists.
func checkSnapshotNodes(treeType string, data json.RawMessage) error {
	var top struct {
		Root      json.RawMessage                       `json:"root"`
		Nodes     map[string]map[string]json.RawMessage `json:"nodes"`
		Sponsored map[string]json.RawMessage            `json:"sponsored"`
	}
	if err := json.Unmarshal(data, &top); err != nil {
		return nil
	}
	ids := slices.Sorted(maps.Keys(top.Nodes))
	listIDs := slices.Sorted(maps.Keys(top.Sponsored))
	nullLists := 0
	for _, id := range listIDs {
		if string(top.Sponsored[id]) == "null" {
			nullLists++
		}
	}
	// Each class of fault is checked on every node before the next class.
	// Reordering the classes changes which of two faults is refused.
	for _, id := range listIDs {
		if string(top.Sponsored[id]) != "null" {
			continue
		}
		// With a second null list, this node's own user_id may not be the first fault.
		if node, held := top.Nodes[id]; held && nullLists == 1 {
			if string(node["user_id"]) == "null" {
				return fakeDecodeError(treeType, "invalid type: null, expected a formatted UUID string")
			}
			if err := checkSnapshotIDValue(treeType, node["user_id"]); err != nil {
				return err
			}
		}
		return fakeDecodeError(treeType, "invalid type: null, expected a sequence")
	}
	if string(top.Root) != `""` {
		if err := checkSnapshotIDValue(treeType, top.Root); err != nil {
			return err
		}
	}
	for _, id := range ids {
		if _, err := snapshotID(treeType, id); err != nil {
			return err
		}
		for _, field := range []string{"user_id", "parent_user_id", "sponsor_user_id"} {
			if err := checkSnapshotIDValue(treeType, top.Nodes[id][field]); err != nil {
				return err
			}
		}
	}
	for _, id := range listIDs {
		if _, err := snapshotID(treeType, id); err != nil {
			return err
		}
		var entries []json.RawMessage
		if json.Unmarshal(top.Sponsored[id], &entries) != nil {
			continue
		}
		for _, entry := range entries {
			if err := checkSnapshotIDValue(treeType, entry); err != nil {
				return err
			}
		}
	}
	for _, id := range ids {
		if string(top.Nodes[id]["user_id"]) == "null" {
			return fakeDecodeError(treeType, "invalid type: null, expected a formatted UUID string")
		}
	}
	for _, id := range ids {
		if err := checkNodeNulls(treeType, top.Nodes[id]); err != nil {
			return err
		}
	}
	for _, id := range ids {
		for _, field := range []string{"user_id", "depth", "enrolled_at"} {
			if _, held := top.Nodes[id][field]; !held {
				return fakeDecodeError(treeType, "missing field `%s`", field)
			}
		}
	}
	return nil
}

// checkSnapshotIDValue refuses a JSON string that is not a UUID, and passes any other value.
func checkSnapshotIDValue(treeType string, raw json.RawMessage) error {
	var id string
	// Go decodes null into a string as "" with no error.
	if string(raw) == "null" || json.Unmarshal(raw, &id) != nil {
		return nil
	}
	_, err := snapshotID(treeType, id)
	return err
}

// fakeDecodeError refuses a treeType snapshot that does not decode.
func fakeDecodeError(treeType, format string, args ...any) error {
	return fakeEngineError("INVALID_PARAMS", "failed to deserialize %s snapshot: %s", treeType, fmt.Sprintf(format, args...))
}

// checkSnapshotFields refuses the first snapshot field value that does not decode, in a fixed field order.
func checkSnapshotFields(treeType string, data json.RawMessage) error {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		return nil
	}
	if err := checkSnapshotNodeFields(treeType, top["nodes"]); err != nil {
		return err
	}
	if raw, ok := top["width"]; ok {
		if string(raw) == "null" {
			return fakeDecodeError(treeType, "invalid type: null, expected u8")
		}
		if n, err := strconv.ParseInt(string(raw), 10, 64); err == nil && (n < 0 || n > math.MaxUint8) {
			return fakeDecodeError(treeType, "invalid value: integer `%d`, expected u8", n)
		}
	}
	if raw, ok := top["spillover"]; ok {
		if string(raw) == "null" {
			return fakeDecodeError(treeType, "expected value")
		}
		var spillover string
		if err := json.Unmarshal(raw, &spillover); err == nil && spillover != "breadth_first" && spillover != "depth_first" {
			return fakeDecodeError(treeType, "unknown variant `%s`, expected `breadth_first` or `depth_first`", spillover)
		}
	}
	if raw, ok := top["slots"]; ok {
		if !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) {
			return fakeDecodeError(treeType, "invalid type: %s, expected a map", serdeUnexpected(raw))
		}
		if err := checkSlotEntries(treeType, raw); err != nil {
			return err
		}
	}
	if raw, ok := top["holding_tank"]; ok {
		if !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("[")) {
			return fakeDecodeError(treeType, "invalid type: %s, expected a sequence", serdeUnexpected(raw))
		}
		if err := checkTankEntries(treeType, raw); err != nil {
			return err
		}
	}
	return nil
}

// checkSnapshotNodeFields refuses a node whose depth or enrollment time is null or absent.
func checkSnapshotNodeFields(treeType string, raw json.RawMessage) error {
	var nodes map[string]map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &nodes) != nil {
		return nil
	}
	for _, id := range slices.Sorted(maps.Keys(nodes)) {
		if err := checkNodeNulls(treeType, nodes[id]); err != nil {
			return err
		}
		for _, field := range []string{"depth", "enrolled_at"} {
			if _, held := nodes[id][field]; !held {
				return fakeDecodeError(treeType, "missing field `%s`", field)
			}
		}
	}
	return nil
}

// checkNodeNulls refuses a node whose depth or enrollment time is null.
func checkNodeNulls(treeType string, node map[string]json.RawMessage) error {
	if string(node["depth"]) == "null" {
		return fakeDecodeError(treeType, "invalid type: null, expected u32")
	}
	if string(node["enrolled_at"]) == "null" {
		return fakeDecodeError(treeType, "invalid type: null, expected i64")
	}
	return nil
}

// serdeUnexpected describes a JSON value in the words of a serde type refusal.
func serdeUnexpected(raw json.RawMessage) string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return string(raw)
	}
	switch x := v.(type) {
	case nil:
		return "null"
	case bool:
		return fmt.Sprintf("boolean `%t`", x)
	case json.Number:
		if x == "-0" {
			return "number"
		}
		if n, err := strconv.ParseInt(string(x), 10, 64); err == nil {
			return fmt.Sprintf("integer `%d`", n)
		}
		if n, err := strconv.ParseUint(string(x), 10, 64); err == nil {
			return fmt.Sprintf("integer `%d`", n)
		}
		return "number"
	case string:
		return fmt.Sprintf("string %q", x)
	case []any:
		return "sequence"
	default:
		return "map"
	}
}

// slotEntryExpected holds serde's expected-type wording for a refused slot entry, per tree type.
var slotEntryExpected = map[string]string{treeTypeBinary: "an array of length 2", treeTypeMatrix: "a sequence"}

// checkSlotEntries refuses the first slot entry, in document order, that is not an array.
func checkSlotEntries(treeType string, raw json.RawMessage) error {
	expected, ok := slotEntryExpected[treeType]
	if !ok {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if _, err := dec.Token(); err != nil {
		return nil
	}
	for dec.More() {
		if _, err := dec.Token(); err != nil {
			return nil
		}
		var entry json.RawMessage
		if err := dec.Decode(&entry); err != nil {
			return nil
		}
		if !bytes.HasPrefix(bytes.TrimSpace(entry), []byte("[")) {
			return fakeDecodeError(treeType, "invalid type: %s, expected %s", serdeUnexpected(entry), expected)
		}
	}
	return nil
}

// checkTankEntries refuses the first holding tank entry field that does not decode, in a fixed field order.
func checkTankEntries(treeType string, raw json.RawMessage) error {
	var entries []json.RawMessage
	if json.Unmarshal(raw, &entries) != nil {
		return nil
	}
	for _, entry := range entries {
		if !bytes.HasPrefix(bytes.TrimSpace(entry), []byte("{")) {
			return fakeDecodeError(treeType, "invalid type: %s, expected struct HoldingTankEntry", serdeUnexpected(entry))
		}
		var fields map[string]json.RawMessage
		if json.Unmarshal(entry, &fields) != nil {
			return nil
		}
		if string(fields["user_id"]) == "null" {
			return fakeDecodeError(treeType, "invalid type: null, expected a formatted UUID string")
		}
		for _, field := range []string{"user_id", "sponsor_user_id"} {
			var id string
			if value, held := fields[field]; !held || string(value) == "null" || json.Unmarshal(value, &id) != nil {
				continue
			}
			if _, err := snapshotID(treeType, id); err != nil {
				return err
			}
		}
		if string(fields["enrolled_at"]) == "null" {
			return fakeDecodeError(treeType, "invalid type: null, expected i64")
		}
		for _, field := range []string{"user_id", "enrolled_at"} {
			if _, held := fields[field]; !held {
				return fakeDecodeError(treeType, "missing field `%s`", field)
			}
		}
	}
	return nil
}

// requiredSnapshotFields lists the top-level fields each tree snapshot must hold.
var requiredSnapshotFields = map[string][]string{
	treeTypeUnilevel: {"arena"},
	treeTypeBinary:   {"arena", "slots"},
	treeTypeMatrix:   {"arena", "width", "spillover", "slots", "holding_tank"},
}

// fakeSnapshotKey names the fake snapshot key a worker field's presence is checked under.
func fakeSnapshotKey(field string) string {
	if field == "arena" {
		return "nodes"
	}
	return field
}

// checkSnapshotFieldsPresent refuses a treeType snapshot that leaves out a required field.
func checkSnapshotFieldsPresent(treeType string, data json.RawMessage) error {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		return nil
	}
	for _, field := range requiredSnapshotFields[treeType] {
		if _, ok := top[fakeSnapshotKey(field)]; !ok {
			return fakeDecodeError(treeType, "missing field `%s`", field)
		}
	}
	return nil
}

// snapshotID returns id's canonical spelling, or refuses a treeType snapshot that holds it.
func snapshotID(treeType, id string) (string, error) {
	canonical, err := parseRequestUUID("", id)
	if err != nil {
		return "", fakeEngineError("INVALID_PARAMS", "failed to deserialize %s snapshot: UUID parsing failed: %q is not a UUID",
			treeType, id)
	}
	return canonical, nil
}

// canonicalSnapshot returns snap with its root, node and recruit-list user
// IDs in their canonical spelling, or refuses the first that is not a UUID.
func canonicalSnapshot(treeType string, snap fakeSnapshot) (fakeSnapshot, error) {
	var err error
	canon := func(id string) string {
		if err != nil {
			return id
		}
		var canonical string
		canonical, err = snapshotID(treeType, id)
		return canonical
	}
	canonPtr := func(id *string) *string {
		if id == nil {
			return nil
		}
		canonical := canon(*id)
		return &canonical
	}
	out := snap
	if snap.Root != "" {
		out.Root = canon(snap.Root)
	}
	if snap.Nodes != nil {
		out.Nodes = make(map[string]EnginePosition, len(snap.Nodes))
		for _, key := range slices.Sorted(maps.Keys(snap.Nodes)) {
			node := snap.Nodes[key]
			node.UserID = canon(node.UserID)
			node.ParentUserID = canonPtr(node.ParentUserID)
			node.SponsorUserID = canonPtr(node.SponsorUserID)
			out.Nodes[canon(key)] = node
		}
	}
	if snap.Sponsored != nil {
		out.Sponsored = make(map[string][]string, len(snap.Sponsored))
		for _, key := range slices.Sorted(maps.Keys(snap.Sponsored)) {
			recruits := make([]string, len(snap.Sponsored[key]))
			for i, recruit := range snap.Sponsored[key] {
				recruits[i] = canon(recruit)
			}
			out.Sponsored[canon(key)] = recruits
		}
	}
	return out, err
}

// canonicalTank returns tank with every user ID in its canonical spelling, or refuses its first non-UUID ID.
func canonicalTank(treeType string, tank []HoldingTankEntryDTO) ([]HoldingTankEntryDTO, error) {
	if tank == nil {
		return nil, nil
	}
	out := make([]HoldingTankEntryDTO, len(tank))
	for i, entry := range tank {
		user, err := snapshotID(treeType, entry.UserID)
		if err != nil {
			return nil, err
		}
		entry.UserID = user
		if entry.SponsorUserID != nil {
			sponsor, err := snapshotID(treeType, *entry.SponsorUserID)
			if err != nil {
				return nil, err
			}
			entry.SponsorUserID = &sponsor
		}
		out[i] = entry
	}
	return out, nil
}

// checkOneSpellingPerUser refuses a snapshot that holds one user's node or recruit list under two spellings.
func checkOneSpellingPerUser(snap fakeSnapshot) error {
	nodes := map[string]bool{}
	for _, key := range slices.Sorted(maps.Keys(snap.Nodes)) {
		canonical, err := parseRequestUUID("", key)
		if err != nil {
			return err
		}
		if nodes[canonical] {
			return fakeEngineError("INCONSISTENT_SNAPSHOT", "the snapshot holds user %s under two spellings", canonical)
		}
		nodes[canonical] = true
	}
	lists := map[string]bool{}
	for _, key := range slices.Sorted(maps.Keys(snap.Sponsored)) {
		canonical, err := parseRequestUUID("", key)
		if err != nil {
			return err
		}
		if lists[canonical] {
			return fakeEngineError("INCONSISTENT_SNAPSHOT", "the snapshot holds two recruit lists for %s", canonical)
		}
		lists[canonical] = true
	}
	return nil
}

// checkUnilevelSiblingPositions refuses unilevel children whose positions under one parent are not 0 to n-1.
func checkUnilevelSiblingPositions(snap fakeSnapshot) error {
	byParent := map[string][]int{}
	for _, id := range slices.Sorted(maps.Keys(snap.Nodes)) {
		if parent := snap.Nodes[id].ParentUserID; parent != nil {
			byParent[*parent] = append(byParent[*parent], snap.Nodes[id].Position)
		}
	}
	for _, parent := range slices.Sorted(maps.Keys(byParent)) {
		positions := byParent[parent]
		slices.Sort(positions)
		for i, position := range positions {
			if position != i {
				return fakeEngineError("INCONSISTENT_SNAPSHOT",
					"the children of %s hold positions %v; a unilevel parent's children hold positions 0 to %d",
					parent, positions, len(positions)-1)
			}
		}
	}
	return nil
}

func (f *fakeWriterEngine) DropStructure(_ context.Context, structure string) (bool, error) {
	f.calls = append(f.calls, "drop_structure")
	if f.dropErr != nil {
		return false, f.dropErr
	}
	if f.dropReportsAbsent {
		delete(f.trees, structure)
		return false, nil
	}
	_, ok := f.trees[structure]
	delete(f.trees, structure)
	return ok, nil
}

// checkRestored refuses an inconsistent snapshot.
func checkRestored(snap fakeSnapshot) error {
	ids := slices.Sorted(maps.Keys(snap.Nodes))
	owners := slices.Sorted(maps.Keys(snap.Sponsored))
	users := slices.Clone(ids)
	for _, owner := range owners {
		if _, ok := snap.Nodes[owner]; !ok && len(snap.Sponsored[owner]) > 0 {
			users = append(users, owner)
		}
	}
	slices.Sort(users)
	// One loop over nodes and absent recruit list owners together, not one per
	// check: of the faults this loop finds, the earlier user's wins, whichever
	// check finds it.
	for _, id := range users {
		if _, ok := snap.Nodes[id]; !ok {
			return fakeEngineError("INCONSISTENT_SNAPSHOT", "a recruit list belongs to %s; the snapshot holds no such node",
				id)
		}
		if parent := snap.Nodes[id].ParentUserID; parent != nil {
			if _, ok := snap.Nodes[*parent]; !ok {
				return fakeEngineError("INCONSISTENT_SNAPSHOT", "parent on node %s names %s; the snapshot holds no such node",
					id, *parent)
			}
		}
		if sponsor := snap.Nodes[id].SponsorUserID; sponsor != nil {
			if _, ok := snap.Nodes[*sponsor]; !ok {
				return fakeEngineError("INCONSISTENT_SNAPSHOT", "sponsor on node %s names %s; the snapshot holds no such node",
					id, *sponsor)
			}
		}
		for _, recruit := range snap.Sponsored[id] {
			if _, ok := snap.Nodes[recruit]; !ok {
				return fakeEngineError("INCONSISTENT_SNAPSHOT",
					"the recruit list of %s names %s; the snapshot holds no such node", id, recruit)
			}
		}
	}
	if err := checkRestoredDepths(snap, ids); err != nil {
		return err
	}
	if _, ok := snap.Nodes[snap.Root]; snap.Root != "" && !ok {
		return fakeEngineError("INCONSISTENT_SNAPSHOT", "root names %s; the snapshot holds no such node", snap.Root)
	}
	if sponsor := snap.Nodes[snap.Root].SponsorUserID; snap.Root != "" && sponsor != nil {
		return fakeEngineError("INCONSISTENT_SNAPSHOT", "the root %s names sponsor %s", snap.Root, *sponsor)
	}
	if snap.Root == "" && len(snap.Nodes) > 0 {
		return fakeEngineError("INCONSISTENT_SNAPSHOT", "the snapshot holds %d nodes and names no root", len(snap.Nodes))
	}
	for _, id := range ids {
		if snap.Nodes[id].ParentUserID == nil && id != snap.Root {
			return fakeEngineError("INCONSISTENT_SNAPSHOT", "node %s names no parent and is not the root %s", id, snap.Root)
		}
	}
	for _, owner := range owners {
		seen := map[string]bool{}
		for _, recruit := range snap.Sponsored[owner] {
			if seen[recruit] {
				return fakeEngineError("INCONSISTENT_SNAPSHOT", "the recruit list of %s names %s more than once",
					owner, recruit)
			}
			seen[recruit] = true
			sponsor := snap.Nodes[recruit].SponsorUserID
			if sponsor == nil {
				return fakeEngineError("INCONSISTENT_SNAPSHOT", "the recruit list of %s names %s, who has no sponsor",
					owner, recruit)
			}
			if *sponsor != owner {
				return fakeEngineError("INCONSISTENT_SNAPSHOT", "the recruit list of %s names %s, whose sponsor is %s",
					owner, recruit, *sponsor)
			}
		}
	}
	for _, id := range ids {
		sponsor := snap.Nodes[id].SponsorUserID
		if sponsor != nil && !slices.Contains(snap.Sponsored[*sponsor], id) {
			return fakeEngineError("INCONSISTENT_SNAPSHOT", "%s names sponsor %s; the recruit list of %s does not name it",
				id, *sponsor, *sponsor)
		}
	}
	if err := checkSponsorChainsEnd(snap, ids); err != nil {
		return err
	}
	return checkRestoredTank(snap)
}

// checkRestoredDepths refuses a parentless node not at depth 0, or a node not one below its parent.
func checkRestoredDepths(snap fakeSnapshot, ids []string) error {
	for _, id := range ids {
		node := snap.Nodes[id]
		if node.ParentUserID == nil {
			if node.Depth != 0 {
				return fakeEngineError("INCONSISTENT_SNAPSHOT", "node %s is at depth %d and names no parent", id, node.Depth)
			}
			continue
		}
		parentDepth := snap.Nodes[*node.ParentUserID].Depth
		// parentDepth+1 wraps to 0 at the maximum.
		if parentDepth == math.MaxUint32 || node.Depth != parentDepth+1 {
			return fakeEngineError("INCONSISTENT_SNAPSHOT", "node %s is at depth %d; its parent %s is at depth %d",
				id, node.Depth, *node.ParentUserID, parentDepth)
		}
	}
	return nil
}

// checkRestoredTank refuses an inconsistent holding tank.
func checkRestoredTank(snap fakeSnapshot) error {
	for _, entry := range snap.HoldingTank {
		if _, ok := snap.Nodes[entry.UserID]; ok {
			return fakeEngineError("INCONSISTENT_SNAPSHOT", "the holding tank names %s; the snapshot also places that user",
				entry.UserID)
		}
	}
	position := map[string]int{}
	for i, entry := range snap.HoldingTank {
		if _, ok := position[entry.UserID]; ok {
			return fakeEngineError("INCONSISTENT_SNAPSHOT", "the holding tank lists %s more than once", entry.UserID)
		}
		position[entry.UserID] = i
	}
	done := make([]bool, len(snap.HoldingTank))
	for start, entry := range snap.HoldingTank {
		walk := map[int]bool{}
		for at, ok := start, true; ok && !done[at]; {
			if walk[at] {
				return fakeEngineError("INCONSISTENT_SNAPSHOT", "the holding tank's sponsor chain from %s reaches %s twice",
					entry.UserID, snap.HoldingTank[at].UserID)
			}
			walk[at] = true
			sponsor := snap.HoldingTank[at].SponsorUserID
			if sponsor == nil {
				break
			}
			at, ok = position[*sponsor]
		}
		for at := range walk {
			done[at] = true
		}
	}
	return nil
}

// checkSponsorChainsEnd refuses a snapshot in which a sponsor chain revisits a node.
func checkSponsorChainsEnd(snap fakeSnapshot, ids []string) error {
	done := map[string]bool{}
	for _, start := range ids {
		walk := map[string]bool{}
		for id := start; !done[id]; {
			if walk[id] {
				return fakeEngineError("INCONSISTENT_SNAPSHOT", "the sponsor chain from %s reaches %s twice", start, id)
			}
			walk[id] = true
			sponsor := snap.Nodes[id].SponsorUserID
			if sponsor == nil {
				break
			}
			id = *sponsor
		}
		for id := range walk {
			done[id] = true
		}
	}
	return nil
}

func TestFakeWriterEngine_RestoresWhatItSnapshotted(t *testing.T) {
	engine := newFakeWriterEngine()
	ctx := context.Background()
	require.NoError(t, engine.CreateTree(ctx, writerTree, treeTypeUnilevel))
	require.NoError(t, engine.AddRoot(ctx, writerTree, writerRoot, 1))
	taken, err := engine.TakeSnapshot(ctx, writerTree)
	require.NoError(t, err)
	assert.Equal(t, treeTypeUnilevel, taken.TreeType)
	dropped, err := engine.DropStructure(ctx, writerTree)
	require.NoError(t, err)
	require.True(t, dropped)

	require.NoError(t, engine.RestoreSnapshot(ctx, writerTree, taken.TreeType, taken.Data))

	pos, err := engine.GetPosition(ctx, writerTree, writerRoot)
	require.NoError(t, err)
	assert.Equal(t, int64(1), pos.EnrolledAt)
	assert.True(t, isEngineCode(engine.AddRoot(ctx, writerTree, writerOther, 2), engineCodeRootAlreadyExists))
	assert.True(t, isEngineCode(engine.CheckMutation(ctx, writerTree,
		CheckAddNodeAt(writerOther, writerRoot, writerRoot, 0, 2)), "INVALID_PARAMS"),
		"add_node_at on the restored tree was not refused with INVALID_PARAMS; the restored tree type is %q",
		engine.trees[writerTree].treeType)
	err = engine.RestoreSnapshot(ctx, writerTree, taken.TreeType, taken.Data)
	assert.True(t, isEngineCode(err, engineCodeTreeExists))
}

func TestFakeWriterEngine_AcceptsAFreeSlotBesideAHeldOne(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		treeType string
		place    func(*fakeWriterEngine) error
		check    Mutation
	}{
		"matrix": {treeTypeMatrix,
			func(e *fakeWriterEngine) error {
				return e.AddNodeAt(ctx, writerTree, writerOther, writerRoot, writerRoot, 1, 3)
			},
			CheckAddNodeAt(writerOther, writerRoot, writerRoot, 1, 3)},
		"binary": {treeTypeBinary,
			func(e *fakeWriterEngine) error {
				return e.AddNode(ctx, writerTree, writerOther, writerRoot, writerRoot, 3, WithPosition(1))
			},
			CheckAddNode(writerOther, writerRoot, writerRoot, 3, WithPosition(1))},
	} {
		t.Run(name, func(t *testing.T) {
			engine := newFakeWriterEngine()
			agreementWithChild(tc.treeType)(t, engine)

			require.NoError(t, engine.CheckMutation(ctx, writerTree, tc.check))
			require.NoError(t, tc.place(engine))
			assert.Equal(t, 1, engine.trees[writerTree].nodes[writerOther].Position)
		})
	}
}

func TestFakeWriterEngine_RestoresATreeAfterASponsorIsRemoved(t *testing.T) {
	engine := newFakeWriterEngine()
	ctx := context.Background()
	require.NoError(t, engine.CreateTree(ctx, writerTree, treeTypeUnilevel))
	require.NoError(t, engine.AddRoot(ctx, writerTree, writerRoot, 1))
	require.NoError(t, engine.AddNode(ctx, writerTree, writerChild, writerRoot, writerRoot, 2))
	require.NoError(t, engine.AddNode(ctx, writerTree, writerOther, writerRoot, writerChild, 3))
	_, err := engine.RemoveNode(ctx, writerTree, writerChild)
	require.NoError(t, err)
	taken, err := engine.TakeSnapshot(ctx, writerTree)
	require.NoError(t, err)
	_, err = engine.DropStructure(ctx, writerTree)
	require.NoError(t, err)

	require.NoError(t, engine.RestoreSnapshot(ctx, writerTree, taken.TreeType, taken.Data))

	pos, err := engine.GetPosition(ctx, writerTree, writerOther)
	require.NoError(t, err)
	assert.Equal(t, int64(3), pos.EnrolledAt)
	require.NotNil(t, pos.SponsorUserID)
	assert.Equal(t, writerRoot, *pos.SponsorUserID)
}

func TestFakeWriterEngine_RefusesASnapshotWithAnAbsentParent(t *testing.T) {
	engine := newFakeWriterEngine()
	data := `{"root":"` + writerRoot + `","nodes":{"` + writerRoot + `":{"user_id":"` + writerRoot +
		`","depth":0,"enrolled_at":1},"` + writerOther + `":{"user_id":"` + writerOther + `","parent_user_id":"` +
		writerChild + `","depth":1,"enrolled_at":2}}}`

	err := engine.RestoreSnapshot(context.Background(), writerTree, treeTypeUnilevel, json.RawMessage(data))

	requireEngineRefusal(t, err, "INCONSISTENT_SNAPSHOT",
		"parent on node "+writerOther+" names "+writerChild+"; the snapshot holds no such node")
}

func TestFakeWriterEngine_NumbersUnilevelChildrenInAttachOrder(t *testing.T) {
	late := testUserUUID(81)
	grandchildren := []string{testUserUUID(82), testUserUUID(83), testUserUUID(84)}
	for _, tc := range []struct {
		name   string
		remove func(*fakeWriterEngine) error
	}{
		{"remove_node", func(e *fakeWriterEngine) error {
			_, err := e.RemoveNode(context.Background(), writerTree, writerChild)
			return err
		}},
		{"remove_matrix_node", func(e *fakeWriterEngine) error {
			_, err := e.RemoveMatrixNode(context.Background(), writerTree, writerChild, PruningPromoteEarliest)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			engine := newFakeWriterEngine()
			require.NoError(t, engine.CreateTree(ctx, writerTree, treeTypeUnilevel))
			require.NoError(t, engine.AddRoot(ctx, writerTree, writerRoot, 1))
			for _, user := range []string{writerOther, writerChild, writerRemoved} {
				require.NoError(t, engine.AddNode(ctx, writerTree, user, writerRoot, writerRoot, 2))
			}
			for _, user := range grandchildren {
				require.NoError(t, engine.AddNode(ctx, writerTree, user, writerOther, writerOther, 2))
			}
			require.NoError(t, tc.remove(engine))
			require.NoError(t, engine.AddNode(ctx, writerTree, late, writerRoot, writerRoot, 3))

			positions := map[string]int{}
			for _, user := range append([]string{writerOther, writerRemoved, late}, grandchildren...) {
				pos, err := engine.GetPosition(ctx, writerTree, user)
				require.NoError(t, err)
				positions[user] = pos.Position
			}
			assert.Equal(t, map[string]int{writerOther: 0, writerRemoved: 1, late: 2,
				grandchildren[0]: 0, grandchildren[1]: 1, grandchildren[2]: 2}, positions)
		})
	}
}

func TestFakeWriterEngine_RefusesUnilevelSiblingsOutOfSequence(t *testing.T) {
	for _, tc := range []struct {
		name      string
		positions []int
		depth     uint32
		want      string
	}{
		{"repeated", []int{0, 0}, 1,
			"the children of " + writerRoot + " hold positions [0 0]; a unilevel parent's children hold positions 0 to 1"},
		{"skipped", []int{2, 0}, 1,
			"the children of " + writerRoot + " hold positions [0 2]; a unilevel parent's children hold positions 0 to 1"},
		{"behind a depth fault", []int{0, 0}, 5,
			"node " + writerOther + " is at depth 5; its parent " + writerRoot + " is at depth 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine, data := unilevelSiblingSnapshot(t, tc.positions, tc.depth)

			err := engine.RestoreSnapshot(context.Background(), restoredTree, treeTypeUnilevel, data)

			requireEngineRefusal(t, err, "INCONSISTENT_SNAPSHOT", tc.want)
			assert.NotContains(t, engine.trees, restoredTree)
		})
	}
}

func TestFakeWriterEngine_RestoresUnilevelSiblingsListedOutOfOrder(t *testing.T) {
	ctx := context.Background()
	engine, data := unilevelSiblingSnapshot(t, []int{1, 0}, 1)

	require.NoError(t, engine.RestoreSnapshot(ctx, restoredTree, treeTypeUnilevel, data))

	for user, want := range map[string]int{writerChild: 1, writerOther: 0} {
		pos, err := engine.GetPosition(ctx, restoredTree, user)
		require.NoError(t, err)
		assert.Equal(t, want, pos.Position, "the restored position of %s", user)
	}
}

// unilevelSiblingSnapshot returns a unilevel fake and a snapshot of it with its children's
// positions and one child's depth overridden.
func unilevelSiblingSnapshot(t *testing.T, positions []int, otherDepth uint32) (*fakeWriterEngine, json.RawMessage) {
	t.Helper()
	ctx := context.Background()
	engine := newFakeWriterEngine()
	require.NoError(t, engine.CreateTree(ctx, writerTree, treeTypeUnilevel))
	require.NoError(t, engine.AddRoot(ctx, writerTree, writerRoot, 1))
	for _, user := range []string{writerChild, writerOther} {
		require.NoError(t, engine.AddNode(ctx, writerTree, user, writerRoot, writerRoot, 2))
	}
	taken, err := engine.TakeSnapshot(ctx, writerTree)
	require.NoError(t, err)
	return engine, editFakeSnapshot(t, taken.Data, func(s *fakeSnapshot) {
		for i, user := range []string{writerChild, writerOther} {
			n := s.Nodes[user]
			n.Position = positions[i]
			s.Nodes[user] = n
		}
		n := s.Nodes[writerOther]
		n.Depth = otherDepth
		s.Nodes[writerOther] = n
	})
}

func TestFakeWriterEngine_RestoresAMatrixWithItsWidth(t *testing.T) {
	engine := newFakeWriterEngine()
	ctx := context.Background()
	require.NoError(t, engine.CreateMatrixTree(ctx, writerTree, 5, "breadth_first"))
	require.NoError(t, engine.AddRoot(ctx, writerTree, writerRoot, 1))
	taken, err := engine.TakeSnapshot(ctx, writerTree)
	require.NoError(t, err)
	_, err = engine.DropStructure(ctx, writerTree)
	require.NoError(t, err)

	require.NoError(t, engine.RestoreSnapshot(ctx, writerTree, taken.TreeType, taken.Data))

	require.NoError(t, engine.CheckMutation(ctx, writerTree, CheckAddNodeAt(writerChild, writerRoot, writerRoot, 4, 2)))
	err = engine.CheckMutation(ctx, writerTree, CheckAddNodeAt(writerChild, writerRoot, writerRoot, 5, 2))
	requireEngineRefusal(t, err, "INVALID_POSITION", "position 5 out of range for user "+writerRoot+" (width 5)")
}

func TestFakeWriterEngine_RefusesAMatrixSnapshotWithoutAUsableWidth(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		data          string
		code, message string
	}{
		"no width": {`{"root":"","nodes":{}}`, "INVALID_PARAMS",
			"failed to deserialize matrix snapshot: missing field `width`"},
		"width 0": {`{"width":0,"root":"","nodes":{},"spillover":"breadth_first","slots":{},"holding_tank":[]}`,
			"INCONSISTENT_SNAPSHOT", "the tree declares a width of 0; a matrix width is at least 2"},
		"width 1": {`{"width":1,"root":"","nodes":{},"spillover":"breadth_first","slots":{},"holding_tank":[]}`,
			"INCONSISTENT_SNAPSHOT", "the tree declares a width of 1; a matrix width is at least 2"},
	} {
		t.Run(name, func(t *testing.T) {
			engine := newFakeWriterEngine()

			err := engine.RestoreSnapshot(ctx, writerTree, treeTypeMatrix, json.RawMessage(tc.data))

			requireEngineRefusal(t, err, tc.code, tc.message)
			assert.NotContains(t, engine.trees, writerTree)
		})
	}
	t.Run("width 2", func(t *testing.T) {
		engine := newFakeWriterEngine()

		require.NoError(t, engine.RestoreSnapshot(ctx, writerTree, treeTypeMatrix,
			json.RawMessage(`{"width":2,"root":"","nodes":{},"spillover":"breadth_first","slots":{},"holding_tank":[]}`)))
	})
	t.Run("width 255", func(t *testing.T) {
		engine := newFakeWriterEngine()

		require.NoError(t, engine.RestoreSnapshot(ctx, writerTree, treeTypeMatrix,
			json.RawMessage(`{"width":255,"root":"","nodes":{},"spillover":"breadth_first","slots":{},"holding_tank":[]}`)))
	})
	t.Run("no width, onto a held structure", func(t *testing.T) {
		engine := newFakeWriterEngine()
		require.NoError(t, engine.CreateMatrixTree(ctx, writerTree, 3, "breadth_first"))

		err := engine.RestoreSnapshot(ctx, writerTree, treeTypeMatrix, json.RawMessage(`{"root":"","nodes":{}}`))

		requireEngineRefusal(t, err, engineCodeTreeExists,
			"structure '"+writerTree+"' already exists; drop it with drop_structure before restoring")
	})
}

func TestFakeWriterEngine_CreatesAMatrixOnlyWithAWidth(t *testing.T) {
	binary := findWorkerBinary(t)
	ctx := context.Background()
	client, err := NewEngineClient(ctx, binary)
	require.NoError(t, err)
	defer func() { _ = client.Stop() }()
	fake := newFakeWriterEngine()

	workerErr := client.CreateTree(ctx, writerTree, treeTypeMatrix)
	fakeErr := fake.CreateTree(ctx, writerTree, treeTypeMatrix)

	require.Equal(t, "MISSING_PARAM", engineCodeOf(workerErr), "the worker's answer")
	assert.Equal(t, engineErrorOf(workerErr), engineErrorOf(fakeErr))
	assert.NotContains(t, fake.trees, writerTree)

	require.NoError(t, client.CreateMatrixTree(ctx, writerTree, 3, "breadth_first"))
	require.NoError(t, fake.CreateMatrixTree(ctx, writerTree, 3, "breadth_first"))
	workerErr = client.CreateTree(ctx, writerTree, treeTypeMatrix)
	fakeErr = fake.CreateTree(ctx, writerTree, treeTypeMatrix)

	require.Equal(t, engineCodeTreeExists, engineCodeOf(workerErr), "the worker's answer for a held structure")
	assert.Equal(t, engineErrorOf(workerErr), engineErrorOf(fakeErr), "a held structure")
}

func TestFakeWriterEngine_TakesNoSnapshotOfAnAbsentStructure(t *testing.T) {
	binary := findWorkerBinary(t)
	ctx := context.Background()
	client, err := NewEngineClient(ctx, binary)
	require.NoError(t, err)
	defer func() { _ = client.Stop() }()
	fake := newFakeWriterEngine()

	_, workerErr := client.TakeSnapshot(ctx, writerTree)
	_, fakeErr := fake.TakeSnapshot(ctx, writerTree)
	fake.retypeBeforeTake = treeTypeBinary
	_, retypedErr := fake.TakeSnapshot(ctx, writerTree)

	require.Equal(t, "STRUCTURE_NOT_FOUND", engineCodeOf(workerErr), "the worker's answer")
	assert.Equal(t, engineErrorOf(workerErr), engineErrorOf(fakeErr))
	assert.Equal(t, engineErrorOf(workerErr), engineErrorOf(retypedErr), "with a retype set")
	assert.NotContains(t, fake.trees, writerTree)
}

func TestFakeWriterEngine_RefusesARootOnAnAbsentStructure(t *testing.T) {
	binary := findWorkerBinary(t)
	ctx := context.Background()
	client, err := NewEngineClient(ctx, binary)
	require.NoError(t, err)
	defer func() { _ = client.Stop() }()
	fake := newFakeWriterEngine()

	workerErr := client.AddRoot(ctx, writerTree, writerRoot, writeTime.Unix())
	fakeErr := fake.AddRoot(ctx, writerTree, writerRoot, writeTime.Unix())

	require.Equal(t, "STRUCTURE_NOT_FOUND", engineCodeOf(workerErr), "the worker's answer")
	assert.Equal(t, engineErrorOf(workerErr), engineErrorOf(fakeErr))
}

func TestFakeWriterEngine_RefusesAMatrixRemovalCheckWithNoMode(t *testing.T) {
	ctx := context.Background()
	f := newFakeWriterEngine()
	require.NoError(t, f.CreateMatrixTree(ctx, writerTree, 3, "breadth_first"))
	require.NoError(t, f.AddRoot(ctx, writerTree, writerRoot, writeTime.Unix()))
	require.NoError(t, f.AddNodeAt(ctx, writerTree, writerChild, writerRoot, writerRoot, 0, writeTime.Unix()))

	assert.True(t, isEngineCode(f.CheckMutation(ctx, writerTree, CheckRemoveNode(writerChild)), "MISSING_PARAM"))
	assert.NoError(t, f.CheckMutation(ctx, writerTree, CheckRemoveMatrixNode(writerChild, PruningHoldingTank)))
}
