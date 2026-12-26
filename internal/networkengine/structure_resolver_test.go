package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// planWith is a plan that holds only structures.
func planWith(structures ...config.StructureConfig) *config.CompensationPlan {
	return &config.CompensationPlan{Name: "Test", Structures: structures}
}

func mustResolve(t *testing.T, links StructureLinkStore, plan *config.CompensationPlan) PlanResolution {
	t.Helper()
	got, err := NewStructureResolver(links).Resolve(context.Background(), plan)
	require.NoError(t, err)
	return got
}

func TestStructureResolver_ServesAStructureOnlyFromTheKindItsTypeNeeds(t *testing.T) {
	needs := map[string]SavedKind{
		"unilevel": SavedUnilevelTree, "stairstep": SavedUnilevelTree, "generation": SavedUnilevelTree,
		"binary": SavedBinaryTree, "matrix": SavedMatrixTree, "streamline": SavedStreamline, "board_plan": SavedBoard,
	}
	for planType, needed := range needs {
		for _, kind := range []SavedKind{SavedUnilevelTree, SavedBinaryTree, SavedMatrixTree, SavedStreamline, SavedBoard} {
			t.Run(planType+" on "+string(kind), func(t *testing.T) {
				links := NewMemoryStructureLinkStore()
				link := linkTo(firstPlanID, firstTree)
				link.SavedKind = kind
				mustLink(t, links, link)

				got := mustResolve(t, links, planWith(config.StructureConfig{ID: firstPlanID, Name: "Pay", Type: planType}))

				entry, ok := got.Linked().Get(firstPlanID)
				if kind == needed {
					assert.Empty(t, got.Unresolved())
					assert.Equal(t, ResolvedStructure{PlanID: firstPlanID, Name: "Pay", SavedID: firstTree, SavedKind: kind}, entry)
					return
				}
				assert.False(t, ok, "the structure is in the linked set")
				assert.Equal(t, []UnresolvedStructure{{PlanID: firstPlanID, Name: "Pay", Reason: "has type " + planType + ", which needs a saved " +
					string(needed) + ", and is linked to saved structure " + savedTree + " (" + string(kind) + ")"}}, got.Unresolved())
			})
		}
	}
}

func TestStructureResolver_ARunNeedsEveryStructure(t *testing.T) {
	links := NewMemoryStructureLinkStore()
	mustLink(t, links, linkTo(secondPlanID, firstTree))
	const thirdPlanID = "5a000000-0000-4000-8000-000000000003"
	plan := planWith(
		config.StructureConfig{ID: firstPlanID, Name: "Team", Type: "unilevel"},
		config.StructureConfig{ID: secondPlanID, Name: "Leaders", Type: "generation"},
		config.StructureConfig{ID: thirdPlanID, Name: "Pairs", Type: "binary"},
	)

	got := mustResolve(t, links, plan)

	entry, ok := got.Linked().Get(secondPlanID)
	assert.True(t, ok)
	assert.Equal(t, ResolvedStructure{PlanID: secondPlanID, Name: "Leaders", SavedID: firstTree, SavedKind: SavedUnilevelTree}, entry)
	assert.Len(t, got.Linked().savedIDs(), 1)
	set, err := got.ForRun()
	assert.Empty(t, set)
	var missing *UnresolvedStructuresError
	require.ErrorAs(t, err, &missing)
	assert.Equal(t, got.Unresolved(), missing.Structures)
	got.Unresolved()[0].Name, missing.Structures[1].Name = "changed", "changed"
	_, err = got.ForRun()
	assert.EqualError(t, err, `plan structures that did not resolve: "Team" (`+string(firstPlanID)+`) has no link; "Pairs" (`+thirdPlanID+`) has no link`)

	mustLink(t, links, linkTo(firstPlanID, firstTree))
	pairs := linkTo(thirdPlanID, secondTree)
	pairs.SavedKind = SavedBinaryTree
	mustLink(t, links, pairs)

	set, err = mustResolve(t, links, plan).ForRun()
	require.NoError(t, err)
	assert.Equal(t, mustResolve(t, links, plan).Linked(), set.Resolved())
	assert.Len(t, set.Resolved().savedIDs(), 3)
}

func TestStructureResolver_ALinkFollowsTheIDAndNotTheName(t *testing.T) {
	links := NewMemoryStructureLinkStore()
	mustLink(t, links, linkTo(firstPlanID, firstTree))

	got := mustResolve(t, links, planWith(
		config.StructureConfig{ID: secondPlanID, Name: "Primary", Type: "unilevel"},
		config.StructureConfig{ID: firstPlanID, Name: "Team Bonus", Type: "stairstep"},
	))

	entry, ok := got.Linked().Get(firstPlanID)
	assert.True(t, ok)
	assert.Equal(t, ResolvedStructure{PlanID: firstPlanID, Name: "Team Bonus", SavedID: firstTree, SavedKind: SavedUnilevelTree}, entry)
	assert.Equal(t, []UnresolvedStructure{{PlanID: secondPlanID, Name: "Primary", Reason: "has no link"}}, got.Unresolved())
}

func TestStructureResolver_ReadsTheLinkAReplacementLeft(t *testing.T) {
	links := NewMemoryStructureLinkStore()
	mustLink(t, links, linkTo(firstPlanID, firstTree))
	plan := planWith(config.StructureConfig{ID: firstPlanID, Name: "Team", Type: "unilevel"})
	before := mustResolve(t, links, plan)
	_, err := links.ReplaceLink(context.Background(), replaceWith(firstTree, secondTree))
	require.NoError(t, err)

	entry, _ := mustResolve(t, links, plan).Linked().Get(firstPlanID)
	assert.Equal(t, secondTree, entry.SavedID)
	entry, _ = before.Linked().Get(firstPlanID)
	assert.Equal(t, firstTree, entry.SavedID, "a set resolved before the replacement")
}

func TestStructureResolver_RefusesAPlanItCannotRead(t *testing.T) {
	links := NewMemoryStructureLinkStore()
	mustLink(t, links, linkTo(firstPlanID, firstTree))
	for name, tc := range map[string]struct {
		structures []config.StructureConfig
		want       string
	}{
		"an unknown type": {[]config.StructureConfig{{ID: firstPlanID, Name: "Team", Type: "pyramid"}},
			`resolve the structures of plan "Test": structure "Team" has unknown type "pyramid"`},
		"a malformed ID": {[]config.StructureConfig{{ID: "team", Name: "Team", Type: "unilevel"}},
			`resolve the structures of plan "Test": read active links: plan structure ID "team" is not a lowercase hyphenated UUID`},
		"a repeated ID": {[]config.StructureConfig{{ID: firstPlanID, Name: "A", Type: "unilevel"}, {ID: firstPlanID, Name: "B", Type: "unilevel"}},
			`resolve the structures of plan "Test": resolved structures "A" and "B" have the same plan structure ID, "` + string(firstPlanID) + `"`},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := NewStructureResolver(links).Resolve(context.Background(), planWith(tc.structures...))

			assert.EqualError(t, err, tc.want)
			assert.Empty(t, got)
		})
	}
}

func TestStructureResolver_KeepsTheCauseOfAFailedRead(t *testing.T) {
	broken := errors.New("connection lost")

	_, err := NewStructureResolver(unreadableLinks{err: broken}).Resolve(context.Background(), planWith())

	assert.ErrorIs(t, err, broken)
}

// unreadableLinks is a link store whose active links cannot be read.
type unreadableLinks struct {
	StructureLinkStore
	err error
}

func (l unreadableLinks) ActiveLinks(context.Context, []config.PlanStructureID) (map[config.PlanStructureID]StructureLink, error) {
	return nil, l.err
}

func TestStructureResolver_ARunRefusesARepeatedIDThatDoesNotResolveTwice(t *testing.T) {
	linked := NewMemoryStructureLinkStore()
	mustLink(t, linked, linkTo(firstPlanID, firstTree))
	plan := planWith(
		config.StructureConfig{ID: firstPlanID, Name: "Team", Type: "unilevel"},
		config.StructureConfig{ID: firstPlanID, Name: "Pairs", Type: "binary"},
	)
	for name, tc := range map[string]struct {
		links      StructureLinkStore
		unresolved int
	}{
		"no link":                     {NewMemoryStructureLinkStore(), 2},
		"a link that serves only one": {linked, 1},
	} {
		t.Run(name, func(t *testing.T) {
			got := mustResolve(t, tc.links, plan)
			assert.Len(t, got.Unresolved(), tc.unresolved)

			set, err := got.ForRun()

			var missing *UnresolvedStructuresError
			assert.ErrorAs(t, err, &missing)
			assert.Empty(t, set)
		})
	}
}

func TestStructureResolver_ResolveRecordedUsesTheRecordBeforeTheActiveLink(t *testing.T) {
	ctx := context.Background()
	links := NewMemoryStructureLinkStore()
	mustLink(t, links, linkTo(firstPlanID, firstTree))
	mustLink(t, links, linkTo(secondPlanID, firstTree))
	_, err := links.ReplaceLink(ctx, replaceWith(firstTree, secondTree))
	require.NoError(t, err)
	plan := planWith(
		config.StructureConfig{ID: firstPlanID, Name: "Team", Type: "unilevel"},
		config.StructureConfig{ID: secondPlanID, Name: "Leaders", Type: "generation"},
	)
	const removedPlanID = "5a000000-0000-4000-8000-000000000003"
	for name, tc := range map[string]struct {
		recorded map[config.PlanStructureID]uuid.UUID
		want     uuid.UUID
	}{
		"the replaced link":            {map[config.PlanStructureID]uuid.UUID{firstPlanID: firstTree}, firstTree},
		"the active link":              {map[config.PlanStructureID]uuid.UUID{firstPlanID: secondTree}, secondTree},
		"no record":                    {nil, secondTree},
		"a structure the plan lacks":   {map[config.PlanStructureID]uuid.UUID{removedPlanID: firstTree}, secondTree},
		"a record of both, one active": {map[config.PlanStructureID]uuid.UUID{firstPlanID: firstTree, secondPlanID: firstTree}, firstTree},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := NewStructureResolver(links).ResolveRecorded(ctx, plan, tc.recorded)

			require.NoError(t, err)
			set, err := got.ForRun()
			require.NoError(t, err)
			assert.Equal(t, map[config.PlanStructureID]uuid.UUID{firstPlanID: tc.want, secondPlanID: firstTree}, set.Resolved().savedIDs())
		})
	}
}

func TestStructureResolver_ResolveRecordedChecksTheRecordedStructure(t *testing.T) {
	ctx := context.Background()
	links := NewMemoryStructureLinkStore()
	pairs := linkTo(firstPlanID, firstTree)
	pairs.SavedKind = SavedBinaryTree
	mustLink(t, links, pairs)
	_, err := links.ReplaceLink(ctx, replaceWith(firstTree, secondTree))
	require.NoError(t, err)
	plan := planWith(config.StructureConfig{ID: firstPlanID, Name: "Team", Type: "unilevel"})
	never := uuid.MustParse("7e000000-0000-4000-8000-000000000009")
	for name, tc := range map[string]struct {
		recorded uuid.UUID
		reason   string
	}{
		"a kind the type cannot use": {firstTree, "has type unilevel, which needs a saved unilevel_tree, and was recorded on saved structure " +
			firstTree.String() + " (binary_tree)"},
		"a saved structure it was never linked to": {never, "was recorded on saved structure " + never.String() + " and has no link to it"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := NewStructureResolver(links).ResolveRecorded(ctx, plan, map[config.PlanStructureID]uuid.UUID{firstPlanID: tc.recorded})

			require.NoError(t, err)
			assert.Equal(t, []UnresolvedStructure{{PlanID: firstPlanID, Name: "Team", Reason: tc.reason}}, got.Unresolved())
			assert.Empty(t, got.Linked().savedIDs())
		})
	}
}

func TestStructureResolver_ResolveRecordedRefusesARecordWithNoLinkAtAll(t *testing.T) {
	plan := planWith(config.StructureConfig{ID: firstPlanID, Name: "Team", Type: "unilevel"})

	got, err := NewStructureResolver(NewMemoryStructureLinkStore()).ResolveRecorded(context.Background(), plan,
		map[config.PlanStructureID]uuid.UUID{firstPlanID: firstTree})

	require.NoError(t, err)
	assert.Equal(t, []UnresolvedStructure{{PlanID: firstPlanID, Name: "Team",
		Reason: "was recorded on saved structure " + firstTree.String() + " and has no link to it"}}, got.Unresolved())
}

func TestStructureResolver_ResolveRecordedKeepsTheCauseOfAFailedHistoryRead(t *testing.T) {
	links := NewMemoryStructureLinkStore()
	mustLink(t, links, linkTo(firstPlanID, firstTree))
	broken := errors.New("connection lost")
	plan := planWith(config.StructureConfig{ID: firstPlanID, Name: "Team", Type: "unilevel"})

	_, err := NewStructureResolver(unreadableHistory{links, broken}).ResolveRecorded(context.Background(), plan,
		map[config.PlanStructureID]uuid.UUID{firstPlanID: secondTree})

	assert.ErrorIs(t, err, broken)
}

// unreadableHistory is a link store whose link history cannot be read.
type unreadableHistory struct {
	StructureLinkStore
	err error
}

func (l unreadableHistory) LinkHistory(context.Context, config.PlanStructureID) ([]StructureLink, error) {
	return nil, l.err
}

func TestCalculations_RefuseAPlanStructureWithNoLink(t *testing.T) {
	links := NewMemoryStructureLinkStore()
	mustLink(t, links, linkTo(firstPlanID, firstTree))
	set := mustResolve(t, links, planWith(
		config.StructureConfig{ID: firstPlanID, Name: "Team", Type: "unilevel"},
		config.StructureConfig{ID: secondPlanID, Name: "Leaders", Type: "unilevel"},
	)).Linked()
	for op, calculate := range calculations {
		t.Run(op, func(t *testing.T) {
			mock := &mockTransport{response: json.RawMessage(`{}`)}

			err := calculate(newEngineClientWithTransport(mock), set, secondPlanID)

			require.EqualError(t, err, op+`: no resolved structure has the plan structure ID "`+string(secondPlanID)+`"`)
			assert.Empty(t, mock.lastOp, "the op sent")
		})
	}
}
