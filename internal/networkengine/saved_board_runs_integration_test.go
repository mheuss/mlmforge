package networkengine

import (
	"context"
	"encoding/json"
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
	seq      *period.Sequence
	inputs   *MemoryPeriodInputProvider
	zones    *period.Zones
}

// newBoardPayer links both board structures of twoBoardsPlan to one saved board plan.
func newBoardPayer(t *testing.T) *boardPayer {
	t.Helper()
	return newBoardPayerFor(t, twoBoardsPlan(t))
}

// newBoardPayerFor links both board structures of raw to one saved board plan.
func newBoardPayerFor(t *testing.T, raw []byte) *boardPayer {
	t.Helper()
	ctx, env := context.Background(), newCreatedBoards(t, bottomBoards())
	links := NewPostgresStructureLinkStore(env.pool)
	p := &boardPayer{env: env, engine: env.engine(t), runs: NewPostgresCommissionRunStore(env.pool),
		resolver: NewStructureResolver(links), inputs: NewMemoryPeriodInputProvider()}
	p.planJSON, p.hash = hashPipelineOutput(t, identityPipeline(t), raw)
	require.NoError(t, yaml.Unmarshal(raw, &p.plan))
	seq, err := period.NewSequence(p.plan.Period.Length, *p.plan.Period.StartDate)
	require.NoError(t, err)
	p.seq = seq
	p.zones, err = period.NewZones([]period.ZoneChange{{Zone: "UTC"}})
	require.NoError(t, err)
	linker := NewStructureLinker(links, env.events)
	for _, s := range p.plan.Structures {
		saved := boardStructure
		if s.Type == "unilevel" {
			saved = writerTree
			require.NoError(t, p.engine.CreateTree(ctx, writerTree, treeTypeUnilevel))
		}
		_, err := linker.Link(ctx, LinkRequest{PlanID: s.ID, PlanType: s.Type, SavedID: uuid.MustParse(saved), Actor: testActor, Reason: "launch"})
		require.NoError(t, err)
	}
	return p
}

// activeMember has 100 personal volume, active status and an order in the period.
var activeMember = DistributorPrimitivesDTO{PersonalVolume: dec.MustParse("100"), Status: "active", HasOrderInPeriod: true}

// member records one person's facts for the period that holds asOf.
func (p *boardPayer) member(t *testing.T, asOf time.Time, person int, facts DistributorPrimitivesDTO) {
	t.Helper()
	label := p.seq.Label(p.zones.DateOf(asOf))
	in, err := p.inputs.InputsFor(context.Background(), label)
	require.NoError(t, err)
	if in.Distributors == nil {
		in.Distributors = map[string]DistributorPrimitivesDTO{}
	}
	in.Distributors[testUserUUID(person)] = facts
	p.inputs.Set(label, in)
}

// active records each person as activeMember for the period that holds asOf.
func (p *boardPayer) active(t *testing.T, asOf time.Time, people ...int) {
	t.Helper()
	for _, person := range people {
		p.member(t, asOf, person, activeMember)
	}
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

// rank evaluates the ranks of the period that holds asOf.
func (p *boardPayer) rank(t *testing.T, asOf time.Time) {
	t.Helper()
	ctx := context.Background()
	resolved, err := p.resolver.Resolve(ctx, &p.plan)
	require.NoError(t, err)
	linked, ok := resolved.Linked().Get(salesBoardID)
	require.True(t, ok)
	require.Equal(t, uuid.MustParse(boardStructure), linked.SavedID)
	driver, err := NewRankDriver(p.engine, NewPostgresQualificationHistoryStore(p.env.pool), &p.plan, p.inputs)
	require.NoError(t, err)
	ranked, err := driver.EvaluatePeriod(ctx, resolved.Linked(), p.zones.DateOf(asOf))
	require.NoError(t, err)
	require.Contains(t, ranked.Ranks, testUserUUID(1))
}

// pay runs the period that holds asOf, and returns each "user amount" that it saved, by plan structure.
func (p *boardPayer) pay(t *testing.T, asOf time.Time) map[config.PlanStructureID][]string {
	t.Helper()
	ctx, set := context.Background(), p.structures(t)
	start, end := p.seq.Bounds(p.zones.DateOf(asOf), p.zones)
	carry, err := PlanCarry(CarryInputs{Structures: set})
	require.NoError(t, err)
	runID, err := p.runs.CreateRun(ctx, p.seq.Label(p.zones.DateOf(asOf)), RunInputs{PlanHash: p.hash, Structures: set, Carry: carry})
	require.NoError(t, err)
	_, err = p.engine.GetBoardPlan(ctx, boardStructure)
	require.True(t, isEngineCode(err, "STRUCTURE_NOT_FOUND"), "asked the engine that pays for the board plan, and got: %v", err)
	p.rank(t, asOf)
	for _, id := range []config.PlanStructureID{salesBoardID, bonusBoardID} {
		linked, ok := set.Resolved().Get(id)
		require.True(t, ok, "no saved structure for plan structure %s", id)
		cycles, err := p.env.writerAt(t, end).SavedCycles(ctx, linked.SavedID.String(), start, end)
		require.NoError(t, err)
		inputs, err := p.inputs.InputsFor(ctx, p.seq.Label(p.zones.DateOf(asOf)))
		require.NoError(t, err)
		got, err := p.engine.CalculateBoardCommissions(ctx, set.Resolved(), id,
			CalculateBoardCommissionsRequest{CycleEvents: cycles, Distributors: inputs.Distributors})
		require.NoError(t, err)
		rows := make([]CommissionResultInput, len(got.Earnings))
		for i, e := range got.Earnings {
			rows[i], err = ResultFromBoardCycleEarning(e)
			require.NoError(t, err)
		}
		require.NoError(t, p.runs.SaveResults(ctx, runID, id, rows))
	}
	require.NoError(t, p.runs.CompleteRun(ctx, runID, nil))

	saved, err := p.runs.GetLiveResults(ctx, p.seq.Label(p.zones.DateOf(asOf)))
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

	p.active(t, october, 1, 2, 3, 4, 5)
	p.active(t, november, 1, 2, 3, 4, 5)
	require.Equal(t, map[config.PlanStructureID][]string{
		salesBoardID: {testUserUUID(1) + " 500"},
		bonusBoardID: {testUserUUID(1) + " 300"},
	}, p.pay(t, october), "pay for October")
	require.Equal(t, map[config.PlanStructureID][]string{
		salesBoardID: {testUserUUID(2) + " 500", testUserUUID(3) + " 500"},
		bonusBoardID: {testUserUUID(2) + " 300", testUserUUID(3) + " 300"},
	}, p.pay(t, november), "pay for November")
}

func TestSavedBoardRuns_ACycleOnTheLastEveningOfADenverMonthIsPaidInThatMonth(t *testing.T) {
	p := newBoardPayer(t)
	denver, err := period.NewZones([]period.ZoneChange{{Zone: "America/Denver"}})
	require.NoError(t, err)
	p.zones = denver
	// October ends in Denver at 06:00 UTC on November 1.
	evening := time.Date(2026, 11, 1, 2, 0, 0, 0, time.UTC)
	midnight := time.Date(2026, 11, 1, 6, 0, 0, 0, time.UTC)
	requests := joining(1, 2, 3, 4, 5)
	times := []time.Time{evening, evening, midnight.Add(-time.Second), midnight, midnight}
	for i := range requests {
		requests[i].at = times[i].Unix()
	}
	p.env.run(t, requests...)
	p.active(t, evening, 1, 2, 3, 4, 5)
	p.active(t, midnight, 1, 2, 3, 4, 5)

	require.Equal(t, map[config.PlanStructureID][]string{
		salesBoardID: {testUserUUID(1) + " 500"},
		bonusBoardID: {testUserUUID(1) + " 300"},
	}, p.pay(t, evening), "pay for October")
	require.Equal(t, map[config.PlanStructureID][]string{
		salesBoardID: {testUserUUID(2) + " 500", testUserUUID(3) + " 500"},
		bonusBoardID: {testUserUUID(2) + " 300", testUserUUID(3) + " 300"},
	}, p.pay(t, midnight), "pay for November")
	ranks := NewPostgresQualificationHistoryStore(p.env.pool)
	for _, periodID := range []string{"2026-10", "2026-11"} {
		saved, err := p.runs.GetLiveResults(context.Background(), periodID)
		require.NoError(t, err)
		require.NotEmpty(t, saved, "pay saved for %s", periodID)
		ranked, err := ranks.GetByPeriod(context.Background(), periodID)
		require.NoError(t, err)
		require.NotEmpty(t, ranked, "ranks saved for %s", periodID)
	}
}

func TestSavedBoardRuns_APersonWhoCyclesAgainIsPaidUpToThePeriodLimit(t *testing.T) {
	p := newBoardPayer(t)
	p.env.run(t, joining(1, 2, 3, 4, 5, 6, 7, 8, 9)...)
	p.active(t, writeTime, 1, 2, 3, 4, 5, 6, 7, 8, 9)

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
		CalculateBoardCommissionsRequest{CycleEvents: append(cycles, foreign),
			Distributors: map[string]DistributorPrimitivesDTO{testUserUUID(1): activeMember}})

	require.True(t, isEngineCode(err, "CYCLE_STRUCTURE_MISMATCH"), "%v", err)
	require.ErrorContains(t, err, "cycle_events[1] has structure_id '"+secondTree.String()+"'; the request's structure is '"+boardStructure+"'")
}

// orderRequiredPlan is twoBoardsPlan with an order required in the period.
func orderRequiredPlan(t *testing.T) []byte {
	t.Helper()
	return []byte(replacedOnce(t, string(twoBoardsPlan(t)), "require_order_in_period: false", "require_order_in_period: true"))
}

// failedRules reads back each earner's saved failed rules for the period that holds asOf, by plan structure.
func (p *boardPayer) failedRules(t *testing.T, asOf time.Time) map[config.PlanStructureID]map[string][]EligibilityRule {
	t.Helper()
	saved, err := p.runs.GetLiveResults(context.Background(), p.seq.Label(p.zones.DateOf(asOf)))
	require.NoError(t, err)
	out := map[config.PlanStructureID]map[string][]EligibilityRule{}
	for _, r := range saved {
		var detail struct {
			V     int                `json:"v"`
			Rules *[]EligibilityRule `json:"failed_eligibility_rules"`
		}
		require.NoError(t, json.Unmarshal(r.Detail, &detail))
		require.Equal(t, 4, detail.V)
		require.NotNil(t, detail.Rules, "the detail for %s has no failed_eligibility_rules", r.EarnerID)
		if out[r.PlanStructureID] == nil {
			out[r.PlanStructureID] = map[string][]EligibilityRule{}
		}
		out[r.PlanStructureID][r.EarnerID.String()] = *detail.Rules
	}
	return out
}

func TestSavedBoardRuns_AMemberWhoFailsEligibilityIsPaidNothingAndTheBoardStillSplits(t *testing.T) {
	p := newBoardPayerFor(t, orderRequiredPlan(t))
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

	// Persons 1 and 2 ordered in October and not in November. Person 1 cycles in
	// October and person 2 in November, so each run must read its own period.
	noOrder := DistributorPrimitivesDTO{PersonalVolume: dec.MustParse("100"), Status: "active"}
	p.active(t, october, 1, 2, 3, 4, 5)
	p.active(t, november, 3, 4, 5)
	p.member(t, november, 1, noOrder)
	p.member(t, november, 2, noOrder)

	// Every join and cycle happened in p.env.run above, so nothing writes to
	// the boards between this read and the one after the November pay.
	boardsBeforePay := p.env.savedRows(t)

	one, two, three := testUserUUID(1), testUserUUID(2), testUserUUID(3)
	require.Equal(t, map[config.PlanStructureID][]string{
		salesBoardID: {one + " 500"},
		bonusBoardID: {one + " 300"},
	}, p.pay(t, october), "pay for October")
	require.Equal(t, map[config.PlanStructureID][]string{
		salesBoardID: {two + " 0", three + " 500"},
		bonusBoardID: {two + " 0", three + " 300"},
	}, p.pay(t, november), "pay for November")

	byEarner := map[string][]EligibilityRule{two: {EligibilityRequireOrderInPeriod}, three: {}}
	require.Equal(t, map[config.PlanStructureID]map[string][]EligibilityRule{
		salesBoardID: byEarner, bonusBoardID: byEarner,
	}, p.failedRules(t, november), "failed rules saved for November")

	// Pay touches no board. Every board, seat, member and cycle row, child
	// boards included, is as it was before the ineligible member was paid 0.
	require.Equal(t, boardsBeforePay, p.env.savedRows(t), "saved board rows after pay")
}
