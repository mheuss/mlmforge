package networkengine

import (
	"context"
	"fmt"

	"github.com/mlmforge/mlmforge/internal/platform"
)

// treeFacts are the fixed facts about a tree.
var treeFacts = kindFacts{
	noun:           treeNoun,
	idField:        "tree_id",
	rejection:      EventTypeEventRejected,
	known:          treeEventTypes,
	rejectable:     rejectableEventTypes,
	refusalToStore: treeRefusalToStore,
	refusalStream:  RefusalStreamName,
}

// treeEventTypes are the event types a tree supports.
var treeEventTypes = map[string]bool{
	EventTypeRootAdded:        true,
	EventTypeNodePlaced:       true,
	EventTypeNodesChanged:     true,
	EventTypeEventRejected:    true,
	EventTypeTankEntryDropped: true,
}

// treeKind holds what is specific to a tree.
type treeKind struct {
	events   platform.EventStore
	store    TreeStore
	engine   TreeRebuilder
	consumer *TreeEventConsumer
}

var _ structureKind[treeShape, []TreeNodeRow] = treeKind{}

func (k treeKind) facts() *kindFacts { return &treeFacts }

func (k treeKind) storedRows(ctx context.Context, tree string) (int64, bool, []TreeNodeRow, error) {
	return k.store.ProjectedRows(ctx, tree)
}

func (k treeKind) checkRows(tree string, shape treeShape, rows []TreeNodeRow) error {
	return preflight(tree, shape.treeType, shape.config(), rows)
}

func (k treeKind) size(rows []TreeNodeRow) int { return len(rows) }

func (k treeKind) countRows(ctx context.Context, tree string) (int, error) {
	rows, err := k.store.GetByTree(ctx, tree)
	return len(rows), err
}

func (k treeKind) snapshotType(shape treeShape) string { return shape.treeType }

// create creates the structure the shape describes.
func (k treeKind) create(ctx context.Context, tree string, shape treeShape) error {
	if shape.treeType == treeTypeMatrix {
		return k.engine.CreateMatrixTree(ctx, tree, shape.width, shape.spillover)
	}
	return k.engine.CreateTree(ctx, tree, shape.treeType)
}

func (k treeKind) replay(ctx context.Context, tree string, shape treeShape, from, to int64, report func(ReplayProgress)) (replayResult, error) {
	return replayStream(ctx, k.events, k.engine, tree, shape, from, to, report)
}

// compareRestored compares the engine's tree with rows. A tree restored from a
// snapshot needs active rows.
func (k treeKind) compareRestored(ctx context.Context, tree string, rows []TreeNodeRow) (string, error) {
	if len(rows) == 0 {
		return "the store holds no active rows, and the engine was restored from a snapshot", nil
	}
	return checkMembership(ctx, k.engine, tree, rows)
}

// compareReplayed compares a full replay's engine with the store's active rows.
func (k treeKind) compareReplayed(ctx context.Context, tree string, res replayResult, rows []TreeNodeRow) (string, error) {
	if len(rows) == 0 {
		if res.root == "" {
			return "", nil
		}
		return "the replay left root " + res.root + "; the store holds no active rows", nil
	}
	if res.root == "" {
		return fmt.Sprintf("the replay left no root; the store holds %d active rows", len(rows)), nil
	}
	for _, row := range rows {
		if row.Depth != 0 {
			continue
		}
		if !sameUUID(row.UserID, res.root) {
			return "the replay left root " + res.root + "; the store's root is " + row.UserID, nil
		}
		break
	}
	return checkMembership(ctx, k.engine, tree, rows)
}

func (k treeKind) rejected(rejection platform.Event) (rejectedEvent, error) {
	p, err := rejectionPayload(rejection)
	return rejectedEvent{id: p.RejectedEventID, version: p.RejectedVersion, eventType: p.RejectedType}, err
}
