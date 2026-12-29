package networkengine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mlmforge/mlmforge/internal/platform"
)

// newLivedInStreamline returns an env whose streamline has open and closed
// streams, a person who left and came back, and a rejected event
// between its changes. Its last event is at version 10.
func newLivedInStreamline(t *testing.T) *streamlineEnv {
	t.Helper()
	env := newCreatedStreamline(t, streamlineSettings())
	env.run(t, streamJoin(1, 0, 10), streamJoin(2, 1, 20), streamTotal(2, 3), streamJoin(3, 2, 30))
	bad := env.saveStreamlineEvent(t, EventTypeStreamlineChanged, changeOf(StreamStep{Kind: StreamStepLeave, UserID: testUserUUID(9)}))
	rejected, err := reject(t, env, bad.ID)
	require.NoError(t, errors.Join(err, rejected.ProjectionErr))
	env.run(t, streamLeave(2), streamJoin(2, 1, 40), streamJoin(4, 3, 50))
	require.Equal(t, int64(10), lastEvent(t, env.events, bad.Stream).Version)
	return env
}

// exec runs one statement, and requires that it affected a row.
func (e *streamlineEnv) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	tag, err := e.pool.Exec(context.Background(), sql, args...)
	require.NoError(t, err)
	require.Positive(t, tag.RowsAffected(), sql)
}

// counts returns how many rows of each table were missing, extra and different.
func counts(tables []TableDifferences) map[string][3]int {
	found := map[string][3]int{}
	for _, d := range tables {
		found[d.Table] = [3]int{d.Missing, d.Extra, d.Different}
	}
	return found
}

func TestStreamlineRebuild_PutsDamagedRowsRight(t *testing.T) {
	extraSeat := `INSERT INTO streamline_seats (structure_id, stream_id, seated_version, seated_step, user_id, enrolled_at)
		VALUES ('` + historyStructure + `', 1, 10, 7, '` + testUserUUID(9) + `', now())`
	for name, tc := range map[string]struct {
		damage string
		want   map[string][3]int
	}{
		"no streamlines row":      {`DELETE FROM streamlines`, map[string][3]int{"streamlines": {1, 0, 0}}},
		"a missing member":        {`DELETE FROM streamline_members WHERE user_id = '` + testUserUUID(3) + `'`, map[string][3]int{"streamline_members": {1, 0, 0}}},
		"an extra seat":           {extraSeat, map[string][3]int{"streamline_seats": {0, 1, 0}}},
		"another setting":         {`UPDATE streamlines SET assignment_mode = 'round_robin'`, map[string][3]int{"streamlines": {0, 0, 1}}},
		"a version too low":       {`UPDATE streamlines SET projected_version = 3`, map[string][3]int{"streamlines": {0, 0, 1}}},
		"a version too high":      {`UPDATE streamlines SET projected_version = 99`, map[string][3]int{"streamlines": {0, 0, 1}}},
		"a seat of a leaver":      {`UPDATE streamline_seats SET enrolled_at = 'epoch' WHERE user_id = '` + testUserUUID(2) + `' AND left_version = 8 AND stream_id = 1`, map[string][3]int{"streamline_seats": {0, 0, 1}}},
		"a closed stream":         {`UPDATE streamline_streams SET opened_version = 1 WHERE closed_version IS NOT NULL AND stream_id = 2`, map[string][3]int{"streamline_streams": {0, 0, 1}}},
		"the time it was created": {`UPDATE streamlines SET created_at = 'epoch'`, map[string][3]int{"streamlines": {0, 0, 1}}},
	} {
		t.Run(name, func(t *testing.T) {
			env := newLivedInStreamline(t)
			before := env.rowText(t)
			env.exec(t, tc.damage)

			res, tables := env.rebuild(t)

			assert.Equal(t, RebuildResult{Version: 10, Replaced: true}, res)
			want := map[string][3]int{"streamlines": {}, "streamline_streams": {}, "streamline_seats": {}, "streamline_members": {}}
			for table, n := range tc.want {
				want[table] = n
			}
			assert.Equal(t, want, counts(tables))
			assert.Equal(t, before, env.rowText(t))
			env.run(t, streamJoin(5, 1, 60))
		})
	}
}

func TestStreamlineRebuild_ReportsTheRowsBeforeItReplacesThem(t *testing.T) {
	env := newLivedInStreamline(t)
	env.exec(t, `UPDATE streamline_members SET sponsor_id = NULL WHERE user_id = $1`, testUserUUID(4))
	damaged, seen := env.rowText(t), map[string]string(nil)
	var listed []RowDifference

	res, err := env.writer(t).RebuildTables(context.Background(), historyStructure, func(tables []TableDifferences) error {
		seen, listed = env.rowText(t), tables[3].Listed
		return nil
	})

	require.NoError(t, err)
	assert.True(t, res.Replaced)
	assert.Equal(t, damaged, seen, "the rows another connection saw during the report")
	row := func(sponsor string) string {
		return `{"structure_id":"` + historyStructure + `","user_id":"` + testUserUUID(4) + `","joined_version":10,"sponsor_id":` + sponsor +
			`,"joined_at":"1970-01-01T00:00:50+00:00","left_version":null}`
	}
	assert.Equal(t, []RowDifference{{Stored: row("null"), Rebuilt: row(`"` + testUserUUID(3) + `"`)}}, listed)
}

func TestStreamlineRebuild_ChangesNothingWhenNoRowDiffers(t *testing.T) {
	env := newLivedInStreamline(t)
	written := func() (ids []string) {
		rows, err := env.pool.Query(context.Background(), `SELECT xmin::text FROM streamlines UNION ALL SELECT xmin::text FROM streamline_seats`)
		require.NoError(t, err)
		defer rows.Close()
		for rows.Next() {
			var id string
			require.NoError(t, rows.Scan(&id))
			ids = append(ids, id)
		}
		require.NoError(t, rows.Err())
		return ids
	}
	before := written()

	res, tables := env.rebuild(t)

	assert.Equal(t, RebuildResult{Version: 10}, res)
	assert.Nil(t, tables)
	assert.Equal(t, before, written(), "the transactions that wrote the rows")
}

func TestStreamlineRebuild_LeavesAnotherStreamlineAlone(t *testing.T) {
	ctx, other := context.Background(), testTreeUUID(77)
	env := newLivedInStreamline(t)
	create := createStreamline(streamlineSettings())
	create.StructureID = other
	res, err := env.writer(t).Create(ctx, create)
	requireWritten(t, res, err)
	res, err = env.writer(t).Join(ctx, StreamlineJoinRequest{StructureID: other, UserID: testUserUUID(1), Actor: asking()})
	requireWritten(t, res, err)
	before := env.rowText(t)
	env.exec(t, `DELETE FROM streamline_seats WHERE structure_id = $1`, historyStructure)

	env.rebuild(t)

	assert.Equal(t, before, env.rowText(t))
}

func TestStreamlineRebuild_KeepsTheSnapshot(t *testing.T) {
	env := newLivedInStreamline(t)
	env.takeSnapshot(t)
	before, _, err := env.snapshots.Get(context.Background(), historyStructure)
	require.NoError(t, err)
	env.emptyTables(t)

	env.rebuild(t)

	after, found, err := env.snapshots.Get(context.Background(), historyStructure)
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, before, after)
	loaded, _ := env.load(t)
	assert.Equal(t, LoadResult{TreeID: historyStructure, Nodes: 4}, loaded)
}

// watchedRebuild calls its functions at points of a rebuild. Each may be nil.
type watchedRebuild struct {
	StreamlineStore
	before func()                     // before the transaction begins
	step   func(version int64) error  // before the steps of each changed event are stored
	read   func(rows *StreamlineRows) // when the new rows are read, before they are checked
}

func (s watchedRebuild) RebuildRows(ctx context.Context, r StreamlineRebuild) (bool, error) {
	if s.before != nil {
		s.before()
	}
	if s.step != nil {
		refill := r.Refill
		r.Refill = func(ctx context.Context, events platform.StreamReader, project ProjectSteps) error {
			return refill(ctx, events, func(ctx context.Context, steps []StreamStep, version int64) error {
				if err := s.step(version); err != nil {
					return err
				}
				return project(ctx, steps, version)
			})
		}
	}
	if s.read != nil {
		check := r.Check
		r.Check = func(rows *StreamlineRows) error {
			s.read(rows)
			return check(rows)
		}
	}
	return s.StreamlineStore.RebuildRows(ctx, r)
}

// forgetfulStreamline holds a streamline with no sponsors.
type forgetfulStreamline struct{ StreamlineEngine }

func (e forgetfulStreamline) GetStreamline(ctx context.Context, structure string) (*StreamlineState, error) {
	state, err := e.StreamlineEngine.GetStreamline(ctx, structure)
	if err == nil {
		state.Sponsors = nil
	}
	return state, err
}

func TestStreamlineRebuild_AFailureLeavesEveryRowAsItWas(t *testing.T) {
	refused := changeOf(StreamStep{Kind: StreamStepLeave, UserID: testUserUUID(9)})
	for name, tc := range map[string]struct {
		set    func(t *testing.T, env *streamlineEnv) // after the rows are damaged
		report error
		want   string
	}{
		"a last event the worker refuses": {set: func(t *testing.T, env *streamlineEnv) {
			env.saveStreamlineEvent(t, EventTypeStreamlineChanged, refused)
		}, want: "reached version 10 of stream version 11; event "},
		"an event that does not decode": {set: func(t *testing.T, env *streamlineEnv) {
			env.saveStreamlineEvent(t, EventTypeStreamlineChanged, map[string]any{"schema": 9, "structure_id": historyStructure})
			env.saveStreamlineEvent(t, EventTypeStreamlineChanged, refused)
		}, want: "reached version 10 of stream version 12; event "},
		"a stop after some rows were written": {set: func(_ *testing.T, env *streamlineEnv) {
			env.store = watchedRebuild{StreamlineStore: env.store, step: func(version int64) error {
				if version == 8 {
					return errStopped
				}
				return nil
			}}
		}, want: "at version 8 of type streamline.changed failed: store its rows: " + errStopped.Error()},
		"rows that differ from the worker's streamline": {set: func(_ *testing.T, env *streamlineEnv) {
			env.engineOf = func(e StreamlineEngine) StreamlineEngine { return forgetfulStreamline{e} }
		}, want: "at stage membership: reached version 10 of stream version 10; the engine holds sponsors for 0 people; the store holds them for 3"},
		"a new seat with no member": {set: func(_ *testing.T, env *streamlineEnv) {
			env.store = watchedRebuild{StreamlineStore: env.store, read: func(rows *StreamlineRows) { rows.Members = rows.Members[1:] }}
		}, want: "has an active seat for " + testUserUUID(1) + " in stream 1, and no active member row for them"},
		"a report that fails": {report: errStopped, want: errStopped.Error()},
		"an event saved before the rows are locked": {set: func(t *testing.T, env *streamlineEnv) {
			env.store = watchedRebuild{StreamlineStore: env.store, before: func() {
				env.saveStreamlineEvent(t, EventTypeStreamlineChanged, refused)
			}}
		}, want: "ended at version 10 when the rebuild started, and now ends at version 11; run the rebuild again"},
	} {
		t.Run(name, func(t *testing.T) {
			env := newLivedInStreamline(t)
			env.exec(t, `DELETE FROM streamline_members WHERE left_version IS NULL`)
			if tc.set != nil {
				tc.set(t, env)
			}
			before := env.rowText(t)

			res, err := env.writer(t).RebuildTables(context.Background(), historyStructure, func([]TableDifferences) error { return tc.report })

			require.ErrorContains(t, err, "rebuild the stored rows of streamline "+historyStructure+"; no row was changed: ")
			require.ErrorContains(t, err, tc.want)
			assert.NotContains(t, err.Error(), "rebuild-tables")
			assert.False(t, res.Replaced)
			assert.Equal(t, before, env.rowText(t))
		})
	}
}

// brokenStreamline reports the structure unusable, and records its drop.
type brokenStreamline struct {
	StreamlineEngine
	dropped *bool
}

func (brokenStreamline) ApplyStreamChange(context.Context, string, []StreamStep, string) error {
	return &EngineError{Code: engineCodeTreeUnusable}
}

func (e brokenStreamline) DropStructure(ctx context.Context, structure string) (bool, error) {
	*e.dropped = true
	return e.StreamlineEngine.DropStructure(ctx, structure)
}

func TestStreamlineRebuild_DropsAStructureTheWorkerCallsUnusable(t *testing.T) {
	env, dropped := newLivedInStreamline(t), false
	env.engineOf = func(e StreamlineEngine) StreamlineEngine { return brokenStreamline{e, &dropped} }

	_, err := env.writer(t).RebuildTables(context.Background(), historyStructure, noReport(t))

	require.ErrorContains(t, err, "no row was changed: ")
	assert.True(t, dropped)
}

func TestStreamlineRebuild_RefusesAStreamlineWithNoEvents(t *testing.T) {
	env := newStreamlineEnv(t)

	_, err := env.writer(t).RebuildTables(context.Background(), historyStructure, noReport(t))

	requireCode(t, err, RefusalStreamlineNotFound)
	require.ErrorContains(t, err, "no row was changed: ")
}

func TestStreamlineRebuild_NeedsOnePoolConnection(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	env := newLivedInStreamline(t)
	want := env.rowText(t)
	env.exec(t, `DELETE FROM streamline_members`)
	settings, err := pgxpool.ParseConfig(env.dsn)
	require.NoError(t, err)
	settings.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(ctx, settings)
	require.NoError(t, err)
	defer pool.Close()
	w := NewStreamlineWriter(platform.NewPostgresEventStore(pool), NewPostgresStreamlineStore(pool), NewPostgresSnapshotStore(pool),
		env.engine(t), NewPostgresTreeLocker(env.dsn))

	res, err := w.RebuildTables(ctx, historyStructure, func([]TableDifferences) error { return nil })

	require.NoError(t, errors.Join(err, res.ReleaseErr))
	assert.True(t, res.Replaced)
	assert.Equal(t, want, env.rowText(t))
}

func TestStreamlineRebuild_WaitsForTheStreamlinesLock(t *testing.T) {
	env := newLivedInStreamline(t)
	w := env.writer(t)
	w.lockWait = 50 * time.Millisecond
	unlock, err := env.locker.Lock(context.Background(), uuid.MustParse(historyStructure))
	require.NoError(t, err)

	_, err = w.RebuildTables(context.Background(), historyStructure, noReport(t))

	var wait *TreeLockWaitError
	require.ErrorAs(t, err, &wait)
	require.ErrorContains(t, err, "no row was changed: waited 50ms for the lock on streamline "+historyStructure)
	require.NoError(t, unlock())
	env.rebuild(t)
}

func TestStreamlineRebuild_SaysTheOutcomeIsUnknownWhenTheCommitFails(t *testing.T) {
	ctx := context.Background()
	env := newLivedInStreamline(t)
	before := env.rowText(t)
	env.exec(t, `DELETE FROM streamline_seats`)

	res, err := env.writer(t).RebuildTables(ctx, historyStructure, func([]TableDifferences) error {
		env.exec(t, `SELECT pg_terminate_backend(pid, 5000) FROM pg_stat_activity
			WHERE datname = current_database() AND state = 'idle in transaction' AND query LIKE '%streamline_members%'`)
		return nil
	})

	var unknown *RebuildOutcomeUnknownError
	require.ErrorAs(t, err, &unknown)
	require.ErrorContains(t, err, "whether the rows were replaced is unknown, and it is safe to run the rebuild again")
	assert.NotContains(t, err.Error(), "no row was changed")
	assert.False(t, res.Replaced)
	env.rebuild(t)
	assert.Equal(t, before, env.rowText(t))
	again, _ := env.rebuild(t)
	assert.False(t, again.Replaced)
}
