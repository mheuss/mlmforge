package networkengine

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/config"
	"github.com/mlmforge/mlmforge/internal/dec"
	"github.com/mlmforge/mlmforge/internal/period"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

const bonusBoardID config.PlanStructureID = "5a000000-0000-4000-8000-000000000003"

// twoBoardsPlan returns a plan with board structures that pay different amounts for a cycle.
func twoBoardsPlan(t *testing.T) []byte {
	t.Helper()
	fixture, err := os.ReadFile(filepath.Join("..", "config", "testdata", "valid", "board-plan.yaml"))
	require.NoError(t, err)
	return []byte(replacedOnce(t, string(fixture), "\nbonuses:\n", `
  - name: Bonus Board
    id: `+string(bonusBoardID)+`
    type: board_plan
    structure:
      width: 2
      height: 2
      max_seats_per_person: 1
    commission:
      board_cycling:
        cycle_commission: 300.0
        re_entry_enabled: true
        re_entry_position: bottom
        max_cycles_per_period: 1
        max_cascade_depth: 10
        stall_threshold_periods: 3
        inactive_compression: true

bonuses:
`))
}

// boardPayer pays periods of one saved board plan, through Postgres and a real worker.
type boardPayer struct {
	env      *boardEnv
	engine   *EngineClient
	runs     *PostgresCommissionRunStore
	resolver *StructureResolver
	plan     config.CompensationPlan
	planJSON []byte
	hash     string
}

// newBoardPayer links both board structures of twoBoardsPlan to one saved board plan.
func newBoardPayer(t *testing.T) *boardPayer {
	t.Helper()
	ctx, env := context.Background(), newCreatedBoards(t, bottomBoards())
	links := NewPostgresStructureLinkStore(env.pool)
	p := &boardPayer{env: env, engine: env.engine(t), runs: NewPostgresCommissionRunStore(env.pool), resolver: NewStructureResolver(links)}
	raw := twoBoardsPlan(t)
	p.planJSON, p.hash = hashPipelineOutput(t, identityPipeline(t), raw)
	require.NoError(t, yaml.Unmarshal(raw, &p.plan))
	linker := NewStructureLinker(links, env.events)
	for _, s := range p.plan.Structures {
		saved := boardStructure
		if s.Type == "unilevel" {
			saved = writerTree
			require.NoError(t, p.engine.CreateTree(ctx, writerTree, treeTypeUnilevel)) // the ranks read it
		}
		_, err := linker.Link(ctx, LinkRequest{PlanID: s.ID, PlanType: s.Type, SavedID: uuid.MustParse(saved), Actor: testActor, Reason: "launch"})
		require.NoError(t, err)
	}
	return p
}

// structures loads the plan, and returns the saved structures it is linked to.
func (p *boardPayer) structures(t *testing.T) RunSet {
	t.Helper()
	require.NoError(t, p.engine.LoadPlan(context.Background(), p.planJSON))
	resolved, err := p.resolver.Resolve(context.Background(), &p.plan)
	require.NoError(t, err)
	set, err := resolved.ForRun()
	require.NoError(t, err)
	return set
}

// rank evaluates the ranks of the period that holds asOf, with the links of every plan structure.
func (p *boardPayer) rank(t *testing.T, asOf time.Time) {
	t.Helper()
	ctx, provider := context.Background(), NewMemoryPeriodInputProvider()
	resolved, err := p.resolver.Resolve(ctx, &p.plan)
	require.NoError(t, err)
	linked, ok := resolved.Linked().Get(salesBoardID)
	require.True(t, ok)
	require.Equal(t, uuid.MustParse(boardStructure), linked.SavedID)
	driver, err := NewRankDriver(p.engine, NewPostgresQualificationHistoryStore(p.env.pool), &p.plan, provider)
	require.NoError(t, err)
	provider.Set(driver.seq.Label(asOf), PeriodInputs{Distributors: map[string]DistributorPrimitivesDTO{
		testUserUUID(1): {PersonalVolume: dec.MustParse("100"), Status: "active", HasOrderInPeriod: true},
	}})
	ranked, err := driver.EvaluatePeriod(ctx, resolved.Linked(), asOf)
	require.NoError(t, err)
	require.Contains(t, ranked.Ranks, testUserUUID(1))
}

// pay runs the period that holds asOf, and returns each "user amount" that it saved, by plan structure.
func (p *boardPayer) pay(t *testing.T, asOf time.Time) map[config.PlanStructureID][]string {
	t.Helper()
	ctx, set := context.Background(), p.structures(t)
	seq, err := period.NewSequence(p.plan.Period.Length, *p.plan.Period.StartDate)
	require.NoError(t, err)
	start, end := seq.Bounds(asOf)
	carry, err := PlanCarry(CarryInputs{Structures: set})
	require.NoError(t, err)
	runID, err := p.runs.CreateRun(ctx, seq.Label(asOf), RunInputs{PlanHash: p.hash, Structures: set, Carry: carry})
	require.NoError(t, err)
	_, err = p.engine.GetBoardPlan(ctx, boardStructure)
	require.True(t, isEngineCode(err, "STRUCTURE_NOT_FOUND"), "asked the engine that pays for the board plan, and got: %v", err)
	p.rank(t, asOf)
	for _, id := range []config.PlanStructureID{salesBoardID, bonusBoardID} {
		linked, ok := set.Resolved().Get(id)
		require.True(t, ok, "no saved structure for plan structure %s", id)
		cycles, err := p.env.writerAt(t, end).SavedCycles(ctx, linked.SavedID.String(), start, end)
		require.NoError(t, err)
		got, err := p.engine.CalculateBoardCommissions(ctx, set.Resolved(), id, CalculateBoardCommissionsRequest{CycleEvents: cycles})
		require.NoError(t, err)
		rows := make([]CommissionResultInput, len(got.Earnings))
		for i, e := range got.Earnings {
			rows[i], err = ResultFromBoardCycleEarning(e)
			require.NoError(t, err)
		}
		require.NoError(t, p.runs.SaveResults(ctx, runID, id, rows))
	}
	require.NoError(t, p.runs.CompleteRun(ctx, runID, nil))

	saved, err := p.runs.GetLiveResults(ctx, seq.Label(asOf))
	require.NoError(t, err)
	paid := map[config.PlanStructureID][]string{}
	for _, r := range saved {
		paid[r.PlanStructureID] = append(paid[r.PlanStructureID], r.EarnerID.String()+" "+r.DollarAmount.String())
	}
	for _, rows := range paid {
		slices.Sort(rows)
	}
	return paid
}

func TestSavedBoardRuns_TwoPlanStructuresOnOneSavedBoardEachPayTheirOwnRate(t *testing.T) {
	p := newBoardPayer(t)
	october := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	november := october.AddDate(0, 1, 0)
	requests := joining(1, 2, 3, 4, 5)
	times := []time.Time{october, october, november.Add(-time.Second), november, november}
	for i := range requests {
		requests[i].at = times[i].Unix()
	}
	p.env.run(t, requests...)
	cycles := countOf(t, p.env.store.(*PostgresBoardStore), `SELECT count(*) FROM board_cycles WHERE structure_id = $1`)
	require.Equal(t, 3, cycles, "cycles saved")
	open := countOf(t, p.env.store.(*PostgresBoardStore), `SELECT count(*) FROM boards JOIN board_cycles USING (structure_id, board_id)
		WHERE structure_id = $1 AND closed_version IS NULL`)
	require.Zero(t, open, "open boards that cycled")

	require.Equal(t, map[config.PlanStructureID][]string{
		salesBoardID: {testUserUUID(1) + " 500"},
		bonusBoardID: {testUserUUID(1) + " 300"},
	}, p.pay(t, october), "pay for October")
	require.Equal(t, map[config.PlanStructureID][]string{
		salesBoardID: {testUserUUID(2) + " 500", testUserUUID(3) + " 500"},
		bonusBoardID: {testUserUUID(2) + " 300", testUserUUID(3) + " 300"},
	}, p.pay(t, november), "pay for November")
}

func TestSavedBoardRuns_APersonWhoCyclesAgainIsPaidUpToThePeriodLimit(t *testing.T) {
	p := newBoardPayer(t)
	p.env.run(t, joining(1, 2, 3, 4, 5, 6, 7, 8, 9)...)

	one, two := testUserUUID(1), testUserUUID(2)
	three, four, five := testUserUUID(3), testUserUUID(4), testUserUUID(5)
	require.Equal(t, map[config.PlanStructureID][]string{
		salesBoardID: {one + " 500", one + " 500", two + " 500", two + " 500", three + " 500", four + " 500", five + " 500"},
		bonusBoardID: {one + " 0", one + " 300", two + " 0", two + " 300", three + " 300", four + " 300", five + " 300"},
	}, p.pay(t, writeTime))
}

func TestSavedBoardRuns_ACycleFromAnotherStructureIsRefused(t *testing.T) {
	ctx, p := context.Background(), newBoardPayer(t)
	p.env.run(t, joining(1, 2, 3)...)
	set := p.structures(t)
	cycles, err := p.env.writerAt(t, writeTime.Add(time.Second)).SavedCycles(ctx, boardStructure, writeTime, writeTime.Add(time.Second))
	require.NoError(t, err)
	require.Len(t, cycles, 1)
	foreign := cycles[0]
	foreign.StructureID = secondTree

	_, err = p.engine.CalculateBoardCommissions(ctx, set.Resolved(), salesBoardID,
		CalculateBoardCommissionsRequest{CycleEvents: append(cycles, foreign)})

	require.True(t, isEngineCode(err, "CYCLE_STRUCTURE_MISMATCH"), "%v", err)
	require.ErrorContains(t, err, "cycle_events[1] has structure_id '"+secondTree.String()+"'; the request's structure is '"+boardStructure+"'")
}
