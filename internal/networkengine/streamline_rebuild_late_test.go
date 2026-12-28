package networkengine

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// waitForALockedRow waits until a session named app waits for another's
// transaction to end. It fails when done delivers first.
func waitForALockedRow[T any](t *testing.T, e *streamlineEnv, app string, done <-chan T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for {
		select {
		case got := <-done:
			t.Fatalf("no session was seen waiting for another transaction before the call returned %+v", got)
		case <-time.After(10 * time.Millisecond):
		}
		var waiting bool
		err := e.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE datname = current_database() AND application_name = $1 AND wait_event = 'transactionid')`, app).Scan(&waiting)
		require.NoError(t, err, "look for a session waiting for another transaction")
		if waiting {
			return
		}
	}
}

// rival returns an env over the same stores whose writers use another locker,
// so they do not wait for this env's writers.
func (e *streamlineEnv) rival() *streamlineEnv {
	other := *e
	other.locker = NewMemoryTreeLocker()
	return &other
}

type outcome[R any] struct {
	Res R
	Err error
}

func TestStreamlineRebuild_AChangeSavedDuringItIsKept(t *testing.T) {
	env := newLivedInStreamline(t)
	rival, done := env.rival(), make(chan outcome[WriteResult], 1)
	// Makes the rebuild replace rows.
	env.exec(t, `UPDATE streamline_members SET joined_at = 'epoch' WHERE left_version IS NOT NULL`)
	env.store = watchedRebuild{StreamlineStore: env.store, step: func(version int64) error {
		if version == 2 {
			w := rival.writer(t)
			go func() {
				res, err := ask(w, streamJoin(5, 1, 60))
				done <- outcome[WriteResult]{res, err}
			}()
			waitForALockedRow(t, env, "", done)
		}
		return nil
	}}

	res, _ := env.rebuild(t)

	assert.Equal(t, RebuildResult{Version: 10, Replaced: true}, res)
	late := receiveWithin(t, done, 10*time.Second, "the rival's join")
	requireWritten(t, late.Res, late.Err)
	again, _ := rival.rebuild(t)
	assert.Equal(t, RebuildResult{Version: 11}, again, "a second rebuild finds nothing to change")
	loaded, _ := rival.load(t)
	assert.Equal(t, LoadResult{TreeID: historyStructure, Nodes: 5}, loaded)
}

func TestStreamlineRebuild_WaitsForAProjectionUnderWay(t *testing.T) {
	ctx := context.Background()
	pool, app := repeatableReadPool(t)
	env := newLivedInStreamline(t)
	env.store = NewPostgresStreamlineStore(pool)
	sponsor := testUserUUID(1)
	steps := []StreamStep{{Kind: StreamStepJoin, UserID: testUserUUID(5), StreamID: 1, SponsorID: &sponsor, EnrolledAt: 60}}
	env.saveStreamlineEvent(t, EventTypeStreamlineChanged, changeOf(steps...))
	projection, err := env.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = projection.Rollback(ctx) }()
	_, err = projection.Exec(ctx, `UPDATE streamlines SET projected_version = 11 WHERE structure_id = $1`, historyStructure)
	require.NoError(t, err)
	require.NoError(t, projectSteps(ctx, projection, historyStructure, steps, 11))
	w, done := env.writer(t), make(chan outcome[RebuildResult], 1)
	go func() {
		res, err := w.RebuildTables(ctx, historyStructure, func([]TableDifferences) error { return errStopped })
		done <- outcome[RebuildResult]{res, err}
	}()
	waitForALockedRow(t, env, app, done)

	require.NoError(t, projection.Commit(ctx))

	assert.Equal(t, outcome[RebuildResult]{Res: RebuildResult{Version: 11}}, receiveWithin(t, done, 10*time.Second, "RebuildTables"))
}

func TestStreamlineRebuild_AChangeStoredBeforeItsTransactionIsKept(t *testing.T) {
	env := newLivedInStreamline(t)
	rival := env.rival()
	env.exec(t, `UPDATE streamline_members SET joined_at = 'epoch' WHERE left_version IS NOT NULL`)
	var after map[string]string
	env.store = watchedRebuild{StreamlineStore: env.store, before: func() {
		rival.run(t, streamJoin(5, 1, 60))
		after = rival.rowText(t)
	}}

	_, err := env.writer(t).RebuildTables(context.Background(), historyStructure, noReport(t))

	require.ErrorContains(t, err, "no row was changed: stream "+StreamlineStreamName(historyStructure)+" ended at version 10 when the rebuild started")
	assert.Equal(t, after, rival.rowText(t))
	res, _ := rival.rebuild(t)
	assert.Equal(t, RebuildResult{Version: 11, Replaced: true}, res)
}

func TestStreamlineRebuild_SeesAnEventSavedWhileItWaitedForTheRow(t *testing.T) {
	ctx := context.Background()
	pool, app := repeatableReadPool(t)
	env := newLivedInStreamline(t)
	env.store = NewPostgresStreamlineStore(pool)
	before := env.rowText(t)
	holder, err := env.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = holder.Rollback(ctx) }()
	_, err = holder.Exec(ctx, `SELECT FROM streamlines WHERE structure_id = $1 FOR UPDATE`, historyStructure)
	require.NoError(t, err)
	w, report, done := env.writer(t), noReport(t), make(chan error, 1)
	go func() {
		_, err := w.RebuildTables(ctx, historyStructure, report)
		done <- err
	}()
	waitForALockedRow(t, env, app, done)
	env.saveStreamlineEvent(t, EventTypeStreamlineChanged, changeOf(StreamStep{Kind: StreamStepLeave, UserID: testUserUUID(4)}))

	require.NoError(t, holder.Commit(ctx))

	require.ErrorContains(t, receiveWithin(t, done, 10*time.Second, "RebuildTables"), "now ends at version 11; run the rebuild again")
	assert.Equal(t, before, env.rowText(t))
}

func TestStreamlineRebuild_ALateCreateLeavesTheRebuiltRows(t *testing.T) {
	ctx := context.Background()
	late := func(env *streamlineEnv) error {
		return env.store.ProjectCreated(ctx, historyStructure, streamlineSettings(), writeTime)
	}
	t.Run("stored before the transaction", func(t *testing.T) {
		env := newLivedInStreamline(t)
		rival, before := env.rival(), env.rowText(t)
		env.emptyTables(t)
		env.store = watchedRebuild{StreamlineStore: env.store, before: func() { require.NoError(t, late(rival)) }}

		env.rebuild(t)

		assert.Equal(t, before, env.rowText(t))
	})
	t.Run("not yet committed when the rows are read", func(t *testing.T) {
		env := newLivedInStreamline(t)
		before := env.rowText(t)
		env.emptyTables(t)
		create, err := env.pool.Begin(ctx)
		require.NoError(t, err)
		defer func() { _ = create.Rollback(ctx) }()
		_, err = create.Exec(ctx, `INSERT INTO streamlines (structure_id, assignment_mode, enrollment_stream_choice,
			freeze_on_demotion, next_stream_id, projected_version, created_at) VALUES ($1, 'sponsor_stream', true, 'freeze_owner', 1, 1, $2)`, historyStructure, writeTime)
		require.NoError(t, err)
		w, done := env.writer(t), make(chan error, 1)
		go func() {
			_, err := w.RebuildTables(ctx, historyStructure, func([]TableDifferences) error { return nil })
			done <- err
		}()
		waitForALockedRow(t, env, "", done)

		require.NoError(t, create.Commit(ctx))

		require.NoError(t, receiveWithin(t, done, 10*time.Second, "RebuildTables"))
		assert.Equal(t, before, env.rowText(t))
	})
	t.Run("sent during the refill", func(t *testing.T) {
		env := newLivedInStreamline(t)
		rival, before, done := env.rival(), env.rowText(t), make(chan error, 1)
		env.emptyTables(t)
		env.store = watchedRebuild{StreamlineStore: env.store, step: func(version int64) error {
			if version == 2 {
				go func() { done <- late(rival) }()
				waitForALockedRow(t, env, "", done)
			}
			return nil
		}}

		env.rebuild(t)

		require.NoError(t, receiveWithin(t, done, 10*time.Second, "ProjectCreated"))
		assert.Equal(t, before, env.rowText(t))
	})
}

func TestStreamlineRebuild_RemovesARejectedChangeThatWasStoredLate(t *testing.T) {
	ctx := context.Background()
	env := newCreatedStreamline(t, streamlineSettings())
	env.run(t, streamJoin(1, 0, 10))
	before := env.rowText(t)
	sponsor := testUserUUID(1)
	steps := []StreamStep{{Kind: StreamStepJoin, UserID: testUserUUID(2), StreamID: 1, SponsorID: &sponsor, EnrolledAt: 20}}
	late := env.saveStreamlineEvent(t, EventTypeStreamlineChanged, changeOf(steps...))
	env.saveStreamlineEvent(t, EventTypeStreamlineEventRejected, streamlineRejectionOf(late))
	require.NoError(t, env.store.ProjectChange(ctx, historyStructure, steps, late.Version))
	_, err := env.writer(t).Load(ctx, historyStructure)
	require.ErrorContains(t, err, "has projected version 3")

	res, tables := env.rebuild(t)

	assert.Equal(t, RebuildResult{Version: 4, Replaced: true}, res)
	assert.Equal(t, map[string][3]int{"streamlines": {0, 0, 1}, "streamline_streams": {}, "streamline_seats": {0, 1, 0}, "streamline_members": {0, 1, 0}}, counts(tables))
	for _, table := range []string{"streamline_seats", "streamline_members"} {
		assert.Equal(t, before[table], env.rowText(t)[table])
	}
	env.run(t, streamJoin(2, 1, 30))
}
