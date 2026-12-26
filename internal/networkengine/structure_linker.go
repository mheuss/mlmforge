package networkengine

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/platform"
)

// Permissions a link is asked for under.
const (
	PermissionLinkCreate  = "structure_link.create"
	PermissionLinkReplace = "structure_link.replace"
)

// StructureLinker links plan structures to saved structures.
type StructureLinker struct {
	links  StructureLinkStore
	events platform.EventStore
}

// NewStructureLinker returns a linker that stores links in links.
func NewStructureLinker(links StructureLinkStore, events platform.EventStore) *StructureLinker {
	return &StructureLinker{links: links, events: events}
}

// SavedStructureNotFoundError reports a saved structure ID with no saved events.
type SavedStructureNotFoundError struct {
	SavedID uuid.UUID
	Streams []string
}

func (e *SavedStructureNotFoundError) Error() string {
	return fmt.Sprintf("saved structure %s: streams %s have no events", e.SavedID, strings.Join(e.Streams, " and "))
}

// Link stores a plan structure's first link. It refuses a saved structure of a
// kind that the plan structure's type cannot use.
func (l *StructureLinker) Link(ctx context.Context, r LinkRequest) (StructureLink, error) {
	kind, err := l.usableKind(ctx, r)
	if err != nil {
		return StructureLink{}, fmt.Errorf("link plan structure %q: %w", r.PlanID, err)
	}
	return l.links.Link(ctx, NewStructureLink{LinkRequest: r, SavedKind: kind})
}

// ReplaceLink ends the link to expected and stores the one r asks for. It refuses
// the same kinds as Link.
func (l *StructureLinker) ReplaceLink(ctx context.Context, r LinkRequest, expected uuid.UUID) (StructureLink, error) {
	kind, err := l.usableKind(ctx, r)
	if err != nil {
		return StructureLink{}, fmt.Errorf("replace the link of plan structure %q: %w", r.PlanID, err)
	}
	return l.links.ReplaceLink(ctx, LinkReplacement{NewStructureLink: NewStructureLink{LinkRequest: r, SavedKind: kind}, Expected: expected})
}

// usableKind reads what r's saved structure is, and refuses a kind that r's plan
// structure cannot use.
func (l *StructureLinker) usableKind(ctx context.Context, r LinkRequest) (SavedKind, error) {
	needed, err := kindServing(r.PlanType)
	if err != nil {
		return "", fmt.Errorf("the link request gives %w", err)
	}
	// Without this check, a saved board would be reported as missing.
	if needed == SavedBoard {
		return "", fmt.Errorf("the plan structure has type %s, and linking a board is not supported yet", r.PlanType)
	}
	kind, err := l.savedKind(ctx, r.SavedID)
	if err != nil {
		return "", err
	}
	if kind != needed {
		return "", fmt.Errorf("the plan structure has type %s, which needs a saved %s, and saved structure %s is a %s", r.PlanType, needed, r.SavedID, kind)
	}
	return kind, nil
}

// treeKinds is the saved kind of each tree type.
var treeKinds = map[string]SavedKind{
	treeTypeUnilevel: SavedUnilevelTree,
	treeTypeBinary:   SavedBinaryTree,
	treeTypeMatrix:   SavedMatrixTree,
}

// savedKind reads what a saved structure is.
func (l *StructureLinker) savedKind(ctx context.Context, id uuid.UUID) (SavedKind, error) {
	tree := TreeStreamName(id.String())
	shape, found, err := readStreamShape(ctx, l.events, tree)
	if err != nil {
		return "", err
	}
	if found {
		return treeKinds[shape.treeType], nil
	}
	_, found, err = readStreamlineSettings(ctx, l.events, id.String())
	if err != nil {
		return "", err
	}
	if found {
		return SavedStreamline, nil
	}
	return "", &SavedStructureNotFoundError{SavedID: id, Streams: []string{tree, StreamlineStreamName(id.String())}}
}
