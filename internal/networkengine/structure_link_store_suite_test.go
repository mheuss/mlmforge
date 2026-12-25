package networkengine

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	firstTree  = uuid.MustParse(savedTree)
	secondTree = uuid.MustParse("7e000000-0000-4000-8000-000000000002")
)

// linkTo is a new link from plan to a saved unilevel tree.
func linkTo(plan config.PlanStructureID, saved uuid.UUID) NewStructureLink {
	return NewStructureLink{
		LinkRequest: LinkRequest{PlanID: plan, SavedID: saved, Actor: testActor, Reason: "first link"},
		SavedKind:   SavedUnilevelTree,
	}
}

// replaceWith is a replacement of the link from firstPlanID to expected.
func replaceWith(expected, saved uuid.UUID) LinkReplacement {
	link := linkTo(firstPlanID, saved)
	link.Reason = "moved to " + saved.String()
	return LinkReplacement{NewStructureLink: link, Expected: expected}
}

func mustLink(t *testing.T, s StructureLinkStore, l NewStructureLink) StructureLink {
	t.Helper()
	link, err := s.Link(context.Background(), l)
	require.NoError(t, err)
	return link
}

func historyOf(t *testing.T, s StructureLinkStore, id config.PlanStructureID) []StructureLink {
	t.Helper()
	history, err := s.LinkHistory(context.Background(), id)
	require.NoError(t, err)
	return history
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	require.NoError(t, err)
	return string(data)
}

// runStructureLinkStoreSuite checks the behavior of a StructureLinkStore. newStore
// returns an empty store on each call.
func runStructureLinkStoreSuite(t *testing.T, newStore func(t *testing.T) StructureLinkStore) {
	ctx := context.Background()

	t.Run("Link stores who made the link, when and why", func(t *testing.T) {
		s := newStore(t)
		ask := linkTo(firstPlanID, firstTree)
		ask.Reason = "  first link\n"
		ask.Actor.ID = "{" + testActor.ID + "}"
		before := time.Now().Add(-time.Minute)

		got := mustLink(t, s, ask)

		assert.NotEqual(t, uuid.Nil, got.ID)
		assert.WithinRange(t, got.LinkedAt, before, time.Now().Add(time.Minute))
		assert.Equal(t, got.LinkedAt.Truncate(time.Microsecond), got.LinkedAt)
		assert.Equal(t, StructureLink{ID: got.ID, PlanID: firstPlanID, SavedID: firstTree, SavedKind: SavedUnilevelTree,
			Actor: testActor, Reason: "first link", LinkedAt: got.LinkedAt}, got)
		assert.Equal(t, []StructureLink{got}, historyOf(t, s, firstPlanID))
	})

	t.Run("linking the same saved structure again returns the link it has", func(t *testing.T) {
		s := newStore(t)
		first := mustLink(t, s, linkTo(firstPlanID, firstTree))
		again := linkTo(firstPlanID, firstTree)
		again.Reason = "asked twice"

		assert.Equal(t, first, mustLink(t, s, again))
		assert.Equal(t, []StructureLink{first}, historyOf(t, s, firstPlanID))
	})

	t.Run("linking another saved structure is refused and names the current one", func(t *testing.T) {
		otherKind := linkTo(firstPlanID, firstTree)
		otherKind.SavedKind = SavedBinaryTree
		for name, ask := range map[string]NewStructureLink{
			"another saved structure":              linkTo(firstPlanID, secondTree),
			"the same saved structure, other kind": otherKind,
		} {
			t.Run(name, func(t *testing.T) {
				s := newStore(t)
				first := mustLink(t, s, linkTo(firstPlanID, firstTree))

				got, err := s.Link(ctx, ask)

				var exists *LinkExistsError
				require.ErrorAs(t, err, &exists)
				assert.Equal(t, first, exists.Current)
				assert.EqualError(t, err, "plan structure "+string(firstPlanID)+" is already linked to saved structure "+
					savedTree+" (unilevel_tree)")
				assert.Empty(t, got)
				assert.Equal(t, []StructureLink{first}, historyOf(t, s, firstPlanID))
			})
		}
	})

	t.Run("two plan structures may share a saved structure", func(t *testing.T) {
		s := newStore(t)
		first := mustLink(t, s, linkTo(firstPlanID, firstTree))
		second := mustLink(t, s, linkTo(secondPlanID, firstTree))

		active, err := s.ActiveLinks(ctx, []config.PlanStructureID{firstPlanID, secondPlanID})

		require.NoError(t, err)
		assert.Equal(t, map[config.PlanStructureID]StructureLink{firstPlanID: first, secondPlanID: second}, active)
	})

	t.Run("a replacement keeps the old link and records its own person and reason", func(t *testing.T) {
		s := newStore(t)
		first := mustLink(t, s, linkTo(firstPlanID, firstTree))
		other := mustLink(t, s, linkTo(secondPlanID, firstTree))
		ask := replaceWith(firstTree, secondTree)
		ask.SavedKind = SavedBinaryTree
		ask.Actor.ID, ask.Actor.Verified = testUserUUID(901), true

		second, err := s.ReplaceLink(ctx, ask)
		require.NoError(t, err)
		third, err := s.ReplaceLink(ctx, replaceWith(secondTree, firstTree))
		require.NoError(t, err)

		assert.Equal(t, StructureLink{ID: second.ID, PlanID: firstPlanID, SavedID: secondTree, SavedKind: SavedBinaryTree,
			Replaces: &first.ID, Actor: ask.Actor, Reason: ask.Reason, LinkedAt: second.LinkedAt}, second)
		assert.False(t, second.LinkedAt.Before(first.LinkedAt))
		assert.Equal(t, second.LinkedAt.Truncate(time.Microsecond), second.LinkedAt)
		assert.Equal(t, &second.ID, third.Replaces)
		first.EndedAt, second.EndedAt = &second.LinkedAt, &third.LinkedAt
		assert.Equal(t, []StructureLink{first, second, third}, historyOf(t, s, firstPlanID))
		active, err := s.ActiveLinks(ctx, []config.PlanStructureID{firstPlanID, secondPlanID})
		require.NoError(t, err)
		assert.Equal(t, map[config.PlanStructureID]StructureLink{firstPlanID: third, secondPlanID: other}, active)
	})

	t.Run("Link after a replacement answers with the active link", func(t *testing.T) {
		s := newStore(t)
		mustLink(t, s, linkTo(firstPlanID, firstTree))
		second, err := s.ReplaceLink(ctx, replaceWith(firstTree, secondTree))
		require.NoError(t, err)

		assert.Equal(t, second, mustLink(t, s, linkTo(firstPlanID, secondTree)))
		_, err = s.Link(ctx, linkTo(firstPlanID, firstTree))

		var exists *LinkExistsError
		require.ErrorAs(t, err, &exists)
		assert.Equal(t, second, exists.Current)
	})

	t.Run("a replacement that expects another saved structure is refused and names the current one", func(t *testing.T) {
		s := newStore(t)
		first := mustLink(t, s, linkTo(firstPlanID, firstTree))
		stale := uuid.MustParse("7e000000-0000-4000-8000-000000000009")

		got, err := s.ReplaceLink(ctx, replaceWith(stale, secondTree))

		var changed *LinkChangedError
		require.ErrorAs(t, err, &changed)
		assert.Equal(t, LinkChangedError{Expected: stale, Current: first}, *changed)
		assert.EqualError(t, err, "plan structure "+string(firstPlanID)+" is linked to saved structure "+savedTree+
			" (unilevel_tree), and the replacement expected "+stale.String())
		assert.Empty(t, got)
		assert.Equal(t, []StructureLink{first}, historyOf(t, s, firstPlanID))
	})

	t.Run("a plan structure with no link has nothing to replace", func(t *testing.T) {
		s := newStore(t)
		mustLink(t, s, linkTo(secondPlanID, firstTree))

		_, err := s.ReplaceLink(ctx, replaceWith(firstTree, secondTree))

		var missing *LinkNotFoundError
		require.ErrorAs(t, err, &missing)
		assert.EqualError(t, err, "plan structure "+string(firstPlanID)+" has no link to replace")
		assert.Equal(t, []StructureLink{}, historyOf(t, s, firstPlanID))
	})

	t.Run("replacements that race leave one success and one refusal each", func(t *testing.T) {
		s := newStore(t)
		mustLink(t, s, linkTo(firstPlanID, firstTree))
		const callers = 8
		links, errs := make([]StructureLink, callers), make([]error, callers)
		var wg sync.WaitGroup
		for i := range callers {
			wg.Go(func() { links[i], errs[i] = s.ReplaceLink(ctx, replaceWith(firstTree, uuid.New())) })
		}
		wg.Wait()

		history := historyOf(t, s, firstPlanID)
		require.Len(t, history, 2)
		won := 0
		for i, err := range errs {
			if err == nil {
				won++
				assert.Equal(t, history[1], links[i])
				continue
			}
			var changed *LinkChangedError
			if assert.ErrorAs(t, err, &changed) {
				assert.Equal(t, history[1], changed.Current)
			}
		}
		assert.Equal(t, 1, won, "replacements that succeeded")
	})

	t.Run("a read leaves out a plan structure with no link", func(t *testing.T) {
		s := newStore(t)
		first := mustLink(t, s, linkTo(firstPlanID, firstTree))

		active, err := s.ActiveLinks(ctx, []config.PlanStructureID{secondPlanID, firstPlanID, firstPlanID})
		require.NoError(t, err)
		assert.Equal(t, map[config.PlanStructureID]StructureLink{firstPlanID: first}, active)
		active, err = s.ActiveLinks(ctx, nil)
		require.NoError(t, err)
		assert.Equal(t, map[config.PlanStructureID]StructureLink{}, active)
	})

	t.Run("a change to a returned link does not reach the store", func(t *testing.T) {
		s := newStore(t)
		mustLink(t, s, linkTo(firstPlanID, firstTree))
		second, err := s.ReplaceLink(ctx, replaceWith(firstTree, secondTree))
		require.NoError(t, err)
		// Text shares no pointer with the store.
		stored := func() string { return asJSON(t, historyOf(t, s, firstPlanID)) }
		want := stored()

		*second.Replaces = uuid.Nil
		assert.Equal(t, want, stored(), "after a change to the link ReplaceLink returned")
		*mustLink(t, s, linkTo(firstPlanID, secondTree)).Replaces = uuid.Nil
		assert.Equal(t, want, stored(), "after a change to the link Link returned")
		_, err = s.Link(ctx, linkTo(firstPlanID, firstTree))
		var exists *LinkExistsError
		require.ErrorAs(t, err, &exists)
		*exists.Current.Replaces = uuid.Nil
		assert.Equal(t, want, stored(), "after a change to the link in a LinkExistsError")
		_, err = s.ReplaceLink(ctx, replaceWith(uuid.New(), firstTree))
		var changed *LinkChangedError
		require.ErrorAs(t, err, &changed)
		*changed.Current.Replaces = uuid.Nil
		assert.Equal(t, want, stored(), "after a change to the link in a LinkChangedError")
		active, err := s.ActiveLinks(ctx, []config.PlanStructureID{firstPlanID})
		require.NoError(t, err)
		*active[firstPlanID].Replaces = uuid.Nil
		assert.Equal(t, want, stored(), "after a change to the link ActiveLinks returned")
		history := historyOf(t, s, firstPlanID)
		*history[0].EndedAt, *history[1].Replaces = time.Time{}, uuid.Nil
		assert.Equal(t, want, stored(), "after a change to the links LinkHistory returned")
	})

	t.Run("a malformed request is refused by both writes", func(t *testing.T) {
		for name, tc := range map[string]struct {
			edit func(*NewStructureLink)
			want string
		}{
			"an uppercase plan structure ID": {func(l *NewStructureLink) { l.PlanID = "5A000000-0000-4000-8000-000000000001" },
				`plan structure ID "5A000000-0000-4000-8000-000000000001" is not a lowercase hyphenated UUID`},
			"a name for a plan structure ID": {func(l *NewStructureLink) { l.PlanID = "Primary" },
				`plan structure ID "Primary" is not a lowercase hyphenated UUID`},
			"an all-zero plan structure ID": {func(l *NewStructureLink) { l.PlanID = config.PlanStructureID(uuid.Nil.String()) },
				"the plan structure ID is all zeros"},
			"an all-zero saved ID": {func(l *NewStructureLink) { l.SavedID = uuid.Nil }, "the saved structure ID is all zeros"},
			"an unknown kind":      {func(l *NewStructureLink) { l.SavedKind = "tree" }, `unknown saved kind "tree"`},
			"no reason":            {func(l *NewStructureLink) { l.Reason = " \n" }, "the reason is empty after trimming whitespace"},
			"a NUL in the reason":  {func(l *NewStructureLink) { l.Reason = "a\x00b" }, `the reason "a\x00b" holds a NUL byte`},
			"no actor":             {func(l *NewStructureLink) { l.Actor = Actor{} }, "the request has no actor_type"},
			"an actor with no ID":  {func(l *NewStructureLink) { l.Actor.ID = uuid.Nil.String() }, "actor_id is the nil UUID"},
		} {
			t.Run(name, func(t *testing.T) {
				s := newStore(t)
				first := mustLink(t, s, linkTo(firstPlanID, firstTree))
				link, replacement := linkTo(secondPlanID, secondTree), replaceWith(firstTree, secondTree)
				tc.edit(&link)
				tc.edit(&replacement.NewStructureLink)

				_, err := s.Link(ctx, link)
				assert.EqualError(t, err, `link plan structure "`+string(link.PlanID)+`": `+tc.want)
				_, err = s.ReplaceLink(ctx, replacement)
				assert.EqualError(t, err, `replace the link of plan structure "`+string(replacement.PlanID)+`": `+tc.want)

				assert.Equal(t, []StructureLink{first}, historyOf(t, s, firstPlanID))
				assert.Empty(t, historyOf(t, s, secondPlanID))
			})
		}
	})

	t.Run("a replacement needs an expected saved structure other than its own", func(t *testing.T) {
		s := newStore(t)
		first := mustLink(t, s, linkTo(firstPlanID, firstTree))
		prefix := `replace the link of plan structure "` + string(firstPlanID) + `": `

		_, err := s.ReplaceLink(ctx, replaceWith(uuid.Nil, secondTree))
		assert.EqualError(t, err, prefix+"the expected saved structure ID is all zeros")
		_, err = s.ReplaceLink(ctx, replaceWith(firstTree, firstTree))
		assert.EqualError(t, err, prefix+"the replacement and the link it expects both name saved structure "+savedTree)

		assert.Equal(t, []StructureLink{first}, historyOf(t, s, firstPlanID))
	})

	t.Run("a call whose context has ended is refused and writes nothing", func(t *testing.T) {
		s := newStore(t)
		first := mustLink(t, s, linkTo(firstPlanID, firstTree))
		ended, cancel := context.WithCancel(ctx)
		cancel()

		_, err := s.Link(ended, linkTo(secondPlanID, secondTree))
		assert.ErrorIs(t, err, context.Canceled)
		_, err = s.ReplaceLink(ended, replaceWith(firstTree, secondTree))
		assert.ErrorIs(t, err, context.Canceled)
		_, err = s.ActiveLinks(ended, []config.PlanStructureID{firstPlanID})
		assert.ErrorIs(t, err, context.Canceled)
		_, err = s.LinkHistory(ended, firstPlanID)
		assert.ErrorIs(t, err, context.Canceled)

		assert.Equal(t, []StructureLink{first}, historyOf(t, s, firstPlanID))
		assert.Empty(t, historyOf(t, s, secondPlanID))
	})

	t.Run("a read refuses a malformed plan structure ID", func(t *testing.T) {
		s := newStore(t)

		_, err := s.ActiveLinks(ctx, []config.PlanStructureID{firstPlanID, "Primary"})
		assert.EqualError(t, err, `read active links: plan structure ID "Primary" is not a lowercase hyphenated UUID`)
		_, err = s.LinkHistory(ctx, "Primary")
		assert.EqualError(t, err, `read link history: plan structure ID "Primary" is not a lowercase hyphenated UUID`)
	})
}
