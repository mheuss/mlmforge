package networkengine

import (
	"fmt"

	"github.com/mlmforge/mlmforge/internal/config"
)

// The ways a streamline can choose a stream for a new person.
const (
	AssignmentSponsorStream = "sponsor_stream"
	AssignmentRoundRobin    = "round_robin"
)

// maxStreamAllowance is the highest total an allowance can name.
const maxStreamAllowance = 65_536

// StreamlineSettings are the placement settings a streamline was created with.
type StreamlineSettings struct {
	AssignmentMode         string
	EnrollmentStreamChoice bool
	FreezeOnDemotion       config.FreezeOnDemotion
}

// StreamChooser picks the stream a new person joins.
type StreamChooser interface {
	// ChooseStream picks from sponsor's streams, which must be in the order the sponsor was seated.
	// chosen is the stream the request names, or nil.
	ChooseStream(sponsor StreamlinePerson, chosen *uint32, held StreamLookup) (uint32, error)
}

// StreamLookup says whether a stream ID is one the structure holds.
type StreamLookup interface {
	HasStream(streamID uint32) (bool, error)
}

// StreamExit plans what happens to a leaver's streams once they have left.
type StreamExit interface {
	PlanExit(leaver StreamlinePerson) []StreamStep
}

// RecruitSponsors chooses who sponsors a leaver's recruits.
type RecruitSponsors interface {
	// ChooseSponsor needs a leaver with recruits. It returns nil when they have no sponsor left.
	ChooseSponsor(leaver StreamlinePerson) (*string, error)
}

// StreamAllowance plans a change to how many streams a person may hold.
type StreamAllowance interface {
	// CheckTotal refuses a total no person may have.
	CheckTotal(total uint32) error
	// PlanTotal plans person's move to total. New streams start at nextStreamID.
	PlanTotal(person StreamlinePerson, total, nextStreamID uint32, at int64) []StreamStep
}

// StreamlinePolicy is one set of streamline placement rules.
type StreamlinePolicy struct {
	Name      string
	Streams   StreamChooser
	Exit      StreamExit
	Sponsors  RecruitSponsors
	Allowance StreamAllowance
}

// resolveStreamlinePolicy returns the policy for a streamline's recorded settings.
func resolveStreamlinePolicy(s StreamlineSettings) (StreamlinePolicy, error) {
	streams := v1StreamChooser{choiceAllowed: s.EnrollmentStreamChoice}
	switch s.AssignmentMode {
	case AssignmentSponsorStream:
		streams.pick = firstSeat
	case AssignmentRoundRobin:
		streams.pick = smallestStream
	default:
		return StreamlinePolicy{}, fmt.Errorf("streamline settings: assignment mode %q is unknown", s.AssignmentMode)
	}
	allowance := v1StreamAllowance{limit: maxStreamAllowance}
	switch s.FreezeOnDemotion {
	case config.FreezeOnDemotionFreezeOwner:
		allowance.freezes = true
	case config.FreezeOnDemotionNoEffect:
	default:
		return StreamlinePolicy{}, fmt.Errorf("streamline settings: freeze on demotion %q is unknown", s.FreezeOnDemotion)
	}
	return StreamlinePolicy{Name: policyNameV1, Streams: streams, Exit: v1StreamExit{}, Sponsors: v1RecruitSponsors{}, Allowance: allowance}, nil
}

// streamLookupFunc is a StreamLookup from a function.
type streamLookupFunc func(streamID uint32) (bool, error)

// HasStream calls f.
func (f streamLookupFunc) HasStream(streamID uint32) (bool, error) { return f(streamID) }

// withheld says whether a seat is in a stream its holder owns and that is frozen.
func (s StreamSeat) withheld() bool { return s.Owned && s.Frozen }
