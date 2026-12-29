package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/platform"
)

// structureNoun is the word messages use for one kind of structure. The empty
// noun is a tree's.
type structureNoun string

const treeNoun structureNoun = ""

func (n structureNoun) String() string {
	if n == treeNoun {
		return "tree"
	}
	return string(n)
}

// stream returns the name of the event stream of the structure id.
func (n structureNoun) stream(id string) string { return n.String() + "-" + id }

// structureClaimKey returns the claim key for a structure's ID.
func structureClaimKey(id uuid.UUID) string { return "structure:" + id.String() }

// projectedVersions reads the stream version a structure's stored rows reflect.
type projectedVersions interface {
	// ProjectedVersion returns found false when no version is recorded.
	ProjectedVersion(ctx context.Context, id string) (version int64, found bool, err error)
}

// structureEngine holds the engine calls that are the same for every kind of
// structure.
type structureEngine interface {
	StructureDropper
	TakeSnapshot(ctx context.Context, structure string) (*SnapshotResultDTO, error)
	RestoreSnapshot(ctx context.Context, structure string, format int, treeType string, data json.RawMessage) error
}

// kindFacts are the fixed facts about one kind of structure.
type kindFacts struct {
	noun       structureNoun
	idField    string          // the payload field that holds the structure's ID
	rejection  string          // the event type that rejects the event before it
	known      map[string]bool // the event types this kind supports
	rejectable map[string]bool // the event types a rejection may name
	// refusalToStore returns the refusal err carries. ok is false when err
	// carries none that is stored.
	refusalToStore func(err error) (refusal storedRefusal, ok bool)
	// refusalStream names the stream a structure's refusals are stored on.
	refusalStream func(id string) string
	// rebuildCommand is the command that rebuilds a structure's stored rows, up
	// to the structure's ID. It is empty for a kind that has none.
	rebuildCommand string
}

// storedRefusal is what a stored refusal says about why a write was refused.
type storedRefusal struct {
	code    string
	message string
}

// rejectedEvent is the event a rejection names.
type rejectedEvent struct {
	id        string
	version   int64
	eventType string
}

// structureKind is what one kind of structure supplies to a writerCore. S is
// the shape its stream records. R is the rows its store holds for one structure.
type structureKind[S, R any] interface {
	facts() *kindFacts
	// storedRows returns the projected version and the active rows, read
	// together. found is false when no version is recorded.
	storedRows(ctx context.Context, id string) (version int64, found bool, rows R, err error)
	// checkRows refuses rows a structure of shape cannot have.
	checkRows(id string, shape S, rows R) error
	// size returns how many active rows rows holds.
	size(rows R) int
	// countRows reads how many active rows the store holds.
	countRows(ctx context.Context, id string) (int, error)
	// snapshotType returns the type a snapshot of shape records.
	snapshotType(shape S) string
	// create creates the empty structure shape describes in the engine.
	create(ctx context.Context, id string, shape S) error
	// replay applies events from through to of the stream to the engine.
	replay(ctx context.Context, id string, shape S, from, to int64, report func(ReplayProgress)) (replayResult, error)
	// compareRestored compares a structure built from a snapshot with rows. It
	// returns what differs. mismatch is "" when nothing differs. It is also ""
	// when err is set.
	compareRestored(ctx context.Context, id string, rows R) (mismatch string, err error)
	// compareReplayed compares a structure built from its whole stream with
	// rows. It returns what differs. mismatch is "" when nothing differs. It is
	// also "" when err is set.
	compareReplayed(ctx context.Context, id string, replayed replayResult, rows R) (mismatch string, err error)
	// rejected returns the event that rejection names. It does not check which
	// structure the payload names.
	rejected(rejection platform.Event) (rejectedEvent, error)
	// redeliver projects an event saved by an earlier write.
	redeliver(ctx context.Context, shape S, event platform.Event) error
	// project projects a saved event. The engine may not hold the structure when
	// event is a rejection. It refuses a rejection of a type that cannot be
	// rejected. A kind may implement both the same way.
	project(ctx context.Context, shape S, event platform.Event) error
	// cannotApply reports whether a failed retry of last shows that last cannot
	// apply. retryErr may be about the load or an earlier event, which shows
	// nothing about last.
	cannotApply(ctx context.Context, id string, shape S, last platform.Event, retryErr error) (bool, error)
}

// refusalSource builds the event that records a refusal, and recognizes it.
type refusalSource interface {
	refusalEvent(ctx context.Context, id string, refusal storedRefusal) (platform.NewEvent, error)
	// checkStored takes a stored event with the refusal event's ID. It returns nil
	// when that event records this refusal, and otherwise why it does not.
	checkStored(stored platform.Event) error
}

// writerCore appends one kind of structure's events and projects them, one
// structure at a time.
type writerCore[S, R any] struct {
	events    platform.EventStore
	versions  projectedVersions
	snapshots SnapshotStore
	engine    structureEngine
	locker    TreeLocker
	lockWait  time.Duration
	kind      structureKind[S, R]
	progress  func(ReplayProgress) // may be nil
}

// OnReplayProgress sets what the writer calls while a long replay runs.
func (c *writerCore[S, R]) OnReplayProgress(report func(ReplayProgress)) { c.progress = report }

// errNothingToChange is what a plan returns when the structure is already as the
// request asks.
var errNothingToChange = errors.New("nothing has to change")

// writeCheck returns why a write would not apply, or nil.
type writeCheck func(ctx context.Context) error

// structureWrite is one operation, ready for the locked part of the write.
type structureWrite[S any] struct {
	id    uuid.UUID
	shape S
	// build returns the event to append and the check to make first, for the
	// shape the write goes ahead with. It runs before the structure is loaded.
	// Its check is required.
	build func(shape S) (platform.NewEvent, writeCheck, error)
	// plan stands in for build in a write decided from the loaded structure. It
	// runs after catch-up. It may return errNothingToChange. Its check is nil when
	// the plan has already been checked.
	plan func(ctx context.Context, shape S) (platform.NewEvent, writeCheck, error)
	// underLock, when set, returns the shape the write goes ahead with in place
	// of shape.
	underLock func(ctx context.Context) (S, error)
	// beforeAppend, when set, is given the event once its check has passed. Its
	// error stops the append.
	beforeAppend func(event platform.NewEvent) error
	// refusal, when set, is what to record when plan or the check returns a
	// refusal that is stored.
	refusal refusalSource
	// repeat, when set, finds an earlier try of the request. The write saves at
	// most one change for the request. shape must then be the saved change's
	// shape too.
	repeat *repeatCheck
}

// write runs the locked part of a write.
func (c *writerCore[S, R]) write(ctx context.Context, op structureWrite[S]) (result WriteResult, err error) {
	id := op.id.String()
	stream := c.kind.facts().noun.stream(id)
	result.Stream = stream

	unlock, err := c.lock(ctx, op.id)
	if err != nil {
		return result, err
	}
	defer func() {
		result.ReleaseErr = unlock()
	}()
	defer func() {
		err = c.dropUnusable(ctx, id, err)
		result.ProjectionErr = c.dropUnusable(ctx, id, result.ProjectionErr)
	}()

	// Must stay under the lock and before underLock and build. Either may refuse
	// a request that is already saved.
	if op.repeat != nil {
		saved, err := c.savedBefore(ctx, stream, op.repeat)
		if isRefusal(err) {
			return result, err
		}
		if err != nil {
			return result, fmt.Errorf("%w; nothing was appended", err)
		}
		if saved != nil {
			err = c.finishRepeat(ctx, op, *saved, &result)
			return result, err
		}
	}
	shape := op.shape
	if op.underLock != nil {
		if shape, err = op.underLock(ctx); err != nil {
			return result, err
		}
	}
	var event platform.NewEvent
	var check writeCheck
	if op.build != nil {
		if event, check, err = op.build(shape); err != nil {
			return result, err
		}
	}
	if op.plan == nil && check == nil {
		return result, fmt.Errorf("the %q write to stream %s has no plan and no check; nothing was appended", event.Type, stream)
	}
	prep, err := c.prepare(ctx, id, shape)
	result.Warnings = prep.warnings
	if err != nil {
		return result, err
	}
	loaded, found, last := prep.loaded, prep.found, prep.last
	var expected int64
	if last != nil {
		expected = last.Version
		if result.CaughtUp, err = c.catchUp(ctx, id, stream, shape, *last, loaded, found); err != nil {
			return result, err
		}
	}
	if op.plan != nil {
		if event, check, err = op.plan(ctx, shape); errors.Is(err, errNothingToChange) {
			result.Unchanged = true
			return result, nil
		} else if err != nil {
			result.Refusal, err = c.recordRefusal(ctx, id, op.refusal, codePolicyRefusal(err))
			return result, err
		}
	}
	if check != nil {
		if err := check(ctx); err != nil {
			result.Refusal, err = c.recordRefusal(ctx, id, op.refusal, codePolicyRefusal(err))
			return result, err
		}
	}
	if op.repeat != nil {
		event.ID = op.repeat.eventID
	}
	if op.beforeAppend != nil {
		if err := op.beforeAppend(event); err != nil {
			return result, fmt.Errorf("%w; nothing was appended", err)
		}
	}
	// The first event creates the structure, so it claims the ID.
	if expected == 0 {
		event.ClaimKey = structureClaimKey(op.id)
	}
	version, err := c.append(ctx, stream, expected, event, op.repeat)
	if err != nil {
		if op.repeat != nil && lostRace(err) {
			err = c.answerLostRace(ctx, op, err, &result)
		}
		return result, err
	}
	projectionErr := c.project(ctx, stream, shape, event.ID, version)
	var observed *ProjectionObservation
	if projectionErr != nil {
		observed = c.observe(ctx, id)
	}
	// Must stay after project and observe. A rejection that either one met is then
	// already in the stream. Must stay before the snapshot.
	saved := platform.Event{ID: event.ID, Stream: stream, Version: version}
	if err := c.reportSaved(ctx, op.repeat, saved, projectionErr, observed, &result); err != nil {
		return result, err
	}
	if projectionErr == nil && version-prep.snapshotVersion >= snapshotInterval {
		result.Warnings = append(result.Warnings, c.maybeSnapshot(ctx, id, shape, version, prep)...)
	}
	return result, nil
}

// structureLoad is one load, ready for its locked part.
type structureLoad[S any] struct {
	id    uuid.UUID
	shape S
	// underLock, when set, returns the shape the load goes ahead with in place
	// of shape.
	underLock func(ctx context.Context) (S, error)
}

// load builds the structure under its lock, and brings its store level with its
// stream when the store is one event behind. It leaves the result's ID unset.
func (c *writerCore[S, R]) load(ctx context.Context, op structureLoad[S]) (result LoadResult, err error) {
	id, noun := op.id.String(), c.kind.facts().noun
	unlock, err := c.lock(ctx, op.id)
	if err != nil {
		return result, err
	}
	defer func() {
		result.ReleaseErr = unlock()
	}()
	defer func() { err = c.dropUnusable(ctx, id, err) }()
	shape := op.shape
	if op.underLock != nil {
		if shape, err = op.underLock(ctx); err != nil {
			return result, err
		}
	}

	prep, err := c.prepare(ctx, id, shape)
	result.Warnings = prep.warnings
	if err != nil {
		return result, err
	}
	loaded, found, last := prep.loaded, prep.found, prep.last
	if last == nil || last.Version != loaded+1 {
		result.Nodes = prep.nodes
		return result, nil
	}
	if result.CaughtUp, err = c.catchUp(ctx, id, noun.stream(id), shape, *last, loaded, found); err != nil {
		return result, err
	}
	after, afterFound, err := c.versions.ProjectedVersion(ctx, id)
	if err != nil {
		return result, fmt.Errorf("read the projected version of %s %s after redelivering version %d: %w",
			noun, id, last.Version, err)
	}
	result.ProjectedAfter = &ProjectionObservation{Version: after, Found: afterFound}
	nodes, err := c.kind.countRows(ctx, id)
	if err != nil {
		return result, fmt.Errorf("read the active rows of %s %s after redelivering version %d: %w",
			noun, id, last.Version, err)
	}
	result.Nodes = nodes
	return result, nil
}

// storeReadError is a failed store read, carrying what was being read.
type storeReadError struct {
	what string
	err  error
}

func (e *storeReadError) Error() string { return e.what + ": " + e.err.Error() }
func (e *storeReadError) Unwrap() error { return e.err }

// prepared is the result of building a structure for one operation.
type prepared struct {
	loaded   int64
	found    bool
	last     *platform.Event
	nodes    int
	warnings []string
	// the version of the snapshot this load kept, or 0 when it kept none
	snapshotVersion int64
	// the load's snapshot read returned an error
	snapshotReadFailed bool
}

// prepare builds the structure in the engine and refuses a stream the store
// cannot be brought level with by one redelivery.
func (c *writerCore[S, R]) prepare(ctx context.Context, id string, shape S) (prepared, error) {
	var prep prepared
	noun := c.kind.facts().noun
	stream := noun.stream(id)
	loaded, found, rows, err := c.kind.storedRows(ctx, id)
	if err != nil {
		readErr := &storeReadError{
			what: fmt.Sprintf("read the projected version and active rows of %s %s; nothing was appended", noun, id), err: err,
		}
		var wrong *storedRowsError
		if errors.As(err, &wrong) {
			// loaded is not usable after an error, so the version is read again.
			if loaded, found, err = c.versions.ProjectedVersion(ctx, id); err == nil {
				return prep, c.failedBuild(ctx, id, loaded, found, readErr)
			}
		}
		return prep, readErr
	}
	if buildErr := c.build(ctx, id, shape, loaded, rows, &prep); buildErr != nil {
		return prep, c.failedBuild(ctx, id, loaded, found, buildErr)
	}
	last, err := c.events.ReadLastEvent(ctx, stream)
	if err != nil {
		return prep, fmt.Errorf("read the last event of stream %s; nothing was appended: %w", stream, err)
	}
	if err := c.checkStream(ctx, id, last, loaded, found, nil); err != nil {
		return prep, c.adviseRebuild(id, err)
	}
	prep.loaded, prep.found, prep.last, prep.nodes = loaded, found, last, c.kind.size(rows)
	return prep, nil
}

// failedBuild returns the report of wrong stored rows or a failed build.
func (c *writerCore[S, R]) failedBuild(ctx context.Context, id string, loaded int64, found bool, buildErr error) error {
	last, err := c.events.ReadLastEvent(ctx, c.kind.facts().noun.stream(id))
	if err != nil {
		// Without the last event, rows ahead of the stream look like any wrong
		// rows, so the report names no rebuild.
		return buildErr
	}
	if err := c.checkStream(ctx, id, last, loaded, found, buildErr); err != nil {
		return c.adviseRebuild(id, err)
	}
	return c.adviseRebuild(id, buildErr)
}

// checkStream refuses a stream whose last event the store cannot be brought
// level with by one redelivery.
func (c *writerCore[S, R]) checkStream(ctx context.Context, id string, last *platform.Event, loaded int64, found bool,
	buildErr error) error {
	facts := c.kind.facts()
	if pending := c.pendingRejection(id, last, loaded, found, buildErr); pending != nil {
		return pending
	}
	if last != nil && last.Type == facts.rejection && last.Version == loaded {
		if err := c.checkRejectionTarget(ctx, facts.noun.stream(id), *last); err != nil {
			return withBuildErr(fmt.Errorf("%w; nothing was appended", err), buildErr)
		}
	}
	var lastVersion int64
	if last != nil {
		lastVersion = last.Version
	}
	return withBuildErr(checkLoadedVersion(facts.noun, id, loaded, found, lastVersion), buildErr)
}

// withBuildErr adds a failed build to a stream refusal.
func withBuildErr(streamErr, buildErr error) error {
	if streamErr == nil || buildErr == nil {
		return streamErr
	}
	return &RefusedAfterFailedBuildError{Refusal: streamErr, Build: buildErr}
}

// checkLoadedVersion refuses a stream whose last version is neither the
// version the structure was loaded at nor one past it.
func checkLoadedVersion(noun structureNoun, id string, loaded int64, found bool, last int64) error {
	if last == loaded || last == loaded+1 {
		return nil
	}
	if !found {
		return &ProjectionMissingError{TreeID: id, LastVersion: last, noun: noun}
	}
	return &StreamMovedError{TreeID: id, LoadedVersion: loaded, LastVersion: last, noun: noun}
}

// observe reads the structure's projected version with a context the caller's
// cancellation does not reach.
func (c *writerCore[S, R]) observe(ctx context.Context, id string) *ProjectionObservation {
	readCtx, cancel := detachedRead(ctx)
	defer cancel()
	version, found, err := c.versions.ProjectedVersion(readCtx, id)
	return &ProjectionObservation{Version: version, Found: found, Err: err}
}

// lock takes the structure's lock, waiting at most c.lockWait.
func (c *writerCore[S, R]) lock(ctx context.Context, id uuid.UUID) (func() error, error) {
	noun := c.kind.facts().noun
	start := time.Now()
	lockCtx, cancel := context.WithTimeout(ctx, c.lockWait)
	defer cancel()

	unlock, err := c.locker.Lock(lockCtx, id)
	if err == nil {
		return unlock, nil
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, fmt.Errorf("the lock on %s %s was not acquired; the caller's context ended after %s: %w",
			noun, id, time.Since(start).Round(time.Millisecond), ctxErr)
	}
	if errors.Is(lockCtx.Err(), context.DeadlineExceeded) {
		return nil, &TreeLockWaitError{TreeID: id.String(), Waited: c.lockWait, Err: err, noun: noun}
	}
	return nil, fmt.Errorf("lock %s %s: %w", noun, id, err)
}

// dropUnusable drops the structure when err reports it unusable, and returns
// err with any error the drop returned.
func (c *writerCore[S, R]) dropUnusable(ctx context.Context, id string, err error) error {
	if !isEngineCode(err, engineCodeTreeUnusable) {
		return err
	}
	dropCtx, cancel := detachedWrite(ctx)
	defer cancel()
	if _, dropErr := c.engine.DropStructure(dropCtx, id); dropErr != nil {
		return fmt.Errorf("%w; dropping the structure of %s %s returned: %w", err, c.kind.facts().noun, id, dropErr)
	}
	return err
}

// catchUp redelivers the stream's last event when the load did not replay it.
func (c *writerCore[S, R]) catchUp(ctx context.Context, id, stream string, shape S, last platform.Event, loaded int64, found bool) (*CaughtUpEvent, error) {
	facts := c.kind.facts()
	// An unlisted type is refused rather than reported as caught up.
	if !facts.known[last.Type] {
		return nil, fmt.Errorf("stream %s ends with event %s at version %d of type %q, which catch-up does not redeliver; nothing was appended",
			stream, last.ID, last.Version, last.Type)
	}
	if last.Type == facts.rejection {
		if pending := c.pendingRejection(id, &last, loaded, found, nil); pending != nil {
			return nil, pending
		}
		if err := c.checkRejectionTarget(ctx, stream, last); err != nil {
			return nil, fmt.Errorf("%w; nothing was appended", err)
		}
	}
	if found && last.Version == loaded {
		return nil, nil
	}
	if err := c.kind.redeliver(ctx, shape, last); err != nil {
		return nil, &CatchUpFailedError{TreeID: id, EventID: last.ID, Version: last.Version, Type: last.Type, Err: err, noun: facts.noun}
	}
	return &CaughtUpEvent{EventID: last.ID, Version: last.Version, Type: last.Type}, nil
}

// append appends one event at the expected version and returns the version it
// landed at. An error means the event is not known to have landed. repeat is nil
// when the event's ID does not come from its request.
func (c *writerCore[S, R]) append(ctx context.Context, stream string, expected int64, event platform.NewEvent,
	repeat *repeatCheck) (int64, error) {
	version := expected + 1
	appendErr := c.events.Append(ctx, stream, expected, []platform.NewEvent{event})
	if appendErr == nil {
		return version, nil
	}
	var conflict *platform.ConcurrencyError
	if errors.As(appendErr, &conflict) {
		return 0, &appendConflictError{stream: stream, expected: expected, err: appendErr}
	}
	var taken *platform.ClaimTakenError
	if errors.As(appendErr, &taken) {
		return 0, refusedAs(RefusalStructureIDInUse, fmt.Errorf("append to stream %s was refused: %w; nothing was appended", stream, appendErr))
	}
	var duplicate *platform.DuplicateEventIDError
	if errors.As(appendErr, &duplicate) {
		return 0, fmt.Errorf("append to stream %s was refused: %w; nothing was appended", stream, appendErr)
	}
	if errors.Is(appendErr, platform.ErrInvalidStreamName) || errors.Is(appendErr, platform.ErrEmptyAppend) ||
		errors.Is(appendErr, platform.ErrInvalidEvent) {
		return 0, fmt.Errorf("append event %s to stream %s: %w", event.ID, stream, appendErr)
	}

	// The commit may have landed and its reply been lost. The read that decides
	// it must not end with the caller's context.
	readCtx, cancel := detachedRead(ctx)
	defer cancel()
	stored, readErr := c.events.ReadStream(readCtx, stream, version, 1)
	if readErr != nil {
		return 0, &AppendOutcomeUnknownError{
			Stream: stream, Version: version, EventID: event.ID, AppendErr: appendErr, ReadErr: readErr,
		}
	}
	if len(stored) == 1 && stored[0].Version == version {
		if sameUUID(stored[0].ID, event.ID) {
			if repeat != nil {
				err := repeat.requireSame(stored[0])
				if isRefusal(err) {
					return 0, err
				}
				if err != nil {
					return 0, &AppendOutcomeUnknownError{
						Stream: stream, Version: version, EventID: event.ID, AppendErr: appendErr, ReadErr: err,
					}
				}
			}
			return version, nil
		}
		if repeat != nil {
			return 0, &versionTakenError{fmt.Errorf("append event %s to stream %s at version %d returned: %w; a read of that version found event %s",
				event.ID, stream, version, appendErr, stored[0].ID)}
		}
		return 0, &versionTakenError{fmt.Errorf("append event %s to stream %s at version %d returned: %w; a read of that version found event %s, so event %s was not appended",
			event.ID, stream, version, appendErr, stored[0].ID, event.ID)}
	}
	return 0, fmt.Errorf("append event %s to stream %s at version %d returned: %w; a read of that version found no event",
		event.ID, stream, version, appendErr)
}

// project reads the event stored at version and projects that copy.
func (c *writerCore[S, R]) project(ctx context.Context, stream string, shape S, eventID string, version int64) error {
	stored, err := c.events.ReadStream(ctx, stream, version, 1)
	if err != nil {
		return fmt.Errorf("read back event %s at version %d in stream %s: %w", eventID, version, stream, err)
	}
	if len(stored) == 0 {
		return fmt.Errorf("read back at version %d in stream %s found no event; event %s was not projected",
			version, stream, eventID)
	}
	if stored[0].Version != version {
		return fmt.Errorf("read back at version %d in stream %s returned event %s at version %d; event %s was not projected",
			version, stream, stored[0].ID, stored[0].Version, eventID)
	}
	if !sameUUID(stored[0].ID, eventID) {
		return fmt.Errorf("stream %s holds event %s at version %d, where event %s was appended; nothing was projected",
			stream, stored[0].ID, version, eventID)
	}
	if stored[0].Type == c.kind.facts().rejection {
		if err := c.checkRejectionTarget(ctx, stream, stored[0]); err != nil {
			return fmt.Errorf("project event %s at version %d in stream %s: %w", eventID, version, stream, err)
		}
	}
	if err := c.kind.project(ctx, shape, stored[0]); err != nil {
		return fmt.Errorf("project event %s at version %d in stream %s: %w", eventID, version, stream, err)
	}
	return nil
}
