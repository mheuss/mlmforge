package networkengine

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/mlmforge/mlmforge/internal/platform"
)

// RebuildResult describes one rebuild of a structure's stored rows.
type RebuildResult struct {
	Version    int64 // the stream's last version, which the rows reflect when the rebuild returns no error
	Replaced   bool  // false when the stored rows already matched the events
	ReleaseErr error // the unlock failed
}

// RebuildOutcomeUnknownError reports a rebuild whose commit returned an error.
type RebuildOutcomeUnknownError struct {
	Err error
}

func (e *RebuildOutcomeUnknownError) Error() string {
	return fmt.Sprintf("committing the rebuilt rows returned: %v; whether the rows were replaced is unknown, and it is safe to run the rebuild again", e.Err)
}

func (e *RebuildOutcomeUnknownError) Unwrap() error { return e.Err }

// structureRebuild is one rebuild of a structure's stored rows, ready for its
// locked part.
type structureRebuild[S, R any] struct {
	id    uuid.UUID
	shape S
	// replaceRows replaces the stored rows in one transaction, and commits only
	// when they differ. It must lock the structure's stored version before it
	// calls refill, and call check before it commits.
	replaceRows func(ctx context.Context, r rowReplacement[R]) (replaced bool, err error)
}

// rowReplacement is what the core supplies to a kind that replaces stored rows.
type rowReplacement[R any] struct {
	version int64 // the stream version the new rows reflect
	// refill reads the structure's events through version from events, and applies
	// them to kind. events must read on the transaction that replaces the rows.
	refill func(ctx context.Context, events platform.StreamReader, kind replayKind) error
	// check compares the new rows with the structure in the engine.
	check func(rows R) error
}

// rebuild replaces the structure's stored rows, under its lock, with the rows
// its saved events give.
func (c *writerCore[S, R]) rebuild(ctx context.Context, op structureRebuild[S, R]) (result RebuildResult, err error) {
	id, noun := op.id.String(), c.kind.facts().noun
	unlock, err := c.lock(ctx, op.id)
	if err != nil {
		return result, err
	}
	defer func() {
		result.ReleaseErr = unlock()
	}()
	defer func() {
		var replay *TreeReplayError
		if errors.As(err, &replay) {
			replay.rebuilding = true
		}
		err = c.dropUnusable(ctx, id, err)
	}()

	stream := noun.stream(id)
	if result.Version, err = lastVersion(ctx, c.events, stream); err != nil {
		return result, err
	}
	if err := c.kind.create(ctx, id, op.shape); err != nil {
		return result, &TreeReplayError{TreeID: id, Stage: TreeReplayStageCreate, ProjectedVersion: result.Version, Err: err, noun: noun}
	}
	replayed, err := c.kind.replay(ctx, id, op.shape, 1, result.Version, c.progress)
	if err != nil {
		return result, err
	}
	result.Replaced, err = op.replaceRows(ctx, rowReplacement[R]{
		version: result.Version,
		refill: func(ctx context.Context, events platform.StreamReader, kind replayKind) error {
			// A writer that lost its lock may have saved and projected an event since
			// the first read. Rows rebuilt without it would be older than the stored ones.
			last, err := lastVersion(ctx, events, stream)
			if err != nil {
				return err
			}
			if last != result.Version {
				return fmt.Errorf("stream %s ended at version %d when the rebuild started, and now ends at version %d; run the rebuild again",
					stream, result.Version, last)
			}
			_, err = replayEvents(ctx, events, kind, id, 1, last, c.storingProgress())
			return err
		},
		check: func(rows R) error {
			if err := c.kind.checkRows(id, op.shape, rows); err != nil {
				return err
			}
			mismatch, err := c.kind.compareReplayed(ctx, id, replayed, rows)
			return c.membershipError(id, result.Version, replayed, mismatch, err)
		},
	})
	return result, err
}

// storingProgress returns a function that reports a replay as one that stores
// rows, or nil when the writer reports no progress.
func (c *writerCore[S, R]) storingProgress() func(ReplayProgress) {
	if c.progress == nil {
		return nil
	}
	return func(p ReplayProgress) {
		p.Storing = true
		c.progress(p)
	}
}

// lastVersion reads the version of the stream's last event.
func lastVersion(ctx context.Context, events platform.StreamReader, stream string) (int64, error) {
	last, err := events.ReadLastEvent(ctx, stream)
	if err != nil {
		return 0, fmt.Errorf("read the last event of stream %s: %w", stream, err)
	}
	if last == nil {
		return 0, fmt.Errorf("a read of the last event of stream %s returned none", stream)
	}
	return last.Version, nil
}

// rebuildFailure adds to err what a failed rebuild did to the stored rows.
func rebuildFailure(noun structureNoun, id string, err error) error {
	var unknown *RebuildOutcomeUnknownError
	if err == nil || errors.As(err, &unknown) {
		return err
	}
	return fmt.Errorf("rebuild the stored rows of %s %s; no row was changed: %w", noun, id, err)
}

// storedRowsError reports stored rows that failed their own checks.
type storedRowsError struct{ err error }

func (e *storedRowsError) Error() string { return e.err.Error() }
func (e *storedRowsError) Unwrap() error { return e.err }

// RebuildAdvisedError adds to a failure the command that can put the stored rows right.
type RebuildAdvisedError struct {
	Err    error
	Advice string
}

func (e *RebuildAdvisedError) Error() string { return e.Err.Error() + ". " + e.Advice }
func (e *RebuildAdvisedError) Unwrap() error { return e.Err }

// adviseRebuild names the command that rebuilds the stored rows in err, when
// err shows that a rebuild can put them right and the kind has such a command.
func (c *writerCore[S, R]) adviseRebuild(id string, err error) error {
	command := c.kind.facts().rebuildCommand
	if command == "" || !rowsNeedRebuild(err) {
		return err
	}
	return &RebuildAdvisedError{Err: err, Advice: fmt.Sprintf("Run %s %s to replace the stored rows with the rows the saved events give", command, id)}
}

// rowsNeedRebuild reports whether err should name the rebuild.
func rowsNeedRebuild(err error) bool {
	var pending *RejectionPendingError
	if errors.As(err, &pending) {
		return false
	}
	var refused *RefusedAfterFailedBuildError
	if errors.As(err, &refused) {
		return rowsNeedRebuild(refused.Refusal) && rowsNeedRebuild(refused.Build)
	}
	var missing *ProjectionMissingError
	var rows *storedRowsError
	if errors.As(err, &missing) || errors.As(err, &rows) {
		return true
	}
	var moved *StreamMovedError
	if errors.As(err, &moved) {
		return moved.LastVersion > moved.LoadedVersion
	}
	var replay *TreeReplayError
	return errors.As(err, &replay) && replay.Mismatch != ""
}
