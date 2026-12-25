package networkengine

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/config"
	"github.com/mlmforge/mlmforge/internal/platform"
)

// RunInputs is what a new run is created from.
type RunInputs struct {
	PlanHash string
	// Structures is the set the run pays from.
	Structures RunSet
	// Carry is what PlanCarry decided for Structures.
	Carry CarryPlan
	// AcceptChangedStructures allows a plan structure to use another saved
	// structure than it used in the period's latest run. It also allows a rerun
	// when that run recorded no structures.
	AcceptChangedStructures bool
}

// RunStructure is what a run recorded for one plan structure.
type RunStructure struct {
	ResolvedStructure
	// Carry is nil when no carried volume needed a choice.
	Carry *CarryDecision
}

// Removed reports whether the row holds only the dropped volume of a plan
// structure that the run's plan did not have.
func (s RunStructure) Removed() bool {
	return s.Carry != nil && s.Carry.NotUsed.SavedStructureID == s.SavedID
}

// RecordedStructures maps each plan structure a run used to its saved structure.
func RecordedStructures(rows []RunStructure) map[config.PlanStructureID]uuid.UUID {
	recorded := make(map[config.PlanStructureID]uuid.UUID, len(rows))
	for _, s := range rows {
		if !s.Removed() {
			recorded[s.PlanID] = s.SavedID
		}
	}
	return recorded
}

// SavedStructureChange is a plan structure that would use another saved
// structure than it used before.
type SavedStructureChange struct {
	PlanID config.PlanStructureID
	Name   string
	Before uuid.UUID
	Now    uuid.UUID
}

// StructuresChangedError reports that a period would be run or ranked again on
// other saved structures than the last time.
type StructuresChangedError struct {
	PeriodID string
	// RunID is the period's latest run. It is all zeros for a rank evaluation.
	RunID uuid.UUID
	// Changes is empty when the last time recorded no structures.
	Changes []SavedStructureChange
}

func (e *StructuresChangedError) Error() string {
	last := "the latest rank evaluation"
	if e.RunID != uuid.Nil {
		last = fmt.Sprintf("commission run %s", e.RunID)
	}
	if len(e.Changes) == 0 {
		return fmt.Sprintf("period %q: %s recorded no structures to compare with", e.PeriodID, last)
	}
	changes := make([]string, len(e.Changes))
	for i, c := range e.Changes {
		changes[i] = fmt.Sprintf("%q (%s) used %s and would now use %s", c.Name, c.PlanID, c.Before, c.Now)
	}
	return fmt.Sprintf("period %q: %s used other saved structures: %s", e.PeriodID, last, strings.Join(changes, "; "))
}

// checkSameStructures compares the plan structures that are in both recorded and
// now. It returns a *StructuresChangedError when one has another saved structure,
// or when recorded is empty.
func checkSameStructures(periodID string, runID uuid.UUID, recorded map[config.PlanStructureID]uuid.UUID, now ResolvedStructures) error {
	var changes []SavedStructureChange
	for _, s := range now.sorted() {
		if before, ok := recorded[s.PlanID]; ok && before != s.SavedID {
			changes = append(changes, SavedStructureChange{PlanID: s.PlanID, Name: s.Name, Before: before, Now: s.SavedID})
		}
	}
	if len(recorded) > 0 && len(changes) == 0 {
		return nil
	}
	return &StructuresChangedError{PeriodID: periodID, RunID: runID, Changes: changes}
}

// runStructureRows checks in and returns the rows its run records, in plan
// structure ID order.
func runStructureRows(in RunInputs) ([]RunStructure, error) {
	set := in.Structures.Resolved()
	entries := set.sorted()
	if len(entries) == 0 {
		return nil, errors.New("commission run: the set of structures is empty")
	}
	if in.Carry.plannedFor == nil {
		return nil, errors.New("commission run: the carry plan is empty, want one from PlanCarry")
	}
	if !maps.Equal(in.Carry.plannedFor, set.savedIDs()) {
		return nil, errors.New("commission run: the carry plan was made for a different set of structures")
	}
	rows := make([]RunStructure, 0, len(entries)+len(in.Carry.decided))
	for _, s := range entries {
		if err := checkRecordedStructure(s); err != nil {
			return nil, fmt.Errorf("commission run: %w", err)
		}
		rows = append(rows, RunStructure{ResolvedStructure: s, Carry: in.Carry.decision(s.PlanID)})
	}
	for id, d := range in.Carry.decided {
		if _, ok := set.Get(id); !ok {
			rows = append(rows, RunStructure{Carry: in.Carry.decision(id), ResolvedStructure: ResolvedStructure{
				PlanID: id, Name: d.NotUsed.Name, SavedID: d.NotUsed.SavedStructureID, SavedKind: SavedBinaryTree}})
		}
	}
	slices.SortFunc(rows, func(a, b RunStructure) int { return cmp.Compare(a.PlanID, b.PlanID) })
	return rows, nil
}

// checkRecordedStructure refuses an entry that the database cannot store.
func checkRecordedStructure(s ResolvedStructure) error {
	if _, err := planStructureUUID(s.PlanID); err != nil {
		return fmt.Errorf("structure %q: %w", s.Name, err)
	}
	if s.Name == "" {
		return fmt.Errorf("the name of plan structure %s is empty", s.PlanID)
	}
	if problem := platform.TextProblem(s.Name); problem != "" {
		return fmt.Errorf("the name of plan structure %s, %q, %s", s.PlanID, s.Name, problem)
	}
	return nil
}

// marshalCarried returns the JSON that stores c.
func marshalCarried(c CarriedVolume) (json.RawMessage, error) {
	stored, err := storedCarry(c)
	if err != nil {
		return nil, err
	}
	return json.Marshal(stored)
}

// copyDecision returns a copy that shares no map with d.
func copyDecision(d *CarryDecision) *CarryDecision {
	if d == nil {
		return nil
	}
	out := *d
	out.NotUsed.Legs = maps.Clone(d.NotUsed.Legs)
	return &out
}

// copyRunStructures returns rows that share no map with in.
func copyRunStructures(in []RunStructure) []RunStructure {
	out := slices.Clone(in)
	for i := range out {
		out[i].Carry = copyDecision(out[i].Carry)
	}
	return out
}
