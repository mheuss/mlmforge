package networkengine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/require"
)

// boxShape is the type a box's snapshots carry.
const boxShape = treeTypeUnilevel

func (e *boxEngine) DropStructure(_ context.Context, id string) (bool, error) {
	_, held := e.boxes[id]
	if e.dropErr != nil || e.dropsNothing {
		return false, e.dropErr
	}
	delete(e.boxes, id)
	return held, nil
}

func (e *boxEngine) TakeSnapshot(_ context.Context, id string) (*SnapshotResultDTO, error) {
	data, err := json.Marshal(e.boxes[id])
	return &SnapshotResultDTO{Format: 1, TreeType: cmp.Or(e.takenType, boxShape), Data: data}, errors.Join(err, e.fail)
}

func (e *boxEngine) RestoreSnapshot(_ context.Context, id string, _ int, _ string, data json.RawMessage) error {
	var items []string
	if err := errors.Join(json.Unmarshal(data, &items), e.fail); err != nil {
		return err
	}
	e.restored++
	e.boxes[id] = items
	return nil
}

// boxStore holds one box's projected version and items.
type boxStore struct {
	version         int64
	items           []string
	projectionCalls []string
	readErr         error
	// goodReads is how many reads succeed before readErr.
	goodReads int
	rowsErr   error
	countErr  error
}

func (s *boxStore) ProjectedVersion(_ context.Context, id string) (int64, bool, error) {
	if id != boxID {
		return 0, false, fmt.Errorf("asked for box %s, and the store holds box %s", id, boxID)
	}
	if s.goodReads > 0 {
		s.goodReads--
		return s.version, s.version > 0, nil
	}
	return s.version, s.version > 0, s.readErr
}

// boxKind holds what is specific to a box.
type boxKind struct {
	events platform.EventStore
	engine *boxEngine
	store  *boxStore
}

func (k boxKind) facts() *kindFacts { return &boxFacts }

func (k boxKind) storedRows(ctx context.Context, id string) (int64, bool, []string, error) {
	version, found, err := k.store.ProjectedVersion(ctx, id)
	return version, found, slices.Clone(k.store.items), err
}

func (k boxKind) checkRows(string, string, []string) error { return k.store.rowsErr }

func (k boxKind) size(rows []string) int { return len(rows) }

func (k boxKind) countRows(context.Context, string) (int, error) {
	return len(k.store.items), k.store.countErr
}

func (k boxKind) snapshotType(string) string { return boxShape }

func (k boxKind) create(_ context.Context, id, _ string) error {
	k.engine.boxes[id] = nil
	return k.engine.fail
}

func (k boxKind) replay(ctx context.Context, id, _ string, from, to int64, report func(ReplayProgress)) (replayResult, error) {
	reached, err := replayEvents(ctx, k.events, boxReplay{k.engine}, id, from, to, report)
	return replayResult{reached: reached}, err
}

func (k boxKind) compareRestored(_ context.Context, id string, rows []string) (string, error) {
	if held := k.engine.boxes[id]; !slices.Equal(held, rows) {
		return fmt.Sprintf("the engine holds %v; the store holds %v", held, rows), nil
	}
	return "", nil
}

func (k boxKind) compareReplayed(ctx context.Context, id string, _ replayResult, rows []string) (string, error) {
	return k.compareRestored(ctx, id, rows)
}

func (k boxKind) rejected(ev platform.Event) (rejectedEvent, error) { return decodeBoxRejection(ev) }

func decodeBoxRejection(ev platform.Event) (rejectedEvent, error) {
	var p boxPayload
	err := json.Unmarshal(ev.Payload, &p)
	return rejectedEvent{id: p.EventID, version: p.Version, eventType: p.Type}, err
}

func (k boxKind) redeliver(_ context.Context, _ string, ev platform.Event) error {
	k.store.projectionCalls = append(k.store.projectionCalls, "redeliver")
	return k.apply(ev)
}

func (k boxKind) project(_ context.Context, _ string, ev platform.Event) error {
	k.store.projectionCalls = append(k.store.projectionCalls, "project")
	return k.apply(ev)
}

func (k boxKind) apply(ev platform.Event) error {
	var p boxPayload
	if err := json.Unmarshal(ev.Payload, &p); err != nil {
		return err
	}
	if ev.Type == boxRejected && !boxFacts.rejectable[p.Type] {
		return fmt.Errorf("a box event of type %q cannot be rejected", p.Type)
	}
	if ev.Type == boxChanged {
		if err := k.engine.add(p.BoxID, p.Item); err != nil {
			return err
		}
		k.store.items = append(k.store.items, p.Item)
	}
	k.store.version = ev.Version
	return nil
}

func (k boxKind) cannotApply(_ context.Context, _, _ string, last platform.Event, retryErr error) (bool, error) {
	var failed *CatchUpFailedError
	return errors.As(retryErr, &failed) && failed.EventID == last.ID && errors.Is(failed.Err, errBoxFull), nil
}

// boxEnv is one box's stores and locker.
type boxEnv struct {
	events    platform.EventStore
	store     *boxStore
	snapshots SnapshotStore
	locker    TreeLocker
}

func newBoxEnv() *boxEnv {
	return &boxEnv{events: platform.NewMemoryEventStore(), store: &boxStore{}, snapshots: NewMemorySnapshotStore(),
		locker: NewMemoryTreeLocker()}
}

// core builds a core over an empty engine.
func (e *boxEnv) core() (*writerCore[string, []string], *boxEngine) {
	engine := newBoxEngine()
	return &writerCore[string, []string]{
		events: e.events, versions: e.store, snapshots: e.snapshots, engine: engine, locker: e.locker,
		lockWait: 50 * time.Millisecond, kind: boxKind{events: e.events, engine: engine, store: e.store},
	}, engine
}

func (e *boxEnv) save(t *testing.T, eventType string, p boxPayload) platform.Event {
	t.Helper()
	return saveBoxEvent(t, e.events, eventType, p)
}

// fill saves and projects a box that holds items.
func (e *boxEnv) fill(t *testing.T, items ...string) {
	t.Helper()
	e.save(t, boxCreated, boxPayload{})
	for _, item := range items {
		e.save(t, boxChanged, boxPayload{Item: item})
	}
	e.store.version, e.store.items = int64(len(items)+1), items
}

// snapshot stores a snapshot of the box at version.
func (e *boxEnv) snapshot(t *testing.T, version int64, snapshotType, data string) {
	t.Helper()
	requireStored(t, context.Background(), e.snapshots,
		Snapshot{TreeID: boxID, Version: version, Format: 1, TreeType: snapshotType, Data: []byte(data)})
}

// prepare loads the box through a fresh core.
func (e *boxEnv) prepare(t *testing.T) (prepared, *boxEngine, error) {
	t.Helper()
	c, engine := e.core()
	prep, err := c.prepare(context.Background(), boxID, "")
	return prep, engine, err
}

func (e *boxEnv) prepareErr(t *testing.T) string {
	t.Helper()
	_, _, err := e.prepare(t)
	require.Error(t, err)
	return err.Error()
}

func (e *boxEnv) prepareWarning(t *testing.T) string {
	t.Helper()
	prep, _, err := e.prepare(t)
	require.NoError(t, err)
	require.Len(t, prep.warnings, 1)
	return prep.warnings[0]
}
