package networkengine

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/platform"
)

// StructureLinker links plan structures to saved structures. It reads what each
// saved structure is from the structure's own events.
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
	Stream  string
}

func (e *SavedStructureNotFoundError) Error() string {
	return fmt.Sprintf("saved structure %s: stream %s has no events", e.SavedID, e.Stream)
}

// Link stores a plan structure's first link.
func (l *StructureLinker) Link(ctx context.Context, r LinkRequest) (StructureLink, error) {
	kind, err := l.savedKind(ctx, r.SavedID)
	if err != nil {
		return StructureLink{}, fmt.Errorf("link plan structure %q: %w", r.PlanID, err)
	}
	return l.links.Link(ctx, NewStructureLink{LinkRequest: r, SavedKind: kind})
}

// ReplaceLink ends the link to expected and stores the one r asks for.
func (l *StructureLinker) ReplaceLink(ctx context.Context, r LinkRequest, expected uuid.UUID) (StructureLink, error) {
	kind, err := l.savedKind(ctx, r.SavedID)
	if err != nil {
		return StructureLink{}, fmt.Errorf("replace the link of plan structure %q: %w", r.PlanID, err)
	}
	return l.links.ReplaceLink(ctx, LinkReplacement{NewStructureLink: NewStructureLink{LinkRequest: r, SavedKind: kind}, Expected: expected})
}

// treeKinds is the saved kind of each tree type.
var treeKinds = map[string]SavedKind{
	treeTypeUnilevel: SavedUnilevelTree,
	treeTypeBinary:   SavedBinaryTree,
	treeTypeMatrix:   SavedMatrixTree,
}

// savedKind reads what a saved structure is.
func (l *StructureLinker) savedKind(ctx context.Context, id uuid.UUID) (SavedKind, error) {
	stream := TreeStreamName(id.String())
	shape, found, err := readStreamShape(ctx, l.events, stream)
	if err != nil {
		return "", err
	}
	if !found {
		return "", &SavedStructureNotFoundError{SavedID: id, Stream: stream}
	}
	return treeKinds[shape.treeType], nil
}
