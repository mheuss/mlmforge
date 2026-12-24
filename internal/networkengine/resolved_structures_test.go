package networkengine

import (
	"testing"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	firstPlanID  config.PlanStructureID = "5a000000-0000-4000-8000-000000000001"
	secondPlanID config.PlanStructureID = "5a000000-0000-4000-8000-000000000002"
	savedTree                           = "7e000000-0000-4000-8000-000000000001"
)

// resolvedAs is a set that serves the plan structure firstPlanID with savedTree.
func resolvedAs(t *testing.T, kind SavedKind) ResolvedStructures {
	t.Helper()
	set, err := NewResolvedStructures(ResolvedStructure{
		PlanID: firstPlanID, Name: "Test", SavedID: uuid.MustParse(savedTree), SavedKind: kind,
	})
	require.NoError(t, err)
	return set
}

func TestResolvedStructures_GetReturnsTheEntryForAnID(t *testing.T) {
	saved := uuid.MustParse(savedTree)
	unilevel := ResolvedStructure{PlanID: firstPlanID, Name: "Unilevel", SavedID: saved, SavedKind: SavedUnilevelTree}
	stairstep := ResolvedStructure{PlanID: secondPlanID, Name: "Stairstep", SavedID: saved, SavedKind: SavedUnilevelTree}

	set, err := NewResolvedStructures(unilevel, stairstep)

	require.NoError(t, err, "two plan structures may share a saved structure")
	got, ok := set.Get(secondPlanID)
	assert.True(t, ok)
	assert.Equal(t, stairstep, got)
	got, ok = set.Get(firstPlanID)
	assert.True(t, ok)
	assert.Equal(t, unilevel, got)
	_, ok = set.Get("5a000000-0000-4000-8000-000000000003")
	assert.False(t, ok)
	_, ok = ResolvedStructures{}.Get(firstPlanID)
	assert.False(t, ok, "the zero set is empty")
}

func TestResolvedStructures_KeepsItsEntriesWhenTheCallersSliceChanges(t *testing.T) {
	entries := []ResolvedStructure{
		{PlanID: firstPlanID, Name: "Test", SavedID: uuid.MustParse(savedTree), SavedKind: SavedUnilevelTree},
	}
	set, err := NewResolvedStructures(entries...)
	require.NoError(t, err)

	entries[0].SavedID = uuid.New()

	got, _ := set.Get(firstPlanID)
	assert.Equal(t, savedTree, got.SavedID.String())
}

func TestNewResolvedStructures_AcceptsEveryKind(t *testing.T) {
	for _, kind := range []SavedKind{SavedUnilevelTree, SavedBinaryTree, SavedMatrixTree, SavedStreamline, SavedBoard} {
		got, ok := resolvedAs(t, kind).Get(firstPlanID)
		assert.True(t, ok)
		assert.Equal(t, kind, got.SavedKind)
	}
}

func TestNewResolvedStructures_RefusesABadEntry(t *testing.T) {
	good := ResolvedStructure{PlanID: firstPlanID, Name: "First", SavedID: uuid.MustParse(savedTree), SavedKind: SavedUnilevelTree}
	for _, tc := range []struct {
		name    string
		entries []ResolvedStructure
		want    string
	}{
		{"an all-zero saved ID", []ResolvedStructure{{PlanID: firstPlanID, Name: "First", SavedKind: SavedUnilevelTree}},
			`resolved structure "First" ("` + string(firstPlanID) + `"): the saved structure ID is all zeros`},
		{"no kind", []ResolvedStructure{{PlanID: firstPlanID, Name: "First", SavedID: good.SavedID}},
			`resolved structure "First" ("` + string(firstPlanID) + `"): unknown saved kind ""`},
		{"an unknown kind", []ResolvedStructure{{PlanID: firstPlanID, Name: "First", SavedID: good.SavedID, SavedKind: "bogus"}},
			`resolved structure "First" ("` + string(firstPlanID) + `"): unknown saved kind "bogus"`},
		{"a repeated plan structure ID", []ResolvedStructure{good, {PlanID: firstPlanID, Name: "Second", SavedID: uuid.New(), SavedKind: SavedBoard}},
			`resolved structures "First" and "Second" have the same plan structure ID, "` + string(firstPlanID) + `"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set, err := NewResolvedStructures(tc.entries...)

			require.EqualError(t, err, tc.want)
			assert.Empty(t, set)
		})
	}
}
