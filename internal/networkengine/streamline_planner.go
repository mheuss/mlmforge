package networkengine

import (
	"context"
	"fmt"
	"slices"
)

// streamlinePlanner plans one streamline's changes from what its engine holds.
type streamlinePlanner struct {
	engine    StreamlineEngine
	structure string
	policy    StreamlinePolicy
}

// streamlineJoin is a request to add a person.
type streamlineJoin struct {
	UserID     string
	SponsorID  string  // "" names no sponsor
	StreamID   *uint32 // nil lets the policy choose
	EnrolledAt int64   // Unix seconds
}

// PlanJoin plans adding a person, and checks the plan.
func (p streamlinePlanner) PlanJoin(ctx context.Context, req streamlineJoin) ([]StreamStep, error) {
	userID, err := nonNilRequestID("user_id", req.UserID)
	if err != nil {
		return nil, err
	}
	user, sponsor, asked := userID.String(), "", []string{userID.String()}
	if req.SponsorID != "" {
		sponsorID, err := requestID("sponsor_id", req.SponsorID)
		if err != nil {
			return nil, err
		}
		sponsor = sponsorID.String()
		asked = append(asked, sponsor)
	}
	view, err := p.engine.GetStreamlineView(ctx, p.structure, asked, false)
	if err != nil {
		return nil, err
	}
	if _, found := view.person(user); found {
		return nil, refusedAs(RefusalPersonAlreadyInStreamline, fmt.Errorf("person %s is already in the streamline", user))
	}
	sponsorPerson, found := view.person(sponsor)
	switch {
	case sponsor != "" && !found:
		return nil, refusedAs(RefusalSponsorNotInStreamline, fmt.Errorf("sponsor %s is not in the streamline", sponsor))
	case view.MemberCount == 0:
		if req.StreamID != nil {
			if _, err := p.policy.Streams.ChooseStream(StreamlinePerson{}, req.StreamID, noStreams); err != nil {
				return nil, err
			}
		}
		return p.checked(ctx, []StreamStep{openStreams(user, view.NextStreamID, 1, req.EnrolledAt)}, stepRuleStreamIDsExhausted)
	case sponsor == "":
		return nil, refusedAs(RefusalSponsorRequired, fmt.Errorf("person %s names no sponsor; the streamline holds %d people", user, view.MemberCount))
	}
	join := StreamStep{Kind: StreamStepJoin, UserID: user, SponsorID: &sponsor, EnrolledAt: req.EnrolledAt}
	join.StreamID, err = p.policy.Streams.ChooseStream(sponsorPerson, req.StreamID, streamLookupFunc(func(id uint32) (bool, error) {
		return p.hasStream(ctx, view, join, id)
	}))
	if err != nil {
		return nil, err
	}
	return p.checked(ctx, []StreamStep{join})
}

// noStreams looks up streams in a streamline nobody is in.
var noStreams = streamLookupFunc(func(uint32) (bool, error) { return false, nil })

// hasStream says whether the streamline holds stream id. It asks the engine only
// when the next stream ID does not settle it, by checking join against the stream.
func (p streamlinePlanner) hasStream(ctx context.Context, view *StreamlineView, join StreamStep, id uint32) (bool, error) {
	if id == 0 || id >= view.NextStreamID {
		return false, nil
	}
	join.StreamID = id
	err := p.engine.CheckStreamChange(ctx, p.structure, []StreamStep{join})
	if brokenStepRule(err) == stepRuleStreamNotFound {
		return false, nil
	}
	return err == nil, err
}

// PlanRemove plans taking a person out of every stream, and checks the plan.
func (p streamlinePlanner) PlanRemove(ctx context.Context, userID string) ([]StreamStep, error) {
	leaver, _, err := p.load(ctx, userID, true)
	if err != nil {
		return nil, err
	}
	var steps []StreamStep
	if len(leaver.Recruits) > 0 {
		sponsor, err := p.policy.Sponsors.ChooseSponsor(leaver)
		if err != nil {
			return nil, err
		}
		steps = append(steps, StreamStep{Kind: StreamStepSetSponsor, UserIDs: leaver.Recruits, SponsorID: sponsor})
	}
	steps = append(steps, StreamStep{Kind: StreamStepLeave, UserID: leaver.UserID})
	return p.checked(ctx, append(steps, p.policy.Exit.PlanExit(leaver)...))
}

// PlanAllowance plans moving a person to total streams, and checks the plan. It
// returns no steps when nothing has to change.
func (p streamlinePlanner) PlanAllowance(ctx context.Context, userID string, total uint32, at int64) ([]StreamStep, error) {
	if err := p.policy.Allowance.CheckTotal(total); err != nil {
		return nil, err
	}
	person, nextStreamID, err := p.load(ctx, userID, false)
	if err != nil {
		return nil, err
	}
	steps := p.policy.Allowance.PlanTotal(person, total, nextStreamID, at)
	if len(steps) == 0 {
		return nil, nil
	}
	return p.checked(ctx, steps, stepRuleStreamIDsExhausted, stepRuleTooManyStreamsOpened)
}

// load reads one person, and refuses one who is not in the streamline.
func (p streamlinePlanner) load(ctx context.Context, userID string, includeRecruits bool) (StreamlinePerson, uint32, error) {
	id, err := requestID("user_id", userID)
	if err != nil {
		return StreamlinePerson{}, 0, err
	}
	view, err := p.engine.GetStreamlineView(ctx, p.structure, []string{id.String()}, includeRecruits)
	if err != nil {
		return StreamlinePerson{}, 0, err
	}
	person, found := view.person(id.String())
	if !found {
		return StreamlinePerson{}, 0, refusedAs(RefusalPersonNotInStreamline, fmt.Errorf("person %s is not in the streamline", id))
	}
	return person, view.NextStreamID, nil
}

// checked returns steps once the engine accepts them. A refusal under one of
// rules gets that rule's code, and any other error keeps none.
func (p streamlinePlanner) checked(ctx context.Context, steps []StreamStep, rules ...string) ([]StreamStep, error) {
	if err := p.engine.CheckStreamChange(ctx, p.structure, steps); err != nil {
		return nil, codeStepRefusal(err, streamStepCodesFor(rules...))
	}
	return steps, nil
}

// person returns the view's entry for userID.
func (v *StreamlineView) person(userID string) (StreamlinePerson, bool) {
	i := slices.IndexFunc(v.People, func(p StreamlinePerson) bool { return p.UserID == userID })
	if i < 0 {
		return StreamlinePerson{}, false
	}
	return v.People[i], true
}
