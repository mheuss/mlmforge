package networkengine

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/mlmforge/mlmforge/internal/platform"
)

// Compile-time check.
var _ TreeStore = (*MemoryTreeStore)(nil)

// MemoryTreeStore is an in-memory TreeStore for testing.
type MemoryTreeStore struct {
	nodes     []TreeNodeRow
	tank      []tankRow
	projected map[string]int64
}

func NewMemoryTreeStore() *MemoryTreeStore {
	return &MemoryTreeStore{}
}

func (s *MemoryTreeStore) insertNode(ctx context.Context, node TreeNodeRow) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.insertNodeAt(node, time.Now())
}

// insertNodeAt stores one row, stamped with now.
func (s *MemoryTreeStore) insertNodeAt(node TreeNodeRow, now time.Time) error {
	node.RemovedAt, node.RemovedByEventID, node.RemovedVersion, node.RejectedByEventID = nil, nil, nil, nil
	node.TreeID, node.UserID = uuidKey(node.TreeID), uuidKey(node.UserID)
	node.ParentID, node.SponsorID = uuidKeyPtr(node.ParentID), uuidKeyPtr(node.SponsorID)
	node.ID = uuidKey(node.ID)
	node.EnrolledAt = node.EnrolledAt.Truncate(time.Microsecond)
	// Primary-key mirror: the row id is the event ID, so a duplicate id is
	// rejected whatever its tree or removed state. Checked in its own pass
	// before the partial-index mirrors below, so a caller can tell an id
	// collision from the others. Which one wins when several are violated at
	// once is unsettled, HEU-794.
	for _, n := range s.nodes {
		if n.ID == node.ID {
			return fmt.Errorf("%w: id=%s", ErrNodeAlreadyProjected, node.ID)
		}
	}
	// Enforce same uniqueness as the Postgres partial unique indexes
	// (only active nodes are constrained).
	for _, n := range s.nodes {
		if n.RemovedAt != nil || n.TreeID != node.TreeID {
			continue
		}
		if n.UserID == node.UserID {
			return fmt.Errorf("%w: tree=%s user=%s", ErrActiveUserConflict, node.TreeID, node.UserID)
		}
		// One active depth-0 row per tree. Kept after the user check:
		// a row breaking both rules must report the same sentinel the
		// database would, and that order is not ours to set (HEU-794).
		if node.Depth == 0 && n.Depth == 0 {
			return fmt.Errorf("%w: tree=%s rooted by %s",
				ErrRootConflict, node.TreeID, n.UserID)
		}
		// Mirror idx_tree_nodes_tree_parent_position_active (migration
		// 000004): one active claim per (tree, parent, position). Rows
		// without a position are outside the index (WHERE position IS
		// NOT NULL). Rows without a parent are indexed but never
		// conflict, because unique indexes treat NULLs as distinct.
		if node.ParentID != nil && node.Position != nil &&
			n.ParentID != nil && n.Position != nil &&
			*n.ParentID == *node.ParentID && *n.Position == *node.Position {
			return fmt.Errorf("%w: tree=%s parent=%s position=%d (held by %s)",
				ErrSlotConflict, node.TreeID, *node.ParentID, *node.Position, n.UserID)
		}
	}
	node.CreatedAt = now
	node.UpdatedAt = now
	s.nodes = append(s.nodes, node)
	return nil
}

// appendUnchecked stores a row without the insert's checks, for a test
// that needs a row the constraints refuse.
func (s *MemoryTreeStore) appendUnchecked(node TreeNodeRow) error {
	node.ID, node.TreeID, node.UserID = uuidKey(node.ID), uuidKey(node.TreeID), uuidKey(node.UserID)
	node.ParentID, node.SponsorID = uuidKeyPtr(node.ParentID), uuidKeyPtr(node.SponsorID)
	node.RemovedByEventID = uuidKeyPtr(node.RemovedByEventID)
	node.EnrolledAt = node.EnrolledAt.Truncate(time.Microsecond)
	s.nodes = append(s.nodes, node)
	return nil
}

func (s *MemoryTreeStore) deleteNode(ctx context.Context, treeID, userID string) error {
	treeID, userID = uuidKey(treeID), uuidKey(userID)
	if err := ctx.Err(); err != nil {
		return err
	}
	now := time.Now()
	for i := range s.nodes {
		if s.nodes[i].TreeID == treeID && s.nodes[i].UserID == userID && s.nodes[i].RemovedAt == nil {
			s.nodes[i].RemovedAt = &now
			s.nodes[i].UpdatedAt = now
			return nil
		}
	}
	return nil
}

func (s *MemoryTreeStore) GetNode(ctx context.Context, treeID, userID string) (*TreeNodeRow, error) {
	treeID, userID = uuidKey(treeID), uuidKey(userID)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for i := range s.nodes {
		if s.nodes[i].TreeID == treeID && s.nodes[i].UserID == userID && s.nodes[i].RemovedAt == nil {
			node := s.nodes[i] // detached copy to match Postgres semantics
			return &node, nil
		}
	}
	return nil, nil
}

func (s *MemoryTreeStore) GetNodeIncludingRemoved(ctx context.Context, treeID, userID string) (*TreeNodeRow, error) {
	treeID, userID = uuidKey(treeID), uuidKey(userID)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var best *TreeNodeRow
	for i := range s.nodes {
		if s.nodes[i].TreeID != treeID || s.nodes[i].UserID != userID {
			continue
		}
		n := s.nodes[i]
		if n.RemovedAt == nil {
			return &n, nil
		}
		if best == nil || ranksAhead(n, *best) {
			best = &n
		}
	}
	return best, nil
}

// ranksAhead reports whether tombstone a comes before tombstone b: the later
// removal first, then the higher id.
func ranksAhead(a, b TreeNodeRow) bool {
	if !a.RemovedAt.Equal(*b.RemovedAt) {
		return a.RemovedAt.After(*b.RemovedAt)
	}
	// Lowercased so the order does not depend on the id's letter case.
	return strings.ToLower(a.ID) > strings.ToLower(b.ID)
}

func (s *MemoryTreeStore) GetChildren(ctx context.Context, treeID, parentUserID string) ([]TreeNodeRow, error) {
	treeID, parentUserID = uuidKey(treeID), uuidKey(parentUserID)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var result []TreeNodeRow
	for _, n := range s.nodes {
		if n.TreeID == treeID && n.ParentID != nil && *n.ParentID == parentUserID && n.RemovedAt == nil {
			result = append(result, n)
		}
	}
	return result, nil
}

func (s *MemoryTreeStore) GetByTree(ctx context.Context, treeID string) ([]TreeNodeRow, error) {
	treeID = uuidKey(treeID)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var result []TreeNodeRow
	for _, n := range s.nodes {
		if n.TreeID == treeID && n.RemovedAt == nil {
			result = append(result, n)
		}
	}
	return result, nil
}

func (s *MemoryTreeStore) GetByTreeDepthOrdered(ctx context.Context, treeID string) ([]TreeNodeRow, error) {
	treeID = uuidKey(treeID)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var result []TreeNodeRow
	for _, n := range s.nodes {
		if n.TreeID == treeID && n.RemovedAt == nil {
			result = append(result, n)
		}
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Depth != result[j].Depth {
			return result[i].Depth < result[j].Depth
		}
		return result[i].EnrolledAt.Before(result[j].EnrolledAt)
	})
	return result, nil
}

func (s *MemoryTreeStore) ProjectedVersion(ctx context.Context, treeID string) (int64, bool, error) {
	treeID = uuidKey(treeID)
	if err := ctx.Err(); err != nil {
		return 0, false, err
	}
	version, found := s.projected[treeID]
	return version, found, nil
}

func (s *MemoryTreeStore) ProjectedRows(ctx context.Context, treeID string) (int64, bool, []TreeNodeRow, error) {
	treeID = uuidKey(treeID)
	if err := ctx.Err(); err != nil {
		return 0, false, nil, err
	}
	version, found := s.projected[treeID]
	rows, err := s.GetByTreeDepthOrdered(ctx, treeID)
	if err != nil {
		return 0, false, nil, err
	}
	return version, found, rows, nil
}

func (s *MemoryTreeStore) ReadPerson(ctx context.Context, treeID, userID string) (PersonRows, error) {
	treeID, userID = uuidKey(treeID), uuidKey(userID)
	node, err := s.GetNode(ctx, treeID, userID)
	if err != nil {
		return PersonRows{}, err
	}
	children, err := s.GetChildren(ctx, treeID, userID)
	if err != nil {
		return PersonRows{}, err
	}
	if node != nil {
		detachActiveRow(node)
	}
	for i := range children {
		detachActiveRow(&children[i])
	}
	slices.SortFunc(children, compareChildren)
	p := PersonRows{Version: s.projected[treeID], Node: node, Children: children}
	for _, row := range s.tank {
		if row.treeID == treeID && row.userID == userID && row.leftAt == nil {
			p.Tank = &TankWait{SponsorID: copyPointer(row.sponsorID), EnteredAt: row.enteredAt.UTC()}
		}
	}
	return p, nil
}

// detachActiveRow gives n its own copies of its parent, sponsor and slot values.
func detachActiveRow(n *TreeNodeRow) {
	n.ParentID, n.SponsorID, n.Position = copyPointer(n.ParentID), copyPointer(n.SponsorID), copyPointer(n.Position)
}

// compareChildren orders siblings by slot, then enrollment time, then user ID.
// A child with no slot sorts last.
func compareChildren(a, b TreeNodeRow) int {
	slot := func(n TreeNodeRow) int {
		if n.Position == nil {
			return math.MaxInt
		}
		return *n.Position
	}
	return cmp.Or(cmp.Compare(slot(a), slot(b)), a.EnrolledAt.Compare(b.EnrolledAt), cmp.Compare(a.UserID, b.UserID))
}

func (s *MemoryTreeStore) ProjectInsert(ctx context.Context, node TreeNodeRow, eventVersion int64) error {
	if err := refuseRemovalFields(node); err != nil {
		return err
	}
	given := node.TreeID
	if err := checkEventVersion(given, eventVersion); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := refuseNonUUID("project insert", given, idField{"tree_id", given}); err != nil {
		return err
	}
	node.TreeID = uuidKey(node.TreeID)
	if err := s.refuseBelow(node.TreeID, given, eventVersion); err != nil {
		return err
	}
	if err := refuseNonUUID("project insert", given, insertIDFields(node)...); err != nil {
		return err
	}
	if err := refuseNonInt4("project insert", given, insertIntFields(node)...); err != nil {
		return err
	}
	node.PlacedVersion = eventVersion
	if err := s.insertNode(ctx, node); err != nil {
		return err
	}
	now := time.Now()
	user, event := uuidKey(node.UserID), uuidKey(node.ID)
	for i := range s.tank {
		if row := &s.tank[i]; row.treeID == node.TreeID && row.userID == user && row.leftAt == nil {
			row.leftAt, row.leftByEventID = &now, &event
		}
	}
	s.advance(node.TreeID, eventVersion)
	return nil
}

func (s *MemoryTreeStore) ProjectChange(
	ctx context.Context,
	treeID string,
	r RemovalProjection,
	removalEventID string,
	eventVersion int64,
) error {
	given := treeID
	if err := checkChangeUsers(given, r); err != nil {
		return err
	}
	if err := checkEventVersion(given, eventVersion); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := refuseNonUUID("project change", given, idField{"tree_id", given}); err != nil {
		return err
	}
	treeID = uuidKey(treeID)
	if err := s.refuseBelow(treeID, given, eventVersion); err != nil {
		return err
	}
	if err := refuseNonUUID("project change", given, removalIDFields(r, removalEventID)...); err != nil {
		return err
	}
	if err := refuseNonInt4("project change", given, relocationIntFields(r)...); err != nil {
		return err
	}
	entries, err := s.stageTank(treeID, given, r, uuidKey(removalEventID), eventVersion)
	if err != nil {
		return err
	}
	staged, err := s.stageRemoval(treeID, given, r, uuidKey(removalEventID), eventVersion)
	if err != nil {
		return err
	}
	// A removal already held leaves the rows as they were and enters no one.
	if len(entries) != len(r.Tanked) && !s.tankHeld(treeID, uuidKey(removalEventID), r) {
		return &TankMismatchError{TreeID: given, Users: len(r.Tanked), Entered: len(entries)}
	}
	s.nodes = staged
	s.tank = append(s.tank, entries...)
	s.advance(treeID, eventVersion)
	return nil
}

// stageTank returns the holding-tank rows the removal enters, one for each
// tanked user with an active row. It changes nothing in s.
func (s *MemoryTreeStore) stageTank(treeID, given string, r RemovalProjection, removalEventID string,
	eventVersion int64) ([]tankRow, error) {
	var out []tankRow
	for _, t := range r.Tanked {
		user := uuidKey(t.UserID)
		var placed, first *int64
		for _, n := range s.nodes {
			if n.TreeID != treeID || n.UserID != user || n.RejectedByEventID != nil {
				continue
			}
			version := n.PlacedVersion
			if n.RemovedAt == nil {
				placed = &version
			}
			if first == nil || version < *first {
				first = &version
			}
		}
		if placed == nil {
			continue
		}
		for _, row := range s.tank {
			if row.treeID == treeID && row.userID == user && row.leftAt == nil {
				return nil, fmt.Errorf("%w: tree=%s user=%s", ErrTankConflict, given, t.UserID)
			}
		}
		out = append(out, tankRow{treeID: treeID, userID: user, entryReason: tankReasonRemoval, sponsorID: uuidKeyPtr(t.SponsorID),
			enrolledAt: t.EnrolledAt.Truncate(time.Microsecond), placedVersion: placed, firstPlacedVersion: first,
			enteredVersion: eventVersion, enteredAt: r.EnteredAt.Truncate(time.Microsecond), enteredByEventID: removalEventID})
	}
	return out, nil
}

// tankHeld reports whether the users removalEventID entered in treeID's tank
// are exactly the ones r tanks.
func (s *MemoryTreeStore) tankHeld(treeID, removalEventID string, r RemovalProjection) bool {
	var entered []string
	for _, row := range s.tank {
		if row.treeID == treeID && row.enteredByEventID == removalEventID {
			entered = append(entered, row.userID)
		}
	}
	return sameUsers(entered, tankedIDs(r.Tanked))
}

// stageRemoval returns the rows as the removal leaves them, or the first fault
// it finds. It changes nothing in s.
func (s *MemoryTreeStore) stageRemoval(treeID, given string, r RemovalProjection, removalEventID string,
	eventVersion int64) ([]TreeNodeRow, error) {
	rows := slices.Clone(s.nodes)
	now := time.Now()
	active := func(user string) int {
		for i := range rows {
			if rows[i].TreeID == treeID && uuidKey(rows[i].UserID) == uuidKey(user) && rows[i].RemovedAt == nil {
				return i
			}
		}
		return -1
	}

	tombstoned := map[int]bool{}
	for _, u := range r.Users {
		if i := active(u); i >= 0 {
			event, version := removalEventID, eventVersion
			rows[i].RemovedAt, rows[i].UpdatedAt, rows[i].RemovedByEventID, rows[i].RemovedVersion = &now, now, &event, &version
			tombstoned[i] = true
		}
	}
	if len(r.Users) > 0 && len(tombstoned) == 0 && stampsCoverExactly(stampedBy(rows, treeID, removalEventID), r.Users) &&
		s.tankHeld(treeID, removalEventID, r) {
		return rows, nil
	}
	if len(r.Users) == 0 && relocationsHeld(rows, treeID, r.Relocated) {
		return rows, nil
	}
	if len(tombstoned) != len(r.Users) {
		return nil, &RemovalMismatchError{TreeID: given, Users: r.Users, Matched: len(tombstoned)}
	}

	responsored := map[int]bool{}
	for _, m := range r.Responsored {
		if i := active(m.UserID); i >= 0 {
			sponsor := uuidKey(m.NewSponsorID)
			rows[i].SponsorID, rows[i].UpdatedAt = &sponsor, now
			responsored[i] = true
		}
	}
	if len(responsored) != len(r.Responsored) {
		return nil, fmt.Errorf("re-sponsoring %d recruits in tree %s updated %d active rows",
			len(r.Responsored), given, len(responsored))
	}

	if err := checkRelocationTargets(rows, treeID, r.Relocated); err != nil {
		return nil, err
	}
	relocated := map[int]bool{}
	for _, m := range r.Relocated {
		if i := active(m.UserID); i >= 0 {
			parent := uuidKey(m.ParentID)
			rows[i].ParentID, rows[i].Position, rows[i].Depth, rows[i].UpdatedAt = &parent, copyPointer(m.Position), m.Depth, now
			relocated[i] = true
		}
	}
	if len(relocated) != len(r.Relocated) {
		return nil, fmt.Errorf("relocating %d rows in tree %s updated %d active rows",
			len(r.Relocated), given, len(relocated))
	}

	if err := checkActiveSlots(rows, treeID); err != nil {
		return nil, err
	}
	return rows, nil
}

// checkRelocationTargets refuses a relocation that moves a row into a slot an
// active row of treeID holds before any relocation runs. A row that keeps its
// own slot passes. A relocation whose user has no active row is skipped.
func checkRelocationTargets(rows []TreeNodeRow, treeID string, relocated []RelocatedNode) error {
	type slot struct {
		parent   string
		position int
	}
	held := map[slot]string{}
	active := map[string]bool{}
	for _, n := range rows {
		if n.TreeID != treeID || n.RemovedAt != nil {
			continue
		}
		active[uuidKey(n.UserID)] = true
		if n.ParentID != nil && n.Position != nil {
			held[slot{uuidKey(*n.ParentID), *n.Position}] = n.UserID
		}
	}
	for _, m := range relocated {
		if !active[uuidKey(m.UserID)] || m.Position == nil {
			continue
		}
		holder, ok := held[slot{uuidKey(m.ParentID), *m.Position}]
		if ok && uuidKey(holder) != uuidKey(m.UserID) {
			return fmt.Errorf("%w: tree=%s parent=%s position=%d (held by %s, relocating %s)",
				ErrSlotConflict, treeID, m.ParentID, *m.Position, holder, m.UserID)
		}
	}
	return nil
}

// relocationsHeld reports whether every relocated user's active row of treeID
// already holds its parent, slot and depth.
func relocationsHeld(rows []TreeNodeRow, treeID string, relocated []RelocatedNode) bool {
	for _, m := range relocated {
		held := false
		for _, n := range rows {
			if n.TreeID != treeID || n.RemovedAt != nil || uuidKey(n.UserID) != uuidKey(m.UserID) {
				continue
			}
			samePosition := (n.Position == nil) == (m.Position == nil) && (n.Position == nil || *n.Position == *m.Position)
			held = n.ParentID != nil && *n.ParentID == uuidKey(m.ParentID) && samePosition && n.Depth == m.Depth
		}
		if !held {
			return false
		}
	}
	return true
}

// uuidKey returns id in canonical form, so two spellings of one uuid compare equal. An id
// that does not parse is returned unchanged.
func uuidKey(id string) string {
	if key, ok := platform.CanonicalUUID(id); ok {
		return key
	}
	return id
}

// uuidKeyPtr returns a new pointer to uuidKey of *id, or nil for nil.
func uuidKeyPtr(id *string) *string {
	if id == nil {
		return nil
	}
	key := uuidKey(*id)
	return &key
}

// stampedBy returns the rows of treeID that carry removalEventID's stamp.
func stampedBy(rows []TreeNodeRow, treeID, removalEventID string) []TreeNodeRow {
	var out []TreeNodeRow
	for _, row := range rows {
		if row.TreeID == treeID && row.RemovedByEventID != nil && *row.RemovedByEventID == removalEventID {
			out = append(out, row)
		}
	}
	return out
}

// idField is one id to check before a write, with the name a refusal reports.
type idField struct {
	name  string
	value string
}

// refuseNonUUID returns an error for the first field Postgres's uuid input
// would refuse.
func refuseNonUUID(op, treeID string, fields ...idField) error {
	for _, f := range fields {
		if _, ok := platform.CanonicalUUID(f.value); !ok {
			return fmt.Errorf("%s in tree %s: %s %q is not a UUID; nothing was written", op, treeID, f.name, f.value)
		}
	}
	return nil
}

// insertIDFields lists node's ids to check before an insert, other than the
// tree id.
func insertIDFields(node TreeNodeRow) []idField {
	fields := []idField{{"id", node.ID}, {"user_id", node.UserID}}
	if node.ParentID != nil {
		fields = append(fields, idField{"parent_id", *node.ParentID})
	}
	if node.SponsorID != nil {
		fields = append(fields, idField{"sponsor_id", *node.SponsorID})
	}
	return fields
}

// removalIDFields lists a removal's ids to check, other than the tree id.
func removalIDFields(r RemovalProjection, removalEventID string) []idField {
	fields := []idField{{"removal_event_id", removalEventID}}
	for _, u := range r.Users {
		fields = append(fields, idField{"removed user_id", u})
	}
	for _, m := range r.Responsored {
		fields = append(fields, idField{"re-sponsored user_id", m.UserID}, idField{"new_sponsor_id", m.NewSponsorID})
	}
	for _, m := range r.Relocated {
		fields = append(fields, idField{"relocated user_id", m.UserID}, idField{"relocated parent_id", m.ParentID})
	}
	for _, t := range r.Tanked {
		fields = append(fields, idField{"tanked user_id", t.UserID})
		if t.SponsorID != nil {
			fields = append(fields, idField{"tanked sponsor_id", *t.SponsorID})
		}
	}
	return fields
}

// intField is one integer to check before a write, with the name a refusal
// reports.
type intField struct {
	name  string
	value int
}

// refuseNonInt4 returns an error for the first field outside the range of
// Postgres's int4.
func refuseNonInt4(op, treeID string, fields ...intField) error {
	for _, f := range fields {
		if f.value < math.MinInt32 || f.value > math.MaxInt32 {
			return fmt.Errorf("%s in tree %s: %s %d is outside the int4 range; nothing was written",
				op, treeID, f.name, f.value)
		}
	}
	return nil
}

// insertIntFields lists node's integers to check before an insert.
func insertIntFields(node TreeNodeRow) []intField {
	fields := []intField{{"depth", node.Depth}}
	if node.Position != nil {
		fields = append(fields, intField{"position", *node.Position})
	}
	return fields
}

// relocationIntFields lists a removal's relocated positions and depths.
func relocationIntFields(r RemovalProjection) []intField {
	var fields []intField
	for _, m := range r.Relocated {
		if m.Position != nil {
			fields = append(fields, intField{"relocated position", *m.Position})
		}
		fields = append(fields, intField{"relocated depth", m.Depth})
	}
	return fields
}

// checkActiveSlots reports two active rows of treeID that claim one slot.
func checkActiveSlots(rows []TreeNodeRow, treeID string) error {
	type slot struct {
		parent   string
		position int
	}
	held := map[slot]string{}
	for _, n := range rows {
		if n.TreeID != treeID || n.RemovedAt != nil || n.ParentID == nil || n.Position == nil {
			continue
		}
		key := slot{uuidKey(*n.ParentID), *n.Position}
		if other, ok := held[key]; ok {
			return fmt.Errorf("%w: tree=%s parent=%s position=%d (held by %s and %s)",
				ErrSlotConflict, treeID, *n.ParentID, *n.Position, other, n.UserID)
		}
		held[key] = n.UserID
	}
	return nil
}

func (s *MemoryTreeStore) ProjectRejection(ctx context.Context, treeID, rejectedEventID, rejectionEventID string,
	eventVersion int64) error {
	given := treeID
	if err := checkEventVersion(given, eventVersion); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := refuseNonUUID("project rejection", given, idField{"tree_id", given}); err != nil {
		return err
	}
	treeID = uuidKey(treeID)
	if err := s.refuseBelow(treeID, given, eventVersion); err != nil {
		return err
	}
	if err := refuseNonUUID("project rejection", given, idField{"rejected_event_id", rejectedEventID},
		idField{"rejection_event_id", rejectionEventID}); err != nil {
		return err
	}
	rejectedEventID, rejectionEventID = uuidKey(rejectedEventID), uuidKey(rejectionEventID)
	now := time.Now()
	for i := range s.nodes {
		if s.nodes[i].TreeID == treeID && s.nodes[i].ID == rejectedEventID && s.nodes[i].RemovedAt == nil {
			s.nodes[i].RemovedAt = &now
			s.nodes[i].UpdatedAt = now
			s.nodes[i].RemovedVersion = &eventVersion
			s.nodes[i].RejectedByEventID = &rejectionEventID
		}
	}
	for i := range s.tank {
		if row := &s.tank[i]; row.treeID == treeID && row.leftByEventID != nil && *row.leftByEventID == rejectedEventID {
			row.leftAt, row.leftByEventID = nil, nil
		}
	}
	s.advance(treeID, eventVersion)
	return nil
}

func (s *MemoryTreeStore) ProjectTankDrop(ctx context.Context, treeID, userID, eventID string, eventVersion int64) error {
	given := treeID
	if err := checkEventVersion(given, eventVersion); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := refuseNonUUID("project tank drop", given, idField{"tree_id", given}); err != nil {
		return err
	}
	treeID = uuidKey(treeID)
	if err := s.refuseBelow(treeID, given, eventVersion); err != nil {
		return err
	}
	if err := refuseNonUUID("project tank drop", given, idField{"user_id", userID},
		idField{"event_id", eventID}); err != nil {
		return err
	}
	userID, eventID = uuidKey(userID), uuidKey(eventID)
	for i := range s.tank {
		row := &s.tank[i]
		if row.treeID == treeID && row.userID == userID && row.leftByEventID != nil && *row.leftByEventID == eventID {
			s.advance(treeID, eventVersion)
			return nil
		}
	}
	for i := range s.tank {
		if row := &s.tank[i]; row.treeID == treeID && row.userID == userID && row.leftAt == nil {
			now := time.Now()
			row.leftAt, row.leftByEventID = &now, &eventID
			s.advance(treeID, eventVersion)
			return nil
		}
	}
	return fmt.Errorf("%w: user %s in tree %s, event %s", ErrNoActiveTankEntry, userID, given, eventID)
}

func (s *MemoryTreeStore) HoldingTank(ctx context.Context, treeID string, sponsorID *string, order TankOrder) ([]TankEntry, error) {
	if err := refuseNilOrder(treeID, order); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	treeID, sponsorID = uuidKey(treeID), uuidKeyPtr(sponsorID)
	var entries []TankEntry
	for _, row := range s.tank {
		if row.treeID != treeID || row.leftAt != nil {
			continue
		}
		e := TankEntry{UserID: row.userID, EnrolledAt: row.enrolledAt.Unix(),
			FirstPlacedVersion: copyPointer(row.firstPlacedVersion), EnteredVersion: row.enteredVersion}
		if row.sponsorID != nil {
			e.SponsorID = *row.sponsorID
		}
		if sponsorID != nil && e.SponsorID != *sponsorID {
			continue
		}
		entries = append(entries, e)
	}
	return SortTank(entries, order), nil
}

func (s *MemoryTreeStore) InHoldingTank(ctx context.Context, treeID, userID string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	treeID, userID = uuidKey(treeID), uuidKey(userID)
	return slices.ContainsFunc(s.tank, func(row tankRow) bool {
		return row.treeID == treeID && row.userID == userID && row.leftAt == nil
	}), nil
}

func (s *MemoryTreeStore) TankEnrollment(ctx context.Context, treeID, userID string) (time.Time, bool, error) {
	if err := ctx.Err(); err != nil {
		return time.Time{}, false, err
	}
	treeID, userID = uuidKey(treeID), uuidKey(userID)
	for _, row := range s.tank {
		if row.treeID == treeID && row.userID == userID && row.leftAt == nil {
			return row.enrolledAt.UTC(), true, nil
		}
	}
	return time.Time{}, false, nil
}

func (s *MemoryTreeStore) TankedBy(ctx context.Context, treeID, eventID string) ([]TankedUser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	treeID, eventID = uuidKey(treeID), uuidKey(eventID)
	var out []TankedUser
	for _, row := range s.tank {
		if row.treeID == treeID && row.enteredByEventID == eventID {
			out = append(out, TankedUser{UserID: row.userID, SponsorID: copyPointer(row.sponsorID), EnrolledAt: row.enrolledAt.UTC()})
		}
	}
	slices.SortFunc(out, func(a, b TankedUser) int { return strings.Compare(a.UserID, b.UserID) })
	return out, nil
}

func (s *MemoryTreeStore) SponsorOf(ctx context.Context, treeID, userID string) (string, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	treeID, userID = uuidKey(treeID), uuidKey(userID)
	var latest *TreeNodeRow
	for i, row := range s.nodes {
		if row.TreeID != treeID || row.UserID != userID || row.RejectedByEventID != nil {
			continue
		}
		if latest == nil || row.PlacedVersion > latest.PlacedVersion {
			latest = &s.nodes[i]
		}
	}
	if latest != nil && latest.SponsorID != nil {
		return *latest.SponsorID, true, nil
	}
	for _, row := range s.tank {
		if row.treeID == treeID && row.userID == userID && row.leftAt == nil && row.sponsorID != nil {
			return *row.sponsorID, true, nil
		}
	}
	return "", false, nil
}

// refuseBelow refuses an event version below 1, or below the tree's projected
// version. given is the tree id as the caller spelled it, which the refusal
// reports.
func (s *MemoryTreeStore) refuseBelow(treeID, given string, eventVersion int64) error {
	if err := checkEventVersion(given, eventVersion); err != nil {
		return err
	}
	if projected := s.projected[treeID]; eventVersion < projected {
		return &ProjectionRefusedError{TreeID: given, EventVersion: eventVersion, ProjectedVersion: projected}
	}
	return nil
}

// advance records eventVersion as the tree's projected version when it is
// higher than the one recorded.
func (s *MemoryTreeStore) advance(treeID string, eventVersion int64) {
	if s.projected == nil {
		s.projected = map[string]int64{}
	}
	if eventVersion > s.projected[treeID] {
		s.projected[treeID] = eventVersion
	}
}
