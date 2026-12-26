package networkengine

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// planIDOf derives a plan structure ID from a name.
func planIDOf(name string) config.PlanStructureID {
	return config.PlanStructureID(uuid.NewSHA1(uuid.NameSpaceOID, []byte(name)).String())
}

// runWith is a run of the plan with three structures: primary, unilevel and
// binary.
func runWith(planHash string) RunInputs {
	set, err := NewResolvedStructures(
		ResolvedStructure{PlanID: planIDOf("primary"), Name: "primary", SavedID: firstTree, SavedKind: SavedUnilevelTree},
		ResolvedStructure{PlanID: planIDOf("unilevel"), Name: "unilevel", SavedID: firstTree, SavedKind: SavedUnilevelTree},
		pairsOn(planIDOf("binary"), "binary", secondTree),
	)
	if err != nil {
		panic(err)
	}
	return runOf(planHash, RunSet{forRun: set})
}

// carriedByRunWith is a carry-forward that a run of runWith can complete with.
func carriedByRunWith(t *testing.T) json.RawMessage {
	t.Helper()
	c := carriedOn(secondTree)
	c.PlanStructureID, c.Name = planIDOf("binary"), "binary"
	raw, err := CarryForwardFrom([]CarriedVolume{c})
	require.NoError(t, err)
	return raw
}

// runOf is a run of the plan on set, with nothing carried.
func runOf(planHash string, set RunSet) RunInputs {
	carry, err := PlanCarry(CarryInputs{Structures: set})
	if err != nil {
		panic(err)
	}
	return RunInputs{PlanHash: planHash, Structures: set, Carry: carry}
}

func TestRunStructureRows_RefusesInputsItCannotRecord(t *testing.T) {
	good := pairsOn(firstPlanID, "Pairs", firstTree)
	named := func(id config.PlanStructureID, name string) RunInputs {
		return runOf(validHash, runOn(t, pairsOn(id, name, firstTree)))
	}
	forOther := runOf(validHash, runOn(t, good))
	forOther.Structures = runOn(t, pairsOn(firstPlanID, "Pairs", secondTree))
	for want, in := range map[string]RunInputs{
		"the set of structures is empty":                                                           runOf(validHash, RunSet{}),
		"the carry plan is empty, want one from PlanCarry":                                         {PlanHash: validHash, Structures: runOn(t, good)},
		"the carry plan was made for a different set of structures":                                forOther,
		`structure "Pairs": plan structure ID "pairs" is not a lowercase`:                          named("pairs", "Pairs"),
		"the name of plan structure " + string(firstPlanID) + " is empty":                          named(firstPlanID, ""),
		"the name of plan structure " + string(firstPlanID) + `, "a\x00b", hol`:                    named(firstPlanID, "a\x00b"),
		"the name of plan structure " + string(firstPlanID) + ", \"Pairs\uFFFD\", contains U+FFFD": named(firstPlanID, "Pairs\uFFFD"),
	} {
		t.Run(want, func(t *testing.T) {
			rows, err := runStructureRows(in)

			require.ErrorContains(t, err, "commission run: "+want)
			assert.Nil(t, rows)
		})
	}
}

// dropsAndKeeps is a run that keeps volume for firstPlanID, on a new saved
// structure, and drops the volume of secondPlanID, which its plan does not have.
func dropsAndKeeps(t *testing.T) RunInputs {
	t.Helper()
	removed := carriedOn(firstTree)
	removed.PlanStructureID, removed.Name = secondPlanID, "Old pairs"
	set := runOn(t, pairsOn(firstPlanID, "Pairs", secondTree))
	carry, err := PlanCarry(CarryInputs{
		Carried:    []CarriedVolume{removed, carriedOn(firstTree)},
		Structures: set,
		Choices:    map[config.PlanStructureID]CarryChoice{firstPlanID: CarryKeep, secondPlanID: CarryDrop},
		Held:       map[uuid.UUID][]string{secondTree: {firstPosition}},
	})
	require.NoError(t, err)
	return RunInputs{PlanHash: validHash, Structures: set, Carry: carry}
}

func TestNameMoves_SortsByNameAndSkipsARemovedStructureInTheNewerRun(t *testing.T) {
	uses := func(id config.PlanStructureID, name string) RunStructure {
		return RunStructure{ResolvedStructure: pairsOn(id, name, firstTree)}
	}
	removed := uses(planIDOf("old"), "Old pairs")
	removed.Carry = &CarryDecision{Choice: CarryDrop, NotUsed: CarriedVolume{SavedStructureID: firstTree}}
	require.True(t, removed.Removed())
	before := []RunStructure{uses(firstPlanID, "A"), uses(secondPlanID, "B"), uses(planIDOf("new"), "Old pairs")}

	run := uuid.New()

	got := nameMoves(run, before, []RunStructure{uses(firstPlanID, "B"), uses(secondPlanID, "A"), removed})

	assert.Equal(t, []NameMove{{Name: "A", RunID: run, Before: firstPlanID, Now: secondPlanID}, {Name: "B", RunID: run, Before: secondPlanID, Now: firstPlanID}}, got)
}

func TestMarshalCarried_NamesItsOwnField(t *testing.T) {
	unnamed := carriedOn(firstTree)
	unnamed.Name = ""

	_, err := marshalCarried(unnamed)

	require.EqualError(t, err, `carried_not_used: structure "`+string(firstPlanID)+`" name must be non-empty`)
}

func TestRunStructureRows_MarksARemovedStructure(t *testing.T) {
	rows, err := runStructureRows(dropsAndKeeps(t))

	require.NoError(t, err)
	require.Len(t, rows, 2)
	assert.Equal(t, []bool{false, true}, []bool{rows[0].Removed(), rows[1].Removed()})
}
