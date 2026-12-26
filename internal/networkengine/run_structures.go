package networkengine

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/config"
	"github.com/mlmforge/mlmforge/internal/platform"
)

// RunInputs is what a new run is created from.
type RunInputs struct {
	PlanHash string
	// Structures is the set the run pays from.
	Structures RunSet
	// Carry is the carried volume plan for Structures.
	Carry CarryPlan
	// AcceptChangedStructures allows a plan structure to use another saved
	// structure than in the last run of the period that used it. It also allows
	// a rerun when the latest run recorded no structures.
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

// StructureUse is the last use of a plan structure in a period.
type StructureUse struct {
	// RunID is the commission run. It is all zeros for a rank evaluation.
	RunID   uuid.UUID
	SavedID uuid.UUID
}

// StructureUses holds the last use of each plan structure in a period.
type StructureUses map[config.PlanStructureID]StructureUse

// SavedIDs maps each plan structure to the saved structure it last used.
func (u StructureUses) SavedIDs() map[config.PlanStructureID]uuid.UUID {
	saved := make(map[config.PlanStructureID]uuid.UUID, len(u))
	for id, use := range u {
		saved[id] = use.SavedID
	}
	return saved
}

// addOlder adds the plan structures that a run used and that u does not have.
func (u StructureUses) addOlder(runID uuid.UUID, rows ...RunStructure) {
	for _, s := range rows {
		if _, ok := u[s.PlanID]; !ok && !s.Removed() {
			u[s.PlanID] = StructureUse{RunID: runID, SavedID: s.SavedID}
		}
	}
}

// inRun reports whether u holds a use in the run.
func (u StructureUses) inRun(runID uuid.UUID) bool {
	for _, use := range u {
		if use.RunID == runID {
			return true
		}
	}
	return false
}

// SavedStructureChange is a plan structure that would use another saved
// structure than it used before.
type SavedStructureChange struct {
	PlanID config.PlanStructureID
	Name   string
	// RunID is the run that used Before. It is all zeros for a rank evaluation.
	RunID  uuid.UUID
	Before uuid.UUID
	Now    uuid.UUID
}

// StructuresChangedError reports that a period would be run or ranked again on
// other saved structures than before.
type StructuresChangedError struct {
	PeriodID string
	// RunID is the period's latest run. It is all zeros for a rank evaluation.
	RunID uuid.UUID
	// NothingRecorded reports that the latest run or evaluation recorded no
	// structures.
	NothingRecorded bool
	Changes         []SavedStructureChange
}

func (e *StructuresChangedError) Error() string {
	var problems []string
	if e.NothingRecorded {
		latest := "the latest rank evaluation"
		if e.RunID != uuid.Nil {
			latest = fmt.Sprintf("commission run %s", e.RunID)
		}
		problems = append(problems, latest+" recorded no structures to compare with")
	}
	for _, c := range e.Changes {
		in := "an earlier rank evaluation"
		if c.RunID != uuid.Nil {
			in = fmt.Sprintf("commission run %s", c.RunID)
		}
		problems = append(problems, fmt.Sprintf("%q (%s) used %s in %s and would now use %s", c.Name, c.PlanID, c.Before, in, c.Now))
	}
	return fmt.Sprintf("period %q: %s", e.PeriodID, strings.Join(problems, "; "))
}

// checkSameStructures compares now with the last use of each plan structure. It
// returns a *StructuresChangedError when one has another saved structure, or
// when nothingRecorded is set.
func checkSameStructures(periodID string, latest uuid.UUID, nothingRecorded bool, uses StructureUses, now ResolvedStructures) error {
	var changes []SavedStructureChange
	for _, s := range now.sorted() {
		if before, ok := uses[s.PlanID]; ok && before.SavedID != s.SavedID {
			changes = append(changes, SavedStructureChange{PlanID: s.PlanID, Name: s.Name, RunID: before.RunID, Before: before.SavedID, Now: s.SavedID})
		}
	}
	if !nothingRecorded && len(changes) == 0 {
		return nil
	}
	return &StructuresChangedError{PeriodID: periodID, RunID: latest, NothingRecorded: nothingRecorded, Changes: changes}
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

// NameMove is a structure name that stands for another plan structure than it did
// in the run it was compared with.
type NameMove struct {
	Name string
	// Before is the plan structure in the run compared with.
	Before config.PlanStructureID
	Now    config.PlanStructureID
}

// NameComparison is how the structure names of a run compare with those of a run
// of an earlier period.
type NameComparison struct {
	// ComparedWith is the run of the earlier period. It is nil when no earlier
	// period has a run that is not voided.
	ComparedWith *uuid.UUID
	// Moves is in name order. It is empty when no name moved.
	Moves []NameMove
}

// nameMoves compares the rows of two runs, and returns moves in name order.
func nameMoves(before, now []RunStructure) []NameMove {
	was := map[string]config.PlanStructureID{}
	for _, s := range before {
		if !s.Removed() {
			was[s.Name] = s.PlanID
		}
	}
	var moves []NameMove
	for _, s := range now {
		if id, ok := was[s.Name]; ok && id != s.PlanID && !s.Removed() {
			moves = append(moves, NameMove{Name: s.Name, Before: id, Now: s.PlanID})
		}
	}
	slices.SortFunc(moves, func(a, b NameMove) int { return cmp.Compare(a.Name, b.Name) })
	return moves
}

// structureForResults returns the name that a run's rows hold for a plan
// structure, and refuses one that the run did not pay.
func structureForResults(runID uuid.UUID, rows []RunStructure, id config.PlanStructureID) (string, error) {
	i := slices.IndexFunc(rows, func(s RunStructure) bool { return s.PlanID == id })
	if i < 0 {
		return "", fmt.Errorf("commission results: run %s recorded no plan structure %s", runID, id)
	}
	if rows[i].Removed() {
		return "", fmt.Errorf("commission results: run %s records only dropped volume for plan structure %s", runID, id)
	}
	return rows[i].Name, nil
}

// checkCarriedByRun refuses a carry-forward that the rows of its run do not
// account for.
func checkCarriedByRun(runID uuid.UUID, rows []RunStructure, carryForward json.RawMessage) error {
	if err := validateCarryForward(carryForward); err != nil {
		return fmt.Errorf("complete commission run %s: %w", runID, err)
	}
	carried, err := ParseCarryForward(carryForward)
	if err != nil {
		return fmt.Errorf("complete commission run %s: %w", runID, err)
	}
	for _, c := range carried {
		if problem := carriedProblem(rows, c); problem != "" {
			return fmt.Errorf("complete commission run %s: the carried volume of plan structure %s: %s", runID, c.PlanStructureID, problem)
		}
	}
	return nil
}

// carriedProblem says why the rows of a run do not account for c, or returns "".
func carriedProblem(rows []RunStructure, c CarriedVolume) string {
	i := slices.IndexFunc(rows, func(s RunStructure) bool { return s.PlanID == c.PlanStructureID })
	if i < 0 {
		return "the run did not record that plan structure"
	}
	switch row := rows[i]; {
	case row.Removed():
		return "the run recorded only dropped volume for it"
	case row.SavedID != c.SavedStructureID:
		return fmt.Sprintf("it is on saved structure %s, and the run used %s", c.SavedStructureID, row.SavedID)
	case row.SavedKind != SavedBinaryTree:
		return fmt.Sprintf("the run used a %s for it, want a %s", row.SavedKind, SavedBinaryTree)
	case row.Name != c.Name:
		return fmt.Sprintf("it is named %q, and the run recorded the name %q", c.Name, row.Name)
	default:
		return ""
	}
}

// checkRecordedStructure refuses an entry that the run's records cannot hold.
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
	// U+FFFD stands for text that was lost, so it cannot be part of a name.
	if strings.ContainsRune(s.Name, utf8.RuneError) {
		return fmt.Errorf("the name of plan structure %s, %q, contains U+FFFD", s.PlanID, s.Name)
	}
	return nil
}

// marshalCarried returns the JSON that stores c.
func marshalCarried(c CarriedVolume) (json.RawMessage, error) {
	stored, err := binaryLegsFrom(c)
	if err != nil {
		return nil, fmt.Errorf("carried_not_used: %w", err)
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
