package networkengine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/config"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/require"
)

// salesBoardID is the ID of the board plan structure these tests use.
const salesBoardID config.PlanStructureID = "5a000000-0000-4000-8000-000000000002"

// letteredUser has letters in their ID, so its upper case differs.
const letteredUser = "abcdef00-0000-4000-8000-0000000000ff"

// boardSponsors is who sponsors each person. Anyone it leaves out is under person 1.
var boardSponsors = map[int]int{4: 3, 5: 4, 6: 5}

// boardEnv holds what the board writer tests share.
type boardEnv struct {
	*writerIntegration
	eventStore platform.EventStore
	store      BoardStore
	snapshots  SnapshotStore
	locker     TreeLocker
	// engineOf, when set, wraps the worker each writer gets.
	engineOf func(BoardPlanEngine) BoardPlanEngine
}

// newEmptyBoardEnv returns an env with no sponsor tree.
func newEmptyBoardEnv(t *testing.T) *boardEnv {
	t.Helper()
	it := newWriterIntegration(t)
	return &boardEnv{writerIntegration: it, eventStore: it.events, store: NewPostgresBoardStore(it.pool),
		snapshots: it.snapshots, locker: NewMemoryTreeLocker()}
}

// newBoardEnv returns an env whose sponsor tree holds people 1 to 9 and letteredUser.
func newBoardEnv(t *testing.T) *boardEnv {
	t.Helper()
	env := newEmptyBoardEnv(t)
	it := env.writerIntegration
	it.addUnilevelRoot(t, writerTree, testUserUUID(1))
	place := func(id int, user, sponsor string) {
		row := makeUUIDNode(testNodeUUID(id), writerTree, user, 1, ptr(testUserUUID(1)), &sponsor, nil)
		row.PlacedVersion = int64(id)
		require.NoError(t, insertRow(context.Background(), it.store, row))
	}
	for p := 2; p <= 9; p++ {
		place(100+p, testUserUUID(p), testUserUUID(max(1, boardSponsors[p])))
	}
	place(110, letteredUser, testUserUUID(1))
	return env
}

// newCreatedBoards returns an env whose 2x1 board plan exists and is empty.
func newCreatedBoards(t *testing.T, rules BoardSettings) *boardEnv {
	t.Helper()
	return newShapedBoards(t, rules, boardShape{2, 1})
}

// newShapedBoards returns an env whose board plan of this shape exists and is empty.
func newShapedBoards(t *testing.T, rules BoardSettings, shape boardShape) *boardEnv {
	t.Helper()
	env := newBoardEnv(t)
	res, err := env.writer(t).Create(context.Background(), createBoards(t, rules, shape))
	requireWritten(t, res, err)
	return env
}

// createBoards asks for a board plan with rules, on boards of this shape.
func createBoards(t *testing.T, rules BoardSettings, shape boardShape) CreateBoardPlanRequest {
	t.Helper()
	return CreateBoardPlanRequest{StructureID: boardStructure, SponsorTreeID: writerTree, Plan: loadBoardPlanWith(t, rules, shape),
		PlanStructureID: salesBoardID, Actor: testActor, Reason: testReason}
}

// loadBoardPlanWith loads a board plan with rules, on boards of this shape.
func loadBoardPlanWith(t *testing.T, rules BoardSettings, shape boardShape) *config.CompensationPlan {
	t.Helper()
	raw, err := os.ReadFile("../config/testdata/valid/board-plan.yaml")
	require.NoError(t, err)
	yaml := strings.NewReplacer(
		"      width: 2\n", fmt.Sprintf("      width: %d\n", shape.width),
		"      height: 2\n", fmt.Sprintf("      height: %d\n", shape.height),
		"re_entry_enabled: true", fmt.Sprintf("re_entry_enabled: %t", rules.ReEntryEnabled),
		"re_entry_position: bottom", "re_entry_position: "+rules.ReEntryPosition,
		"max_cascade_depth: 10", fmt.Sprintf("max_cascade_depth: %d", rules.MaxCascadeDepth),
	).Replace(string(raw))
	pipeline, err := config.NewPipeline("../../schemas/compensation-plan.schema.json")
	require.NoError(t, err)
	plan, errs, err := pipeline.Load([]byte(yaml))
	require.NoError(t, err)
	require.NotNil(t, plan, "validation errors: %v", errs)
	return plan
}

// writer builds a writer over a fresh worker. Its clock is fixed.
func (e *boardEnv) writer(t *testing.T) *BoardWriter {
	t.Helper()
	var engine BoardPlanEngine = e.engine(t)
	if e.engineOf != nil {
		engine = e.engineOf(engine)
	}
	w := NewBoardWriter(e.eventStore, e.store, e.snapshots, engine, e.locker)
	w.now = func() time.Time { return writeTime }
	return w
}

// load loads the board plan into a fresh worker, and returns what that worker then holds.
func (e *boardEnv) load(t *testing.T) (LoadResult, *BoardPlanState) {
	t.Helper()
	w := e.writer(t)
	res, err := w.Load(context.Background(), boardStructure)
	require.NoError(t, err)
	state, err := w.engine.GetBoardPlan(context.Background(), boardStructure)
	require.NoError(t, err)
	return res, state
}

// saveBoardEvent appends an event to the board plan's stream without projecting it.
func (e *boardEnv) saveBoardEvent(t *testing.T, eventType string, payload any) platform.Event {
	t.Helper()
	ctx, stream := context.Background(), BoardStreamName(boardStructure)
	event, err := newTreeEvent(eventType, payload, nil)
	require.NoError(t, err)
	last, err := e.events.ReadLastEvent(ctx, stream)
	require.NoError(t, err)
	var version int64
	if last != nil {
		version = last.Version
	}
	require.NoError(t, e.events.Append(ctx, stream, version, []platform.NewEvent{event}))
	return lastEvent(t, e.events, stream)
}

// askBoards runs r through w, with a request ID no other request has.
func askBoards(w *BoardWriter, r boardRequest) (BoardWriteResult, error) {
	ctx, actor := context.Background(), testActor
	actor.RequestID = uuid.NewString()
	if r.at != 0 {
		w.now = func() time.Time { return time.Unix(r.at, 0) }
	}
	switch r.op {
	case boardJoin:
		return w.Join(ctx, BoardJoinRequest{StructureID: boardStructure, UserID: r.people[0], Actor: actor})
	case boardLeave:
		return w.Leave(ctx, BoardLeaveRequest{StructureID: boardStructure, UserID: r.people[0], Actor: actor, Reason: testReason})
	case boardCompress:
		return w.Compress(ctx, BoardCompressRequest{StructureID: boardStructure, UserIDs: r.people, Actor: actor, Reason: testReason})
	case boardDissolve:
		return w.Dissolve(ctx, BoardDissolveRequest{StructureID: boardStructure, BoardID: r.boardID, Actor: actor, Reason: testReason})
	case boardCycleOne:
		return w.CycleOne(ctx, BoardCycleOneRequest{StructureID: boardStructure, Actor: actor, Reason: testReason})
	}
	return BoardWriteResult{}, errors.New("no such request " + r.op)
}

// run saves requests, each through its own writer, and returns the last result.
func (e *boardEnv) run(t *testing.T, requests ...boardRequest) BoardWriteResult {
	t.Helper()
	var last BoardWriteResult
	for _, r := range requests {
		res, err := askBoards(e.writer(t), r)
		requireWritten(t, res.WriteResult, err)
		last = res
	}
	return last
}

// joining asks for each person to join, in order.
func joining(people ...int) []boardRequest {
	requests := make([]boardRequest, 0, len(people))
	for _, p := range people {
		requests = append(requests, boardRequest{op: boardJoin, people: users(p)})
	}
	return requests
}

// boardNumbered returns the ID of the open board with this number.
func (e *boardEnv) boardNumbered(t *testing.T, seq int64) string {
	t.Helper()
	_, state := e.load(t)
	for _, b := range state.Boards {
		if b.Seq == seq {
			return b.BoardID
		}
	}
	require.Fail(t, "no open board has the number", "%d in %v", seq, boardLists(state))
	return ""
}
