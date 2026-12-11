package networkengine

import (
	"context"
	"encoding/json"
)

// TreeMutator is the command interface for tree lifecycle and mutation
// operations.
type TreeMutator interface {
	CreateTree(ctx context.Context, structure, treeType string) error
	// CreateMatrixTree creates a matrix tree, which needs width and spillover
	// that CreateTree does not carry.
	CreateMatrixTree(ctx context.Context, structure string, width int, spillover string) error
	// ApplyChange applies a change set whole, or returns the engine's refusal.
	ApplyChange(ctx context.Context, structure string, steps []ChangeStep, eventID string) (ApplyChangeResult, error)
}

// Compile-time check: EngineClient must satisfy TreeMutator.
var _ TreeMutator = (*EngineClient)(nil)

// TreeInspector is the query interface the consumer uses to compare an
// already-applied mutation against the event that produced it.
type TreeInspector interface {
	GetPosition(ctx context.Context, structure, userID string) (*EnginePosition, error)
}

// TreeEngine is the engine dependency of TreeEventConsumer.
//
// One interface rather than a mutator and an inspector passed separately, so
// the mutation and the inspection that checks it cannot be given different
// engines. Two parameters would type-check when they disagree.
type TreeEngine interface {
	TreeMutator
	TreeInspector
}

var _ TreeEngine = (*EngineClient)(nil)

// TreeEngineChecker is a TreeEngine that can also check a change set without
// applying it.
type TreeEngineChecker interface {
	TreeEngine
	// CheckChange asks whether ApplyChange would accept steps, changing nothing.
	CheckChange(ctx context.Context, structure string, steps []ChangeStep) error
}

var _ TreeEngineChecker = (*EngineClient)(nil)

// TreeRebuilder is the engine a TreeWriter builds trees in.
type TreeRebuilder interface {
	TreeEngineChecker
	StructureDropper
	treeReader
	GetDownline(ctx context.Context, structure, userID string, depth uint32) ([]EngineNode, error)
	TakeSnapshot(ctx context.Context, structure string) (*SnapshotResultDTO, error)
	RestoreSnapshot(ctx context.Context, structure string, format int, treeType string, data json.RawMessage) error
}

var _ TreeRebuilder = (*EngineClient)(nil)
