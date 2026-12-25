package networkengine

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/config"
)

// CarryChoice is what a person chose for volume that was carried on another
// saved structure.
type CarryChoice string

const (
	// CarryKeep uses the volume of each position the run's saved structure holds.
	CarryKeep CarryChoice = "keep"
	// CarryDrop uses none of the volume.
	CarryDrop CarryChoice = "drop"
)

// CarryInputs is what PlanCarry decides from.
type CarryInputs struct {
	// Carried is the volume that the earlier period's run carried.
	Carried []CarriedVolume
	// Structures is the set the run will use.
	Structures RunSet
	// Choices holds a choice for each plan structure that needs one.
	Choices map[config.PlanStructureID]CarryChoice
	// Held lists the positions in a saved structure. CarryKeep needs the list of
	// the saved structure the run will use.
	Held map[uuid.UUID][]string
}

// CarryPlan is the carried volume a run uses, and the volume it does not use.
type CarryPlan struct {
	plannedFor map[config.PlanStructureID]uuid.UUID
	use        map[config.PlanStructureID]map[string]LegVolumesDTO
	decided    map[config.PlanStructureID]CarryDecision
}

// CarryDecision is a choice and the volume it left unused.
type CarryDecision struct {
	Choice  CarryChoice
	NotUsed CarriedVolume
}

// Use returns the volume to send as a binary structure's carry-forward.
func (p CarryPlan) Use(id config.PlanStructureID) map[string]LegVolumesDTO {
	return maps.Clone(p.use[id])
}

// decision returns a copy of the decision for a plan structure, or nil.
func (p CarryPlan) decision(id config.PlanStructureID) *CarryDecision {
	d, ok := p.decided[id]
	if !ok {
		return nil
	}
	return copyDecision(&d)
}

// UndecidedCarry is carried volume that a run may not use or drop until someone
// chooses.
type UndecidedCarry struct {
	PlanID config.PlanStructureID
	Name   string
	// CarriedOn is the saved structure the volume was carried on.
	CarriedOn uuid.UUID
	// RunUses is the saved structure the run will use, and RunUsesKind is its
	// kind. They are zero when the run's set does not have the plan structure.
	RunUses     uuid.UUID
	RunUsesKind SavedKind
	// Positions counts the positions that hold volume.
	Positions int
	Allowed   []CarryChoice
}

// CarryChoiceNeededError reports carried volume that needs a choice.
type CarryChoiceNeededError struct {
	Undecided []UndecidedCarry
}

func (e *CarryChoiceNeededError) Error() string {
	problems := make([]string, len(e.Undecided))
	for i, u := range e.Undecided {
		uses := "the run's set does not have it"
		if u.RunUses != uuid.Nil {
			uses = fmt.Sprintf("the run uses saved structure %s (%s)", u.RunUses, u.RunUsesKind)
		}
		choices := make([]string, len(u.Allowed))
		for j, c := range u.Allowed {
			choices[j] = string(c)
		}
		problems[i] = fmt.Sprintf("%q (%s) carries volume for %d positions of saved structure %s and %s, choose %s",
			u.Name, u.PlanID, u.Positions, u.CarriedOn, uses, strings.Join(choices, " or "))
	}
	return "carried volume needs a choice: " + strings.Join(problems, "; ")
}

// PlanCarry decides what a run does with the volume that an earlier period
// carried. It returns a *CarryChoiceNeededError while any of that volume needs a
// choice.
func PlanCarry(in CarryInputs) (CarryPlan, error) {
	plan := CarryPlan{
		plannedFor: in.Structures.Resolved().savedIDs(),
		use:        map[config.PlanStructureID]map[string]LegVolumesDTO{},
		decided:    map[config.PlanStructureID]CarryDecision{},
	}
	seen := map[config.PlanStructureID]bool{}
	var undecided []UndecidedCarry
	carried := slices.SortedFunc(slices.Values(in.Carried), func(a, b CarriedVolume) int {
		return cmp.Compare(a.PlanStructureID, b.PlanStructureID)
	})
	for _, c := range carried {
		if _, err := storedCarry(c); err != nil {
			return CarryPlan{}, fmt.Errorf("plan the carried volume: %w", err)
		}
		if seen[c.PlanStructureID] {
			return CarryPlan{}, fmt.Errorf("plan the carried volume: two entries have the plan structure ID %q", c.PlanStructureID)
		}
		seen[c.PlanStructureID] = true
		serving, inSet := in.Structures.Resolved().Get(c.PlanStructureID)
		if inSet && serving.SavedID == c.SavedStructureID {
			if serving.SavedKind != SavedBinaryTree {
				return CarryPlan{}, fmt.Errorf("plan the carried volume: plan structure %q has an entry for leg volume on saved structure %s, which the run's set gives as a %s",
					c.PlanStructureID, serving.SavedID, serving.SavedKind)
			}
			plan.use[c.PlanStructureID] = maps.Clone(c.Legs)
			continue
		}
		c.Legs = legsWithVolume(c.Legs)
		if len(c.Legs) == 0 {
			continue
		}
		allowed := []CarryChoice{CarryDrop}
		if inSet && serving.SavedKind == SavedBinaryTree {
			allowed = []CarryChoice{CarryKeep, CarryDrop}
		}
		choice := in.Choices[c.PlanStructureID]
		if !slices.Contains(allowed, choice) {
			name := c.Name
			if inSet {
				name = serving.Name
			}
			undecided = append(undecided, UndecidedCarry{PlanID: c.PlanStructureID, Name: name, CarriedOn: c.SavedStructureID,
				RunUses: serving.SavedID, RunUsesKind: serving.SavedKind, Positions: len(c.Legs), Allowed: allowed})
			continue
		}
		if choice == CarryKeep {
			used, notUsed, err := splitHeld(c.Legs, in.Held[serving.SavedID])
			if err != nil {
				return CarryPlan{}, fmt.Errorf("plan the carried volume: keep the volume of plan structure %q on saved structure %s: %w",
					c.PlanStructureID, serving.SavedID, err)
			}
			plan.use[c.PlanStructureID], c.Legs = used, notUsed
		}
		plan.decided[c.PlanStructureID] = CarryDecision{Choice: choice, NotUsed: c}
	}
	if len(undecided) > 0 {
		return CarryPlan{}, &CarryChoiceNeededError{Undecided: undecided}
	}
	for _, id := range slices.Sorted(maps.Keys(in.Choices)) {
		if _, needed := plan.decided[id]; !needed {
			return CarryPlan{}, fmt.Errorf("plan the carried volume: the choice %q for plan structure %q has no volume from another saved structure to act on",
				in.Choices[id], id)
		}
	}
	return plan, nil
}

// legsWithVolume returns the positions whose left or right leg is not zero.
func legsWithVolume(legs map[string]LegVolumesDTO) map[string]LegVolumesDTO {
	out := map[string]LegVolumesDTO{}
	for position, leg := range legs {
		if !leg.Left.IsZero() || !leg.Right.IsZero() {
			out[position] = leg
		}
	}
	return out
}

// splitHeld parts legs into those at a position in held and the rest.
func splitHeld(legs map[string]LegVolumesDTO, held []string) (used, rest map[string]LegVolumesDTO, err error) {
	if len(held) == 0 {
		return nil, nil, errors.New("no positions were given for it")
	}
	holds := make(map[string]bool, len(held))
	for _, position := range held {
		id, err := uuid.Parse(position)
		if err != nil {
			return nil, nil, fmt.Errorf("position %q is not a UUID: %w", position, err)
		}
		holds[id.String()] = true
	}
	used, rest = map[string]LegVolumesDTO{}, map[string]LegVolumesDTO{}
	for position, leg := range legs {
		if holds[position] {
			used[position] = leg
		} else {
			rest[position] = leg
		}
	}
	return used, rest, nil
}
