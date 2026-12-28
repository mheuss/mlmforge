package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// snapshotInterval is how many events a stream moves past its stored snapshot
// before a write takes a new one.
const snapshotInterval = 1000

// build checks the store's rows, then builds the structure in the engine from a
// usable snapshot and the events after it, or from the whole stream.
func (c *writerCore[S, R]) build(ctx context.Context, id string, shape S, projected int64, rows R, prep *prepared) error {
	noun := c.kind.facts().noun
	if err := c.kind.checkRows(id, shape, rows); err != nil {
		return fmt.Errorf("load %s %s; nothing was appended: %w", noun, id, &storedRowsError{err})
	}
	snap, ok, err := c.usableSnapshot(ctx, id, shape, projected, prep)
	if err != nil {
		return fmt.Errorf("load %s %s; nothing was appended: %w", noun, id, err)
	}
	if !ok {
		return c.buildFromStream(ctx, id, shape, projected, rows)
	}
	restored, buildErr := c.buildFromSnapshot(ctx, id, shape, projected, rows, snap)
	if buildErr == nil {
		return nil
	}
	if !snapshotFallsBack(buildErr) {
		return fmt.Errorf("load %s %s; nothing was appended: %w", noun, id, buildErr)
	}
	if err := c.dropBuilt(ctx, id, projected, restored, buildErr); err != nil {
		return fmt.Errorf("load %s %s; nothing was appended: %w", noun, id, err)
	}
	c.discardSnapshot(ctx, id, snap.Version, prep, fmt.Sprintf(
		"the snapshot of %s %s at version %d could not be used (%s); dropped the structure", noun, id, snap.Version, buildErr))
	return c.buildFromStream(ctx, id, shape, projected, rows)
}

// usableSnapshot returns the stored snapshot when a load can restore it, and
// deletes one it cannot.
func (c *writerCore[S, R]) usableSnapshot(ctx context.Context, id string, shape S, projected int64,
	prep *prepared) (Snapshot, bool, error) {
	noun := c.kind.facts().noun
	snap, found, err := c.snapshots.Get(ctx, id)
	if err != nil {
		prep.snapshotReadFailed = true
		prep.warnings = append(prep.warnings,
			fmt.Sprintf("reading the snapshot of %s %s returned: %s", noun, id, err))
		return Snapshot{}, false, nil
	}
	if !found {
		return Snapshot{}, false, nil
	}
	prep.snapshotVersion = snap.Version
	reason, err := c.unusableReason(ctx, id, shape, projected, snap)
	if err != nil {
		return Snapshot{}, false, err
	}
	if reason != "" {
		c.discardSnapshot(ctx, id, snap.Version, prep, fmt.Sprintf("the snapshot of %s %s %s", noun, id, reason))
		return Snapshot{}, false, nil
	}
	return snap, true, nil
}

// unusableReason states why snap cannot seed a load, or returns "".
func (c *writerCore[S, R]) unusableReason(ctx context.Context, id string, shape S, projected int64,
	snap Snapshot) (string, error) {
	facts := c.kind.facts()
	stream := facts.noun.stream(id)
	if snap.Version > projected {
		return fmt.Sprintf("is at version %d, above the projected version %d", snap.Version, projected), nil
	}
	if want := c.kind.snapshotType(shape); snap.TreeType != want {
		return fmt.Sprintf("records %s type %s, and version 1 of stream %s records %s",
			facts.noun, snap.TreeType, stream, want), nil
	}
	if !json.Valid(snap.Data) {
		return fmt.Sprintf("at version %d holds %d bytes that are not valid JSON", snap.Version, len(snap.Data)), nil
	}
	if snap.Version == projected {
		return "", nil
	}
	next, err := c.events.ReadStream(ctx, stream, snap.Version+1, 1)
	if err != nil {
		return "", &TreeReplayError{TreeID: id, Stage: TreeReplayStageReplay, ProjectedVersion: projected, noun: facts.noun,
			Err: fmt.Errorf("read version %d of stream %s after the snapshot: %w", snap.Version+1, stream, err)}
	}
	if len(next) == 1 && next[0].Type == facts.rejection {
		if p, err := c.kind.rejected(next[0]); err == nil && p.version == snap.Version {
			return fmt.Sprintf("is at version %d, and rejection %s at version %d names that version",
				snap.Version, next[0].ID, next[0].Version), nil
		}
	}
	return "", nil
}

// buildFromSnapshot restores snap, replays the events after it through
// projected, and checks the result against rows. restored reports whether the
// restore landed.
func (c *writerCore[S, R]) buildFromSnapshot(ctx context.Context, id string, shape S, projected int64,
	rows R, snap Snapshot) (restored bool, err error) {
	if err := c.engine.RestoreSnapshot(ctx, id, snap.Format, snap.TreeType, json.RawMessage(snap.Data)); err != nil {
		return false, &TreeReplayError{TreeID: id, Stage: TreeReplayStageRestore, ProjectedVersion: projected,
			Err: fmt.Errorf("restore the snapshot at version %d: %w", snap.Version, err), noun: c.kind.facts().noun}
	}
	res, err := c.kind.replay(ctx, id, shape, snap.Version+1, projected, c.progress)
	if err != nil {
		return true, err
	}
	mismatch, err := c.kind.compareRestored(ctx, id, rows)
	return true, c.membershipError(id, projected, res, mismatch, err)
}

// membershipError returns the error for a comparison that failed or found a
// mismatch, and nil otherwise.
func (c *writerCore[S, R]) membershipError(id string, projected int64, res replayResult, mismatch string, err error) error {
	if err == nil && mismatch == "" {
		return nil
	}
	return &TreeReplayError{TreeID: id, Stage: TreeReplayStageMembership, ReachedVersion: res.reached,
		ProjectedVersion: projected, Mismatch: mismatch, Err: err, noun: c.kind.facts().noun}
}

// snapshotFallsBack reports whether a failed snapshot build may be dropped and
// replaced by a full replay.
func snapshotFallsBack(err error) bool {
	var replay *TreeReplayError
	if errors.As(err, &replay) && replay.Mismatch != "" {
		return true
	}
	var engineErr *EngineError
	if !errors.As(err, &engineErr) {
		return false
	}
	// Dropping here would remove a structure this load did not create.
	if replay != nil && replay.Stage == TreeReplayStageRestore && engineErr.Code == engineCodeTreeExists {
		return false
	}
	return true
}

// dropBuilt drops the structure a failed snapshot build left. cause is that
// failure, kept on any error the drop returns.
func (c *writerCore[S, R]) dropBuilt(ctx context.Context, id string, projected int64, restored bool, cause error) error {
	var reached int64
	var replay *TreeReplayError
	if errors.As(cause, &replay) {
		reached = replay.ReachedVersion
	}
	noun := c.kind.facts().noun
	dropped, err := c.engine.DropStructure(ctx, id)
	if err != nil {
		return &TreeReplayError{TreeID: id, Stage: TreeReplayStageDrop, ReachedVersion: reached,
			ProjectedVersion: projected, Err: fmt.Errorf("%w; the drop followed: %w", err, cause), noun: noun}
	}
	if restored && !dropped {
		return &TreeReplayError{TreeID: id, Stage: TreeReplayStageDrop, ReachedVersion: reached,
			ProjectedVersion: projected, Observed: "the restore succeeded, and drop_structure reported no structure named " + id,
			Err: cause, noun: noun}
	}
	return nil
}

// discardSnapshot deletes the structure's snapshot at version, and records one
// warning stating what was observed and what the delete did.
func (c *writerCore[S, R]) discardSnapshot(ctx context.Context, id string, version int64, prep *prepared, observed string) {
	prep.snapshotVersion = 0
	if err := c.snapshots.Delete(ctx, id, version); err != nil {
		prep.warnings = append(prep.warnings,
			fmt.Sprintf("%s; deleting the snapshot returned: %s", observed, err))
		return
	}
	prep.warnings = append(prep.warnings, fmt.Sprintf("%s; deleted the snapshot", observed))
}

// buildFromStream creates the structure, replays events 1 through projected,
// and checks the result against rows.
func (c *writerCore[S, R]) buildFromStream(ctx context.Context, id string, shape S, projected int64, rows R) error {
	noun := c.kind.facts().noun
	if err := c.kind.create(ctx, id, shape); err != nil {
		return fmt.Errorf("create %s %s in the engine; nothing was appended: %w", noun, id,
			&TreeReplayError{TreeID: id, Stage: TreeReplayStageCreate, ProjectedVersion: projected, Err: err, noun: noun})
	}
	res, err := c.kind.replay(ctx, id, shape, 1, projected, c.progress)
	if err != nil {
		return fmt.Errorf("load %s %s; nothing was appended: %w", noun, id, err)
	}
	mismatch, err := c.kind.compareReplayed(ctx, id, res, rows)
	if err := c.membershipError(id, projected, res, mismatch, err); err != nil {
		return fmt.Errorf("load %s %s; nothing was appended: %w", noun, id, err)
	}
	return nil
}

// maybeSnapshot takes a snapshot of the structure at version unless its last
// attempt counts and is less than snapshotInterval behind, and records the attempt.
func (c *writerCore[S, R]) maybeSnapshot(ctx context.Context, id string, shape S, version int64,
	prep prepared) []string {
	noun := c.kind.facts().noun
	last, found, err := c.snapshots.LastAttempt(ctx, id)
	if err != nil {
		return []string{fmt.Sprintf("reading the last snapshot attempt of %s %s at version %d returned: %s; no snapshot was taken",
			noun, id, version, err)}
	}
	if found && attemptHonored(last, prep) && version-last.Version < snapshotInterval {
		if last.Stored {
			if prep.snapshotVersion != 0 || prep.snapshotReadFailed {
				return nil
			}
			return []string{fmt.Sprintf("skipped the snapshot of %s %s at version %d; the last attempt, at version %d, stored a snapshot, "+
				"and this load used no snapshot; no snapshot was taken", noun, id, version, last.Version)}
		}
		return []string{fmt.Sprintf("skipped the snapshot of %s %s at version %d; the last attempt, at version %d, stored nothing: %s",
			noun, id, version, last.Version, last.Observed)}
	}
	warning, attempted, stored := c.takeSnapshot(ctx, id, shape, version)
	var warnings []string
	if warning != "" {
		warnings = append(warnings, warning)
	}
	if !attempted {
		return warnings
	}
	// Detached so a take or put that failed on the caller's cancellation is still recorded.
	recordCtx, cancel := detachedWrite(ctx)
	defer cancel()
	attempt := SnapshotAttempt{TreeID: id, Version: version, Stored: stored}
	if !stored {
		attempt.Observed = storableObserved(warning)
	}
	if err := c.snapshots.RecordAttempt(recordCtx, attempt); err != nil {
		warnings = append(warnings, fmt.Sprintf("recording the snapshot attempt of %s %s at version %d returned: %s",
			noun, id, version, err))
	}
	return warnings
}

// attemptHonored reports whether the backoff counts a, given what the load read, kept and projected.
func attemptHonored(a SnapshotAttempt, prep prepared) bool {
	return !a.Stored || prep.snapshotReadFailed || prep.snapshotVersion >= a.Version || a.Version <= prep.loaded
}

// storableObserved returns s with each run of invalid UTF-8, and each NUL byte,
// replaced by U+FFFD.
func storableObserved(s string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\x00", "\uFFFD")
}

// takeSnapshot stores the engine's snapshot of the structure at version. It
// returns a warning when no snapshot was stored, and reports whether the engine
// was asked for one and whether the store kept it.
func (c *writerCore[S, R]) takeSnapshot(ctx context.Context, id string, shape S,
	version int64) (warning string, attempted, stored bool) {
	noun := c.kind.facts().noun
	projected, found, err := c.versions.ProjectedVersion(ctx, id)
	if err != nil {
		return fmt.Sprintf("reading the projected version of %s %s before a snapshot returned: %s; no snapshot was stored",
			noun, id, err), false, false
	}
	if !found || projected != version {
		return fmt.Sprintf("%s %s has projected version %d (projection row found: %t) after the write at version %d; no snapshot was stored",
			noun, id, projected, found, version), false, false
	}
	taken, err := c.engine.TakeSnapshot(ctx, id)
	if err != nil {
		return fmt.Sprintf("taking a snapshot of %s %s at version %d returned: %s", noun, id, version, err), true, false
	}
	if want := c.kind.snapshotType(shape); taken.TreeType != want {
		return fmt.Sprintf("take_snapshot for %s %s at version %d returned %s type %s, and version 1 records %s; no snapshot was stored",
			noun, id, version, noun, taken.TreeType, want), true, false
	}
	stored, err = c.snapshots.Put(ctx, Snapshot{TreeID: id, Version: version, Format: taken.Format,
		TreeType: taken.TreeType, Data: taken.Data})
	if err != nil {
		return fmt.Sprintf("storing the snapshot of %s %s at version %d returned: %s", noun, id, version, err), true, false
	}
	if !stored {
		return fmt.Sprintf("storing the snapshot of %s %s at version %d stored nothing; the store reported no row written",
			noun, id, version), true, false
	}
	return "", true, true
}
