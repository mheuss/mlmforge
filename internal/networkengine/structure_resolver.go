package networkengine

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/config"
)

// StructureResolver finds the saved structure that serves each structure of a
// plan.
type StructureResolver struct {
	links StructureLinkStore
}

// NewStructureResolver returns a resolver that reads links from links.
func NewStructureResolver(links StructureLinkStore) *StructureResolver {
	return &StructureResolver{links: links}
}

// PlanResolution is what a plan's structures resolved to.
type PlanResolution struct {
	linked     ResolvedStructures
	unresolved []UnresolvedStructure
}

// UnresolvedStructure is a plan structure that did not resolve, and why.
type UnresolvedStructure struct {
	PlanID config.PlanStructureID
	Name   string
	Reason string
}

// UnresolvedStructuresError reports a plan with structures that did not resolve.
type UnresolvedStructuresError struct {
	Structures []UnresolvedStructure
}

func (e *UnresolvedStructuresError) Error() string {
	problems := make([]string, len(e.Structures))
	for i, s := range e.Structures {
		problems[i] = fmt.Sprintf("%q (%s) %s", s.Name, s.PlanID, s.Reason)
	}
	return "plan structures that did not resolve: " + strings.Join(problems, "; ")
}

// Linked returns the structures that resolved. It can leave out some of the
// plan's structures.
func (r PlanResolution) Linked() ResolvedStructures { return r.linked }

// Unresolved returns the structures that did not resolve, in plan order.
func (r PlanResolution) Unresolved() []UnresolvedStructure { return slices.Clone(r.unresolved) }

// RunSet is a resolved set that holds every structure of a plan.
type RunSet struct {
	forRun ResolvedStructures
}

// Resolved returns the set as ResolvedStructures.
func (r RunSet) Resolved() ResolvedStructures { return r.forRun }

// ForRun returns every structure of the plan, or an *UnresolvedStructuresError
// when one did not resolve.
func (r PlanResolution) ForRun() (RunSet, error) {
	if len(r.unresolved) > 0 {
		return RunSet{}, &UnresolvedStructuresError{Structures: r.Unresolved()}
	}
	return RunSet{forRun: r.linked}, nil
}

// servingKinds is the saved kind that each plan structure type needs.
var servingKinds = map[string]SavedKind{
	"unilevel":   SavedUnilevelTree,
	"stairstep":  SavedUnilevelTree,
	"generation": SavedUnilevelTree,
	"binary":     SavedBinaryTree,
	"matrix":     SavedMatrixTree,
	"streamline": SavedStreamline,
	"board_plan": SavedBoard,
}

// kindServing returns the saved kind that a plan structure type needs.
func kindServing(planType string) (SavedKind, error) {
	needed, known := servingKinds[planType]
	if !known {
		return "", fmt.Errorf("unknown type %q", planType)
	}
	return needed, nil
}

// Resolve finds the saved structure that each of the plan's structures is linked
// to now.
func (r *StructureResolver) Resolve(ctx context.Context, plan *config.CompensationPlan) (PlanResolution, error) {
	return r.ResolveRecorded(ctx, plan, nil)
}

// ResolveRecorded finds the saved structure that recorded gives for each of the
// plan's structures, or the one it is linked to now when recorded has none.
func (r *StructureResolver) ResolveRecorded(ctx context.Context, plan *config.CompensationPlan, recorded map[config.PlanStructureID]uuid.UUID) (PlanResolution, error) {
	ids := make([]config.PlanStructureID, len(plan.Structures))
	for i, s := range plan.Structures {
		ids[i] = s.ID
	}
	links, err := r.links.ActiveLinks(ctx, ids)
	if err != nil {
		return PlanResolution{}, fmt.Errorf("resolve the structures of plan %q: %w", plan.Name, err)
	}
	var linked []ResolvedStructure
	var unresolved []UnresolvedStructure
	for _, s := range plan.Structures {
		needed, err := kindServing(s.Type)
		if err != nil {
			return PlanResolution{}, fmt.Errorf("resolve the structures of plan %q: structure %q has %w", plan.Name, s.Name, err)
		}
		link, ok := links[s.ID]
		tie := "is linked to"
		if saved, isRecorded := recorded[s.ID]; isRecorded && link.SavedID != saved {
			tie = "was recorded on"
			link, ok, err = r.linkInHistory(ctx, s.ID, saved)
			if err != nil {
				return PlanResolution{}, fmt.Errorf("resolve the structures of plan %q: %w", plan.Name, err)
			}
			if !ok {
				unresolved = append(unresolved, UnresolvedStructure{PlanID: s.ID, Name: s.Name,
					Reason: fmt.Sprintf("was recorded on saved structure %s and has no link to it", saved)})
				continue
			}
		}
		switch {
		case !ok:
			unresolved = append(unresolved, UnresolvedStructure{PlanID: s.ID, Name: s.Name, Reason: "has no link"})
		case link.SavedKind != needed:
			unresolved = append(unresolved, UnresolvedStructure{PlanID: s.ID, Name: s.Name,
				Reason: fmt.Sprintf("has type %s, which needs a saved %s, and %s saved structure %s (%s)",
					s.Type, needed, tie, link.SavedID, link.SavedKind)})
		default:
			linked = append(linked, ResolvedStructure{PlanID: s.ID, Name: s.Name, SavedID: link.SavedID, SavedKind: link.SavedKind})
		}
	}
	set, err := NewResolvedStructures(linked...)
	if err != nil {
		return PlanResolution{}, fmt.Errorf("resolve the structures of plan %q: %w", plan.Name, err)
	}
	return PlanResolution{linked: set, unresolved: unresolved}, nil
}

// linkInHistory finds a link, active or ended, from a plan structure to saved.
func (r *StructureResolver) linkInHistory(ctx context.Context, id config.PlanStructureID, saved uuid.UUID) (StructureLink, bool, error) {
	history, err := r.links.LinkHistory(ctx, id)
	if err != nil {
		return StructureLink{}, false, err
	}
	i := slices.IndexFunc(history, func(l StructureLink) bool { return l.SavedID == saved })
	if i < 0 {
		return StructureLink{}, false, nil
	}
	return history[i], true, nil
}
