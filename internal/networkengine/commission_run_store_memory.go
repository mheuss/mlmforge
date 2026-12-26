package networkengine

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/config"
)

// Compile-time check.
var _ CommissionRunStore = (*MemoryCommissionRunStore)(nil)

// MemoryCommissionRunStore is an in-memory CommissionRunStore for tests.
//
// It enforces in code what the Postgres store gets from the database: one
// active run per period (a partial unique index there), per-structure result
// replacement (a DELETE inside the write transaction), and id-ascending
// result order (BIGSERIAL plus ORDER BY id).
//
// The shared suite asserts the two implementations behave identically, so
// anything an index or a constraint enforces there has to be enforced here.
type MemoryCommissionRunStore struct {
	mu         sync.RWMutex
	runs       map[uuid.UUID]*CommissionRun
	structures map[uuid.UUID][]RunStructure     // by run id
	results    map[uuid.UUID][]CommissionResult // by run id, kept in id order
	nextID     int64
}

// NewMemoryCommissionRunStore returns an empty in-memory store.
func NewMemoryCommissionRunStore() *MemoryCommissionRunStore {
	return &MemoryCommissionRunStore{
		runs:       map[uuid.UUID]*CommissionRun{},
		structures: map[uuid.UUID][]RunStructure{},
		results:    map[uuid.UUID][]CommissionResult{},
		nextID:     1,
	}
}

// activeRunLocked returns the period's non-voided run. Callers hold the lock.
func (s *MemoryCommissionRunStore) activeRunLocked(periodID string) *CommissionRun {
	for _, r := range s.runs {
		if r.PeriodID == periodID && r.Status != RunStatusVoided {
			return r
		}
	}
	return nil
}

func (s *MemoryCommissionRunStore) CreateRun(_ context.Context, periodID string, in RunInputs) (uuid.UUID, error) {
	if err := validateRunInput(periodID, in.PlanHash); err != nil {
		return uuid.Nil, err
	}
	rows, err := runStructureRows(in)
	if err != nil {
		return uuid.Nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing := s.activeRunLocked(periodID); existing != nil {
		return uuid.Nil, &LiveRunExistsError{PeriodID: periodID, ExistingRunID: existing.ID}
	}
	if err := s.checkLastUsesLocked(periodID, in); err != nil {
		return uuid.Nil, err
	}
	return s.createRunLocked(periodID, in.PlanHash, rows), nil
}

// checkLastUsesLocked compares in with the period's earlier runs, unless in
// accepts changes. The caller must hold the lock.
func (s *MemoryCommissionRunStore) checkLastUsesLocked(periodID string, in RunInputs) error {
	latest := s.newestRunLocked(func(r *CommissionRun) bool { return r.PeriodID == periodID })
	if latest == nil || in.AcceptChangedStructures {
		return nil
	}
	uses := s.lastUsesLocked(periodID)
	return checkSameStructures(periodID, latest.ID, !uses.inRun(latest.ID), uses, in.Structures.Resolved())
}

// lastUsesLocked reads the period's runs, newest first. The caller must hold the
// lock.
func (s *MemoryCommissionRunStore) lastUsesLocked(periodID string) StructureUses {
	var runs []*CommissionRun
	for _, r := range s.runs {
		if r.PeriodID == periodID {
			runs = append(runs, r)
		}
	}
	slices.SortFunc(runs, func(a, b *CommissionRun) int { return cmp.Compare(b.RunNumber, a.RunNumber) })
	uses := StructureUses{}
	for _, r := range runs {
		uses.addOlder(r.ID, s.structures[r.ID]...)
	}
	return uses
}

// createRunLocked stores a new run. The caller must hold the lock and must first
// check that the period has no active run.
func (s *MemoryCommissionRunStore) createRunLocked(periodID, planHash string, rows []RunStructure) uuid.UUID {
	id := uuid.New()
	s.structures[id] = rows
	s.runs[id] = &CommissionRun{
		ID:        id,
		RunNumber: int64(len(s.runs)) + 1,
		PeriodID:  periodID,
		PlanHash:  planHash,
		Status:    RunStatusRunning,
		StartedAt: time.Now(),
	}
	return id
}

func (s *MemoryCommissionRunStore) CompleteRun(_ context.Context, runID uuid.UUID, carryForward json.RawMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	run, ok := s.runs[runID]
	if !ok {
		return &RunNotFoundError{RunID: runID}
	}
	if run.Status != RunStatusRunning {
		return &RunNotRunningError{RunID: runID, Status: run.Status}
	}
	if len(carryForward) > 0 {
		if err := checkCarriedByRun(runID, s.structures[runID], carryForward); err != nil {
			return err
		}
	}
	now := time.Now()
	run.Status = RunStatusComplete
	run.CompletedAt = &now
	// Clone: the caller keeps its slice and must not be able to mutate what
	// the store holds. Postgres copies the bytes on write, so this is parity.
	// cloneRaw also collapses an empty slice to nil, matching the NULL that
	// Postgres stores and reads back for a zero-length carry-forward.
	run.CarryForward = cloneRaw(carryForward)
	return nil
}

func (s *MemoryCommissionRunStore) VoidRun(_ context.Context, runID uuid.UUID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.voidRunLocked(runID)
}

// voidRunLocked is a no-op on an already-voided run so a retry is safe.
// It never writes SupersededBy — only ReplaceRun does, once the replacement
// exists. Callers hold the lock.
func (s *MemoryCommissionRunStore) voidRunLocked(runID uuid.UUID) error {
	run, ok := s.runs[runID]
	if !ok {
		return &RunNotFoundError{RunID: runID}
	}
	if run.Status == RunStatusVoided {
		return nil
	}
	now := time.Now()
	run.Status = RunStatusVoided
	run.VoidedAt = &now
	return nil
}

// ReplaceRun voids the old run and opens its replacement under one lock,
// matching the Postgres store's single transaction.
func (s *MemoryCommissionRunStore) ReplaceRun(_ context.Context, oldRunID uuid.UUID, in RunInputs) (uuid.UUID, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Inputs first. Checking status first would report a missing or voided run
	// ahead of a bad input.
	if err := validatePlanHashOnly(in.PlanHash); err != nil {
		return uuid.Nil, err
	}
	rows, err := runStructureRows(in)
	if err != nil {
		return uuid.Nil, err
	}

	old, ok := s.runs[oldRunID]
	if !ok {
		return uuid.Nil, &RunNotFoundError{RunID: oldRunID}
	}
	// An allow-list, not "reject voided", matching the Postgres store: a
	// status added later must not be silently accepted and voided.
	if old.Status != RunStatusRunning && old.Status != RunStatusComplete {
		// Allowed is set because ReplaceRun takes a complete run too. Without
		// it the message would read "not running" and send an operator
		// looking for the wrong state.
		return uuid.Nil, &RunNotRunningError{
			RunID:   oldRunID,
			Status:  old.Status,
			Allowed: []CommissionRunStatus{RunStatusRunning, RunStatusComplete},
		}
	}
	// The period comes from the old run. The inputs are checked above, before
	// anything changes, so bad inputs cannot leave the old run voided with no
	// replacement.
	periodID := old.PeriodID

	if err := s.checkLastUsesLocked(periodID, in); err != nil {
		return uuid.Nil, err
	}

	// Void first: the replacement cannot exist alongside a non-voided run.
	if err := s.voidRunLocked(oldRunID); err != nil {
		return uuid.Nil, err
	}
	newID := s.createRunLocked(periodID, in.PlanHash, rows)
	// Link only once the replacement exists, mirroring the foreign key.
	// This is the only place SupersededBy is ever written, which is what
	// keeps the same-period rule enforceable in one spot.
	linked := newID
	old.SupersededBy = &linked
	return newID, nil
}

func (s *MemoryCommissionRunStore) GetRun(_ context.Context, runID uuid.UUID) (*CommissionRun, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	run, ok := s.runs[runID]
	if !ok {
		return nil, &RunNotFoundError{RunID: runID}
	}
	return copyRun(run), nil
}

func (s *MemoryCommissionRunStore) GetActiveRun(_ context.Context, periodID string) (*CommissionRun, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	run := s.activeRunLocked(periodID)
	if run == nil {
		return nil, nil
	}
	return copyRun(run), nil
}

func (s *MemoryCommissionRunStore) LatestRun(_ context.Context, periodID string) (*CommissionRun, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	latest := s.newestRunLocked(func(r *CommissionRun) bool { return r.PeriodID == periodID })
	if latest == nil {
		return nil, nil
	}
	return copyRun(latest), nil
}

// newestRunLocked returns the matching run with the highest number, or nil.
// The caller must hold the lock.
func (s *MemoryCommissionRunStore) newestRunLocked(match func(*CommissionRun) bool) *CommissionRun {
	var newest *CommissionRun
	for _, r := range s.runs {
		if match(r) && (newest == nil || r.RunNumber > newest.RunNumber) {
			newest = r
		}
	}
	return newest
}

func (s *MemoryCommissionRunStore) LastUses(_ context.Context, periodID string) (StructureUses, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.lastUsesLocked(periodID), nil
}

func (s *MemoryCommissionRunStore) GetRunStructures(_ context.Context, runID uuid.UUID) ([]RunStructure, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if _, ok := s.runs[runID]; !ok {
		return nil, &RunNotFoundError{RunID: runID}
	}
	return copyRunStructures(s.structures[runID]), nil
}

func (s *MemoryCommissionRunStore) NameMoves(_ context.Context, runID uuid.UUID) (NameComparison, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	run, ok := s.runs[runID]
	if !ok {
		return NameComparison{}, &RunNotFoundError{RunID: runID}
	}
	before := s.runOfEarlierPeriodLocked(run.PeriodID)
	if before == nil {
		return NameComparison{}, nil
	}
	id := before.ID
	return NameComparison{ComparedWith: &id, Moves: nameMoves(s.structures[id], s.structures[runID])}, nil
}

// runOfEarlierPeriodLocked finds the nearest earlier period with a run that is not
// voided, and returns that run or nil. The caller must hold the lock.
func (s *MemoryCommissionRunStore) runOfEarlierPeriodLocked(periodID string) *CommissionRun {
	first := map[string]int64{}
	for _, r := range s.runs {
		if n, ok := first[r.PeriodID]; !ok || r.RunNumber < n {
			first[r.PeriodID] = r.RunNumber
		}
	}
	var nearest *CommissionRun
	for _, r := range s.runs {
		if r.Status == RunStatusVoided || first[r.PeriodID] >= first[periodID] {
			continue
		}
		if nearest == nil || first[r.PeriodID] > first[nearest.PeriodID] {
			nearest = r
		}
	}
	return nearest
}

// copyRun returns a caller-owned copy. The struct copy alone is not enough:
// every reference field would stay aliased to store state, letting a caller
// write through a returned value and silently change what the store hands
// everyone else. CarryForward is a json.RawMessage (a slice), and the three
// optional fields are pointers.
//
// Postgres scans fresh values on every read, so this is parity, not just
// hygiene: without it a suite case that mutates a returned run would pass
// against the real store and corrupt this one.
func copyRun(run *CommissionRun) *CommissionRun {
	cp := *run
	cp.CarryForward = cloneRaw(run.CarryForward)
	if run.CompletedAt != nil {
		completed := *run.CompletedAt
		cp.CompletedAt = &completed
	}
	if run.VoidedAt != nil {
		voided := *run.VoidedAt
		cp.VoidedAt = &voided
	}
	if run.SupersededBy != nil {
		superseded := *run.SupersededBy
		cp.SupersededBy = &superseded
	}
	return &cp
}

// SaveResults replaces every row for (runID, planID). Rows keep insertion
// order within the slice, and ids increase monotonically, matching the
// Postgres BIGSERIAL and ORDER BY id contract.
func (s *MemoryCommissionRunStore) SaveResults(_ context.Context, runID uuid.UUID, planID config.PlanStructureID, results []CommissionResultInput) error {
	// Validate the whole batch before touching storage, so one bad row cannot
	// leave the good ones half-written. Postgres gets this from its
	// transaction.
	if err := validateResultInputs(planID, results); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	run, ok := s.runs[runID]
	if !ok {
		return &RunNotFoundError{RunID: runID}
	}
	if run.Status != RunStatusRunning {
		return &RunNotRunningError{RunID: runID, Status: run.Status}
	}
	name, err := structureForResults(runID, s.structures[runID], planID)
	if err != nil {
		return err
	}

	// Drop this structure's prior rows, keeping every other structure.
	kept := make([]CommissionResult, 0, len(s.results[runID]))
	for _, r := range s.results[runID] {
		if r.PlanStructureID != planID {
			kept = append(kept, r)
		}
	}
	for _, in := range results {
		kept = append(kept, CommissionResult{
			ID:              s.nextID,
			RunID:           runID,
			PlanStructureID: planID,
			Structure:       name,
			EarnerID:        in.EarnerID,
			DollarAmount:    in.DollarAmount,
			// Clone: the caller keeps its slice, and Postgres copies the
			// bytes on write. Storing the caller's array would let a later
			// mutation rewrite persisted state.
			Detail: cloneRaw(in.Detail),
		})
		s.nextID++
	}
	// Already ordered by construction — the filter preserves order and new
	// ids are strictly larger — but the contract is "ordered by id ascending"
	// and enforcing it directly is cheaper than depending on that argument
	// staying true.
	sort.Slice(kept, func(i, j int) bool { return kept[i].ID < kept[j].ID })
	s.results[runID] = kept
	return nil
}

// GetResults returns a run's rows ordered by id ascending, whatever the run's
// status. A voided run's results stay readable for audit.
func (s *MemoryCommissionRunStore) GetResults(_ context.Context, runID uuid.UUID) ([]CommissionResult, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if _, ok := s.runs[runID]; !ok {
		return nil, &RunNotFoundError{RunID: runID}
	}
	return copyResults(s.results[runID]), nil
}

// copyResults returns caller-owned rows. A plain copy() would be shallow,
// leaving every Detail aliased to the store's buffer, so a caller mutating a
// returned row would corrupt stored state. Postgres returns independent
// bytes; this is what keeps the two implementations alike.
//
// Empty returns nil, not an empty slice. The Postgres store's row scan never
// appends, so it hands back nil, and a caller testing == nil would otherwise
// see different answers from the two implementations. The suite only checks
// len(), so it cannot catch that on its own.
func copyResults(in []CommissionResult) []CommissionResult {
	if len(in) == 0 {
		return nil
	}
	out := make([]CommissionResult, len(in))
	for i, r := range in {
		r.Detail = cloneRaw(r.Detail)
		out[i] = r
	}
	return out
}

// GetLiveResults returns the period's current results. Resolving the run and
// reading its rows happens under one lock, matching the Postgres store's
// single statement, so a replacement cannot land between the two.
func (s *MemoryCommissionRunStore) GetLiveResults(_ context.Context, periodID string) ([]CommissionResult, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	run := s.activeRunLocked(periodID)
	if run == nil || run.Status != RunStatusComplete {
		return nil, nil
	}
	return copyResults(s.results[run.ID]), nil
}
