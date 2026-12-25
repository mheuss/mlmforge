package networkengine

import (
	"context"
	"fmt"
)

// RecordedMatrixShape is the matrix shape a tree's stream records.
type RecordedMatrixShape struct {
	tree      string
	spillover string
}

// MatrixPlanParams is what a compensation plan declares about a matrix tree.
type MatrixPlanParams struct {
	SpilloverDirection string
}

// RecordedShape returns the matrix shape the tree's stream records.
func (w *TreeWriter) RecordedShape(ctx context.Context, treeID string) (RecordedMatrixShape, error) {
	id, err := parseRequestID("tree_id", treeID)
	if err != nil {
		return RecordedMatrixShape{}, err
	}
	tree := id.String()
	stream := TreeStreamName(tree)
	shape, found, err := w.readShape(ctx, stream)
	if err != nil {
		return RecordedMatrixShape{}, err
	}
	if !found {
		return RecordedMatrixShape{}, fmt.Errorf("read the matrix shape of tree %s: stream %s has no events", tree, stream)
	}
	if shape.treeType != treeTypeMatrix {
		return RecordedMatrixShape{}, fmt.Errorf("read the matrix shape of tree %s: stream %s records tree type %s at version 1",
			tree, stream, shape.treeType)
	}
	return RecordedMatrixShape{tree: tree, spillover: shape.spillover}, nil
}

// checkMatrixShape refuses a recorded shape of another tree than the one that
// serves the structure, and a plan that declares another spillover.
func checkMatrixShape(s ResolvedStructure, recorded RecordedMatrixShape, plan MatrixPlanParams) error {
	if recorded.tree == "" {
		return fmt.Errorf("matrix commission for structure %q: the recorded shape names no tree", s.Name)
	}
	if recorded.tree != s.SavedID.String() {
		return fmt.Errorf("matrix commission for structure %q: the recorded shape is of tree %s, and the structure is served by tree %s",
			s.Name, recorded.tree, s.SavedID)
	}
	if recorded.spillover != plan.SpilloverDirection {
		return fmt.Errorf("matrix commission for structure %q: tree %s records spillover %q, and the plan declares %q",
			s.Name, recorded.tree, recorded.spillover, plan.SpilloverDirection)
	}
	return nil
}
