package networkengine

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStreamChange_EveryStepKindThroughTheWorker(t *testing.T) {
	ctx := context.Background()
	client := startWorker(t)
	one, two, three := testUserUUID(1), testUserUUID(2), testUserUUID(3)
	require.NoError(t, client.CreateEmptyStreamline(ctx, "s"))
	empty, err := client.GetStreamline(ctx, "s")
	require.NoError(t, err)
	require.Equal(t, &StreamlineState{NextStreamID: 1, Streams: []StreamState{}, Sponsors: []StreamlineSponsor{}}, empty)

	steps := []StreamStep{
		{Kind: StreamStepOpenStreams, FirstStreamID: 1, Count: 1, OwnerID: &one, CreatedAt: 1000},
		{Kind: StreamStepJoin, UserID: two, StreamID: 1, SponsorID: &one, EnrolledAt: 2000},
		{Kind: StreamStepJoin, UserID: three, StreamID: 1, SponsorID: &two, EnrolledAt: 3000},
		{Kind: StreamStepOpenStreams, FirstStreamID: 2, Count: 2, OwnerID: &one, CreatedAt: 4000},
		{Kind: StreamStepFreeze, StreamIDs: []uint32{2, 3}},
		{Kind: StreamStepUnfreeze, StreamIDs: []uint32{2}},
		{Kind: StreamStepSetSponsor, UserIDs: []string{two}},
		{Kind: StreamStepLeave, UserID: one},
		{Kind: StreamStepCloseStreams, StreamIDs: []uint32{2, 3}},
		{Kind: StreamStepSetOwner, StreamIDs: []uint32{1}, OwnerID: &two},
	}
	require.NoError(t, client.CheckStreamChange(ctx, "s", steps))
	checked, err := client.GetStreamline(ctx, "s")
	require.NoError(t, err)
	require.Equal(t, empty, checked, "after a check")

	written, err := json.Marshal(steps)
	require.NoError(t, err)
	var read []StreamStep
	require.NoError(t, json.Unmarshal(written, &read))
	require.NoError(t, client.ApplyStreamChange(ctx, "s", read, "e-1"))
	applied, err := client.GetStreamline(ctx, "s")
	require.NoError(t, err)
	require.Equal(t, &StreamlineState{
		NextStreamID: 4,
		Streams: []StreamState{{ID: 1, OwnerID: &two, CreatedAt: 1000, People: []StreamPerson{
			{UserID: two, EnrolledAt: 2000}, {UserID: three, EnrolledAt: 3000},
		}}},
		Sponsors: []StreamlineSponsor{{UserID: three, SponsorID: two}},
	}, applied)

	view, err := client.GetStreamlineView(ctx, "s", []string{three, one, two}, true)
	require.NoError(t, err)
	require.Equal(t, &StreamlineView{NextStreamID: 4, MemberCount: 2, People: []StreamlinePerson{
		{UserID: three, SponsorID: &two, Recruits: []string{}, Streams: []StreamSeat{{ID: 1, CreatedAt: 1000, MemberCount: 2}}},
		{UserID: two, Recruits: []string{three}, Streams: []StreamSeat{{ID: 1, Owned: true, CreatedAt: 1000, MemberCount: 2}}},
	}}, view)
}

func TestStreamChange_ARestoredStreamlineIsTheSameAndKeepsItsNextID(t *testing.T) {
	ctx := context.Background()
	client := startWorker(t)
	one := testUserUUID(1)
	require.NoError(t, client.CreateEmptyStreamline(ctx, "s"))
	require.NoError(t, client.ApplyStreamChange(ctx, "s", []StreamStep{
		{Kind: StreamStepOpenStreams, FirstStreamID: 1, Count: 2, OwnerID: &one, CreatedAt: 1000},
	}, "e-1"))
	require.NoError(t, client.ApplyStreamChange(ctx, "s", []StreamStep{
		{Kind: StreamStepLeave, UserID: one},
		{Kind: StreamStepCloseStreams, StreamIDs: []uint32{1, 2}},
	}, "e-2"))
	before, err := client.GetStreamline(ctx, "s")
	require.NoError(t, err)

	snap, err := client.TakeSnapshot(ctx, "s")
	require.NoError(t, err)
	dropped, err := client.DropStructure(ctx, "s")
	require.NoError(t, err)
	require.True(t, dropped)
	require.NoError(t, client.RestoreSnapshot(ctx, "s", snap.Format, snap.TreeType, snap.Data))

	after, err := client.GetStreamline(ctx, "s")
	require.NoError(t, err)
	require.Equal(t, before, after)
	err = client.ApplyStreamChange(ctx, "s", []StreamStep{
		{Kind: StreamStepOpenStreams, FirstStreamID: 1, Count: 1, OwnerID: &one, CreatedAt: 2000},
	}, "e-3")
	require.Equal(t, engineCodeChangeStepRefused, engineCodeOf(err))
	require.ErrorContains(t, err, "STREAM_ID_NOT_NEXT: first_stream_id is 1; the next stream id is 3")
}

func TestStreamChange_ARefusalLeavesTheStreamlineAsItWas(t *testing.T) {
	ctx := context.Background()
	client := startWorker(t)
	one, two := testUserUUID(1), testUserUUID(2)
	require.NoError(t, client.CreateEmptyStreamline(ctx, "s"))
	require.NoError(t, client.ApplyStreamChange(ctx, "s", []StreamStep{
		{Kind: StreamStepOpenStreams, FirstStreamID: 1, Count: 1, OwnerID: &one, CreatedAt: 1000},
		{Kind: StreamStepJoin, UserID: two, StreamID: 1, SponsorID: &one, EnrolledAt: 2000},
	}, "e-1"))
	before, err := client.GetStreamline(ctx, "s")
	require.NoError(t, err)

	leave := []StreamStep{{Kind: StreamStepLeave, UserID: one}}
	require.Equal(t, engineCodeChangeFinalStateRefused, engineCodeOf(client.CheckStreamChange(ctx, "s", leave)))
	require.Equal(t, engineCodeChangeFinalStateRefused, engineCodeOf(client.ApplyStreamChange(ctx, "s", leave, "e-2")))

	after, err := client.GetStreamline(ctx, "s")
	require.NoError(t, err)
	require.Equal(t, before, after)
}
