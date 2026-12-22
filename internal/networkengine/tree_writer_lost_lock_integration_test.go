package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// lockKillingEvents ends the tree lock's backend after its first successful
// append, then runs meanwhile before returning.
type lockKillingEvents struct {
	platform.EventStore
	t         *testing.T
	pool      *pgxpool.Pool
	meanwhile func()
	once      sync.Once
}

func (e *lockKillingEvents) Append(ctx context.Context, stream string, expected int64, events []platform.NewEvent) error {
	if err := e.EventStore.Append(ctx, stream, expected, events); err != nil {
		return err
	}
	e.once.Do(func() {
		terminateTreeLockHolder(e.t, e.pool)
		e.meanwhile()
	})
	return nil
}

// terminateTreeLockHolder ends the one backend holding a tree lock.
func terminateTreeLockHolder(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		`SELECT pg_terminate_backend(a.pid, 5000)
		   FROM pg_locks l JOIN pg_stat_activity a ON a.pid = l.pid
		  WHERE l.locktype = 'advisory' AND l.granted AND a.application_name = $1`,
		treeLockApplicationName)
	require.NoError(t, err)
	ended, err := pgx.CollectRows(rows, pgx.RowTo[bool])
	require.NoError(t, err)
	require.Equal(t, []bool{true}, ended,
		"pg_terminate_backend(pid, 5000) results for backends named %q holding an advisory lock", treeLockApplicationName)
}

// buildSponsorChain adds root as the tree's root, then places a, b and c under
// it, sponsored by root, a and b.
func (it *writerIntegration) buildSponsorChain(t *testing.T, tree, root, a, b, c string) {
	t.Helper()
	it.addUnilevelRoot(t, tree, root)
	for i, p := range []struct{ user, sponsor string }{{a, root}, {b, a}, {c, b}} {
		res, err := it.writer(t).Place(context.Background(), PlaceRequest{
			Actor: testActor, Reason: testReason,
			TreeID: tree, UserID: p.user, ParentID: root, SponsorID: p.sponsor,
			EnrolledAt: writeTime.Add(time.Duration(i+1) * time.Hour),
		})
		require.NoError(t, err)
		require.NoError(t, res.ProjectionErr)
	}
}

// activeSponsors maps each active user in tree to the sponsor its row names.
func activeSponsors(t *testing.T, store TreeStore, tree string) map[string]string {
	t.Helper()
	rows, err := store.GetByTree(context.Background(), tree)
	require.NoError(t, err)
	sponsors := make(map[string]string, len(rows))
	for _, r := range rows {
		require.NotNil(t, r.SponsorID, "the active row for %s has no sponsor", r.UserID)
		sponsors[r.UserID] = *r.SponsorID
	}
	return sponsors
}

func TestTreeWriter_ARemovalProjectedAfterItsLockWasLostLeavesNoStaleSponsor(t *testing.T) {
	it := newWriterIntegration(t)
	ctx := context.Background()
	tree, root, a, b, c := testTreeUUID(309), testUserUUID(1), testUserUUID(2), testUserUUID(3), testUserUUID(4)
	it.buildSponsorChain(t, tree, root, a, b, c)

	var second WriteResult
	var secondErr error
	events := &lockKillingEvents{EventStore: it.events, t: t, pool: it.pool, meanwhile: func() {
		second, secondErr = it.writer(t).Remove(ctx, RemoveRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: a, RemovedAt: writeTime.Add(5 * time.Hour)})
	}}
	first, firstErr := NewTreeWriter(events, it.store, NewMemorySnapshotStore(), it.engine(t), NewPostgresTreeLocker(it.dsn)).
		Remove(ctx, RemoveRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: b, RemovedAt: writeTime.Add(4 * time.Hour)})

	require.NoError(t, firstErr)
	require.NoError(t, secondErr)
	assert.Equal(t, map[string]string{root: root, c: root}, activeSponsors(t, it.store, tree))
	assert.Equal(t, int64(5), first.Version)
	assert.Equal(t, int64(6), second.Version)
	require.NotNil(t, second.CaughtUp, "the second writer reported no caught-up event")
	assert.Equal(t, first.EventID, second.CaughtUp.EventID)
	assert.NoError(t, second.ProjectionErr)
	assert.NoError(t, second.ReleaseErr)
	var refused *ProjectionRefusedError
	require.ErrorAs(t, first.ProjectionErr, &refused)
	assert.Equal(t, ProjectionRefusedError{TreeID: tree, EventVersion: 5, ProjectedVersion: 6}, *refused)
	require.Error(t, first.ReleaseErr)
	assert.Contains(t, first.ReleaseErr.Error(), "the pg_advisory_unlock query for tree "+tree+" failed")
}

// parkedRemovalEngine delays the return of its first change set that detaches a
// user until open is called, and closes parked when the delay begins.
type parkedRemovalEngine struct {
	TreeRebuilder
	parked   chan struct{}
	release  chan struct{}
	once     sync.Once
	openOnce sync.Once
}

func newParkedRemovalEngine(engine TreeRebuilder) *parkedRemovalEngine {
	return &parkedRemovalEngine{TreeRebuilder: engine, parked: make(chan struct{}), release: make(chan struct{})}
}

// open lets the delayed call return. It is safe to call more than once.
func (e *parkedRemovalEngine) open() {
	e.openOnce.Do(func() { close(e.release) })
}

func (e *parkedRemovalEngine) ApplyChange(ctx context.Context, structure string, steps []ChangeStep, eventID string) (ApplyChangeResult, error) {
	r, err := e.TreeRebuilder.ApplyChange(ctx, structure, steps, eventID)
	if strings.Contains(stepKinds(steps), "detach_") {
		e.once.Do(func() {
			close(e.parked)
			<-e.release
		})
	}
	return r, err
}

func TestTreeWriter_ACatchUpBehindALateProjectionOfTheSameEventConvergesAndAppends(t *testing.T) {
	it := newWriterIntegration(t)
	ctx := context.Background()
	tree, root, a, b, c := testTreeUUID(310), testUserUUID(1), testUserUUID(2), testUserUUID(3), testUserUUID(4)
	it.buildSponsorChain(t, tree, root, a, b, c)

	parked := newParkedRemovalEngine(it.engine(t))
	t.Cleanup(parked.open)
	type outcome struct {
		res WriteResult
		err error
	}
	second := make(chan outcome, 1)
	events := &lockKillingEvents{EventStore: it.events, t: t, pool: it.pool, meanwhile: func() {
		w2 := NewTreeWriter(it.events, it.store, NewMemorySnapshotStore(), parked, NewPostgresTreeLocker(it.dsn))
		go func() {
			res, err := w2.Remove(ctx, RemoveRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: a, RemovedAt: writeTime.Add(5 * time.Hour)})
			second <- outcome{res, err}
		}()
		select {
		case <-parked.parked:
		case got := <-second:
			t.Fatalf("the second writer returned before the parked engine began its delay: %v", got.err)
		case <-time.After(30 * time.Second):
			t.Fatal("within 30s the second writer had not returned and the parked engine had not begun its delay")
		}
	}}
	first, firstErr := NewTreeWriter(events, it.store, NewMemorySnapshotStore(), it.engine(t), NewPostgresTreeLocker(it.dsn)).
		Remove(ctx, RemoveRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: b, RemovedAt: writeTime.Add(4 * time.Hour)})
	require.NoError(t, firstErr)
	parked.open()
	got := receive(t, second, 30*time.Second)

	require.NoError(t, got.err)
	assert.Equal(t, map[string]string{root: root, c: root}, activeSponsors(t, it.store, tree))
	assert.Equal(t, int64(5), first.Version)
	assert.NoError(t, first.ProjectionErr)
	assert.ErrorContains(t, first.ReleaseErr, "the pg_advisory_unlock query for tree "+tree+" failed")
	require.NotNil(t, got.res.CaughtUp, "the second writer reported no caught-up event")
	assert.Equal(t, first.EventID, got.res.CaughtUp.EventID)
	assert.Equal(t, int64(6), got.res.Version)
	assert.NoError(t, got.res.ProjectionErr)
	assert.NoError(t, got.res.ReleaseErr)
	stored, err := it.events.ReadStream(ctx, TreeStreamName(tree), 1, 0)
	require.NoError(t, err)
	if assert.Len(t, stored, 6) {
		assert.Equal(t, first.EventID, stored[4].ID)
		assert.Equal(t, got.res.EventID, stored[5].ID)
	}
	projected, found, err := it.store.ProjectedVersion(ctx, tree)
	require.NoError(t, err)
	assert.True(t, found, "the tree has no projection row")
	assert.Equal(t, int64(6), projected)
}

// TestTreeWriter_APlacementProjectedAfterItsLockWasLostIsRefused pins the
// late writer's refusal, and that the late writer's engine does not take the
// placement.
func TestTreeWriter_APlacementProjectedAfterItsLockWasLostIsRefused(t *testing.T) {
	it := newWriterIntegration(t)
	ctx := context.Background()
	tree, root, x := testTreeUUID(311), testUserUUID(1), testUserUUID(2)
	it.addUnilevelRoot(t, tree, root)

	var second WriteResult
	var secondErr error
	events := &lockKillingEvents{EventStore: it.events, t: t, pool: it.pool, meanwhile: func() {
		second, secondErr = it.writer(t).Remove(ctx, RemoveRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: x, RemovedAt: writeTime.Add(2 * time.Hour)})
	}}
	lateEngine := it.engine(t)
	first, firstErr := NewTreeWriter(events, it.store, NewMemorySnapshotStore(), lateEngine, NewPostgresTreeLocker(it.dsn)).
		Place(ctx, PlaceRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: x, ParentID: root, SponsorID: root, EnrolledAt: writeTime.Add(time.Hour)})

	require.NoError(t, firstErr)
	require.NoError(t, secondErr)
	assert.Equal(t, map[string]string{root: root}, activeSponsors(t, it.store, tree))
	assert.Equal(t, int64(2), first.Version)
	assert.Equal(t, int64(3), second.Version)
	require.NotNil(t, second.CaughtUp, "the second writer reported no caught-up event")
	assert.Equal(t, first.EventID, second.CaughtUp.EventID)
	assert.NoError(t, second.ProjectionErr)
	assert.NoError(t, second.ReleaseErr)
	var refused *ProjectionRefusedError
	require.ErrorAs(t, first.ProjectionErr, &refused)
	assert.Equal(t, ProjectionRefusedError{TreeID: tree, EventVersion: 2, ProjectedVersion: 3}, *refused)
	pos, posErr := lateEngine.GetPosition(ctx, tree, x)
	assert.True(t, isEngineCode(posErr, engineCodeUserNotFound),
		"GetPosition for %s on the first writer's engine returned position %+v and error %v", x, pos, posErr)
	require.Error(t, first.ReleaseErr)
	assert.Contains(t, first.ReleaseErr.Error(), "the pg_advisory_unlock query for tree "+tree+" failed")
	row, err := it.store.GetNodeIncludingRemoved(ctx, tree, x)
	require.NoError(t, err)
	require.NotNil(t, row, "no row at all for %s", x)
	assert.Equal(t, first.EventID, row.ID)
	assert.NotNil(t, row.RemovedAt, "the row for %s is active", x)
}

func TestTreeWriter_ALateRemovalLeavesAUserPlacedAgainActive(t *testing.T) {
	it := newWriterIntegration(t)
	ctx := context.Background()
	tree, root, a, b, c, y := testTreeUUID(312), testUserUUID(1), testUserUUID(2), testUserUUID(3), testUserUUID(4), testUserUUID(8)
	it.buildSponsorChain(t, tree, root, a, b, c)

	var replaced, removedA WriteResult
	var replacedErr, removedAErr error
	events := &lockKillingEvents{EventStore: it.events, t: t, pool: it.pool, meanwhile: func() {
		replaced, replacedErr = it.writer(t).Place(ctx, PlaceRequest{
			Actor: testActor, Reason: testReason,
			TreeID: tree, UserID: b, ParentID: root, SponsorID: root, EnrolledAt: writeTime.Add(5 * time.Hour)})
		removedA, removedAErr = it.writer(t).Remove(ctx, RemoveRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: a, RemovedAt: writeTime.Add(6 * time.Hour)})
	}}
	first, firstErr := NewTreeWriter(events, it.store, NewMemorySnapshotStore(), it.engine(t), NewPostgresTreeLocker(it.dsn)).
		Remove(ctx, RemoveRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: b, RemovedAt: writeTime.Add(4 * time.Hour)})

	require.NoError(t, firstErr)
	require.NoError(t, replacedErr)
	require.NoError(t, removedAErr)
	assert.NoError(t, replaced.ProjectionErr)
	assert.NoError(t, removedA.ProjectionErr)
	assert.Equal(t, int64(5), first.Version)
	assert.Equal(t, int64(6), replaced.Version)
	assert.Equal(t, int64(7), removedA.Version)
	assert.Equal(t, map[string]string{root: root, b: root, c: root}, activeSponsors(t, it.store, tree))
	var refused *ProjectionRefusedError
	require.ErrorAs(t, first.ProjectionErr, &refused)
	assert.Equal(t, ProjectionRefusedError{TreeID: tree, EventVersion: 5, ProjectedVersion: 7}, *refused)
	assert.ErrorContains(t, first.ReleaseErr, "the pg_advisory_unlock query for tree "+tree+" failed")
	next, nextErr := it.writer(t).Place(ctx, PlaceRequest{
		Actor: testActor, Reason: testReason,
		TreeID: tree, UserID: y, ParentID: root, SponsorID: root, EnrolledAt: writeTime.Add(7 * time.Hour)})
	assert.NoError(t, nextErr, "a placement under the root after the first writer's attempt")
	assert.NoError(t, next.ProjectionErr)
}

// lockKillingLoadStore ends the tree lock's backend after its first load read,
// then runs meanwhile before returning.
type lockKillingLoadStore struct {
	TreeStore
	t         *testing.T
	pool      *pgxpool.Pool
	meanwhile func()
	once      sync.Once
}

func (s *lockKillingLoadStore) ProjectedRows(ctx context.Context, treeID string) (int64, bool, []TreeNodeRow, error) {
	version, found, rows, err := s.TreeStore.ProjectedRows(ctx, treeID)
	s.once.Do(func() {
		terminateTreeLockHolder(s.t, s.pool)
		s.meanwhile()
	})
	return version, found, rows, err
}

func TestTreeWriter_ARemovalAfterALockLostBeforeItsAppendMovesEveryRecruit(t *testing.T) {
	it := newWriterIntegration(t)
	ctx := context.Background()
	tree, root, a, b, c, d, e, y := testTreeUUID(313), testUserUUID(1), testUserUUID(2), testUserUUID(3), testUserUUID(4),
		testUserUUID(5), testUserUUID(6), testUserUUID(8)
	it.buildSponsorChain(t, tree, root, a, b, c)

	var placedD, placedE WriteResult
	var placedDErr, placedEErr error
	store := &lockKillingLoadStore{TreeStore: it.store, t: t, pool: it.pool, meanwhile: func() {
		placedD, placedDErr = it.writer(t).Place(ctx, PlaceRequest{
			Actor: testActor, Reason: testReason,
			TreeID: tree, UserID: d, ParentID: root, SponsorID: b, EnrolledAt: writeTime.Add(5 * time.Hour)})
		placedE, placedEErr = it.writer(t).Place(ctx, PlaceRequest{
			Actor: testActor, Reason: testReason,
			TreeID: tree, UserID: e, ParentID: root, SponsorID: root, EnrolledAt: writeTime.Add(6 * time.Hour)})
	}}
	first, firstErr := NewTreeWriter(it.events, store, NewMemorySnapshotStore(), it.engine(t), NewPostgresTreeLocker(it.dsn)).
		Remove(ctx, RemoveRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: b, RemovedAt: writeTime.Add(7 * time.Hour)})

	require.NoError(t, placedDErr)
	require.NoError(t, placedEErr)
	assert.NoError(t, placedD.ProjectionErr)
	assert.NoError(t, placedE.ProjectionErr)
	assert.Equal(t, int64(5), placedD.Version)
	assert.Equal(t, int64(6), placedE.Version)
	assert.ErrorContains(t, first.ReleaseErr, "the pg_advisory_unlock query for tree "+tree+" failed")
	stored, err := it.events.ReadStream(ctx, TreeStreamName(tree), 1, 0)
	require.NoError(t, err)
	removalAppended := false
	for _, ev := range stored {
		if ev.Version <= placedE.Version || ev.Type != EventTypeNodesChanged {
			continue
		}
		var p NodesChangedPayload
		require.NoError(t, json.Unmarshal(ev.Payload, &p))
		removalAppended = removalAppended || p.Reason.UserID == b
	}
	// Judged after one more write, which may finish a projection the first
	// writer left undone.
	next, nextErr := it.writer(t).Place(ctx, PlaceRequest{
		Actor: testActor, Reason: testReason,
		TreeID: tree, UserID: y, ParentID: root, SponsorID: root, EnrolledAt: writeTime.Add(8 * time.Hour)})
	assert.NoError(t, nextErr, "a placement under the root after the first writer's attempt")
	assert.NoError(t, next.ProjectionErr)
	want := map[string]string{root: root, a: root, b: a, c: b, d: b, e: root, y: root}
	if removalAppended {
		want = map[string]string{root: root, a: root, c: a, d: a, e: root, y: root}
	}
	assert.Equal(t, want, activeSponsors(t, it.store, tree),
		"the first writer's removal returned %v; a removal of B after version %d is in the stream: %t", firstErr, placedE.Version, removalAppended)
}

func TestTreeWriter_APlacementAfterALockLostBeforeItsAppendLeavesTheTreeWritable(t *testing.T) {
	it := newWriterIntegration(t)
	ctx := context.Background()
	tree, root, a, b, c, e, x, y := testTreeUUID(314), testUserUUID(1), testUserUUID(2), testUserUUID(3), testUserUUID(4),
		testUserUUID(6), testUserUUID(7), testUserUUID(8)
	it.buildSponsorChain(t, tree, root, a, b, c)

	var removedB, placedE WriteResult
	var removedBErr, placedEErr error
	store := &lockKillingLoadStore{TreeStore: it.store, t: t, pool: it.pool, meanwhile: func() {
		removedB, removedBErr = it.writer(t).Remove(ctx, RemoveRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: b, RemovedAt: writeTime.Add(5 * time.Hour)})
		placedE, placedEErr = it.writer(t).Place(ctx, PlaceRequest{
			Actor: testActor, Reason: testReason,
			TreeID: tree, UserID: e, ParentID: root, SponsorID: root, EnrolledAt: writeTime.Add(6 * time.Hour)})
	}}
	first, firstErr := NewTreeWriter(it.events, store, NewMemorySnapshotStore(), it.engine(t), NewPostgresTreeLocker(it.dsn)).
		Place(ctx, PlaceRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: x, ParentID: b, SponsorID: b, EnrolledAt: writeTime.Add(7 * time.Hour)})

	require.NoError(t, removedBErr)
	require.NoError(t, placedEErr)
	assert.NoError(t, removedB.ProjectionErr)
	assert.NoError(t, placedE.ProjectionErr)
	t.Logf("the first writer's placement under removed B returned %v, with projection error %v", firstErr, first.ProjectionErr)
	assert.ErrorContains(t, first.ReleaseErr, "the pg_advisory_unlock query for tree "+tree+" failed")
	stored, err := it.events.ReadStream(ctx, TreeStreamName(tree), 1, 0)
	require.NoError(t, err)
	for _, ev := range stored {
		if ev.Type != EventTypeNodePlaced {
			continue
		}
		var p NodePlacedPayload
		require.NoError(t, json.Unmarshal(ev.Payload, &p))
		assert.False(t, p.UserID == x && p.ParentID == b,
			"the stream holds event %s at version %d placing %s under removed %s", ev.ID, ev.Version, x, b)
	}
	next, nextErr := it.writer(t).Place(ctx, PlaceRequest{
		Actor: testActor, Reason: testReason,
		TreeID: tree, UserID: y, ParentID: root, SponsorID: root, EnrolledAt: writeTime.Add(8 * time.Hour)})
	assert.NoError(t, nextErr, "a placement under the root after the first writer's attempt")
	assert.NoError(t, next.ProjectionErr)
}

func TestTreeWriter_ARemovalProjectedAtTheVersionAnotherWriterReachedConverges(t *testing.T) {
	it := newWriterIntegration(t)
	ctx := context.Background()
	tree, root, a, b, c := testTreeUUID(315), testUserUUID(1), testUserUUID(2), testUserUUID(3), testUserUUID(4)
	it.buildSponsorChain(t, tree, root, a, b, c)

	var load LoadResult
	var loadErr error
	events := &lockKillingEvents{EventStore: it.events, t: t, pool: it.pool, meanwhile: func() {
		load, loadErr = it.writer(t).Load(ctx, LoadRequest{TreeID: tree, TreeType: treeTypeUnilevel})
	}}
	first, firstErr := NewTreeWriter(events, it.store, NewMemorySnapshotStore(), it.engine(t), NewPostgresTreeLocker(it.dsn)).
		Remove(ctx, RemoveRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: b, RemovedAt: writeTime.Add(4 * time.Hour)})

	require.NoError(t, firstErr)
	require.NoError(t, loadErr)
	require.NotNil(t, load.CaughtUp, "the load reported no caught-up event")
	assert.Equal(t, first.EventID, load.CaughtUp.EventID)
	assert.Equal(t, &ProjectionObservation{Version: 5, Found: true}, load.ProjectedAfter)
	assert.Equal(t, int64(5), first.Version)
	assert.NoError(t, first.ProjectionErr)
	assert.Nil(t, first.Observed, "the first writer re-read the projected version after a projection that returned no error")
	assert.Equal(t, map[string]string{root: root, a: root, c: a}, activeSponsors(t, it.store, tree))
}

// pausedRemovalStore holds its first removal projection until release closes,
// and closes reached once it is holding.
type pausedRemovalStore struct {
	TreeStore
	reached chan struct{}
	release chan struct{}
	once    sync.Once
}

func (s *pausedRemovalStore) ProjectChange(ctx context.Context, treeID string, r RemovalProjection,
	removalEventID string, eventVersion int64) error {
	s.once.Do(func() {
		close(s.reached)
		<-s.release
	})
	return s.TreeStore.ProjectChange(ctx, treeID, r, removalEventID, eventVersion)
}

// guardReadStore records the projected version when an insert for user is
// skipped as already projected, and runs meanwhile once, beside the first
// tombstone-aware read for user.
type guardReadStore struct {
	TreeStore
	user         string
	beforeRead   bool
	meanwhile    func()
	once         sync.Once
	skipped      bool
	skippedAt    int64
	skippedAtErr error
	meanwhileRan bool
}

func (s *guardReadStore) ProjectInsert(ctx context.Context, node TreeNodeRow, eventVersion int64) error {
	err := s.TreeStore.ProjectInsert(ctx, node, eventVersion)
	if node.UserID == s.user && errors.Is(err, ErrNodeAlreadyProjected) {
		s.skipped = true
		s.skippedAt, _, s.skippedAtErr = s.ProjectedVersion(ctx, node.TreeID)
	}
	return err
}

func (s *guardReadStore) GetNodeIncludingRemoved(ctx context.Context, treeID, userID string) (*TreeNodeRow, error) {
	if userID != s.user {
		return s.TreeStore.GetNodeIncludingRemoved(ctx, treeID, userID)
	}
	run := func() { s.once.Do(func() { s.meanwhileRan = true; s.meanwhile() }) }
	if s.beforeRead {
		run()
		return s.TreeStore.GetNodeIncludingRemoved(ctx, treeID, userID)
	}
	row, err := s.TreeStore.GetNodeIncludingRemoved(ctx, treeID, userID)
	run()
	return row, err
}

// guardRace is what a late placement and a removal of the same user reported.
type guardRace struct {
	first, second       WriteResult
	firstErr, secondErr error
	guard               *guardReadStore
	lateEngine          *EngineClient
}

// raceTheReplayedInsertGuard has a first writer place x and lose its lock after
// the append, then has a second writer remove x. The second writer's removal
// projection is held until the first writer's store is asked for x's row.
// beforeRead says which side of that read the removal projects on.
func (it *writerIntegration) raceTheReplayedInsertGuard(t *testing.T, tree, root, x string, beforeRead bool) guardRace {
	t.Helper()
	ctx := context.Background()
	it.addUnilevelRoot(t, tree, root)

	type outcome struct {
		res WriteResult
		err error
	}
	paused := &pausedRemovalStore{TreeStore: it.store, reached: make(chan struct{}), release: make(chan struct{})}
	second := NewTreeWriter(it.events, paused, NewMemorySnapshotStore(), it.engine(t), NewPostgresTreeLocker(it.dsn))
	done := make(chan outcome, 1)
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(paused.release) }) }
	t.Cleanup(release)

	race := guardRace{lateEngine: it.engine(t)}
	started := false
	events := &lockKillingEvents{EventStore: it.events, t: t, pool: it.pool, meanwhile: func() {
		started = true
		go func() {
			res, err := second.Remove(ctx, RemoveRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: x, RemovedAt: writeTime.Add(2 * time.Hour)})
			done <- outcome{res, err}
		}()
		select {
		case <-paused.reached:
		case o := <-done:
			t.Fatalf("the second writer returned before its removal projection: %+v, %v", o.res, o.err)
		case <-time.After(30 * time.Second):
			t.Fatal("the second writer did not reach its removal projection within 30s")
		}
	}}
	race.guard = &guardReadStore{TreeStore: it.store, user: x, beforeRead: beforeRead, meanwhile: func() {
		release()
		o := receive(t, done, 30*time.Second)
		race.second, race.secondErr = o.res, o.err
	}}
	race.first, race.firstErr = NewTreeWriter(events, race.guard, NewMemorySnapshotStore(), race.lateEngine,
		NewPostgresTreeLocker(it.dsn)).
		Place(ctx, PlaceRequest{Actor: testActor, Reason: testReason, TreeID: tree, UserID: x, ParentID: root, SponsorID: root, EnrolledAt: writeTime.Add(time.Hour)})
	if !started {
		t.Fatalf("the first writer's append never ran its hook; Place returned %+v, %v", race.first, race.firstErr)
	}
	if !race.guard.meanwhileRan {
		release()
		o := receive(t, done, 30*time.Second)
		race.second, race.secondErr = o.res, o.err
	}
	return race
}

// requireTheRaceRan checks that the first writer's insert was skipped at
// version 2 and that its store was then asked for x's row, then checks what
// both writers and the store report afterwards.
func requireTheRaceRan(t *testing.T, it *writerIntegration, race guardRace, tree, root, x string) {
	t.Helper()
	require.NoError(t, race.firstErr)
	require.NoError(t, race.secondErr)
	require.True(t, race.guard.skipped, "the first writer's insert for %s was not skipped as already projected", x)
	require.NoError(t, race.guard.skippedAtErr)
	require.Equal(t, int64(2), race.guard.skippedAt, "projected version when the first writer's insert was skipped")
	require.True(t, race.guard.meanwhileRan, "the first writer never read %s's row after its skipped insert", x)

	assert.Equal(t, int64(2), race.first.Version)
	assert.ErrorContains(t, race.first.ReleaseErr, "the pg_advisory_unlock query for tree "+tree+" failed")
	assert.Equal(t, int64(3), race.second.Version)
	require.NotNil(t, race.second.CaughtUp, "the second writer reported no caught-up event")
	assert.Equal(t, race.first.EventID, race.second.CaughtUp.EventID)
	assert.NoError(t, race.second.ProjectionErr)
	assert.NoError(t, race.second.ReleaseErr)

	assert.Equal(t, map[string]string{root: root}, activeSponsors(t, it.store, tree))
	row, err := it.store.GetNodeIncludingRemoved(context.Background(), tree, x)
	require.NoError(t, err)
	require.NotNil(t, row, "no row at all for %s", x)
	assert.Equal(t, race.first.EventID, row.ID)
	assert.NotNil(t, row.RemovedAt, "the row for %s is active", x)
	require.NotNil(t, row.RemovedByEventID, "the row for %s carries no removal stamp", x)
	assert.True(t, sameUUID(*row.RemovedByEventID, race.second.EventID),
		"the row for %s is stamped by removal event %s, want %s", x, *row.RemovedByEventID, race.second.EventID)
	version, found, err := it.store.ProjectedVersion(context.Background(), tree)
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, int64(3), version)
}

func TestTreeWriter_AGuardReadAheadOfALateRemovalLetsTheLateEngineHoldThePlacement(t *testing.T) {
	it := newWriterIntegration(t)
	tree, root, x := testTreeUUID(316), testUserUUID(1), testUserUUID(2)

	race := it.raceTheReplayedInsertGuard(t, tree, root, x, false)

	requireTheRaceRan(t, it, race, tree, root, x)
	assert.NoError(t, race.first.ProjectionErr)
	pos, err := race.lateEngine.GetPosition(context.Background(), tree, x)
	require.NoError(t, err, "GetPosition for %s on the first writer's engine", x)
	require.NotNil(t, pos)
	assert.Equal(t, uint32(1), pos.Depth)
	require.NotNil(t, pos.ParentUserID)
	assert.True(t, sameUUID(*pos.ParentUserID, root), "parent %s, want %s", *pos.ParentUserID, root)
	require.NotNil(t, pos.SponsorUserID)
	assert.True(t, sameUUID(*pos.SponsorUserID, root), "sponsor %s, want %s", *pos.SponsorUserID, root)
}

func TestTreeWriter_AGuardReadBehindALateRemovalRefusesThePlacement(t *testing.T) {
	it := newWriterIntegration(t)
	tree, root, x := testTreeUUID(317), testUserUUID(1), testUserUUID(2)

	race := it.raceTheReplayedInsertGuard(t, tree, root, x, true)

	requireTheRaceRan(t, it, race, tree, root, x)
	assert.ErrorIs(t, race.first.ProjectionErr, ErrReplayedPlacement)
	assert.Equal(t, &ProjectionObservation{Version: 3, Found: true}, race.first.Observed)
}
