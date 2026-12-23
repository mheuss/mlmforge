package networkengine

import "fmt"

// ViewNode is one node of a TreeView.
type ViewNode struct {
	UserID     string
	ParentID   string // "" for the tree's root and for a node outside the subtree
	Position   *int
	Depth      uint32
	SponsorID  string // "" when the node has no sponsor
	EnrolledAt int64
	Children   []string // in the tree's child order
	Sponsored  []string // in sponsored-list order
	InSubtree  bool
}

// TreeView is a read-only view of part of a tree, for planning one write.
type TreeView interface {
	Node(userID string) (ViewNode, bool)
	Width() int // the matrix width, 0 for unilevel and binary
}

// SlotChooser picks the parent and slot for a new node.
type SlotChooser interface {
	ChooseSlot(v TreeView, sponsorID string) (parentID string, position int, err error)
}

// RemovalMode names how a removal treats the removed user's downline.
type RemovalMode string

// The removal modes.
const (
	RemovalAttach          RemovalMode = "attach"
	RemovalPromoteEarliest RemovalMode = "promote_earliest"
	RemovalHoldingTank     RemovalMode = "holding_tank"
)

// RemovalPlanner plans the change set that removes one user.
type RemovalPlanner interface {
	PlanRemoval(v TreeView, userID string, mode RemovalMode, sponsors SponsorChooser) ([]ChangeStep, error)
}

// SponsorHistory reads the last sponsor a tree recorded for a user, departed users included.
type SponsorHistory interface {
	SponsorOf(userID string) (sponsorID string, found bool, err error)
}

// SponsorChooser picks a new sponsor for a recruit whose sponsor is leaving.
type SponsorChooser interface {
	ChooseSponsor(v TreeView, h SponsorHistory, recruitID string, leaving map[string]bool) (string, error)
}

// TreeMembership reports whether a user is in a tree.
type TreeMembership interface {
	InTree(userID string) (bool, error)
}

// TankMembership reports whether a user has an active entry in a tree's holding tank.
type TankMembership interface {
	InTank(userID string) (bool, error)
}

// TankSponsorChooser picks the sponsor of a user leaving the holding tank.
// skipWaiting allows it to pass a sponsor who is in the tank.
type TankSponsorChooser interface {
	ChooseTankSponsor(m TreeMembership, t TankMembership, h SponsorHistory, userID string, skipWaiting bool) (string, error)
}

// TakenSlots reads which slots under a parent hold a live child.
type TakenSlots interface {
	TakenSlots(parentID string) ([]int, error)
}

// TankEntry is one holding-tank entry, as tank order reads it.
type TankEntry struct {
	UserID             string
	SponsorID          string
	EnrolledAt         int64
	FirstPlacedVersion *int64
	EnteredVersion     int64
}

// TankOrder reports whether a lists before b.
type TankOrder func(a, b TankEntry) bool

// Policy holds the placement decisions for one tree.
type Policy struct {
	Name         string
	Slots        SlotChooser
	Removal      RemovalPlanner
	Sponsors     SponsorChooser
	TankSponsors TankSponsorChooser
	Tank         TankOrder
}

// Policy refusal codes.
const (
	policyCodeCannotRemoveRoot          = "CANNOT_REMOVE_ROOT"
	policyCodeRemovalDownlineDoesNotFit = "REMOVAL_DOWNLINE_DOES_NOT_FIT"
	policyCodeSponsorlessWithRecruits   = "SPONSORLESS_WITH_RECRUITS"
	policyCodePositionRequired          = "POSITION_REQUIRED"
	policyCodeUserInHoldingTank         = "USER_IN_HOLDING_TANK"
	policyCodeNoSurvivingSponsor        = "NO_SURVIVING_SPONSOR"
	policyCodeUserNotInHoldingTank      = "USER_NOT_IN_HOLDING_TANK"
	policyCodeSponsorNotInTree          = "SPONSOR_NOT_IN_TREE"
	policyCodeSponsorInHoldingTank      = "SPONSOR_IN_HOLDING_TANK"
)

// PolicyRefusal is a placement policy's refusal of a write.
type PolicyRefusal struct {
	Code    string
	Message string
}

func (e *PolicyRefusal) Error() string {
	return fmt.Sprintf("placement policy refused [%s]: %s", e.Code, e.Message)
}

// positionText renders an optional position for a message.
func positionText(p *int) string {
	if p == nil {
		return "null"
	}
	return fmt.Sprint(*p)
}
