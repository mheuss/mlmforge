package config

import (
	"cmp"
	"fmt"
)

const (
	boardPlanType          = "board_plan"
	defaultMaxCascadeDepth = 10
)

// BoardPlanSettings are the settings a plan gives one board plan structure.
type BoardPlanSettings struct {
	Width             uint8
	Height            uint8
	ReEntryEnabled    bool
	ReEntryPosition   string
	MaxCascadeDepth   uint32
	MaxSeatsPerPerson uint8
}

// BoardPlanSettings returns the settings of the board plan structure id, with
// defaults for the ones the plan leaves out.
func (p *CompensationPlan) BoardPlanSettings(id PlanStructureID) (BoardPlanSettings, error) {
	for i := range p.Structures {
		s := &p.Structures[i]
		if s.ID != id {
			continue
		}
		if s.Type != boardPlanType {
			return BoardPlanSettings{}, fmt.Errorf("plan structure %s has type %q, not %q", id, s.Type, boardPlanType)
		}
		c, ok := s.resolvedCommission.(*BoardPlanCommission)
		if !ok || s.Structure == nil {
			return BoardPlanSettings{}, fmt.Errorf("plan structure %s holds commission settings of type %T and structure settings %v",
				id, s.resolvedCommission, s.Structure)
		}
		return BoardPlanSettings{
			Width: s.Structure.Width, Height: s.Structure.Height,
			ReEntryEnabled: c.BoardCycling.ReEntryEnabled, ReEntryPosition: c.BoardCycling.ReEntryPosition,
			MaxCascadeDepth:   cmp.Or(c.BoardCycling.MaxCascadeDepth, defaultMaxCascadeDepth),
			MaxSeatsPerPerson: s.Structure.seatsPerPerson(),
		}, nil
	}
	return BoardPlanSettings{}, fmt.Errorf("the plan has no structure %s", id)
}
