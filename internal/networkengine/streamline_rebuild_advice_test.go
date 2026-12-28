package networkengine

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mlmforge/mlmforge/internal/platform"
)

const rebuildCommand = "Run mlmforge streamline rebuild-tables --streamline-id " + historyStructure +
	" to replace the stored rows with the rows the saved events give"

// noLastEvent fails every read of a stream's last event.
type noLastEvent struct{ platform.EventStore }

func (noLastEvent) ReadLastEvent(context.Context, string) (*platform.Event, error) {
	return nil, errStopped
}

// noVersion fails every read of a projected version on its own.
type noVersion struct{ StreamlineStore }

func (noVersion) ProjectedVersion(context.Context, string) (int64, bool, error) {
	return 0, false, errStopped
}

func TestStreamlineWriter_NamesTheRebuildOnlyWhereItCanHelp(t *testing.T) {
	refused := changeOf(StreamStep{Kind: StreamStepLeave, UserID: testUserUUID(9)})
	bad := func(t *testing.T, env *streamlineEnv) platform.Event {
		t.Helper()
		return env.saveStreamlineEvent(t, EventTypeStreamlineChanged, refused)
	}
	for name, tc := range map[string]struct {
		set   func(t *testing.T, env *streamlineEnv)
		want  string
		names bool
	}{
		"no rows": {func(t *testing.T, env *streamlineEnv) { env.emptyTables(t) }, "has no projection row and stream", true},
		"rows several events behind": {func(t *testing.T, env *streamlineEnv) {
			env.exec(t, `UPDATE streamlines SET projected_version = 1`)
			env.exec(t, `DELETE FROM streamline_streams`)
			env.exec(t, `DELETE FROM streamline_seats`)
			env.exec(t, `DELETE FROM streamline_members`)
			env.exec(t, `UPDATE streamlines SET next_stream_id = 1`)
		}, "had projected version 1 before its load", true},
		"rows several events behind that also differ": {func(t *testing.T, env *streamlineEnv) {
			env.exec(t, `UPDATE streamlines SET projected_version = 2`)
		}, "had projected version 2 before its load", true},
		"rows that differ": {func(t *testing.T, env *streamlineEnv) {
			env.exec(t, `UPDATE streamlines SET next_stream_id = 9`)
		}, "the store's is 9", true},
		"a member with no seat": {func(t *testing.T, env *streamlineEnv) {
			env.exec(t, `UPDATE streamline_seats SET left_version = 10 WHERE user_id = $1 AND left_version IS NULL`, testUserUUID(4))
		}, "and no active seat for them", true},
		"a seat in a closed stream": {func(t *testing.T, env *streamlineEnv) {
			env.exec(t, `UPDATE streamline_streams SET closed_version = 10 WHERE stream_id = 1`)
		}, "and no open stream has that ID", true},
		"a seat in a closed stream and rows several events behind": {func(t *testing.T, env *streamlineEnv) {
			env.exec(t, `UPDATE streamline_streams SET closed_version = 10 WHERE stream_id = 1`)
			env.exec(t, `UPDATE streamlines SET projected_version = 3`)
		}, "had projected version 3 before its load", true},
		"a seat in a closed stream and rows ahead of the events": {func(t *testing.T, env *streamlineEnv) {
			env.exec(t, `UPDATE streamline_streams SET closed_version = 10 WHERE stream_id = 1`)
			env.exec(t, `UPDATE streamlines SET projected_version = 12`)
		}, "had projected version 12 before its load", false},
		"a seat in a closed stream and a rejection not yet applied": {func(t *testing.T, env *streamlineEnv) {
			env.exec(t, `UPDATE streamline_streams SET closed_version = 10 WHERE stream_id = 1`)
			env.saveStreamlineEvent(t, EventTypeStreamlineEventRejected, streamlineRejectionOf(bad(t, env)))
		}, "Run mlmforge streamline reject-event ", false},
		"a seat in a closed stream and an unread last event": {func(t *testing.T, env *streamlineEnv) {
			env.exec(t, `UPDATE streamline_streams SET closed_version = 10 WHERE stream_id = 1`)
			env.eventStore = noLastEvent{env.eventStore}
		}, "and no open stream has that ID", false},
		"a seat in a closed stream and an unread version": {func(t *testing.T, env *streamlineEnv) {
			env.exec(t, `UPDATE streamline_streams SET closed_version = 10 WHERE stream_id = 1`)
			env.store = noVersion{env.store}
		}, "and no open stream has that ID", false},
		"a member with no seat and an unread last event": {func(t *testing.T, env *streamlineEnv) {
			env.exec(t, `UPDATE streamline_seats SET left_version = 10 WHERE user_id = $1 AND left_version IS NULL`, testUserUUID(4))
			env.eventStore = noLastEvent{env.eventStore}
		}, "and no active seat for them", false},
		"rows that differ and are one event behind": {func(t *testing.T, env *streamlineEnv) {
			env.exec(t, `UPDATE streamlines SET projected_version = 9`)
		}, "at stage membership", true},
		"rows ahead of the events": {func(t *testing.T, env *streamlineEnv) {
			env.exec(t, `UPDATE streamlines SET projected_version = 12`)
		}, "had projected version 12 before its load", false},
		"a last event that cannot apply": {func(t *testing.T, env *streamlineEnv) { bad(t, env) }, "holds no seat", false},
		"a rejection not yet applied": {func(t *testing.T, env *streamlineEnv) {
			ev := bad(t, env)
			env.saveStreamlineEvent(t, EventTypeStreamlineEventRejected, streamlineRejectionOf(ev))
			env.exec(t, `UPDATE streamlines SET next_stream_id = 9`)
		}, "Run mlmforge streamline reject-event ", false},
		"events that cannot be replayed": {func(t *testing.T, env *streamlineEnv) {
			bad(t, env)
			env.exec(t, `UPDATE streamlines SET projected_version = 11`)
		}, "at version 11 of type streamline.changed failed", false},
		"rows several events behind events that cannot be replayed": {func(t *testing.T, env *streamlineEnv) {
			bad(t, env)
			env.exec(t, `UPDATE streamlines SET projected_version = 11`)
			bad(t, env)
			bad(t, env)
		}, "had projected version 11 before its load", false},
		"a failed read": {func(_ *testing.T, env *streamlineEnv) { env.store = unreadableStreamlines{env.store} }, errStopped.Error(), false},
	} {
		t.Run(name, func(t *testing.T) {
			env := newLivedInStreamline(t)
			tc.set(t, env)

			_, loadErr := env.writer(t).Load(context.Background(), historyStructure)
			_, joinErr := ask(env.writer(t), streamJoin(5, 1, 60))

			for asked, err := range map[string]error{"load": loadErr, "join": joinErr} {
				require.ErrorContains(t, err, tc.want, asked)
				if tc.names {
					assert.Equal(t, 1, strings.Count(err.Error(), rebuildCommand), "%s returned %v", asked, err)
				} else {
					assert.NotContains(t, err.Error(), "rebuild-tables", asked)
				}
			}
		})
	}
}

func TestStreamlineWriter_NamesTheRebuildBeforeItReachesABadEvent(t *testing.T) {
	ctx := context.Background()
	for name, damage := range map[string]string{
		"no rows":             `DELETE FROM streamlines`,
		"rows several behind": `UPDATE streamlines SET projected_version = 3`,
	} {
		t.Run(name, func(t *testing.T) {
			env := newLivedInStreamline(t)
			bad := env.saveStreamlineEvent(t, EventTypeStreamlineChanged, changeOf(StreamStep{Kind: StreamStepLeave, UserID: testUserUUID(9)}))
			env.exec(t, damage)
			before := env.rowText(t)

			_, loadErr := env.writer(t).Load(ctx, historyStructure)
			_, rebuildErr := env.writer(t).RebuildTables(ctx, historyStructure, noReport(t))
			_, rejectErr := reject(t, env, bad.ID)

			require.ErrorContains(t, loadErr, rebuildCommand)
			assert.NotContains(t, loadErr.Error(), bad.ID)
			require.ErrorContains(t, rebuildErr, "no row was changed: ")
			require.ErrorContains(t, rebuildErr, "event "+bad.ID+" at version 11")
			assert.NotContains(t, rebuildErr.Error(), "rebuild-tables")
			require.Error(t, rejectErr)
			assert.Equal(t, bad.ID, lastEvent(t, env.events, bad.Stream).ID)
			assert.Equal(t, before, env.rowText(t))
		})
	}
}

func TestStreamlineWriter_NamesTheRebuildForARejectionUnlessTheRowsAreAhead(t *testing.T) {
	for name, tc := range map[string]struct {
		damage string
		names  bool
	}{
		"no rows":                  {`DELETE FROM streamlines`, true},
		"rows several behind":      {`UPDATE streamlines SET projected_version = 3`, true},
		"rows ahead of the events": {`UPDATE streamlines SET projected_version = 99`, false},
	} {
		t.Run(name, func(t *testing.T) {
			env := newLivedInStreamline(t)
			bad := env.saveStreamlineEvent(t, EventTypeStreamlineChanged, changeOf(StreamStep{Kind: StreamStepLeave, UserID: testUserUUID(9)}))
			env.saveStreamlineEvent(t, EventTypeStreamlineEventRejected, streamlineRejectionOf(bad))
			env.exec(t, tc.damage)

			_, err := reject(t, env, bad.ID)

			require.Error(t, err)
			if tc.names {
				assert.ErrorContains(t, err, rebuildCommand)
				env.rebuild(t)
				env.run(t, streamJoin(5, 1, 60))
			} else {
				assert.NotContains(t, err.Error(), "rebuild-tables")
			}
		})
	}
}

func TestStreamlineWriter_ACreateOverRowsWithNoEventsNamesNoRebuild(t *testing.T) {
	env := newLivedInStreamline(t)
	env.exec(t, `UPDATE streamline_streams SET closed_version = 10 WHERE stream_id = 1`)
	env.eventStore = platform.NewMemoryEventStore()

	_, err := env.writer(t).Create(context.Background(), createStreamline(streamlineSettings()))

	require.ErrorContains(t, err, "and no open stream has that ID")
	assert.NotContains(t, err.Error(), "rebuild-tables")
}
