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
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// linePayer runs commission periods on a saved unilevel tree and a saved
// streamline, through Postgres and a real worker.
type linePayer struct {
	engine   *EngineClient
	runs     *PostgresCommissionRunStore
	ranks    *PostgresQualificationHistoryStore
	resolver *StructureResolver
	tree     uuid.UUID
	line     uuid.UUID
}

func newLinePayer(t *testing.T) *linePayer {
	t.Helper()
	ctx := context.Background()
	env := newCreatedStreamline(t, StreamlineSettings{AssignmentMode: config.AssignmentModeSponsorStream, FreezeOnDemotion: config.FreezeOnDemotionFreezeOwner})
	env.run(t, streamJoin(1, 0, 10), streamJoin(2, 1, 20), streamJoin(3, 2, 30), streamJoin(4, 3, 40))
	it := env.writerIntegration
	links := NewPostgresStructureLinkStore(it.pool)
	p := &linePayer{engine: it.engine(t), runs: NewPostgresCommissionRunStore(it.pool), ranks: NewPostgresQualificationHistoryStore(it.pool),
		resolver: NewStructureResolver(links), tree: uuid.MustParse(testTreeUUID(774)), line: uuid.MustParse(historyStructure)}
	it.addUnilevelRoot(t, p.tree.String(), testUserUUID(1))
	for person := 2; person <= 4; person++ {
		sponsor := testUserUUID(person - 1)
		placed, err := it.writer(t).Place(ctx, PlaceRequest{Actor: testActor, Reason: testReason, TreeID: p.tree.String(), UserID: testUserUUID(person),
			ParentID: sponsor, SponsorID: sponsor, EnrolledAt: writeTime.Add(time.Duration(person) * time.Hour)})
		require.NoError(t, err)
		require.NoError(t, placed.ProjectionErr)
	}
	_, err := NewTreeWriter(it.events, it.store, it.snapshots, p.engine, NewPostgresTreeLocker(it.dsn)).Load(ctx, LoadRequest{TreeID: p.tree.String(), TreeType: treeTypeUnilevel})
	require.NoError(t, err)
	_, err = NewStreamlineWriter(env.eventStore, env.store, env.snapshots, p.engine, env.locker).Load(ctx, p.line.String())
	require.NoError(t, err)
	linker := NewStructureLinker(links, it.events)
	for _, link := range []LinkRequest{{PlanID: firstPlanID, PlanType: "unilevel", SavedID: p.tree}, {PlanID: secondPlanID, PlanType: "streamline", SavedID: p.line}} {
		link.Actor, link.Reason = testActor, "launch"
		_, err := linker.Link(ctx, link)
		require.NoError(t, err)
	}
	return p
}

// pay runs the period that holds asOf. It returns the run, and each "user
// amount" that the run saved, by plan structure.
func (p *linePayer) pay(t *testing.T, planYAML string, asOf period.Date) (uuid.UUID, map[config.PlanStructureID][]string) {
	t.Helper()
	ctx := context.Background()
	engineJSON, hash := hashPipelineOutput(t, identityPipeline(t), []byte(planYAML))
	var plan config.CompensationPlan
	require.NoError(t, yaml.Unmarshal([]byte(planYAML), &plan))
	require.NoError(t, p.engine.LoadPlan(ctx, engineJSON))
	resolved, err := p.resolver.Resolve(ctx, &plan)
	require.NoError(t, err)
	set, err := resolved.ForRun()
	require.NoError(t, err)

	volume := []VolumeSourceDTO{{SourceID: testUserUUID(2), CVAmount: dec.MustParse("1000")}, {SourceID: testUserUUID(4), CVAmount: dec.MustParse("1000")}}
	inputs := PeriodInputs{Distributors: map[string]DistributorPrimitivesDTO{}, VolumeSources: volume}
	for person, personal := range map[int]string{1: "100", 2: "60", 3: "60", 4: "60"} {
		inputs.Distributors[testUserUUID(person)] = DistributorPrimitivesDTO{PersonalVolume: dec.MustParse(personal), Status: "active", HasOrderInPeriod: true}
	}
	provider := NewMemoryPeriodInputProvider()
	driver, err := NewRankDriver(p.engine, p.ranks, &plan, provider)
	require.NoError(t, err)
	periodID := driver.seq.Label(asOf)
	provider.Set(periodID, inputs)
	ranked, err := driver.EvaluatePeriod(ctx, resolved.Linked(), asOf)
	require.NoError(t, err)
	snapshots := map[string]DistributorSnapshotDTO{}
	for user, d := range inputs.Distributors {
		snapshots[user] = DistributorSnapshotDTO{Rank: ranked.Ranks[user].Rank, PersonalVolume: d.PersonalVolume, Status: d.Status, HasOrderInPeriod: d.HasOrderInPeriod}
	}

	carry, err := PlanCarry(CarryInputs{Structures: set})
	require.NoError(t, err)
	runID, err := p.runs.CreateRun(ctx, periodID, RunInputs{PlanHash: hash, Structures: set, Carry: carry})
	require.NoError(t, err)
	onTree, err := p.engine.CalculateUnilevel(ctx, set.Resolved(), firstPlanID, CalculateUnilevelRequest{Snapshots: snapshots, Volume: volume})
	require.NoError(t, err)
	onLine, err := p.engine.CalculateStreamline(ctx, set.Resolved(), secondPlanID, CalculateStreamlineRequest{Snapshots: snapshots, Volume: volume})
	require.NoError(t, err)
	for id, got := range map[config.PlanStructureID]CommissionCalculationResultDTO{firstPlanID: onTree, secondPlanID: onLine} {
		rows := make([]CommissionResultInput, len(got.Earnings))
		for i, e := range got.Earnings {
			rows[i], err = ResultFromCommissionEarning(e)
			require.NoError(t, err)
		}
		require.NoError(t, p.runs.SaveResults(ctx, runID, id, rows))
	}
	require.NoError(t, p.runs.CompleteRun(ctx, runID, nil))

	saved, err := p.runs.GetLiveResults(ctx, periodID)
	require.NoError(t, err)
	paid := map[config.PlanStructureID][]string{}
	for _, r := range saved {
		paid[r.PlanStructureID] = append(paid[r.PlanStructureID], r.EarnerID.String()+" "+r.DollarAmount.String())
	}
	for _, rows := range paid {
		slices.Sort(rows)
	}
	return runID, paid
}

func TestSavedStreamlineRuns_ARenameKeepsThePay(t *testing.T) {
	ctx := context.Background()
	fixture, err := os.ReadFile(filepath.Join("..", "config", "testdata", "valid", "streamline-plan.yaml"))
	require.NoError(t, err)
	p := newLinePayer(t)
	one, two, three := testUserUUID(1), testUserUUID(2), testUserUUID(3)
	want := map[config.PlanStructureID][]string{
		firstPlanID:  {one + " 28", two + " 12", three + " 20"},
		secondPlanID: {one + " 100", one + " 50", two + " 70", three + " 100"},
	}

	first, before := p.pay(t, string(fixture), dateOf(t, firstWeek))
	run, after := p.pay(t, replacedOnce(t, string(fixture), "StreamlineTree", "Fast line"), dateOf(t, "2026-02-01"))

	assert.Equal(t, want, before, "pay before the rename")
	assert.Equal(t, want, after, "pay after the rename")
	recorded, err := p.runs.GetRunStructures(ctx, run)
	require.NoError(t, err)
	assert.Equal(t, []RunStructure{
		{ResolvedStructure: ResolvedStructure{PlanID: firstPlanID, Name: "PrimaryUnilevel", SavedID: p.tree, SavedKind: SavedUnilevelTree}},
		{ResolvedStructure: ResolvedStructure{PlanID: secondPlanID, Name: "Fast line", SavedID: p.line, SavedKind: SavedStreamline}},
	}, recorded)
	moves, err := p.runs.NameMoves(ctx, run)
	require.NoError(t, err)
	assert.Equal(t, NameComparison{ComparedWith: &first}, moves)
}
