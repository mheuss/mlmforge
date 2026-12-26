package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

// requireRestart saves requests, then loads the boards from their events, from a
// snapshot of everything, and from a snapshot taken before the last request.
func requireRestart(t *testing.T, rules BoardSettings, shape boardShape, requests ...func(*testing.T, *boardEnv) boardRequest) BoardWriteResult {
	t.Helper()
	ctx := context.Background()
	env := newShapedBoards(t, rules, shape)
	postgres, beforeLast := env.snapshots, SnapshotStore(NewMemorySnapshotStore())
	var last BoardWriteResult
	var live *BoardWriter
	for i, ask := range requests {
		r := ask(t, env)
		r.at = writeTime.Unix() + int64(60*(i+1)) // no two changes share a time
		if i == len(requests)-1 {
			env.snapshots = beforeLast
			env.takeSnapshot(t)
			env.snapshots = postgres
		}
		var err error
		live = env.writer(t)
		last, err = askBoards(live, r)
		requireWritten(t, last.WriteResult, err)
	}
	if live == nil {
		live = env.writer(t)
		_, err := live.Load(ctx, boardStructure)
		require.NoError(t, err)
	}
	want, err := live.engine.GetBoardPlan(ctx, boardStructure)
	require.NoError(t, err)
	taken, err := live.engine.TakeSnapshot(ctx, boardStructure)
	require.NoError(t, err)

	starts := []struct {
		from     string
		prepare  func()
		restores int
	}{
		{"its events", func() {}, 0},
		{"a snapshot of everything", func() { env.takeSnapshot(t) }, 1},
		{"a snapshot and the last change", func() { env.snapshots = beforeLast }, 1},
	}
	if len(requests) == 0 {
		starts = starts[:2]
	}
	for _, start := range starts {
		start.prepare()
		restores := 0
		env.engineOf = func(e BoardPlanEngine) BoardPlanEngine {
			return &watchedBoards{BoardPlanEngine: e, restores: &restores}
		}
		w := env.writer(t)
		loaded, err := w.Load(ctx, boardStructure)
		env.engineOf = nil
		require.NoError(t, err, start.from)
		require.Equal(t, start.restores, restores, start.from)
		require.Equal(t, LoadResult{TreeID: boardStructure, Nodes: len(seatedPeople(want))}, loaded, start.from)
		got, err := w.engine.GetBoardPlan(ctx, boardStructure)
		require.NoError(t, err)
		require.Equal(t, want, got, start.from)
		again, err := w.engine.TakeSnapshot(ctx, boardStructure)
		require.NoError(t, err)
		require.JSONEq(t, string(taken.Data), string(again.Data), start.from)
	}
	return last
}

// watchedBoards counts the snapshots restored.
type watchedBoards struct {
	BoardPlanEngine
	restores *int
}

func (w *watchedBoards) RestoreSnapshot(ctx context.Context, structure string, format int, treeType string, data json.RawMessage) error {
	*w.restores++
	return w.BoardPlanEngine.RestoreSnapshot(ctx, structure, format, treeType, data)
}

// takeSnapshot stores a snapshot of the board plan as it is now.
func (e *boardEnv) takeSnapshot(t *testing.T) {
	t.Helper()
	ctx, w := context.Background(), e.writer(t)
	_, settings, err := w.existing(ctx, boardStructure)
	require.NoError(t, err)
	_, err = w.Load(ctx, boardStructure)
	require.NoError(t, err)
	version, _, err := e.store.ProjectedVersion(ctx, boardStructure)
	require.NoError(t, err)
	warning, _, stored := w.takeSnapshot(ctx, boardStructure, settings, version)
	require.True(t, stored, warning)
}

// allOf returns each request as one that needs nothing from the boards.
func allOf(requests ...boardRequest) []func(*testing.T, *boardEnv) boardRequest {
	out := make([]func(*testing.T, *boardEnv) boardRequest, 0, len(requests))
	for _, r := range requests {
		out = append(out, asks(r))
	}
	return out
}

func TestBoardWriter_ARestartRestoresCreate(t *testing.T) {
	requireRestart(t, bottomBoards(), boardShape{2, 1})
}

func TestBoardWriter_ARestartRestoresJoin(t *testing.T) {
	cycles := requireRestart(t, bottomBoards(), boardShape{2, 1}, allOf(joining(1, 2, 3)...)...).Cycles
	require.Len(t, cycles, 1)
	require.Equal(t, CycledMemberReentered, cycles[0].Outcome)
}

func TestBoardWriter_ARestartRestoresAJoinThatFillsNoBoard(t *testing.T) {
	require.Empty(t, requireRestart(t, bottomBoards(), boardShape{2, 1}, allOf(joining(1, 2)...)...).Cycles)
}

func TestBoardWriter_ARestartRestoresChain(t *testing.T) {
	require.Len(t, requireRestart(t, sponsorBoards(), boardShape{2, 1}, allOf(joining(1, 2, 3, 4, 5)...)...).Cycles, 2)
}

func TestBoardWriter_ARestartRestoresASplitOnATallerBoard(t *testing.T) {
	require.Len(t, requireRestart(t, bottomBoards(), boardShape{2, 2}, allOf(joining(1, 2, 3, 4, 5, 6, 7)...)...).Cycles, 1)
}

func TestBoardWriter_ARestartRestoresLeave(t *testing.T) {
	requireRestart(t, bottomBoards(), boardShape{2, 1}, allOf(append(joining(1, 2, 3), boardRequest{op: boardLeave, people: users(2)})...)...)
}

func TestBoardWriter_ARestartRestoresCompress(t *testing.T) {
	requireRestart(t, bottomBoards(), boardShape{2, 1}, allOf(append(joining(1, 2, 3, 4), boardRequest{op: boardCompress, people: users(4, 1)})...)...)
}

func TestBoardWriter_ARestartRestoresDissolve(t *testing.T) {
	requireRestart(t, bottomBoards(), boardShape{2, 1}, append(allOf(joining(1, 2, 3)...), func(t *testing.T, env *boardEnv) boardRequest {
		return boardRequest{op: boardDissolve, boardID: env.boardNumbered(t, 2)}
	})...)
}

func TestBoardWriter_ARestartRestoresCycleOne(t *testing.T) {
	require.Len(t, requireRestart(t, limitedBoards(), boardShape{2, 1}, allOf(append(joining(1, 2, 3, 4, 5), boardRequest{op: boardCycleOne})...)...).Cycles, 1)
}

func TestBoardWriter_AFullBoardAtTheLimitCyclesInTheNextChangeAfterARestart(t *testing.T) {
	env := newCreatedBoards(t, limitedBoards())
	fillABoardAtTheLimit(t, env)
	env.takeSnapshot(t)
	_, state := env.load(t)
	full := fullBoardsIn(state)[0].BoardID

	restores := 0
	env.engineOf = func(e BoardPlanEngine) BoardPlanEngine {
		return &watchedBoards{BoardPlanEngine: e, restores: &restores}
	}

	res := env.run(t, joining(6)...)

	require.Equal(t, 1, restores)
	require.NotEmpty(t, res.Cycles)
	require.Equal(t, full, res.Cycles[0].BoardID)
}

func TestBoardWriter_RandomHistoriesAreSavedAsTheEngineHoldsThem(t *testing.T) {
	ctx, cycles, reached := context.Background(), map[boardShape]int{}, &reachedSituations{}
	for i, rules := range everyBoardSettings() {
		// The second term shifts the shape on each pass through the shapes.
		shape := boardShapes[(i+i/len(boardShapes))%len(boardShapes)]
		requests := 40 + 3*boardSeats(int(shape.width), int(shape.height))
		t.Run(fmt.Sprintf("%dx%d %+v", shape.width, shape.height, rules), func(t *testing.T) {
			history := newBoardGenerator(1, uint64(i))
			env := newBoardEnv(t)
			sponsors := history.placeCompany(t, env)
			res, err := env.writer(t).Create(ctx, createBoards(t, rules, shape))
			requireWritten(t, res, err)
			_, state := env.load(t)
			engine := env.engine(t)
			for n := range requests {
				if n == requests/2 {
					env.takeSnapshot(t)
				}
				r := history.next(state)
				if len(state.Boards) > 1 && history.chance(8) {
					r = boardRequest{op: boardDissolve, boardID: history.openBoard(state), at: r.at}
				}
				history.updateSponsors(t, env, sponsors)
				_, err := engine.DropStructure(ctx, boardStructure)
				require.NoError(t, err)

				res, err := askBoards(NewBoardWriter(env.events, env.store, env.snapshots, engine, env.locker), r)

				_, fault := codeOf(err)
				require.NoError(t, errors.Join(fault, res.ProjectionErr, res.ReleaseErr), "%s", r)
				require.Empty(t, res.Warnings, "%s", r)
				if res.EventID != "" {
					reached.add(r.op)
				}
				cycles[shape] += len(res.Cycles)
				state, err = engine.GetBoardPlan(ctx, boardStructure)
				require.NoError(t, err, "%s", r)
				_, rows, err := env.store.ProjectedRows(ctx, boardStructure)
				require.NoError(t, err)
				require.Empty(t, boardDifference(state, rows.state()), "%s", r)
				require.Zero(t, countOf(t, env.store.(*PostgresBoardStore), `SELECT count(*) FROM board_seats AS s
					JOIN boards AS b USING (structure_id, board_id)
					WHERE s.structure_id = $1 AND s.left_version IS NULL AND b.closed_version IS NOT NULL`), "%s", r)
			}
			restores := 0
			env.engineOf = func(e BoardPlanEngine) BoardPlanEngine {
				return &watchedBoards{BoardPlanEngine: e, restores: &restores}
			}
			loaded, last := env.load(t)
			require.Equal(t, 1, restores)
			require.Empty(t, loaded.Warnings)
			require.Equal(t, state, last)
		})
	}
	require.Empty(t, reached.missing(5, boardJoin, boardLeave, boardCompress, boardDissolve), "operations saved fewer than 5 times")
	for _, shape := range boardShapes {
		require.Positive(t, cycles[shape], "cycles on %dx%d boards", shape.width, shape.height)
	}
}

// placeCompany stores the generator's people in the sponsor tree. It returns the sponsor stored for each.
func (g *boardGenerator) placeCompany(t *testing.T, env *boardEnv) map[string]string {
	t.Helper()
	stored := map[string]string{}
	for i, person := range g.people {
		sponsor := g.company[person].sponsorID
		if sponsor == "" {
			sponsor = testUserUUID(1)
		}
		row := makeUUIDNode(testNodeUUID(500+i), writerTree, person, 1, ptr(testUserUUID(1)), &sponsor, nil)
		row.PlacedVersion = int64(500 + i)
		require.NoError(t, insertRow(context.Background(), env.writerIntegration.store, row))
		stored[person] = sponsor
	}
	return stored
}

// updateSponsors stores each sponsor that differs from the one in stored.
func (g *boardGenerator) updateSponsors(t *testing.T, env *boardEnv, stored map[string]string) {
	t.Helper()
	for person, row := range g.company {
		if row.sponsorID == "" || row.sponsorID == stored[person] {
			continue
		}
		tag, err := env.pool.Exec(context.Background(), `UPDATE tree_nodes SET sponsor_id = $3 WHERE tree_id = $1 AND user_id = $2`,
			writerTree, person, row.sponsorID)
		require.NoError(t, err)
		require.Equal(t, int64(1), tag.RowsAffected(), "rows updated for %s", person)
		stored[person] = row.sponsorID
	}
}
