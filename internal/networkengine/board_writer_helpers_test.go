package networkengine

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mlmforge/mlmforge/internal/config"
	"github.com/mlmforge/mlmforge/internal/platform"
	"github.com/stretchr/testify/require"
)

// salesBoardID is the board plan structure in the config package's test plan.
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

// loadBoardPlanWith loads the config package's board plan with rules, on boards of this shape.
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

// writer builds a writer over a fresh worker. Its clock reads writeTime.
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
