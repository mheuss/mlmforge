package config

import "fmt"

// StreamlineSettings are the settings a plan gives one streamline structure.
type StreamlineSettings struct {
	AssignmentMode      AssignmentMode
	PerEnrollmentChoice bool
	FreezeOnDemotion    FreezeOnDemotion
}

// StreamlineSettings returns the settings of the streamline structure id. It
// refuses a structure whose plan does not state them.
func (p *CompensationPlan) StreamlineSettings(id PlanStructureID) (StreamlineSettings, error) {
	for i := range p.Structures {
		s := &p.Structures[i]
		if s.ID != id {
			continue
		}
		if s.Type != "streamline" {
			return StreamlineSettings{}, fmt.Errorf("plan structure %s has type %q, not \"streamline\"", id, s.Type)
		}
		c, ok := s.resolvedCommission.(*StreamlineCommission)
		if !ok {
			return StreamlineSettings{}, fmt.Errorf("plan structure %s holds commission settings of type %T", id, s.resolvedCommission)
		}
		if c.Streams == nil {
			return StreamlineSettings{}, fmt.Errorf("plan structure %s (%s) has no streams block; "+
				"it has to state assignment_mode, per_enrollment_choice and freeze_on_demotion", id, quoteKey(s.Name))
		}
		return StreamlineSettings{AssignmentMode: c.Streams.AssignmentMode, PerEnrollmentChoice: c.Streams.PerEnrollmentChoice,
			FreezeOnDemotion: c.Streams.FreezeOnDemotion}, nil
	}
	return StreamlineSettings{}, fmt.Errorf("the plan has no structure %s", id)
}
