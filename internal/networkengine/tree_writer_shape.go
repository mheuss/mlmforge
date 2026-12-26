package networkengine

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/platform"
)

// parseRequestID parses value as a UUID. Its error names field and quotes value.
func parseRequestID(field, value string) (uuid.UUID, error) {
	id, err := uuid.Parse(value)
	if err == nil {
		// Parse drops the first and last of 38 characters without checking them.
		err = uuid.Validate(value)
	}
	if err != nil {
		return uuid.UUID{}, fmt.Errorf("%s %q is not a UUID: %w", field, value, err)
	}
	return id, nil
}

// requestID parses value as the UUID for field.
func requestID(field, value string) (uuid.UUID, error) {
	id, err := parseRequestID(field, value)
	return id, refusedAs(RefusalInvalidRequest, err)
}

// nonNilRequestID parses value as the UUID for field, and refuses the nil UUID.
func nonNilRequestID(field, value string) (uuid.UUID, error) {
	id, err := requestID(field, value)
	if err == nil && id == uuid.Nil {
		err = refusedAs(RefusalInvalidRequest, fmt.Errorf("%s is the nil UUID", field))
	}
	return id, err
}

// refuseIDInUse refuses id with code when stream, which a structure with that
// ID would have, holds an event.
func refuseIDInUse(ctx context.Context, events platform.EventStore, id, stream string, code RefusalCode) error {
	first, err := events.ReadStream(ctx, stream, 1, 1)
	if err != nil {
		return fmt.Errorf("read version 1 of stream %s; nothing was appended: %w", stream, err)
	}
	if len(first) > 0 {
		return refusedAs(code,
			fmt.Errorf("ID %s is in use: stream %s holds event %s; nothing was appended", id, stream, first[0].ID))
	}
	return nil
}

// treeShape is a tree's structure: its type, and for a matrix its width and
// spillover.
type treeShape struct {
	treeType  string
	width     int
	spillover string
}

func (s treeShape) config() loadTreeConfig {
	if s.treeType != treeTypeMatrix {
		return loadTreeConfig{}
	}
	return loadTreeConfig{matrixParamsSet: true, matrixWidth: s.width, matrixSpillover: s.spillover}
}

// readTreeShape reads the shape recorded by a stream's version 1, and refuses
// one that is not a complete root_added.
func readTreeShape(stream string, first platform.Event) (treeShape, error) {
	if first.Type != EventTypeRootAdded {
		return treeShape{}, fmt.Errorf("stream %s holds %q at version 1, not %s", stream, first.Type, EventTypeRootAdded)
	}
	var p RootAddedPayload
	if err := json.Unmarshal(first.Payload, &p); err != nil {
		return treeShape{}, fmt.Errorf("unmarshal root_added at version 1 in stream %s: %w", stream, err)
	}
	if TreeStreamName(p.TreeID) != stream {
		return treeShape{}, fmt.Errorf("root_added at version 1 in stream %s names tree %q", stream, p.TreeID)
	}
	if p.TreeType == "" {
		return treeShape{}, fmt.Errorf("root_added at version 1 in stream %s has no tree_type", stream)
	}
	if !supportedTreeTypes[p.TreeType] {
		return treeShape{}, fmt.Errorf("root_added at version 1 in stream %s has unsupported tree_type %q", stream, p.TreeType)
	}
	if p.TreeType != treeTypeMatrix && (p.MatrixWidth != nil || p.MatrixSpillover != nil) {
		return treeShape{}, fmt.Errorf("%s root_added at version 1 in stream %s carries a matrix width or spillover, which only a matrix root carries",
			p.TreeType, stream)
	}
	shape := treeShape{treeType: p.TreeType}
	if p.TreeType == treeTypeMatrix {
		if p.MatrixWidth == nil {
			return treeShape{}, fmt.Errorf("matrix root_added at version 1 in stream %s has no matrix_width", stream)
		}
		if p.MatrixSpillover == nil {
			return treeShape{}, fmt.Errorf("matrix root_added at version 1 in stream %s has no matrix_spillover", stream)
		}
		shape.width, shape.spillover = *p.MatrixWidth, *p.MatrixSpillover
	}
	if err := validateTreeConfig(p.TreeID, shape.treeType, shape.config()); err != nil {
		return treeShape{}, fmt.Errorf("root_added at version 1 in stream %s: %w", stream, err)
	}
	return shape, nil
}

// shapeFromRequest builds the shape a request names, for a stream
// that has no version 1 yet.
func shapeFromRequest(action, tree, treeType string, width *int, spillover *string) (treeShape, error) {
	if treeType != treeTypeMatrix && (width != nil || spillover != nil) {
		return treeShape{}, fmt.Errorf(
			"%s tree %s: matrix width and spillover apply only to matrix trees, and the request names %q",
			action, tree, treeType)
	}
	shape := treeShape{treeType: treeType}
	if treeType == treeTypeMatrix {
		if width == nil || spillover == nil {
			return treeShape{}, fmt.Errorf("%s tree %s: a matrix tree needs a width and a spillover", action, tree)
		}
		shape.width, shape.spillover = *width, *spillover
	}
	if err := validateTreeConfig(tree, shape.treeType, shape.config()); err != nil {
		return treeShape{}, err
	}
	return shape, nil
}
