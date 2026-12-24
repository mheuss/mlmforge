package networkengine

import (
	"context"
	"fmt"
	"slices"
	"strings"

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

// UnresolvedStructure is a plan structure with no link, or with a link to the
// wrong kind of saved structure.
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

// ForRun returns every structure of the plan, or an *UnresolvedStructuresError
// when one did not resolve.
func (r PlanResolution) ForRun() (ResolvedStructures, error) {
	if len(r.unresolved) > 0 {
		return ResolvedStructures{}, &UnresolvedStructuresError{Structures: r.Unresolved()}
	}
	return r.linked, nil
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

// Resolve finds the saved structure for each of the plan's structures.
func (r *StructureResolver) Resolve(ctx context.Context, plan *config.CompensationPlan) (PlanResolution, error) {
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
		needed, known := servingKinds[s.Type]
		if !known {
			return PlanResolution{}, fmt.Errorf("resolve the structures of plan %q: structure %q has unknown type %q", plan.Name, s.Name, s.Type)
		}
		link, ok := links[s.ID]
		switch {
		case !ok:
			unresolved = append(unresolved, UnresolvedStructure{PlanID: s.ID, Name: s.Name, Reason: "has no link"})
		case link.SavedKind != needed:
			unresolved = append(unresolved, UnresolvedStructure{PlanID: s.ID, Name: s.Name,
				Reason: fmt.Sprintf("has type %s, which needs a saved %s, and is linked to saved structure %s (%s)",
					s.Type, needed, link.SavedID, link.SavedKind)})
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
