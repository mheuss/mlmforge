package networkengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/config"
	"github.com/mlmforge/mlmforge/internal/dec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Valid digests for tests. plan_hash must be "sha256:" plus exactly 64 hex
// digits, enforced both by the table CHECK and by validateRunInput, so short
// stand-ins like "sha256:abc" are rejected everywhere.
var (
	validHash = "sha256:" + strings.Repeat("a", 64)
	otherHash = "sha256:" + strings.Repeat("b", 64)
)

// runCommissionRunStoreSuite is the shared behavioral contract. Both the
// memory and Postgres implementations must pass it identically. newStore
// returns a fresh, empty store on each call.
func runCommissionRunStoreSuite(t *testing.T, newStore func(t *testing.T) CommissionRunStore) {
	t.Helper()

	t.Run("CreateRun then GetRun returns a running run", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		id, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		run, err := s.GetRun(ctx, id)
		if err != nil {
			t.Fatalf("GetRun: %v", err)
		}
		if run.Status != RunStatusRunning {
			t.Fatalf("Status = %q, want running", run.Status)
		}
		if run.PeriodID != "2026-01" || run.PlanHash != validHash {
			t.Fatalf("run = %+v, want period 2026-01 and hash %s", run, validHash)
		}
		if run.CompletedAt != nil || run.VoidedAt != nil || run.SupersededBy != nil {
			t.Fatalf("a new run should have nil completed/voided/superseded, got %+v", run)
		}
		if run.StartedAt.IsZero() {
			t.Fatal("StartedAt should be set")
		}
	})

	t.Run("GetRun on an unknown id returns RunNotFoundError", func(t *testing.T) {
		s := newStore(t)
		_, err := s.GetRun(context.Background(), uuid.New())
		var target *RunNotFoundError
		if !errors.As(err, &target) {
			t.Fatalf("want *RunNotFoundError, got %v", err)
		}
	})

	t.Run("a run's structures and choices read back in plan structure ID order", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()
		in := dropsAndKeeps(t)
		id, err := s.CreateRun(ctx, "2026-01", in)
		require.NoError(t, err)

		for range 2 {
			got, err := s.GetRunStructures(ctx, id)

			require.NoError(t, err)
			require.Len(t, got, 2)
			assert.Equal(t, pairsOn(firstPlanID, "Pairs", secondTree), got[0].ResolvedStructure)
			assert.Equal(t, pairsOn(secondPlanID, "Old pairs", firstTree), got[1].ResolvedStructure)
			assert.Equal(t, []CarryChoice{CarryKeep, CarryDrop}, []CarryChoice{got[0].Carry.Choice, got[1].Carry.Choice})
			unused, dropped := carriedOn(firstTree), carriedOn(firstTree)
			delete(unused.Legs, firstPosition)
			dropped.PlanStructureID, dropped.Name = secondPlanID, "Old pairs"
			assertSameCarryForward(t, []CarriedVolume{got[0].Carry.NotUsed, got[1].Carry.NotUsed}, []CarriedVolume{unused, dropped})
			// Neither change may reach the store.
			got[1].Carry.NotUsed.Legs[firstPosition] = legs("99", "99")
			in.Carry.decided[secondPlanID].NotUsed.Legs[firstPosition] = legs("99", "99")
		}
	})

	t.Run("a run with nothing to choose records no choice", func(t *testing.T) {
		s := newStore(t)
		id, err := s.CreateRun(context.Background(), "2026-01", runWith(validHash))
		require.NoError(t, err)

		got, err := s.GetRunStructures(context.Background(), id)

		require.NoError(t, err)
		require.Len(t, got, 3)
		for _, row := range got {
			assert.Nil(t, row.Carry, row.Name)
		}
	})

	t.Run("GetRunStructures on an unknown id returns RunNotFoundError", func(t *testing.T) {
		_, err := newStore(t).GetRunStructures(context.Background(), uuid.New())

		var notFound *RunNotFoundError
		assert.ErrorAs(t, err, &notFound)
	})

	t.Run("LatestRun returns the period's newest run, voided or not", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()
		none, err := s.LatestRun(ctx, "2026-01")
		require.NoError(t, err)
		require.Nil(t, none)
		first, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		require.NoError(t, err)
		second, err := s.ReplaceRun(ctx, first, runWith(otherHash))
		require.NoError(t, err)
		_, err = s.CreateRun(ctx, "2026-02", runWith(validHash))
		require.NoError(t, err)
		require.NoError(t, s.VoidRun(ctx, second))

		got, err := s.LatestRun(ctx, "2026-01")

		require.NoError(t, err)
		assert.Equal(t, second, got.ID)
		assert.Equal(t, RunStatusVoided, got.Status)
		old, err := s.GetRun(ctx, first)
		require.NoError(t, err)
		assert.Greater(t, got.RunNumber, old.RunNumber)
	})

	t.Run("a run with no structures is refused, and ReplaceRun leaves the old run alone", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()
		empty := RunInputs{PlanHash: validHash}
		_, err := s.CreateRun(ctx, "2026-01", empty)
		require.ErrorContains(t, err, "the set of structures is empty")
		old, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		require.NoError(t, err)

		_, err = s.ReplaceRun(ctx, old, empty)

		require.ErrorContains(t, err, "the set of structures is empty")
		active, err := s.GetActiveRun(ctx, "2026-01")
		require.NoError(t, err)
		assert.Equal(t, old, active.ID)
	})

	t.Run("a run on another saved structure than before is refused until accepted", func(t *testing.T) {
		on := func(saved uuid.UUID) RunInputs {
			return runOf(validHash, runOn(t, pairsOn(firstPlanID, "Pairs", saved)))
		}
		accepted := func(in RunInputs) RunInputs {
			in.AcceptChangedStructures = true
			return in
		}
		for name, voidFirst := range map[string]bool{"ReplaceRun": false, "CreateRun after a void": true} {
			t.Run(name, func(t *testing.T) {
				s := newStore(t)
				ctx := context.Background()
				latest, err := s.CreateRun(ctx, "2026-01", on(firstTree))
				require.NoError(t, err)
				rerun := func(in RunInputs) (uuid.UUID, error) {
					if voidFirst {
						require.NoError(t, s.VoidRun(ctx, latest))
						return s.CreateRun(ctx, "2026-01", in)
					}
					return s.ReplaceRun(ctx, latest, in)
				}

				_, err = rerun(on(secondTree))

				assert.Equal(t, &StructuresChangedError{PeriodID: "2026-01", RunID: latest, Changes: []SavedStructureChange{
					{PlanID: firstPlanID, Name: "Pairs", RunID: latest, Before: firstTree, Now: secondTree}}}, err)
				active, err := s.GetActiveRun(ctx, "2026-01")
				require.NoError(t, err)
				assert.Equal(t, voidFirst, active == nil, "a refusal changes no run")

				first := latest
				latest, err = rerun(accepted(on(secondTree)))
				require.NoError(t, err)
				for run, saved := range map[uuid.UUID]uuid.UUID{first: firstTree, latest: secondTree} {
					rows, err := s.GetRunStructures(ctx, run)
					require.NoError(t, err)
					require.Len(t, rows, 1)
					assert.Equal(t, saved, rows[0].SavedID, "each run keeps its own record")
				}
				_, err = rerun(on(secondTree))
				assert.NoError(t, err, "the accepted run is now the last use")
			})
		}
	})

	t.Run("a rerun may add and remove structures", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()
		first, err := s.CreateRun(ctx, "2026-01", runOf(validHash, runOn(t,
			pairsOn(firstPlanID, "Pairs", firstTree), pairsOn(planIDOf("removed"), "Removed", firstTree))))
		require.NoError(t, err)

		_, err = s.ReplaceRun(ctx, first, runOf(validHash, runOn(t,
			pairsOn(firstPlanID, "Pairs", firstTree), pairsOn(secondPlanID, "New", secondTree))))

		assert.NoError(t, err)
	})

	t.Run("a structure that comes back is compared with the run that last used it", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()
		both := func(saved uuid.UUID) RunInputs {
			return runOf(validHash, runOn(t, pairsOn(firstPlanID, "Pairs", saved), pairsOn(secondPlanID, "More pairs", firstTree)))
		}
		_, err := s.CreateRun(ctx, "2026-02", both(secondTree))
		require.NoError(t, err)
		none, err := s.LastUses(ctx, "2026-01")
		require.NoError(t, err)
		assert.Empty(t, none)
		first, err := s.CreateRun(ctx, "2026-01", both(firstTree))
		require.NoError(t, err)
		second, err := s.ReplaceRun(ctx, first, runOf(validHash, runOn(t, pairsOn(secondPlanID, "More pairs", firstTree))))
		require.NoError(t, err)
		uses, err := s.LastUses(ctx, "2026-01")
		require.NoError(t, err)
		assert.Equal(t, StructureUses{firstPlanID: {RunID: first, SavedID: firstTree}, secondPlanID: {RunID: second, SavedID: firstTree}}, uses)

		_, err = s.ReplaceRun(ctx, second, both(secondTree))

		assert.Equal(t, &StructuresChangedError{PeriodID: "2026-01", RunID: second, Changes: []SavedStructureChange{
			{PlanID: firstPlanID, Name: "Pairs", RunID: first, Before: firstTree, Now: secondTree}}}, err)

		accepted := both(secondTree)
		accepted.AcceptChangedStructures = true
		third, err := s.ReplaceRun(ctx, second, accepted)
		require.NoError(t, err)
		_, err = s.ReplaceRun(ctx, third, both(firstTree))
		assert.Equal(t, &StructuresChangedError{PeriodID: "2026-01", RunID: third, Changes: []SavedStructureChange{
			{PlanID: firstPlanID, Name: "Pairs", RunID: third, Before: secondTree, Now: firstTree}}}, err)
		_, err = s.ReplaceRun(ctx, third, both(secondTree))
		assert.NoError(t, err)
	})

	t.Run("a run that only dropped a structure's volume did not use it", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()
		first, err := s.CreateRun(ctx, "2026-01", runOf(validHash, runOn(t,
			pairsOn(firstPlanID, "Pairs", secondTree), pairsOn(secondPlanID, "Old pairs", secondTree))))
		require.NoError(t, err)
		second, err := s.ReplaceRun(ctx, first, dropsAndKeeps(t))
		require.NoError(t, err)

		_, err = s.ReplaceRun(ctx, second, runOf(validHash, runOn(t,
			pairsOn(firstPlanID, "Pairs", secondTree), pairsOn(secondPlanID, "Old pairs", firstTree))))

		assert.Equal(t, &StructuresChangedError{PeriodID: "2026-01", RunID: second, Changes: []SavedStructureChange{
			{PlanID: secondPlanID, Name: "Old pairs", RunID: first, Before: secondTree, Now: firstTree}}}, err)
	})

	t.Run("a period with an active run reports that run before any changed structure", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()
		_, err := s.CreateRun(ctx, "2026-01", runOf(validHash, runOn(t, pairsOn(firstPlanID, "Pairs", firstTree))))
		require.NoError(t, err)

		_, err = s.CreateRun(ctx, "2026-01", runOf(validHash, runOn(t, pairsOn(firstPlanID, "Pairs", secondTree))))

		var live *LiveRunExistsError
		assert.ErrorAs(t, err, &live)
	})

	t.Run("NameMoves compares with the run that counts of the period before", func(t *testing.T) {
		const jan, feb, mar = "2026-01", "2026-02", "2026-03"
		// Each step runs a period with "Pairs" on an ID, or voids its active run.
		type step struct {
			period string
			pairs  config.PlanStructureID
			void   bool
		}
		// with is the number of the step that made the run compared with, or -1.
		type answer struct {
			with  int
			moves []NameMove
		}
		thirdPlanID := planIDOf("third")
		moved := func(before, now config.PlanStructureID) []NameMove {
			return []NameMove{{Name: "Pairs", Before: before, Now: now}}
		}
		for name, tc := range map[string]struct {
			steps []step
			// want is by the number of the step that made the run.
			want map[int]answer
		}{
			"the first period has nothing to compare with": {
				[]step{{period: jan, pairs: firstPlanID}, {period: jan, pairs: secondPlanID}},
				map[int]answer{0: {-1, nil}, 1: {-1, nil}}},
			"nothing moved": {
				[]step{{period: jan, pairs: firstPlanID}, {period: feb, pairs: firstPlanID}},
				map[int]answer{1: {0, nil}}},
			"a voided run and the run made again after it": {
				[]step{{period: jan, pairs: firstPlanID}, {period: feb, pairs: secondPlanID}, {period: feb, void: true}, {period: feb, pairs: secondPlanID}},
				map[int]answer{1: {0, moved(firstPlanID, secondPlanID)}, 3: {0, moved(firstPlanID, secondPlanID)}}},
			"a run made again after a later period ran": {
				[]step{{period: jan, pairs: firstPlanID}, {period: feb, pairs: secondPlanID}, {period: mar, pairs: thirdPlanID}, {period: feb, void: true}, {period: feb, pairs: secondPlanID}},
				map[int]answer{1: {0, moved(firstPlanID, secondPlanID)}, 4: {0, moved(firstPlanID, secondPlanID)}, 2: {4, moved(secondPlanID, thirdPlanID)}}},
			"both periods made again, the earlier one first": {
				[]step{{period: jan, pairs: firstPlanID}, {period: feb, pairs: secondPlanID}, {period: jan, pairs: thirdPlanID}, {period: feb, pairs: secondPlanID}},
				map[int]answer{2: {-1, nil}, 3: {2, moved(thirdPlanID, secondPlanID)}}},
			"the only earlier period has only voided runs": {
				[]step{{period: jan, pairs: firstPlanID}, {period: jan, void: true}, {period: feb, pairs: secondPlanID}},
				map[int]answer{2: {-1, nil}}},
			"the period before has only voided runs, and one before it does not": {
				[]step{{period: jan, pairs: firstPlanID}, {period: feb, pairs: secondPlanID}, {period: feb, void: true}, {period: mar, pairs: thirdPlanID}},
				map[int]answer{1: {0, moved(firstPlanID, secondPlanID)}, 3: {0, moved(firstPlanID, thirdPlanID)}}},
			"periods are in the order of their first runs, and not of their names": {
				[]step{{period: feb, pairs: firstPlanID}, {period: jan, pairs: secondPlanID}, {period: mar, pairs: thirdPlanID}},
				map[int]answer{1: {0, moved(firstPlanID, secondPlanID)}, 2: {1, moved(secondPlanID, thirdPlanID)}}},
		} {
			t.Run(name, func(t *testing.T) {
				s := newStore(t)
				ctx := context.Background()
				runs := make([]uuid.UUID, len(tc.steps))
				for i, step := range tc.steps {
					active, err := s.GetActiveRun(ctx, step.period)
					require.NoError(t, err)
					in := runOf(validHash, runOn(t, pairsOn(step.pairs, "Pairs", firstTree)))
					switch {
					case step.void:
						err = s.VoidRun(ctx, active.ID)
					case active != nil:
						runs[i], err = s.ReplaceRun(ctx, active.ID, in)
					default:
						runs[i], err = s.CreateRun(ctx, step.period, in)
					}
					require.NoError(t, err)
				}
				for i, want := range tc.want {
					got, err := s.NameMoves(ctx, runs[i])

					require.NoError(t, err)
					expected := NameComparison{Moves: want.moves}
					if want.with >= 0 {
						expected.ComparedWith = &runs[want.with]
					}
					assert.Equal(t, expected, got, "the run of step %d", i)
				}
			})
		}
	})

	t.Run("NameMoves refuses a run that does not exist", func(t *testing.T) {
		_, err := newStore(t).NameMoves(context.Background(), uuid.New())

		var notFound *RunNotFoundError
		assert.ErrorAs(t, err, &notFound)
	})

	t.Run("NameMoves reports no move for a new name or a removed structure's name", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()
		first, err := s.CreateRun(ctx, "2026-01", dropsAndKeeps(t))
		require.NoError(t, err)
		id, err := s.CreateRun(ctx, "2026-02", runOf(validHash, runOn(t,
			pairsOn(planIDOf("new"), "Old pairs", firstTree), pairsOn(firstPlanID, "New name", firstTree))))
		require.NoError(t, err)

		got, err := s.NameMoves(ctx, id)

		require.NoError(t, err)
		assert.Equal(t, NameComparison{ComparedWith: &first}, got)
	})

	t.Run("CreateRun rejects malformed input", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		if _, err := s.CreateRun(ctx, "", runWith(validHash)); err == nil {
			t.Fatal("an empty period should be rejected")
		}
		if _, err := s.CreateRun(ctx, "2026-01", runWith("sha256:anything")); err == nil {
			t.Fatal("a malformed plan hash should be rejected")
		}
		// TEXT cannot hold these, so Postgres rejects with SQLSTATE 22021.
		// period_id is caller-supplied, so a memory store accepting them
		// would diverge on input a caller can actually produce.
		if _, err := s.CreateRun(ctx, "2026\x0001", runWith(validHash)); err == nil {
			t.Fatal("a NUL byte in the period should be rejected")
		}
		if _, err := s.CreateRun(ctx, "2026\xff01", runWith(validHash)); err == nil {
			t.Fatal("invalid UTF-8 in the period should be rejected")
		}
	})

	t.Run("a second run for the same period is rejected with the winner's id", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		first, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("first CreateRun: %v", err)
		}
		_, err = s.CreateRun(ctx, "2026-01", runWith(otherHash))
		var target *LiveRunExistsError
		if !errors.As(err, &target) {
			t.Fatalf("want *LiveRunExistsError, got %v", err)
		}
		if target.ExistingRunID != first {
			t.Fatalf("ExistingRunID = %s, want %s", target.ExistingRunID, first)
		}
	})

	// A complete run still holds its period. This is what forces ReplaceRun
	// to void before inserting.
	t.Run("a completed run still blocks the period", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		first, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		if err := s.CompleteRun(ctx, first, nil); err != nil {
			t.Fatalf("CompleteRun: %v", err)
		}
		_, err = s.CreateRun(ctx, "2026-01", runWith(otherHash))
		var target *LiveRunExistsError
		if !errors.As(err, &target) {
			t.Fatalf("want *LiveRunExistsError, got %v", err)
		}
	})

	t.Run("different periods do not collide", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		if _, err := s.CreateRun(ctx, "2026-01", runWith(validHash)); err != nil {
			t.Fatalf("first: %v", err)
		}
		if _, err := s.CreateRun(ctx, "2026-02", runWith(validHash)); err != nil {
			t.Fatalf("second period should be allowed, got: %v", err)
		}
	})

	t.Run("GetActiveRun finds a running run and returns nil for an unknown period", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		id, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		active, err := s.GetActiveRun(ctx, "2026-01")
		if err != nil {
			t.Fatalf("GetActiveRun: %v", err)
		}
		if active == nil || active.ID != id {
			t.Fatalf("GetActiveRun = %+v, want run %s", active, id)
		}

		none, err := s.GetActiveRun(ctx, "2099-12")
		if err != nil {
			t.Fatalf("GetActiveRun on an unknown period should not error, got: %v", err)
		}
		if none != nil {
			t.Fatalf("want nil for a period with no run, got %+v", none)
		}
	})

	t.Run("CompleteRun sets status and completed_at", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		id, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		if err := s.CompleteRun(ctx, id, nil); err != nil {
			t.Fatalf("CompleteRun: %v", err)
		}
		run, err := s.GetRun(ctx, id)
		if err != nil {
			t.Fatalf("GetRun: %v", err)
		}
		if run.Status != RunStatusComplete {
			t.Fatalf("Status = %q, want complete", run.Status)
		}
		if run.CompletedAt == nil {
			t.Fatal("CompletedAt should be set after CompleteRun")
		}
	})

	t.Run("CompleteRun on an unknown id returns RunNotFoundError", func(t *testing.T) {
		s := newStore(t)
		err := s.CompleteRun(context.Background(), uuid.New(), nil)
		var target *RunNotFoundError
		if !errors.As(err, &target) {
			t.Fatalf("want *RunNotFoundError, got %v", err)
		}
	})

	// Compare parsed values, never raw bytes. A store may normalize the JSON on
	// write.
	t.Run("CompleteRun round-trips carry-forward values", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()
		id, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		require.NoError(t, err)

		require.NoError(t, s.CompleteRun(ctx, id, carriedByRunWith(t)))

		run, err := s.GetRun(ctx, id)
		require.NoError(t, err)
		got, err := ParseCarryForward(run.CarryForward)
		require.NoError(t, err)
		want, err := ParseCarryForward(carriedByRunWith(t))
		require.NoError(t, err)
		require.Len(t, want, 1)
		assertSameCarryForward(t, got, want)
	})

	t.Run("CompleteRun refuses volume that the run's structures do not account for", func(t *testing.T) {
		on := func(id config.PlanStructureID, saved uuid.UUID) CarriedVolume {
			c := carriedOn(saved)
			c.PlanStructureID = id
			return c
		}
		binary, primary := planIDOf("binary"), planIDOf("primary")
		named := func(id config.PlanStructureID, name string, saved uuid.UUID) CarriedVolume {
			c := on(id, saved)
			c.Name = name
			return c
		}
		oneTree := runOf(validHash, runOn(t, pairsOn(firstPlanID, "Pairs", firstTree), pairsOn(secondPlanID, "Capped", firstTree)))
		for _, tc := range []struct {
			name    string
			run     RunInputs
			carried []CarriedVolume
			want    string
		}{
			{"on another saved structure", runWith(validHash), []CarriedVolume{on(binary, firstTree)},
				string(binary) + ": it is on saved structure " + firstTree.String() + ", and the run used " + secondTree.String()},
			{"for a structure the run did not record", runWith(validHash), []CarriedVolume{on(firstPlanID, secondTree)},
				string(firstPlanID) + ": the run did not record that plan structure"},
			{"for a structure the run only dropped volume for", dropsAndKeeps(t), []CarriedVolume{on(secondPlanID, firstTree)},
				string(secondPlanID) + ": the run recorded only dropped volume for it"},
			{"for a structure that is not a binary tree", runWith(validHash), []CarriedVolume{on(primary, firstTree)},
				string(primary) + ": the run used a unilevel_tree for it, want a binary_tree"},
			{"with the IDs of two structures on one saved tree swapped", oneTree, []CarriedVolume{named(secondPlanID, "Pairs", firstTree), named(firstPlanID, "Capped", firstTree)},
				string(firstPlanID) + `: it is named "Capped", and the run recorded the name "Pairs"`},
			{"when only the second of two entries is wrong", dropsAndKeeps(t), []CarriedVolume{on(firstPlanID, secondTree), on(secondPlanID, firstTree)},
				string(secondPlanID) + ": the run recorded only dropped volume for it"},
			{"when only the first of two entries is wrong", runWith(validHash), []CarriedVolume{named(binary, "binary", secondTree), on(primary, firstTree)},
				string(primary) + ": the run used a unilevel_tree for it, want a binary_tree"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s := newStore(t)
				ctx := context.Background()
				id, err := s.CreateRun(ctx, "2026-01", tc.run)
				require.NoError(t, err)
				carried, err := CarryForwardFrom(tc.carried)
				require.NoError(t, err)

				err = s.CompleteRun(ctx, id, carried)

				require.ErrorContains(t, err, "complete commission run "+id.String()+": the carried volume of plan structure "+tc.want)
				run, err := s.GetRun(ctx, id)
				require.NoError(t, err)
				assert.Equal(t, RunStatusRunning, run.Status)
				assert.Nil(t, run.CarryForward)
				assert.NoError(t, s.CompleteRun(ctx, id, nil), "the run can still be completed")
			})
		}
	})

	t.Run("CompleteRun accepts volume on the saved structure that a kept choice moved to", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()
		id, err := s.CreateRun(ctx, "2026-01", dropsAndKeeps(t))
		require.NoError(t, err)
		carried, err := CarryForwardFrom([]CarriedVolume{carriedOn(secondTree)})
		require.NoError(t, err)

		assert.NoError(t, s.CompleteRun(ctx, id, carried))
	})

	t.Run("CompleteRun refuses a carry-forward it cannot read", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()
		id, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		require.NoError(t, err)

		err = s.CompleteRun(ctx, id, json.RawMessage(`{"v":1}`))

		require.ErrorContains(t, err, "complete commission run "+id.String()+": carry_forward: version 1")
		require.ErrorContains(t, s.CompleteRun(ctx, id, json.RawMessage(`[1,2]`)),
			"complete commission run "+id.String()+": carry_forward must be a JSON object")
	})

	t.Run("CompleteRun reports the run's state before a problem with its volume", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()
		wrong, err := CarryForwardFrom([]CarriedVolume{carriedOn(firstTree)})
		require.NoError(t, err)
		id, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		require.NoError(t, err)
		require.ErrorContains(t, s.CompleteRun(ctx, id, wrong), "did not record", "control: the volume is wrong")
		require.NoError(t, s.CompleteRun(ctx, id, nil))
		unknown := uuid.New()

		for _, carried := range []json.RawMessage{wrong, json.RawMessage(`[1,2]`)} {
			assert.Equal(t, &RunNotFoundError{RunID: unknown}, s.CompleteRun(ctx, unknown, carried))
			assert.Equal(t, &RunNotRunningError{RunID: id, Status: RunStatusComplete}, s.CompleteRun(ctx, id, carried))
		}
		require.NoError(t, s.VoidRun(ctx, id))
		assert.Equal(t, &RunNotRunningError{RunID: id, Status: RunStatusVoided}, s.CompleteRun(ctx, id, wrong))
	})

	t.Run("CompleteRun accepts a nil carry-forward", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		id, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		if err := s.CompleteRun(ctx, id, nil); err != nil {
			t.Fatalf("CompleteRun with nil carry-forward: %v", err)
		}
		run, err := s.GetRun(ctx, id)
		if err != nil {
			t.Fatalf("GetRun: %v", err)
		}
		if run.CarryForward != nil {
			t.Fatalf("CarryForward = %#v, want nil", run.CarryForward)
		}
	})

	// A returned run is the caller's. Postgres scans fresh values on every
	// read, so a store handing back its own pointers would let a caller
	// rewrite persisted state through a value it was merely shown.
	t.Run("mutating a returned run does not change the store", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		oldID, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		if err := s.CompleteRun(ctx, oldID, carriedByRunWith(t)); err != nil {
			t.Fatalf("CompleteRun: %v", err)
		}
		newID, err := s.ReplaceRun(ctx, oldID, runWith(otherHash))
		if err != nil {
			t.Fatalf("ReplaceRun: %v", err)
		}

		got, err := s.GetRun(ctx, oldID)
		if err != nil {
			t.Fatalf("GetRun: %v", err)
		}
		if got.CompletedAt == nil || got.VoidedAt == nil || got.SupersededBy == nil ||
			len(got.CarryForward) < 3 {
			t.Fatalf("need all four reference fields populated to test aliasing, got %+v", got)
		}
		poison := time.Unix(0, 0).UTC()
		*got.CompletedAt = poison
		*got.VoidedAt = poison
		*got.SupersededBy = uuid.Nil
		got.CarryForward[2] = 'X'

		again, err := s.GetRun(ctx, oldID)
		if err != nil {
			t.Fatalf("second GetRun: %v", err)
		}
		// Guard before dereferencing. A nil here would panic and take the
		// whole test binary down, hiding every later subtest — the worst
		// failure mode for the implementation this suite is meant to serve.
		if again.CompletedAt == nil || again.VoidedAt == nil || again.SupersededBy == nil {
			t.Fatalf("the second read lost a field the first one had: %+v", again)
		}
		if again.CompletedAt.Equal(poison) {
			t.Error("CompletedAt is aliased to store state")
		}
		if again.VoidedAt.Equal(poison) {
			t.Error("VoidedAt is aliased to store state")
		}
		if *again.SupersededBy != newID {
			t.Errorf("SupersededBy = %v, want %s; it is aliased to store state", again.SupersededBy, newID)
		}
		// Parsed, not byte-compared. Postgres normalizes JSONB on read, so
		// `{"v":2}` comes back as `{"v": 2}`.
		var parsed map[string]any
		if err := json.Unmarshal(again.CarryForward, &parsed); err != nil {
			t.Fatalf("stored carry-forward is not readable JSON: %v", err)
		}
		if parsed["v"] != float64(2) {
			t.Errorf("CarryForward = %s, want key \"v\"; it is aliased to store state", again.CarryForward)
		}
	})

	// The mirror of the case above, on the write side. A store that keeps the
	// caller's slice lets a later mutation rewrite persisted state. Postgres
	// copies the bytes on write, so it satisfies this for free.
	t.Run("mutating the carry-forward passed to CompleteRun does not change the store", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		id, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		cf := carriedByRunWith(t)
		if err := s.CompleteRun(ctx, id, cf); err != nil {
			t.Fatalf("CompleteRun: %v", err)
		}
		cf[2] = 'X'

		run, err := s.GetRun(ctx, id)
		if err != nil {
			t.Fatalf("GetRun: %v", err)
		}
		var got map[string]any
		if err := json.Unmarshal(run.CarryForward, &got); err != nil {
			t.Fatalf("stored carry-forward is not readable JSON: %v", err)
		}
		if _, ok := got["v"]; !ok {
			t.Errorf("stored carry-forward = %s, want key \"v\"; the store kept the caller's slice",
				run.CarryForward)
		}
	})

	// An empty non-nil slice means the same as nil, and must read back as
	// nil. Postgres stores it as NULL and returns nil; a memory store that
	// preserved the empty slice would disagree on a value this suite
	// compares.
	t.Run("an empty carry-forward reads back as nil", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		id, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		if err := s.CompleteRun(ctx, id, json.RawMessage{}); err != nil {
			t.Fatalf("CompleteRun with an empty carry-forward: %v", err)
		}
		run, err := s.GetRun(ctx, id)
		if err != nil {
			t.Fatalf("GetRun: %v", err)
		}
		if run.CarryForward != nil {
			t.Fatalf("CarryForward = %#v, want nil", run.CarryForward)
		}
	})

	t.Run("CompleteRun rejects a non-object carry-forward", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		id, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		if err := s.CompleteRun(ctx, id, json.RawMessage(`[1,2]`)); err == nil {
			t.Fatal("an array carry-forward should be rejected")
		}
		if err := s.CompleteRun(ctx, id, json.RawMessage(`null`)); err == nil {
			t.Fatal("a JSON null carry-forward should be rejected")
		}
		// Without this the test passes even if the first call wrongly
		// completed the run: the second would then fail as not-running, which
		// is still a non-nil error.
		run, err := s.GetRun(ctx, id)
		if err != nil {
			t.Fatalf("GetRun: %v", err)
		}
		if run.Status != RunStatusRunning {
			t.Fatalf("Status = %q, want the rejected calls to have left it running", run.Status)
		}
	})

	// BR2 and NFR5. Sequential calls would pass even with a naive
	// read-then-write.
	t.Run("concurrent CreateRun yields exactly one winner", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		const racers = 8
		var wg sync.WaitGroup
		ids := make([]uuid.UUID, racers)
		errs := make([]error, racers)

		wg.Add(racers)
		for i := 0; i < racers; i++ {
			go func(i int) {
				defer wg.Done()
				ids[i], errs[i] = s.CreateRun(ctx, "2026-01", runWith(validHash))
			}(i)
		}
		wg.Wait()

		var winners []uuid.UUID
		var losers int
		for i := 0; i < racers; i++ {
			if errs[i] == nil {
				winners = append(winners, ids[i])
				continue
			}
			var target *LiveRunExistsError
			if !errors.As(errs[i], &target) {
				t.Fatalf("racer %d: want *LiveRunExistsError, got %v", i, errs[i])
			}
			losers++
		}
		if len(winners) != 1 {
			t.Fatalf("got %d winners, want exactly 1", len(winners))
		}
		if losers != racers-1 {
			t.Fatalf("got %d losers, want %d", losers, racers-1)
		}

		// Every loser must point at the same winning run, which is what makes
		// the error recoverable rather than merely informative.
		for i := 0; i < racers; i++ {
			var target *LiveRunExistsError
			if errors.As(errs[i], &target) && target.ExistingRunID != winners[0] {
				t.Fatalf("racer %d points at %s, want the winner %s",
					i, target.ExistingRunID, winners[0])
			}
		}
	})

	t.Run("CompleteRun twice returns RunNotRunningError", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		id, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		if err := s.CompleteRun(ctx, id, nil); err != nil {
			t.Fatalf("first CompleteRun: %v", err)
		}
		err = s.CompleteRun(ctx, id, nil)
		var target *RunNotRunningError
		if !errors.As(err, &target) {
			t.Fatalf("want *RunNotRunningError, got %v", err)
		}
		if target.Status != RunStatusComplete {
			t.Fatalf("Status = %q, want complete", target.Status)
		}
	})

	t.Run("VoidRun on a completed run keeps completed_at", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		id, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		if err := s.CompleteRun(ctx, id, nil); err != nil {
			t.Fatalf("CompleteRun: %v", err)
		}
		if err := s.VoidRun(ctx, id); err != nil {
			t.Fatalf("VoidRun: %v", err)
		}
		run, err := s.GetRun(ctx, id)
		if err != nil {
			t.Fatalf("GetRun: %v", err)
		}
		if run.Status != RunStatusVoided {
			t.Fatalf("Status = %q, want voided", run.Status)
		}
		if run.CompletedAt == nil {
			t.Fatal("voiding must not erase completed_at")
		}
		if run.VoidedAt == nil {
			t.Fatal("VoidedAt should be set")
		}
		if run.SupersededBy != nil {
			t.Fatal("SupersededBy should stay nil when voiding without a replacement")
		}
	})

	t.Run("VoidRun is idempotent", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		id, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		if err := s.VoidRun(ctx, id); err != nil {
			t.Fatalf("first VoidRun: %v", err)
		}
		if err := s.VoidRun(ctx, id); err != nil {
			t.Fatalf("second VoidRun should be a no-op, got: %v", err)
		}
	})

	t.Run("VoidRun on an unknown id returns RunNotFoundError", func(t *testing.T) {
		s := newStore(t)
		err := s.VoidRun(context.Background(), uuid.New())
		var target *RunNotFoundError
		if !errors.As(err, &target) {
			t.Fatalf("want *RunNotFoundError, got %v", err)
		}
	})

	t.Run("voiding frees the period for a new run", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		id, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		if err := s.VoidRun(ctx, id); err != nil {
			t.Fatalf("VoidRun: %v", err)
		}
		if _, err := s.CreateRun(ctx, "2026-01", runWith(otherHash)); err != nil {
			t.Fatalf("CreateRun after voiding should succeed, got: %v", err)
		}
		active, err := s.GetActiveRun(ctx, "2026-01")
		if err != nil {
			t.Fatalf("GetActiveRun: %v", err)
		}
		if active == nil || active.ID == id {
			t.Fatalf("GetActiveRun should return the new run, got %+v", active)
		}
	})

	t.Run("ReplaceRun voids the old run and links it to the new one", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		oldID, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		if err := s.CompleteRun(ctx, oldID, nil); err != nil {
			t.Fatalf("CompleteRun: %v", err)
		}
		newID, err := s.ReplaceRun(ctx, oldID, runWith(otherHash))
		if err != nil {
			t.Fatalf("ReplaceRun: %v", err)
		}
		if newID == oldID {
			t.Fatal("ReplaceRun must mint a new run id")
		}

		old, err := s.GetRun(ctx, oldID)
		if err != nil {
			t.Fatalf("GetRun old: %v", err)
		}
		if old.Status != RunStatusVoided {
			t.Fatalf("old.Status = %q, want voided", old.Status)
		}
		if old.SupersededBy == nil || *old.SupersededBy != newID {
			t.Fatalf("old.SupersededBy = %v, want %s", old.SupersededBy, newID)
		}
		if old.CompletedAt == nil {
			t.Fatal("ReplaceRun must not erase the old run's completed_at")
		}
		if old.VoidedAt == nil {
			t.Fatal("VoidedAt should be set on the replaced run")
		}

		fresh, err := s.GetRun(ctx, newID)
		if err != nil {
			t.Fatalf("GetRun new: %v", err)
		}
		if fresh.Status != RunStatusRunning {
			t.Fatalf("new.Status = %q, want running", fresh.Status)
		}
		if fresh.PeriodID != "2026-01" {
			t.Fatalf("new.PeriodID = %q, want the old run's period", fresh.PeriodID)
		}
		if fresh.PlanHash != otherHash {
			t.Fatalf("new.PlanHash = %q, want %s", fresh.PlanHash, otherHash)
		}
	})

	// A run's lifecycle has to read forward. If the replacement's start is
	// stamped before the old run's void, anyone reconstructing the sequence
	// from timestamps sees the successor beginning before its predecessor
	// ended — in a table that exists to be an audit record.
	t.Run("the replacement starts no earlier than the old run was voided", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		oldID, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		newID, err := s.ReplaceRun(ctx, oldID, runWith(otherHash))
		if err != nil {
			t.Fatalf("ReplaceRun: %v", err)
		}

		old, err := s.GetRun(ctx, oldID)
		if err != nil {
			t.Fatalf("GetRun old: %v", err)
		}
		fresh, err := s.GetRun(ctx, newID)
		if err != nil {
			t.Fatalf("GetRun new: %v", err)
		}
		if old.VoidedAt == nil {
			t.Fatal("the replaced run should carry VoidedAt")
		}
		if fresh.StartedAt.Before(*old.VoidedAt) {
			t.Errorf("replacement StartedAt %v precedes the old run's VoidedAt %v by %v",
				fresh.StartedAt, *old.VoidedAt, old.VoidedAt.Sub(fresh.StartedAt))
		}
	})

	// The one-active-run invariant under a real race.
	t.Run("concurrent ReplaceRun yields exactly one winner", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		oldID, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}

		const racers = 6
		var wg sync.WaitGroup
		ids := make([]uuid.UUID, racers)
		errs := make([]error, racers)
		wg.Add(racers)
		for i := 0; i < racers; i++ {
			go func(i int) {
				defer wg.Done()
				ids[i], errs[i] = s.ReplaceRun(ctx, oldID, runWith(otherHash))
			}(i)
		}
		wg.Wait()

		var winners []uuid.UUID
		for i := 0; i < racers; i++ {
			if errs[i] == nil {
				winners = append(winners, ids[i])
				continue
			}
			// Every loser must lose the documented way. A raw driver error
			// here means the typed contract does not hold under contention.
			var target *RunNotRunningError
			if !errors.As(errs[i], &target) {
				t.Errorf("racer %d: want *RunNotRunningError, got %v", i, errs[i])
			}
		}
		if len(winners) != 1 {
			t.Fatalf("got %d winners, want exactly 1", len(winners))
		}

		// The period must hold exactly the winner, and the old run must point
		// at it.
		active, err := s.GetActiveRun(ctx, "2026-01")
		if err != nil {
			t.Fatalf("GetActiveRun: %v", err)
		}
		if active == nil || active.ID != winners[0] {
			t.Fatalf("GetActiveRun = %+v, want the winning replacement %s", active, winners[0])
		}
		old, err := s.GetRun(ctx, oldID)
		if err != nil {
			t.Fatalf("GetRun old: %v", err)
		}
		if old.SupersededBy == nil || *old.SupersededBy != winners[0] {
			t.Fatalf("old.SupersededBy = %v, want the winner %s", old.SupersededBy, winners[0])
		}
	})

	t.Run("ReplaceRun works on a running run", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		oldID, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		if _, err := s.ReplaceRun(ctx, oldID, runWith(otherHash)); err != nil {
			t.Fatalf("ReplaceRun on a running run should succeed, got: %v", err)
		}
	})

	// ReplaceRun accepts running or complete, so the error must say so.
	// Reporting a bare "not running" against a voided run would tell an
	// operator the wrong requirement.
	t.Run("ReplaceRun on an already-voided run names both allowed states", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		oldID, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		if err := s.VoidRun(ctx, oldID); err != nil {
			t.Fatalf("VoidRun: %v", err)
		}
		_, err = s.ReplaceRun(ctx, oldID, runWith(otherHash))
		var target *RunNotRunningError
		if !errors.As(err, &target) {
			t.Fatalf("want *RunNotRunningError, got %v", err)
		}
		if target.Status != RunStatusVoided {
			t.Fatalf("Status = %q, want voided", target.Status)
		}
		// Assert the structured field, not the rendered message. Allowed is
		// what the Postgres implementation must also populate; the wording is
		// pinned once in the errors test.
		want := []CommissionRunStatus{RunStatusRunning, RunStatusComplete}
		if !slices.Equal(target.Allowed, want) {
			t.Fatalf("Allowed = %v, want %v", target.Allowed, want)
		}
	})

	// A bad hash must be rejected before anything mutates, or the old run
	// ends up voided with no replacement and the period is left empty.
	t.Run("ReplaceRun with a bad hash leaves the old run intact", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		oldID, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		if _, err := s.ReplaceRun(ctx, oldID, runWith("sha256:anything")); err == nil {
			t.Fatal("a malformed plan hash should be rejected")
		}
		old, err := s.GetRun(ctx, oldID)
		if err != nil {
			t.Fatalf("GetRun: %v", err)
		}
		if old.Status != RunStatusRunning {
			t.Fatalf("old.Status = %q, want the run left untouched as running", old.Status)
		}
		active, err := s.GetActiveRun(ctx, "2026-01")
		if err != nil {
			t.Fatalf("GetActiveRun: %v", err)
		}
		if active == nil || active.ID != oldID {
			t.Fatalf("the period should still hold the original run, got %+v", active)
		}
	})

	t.Run("ReplaceRun on an unknown id returns RunNotFoundError", func(t *testing.T) {
		s := newStore(t)
		_, err := s.ReplaceRun(context.Background(), uuid.New(), runWith(otherHash))
		var target *RunNotFoundError
		if !errors.As(err, &target) {
			t.Fatalf("want *RunNotFoundError, got %v", err)
		}
	})

	// Both inputs bad at once. Every other ReplaceRun error case varies one
	// input, so neither reaches the combination — and the two stores check in
	// different orders unless pinned. Postgres must validate the hash before
	// opening its transaction, so the hash error is the one both must give.
	t.Run("ReplaceRun rejects a bad hash before an unknown id", func(t *testing.T) {
		s := newStore(t)
		_, err := s.ReplaceRun(context.Background(), uuid.New(), runWith("sha256:anything"))
		if err == nil {
			t.Fatal("expected an error")
		}
		var notFound *RunNotFoundError
		if errors.As(err, &notFound) {
			t.Fatalf("got *RunNotFoundError, want the plan-hash error: the hash is "+
				"checked first because Postgres cannot check the id without a transaction. err = %v", err)
		}
		if !strings.Contains(err.Error(), "plan_hash") {
			t.Fatalf("want a plan_hash error, got %v", err)
		}
	})

	t.Run("SaveResults then GetResults round-trips in id order", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		runID, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		a, b := uuid.New(), uuid.New()
		in := []CommissionResultInput{
			{EarnerID: a, DollarAmount: dec.MustParse("10.5"), Detail: []byte(`{"v":1,"level":1}`)},
			{EarnerID: b, DollarAmount: dec.MustParse("20.25"), Detail: []byte(`{"v":1,"level":2}`)},
		}
		if err := s.SaveResults(ctx, runID, planIDOf("primary"), in); err != nil {
			t.Fatalf("SaveResults: %v", err)
		}
		got, err := s.GetResults(ctx, runID)
		if err != nil {
			t.Fatalf("GetResults: %v", err)
		}
		if len(got) != 2 {
			t.Fatalf("len = %d, want 2", len(got))
		}
		if got[0].EarnerID != a || got[1].EarnerID != b {
			t.Fatal("results must come back in insertion (id ascending) order")
		}
		if !got[0].DollarAmount.Equal(dec.MustParse("10.5").Decimal) || !got[1].DollarAmount.Equal(dec.MustParse("20.25").Decimal) {
			t.Fatalf("amounts = %v, %v", got[0].DollarAmount, got[1].DollarAmount)
		}
		if got[0].RunID != runID || got[0].Structure != "primary" {
			t.Fatalf("want the run id from the call and the structure name from the run's record, got %+v", got[0])
		}
		if got[0].ID == 0 || got[1].ID <= got[0].ID {
			t.Fatalf("ids should be assigned and increasing, got %d and %d", got[0].ID, got[1].ID)
		}
	})

	t.Run("SaveResults round-trips an amount a float64 cannot hold", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		runID, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		in := []CommissionResultInput{
			{EarnerID: uuid.New(), DollarAmount: dec.MustParse("12345678901234567.89"), Detail: []byte(`{"v":1}`)},
		}
		if err := s.SaveResults(ctx, runID, planIDOf("primary"), in); err != nil {
			t.Fatalf("SaveResults: %v", err)
		}
		got, err := s.GetResults(ctx, runID)
		if err != nil {
			t.Fatalf("GetResults: %v", err)
		}
		if len(got) != 1 || got[0].DollarAmount.String() != "12345678901234567.89" {
			t.Fatalf("got %+v, want one result of 12345678901234567.89", got)
		}
	})

	// The detail column is the reason the three earning shapes can share one
	// table, so it has to survive the trip with its values intact. Parsed, not
	// byte-compared: Postgres normalizes JSONB.
	t.Run("SaveResults round-trips detail values", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		runID, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		if err := s.SaveResults(ctx, runID, planIDOf("primary"), []CommissionResultInput{
			{EarnerID: uuid.New(), DollarAmount: dec.MustParse("1"), Detail: []byte(
				`{"v":1,"level":3,"rate":0.05,"compressed":true,"source":"11111111-1111-1111-1111-111111111111"}`)},
		}); err != nil {
			t.Fatalf("SaveResults: %v", err)
		}
		got, err := s.GetResults(ctx, runID)
		if err != nil {
			t.Fatalf("GetResults: %v", err)
		}
		var detail struct {
			V          int     `json:"v"`
			Level      int     `json:"level"`
			Rate       float64 `json:"rate"`
			Compressed bool    `json:"compressed"`
			Source     string  `json:"source"`
		}
		if err := json.Unmarshal(got[0].Detail, &detail); err != nil {
			t.Fatalf("detail is not readable JSON: %v", err)
		}
		if detail.V != 1 || detail.Level != 3 || detail.Rate != 0.05 ||
			!detail.Compressed || detail.Source != "11111111-1111-1111-1111-111111111111" {
			t.Fatalf("detail = %+v, want every field preserved", detail)
		}
	})

	t.Run("SaveResults twice for one structure leaves one copy", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		runID, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		in := []CommissionResultInput{
			{EarnerID: uuid.New(), DollarAmount: dec.MustParse("1"), Detail: []byte(`{"v":1}`)},
		}
		if err := s.SaveResults(ctx, runID, planIDOf("primary"), in); err != nil {
			t.Fatalf("first SaveResults: %v", err)
		}
		if err := s.SaveResults(ctx, runID, planIDOf("primary"), in); err != nil {
			t.Fatalf("retry SaveResults: %v", err)
		}
		got, err := s.GetResults(ctx, runID)
		if err != nil {
			t.Fatalf("GetResults: %v", err)
		}
		if len(got) != 1 {
			t.Fatalf("len = %d, want 1 — a retry must not duplicate earnings", len(got))
		}
	})

	t.Run("structures accumulate independently under one run", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		runID, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		one := []CommissionResultInput{{EarnerID: uuid.New(), DollarAmount: dec.MustParse("1"), Detail: []byte(`{"v":1}`)}}
		two := []CommissionResultInput{{EarnerID: uuid.New(), DollarAmount: dec.MustParse("2"), Detail: []byte(`{"v":1}`)}}
		if err := s.SaveResults(ctx, runID, planIDOf("unilevel"), one); err != nil {
			t.Fatalf("SaveResults unilevel: %v", err)
		}
		if err := s.SaveResults(ctx, runID, planIDOf("binary"), two); err != nil {
			t.Fatalf("SaveResults binary: %v", err)
		}
		// Replacing one structure must not touch the other.
		if err := s.SaveResults(ctx, runID, planIDOf("unilevel"), one); err != nil {
			t.Fatalf("replace unilevel: %v", err)
		}
		got, err := s.GetResults(ctx, runID)
		if err != nil {
			t.Fatalf("GetResults: %v", err)
		}
		if len(got) != 2 {
			t.Fatalf("len = %d, want 2 (one per structure)", len(got))
		}
		// The survivor of the untouched structure must be the binary row.
		var sawBinary bool
		for _, r := range got {
			if r.Structure == "binary" && r.DollarAmount.Equal(dec.MustParse("2").Decimal) {
				sawBinary = true
			}
		}
		if !sawBinary {
			t.Fatalf("replacing unilevel destroyed the binary rows, got %+v", got)
		}
		// Order must still be ascending across structures after a replace,
		// and the untouched structure must sort first. Ids are never reused,
		// so a replaced structure's new rows always land after rows that were
		// already there — the property a payout reader would depend on.
		if got[0].ID >= got[1].ID {
			t.Fatalf("ids must stay ascending after a replace, got %d then %d", got[0].ID, got[1].ID)
		}
		if got[0].Structure != "binary" {
			t.Fatalf("got[0].Structure = %q, want the untouched structure first; "+
				"a replaced structure must not reuse ids", got[0].Structure)
		}
	})

	t.Run("two plan structures on one tree keep their own rows, even with one name", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()
		runID, err := s.CreateRun(ctx, "2026-01", runOf(validHash, runOn(t,
			pairsOn(firstPlanID, "Pairs", firstTree), pairsOn(secondPlanID, "Pairs", firstTree))))
		require.NoError(t, err)
		earner := uuid.New()
		one := func(amount string) []CommissionResultInput {
			return []CommissionResultInput{{EarnerID: earner, DollarAmount: dec.MustParse(amount), Detail: []byte(`{"v":1}`)}}
		}
		require.NoError(t, s.SaveResults(ctx, runID, firstPlanID, one("1")))
		require.NoError(t, s.SaveResults(ctx, runID, secondPlanID, one("2")))

		require.NoError(t, s.SaveResults(ctx, runID, firstPlanID, one("3")))

		require.NoError(t, s.CompleteRun(ctx, runID, nil))
		stored, err := s.GetResults(ctx, runID)
		require.NoError(t, err)
		live, err := s.GetLiveResults(ctx, "2026-01")
		require.NoError(t, err)
		for _, rows := range [][]CommissionResult{stored, live} {
			amounts := map[config.PlanStructureID]string{}
			for _, r := range rows {
				amounts[r.PlanStructureID] = r.DollarAmount.String()
				assert.Equal(t, "Pairs", r.Structure)
			}
			assert.Len(t, rows, 2)
			assert.Equal(t, map[config.PlanStructureID]string{firstPlanID: "3", secondPlanID: "2"}, amounts)
		}
	})

	t.Run("SaveResults refuses a structure the run records only dropped volume for", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()
		runID, err := s.CreateRun(ctx, "2026-01", dropsAndKeeps(t))
		require.NoError(t, err)
		require.NoError(t, s.SaveResults(ctx, runID, firstPlanID, nil), "control")

		err = s.SaveResults(ctx, runID, secondPlanID, nil)

		assert.ErrorContains(t, err, "commission results: run "+runID.String()+" records only dropped volume for plan structure "+string(secondPlanID))
	})

	t.Run("SaveResults with an empty slice clears that structure", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		runID, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		in := []CommissionResultInput{{EarnerID: uuid.New(), DollarAmount: dec.MustParse("1"), Detail: []byte(`{"v":1}`)}}
		if err := s.SaveResults(ctx, runID, planIDOf("primary"), in); err != nil {
			t.Fatalf("SaveResults: %v", err)
		}
		if err := s.SaveResults(ctx, runID, planIDOf("primary"), nil); err != nil {
			t.Fatalf("SaveResults empty: %v", err)
		}
		got, err := s.GetResults(ctx, runID)
		if err != nil {
			t.Fatalf("GetResults: %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("len = %d, want 0", len(got))
		}
	})

	t.Run("SaveResults on a completed run returns RunNotRunningError", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		runID, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		if err := s.CompleteRun(ctx, runID, nil); err != nil {
			t.Fatalf("CompleteRun: %v", err)
		}
		err = s.SaveResults(ctx, runID, planIDOf("primary"), []CommissionResultInput{
			{EarnerID: uuid.New(), DollarAmount: dec.MustParse("1"), Detail: []byte(`{"v":1}`)},
		})
		var target *RunNotRunningError
		if !errors.As(err, &target) {
			t.Fatalf("want *RunNotRunningError, got %v", err)
		}
	})

	t.Run("SaveResults on an unknown run returns RunNotFoundError", func(t *testing.T) {
		s := newStore(t)
		err := s.SaveResults(context.Background(), uuid.New(), planIDOf("primary"),
			[]CommissionResultInput{{EarnerID: uuid.New(), DollarAmount: dec.MustParse("1"), Detail: []byte(`{"v":1}`)}})
		var target *RunNotFoundError
		if !errors.As(err, &target) {
			t.Fatalf("want *RunNotFoundError, got %v", err)
		}
	})

	t.Run("GetResults on an unknown run returns RunNotFoundError", func(t *testing.T) {
		s := newStore(t)
		_, err := s.GetResults(context.Background(), uuid.New())
		var target *RunNotFoundError
		if !errors.As(err, &target) {
			t.Fatalf("want *RunNotFoundError, got %v", err)
		}
	})

	t.Run("a running run's results are invisible to GetLiveResults", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		runID, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		if err := s.SaveResults(ctx, runID, planIDOf("primary"), []CommissionResultInput{
			{EarnerID: uuid.New(), DollarAmount: dec.MustParse("1"), Detail: []byte(`{"v":1}`)},
		}); err != nil {
			t.Fatalf("SaveResults: %v", err)
		}
		live, err := s.GetLiveResults(ctx, "2026-01")
		if err != nil {
			t.Fatalf("GetLiveResults: %v", err)
		}
		if len(live) != 0 {
			t.Fatalf("len = %d, want 0 — completion is the visibility flip", len(live))
		}
		// Invisible must mean hidden, not absent. Without this the assertion
		// above passes against a store whose SaveResults writes nothing.
		stored, err := s.GetResults(ctx, runID)
		if err != nil {
			t.Fatalf("GetResults: %v", err)
		}
		if len(stored) != 1 {
			t.Fatalf("stored rows = %d, want 1; the row must exist while being invisible", len(stored))
		}
	})

	t.Run("completing a run makes its results live", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		runID, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		if err := s.SaveResults(ctx, runID, planIDOf("primary"), []CommissionResultInput{
			{EarnerID: uuid.New(), DollarAmount: dec.MustParse("7"), Detail: []byte(`{"v":1}`)},
		}); err != nil {
			t.Fatalf("SaveResults: %v", err)
		}
		if err := s.CompleteRun(ctx, runID, nil); err != nil {
			t.Fatalf("CompleteRun: %v", err)
		}
		live, err := s.GetLiveResults(ctx, "2026-01")
		if err != nil {
			t.Fatalf("GetLiveResults: %v", err)
		}
		if len(live) != 1 || !live[0].DollarAmount.Equal(dec.MustParse("7").Decimal) {
			t.Fatalf("live = %+v, want one row of 7", live)
		}
	})

	t.Run("a voided run's results stay readable but stop being live", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		runID, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		if err := s.SaveResults(ctx, runID, planIDOf("primary"), []CommissionResultInput{
			{EarnerID: uuid.New(), DollarAmount: dec.MustParse("7"), Detail: []byte(`{"v":1}`)},
		}); err != nil {
			t.Fatalf("SaveResults: %v", err)
		}
		if err := s.CompleteRun(ctx, runID, nil); err != nil {
			t.Fatalf("CompleteRun: %v", err)
		}
		if err := s.VoidRun(ctx, runID); err != nil {
			t.Fatalf("VoidRun: %v", err)
		}

		live, err := s.GetLiveResults(ctx, "2026-01")
		if err != nil {
			t.Fatalf("GetLiveResults: %v", err)
		}
		if len(live) != 0 {
			t.Fatalf("live = %d rows, want 0 after voiding", len(live))
		}

		archived, err := s.GetResults(ctx, runID)
		if err != nil {
			t.Fatalf("GetResults: %v", err)
		}
		if len(archived) != 1 {
			t.Fatal("a voided run's results must remain readable for audit")
		}
	})

	// ADR-013 scenario 2 end to end: the replacement's results become live and
	// the superseded run's stay readable but invisible.
	t.Run("after ReplaceRun the new run's results become the live ones", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		oldID, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		if err := s.SaveResults(ctx, oldID, planIDOf("primary"), []CommissionResultInput{
			{EarnerID: uuid.New(), DollarAmount: dec.MustParse("7"), Detail: []byte(`{"v":1}`)},
		}); err != nil {
			t.Fatalf("SaveResults old: %v", err)
		}
		if err := s.CompleteRun(ctx, oldID, nil); err != nil {
			t.Fatalf("CompleteRun old: %v", err)
		}

		newID, err := s.ReplaceRun(ctx, oldID, runWith(otherHash))
		if err != nil {
			t.Fatalf("ReplaceRun: %v", err)
		}
		if err := s.SaveResults(ctx, newID, planIDOf("primary"), []CommissionResultInput{
			{EarnerID: uuid.New(), DollarAmount: dec.MustParse("9"), Detail: []byte(`{"v":1}`)},
		}); err != nil {
			t.Fatalf("SaveResults new: %v", err)
		}
		if err := s.CompleteRun(ctx, newID, nil); err != nil {
			t.Fatalf("CompleteRun new: %v", err)
		}

		live, err := s.GetLiveResults(ctx, "2026-01")
		if err != nil {
			t.Fatalf("GetLiveResults: %v", err)
		}
		if len(live) != 1 || !live[0].DollarAmount.Equal(dec.MustParse("9").Decimal) {
			t.Fatalf("live = %+v, want only the replacement's row of 9", live)
		}
		archived, err := s.GetResults(ctx, oldID)
		if err != nil {
			t.Fatalf("GetResults old: %v", err)
		}
		if len(archived) != 1 || !archived[0].DollarAmount.Equal(dec.MustParse("7").Decimal) {
			t.Fatalf("the superseded run's results must stay readable, got %+v", archived)
		}
	})

	// The interface requires GetLiveResults to resolve the run and read its
	// rows atomically, so a replacement landing mid-read cannot produce a
	// mix. That is the guarantee letting a million-row write happen outside
	// the replacement transaction.
	//
	// What this buys, honestly. The memory store passes trivially because its
	// RWMutex makes the interleaving impossible.
	//
	// Note what is NOT a violation: resolving the live run and then reading
	// that run's rows in a second round trip. A complete run's rows are
	// frozen — SaveResults refuses a non-running run and voiding never
	// deletes — so the second read returns exactly the state that was live at
	// the first. Stale by a moment, but a valid linearization point.
	//
	// The shape this case exists for is a paged or keyset read that
	// re-resolves the live run between pages, which is the plausible one at
	// the million-row scale the interface doc has in mind. The simpler
	// failure — a period-keyed row query with no run filter, which sees a
	// voided run's surviving rows — is already pinned sequentially by "after
	// ReplaceRun the new run's results become the live ones".
	t.Run("GetLiveResults never mixes rows from two runs", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		rows := func(amount dec.Amount) []CommissionResultInput {
			out := make([]CommissionResultInput, 3)
			for i := range out {
				out[i] = CommissionResultInput{
					EarnerID: uuid.New(), DollarAmount: amount, Detail: []byte(`{"v":1}`),
				}
			}
			return out
		}

		oldID, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		if err := s.SaveResults(ctx, oldID, planIDOf("primary"), rows(dec.MustParse("7"))); err != nil {
			t.Fatalf("SaveResults old: %v", err)
		}
		if err := s.CompleteRun(ctx, oldID, nil); err != nil {
			t.Fatalf("CompleteRun old: %v", err)
		}

		var wg sync.WaitGroup
		var mu sync.Mutex
		var problems []string
		var sawOld int
		report := func(format string, args ...any) {
			mu.Lock()
			defer mu.Unlock()
			problems = append(problems, fmt.Sprintf(format, args...))
		}

		// Without a barrier the writer finishes before the goroutines are
		// even scheduled, so the readers only ever see the void window and
		// the settled new state — the transition this case is named for never
		// happens. Each reader signals once it has seen the pre-replacement
		// run, and the writer waits for all of them.
		var started sync.WaitGroup
		const readers = 4
		started.Add(readers)

		done := make(chan struct{})
		wg.Add(readers)
		for i := 0; i < readers; i++ {
			go func() {
				defer wg.Done()
				// Once, and via defer, so a reader that bails out early still
				// releases the writer instead of hanging it forever.
				var once sync.Once
				signal := func() { once.Do(started.Done) }
				defer signal()

				for {
					select {
					case <-done:
						return
					default:
					}
					live, err := s.GetLiveResults(ctx, "2026-01")
					if err != nil {
						report("GetLiveResults: %v", err)
						return
					}
					if len(live) == 0 {
						// Legal: the period has no completed run during the
						// window between voiding the old one and completing
						// its replacement.
						continue
					}
					if len(live) != 3 {
						report("saw %d rows, want a whole run's 3 — a partial read", len(live))
						return
					}
					runID, amount := live[0].RunID, live[0].DollarAmount
					for _, r := range live[1:] {
						if r.RunID != runID {
							report("rows from two runs in one read: %s and %s", runID, r.RunID)
							return
						}
						if !r.DollarAmount.Equal(amount.Decimal) {
							report("amounts %v and %v in one read", amount, r.DollarAmount)
							return
						}
					}
					if runID == oldID {
						mu.Lock()
						sawOld++
						mu.Unlock()
					}
					// The writer is still blocked, so this first clean read
					// is necessarily of the pre-replacement run.
					signal()
				}
			}()
		}

		started.Wait()
		newID, err := s.ReplaceRun(ctx, oldID, runWith(otherHash))
		if err != nil {
			report("ReplaceRun: %v", err)
		} else {
			if err := s.SaveResults(ctx, newID, planIDOf("primary"), rows(dec.MustParse("9"))); err != nil {
				report("SaveResults new: %v", err)
			}
			if err := s.CompleteRun(ctx, newID, nil); err != nil {
				report("CompleteRun new: %v", err)
			}
		}
		close(done)
		wg.Wait()

		for _, p := range problems {
			t.Error(p)
		}
		// Proves the barrier did its job. Without it this is zero and the
		// case degenerates into polling an already-settled store.
		if sawOld == 0 {
			t.Error("no reader observed the pre-replacement run; the transition was never exercised")
		}

		// The replacement must be what is live once the dust settles.
		live, err := s.GetLiveResults(ctx, "2026-01")
		if err != nil {
			t.Fatalf("final GetLiveResults: %v", err)
		}
		if len(live) != 3 || !live[0].DollarAmount.Equal(dec.MustParse("9").Decimal) {
			t.Fatalf("final live = %+v, want the replacement's three rows of 9", live)
		}
	})

	t.Run("GetLiveResults on an unknown period is empty, not an error", func(t *testing.T) {
		s := newStore(t)
		got, err := s.GetLiveResults(context.Background(), "2099-12")
		if err != nil {
			t.Fatalf("GetLiveResults: %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("len = %d, want 0", len(got))
		}
	})

	// Nil, not an empty slice. Postgres returns nil because its row scan
	// never appends; a memory store returning make([]T, 0) would look
	// identical to every len() check in this suite and different to a caller
	// testing == nil.
	t.Run("an empty result set is nil, not an empty slice", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		if got, err := s.GetLiveResults(ctx, "2099-12"); err != nil {
			t.Fatalf("GetLiveResults: %v", err)
		} else if got != nil {
			t.Errorf("GetLiveResults on an unknown period = %#v, want nil", got)
		}

		runID, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		if got, err := s.GetResults(ctx, runID); err != nil {
			t.Fatalf("GetResults: %v", err)
		} else if got != nil {
			t.Errorf("GetResults on a run with no rows = %#v, want nil", got)
		}
	})

	// Both implementations must refuse the same malformed input. Without
	// these, the memory store accepts values Postgres rejects and a test that
	// passes in memory fails in production — the exact trap this suite
	// exists to close. CreateRun and CompleteRun are covered above.
	t.Run("SaveResults rejects malformed input", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		runID, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		cases := []struct {
			name      string
			structure config.PlanStructureID
			input     []CommissionResultInput
		}{
			{"empty plan structure ID", "", nil},
			{"a name in place of the ID", "primary", nil},
			{"a plan structure the run did not record", planIDOf("matrix"), nil},
			{"nil earner id", planIDOf("primary"), []CommissionResultInput{
				{EarnerID: uuid.Nil, DollarAmount: dec.MustParse("1"), Detail: []byte(`{"v":1}`)}}},
			{"array detail", planIDOf("primary"), []CommissionResultInput{
				{EarnerID: uuid.New(), DollarAmount: dec.MustParse("1"), Detail: []byte(`[1,2]`)}}},
			{"JSON null detail", planIDOf("primary"), []CommissionResultInput{
				{EarnerID: uuid.New(), DollarAmount: dec.MustParse("1"), Detail: []byte(`null`)}}},
			{"nil detail", planIDOf("primary"), []CommissionResultInput{
				{EarnerID: uuid.New(), DollarAmount: dec.MustParse("1"), Detail: nil}}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if err := s.SaveResults(ctx, runID, tc.structure, tc.input); err == nil {
					t.Fatal("expected an error")
				}
			})
		}
		// A rejected batch must write nothing.
		got, err := s.GetResults(ctx, runID)
		if err != nil {
			t.Fatalf("GetResults: %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("rejected batches left %d rows behind", len(got))
		}
	})

	// A batch is all-or-nothing. Postgres gets this from its transaction; the
	// memory store has to validate every row before writing any.
	t.Run("SaveResults rejects a batch for one bad row and writes none", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		runID, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		if err := s.SaveResults(ctx, runID, planIDOf("primary"), []CommissionResultInput{
			{EarnerID: uuid.New(), DollarAmount: dec.MustParse("1"), Detail: []byte(`{"v":1}`)},
			{EarnerID: uuid.Nil, DollarAmount: dec.MustParse("1"), Detail: []byte(`{"v":1}`)},
		}); err == nil {
			t.Fatal("a batch with one bad row should be rejected")
		}
		got, err := s.GetResults(ctx, runID)
		if err != nil {
			t.Fatalf("GetResults: %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("the good row from a rejected batch was written; got %d rows", len(got))
		}
	})

	// json.RawMessage is a byte slice. A store that keeps the caller's array
	// lets a later mutation rewrite persisted state. Postgres copies the bytes
	// on write, so the memory store must too.
	t.Run("mutating a detail passed to SaveResults does not change the store", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		runID, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		detail := []byte(`{"v":1,"level":3}`)
		if err := s.SaveResults(ctx, runID, planIDOf("primary"), []CommissionResultInput{
			{EarnerID: uuid.New(), DollarAmount: dec.MustParse("1"), Detail: detail},
		}); err != nil {
			t.Fatalf("SaveResults: %v", err)
		}
		copy(detail, []byte(`{"v":9`))

		got, err := s.GetResults(ctx, runID)
		if err != nil {
			t.Fatalf("GetResults: %v", err)
		}
		if len(got) != 1 {
			t.Fatalf("len = %d, want 1", len(got))
		}
		var parsed map[string]any
		if err := json.Unmarshal(got[0].Detail, &parsed); err != nil {
			t.Fatalf("stored detail is not readable JSON: %v", err)
		}
		// Assert on "v", the key the mutation above actually overwrites.
		// Checking "level" would be vacuous: the six-byte copy cannot reach
		// it, so the assertion would hold whether or not the store cloned.
		if parsed["v"] != float64(1) {
			t.Fatalf("stored detail = %s; mutating the input changed stored state", got[0].Detail)
		}
	})

	// The read side of the same property.
	t.Run("mutating a returned detail does not change the store", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()

		runID, err := s.CreateRun(ctx, "2026-01", runWith(validHash))
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		if err := s.SaveResults(ctx, runID, planIDOf("primary"), []CommissionResultInput{
			{EarnerID: uuid.New(), DollarAmount: dec.MustParse("1"), Detail: []byte(`{"v":1,"level":3}`)},
		}); err != nil {
			t.Fatalf("SaveResults: %v", err)
		}
		got, err := s.GetResults(ctx, runID)
		if err != nil {
			t.Fatalf("GetResults: %v", err)
		}
		if len(got) != 1 || len(got[0].Detail) < 6 {
			t.Fatalf("need a populated detail to test aliasing, got %+v", got)
		}
		copy(got[0].Detail, []byte(`{"v":7`))

		again, err := s.GetResults(ctx, runID)
		if err != nil {
			t.Fatalf("GetResults again: %v", err)
		}
		var parsed map[string]any
		if err := json.Unmarshal(again[0].Detail, &parsed); err != nil {
			t.Fatalf("stored detail is not readable JSON: %v", err)
		}
		if parsed["v"] != float64(1) {
			t.Fatalf("stored detail = %s; mutating a returned row changed stored state", again[0].Detail)
		}
	})
}
