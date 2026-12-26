package networkengine

import (
	"fmt"
	"maps"
	"slices"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/config"
)

// SavedKind says what a saved structure is.
type SavedKind string

const (
	SavedUnilevelTree SavedKind = "unilevel_tree"
	SavedBinaryTree   SavedKind = "binary_tree"
	SavedMatrixTree   SavedKind = "matrix_tree"
	SavedStreamline   SavedKind = "streamline"
	SavedBoard        SavedKind = "board"
)

func (k SavedKind) known() bool {
	switch k {
	case SavedUnilevelTree, SavedBinaryTree, SavedMatrixTree, SavedStreamline, SavedBoard:
		return true
	}
	return false
}

// ResolvedStructure is a plan structure and the saved structure that serves it.
type ResolvedStructure struct {
	PlanID    config.PlanStructureID
	Name      string
	SavedID   uuid.UUID
	SavedKind SavedKind
}

// ResolvedStructures holds the saved structure that serves each plan structure.
// It cannot be changed after it is built.
type ResolvedStructures struct {
	byPlanID map[config.PlanStructureID]ResolvedStructure
}

// NewResolvedStructures builds a set with one entry for each plan structure ID.
func NewResolvedStructures(structures ...ResolvedStructure) (ResolvedStructures, error) {
	byID := make(map[config.PlanStructureID]ResolvedStructure, len(structures))
	for _, s := range structures {
		if s.SavedID == uuid.Nil {
			return ResolvedStructures{}, fmt.Errorf("resolved structure %q (%q): the saved structure ID is all zeros", s.Name, s.PlanID)
		}
		if !s.SavedKind.known() {
			return ResolvedStructures{}, fmt.Errorf("resolved structure %q (%q): unknown saved kind %q", s.Name, s.PlanID, s.SavedKind)
		}
		if first, ok := byID[s.PlanID]; ok {
			return ResolvedStructures{}, fmt.Errorf("resolved structures %q and %q have the same plan structure ID, %q", first.Name, s.Name, s.PlanID)
		}
		byID[s.PlanID] = s
	}
	return ResolvedStructures{byPlanID: byID}, nil
}

// Get returns the entry for a plan structure ID.
func (r ResolvedStructures) Get(id config.PlanStructureID) (ResolvedStructure, bool) {
	s, ok := r.byPlanID[id]
	return s, ok
}

// resolve returns the entry for a plan structure ID, and its error names op.
func (r ResolvedStructures) resolve(op string, id config.PlanStructureID) (ResolvedStructure, error) {
	s, ok := r.Get(id)
	if !ok {
		return ResolvedStructure{}, fmt.Errorf("%s: no resolved structure has the plan structure ID %q", op, id)
	}
	return s, nil
}

// sorted returns the entries in plan structure ID order.
func (r ResolvedStructures) sorted() []ResolvedStructure {
	entries := make([]ResolvedStructure, 0, len(r.byPlanID))
	for _, id := range slices.Sorted(maps.Keys(r.byPlanID)) {
		entries = append(entries, r.byPlanID[id])
	}
	return entries
}

// savedIDs maps each plan structure ID to its saved structure. It is never nil.
func (r ResolvedStructures) savedIDs() map[config.PlanStructureID]uuid.UUID {
	ids := make(map[config.PlanStructureID]uuid.UUID, len(r.byPlanID))
	for id, s := range r.byPlanID {
		ids[id] = s.SavedID
	}
	return ids
}

// structureRef names a structure in a calculation request.
type structureRef struct {
	Structure       uuid.UUID              `json:"structure"`
	PlanStructureID config.PlanStructureID `json:"plan_structure_id"`
}

func (s ResolvedStructure) ref() structureRef {
	return structureRef{Structure: s.SavedID, PlanStructureID: s.PlanID}
}
