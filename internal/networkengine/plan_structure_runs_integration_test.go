package networkengine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/config"
	"github.com/mlmforge/mlmforge/internal/dec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func identityPipeline(t *testing.T) *config.Pipeline {
	t.Helper()
	p, err := config.NewPipeline(filepath.Join("..", "..", "schemas", "compensation-plan.schema.json"))
	require.NoError(t, err)
	return p
}

// twoPairsPlan returns a plan with two binary structures, "Pairs" and "Capped
// pairs". edits are pairs of old and new text.
func twoPairsPlan(t *testing.T, edits ...string) []byte {
	t.Helper()
	fixture, err := os.ReadFile(filepath.Join("..", "config", "testdata", "valid", "binary-plan.yaml"))
	require.NoError(t, err)
	text := strings.ReplaceAll(string(fixture), "BinaryTree", "Pairs")
	text = replacedOnce(t, text, "\nbonuses:\n", `
  - name: Capped pairs
    id: `+string(secondPlanID)+`
    type: binary
    commission:
      mode: pairing
      pairing:
        percent: 0.05
        calculation: weaker_leg
        volume_after_payout: carry_forward
        carry_forward_cap: 100.00

bonuses:
`)
	text = replacedOnce(t, text, "\nplacement:\n", `
placement:
  holding_tank:
    enabled: true
    expiration_days: 3
    allow_sponsor_change: false
    applicable_structures: [Pairs]
`)
	text = replacedOnce(t, text, "group_volume: 1000\n", "group_volume: 100\n")
	for i := 0; i < len(edits); i += 2 {
		require.Contains(t, text, edits[i])
		text = strings.ReplaceAll(text, edits[i], edits[i+1])
	}
	return []byte(text)
}

func replacedOnce(t *testing.T, text, old, replacement string) string {
	t.Helper()
	require.Equal(t, 1, strings.Count(text, old), "%q", old)
	return strings.Replace(text, old, replacement, 1)
}

// payer runs commission periods on one binary tree, through Postgres and a real
// worker. The tree has a root with a child on each side.
type payer struct {
	it                *writerIntegration
	engine            *EngineClient
	runs              *PostgresCommissionRunStore
	ranks             *PostgresQualificationHistoryStore
	resolver          *StructureResolver
	linker            *StructureLinker
	tree              uuid.UUID
	root, left, right string
}

func newPayer(t *testing.T) *payer {
	t.Helper()
	it := newWriterIntegration(t)
	ctx, engine, links := context.Background(), it.engine(t), NewPostgresStructureLinkStore(it.pool)
	p := &payer{it: it, engine: engine, runs: NewPostgresCommissionRunStore(it.pool), ranks: NewPostgresQualificationHistoryStore(it.pool),
		resolver: NewStructureResolver(links), linker: NewStructureLinker(links, it.events),
		tree: uuid.MustParse(testTreeUUID(774)), root: testUserUUID(1), left: testUserUUID(2), right: testUserUUID(3)}
	added, err := it.writer(t).AddRoot(ctx, AddRootRequest{Actor: testActor, Reason: testReason, TreeID: p.tree.String(),
		UserID: p.root, SponsorID: p.root, TreeType: treeTypeBinary, EnrolledAt: writeTime})
	require.NoError(t, err)
	require.NoError(t, added.ProjectionErr)
	for side, user := range []string{p.left, p.right} {
		placed, err := it.writer(t).Place(ctx, PlaceRequest{Actor: testActor, Reason: testReason, TreeID: p.tree.String(), UserID: user,
			ParentID: p.root, SponsorID: p.root, Position: &side, EnrolledAt: writeTime.Add(time.Duration(side+1) * time.Hour)})
		require.NoError(t, err)
		require.NoError(t, placed.ProjectionErr)
	}
	_, err = NewTreeWriter(it.events, it.store, it.snapshots, engine, NewPostgresTreeLocker(it.dsn)).Load(ctx, LoadRequest{TreeID: p.tree.String(), TreeType: treeTypeBinary})
	require.NoError(t, err)
	p.link(t, firstPlanID)
	p.link(t, secondPlanID)
	return p
}

func (p *payer) link(t *testing.T, id config.PlanStructureID) {
	t.Helper()
	_, err := p.linker.Link(context.Background(), LinkRequest{PlanID: id, SavedID: p.tree, Actor: testActor, Reason: "launch"})
	require.NoError(t, err)
}

// paidPeriod is what one period paid and carried, by plan structure.
type paidPeriod struct {
	Run     uuid.UUID
	Pay     map[config.PlanStructureID]string
	Carried map[config.PlanStructureID]LegVolumesDTO // at the root
	Ranks   map[string]string                        // by user
}

// pay runs the period that holds asOf. from is the run whose carried volume it
// starts with, or all zeros.
func (p *payer) pay(t *testing.T, planYAML []byte, asOf time.Time, from uuid.UUID, choices map[config.PlanStructureID]CarryChoice, leftCV, rightCV string) (paidPeriod, error) {
	t.Helper()
	ctx := context.Background()
	engineJSON, hash := hashPipelineOutput(t, identityPipeline(t), planYAML)
	var plan config.CompensationPlan
	require.NoError(t, yaml.Unmarshal(planYAML, &plan))
	require.NoError(t, p.engine.LoadPlan(ctx, engineJSON))
	resolved, err := p.resolver.Resolve(ctx, &plan)
	require.NoError(t, err)
	set, err := resolved.ForRun()
	if err != nil {
		return paidPeriod{}, err
	}
	var carried []CarriedVolume
	if from != uuid.Nil {
		earlier, err := p.runs.GetRun(ctx, from)
		require.NoError(t, err)
		carried, err = ParseCarryForward(earlier.CarryForward)
		require.NoError(t, err)
	}
	carry, err := PlanCarry(CarryInputs{Carried: carried, Structures: set, Choices: choices})
	if err != nil {
		return paidPeriod{}, err
	}

	volume := []VolumeSourceDTO{{SourceID: p.left, CVAmount: dec.MustParse(leftCV)}, {SourceID: p.right, CVAmount: dec.MustParse(rightCV)}}
	inputs := PeriodInputs{Distributors: map[string]DistributorPrimitivesDTO{}, VolumeSources: volume}
	snapshots := map[string]DistributorSnapshotDTO{}
	for _, user := range []string{p.root, p.left, p.right} {
		inputs.Distributors[user] = DistributorPrimitivesDTO{PersonalVolume: dec.MustParse("100"), Status: "active", HasOrderInPeriod: true, ActiveProducts: []string{}}
		snapshots[user] = DistributorSnapshotDTO{Rank: "Member", PersonalVolume: dec.MustParse("100"), Status: "active", HasOrderInPeriod: true}
	}
	period := asOf.Format("2006-01-02")
	runID, err := p.runs.CreateRun(ctx, period, RunInputs{PlanHash: hash, Structures: set, Carry: carry})
	require.NoError(t, err)
	var carriedOut []CarriedVolume
	for _, s := range plan.Structures {
		got, err := p.engine.CalculateBinaryPairing(ctx, set.Resolved(), s.ID, CalculateBinaryPairingRequest{
			Snapshots: snapshots, Volume: volume, CarryForward: carry.Use(s.ID)})
		require.NoError(t, err)
		rows := make([]CommissionResultInput, len(got.Earnings))
		for i, e := range got.Earnings {
			rows[i], err = ResultFromBinaryEarning(e)
			require.NoError(t, err)
		}
		require.NoError(t, p.runs.SaveResults(ctx, runID, s.ID, rows))
		carriedOut = append(carriedOut, CarriedVolume{PlanStructureID: s.ID, Name: s.Name, SavedStructureID: p.tree, Legs: got.CarryForward})
	}
	carryForward, err := CarryForwardFrom(carriedOut)
	require.NoError(t, err)
	require.NoError(t, p.runs.CompleteRun(ctx, runID, carryForward))

	provider := NewMemoryPeriodInputProvider()
	driver, err := NewRankDriver(p.engine, p.ranks, &plan, provider)
	require.NoError(t, err)
	rankPeriod := driver.seq.Label(asOf)
	provider.Set(rankPeriod, inputs)
	_, err = driver.EvaluatePeriod(ctx, resolved.Linked(), asOf)
	require.NoError(t, err)

	return p.read(t, runID, rankPeriod), nil
}

// read returns what the stores hold for a run and a rank period.
func (p *payer) read(t *testing.T, runID uuid.UUID, rankPeriod string) paidPeriod {
	t.Helper()
	ctx := context.Background()
	out := paidPeriod{Run: runID, Pay: map[config.PlanStructureID]string{}, Carried: map[config.PlanStructureID]LegVolumesDTO{}, Ranks: map[string]string{}}
	rows, err := p.runs.GetResults(ctx, runID)
	require.NoError(t, err)
	for _, r := range rows {
		require.Equal(t, p.root, r.EarnerID.String(), "earner")
		require.NotContains(t, out.Pay, r.PlanStructureID, "two rows for one plan structure")
		out.Pay[r.PlanStructureID] = r.DollarAmount.String()
	}
	run, err := p.runs.GetRun(ctx, runID)
	require.NoError(t, err)
	carried, err := ParseCarryForward(run.CarryForward)
	require.NoError(t, err)
	for _, c := range carried {
		out.Carried[c.PlanStructureID] = c.Legs[p.root]
	}
	ranked, err := p.ranks.GetByPeriod(ctx, rankPeriod)
	require.NoError(t, err)
	for _, r := range ranked {
		require.NotNil(t, r.Rank)
		out.Ranks[r.UserID.String()] = *r.Rank
	}
	return out
}

var (
	firstWeek  = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	secondWeek = firstWeek.AddDate(0, 0, 7)
)

func TestPlanStructureRuns_ARenameKeepsPayVolumeAndRanks(t *testing.T) {
	leg := func(left, right string) LegVolumesDTO {
		return LegVolumesDTO{Left: dec.MustParse(left), Right: dec.MustParse(right)}
	}
	second := func(t *testing.T, name string, edits ...string) paidPeriod {
		p := newPayer(t)
		first, err := p.pay(t, twoPairsPlan(t), firstWeek, uuid.Nil, nil, "500", "200")
		require.NoError(t, err)
		require.Equal(t, map[config.PlanStructureID]string{firstPlanID: "20", secondPlanID: "10"}, first.Pay)
		require.Equal(t, map[config.PlanStructureID]LegVolumesDTO{firstPlanID: leg("300", "0"), secondPlanID: leg("100", "0")}, first.Carried)
		// Only the left side has volume to carry, so the pay for right-side
		// volume can come from carried volume alone.
		got, err := p.pay(t, twoPairsPlan(t, edits...), secondWeek, first.Run, nil, "0", "300")
		require.NoError(t, err)
		moves, err := p.runs.NameMoves(context.Background(), got.Run)
		require.NoError(t, err)
		assert.Empty(t, moves)
		recorded, err := p.runs.GetRunStructures(context.Background(), got.Run)
		require.NoError(t, err)
		require.Len(t, recorded, 2)
		assert.Equal(t, []string{name, "Capped pairs"}, []string{recorded[0].Name, recorded[1].Name})
		got.Run = uuid.Nil
		return got
	}

	same := second(t, "Pairs")

	assert.Equal(t, map[config.PlanStructureID]string{firstPlanID: "30", secondPlanID: "5"}, same.Pay, "week 2 pay by plan structure")
	assert.Equal(t, map[config.PlanStructureID]LegVolumesDTO{firstPlanID: leg("0", "0"), secondPlanID: leg("0", "100")}, same.Carried, "week 2 carried volume by plan structure")
	assert.Equal(t, "Silver", same.Ranks[testUserUUID(1)])
	assert.Len(t, same.Ranks, 3)
	assert.Equal(t, same, second(t, "Power legs", "Pairs", "Power legs"), "week 2 without a rename and with one")
	newRate := second(t, "Power legs", "Pairs", "Power legs", "percent: 0.10", "percent: 0.20")
	assert.Equal(t, map[config.PlanStructureID]string{firstPlanID: "60", secondPlanID: "5"}, newRate.Pay, "week 2 pay with a new name and a new rate")
}

func TestPlanStructureRuns_ANewStructureWithAnOldNameInheritsNothing(t *testing.T) {
	const newID config.PlanStructureID = "5a000000-0000-4000-8000-000000000099"
	ctx := context.Background()
	p := newPayer(t)
	first, err := p.pay(t, twoPairsPlan(t), firstWeek, uuid.Nil, nil, "500", "200")
	require.NoError(t, err)
	plan := twoPairsPlan(t, string(firstPlanID), string(newID))

	_, err = p.pay(t, plan, secondWeek, first.Run, nil, "0", "300")

	var unresolved *UnresolvedStructuresError
	require.ErrorAs(t, err, &unresolved)
	assert.ErrorContains(t, err, string(newID))
	p.link(t, newID)
	_, err = p.pay(t, plan, secondWeek, first.Run, nil, "0", "300")
	var needed *CarryChoiceNeededError
	require.ErrorAs(t, err, &needed)
	assert.Equal(t, []UndecidedCarry{{PlanID: firstPlanID, Name: "Pairs", CarriedOn: p.tree, Positions: 1, Allowed: []CarryChoice{CarryDrop}}}, needed.Undecided)

	got, err := p.pay(t, plan, secondWeek, first.Run, map[config.PlanStructureID]CarryChoice{firstPlanID: CarryDrop}, "0", "300")

	require.NoError(t, err)
	assert.Equal(t, "0", payOr(got, newID, "0"), "pay of the new structure")
	assert.Equal(t, LegVolumesDTO{Left: dec.MustParse("0"), Right: dec.MustParse("300")}, got.Carried[newID], "carried volume of the new structure")
	assert.Equal(t, "5", got.Pay[secondPlanID])
	recorded, err := p.runs.GetRunStructures(ctx, got.Run)
	require.NoError(t, err)
	require.Len(t, recorded, 3)
	assert.True(t, recorded[0].Removed())
	assert.Equal(t, CarryDrop, recorded[0].Carry.Choice)
	moves, err := p.runs.NameMoves(ctx, got.Run)
	require.NoError(t, err)
	assert.Equal(t, []NameMove{{Name: "Pairs", RunID: first.Run, Before: firstPlanID, Now: newID}}, moves)
}

func payOr(p paidPeriod, id config.PlanStructureID, none string) string {
	if amount, ok := p.Pay[id]; ok {
		return amount
	}
	return none
}

func TestPlanStructureRuns_ARenameThatLeavesAnOldNameIsRefused(t *testing.T) {
	for name, tc := range map[string]struct{ renamed, forgotten, path string }{
		"in a rank": {"- structure: Power legs\n          personal_volume: 200", "- structure: Pairs\n          personal_volume: 200",
			"/ranks/2/qualification/structures/0/structure"},
		"in the holding tank": {"applicable_structures: [Power legs]", "applicable_structures: [Pairs]",
			"/placement/holding_tank/applicable_structures"},
	} {
		t.Run(name, func(t *testing.T) {
			engineJSON, problems, err := identityPipeline(t).LoadAndValidate(twoPairsPlan(t, "Pairs", "Power legs", tc.renamed, tc.forgotten))

			require.NoError(t, err)
			assert.Empty(t, engineJSON)
			require.Len(t, problems, 1)
			assert.Equal(t, tc.path, problems[0].Path)
			assert.Equal(t, "undefined_reference", problems[0].Code)
			assert.Contains(t, problems[0].Message, "Pairs")
		})
	}
}
