package networkengine

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStreamlineWriter_RefusesTablesThatDifferFromTheEvents(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		damage string
		want   string
	}{
		"a next stream ID":     {`UPDATE streamlines SET next_stream_id = 9`, "the engine's next stream ID is 4; the store's is 9"},
		"a setting":            {`UPDATE streamlines SET assignment_mode = 'round_robin'`, "holds settings {AssignmentMode:round_robin"},
		"an owner":             {`UPDATE streamline_streams SET owner_id = NULL WHERE stream_id = 1`, "the store holds stream 1 with no owner"},
		"a frozen flag":        {`UPDATE streamline_streams SET frozen = false WHERE stream_id = 3`, "the store holds stream 3 with owner " + testUserUUID(1) + ", frozen false"},
		"a created time":       {`UPDATE streamline_streams SET created_at = 'epoch' WHERE stream_id = 1`, "created at 0 and 3 people"},
		"a closed stream":      {`WITH gone AS (UPDATE streamline_seats SET left_version = 9 WHERE stream_id = 3) UPDATE streamline_streams SET closed_version = 9 WHERE stream_id = 3`, "the engine holds 3 streams; the store holds 2"},
		"a seat":               {`UPDATE streamline_seats SET left_version = 9 WHERE stream_id = 3`, "the store holds stream 3 with owner " + testUserUUID(1) + ", frozen true, created at 1790164800 and 0 people"},
		"an enrollment time":   {`UPDATE streamline_seats SET enrolled_at = 'epoch' WHERE stream_id = 1 AND user_id = '` + testUserUUID(2) + `'`, "the store seats " + testUserUUID(2) + ", enrolled at 0"},
		"an order of seats":    {`UPDATE streamline_seats SET seated_version = 9 WHERE stream_id = 1 AND user_id = '` + testUserUUID(2) + `'`, "at place 1 of stream 1; the store seats " + testUserUUID(3)},
		"a sponsor":            {`UPDATE streamline_members SET sponsor_id = '` + testUserUUID(1) + `' WHERE user_id = '` + testUserUUID(3) + `'`, "the engine holds sponsor " + testUserUUID(2) + " for " + testUserUUID(3) + "; the store holds sponsor " + testUserUUID(1)},
		"a missing sponsor":    {`UPDATE streamline_members SET sponsor_id = NULL WHERE user_id = '` + testUserUUID(3) + `'`, "the engine holds sponsors for 2 people; the store holds them for 1"},
		"a member with no row": {`UPDATE streamline_members SET left_version = 9 WHERE user_id = '` + testUserUUID(3) + `'`, "has an active seat for " + testUserUUID(3) + " in stream 1, and no active member row for them"},
		"a member with no seat": {`UPDATE streamline_seats SET left_version = 9 WHERE user_id = '` + testUserUUID(3) + `'`,
			"has an active member row for " + testUserUUID(3) + ", and no active seat for them"},
	} {
		t.Run(name, func(t *testing.T) {
			env := newCreatedStreamline(t, streamlineSettings())
			env.run(t, streamJoin(1, 0, 10), streamJoin(2, 1, 20), streamJoin(3, 2, 30), streamTotal(1, 3), streamTotal(1, 1))
			_, err := env.pool.Exec(ctx, tc.damage)
			require.NoError(t, err)

			_, err = env.writer(t).Load(ctx, historyStructure)

			require.ErrorContains(t, err, tc.want)
			before := lastEvent(t, env.events, StreamlineStreamName(historyStructure))
			_, err = ask(env.writer(t), streamJoin(4, 1, 40))
			require.ErrorContains(t, err, tc.want)
			assert.Equal(t, before, lastEvent(t, env.events, before.Stream))
		})
	}
}

func TestStreamlineWriter_AnUnusableSnapshotFallsBackToTheEvents(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		edit func(s *Snapshot)
		want string
	}{
		"another type":   {func(s *Snapshot) { s.TreeType = treeTypeUnilevel }, "records streamline type unilevel"},
		"another format": {func(s *Snapshot) { s.Format += 100 }, "could not be used"},
		"other people":   {func(s *Snapshot) { s.Version = 3 }, "could not be used (build streamline " + historyStructure + " at stage membership"},
	} {
		t.Run(name, func(t *testing.T) {
			env := newCreatedStreamline(t, streamlineSettings())
			env.run(t, streamJoin(1, 0, 10))
			env.takeSnapshot(t)
			env.run(t, streamJoin(2, 1, 20))
			snap, _, err := env.snapshots.Get(ctx, historyStructure)
			require.NoError(t, err)
			require.NoError(t, env.snapshots.Delete(ctx, historyStructure, snap.Version))
			tc.edit(&snap)
			requireStored(t, ctx, env.snapshots, snap)

			loaded, state := env.load(t)

			require.Len(t, loaded.Warnings, 1)
			assert.Contains(t, loaded.Warnings[0], tc.want)
			assert.Equal(t, 2, loaded.Nodes)
			assert.Len(t, state.Streams[0].People, 2)
		})
	}
}
