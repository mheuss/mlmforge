package networkengine

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/config"
)

// QualificationHistoryEntry is the write-shape for one EvaluatedRank.
// PeriodID is supplied as an argument to SaveResult, not duplicated here.
//
// Rank and Ordinal are both nil for Unranked. The store enforces the
// invariant (Rank IS NULL) == (Ordinal IS NULL).
type QualificationHistoryEntry struct {
	UserID  uuid.UUID
	Rank    *string
	Ordinal *uint16
}

// RankEvaluation is the write-shape for one period's evaluation.
type RankEvaluation struct {
	Entries []QualificationHistoryEntry
	// Structures is the set the evaluation used.
	Structures ResolvedStructures
	// AcceptChangedStructures allows a plan structure to use another saved
	// structure than in the last evaluation of the period that used it. It also
	// allows structures when the latest evaluation recorded none.
	AcceptChangedStructures bool
}

// QualificationHistoryRow is the read-shape for one persisted EvaluatedRank.
// Rank and Ordinal are nil for Unranked.
type QualificationHistoryRow struct {
	PeriodID    string
	UserID      uuid.UUID
	Rank        *string
	Ordinal     *uint16
	EvaluatedAt time.Time
}

// QualificationHistoryStore persists per-period rank evaluation results.
//
// The Rust engine is stateless on history. The Go orchestrator writes
// results to this store after a successful evaluate_ranks call when the
// caller supplied WithPersistence on EvaluateRanks.
//
// period_id is opaque to the store and compared in byte order. Callers
// must use zero-padded, sortable strings (e.g., "2026-05", "2026-W21").
// Mixed widths like "2026-1" vs "2026-10" sort incorrectly.
//
// Read semantics: a missing row means "not evaluated for this period." An
// explicit row with a NULL rank holds an Unranked result.
type QualificationHistoryStore interface {
	// SaveResult replaces all rows for periodID with e.Entries, and records
	// e.Structures as the latest evaluation's, atomically. Prior rows for
	// periodID not present in e.Entries are removed (BR5).
	// Implementations must run DELETE-then-INSERT (or equivalent set
	// replacement) inside one transaction.
	//
	// Returns *StructuresChangedError when a plan structure would use another
	// saved structure than in the last evaluation of periodID that used it, or
	// when e has structures, periodID has ranks and its latest evaluation
	// recorded no structures, unless e accepts that.
	SaveResult(ctx context.Context, periodID string, e RankEvaluation) error

	// GetStructures returns the saved structure that each plan structure used
	// in periodID's latest evaluation. It is empty when none was recorded.
	GetStructures(ctx context.Context, periodID string) (map[config.PlanStructureID]uuid.UUID, error)

	// LastUses returns the last use of each plan structure in periodID's
	// evaluations. Its SavedIDs are the record to give ResolveRecorded.
	LastUses(ctx context.Context, periodID string) (StructureUses, error)

	// GetByUserAndPeriodRange returns one distributor's evaluated rank for
	// every period in [fromPeriod, toPeriod] inclusive that has a row.
	// Sorted by period_id ASC. Missing periods are omitted (no synthetic
	// Unranked) per BR7.
	GetByUserAndPeriodRange(ctx context.Context,
		userID uuid.UUID, fromPeriod, toPeriod string,
	) ([]QualificationHistoryRow, error)

	// GetByUsersAndPeriodRange returns the requested distributors' evaluated
	// ranks for every period in [fromPeriod, toPeriod] inclusive that has a
	// row. Sorted by period_id ASC, then user_id ASC (the period-only order of
	// GetByUserAndPeriodRange extended with a user_id tiebreak). Missing
	// (user, period) pairs are omitted (no synthetic Unranked) per BR7. An
	// empty userIDs slice or fromPeriod > toPeriod yields no rows.
	GetByUsersAndPeriodRange(ctx context.Context,
		userIDs []uuid.UUID, fromPeriod, toPeriod string,
	) ([]QualificationHistoryRow, error)

	// GetByPeriod returns every distributor's evaluated rank for a single
	// period. Sorted by user_id ASC.
	GetByPeriod(ctx context.Context, periodID string,
	) ([]QualificationHistoryRow, error)
}

// checkRankStructures refuses plan structure IDs that the database cannot store.
func checkRankStructures(set ResolvedStructures) error {
	for _, s := range set.sorted() {
		if _, err := planStructureUUID(s.PlanID); err != nil {
			return fmt.Errorf("structure %q: %w", s.Name, err)
		}
	}
	return nil
}

// rankedStructure is the last use of a plan structure in a period's evaluations.
type rankedStructure struct {
	SavedID uuid.UUID
	// InLatest reports whether the latest evaluation used the plan structure.
	InLatest bool
}

type rankedStructures map[config.PlanStructureID]rankedStructure

func (r rankedStructures) latest() map[config.PlanStructureID]uuid.UUID {
	saved := map[config.PlanStructureID]uuid.UUID{}
	for id, s := range r {
		if s.InLatest {
			saved[id] = s.SavedID
		}
	}
	return saved
}

func (r rankedStructures) uses() StructureUses {
	uses := make(StructureUses, len(r))
	for id, s := range r {
		uses[id] = StructureUse{SavedID: s.SavedID}
	}
	return uses
}

// checkSameRankStructures compares e with what the period's evaluations
// recorded. ranked says whether the period has ranks.
func checkSameRankStructures(periodID string, ranked bool, recorded rankedStructures, e RankEvaluation) error {
	if e.AcceptChangedStructures {
		return nil
	}
	nothingRecorded := ranked && len(recorded.latest()) == 0 && len(e.Structures.sorted()) > 0
	return checkSameStructures(periodID, uuid.Nil, nothingRecorded, recorded.uses(), e.Structures)
}
