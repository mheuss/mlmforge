package networkengine

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/config"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/require"
)

func TestBoardWriter_CreateRecordsThePlansSettings(t *testing.T) {
	for name, tc := range map[string]struct {
		rules BoardSettings
	}{
		"bottom seating":  {bottomBoards()},
		"sponsor seating": {sponsorBoards()},
	} {
		t.Run(name, func(t *testing.T) {
			env := newCreatedBoards(t, tc.rules)

			created, err := readBoardPlanCreated(lastEvent(t, env.events, BoardStreamName(boardStructure)))

			require.NoError(t, err)
			got := created.settings()
			require.NoError(t, uuid.Validate(got.FirstBoardID))
			got.FirstBoardID = ""
			require.Equal(t, boardPlanSettings{Width: 2, Height: 1, Rules: tc.rules, MaxSeatsPerPerson: 1,
				SponsorTreeID: writerTree, CreatedAt: writeTime.Unix()}, got)
			loaded, state := env.load(t)
			require.Equal(t, LoadResult{TreeID: boardStructure}, loaded)
			require.Equal(t, []string{"#0[]"}, boardLists(state))
		})
	}
}

func TestBoardWriter_CreateRecordsCanonicalIDs(t *testing.T) {
	const structureID, tree = "abcdef00-0000-4000-8000-000000000001", "abcdef00-0000-4000-8000-000000000002"
	env := newEmptyBoardEnv(t)
	env.addUnilevelRoot(t, tree, testUserUUID(1))
	r := createBoards(t, bottomBoards(), boardShape{2, 1})
	r.StructureID, r.SponsorTreeID = strings.ToUpper(structureID), strings.ToUpper(tree)

	res, err := env.writer(t).Create(context.Background(), r)

	requireWritten(t, res, err)
	created, err := readBoardPlanCreated(lastEvent(t, env.events, BoardStreamName(structureID)))
	require.NoError(t, err)
	require.Equal(t, structureID, created.StructureID)
	require.Equal(t, tree, created.SponsorTreeID)
}

func TestBoardWriter_LoadRefusesABoardPlanItCannotRead(t *testing.T) {
	ctx := context.Background()
	env := newEmptyBoardEnv(t)
	w := env.writer(t)
	_, err := w.Load(ctx, nilUserID)
	requireCode(t, err, RefusalInvalidRequest)
	_, err = w.Load(ctx, boardStructure)
	requireCode(t, err, RefusalBoardPlanNotFound)

	env.saveBoardEvent(t, EventTypeBoardChanged, changedBoardPayload())
	_, err = w.Load(ctx, boardStructure)
	require.ErrorContains(t, err, `holds "board.changed" at version 1, not board.created`)
}

// unusedBoardWriter is a writer whose request must stop before its lock.
func unusedBoardWriter(t *testing.T, events platform.EventStore) *BoardWriter {
	return NewBoardWriter(events, nil, NewMemorySnapshotStore(), nil, refusingLocker{t})
}

func TestBoardWriter_CreateRefusesARequestItCannotUse(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(r *CreateBoardPlanRequest)
		want string
	}{
		"no plan":            {func(r *CreateBoardPlanRequest) { r.Plan = nil }, "the request has no plan"},
		"another structure":  {func(r *CreateBoardPlanRequest) { r.PlanStructureID = "5a000000-0000-4000-8000-000000000001" }, `has type "unilevel"`},
		"a nil structure ID": {func(r *CreateBoardPlanRequest) { r.StructureID = nilUserID }, "structure_id is the nil UUID"},
		"a nil sponsor tree": {func(r *CreateBoardPlanRequest) { r.SponsorTreeID = nilUserID }, "sponsor_tree_id is the nil UUID"},
		"no actor":           {func(r *CreateBoardPlanRequest) { r.Actor = Actor{} }, "the request has no actor_type"},
	} {
		t.Run(name, func(t *testing.T) {
			r := createBoards(t, bottomBoards(), boardShape{2, 1})
			tc.edit(&r)

			_, err := unusedBoardWriter(t, platform.NewMemoryEventStore()).Create(context.Background(), r)

			requireCode(t, err, RefusalInvalidRequest)
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestBoardWriter_CreateRefusesAnIDOrATreeItCannotUse(t *testing.T) {
	ctx := context.Background()
	save := func(t *testing.T, events platform.EventStore, stream, eventType string, payload any) {
		event, err := newTreeEvent(eventType, payload, nil)
		require.NoError(t, err)
		require.NoError(t, events.Append(ctx, stream, 0, []platform.NewEvent{event}))
	}
	root := func(t *testing.T, events platform.EventStore, tree, treeType string) {
		save(t, events, TreeStreamName(tree), EventTypeRootAdded, RootAddedPayload{TreeID: tree, UserID: writerRoot, TreeType: treeType})
	}
	for name, tc := range map[string]struct {
		save func(t *testing.T, events platform.EventStore)
		code RefusalCode
	}{
		"a board plan has the ID": {func(t *testing.T, e platform.EventStore) {
			save(t, e, BoardStreamName(boardStructure), EventTypeBoardCreated, createdBoardPayload())
		}, RefusalBoardPlanAlreadyExists},
		"a tree has the ID": {func(t *testing.T, e platform.EventStore) { root(t, e, boardStructure, treeTypeUnilevel) }, RefusalStructureIDInUse},
		"a streamline has the ID": {func(t *testing.T, e platform.EventStore) {
			save(t, e, StreamlineStreamName(boardStructure), EventTypeStreamlineCreated, createdPayload())
		}, RefusalStructureIDInUse},
		"no sponsor tree":       {func(*testing.T, platform.EventStore) {}, RefusalSponsorTreeNotFound},
		"a binary sponsor tree": {func(t *testing.T, e platform.EventStore) { root(t, e, writerTree, treeTypeBinary) }, RefusalSponsorTreeWrongType},
	} {
		t.Run(name, func(t *testing.T) {
			events := platform.NewMemoryEventStore()
			// The other write lands while this one waits for the lock.
			locker := lockAfter{NewMemoryTreeLocker(), func() { tc.save(t, events) }}

			res, err := NewBoardWriter(events, nil, NewMemorySnapshotStore(), nil, locker).Create(ctx, createBoards(t, bottomBoards(), boardShape{2, 1}))

			requireCode(t, err, tc.code)
			require.ErrorContains(t, err, "nothing was appended")
			require.Empty(t, res.EventID)
		})
	}
}

func TestOtherWriters_RefuseABoardPlansID(t *testing.T) {
	ctx := context.Background()
	taken := func(t *testing.T, events platform.EventStore, id string) func() {
		return func() {
			event, err := newTreeEvent(EventTypeBoardCreated, createdBoardPayload(), nil)
			require.NoError(t, err)
			require.NoError(t, events.Append(ctx, BoardStreamName(id), 0, []platform.NewEvent{event}))
		}
	}
	t.Run("AddRoot", func(t *testing.T) {
		env := newWriterEnv()
		w, _ := env.writer()
		w.locker = lockAfter{env.locker, taken(t, env.events, writerTree)}
		_, err := w.AddRoot(ctx, AddRootRequest{Actor: testActor, Reason: testReason, TreeID: writerTree,
			UserID: writerRoot, SponsorID: writerRoot, TreeType: treeTypeUnilevel, EnrolledAt: writeTime})
		requireCode(t, err, RefusalStructureIDInUse)
	})
	t.Run("StreamlineWriter.Create", func(t *testing.T) {
		events := platform.NewMemoryEventStore()
		w := NewStreamlineWriter(events, unreadableStreamlines{}, NewMemorySnapshotStore(), nil,
			lockAfter{NewMemoryTreeLocker(), taken(t, events, historyStructure)})
		_, err := w.Create(ctx, createStreamline(streamlineSettings()))
		requireCode(t, err, RefusalStructureIDInUse)
	})
}

func TestCheckedBoardPlanSettings_RefusesAValueOverItsLimit(t *testing.T) {
	good := config.BoardPlanSettings{Width: 2, Height: 1, ReEntryPosition: ReEntryBottom, MaxCascadeDepth: 1000, MaxSeatsPerPerson: 1}
	_, err := checkedBoardPlanSettings(good)
	require.NoError(t, err)
	deep, seats := good, good
	deep.MaxCascadeDepth, seats.MaxSeatsPerPerson = 1001, 2
	_, err = checkedBoardPlanSettings(deep)
	require.EqualError(t, err, "max_cascade_depth is 1001; the limit is 1000")
	_, err = checkedBoardPlanSettings(seats)
	require.EqualError(t, err, "max_seats_per_person is 2; only 1 is allowed")
}
