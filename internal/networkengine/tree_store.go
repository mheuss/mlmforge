package networkengine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"
)

// TreeNodeRow represents a row in the tree_nodes adjacency table.
//
// CreatedAt and UpdatedAt are owned by the store.
type TreeNodeRow struct {
	ID               string
	TreeID           string
	UserID           string
	ParentID         *string
	SponsorID        *string
	Position         *int
	Depth            int
	EnrolledAt       time.Time // an instant, kept to the microsecond
	CreatedAt        time.Time
	UpdatedAt        time.Time
	RemovedAt        *time.Time
	RemovedByEventID *string
	// The stream versions of the events that placed and tombstoned the row.
	PlacedVersion  int64
	RemovedVersion *int64
	// The rejection that tombstoned the row, when one did.
	RejectedByEventID *string
}

// PersonRows is what the store holds about one user in one tree.
type PersonRows struct {
	Version  int64         // the tree's projected version, 0 when it has no projection row
	Node     *TreeNodeRow  // the user's active row, nil when they have none
	Children []TreeNodeRow // active rows directly below the user, by slot, then enrollment time, then user ID
	Tank     *TankWait     // the user's active holding-tank entry, nil when they have none
}

// TankWait is one user's active holding-tank entry.
type TankWait struct {
	SponsorID *string // nil when the entry records none
	EnteredAt time.Time
}

// tankRow represents a row in the holding_tank table.
type tankRow struct {
	treeID             string
	userID             string
	entryReason        string
	sponsorID          *string
	enrolledAt         time.Time
	placedVersion      *int64
	firstPlacedVersion *int64
	enteredVersion     int64
	enteredAt          time.Time
	enteredByEventID   string
	leftAt             *time.Time
	leftByEventID      *string
}

// RemovalProjection is what one nodes_changed event changes in the store.
type RemovalProjection struct {
	Users       []string
	Responsored []Responsored
	Relocated   []RelocatedNode
	Tanked      []TankedUser
	EnteredAt   time.Time // when the tanked users entered the tank
}

// checkChangeUsers refuses a projection that names no users and is not a move.
func checkChangeUsers(given string, r RemovalProjection) error {
	if len(r.Users) > 0 {
		return nil
	}
	if len(r.Relocated) == 0 {
		return fmt.Errorf("project removal in tree %s: the removal names no users", given)
	}
	if len(r.Responsored) > 0 || len(r.Tanked) > 0 {
		return fmt.Errorf("project change in tree %s: the change names no users, %d re-sponsored and %d tanked",
			given, len(r.Responsored), len(r.Tanked))
	}
	return nil
}

// TankedUser is one user a removal sends to the holding tank.
type TankedUser struct {
	UserID     string
	SponsorID  *string
	EnrolledAt time.Time
}

// RelocatedNode is where a removal leaves one surviving user. Position is nil
// in a unilevel tree.
type RelocatedNode struct {
	UserID   string
	ParentID string
	Position *int
	Depth    int
}

// TreeStore is the repository interface for tree node persistence.
// The adjacency table is a read model projected from events. The Rust
// engine is the runtime authority for topology queries.
type TreeStore interface {
	// GetNode returns a single active node by tree and user ID.
	GetNode(ctx context.Context, treeID, userID string) (*TreeNodeRow, error)

	// GetNodeIncludingRemoved returns a node by tree and user ID whether or
	// not it is soft-deleted. An active row wins over any tombstone. Among
	// tombstones the latest removed_at wins, and on equal removed_at the
	// highest id wins. The id order is defined only for canonical hyphenated
	// UUIDs.
	GetNodeIncludingRemoved(ctx context.Context, treeID, userID string) (*TreeNodeRow, error)

	// GetChildren returns active children of a parent node.
	GetChildren(ctx context.Context, treeID, parentUserID string) ([]TreeNodeRow, error)

	// GetByTree returns all active nodes in a tree.
	GetByTree(ctx context.Context, treeID string) ([]TreeNodeRow, error)

	// GetByTreeDepthOrdered returns all active nodes in a tree ordered by
	// depth ascending, then enrolled_at.
	//
	// Rows tying on depth and enrollment time have no defined order.
	//
	// idx_tree_nodes_depth(tree_id, depth) backs the leading key, so the cost
	// is a sort within each depth group.
	GetByTreeDepthOrdered(ctx context.Context, treeID string) ([]TreeNodeRow, error)

	// ProjectedVersion returns the stream version the tree's rows reflect.
	// found is false when the tree has no projection row.
	ProjectedVersion(ctx context.Context, treeID string) (version int64, found bool, err error)

	// ProjectedRows returns the tree's projected version and its active rows,
	// read together, with the rows ordered as GetByTreeDepthOrdered orders them.
	// found is false when the tree has no projection row.
	ProjectedRows(ctx context.Context, treeID string) (version int64, found bool, rows []TreeNodeRow, err error)

	// ReadPerson returns what the store holds about one user in a tree, read
	// together with the tree's projected version.
	ReadPerson(ctx context.Context, treeID, userID string) (PersonRows, error)

	// ProjectInsert inserts the row that the event at eventVersion projects,
	// closes the user's active holding-tank entry, and records eventVersion as
	// the tree's projected version. All of it lands or none of it does.
	ProjectInsert(ctx context.Context, node TreeNodeRow, eventVersion int64) error

	// ProjectChange tombstones each removed user's row and stamps the event on
	// it, repoints the re-sponsored recruits, moves the relocated rows and
	// enters the tanked users in the holding tank, for the nodes_changed event
	// at eventVersion. It records eventVersion as the tree's projected version.
	// All of it lands or none of it does.
	ProjectChange(ctx context.Context, treeID string, r RemovalProjection, removalEventID string, eventVersion int64) error

	// ProjectRejection soft-deletes the tree's active row whose ID is
	// rejectedEventID, stamps it with rejectionEventID, reopens the
	// holding-tank entry that event closed, and records eventVersion as the
	// tree's projected version.
	ProjectRejection(ctx context.Context, treeID, rejectedEventID, rejectionEventID string, eventVersion int64) error

	// ProjectTankDrop closes the user's active holding-tank entry for the drop
	// event at eventVersion, and records eventVersion as the tree's projected
	// version. All of it lands or none of it does.
	ProjectTankDrop(ctx context.Context, treeID, userID, eventID string, eventVersion int64) error

	// HoldingTank returns the tree's active holding-tank entries in order's
	// listing order. A non-nil sponsorID keeps only that sponsor's entries.
	HoldingTank(ctx context.Context, treeID string, sponsorID *string, order TankOrder) ([]TankEntry, error)

	// InHoldingTank reports whether the user has an active holding-tank entry in
	// the tree.
	InHoldingTank(ctx context.Context, treeID, userID string) (bool, error)

	// TankEnrollment returns the enrolled_at of the user's active holding-tank
	// entry in the tree. found is false when the user has none.
	TankEnrollment(ctx context.Context, treeID, userID string) (enrolledAt time.Time, found bool, err error)

	// TankedBy returns the users the event eventID sent to the tree's holding
	// tank, ordered by user ID. It includes users who have left it since.
	TankedBy(ctx context.Context, treeID, eventID string) ([]TankedUser, error)

	// SponsorOf returns the sponsor the user's latest placement in the tree
	// records, counting removed placements and skipping rejected ones. When that
	// names no sponsor, it returns the active holding-tank entry's. found is
	// false when neither names a sponsor.
	SponsorOf(ctx context.Context, treeID, userID string) (sponsorID string, found bool, err error)
}

// ProjectionRefusedError reports a projection whose event version was below
// the tree's projected version.
type ProjectionRefusedError struct {
	TreeID           string
	EventVersion     int64
	ProjectedVersion int64
}

func (e *ProjectionRefusedError) Error() string {
	return fmt.Sprintf("tree %s has projected version %d; the event at version %d was not projected",
		e.TreeID, e.ProjectedVersion, e.EventVersion)
}

// checkEventVersion refuses an event version below 1.
func checkEventVersion(treeID string, eventVersion int64) error {
	if eventVersion < 1 {
		return fmt.Errorf("tree %s was given event version %d, below 1; nothing was written", treeID, eventVersion)
	}
	return nil
}

// refuseNilOrder refuses a holding-tank read given no listing order.
func refuseNilOrder(treeID string, order TankOrder) error {
	if order == nil {
		return fmt.Errorf("read the holding tank of tree %s: the read was given no tank order", treeID)
	}
	return nil
}

// refuseRemovalFields refuses a row given to an insert already carrying a
// removal.
func refuseRemovalFields(node TreeNodeRow) error {
	if node.RemovedAt == nil && node.RemovedByEventID == nil {
		return nil
	}
	return fmt.Errorf("%w: removed_at set=%t removed_by_event_id set=%t for tree=%s user=%s id=%s",
		ErrInsertCarriesRemoval, node.RemovedAt != nil, node.RemovedByEventID != nil, node.TreeID, node.UserID, node.ID)
}

// stampsCoverExactly reports whether the users on stamped and users are the
// same multiset, compared by uuid value.
func stampsCoverExactly(stamped []TreeNodeRow, users []string) bool {
	got := make([]string, len(stamped))
	for i, row := range stamped {
		got[i] = row.UserID
	}
	return sameUsers(got, users)
}

// sameUsers reports whether a and b are the same multiset, compared by uuid
// value.
func sameUsers(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	keys := func(users []string) []string {
		out := make([]string, len(users))
		for i, u := range users {
			out[i] = uuidKey(u)
		}
		slices.Sort(out)
		return out
	}
	return slices.Equal(keys(a), keys(b))
}

// tankedIDs lists the users of tanked.
func tankedIDs(tanked []TankedUser) []string {
	out := make([]string, len(tanked))
	for i, t := range tanked {
		out[i] = t.UserID
	}
	return out
}

// The conditions an insert can be refused for, and one the consumer raises
// after reading the row an insert reported. Sentinels rather than structs
// because the caller branches on which one and needs nothing else from them.
var (
	// ErrNodeAlreadyProjected reports an insert that matched an existing row
	// on the event id. Whether that row is the one this event wrote, and
	// whether it is still active, are not known here.
	ErrNodeAlreadyProjected = errors.New("insert affected no rows; a row with this event id exists")

	// ErrActiveUserConflict reports a different event already placing this
	// user in this tree.
	ErrActiveUserConflict = errors.New("an active row already places this user in this tree")

	// ErrSlotConflict reports a different event already holding this parent
	// and position.
	ErrSlotConflict = errors.New("an active row already holds this parent and position")

	// ErrRootConflict reports an active depth-0 row already rooting this tree.
	ErrRootConflict = errors.New("an active row already roots this tree")

	// ErrTankConflict reports an active holding-tank entry already holding this
	// user in this tree.
	ErrTankConflict = errors.New("an active holding-tank entry already holds this user in this tree")

	// ErrInsertCarriesRemoval reports a row given to an insert with removed_at
	// or removed_by_event_id already set.
	ErrInsertCarriesRemoval = errors.New("the row to insert carries a removal")

	// ErrReplayedPlacement reports an event that carries no active row for its
	// tree and user.
	ErrReplayedPlacement = errors.New("no active row for this tree and user carries this event")

	// ErrNoActiveTankEntry reports a tank drop that found no active
	// holding-tank entry for its user, and no entry it had already left.
	ErrNoActiveTankEntry = errors.New("no active holding-tank entry for this user, and none left by this event")

	// ErrUnprojectableEvent reports an event refused for what it carries.
	ErrUnprojectableEvent = errors.New("the event cannot be projected as written")
)

// unprojectableEventError marks err as ErrUnprojectableEvent and keeps err's
// text.
type unprojectableEventError struct{ err error }

func (e *unprojectableEventError) Error() string        { return e.err.Error() }
func (e *unprojectableEventError) Unwrap() error        { return e.err }
func (e *unprojectableEventError) Is(target error) bool { return target == ErrUnprojectableEvent }

// unprojectable marks err as ErrUnprojectableEvent.
func unprojectable(err error) error { return &unprojectableEventError{err: err} }

// RemovalMismatchError reports a removal whose tombstone matched a different
// number of active rows than the users it names.
type RemovalMismatchError struct {
	TreeID  string
	Users   []string
	Matched int
}

func (e *RemovalMismatchError) Error() string {
	return fmt.Sprintf("tombstoning removed users %v in tree %s matched %d of %d active rows",
		e.Users, e.TreeID, e.Matched, len(e.Users))
}

// TankMismatchError reports a removal that entered a different number of
// holding-tank rows than the users it sends there.
type TankMismatchError struct {
	TreeID  string
	Users   int
	Entered int
}

func (e *TankMismatchError) Error() string {
	return fmt.Sprintf("entering %d users in the holding tank of tree %s wrote %d rows", e.Users, e.TreeID, e.Entered)
}
