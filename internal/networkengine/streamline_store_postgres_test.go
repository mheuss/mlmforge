package networkengine

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newStreamlineStore returns a store that holds one streamline nobody has joined.
func newStreamlineStore(t *testing.T) (*PostgresStreamlineStore, *pgxpool.Pool) {
	t.Helper()
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	pool := pgContainer.NewPool(t)
	store := NewPostgresStreamlineStore(pool)
	require.NoError(t, store.ProjectCreated(context.Background(), historyStructure, streamlineSettings(), writeTime))
	return store, pool
}

// projectedStreamline reads the streamline's projected version and rows.
func projectedStreamline(t *testing.T, store StreamlineStore) (int64, *StreamlineRows) {
	t.Helper()
	version, rows, err := store.ProjectedRows(context.Background(), historyStructure)
	require.NoError(t, err)
	return version, rows
}

func TestPostgresStreamlineStore_AMissingStreamlineHasNoRows(t *testing.T) {
	ctx := context.Background()
	store, _ := newStreamlineStore(t)
	other := testTreeUUID(2)

	_, found, err := store.ProjectedVersion(ctx, other)
	require.NoError(t, err)
	assert.False(t, found)
	version, rows, err := store.ProjectedRows(ctx, other)
	require.NoError(t, err)
	assert.Zero(t, version)
	assert.Nil(t, rows)
	missing := "streamline " + other + " has no streamlines row; the event at version 2 was not projected"
	require.EqualError(t, store.ProjectChange(ctx, other, nil, 2), missing)
	require.EqualError(t, store.ProjectRejection(ctx, other, 2), missing)
}

func TestPostgresStreamlineStore_EachStepWritesItsRows(t *testing.T) {
	ctx := context.Background()
	store, pool := newStreamlineStore(t)
	one, two, three := testUserUUID(1), testUserUUID(2), testUserUUID(3)
	person := func(user string, at int64) StreamPerson { return StreamPerson{UserID: user, EnrolledAt: at} }
	version := int64(1)
	project := func(want StreamlineRows, steps ...StreamStep) {
		t.Helper()
		version++
		require.NoError(t, store.ProjectChange(ctx, historyStructure, steps, version))
		want.Settings = streamlineSettings()
		gotVersion, got := projectedStreamline(t, store)
		require.Equal(t, version, gotVersion)
		require.Equal(t, &want, got)
		count, err := store.CountMembers(ctx, historyStructure)
		require.NoError(t, err)
		require.Equal(t, len(want.Members), count)
	}
	initial, rows := projectedStreamline(t, store)
	require.Equal(t, version, initial)
	require.Equal(t, &StreamlineRows{Settings: streamlineSettings(), NextStreamID: 1, Streams: []StreamState{}, Members: []StreamlineMember{}}, rows)

	project(StreamlineRows{
		NextStreamID: 3,
		Streams: []StreamState{
			{ID: 1, OwnerID: &one, CreatedAt: 10, People: []StreamPerson{person(one, 10), person(two, 20), person(three, 30)}},
			{ID: 2, OwnerID: &one, CreatedAt: 10, People: []StreamPerson{person(one, 10)}},
		},
		Members: []StreamlineMember{{one, nil}, {two, &one}, {three, &two}},
	},
		StreamStep{Kind: StreamStepOpenStreams, FirstStreamID: 1, Count: 2, OwnerID: &one, CreatedAt: 10},
		StreamStep{Kind: StreamStepJoin, UserID: two, StreamID: 1, SponsorID: &one, EnrolledAt: 20},
		StreamStep{Kind: StreamStepJoin, UserID: three, StreamID: 1, SponsorID: &two, EnrolledAt: 30})
	project(StreamlineRows{
		NextStreamID: 4,
		Streams: []StreamState{
			{ID: 1, OwnerID: &two, CreatedAt: 10, People: []StreamPerson{person(two, 20), person(three, 30)}},
			{ID: 3, OwnerID: &two, Frozen: true, CreatedAt: 40, People: []StreamPerson{person(two, 40)}},
		},
		Members: []StreamlineMember{{two, nil}, {three, &two}},
	},
		StreamStep{Kind: StreamStepOpenStreams, FirstStreamID: 3, Count: 1, OwnerID: &two, CreatedAt: 40},
		StreamStep{Kind: StreamStepFreeze, StreamIDs: []uint32{3}},
		StreamStep{Kind: StreamStepSetSponsor, UserIDs: []string{two}},
		StreamStep{Kind: StreamStepLeave, UserID: one},
		StreamStep{Kind: StreamStepSetOwner, StreamIDs: []uint32{1}, OwnerID: &two},
		StreamStep{Kind: StreamStepCloseStreams, StreamIDs: []uint32{2}})
	project(StreamlineRows{
		NextStreamID: 4,
		Streams: []StreamState{
			{ID: 1, CreatedAt: 10, People: []StreamPerson{person(three, 30)}},
		},
		Members: []StreamlineMember{{three, nil}},
	},
		StreamStep{Kind: StreamStepUnfreeze, StreamIDs: []uint32{3}},
		StreamStep{Kind: StreamStepSetSponsor, UserIDs: []string{three}},
		StreamStep{Kind: StreamStepLeave, UserID: two},
		StreamStep{Kind: StreamStepSetOwner, StreamIDs: []uint32{1}},
		StreamStep{Kind: StreamStepCloseStreams, StreamIDs: []uint32{3}})

	var streams, seats, members int
	require.NoError(t, pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM streamline_streams), (SELECT count(*) FROM streamline_seats),
		(SELECT count(*) FROM streamline_members)`).Scan(&streams, &seats, &members))
	assert.Equal(t, []int{3, 5, 3}, []int{streams, seats, members}, "rows kept, closed ones included")
}

func TestPostgresStreamlineStore_APersonCanJoinLeaveAndJoinInOneEvent(t *testing.T) {
	ctx := context.Background()
	store, pool := newStreamlineStore(t)
	one, two := testUserUUID(1), testUserUUID(2)

	err := store.ProjectChange(ctx, historyStructure, []StreamStep{
		{Kind: StreamStepOpenStreams, FirstStreamID: 1, Count: 1, OwnerID: &one, CreatedAt: 10},
		{Kind: StreamStepJoin, UserID: two, StreamID: 1, EnrolledAt: 20},
		{Kind: StreamStepLeave, UserID: two},
		{Kind: StreamStepJoin, UserID: two, StreamID: 1, SponsorID: &one, EnrolledAt: 30},
	}, 2)

	require.NoError(t, err)
	_, rows := projectedStreamline(t, store)
	assert.Equal(t, []StreamPerson{{UserID: one, EnrolledAt: 10}, {UserID: two, EnrolledAt: 30}}, rows.Streams[0].People)
	assert.Equal(t, []StreamlineMember{{one, nil}, {two, &one}}, rows.Members)
	var joinedAt time.Time
	require.NoError(t, pool.QueryRow(ctx, `SELECT joined_at FROM streamline_members WHERE user_id = $1`, two).Scan(&joinedAt))
	assert.Equal(t, int64(30), joinedAt.Unix())
}

func TestPostgresStreamlineStore_ALeaveNeedsBothASeatAndAMemberRow(t *testing.T) {
	one, two := testUserUUID(1), testUserUUID(2)
	for name, tc := range map[string]struct{ remove, want string }{
		"no seat":       {`DELETE FROM streamline_seats WHERE user_id = $1`, two + " has no active seat"},
		"no member row": {`DELETE FROM streamline_members WHERE user_id = $1`, "changed 0 rows, not 1"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			store, pool := newStreamlineStore(t)
			require.NoError(t, store.ProjectChange(ctx, historyStructure, []StreamStep{
				{Kind: StreamStepOpenStreams, FirstStreamID: 1, Count: 1, OwnerID: &one, CreatedAt: 10},
				{Kind: StreamStepJoin, UserID: two, StreamID: 1, SponsorID: &one, EnrolledAt: 20},
			}, 2))
			_, err := pool.Exec(ctx, tc.remove, two)
			require.NoError(t, err)
			_, before := projectedStreamline(t, store)

			err = store.ProjectChange(ctx, historyStructure, []StreamStep{{Kind: StreamStepLeave, UserID: two}}, 3)

			require.ErrorContains(t, err, tc.want)
			version, after := projectedStreamline(t, store)
			assert.Equal(t, int64(2), version)
			assert.Equal(t, before, after)
		})
	}
}

func TestPostgresStreamlineStore_ALaterRejoinKeepsTheOldRows(t *testing.T) {
	ctx := context.Background()
	store, pool := newStreamlineStore(t)
	one, two := testUserUUID(1), testUserUUID(2)
	join := func(at int64) StreamStep {
		return StreamStep{Kind: StreamStepJoin, UserID: two, StreamID: 1, SponsorID: &one, EnrolledAt: at}
	}
	for i, steps := range [][]StreamStep{
		{{Kind: StreamStepOpenStreams, FirstStreamID: 1, Count: 1, OwnerID: &one, CreatedAt: 10}, join(20)},
		{{Kind: StreamStepLeave, UserID: two}},
		{join(30)},
	} {
		require.NoError(t, store.ProjectChange(ctx, historyStructure, steps, int64(i+2)))
	}

	for table, columns := range map[string]string{"streamline_members": "joined_version, joined_at", "streamline_seats": "seated_version, enrolled_at"} {
		type row struct {
			From int64
			At   time.Time
			Left *int64
		}
		rows, err := pool.Query(ctx, `SELECT `+columns+`, left_version FROM `+table+` WHERE user_id = $1 ORDER BY 1`, two)
		require.NoError(t, err)
		got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[row])
		require.NoError(t, err)
		require.Len(t, got, 2, table)
		require.NotNil(t, got[0].Left, table)
		assert.Equal(t, []int64{2, 20, 3}, []int64{got[0].From, got[0].At.Unix(), *got[0].Left}, table)
		assert.Equal(t, []int64{4, 30}, []int64{got[1].From, got[1].At.Unix()}, table)
		assert.Nil(t, got[1].Left, table)
	}
}

func TestPostgresStreamlineStore_ADeliveredEventIsStoredOnceAndInOrder(t *testing.T) {
	ctx := context.Background()
	store, _ := newStreamlineStore(t)
	one := testUserUUID(1)
	open := func(first uint32) []StreamStep {
		return []StreamStep{{Kind: StreamStepOpenStreams, FirstStreamID: first, Count: 1, OwnerID: &one, CreatedAt: 10}}
	}
	require.NoError(t, store.ProjectChange(ctx, historyStructure, open(1), 2))
	_, before := projectedStreamline(t, store)

	require.NoError(t, store.ProjectChange(ctx, historyStructure, open(1), 2), "the same event again")
	require.NoError(t, store.ProjectCreated(ctx, historyStructure, everyStreamlineSettings()[7], writeTime), "created again")
	require.NoError(t, store.ProjectRejection(ctx, historyStructure, 2), "a rejection at a projected version")
	require.EqualError(t, store.ProjectChange(ctx, historyStructure, open(2), 4),
		"streamline "+historyStructure+" has projected version 2, not 3; the event at version 4 was not projected")
	require.EqualError(t, store.ProjectRejection(ctx, historyStructure, 3),
		"streamline "+historyStructure+" has projected version 2, not 1; the event at version 3 was not projected")

	version, after := projectedStreamline(t, store)
	assert.Equal(t, int64(2), version)
	assert.Equal(t, before, after)
	require.NoError(t, store.ProjectRejection(ctx, historyStructure, 4))
	version, after = projectedStreamline(t, store)
	assert.Equal(t, int64(4), version)
	assert.Equal(t, before, after)
}

func TestPostgresStreamlineStore_AStepThatMissesARowStoresNothing(t *testing.T) {
	one, two := testUserUUID(1), testUserUUID(2)
	for name, tc := range map[string]struct {
		step StreamStep
		want string
	}{
		"leave":         {StreamStep{Kind: StreamStepLeave, UserID: two}, two + " has no active seat"},
		"set_sponsor":   {StreamStep{Kind: StreamStepSetSponsor, UserIDs: []string{one, two}}, "changed 1 rows, not 2"},
		"set_owner":     {StreamStep{Kind: StreamStepSetOwner, StreamIDs: []uint32{7}, OwnerID: &one}, "changed 0 rows, not 1"},
		"freeze":        {StreamStep{Kind: StreamStepFreeze, StreamIDs: []uint32{1, 7}}, "changed 1 rows, not 2"},
		"unfreeze":      {StreamStep{Kind: StreamStepUnfreeze, StreamIDs: []uint32{7}}, "changed 0 rows, not 1"},
		"close_streams": {StreamStep{Kind: StreamStepCloseStreams, StreamIDs: []uint32{7}}, "changed 0 rows, not 1"},
		"join":          {StreamStep{Kind: StreamStepJoin, UserID: one, StreamID: 1, EnrolledAt: 20}, "streamline_seats_active_idx"},
		"swap":          {StreamStep{Kind: "swap"}, `the store has no rows for step kind "swap"`},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			store, _ := newStreamlineStore(t)
			require.NoError(t, store.ProjectChange(ctx, historyStructure,
				[]StreamStep{{Kind: StreamStepOpenStreams, FirstStreamID: 1, Count: 1, OwnerID: &one, CreatedAt: 10}}, 2))
			_, before := projectedStreamline(t, store)

			err := store.ProjectChange(ctx, historyStructure,
				[]StreamStep{{Kind: StreamStepFreeze, StreamIDs: []uint32{1}}, tc.step}, 3)

			require.ErrorContains(t, err, "project step 1 ("+name+") of the event at version 3 in streamline "+historyStructure+": ")
			require.ErrorContains(t, err, tc.want)
			version, after := projectedStreamline(t, store)
			assert.Equal(t, int64(2), version)
			assert.Equal(t, before, after)
		})
	}
}

func TestPostgresStreamlineStore_ASeatInAClosedStreamIsAnError(t *testing.T) {
	ctx := context.Background()
	store, pool := newStreamlineStore(t)
	one := testUserUUID(1)
	require.NoError(t, store.ProjectChange(ctx, historyStructure,
		[]StreamStep{{Kind: StreamStepOpenStreams, FirstStreamID: 1, Count: 1, OwnerID: &one, CreatedAt: 10}}, 2))
	_, err := pool.Exec(ctx, `UPDATE streamline_streams SET closed_version = 2`)
	require.NoError(t, err)

	_, _, err = store.ProjectedRows(ctx, historyStructure)

	require.EqualError(t, err, one+" has an active seat in stream 1 of streamline "+historyStructure+", and no open stream has that ID")
}

func TestStreamlinesSchema(t *testing.T) {
	_, pool := newStreamlineStore(t)
	insert := `INSERT INTO streamlines (structure_id, assignment_mode, enrollment_stream_choice, freeze_on_demotion,
		next_stream_id, projected_version, created_at) VALUES (gen_random_uuid(), `
	for constraint, statement := range map[string]string{
		"streamlines_known_assignment_mode":      insert + `'first_free', true, 'no_effect', 1, 1, now())`,
		"streamlines_known_freeze_on_demotion":   insert + `'round_robin', true, 'thaw', 1, 1, now())`,
		"streamlines_next_stream_id_positive":    insert + `'round_robin', true, 'no_effect', 0, 1, now())`,
		"streamlines_projected_version_positive": insert + `'round_robin', true, 'no_effect', 1, 0, now())`,
		"streamline_members_active_idx": `INSERT INTO streamline_members (structure_id, user_id, joined_version, joined_at)
			SELECT '` + historyStructure + `', '` + absentSponsor + `', v, now() FROM generate_series(2, 3) AS v`,
		"streamline_seats_active_idx": `INSERT INTO streamline_seats (structure_id, stream_id, seated_version, seated_step, user_id, enrolled_at)
			SELECT '` + historyStructure + `', 1, 2, s, '` + absentSponsor + `', now() FROM generate_series(0, 1) AS s`,
	} {
		_, err := pool.Exec(context.Background(), statement)

		var refused *pgconn.PgError
		require.ErrorAs(t, err, &refused, constraint)
		assert.Equal(t, constraint, refused.ConstraintName)
	}
}
