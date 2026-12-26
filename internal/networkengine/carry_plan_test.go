package networkengine

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/config"
	"github.com/mlmforge/mlmforge/internal/dec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	firstPosition  = "11111111-1111-1111-1111-111111111111"
	secondPosition = "22222222-2222-2222-2222-222222222222"
)

// runOn is a run's set with the entries given.
func runOn(t *testing.T, entries ...ResolvedStructure) RunSet {
	t.Helper()
	set, err := NewResolvedStructures(entries...)
	require.NoError(t, err)
	return RunSet{forRun: set}
}

// pairsOn is a binary plan structure that saved serves.
func pairsOn(id config.PlanStructureID, name string, saved uuid.UUID) ResolvedStructure {
	return ResolvedStructure{PlanID: id, Name: name, SavedID: saved, SavedKind: SavedBinaryTree}
}

func legs(left, right string) LegVolumesDTO {
	return LegVolumesDTO{Left: dec.MustParse(left), Right: dec.MustParse(right)}
}

// carriedOn is volume for two positions of the plan structure firstPlanID.
func carriedOn(saved uuid.UUID) CarriedVolume {
	return CarriedVolume{PlanStructureID: firstPlanID, Name: "Pairs", SavedStructureID: saved,
		Legs: map[string]LegVolumesDTO{firstPosition: legs("10", "0"), secondPosition: legs("0", "2.5")}}
}

func TestPlanCarry_UsesVolumeCarriedOnTheSameSavedStructure(t *testing.T) {
	carried := carriedOn(firstTree)

	got, err := PlanCarry(CarryInputs{Carried: []CarriedVolume{carried}, Structures: runOn(t, pairsOn(firstPlanID, "Renamed", firstTree))})

	require.NoError(t, err)
	assertSameLegs(t, got.Use(firstPlanID), carried.Legs)
	assert.Empty(t, got.decided)
	assert.Equal(t, map[config.PlanStructureID]uuid.UUID{firstPlanID: firstTree}, got.plannedFor)
	got.Use(firstPlanID)[firstPosition] = legs("99", "99")
	assertSameLegs(t, got.Use(firstPlanID), carried.Legs)
}

func TestPlanCarry_WithNothingCarriedUsesNothing(t *testing.T) {
	got, err := PlanCarry(CarryInputs{Structures: runOn(t, pairsOn(firstPlanID, "Pairs", firstTree))})

	require.NoError(t, err)
	assert.Nil(t, got.Use(firstPlanID))
	assert.Empty(t, got.decided)
}

func TestPlanCarry_AChoiceSettlesVolumeFromAnotherSavedStructure(t *testing.T) {
	elsewhere := "33333333-3333-3333-3333-333333333333"
	all := carriedOn(firstTree).Legs
	first, second := map[string]LegVolumesDTO{firstPosition: legs("10", "0")}, map[string]LegVolumesDTO{secondPosition: legs("0", "2.5")}
	for name, tc := range map[string]struct {
		choice        CarryChoice
		held          []string
		used, notUsed map[string]LegVolumesDTO
	}{
		"keep, and the new tree holds one position": {CarryKeep, []string{elsewhere, firstPosition}, first, second},
		"keep, and the new tree holds them all":     {CarryKeep, []string{firstPosition, secondPosition}, all, nil},
		"keep, and the new tree holds none":         {CarryKeep, []string{elsewhere}, nil, all},
		"drop":                                      {CarryDrop, nil, nil, all},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := PlanCarry(CarryInputs{
				Carried:    []CarriedVolume{carriedOn(firstTree)},
				Structures: runOn(t, pairsOn(firstPlanID, "Pairs", secondTree)),
				Choices:    map[config.PlanStructureID]CarryChoice{firstPlanID: tc.choice},
				Held:       map[uuid.UUID][]string{secondTree: tc.held},
			})

			require.NoError(t, err)
			assertSameLegs(t, got.Use(firstPlanID), tc.used)
			decision := got.decided[firstPlanID]
			assert.Equal(t, tc.choice, decision.Choice)
			assert.Equal(t, firstTree, decision.NotUsed.SavedStructureID)
			assertSameLegs(t, decision.NotUsed.Legs, tc.notUsed)
		})
	}
}

func TestPlanCarry_KeepMatchesAHeldPositionInUppercase(t *testing.T) {
	const position = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	carried := carriedOn(firstTree)
	carried.Legs = map[string]LegVolumesDTO{position: legs("10", "0")}

	got, err := PlanCarry(CarryInputs{
		Carried:    []CarriedVolume{carried},
		Structures: runOn(t, pairsOn(firstPlanID, "Pairs", secondTree)),
		Choices:    map[config.PlanStructureID]CarryChoice{firstPlanID: CarryKeep},
		Held:       map[uuid.UUID][]string{secondTree: {strings.ToUpper(position)}},
	})

	require.NoError(t, err)
	assertSameLegs(t, got.Use(firstPlanID), carried.Legs)
	assert.Empty(t, got.decided[firstPlanID].NotUsed.Legs)
}

func TestPlanCarry_ListsEveryChoiceItNeeds(t *testing.T) {
	const thirdPlanID config.PlanStructureID = "5a000000-0000-4000-8000-000000000003"
	retyped, removed := carriedOn(firstTree), carriedOn(firstTree)
	retyped.PlanStructureID, retyped.Name = secondPlanID, "Team"
	removed.PlanStructureID, removed.Name = thirdPlanID, "Old"
	in := CarryInputs{
		Carried: []CarriedVolume{removed, retyped, carriedOn(firstTree)},
		Structures: runOn(t, pairsOn(firstPlanID, "Renamed", secondTree),
			ResolvedStructure{PlanID: secondPlanID, Name: "Team", SavedID: secondTree, SavedKind: SavedUnilevelTree}),
	}
	moved := UndecidedCarry{PlanID: firstPlanID, Name: "Renamed", CarriedOn: firstTree, RunUses: secondTree, RunUsesKind: SavedBinaryTree,
		Positions: 2, Allowed: []CarryChoice{CarryKeep, CarryDrop}}
	dropOnly := []UndecidedCarry{
		{PlanID: secondPlanID, Name: "Team", CarriedOn: firstTree, RunUses: secondTree, RunUsesKind: SavedUnilevelTree,
			Positions: 2, Allowed: []CarryChoice{CarryDrop}},
		{PlanID: thirdPlanID, Name: "Old", CarriedOn: firstTree, Positions: 2, Allowed: []CarryChoice{CarryDrop}},
	}

	_, err := PlanCarry(in)

	var needed *CarryChoiceNeededError
	require.ErrorAs(t, err, &needed)
	assert.Equal(t, append([]UndecidedCarry{moved}, dropOnly...), needed.Undecided)
	carries := " carries volume for 2 positions of saved structure " + firstTree.String() + " and "
	uses := "the run uses saved structure " + secondTree.String()
	assert.EqualError(t, err, `carried volume needs a choice: "Renamed" (`+string(firstPlanID)+`)`+carries+uses+` (binary_tree), choose keep or drop; `+
		`"Team" (`+string(secondPlanID)+`)`+carries+uses+` (unilevel_tree), choose drop; "Old" (`+string(thirdPlanID)+`)`+carries+`the run's set does not have it, choose drop`)

	in.Held = map[uuid.UUID][]string{secondTree: {firstPosition}}
	in.Choices = map[config.PlanStructureID]CarryChoice{firstPlanID: CarryKeep, secondPlanID: CarryKeep, thirdPlanID: CarryKeep}
	_, err = PlanCarry(in)
	require.ErrorAs(t, err, &needed)
	assert.Equal(t, dropOnly, needed.Undecided, "keep has no meaning for a structure that is not a binary tree")

	in.Choices = map[config.PlanStructureID]CarryChoice{firstPlanID: CarryDrop, secondPlanID: CarryDrop, thirdPlanID: CarryDrop}
	got, err := PlanCarry(in)
	require.NoError(t, err)
	assert.Len(t, got.decided, 3)
	assert.Equal(t, "Pairs", got.decided[firstPlanID].NotUsed.Name, "the volume not used keeps the name it was saved with")
	assert.Empty(t, got.use)
}

func TestPlanCarry_ANewStructureWithAnOldNameIsOfferedNothing(t *testing.T) {
	in := CarryInputs{Carried: []CarriedVolume{carriedOn(firstTree)}, Structures: runOn(t, pairsOn(secondPlanID, "Pairs", firstTree))}

	_, err := PlanCarry(in)
	var needed *CarryChoiceNeededError
	require.ErrorAs(t, err, &needed)
	assert.Equal(t, firstPlanID, needed.Undecided[0].PlanID)

	in.Choices = map[config.PlanStructureID]CarryChoice{firstPlanID: CarryDrop}
	got, err := PlanCarry(in)
	require.NoError(t, err)
	assert.Nil(t, got.Use(secondPlanID))
}

func TestPlanCarry_TwoStructuresOnOneTreeKeepTheirOwnVolume(t *testing.T) {
	first, second := carriedOn(firstTree), carriedOn(firstTree)
	second.PlanStructureID, second.Name = secondPlanID, "More pairs"
	second.Legs = map[string]LegVolumesDTO{firstPosition: legs("7", "8")}

	got, err := PlanCarry(CarryInputs{Carried: []CarriedVolume{first, second},
		Structures: runOn(t, pairsOn(firstPlanID, "Pairs", firstTree), pairsOn(secondPlanID, "More pairs", firstTree))})

	require.NoError(t, err)
	assertSameLegs(t, got.Use(firstPlanID), first.Legs)
	assertSameLegs(t, got.Use(secondPlanID), second.Legs)
}

func TestPlanCarry_PositionsWithNoVolumeNeedNoChoice(t *testing.T) {
	carried := carriedOn(firstTree)
	carried.Legs = map[string]LegVolumesDTO{firstPosition: legs("0", "0.00")}

	got, err := PlanCarry(CarryInputs{Carried: []CarriedVolume{carried}, Structures: runOn(t, pairsOn(firstPlanID, "Pairs", secondTree))})

	require.NoError(t, err)
	assert.Empty(t, got.use)
	assert.Empty(t, got.decided)
}

func TestPlanCarry_CountsOnlyThePositionsThatHoldVolume(t *testing.T) {
	carried := carriedOn(firstTree)
	carried.Legs = map[string]LegVolumesDTO{firstPosition: legs("0", "0"), secondPosition: legs("0", "2.5")}
	in := CarryInputs{Carried: []CarriedVolume{carried}, Structures: runOn(t, pairsOn(firstPlanID, "Pairs", secondTree))}

	_, err := PlanCarry(in)
	var needed *CarryChoiceNeededError
	require.ErrorAs(t, err, &needed)
	assert.Equal(t, 1, needed.Undecided[0].Positions)

	in.Choices = map[config.PlanStructureID]CarryChoice{firstPlanID: CarryDrop}
	got, err := PlanCarry(in)
	require.NoError(t, err)
	assertSameLegs(t, got.decided[firstPlanID].NotUsed.Legs, map[string]LegVolumesDTO{secondPosition: legs("0", "2.5")})
}

func TestPlanCarry_RefusesInputItCannotActOn(t *testing.T) {
	run := runOn(t, pairsOn(firstPlanID, "Pairs", secondTree))
	unnamed := carriedOn(firstTree)
	unnamed.Name = ""
	choose := func(id config.PlanStructureID, c CarryChoice) map[config.PlanStructureID]CarryChoice {
		return map[config.PlanStructureID]CarryChoice{id: c}
	}
	const keep = `keep the volume of plan structure "` + string(firstPlanID) + `" on saved structure `
	for name, tc := range map[string]struct {
		in   CarryInputs
		want string
	}{
		"a malformed entry": {CarryInputs{Carried: []CarriedVolume{unnamed}}, `carry_forward: structure "` + string(firstPlanID) + `" name must be non-empty`},
		"two entries for one structure": {CarryInputs{Carried: []CarriedVolume{carriedOn(secondTree), carriedOn(secondTree)}},
			`two entries have the plan structure ID "` + string(firstPlanID) + `"`},
		"keep with no positions": {CarryInputs{Carried: []CarriedVolume{carriedOn(firstTree)}, Choices: choose(firstPlanID, CarryKeep)},
			keep + secondTree.String() + ": no positions were given for it"},
		"keep with a position that is no UUID": {CarryInputs{Carried: []CarriedVolume{carriedOn(firstTree)}, Choices: choose(firstPlanID, CarryKeep),
			Held: map[uuid.UUID][]string{secondTree: {"root"}}}, keep + secondTree.String() + `: position "root" is not a UUID`},
		"a choice for volume on the same tree": {CarryInputs{Carried: []CarriedVolume{carriedOn(secondTree)}, Choices: choose(firstPlanID, CarryDrop)},
			`the choice "drop" for plan structure "` + string(firstPlanID) + `" has no volume from another saved structure to act on`},
		"a choice for a structure with no volume": {CarryInputs{Choices: choose(secondPlanID, CarryKeep)},
			`the choice "keep" for plan structure "` + string(secondPlanID) + `" has no volume from another saved structure to act on`},
	} {
		t.Run(name, func(t *testing.T) {
			tc.in.Structures = run

			got, err := PlanCarry(tc.in)

			require.ErrorContains(t, err, "plan the carried volume: "+tc.want)
			assert.Empty(t, got)
		})
	}
}

func TestPlanCarry_RefusesVolumeOnASavedStructureOfAnotherKind(t *testing.T) {
	run := runOn(t, ResolvedStructure{PlanID: firstPlanID, Name: "Pairs", SavedID: firstTree, SavedKind: SavedUnilevelTree})
	empty := carriedOn(firstTree)
	empty.Legs = map[string]LegVolumesDTO{firstPosition: legs("0", "0")}
	for name, carried := range map[string]CarriedVolume{"with volume": carriedOn(firstTree), "with none": empty} {
		t.Run(name, func(t *testing.T) {
			got, err := PlanCarry(CarryInputs{Carried: []CarriedVolume{carried}, Structures: run})

			require.EqualError(t, err, `plan the carried volume: plan structure "`+string(firstPlanID)+
				`" has an entry for leg volume on saved structure `+firstTree.String()+", which the run's set gives as a unilevel_tree")
			assert.Empty(t, got)
		})
	}
}

func TestPlanCarry_AnUnknownChoiceIsNoChoice(t *testing.T) {
	_, err := PlanCarry(CarryInputs{Carried: []CarriedVolume{carriedOn(firstTree)}, Structures: runOn(t, pairsOn(firstPlanID, "Pairs", secondTree)),
		Choices: map[config.PlanStructureID]CarryChoice{firstPlanID: "hold"}})

	var needed *CarryChoiceNeededError
	assert.ErrorAs(t, err, &needed)
}
