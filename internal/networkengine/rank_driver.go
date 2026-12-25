package networkengine

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/config"
	"github.com/mlmforge/mlmforge/internal/period"
)

// RankDriver runs per-period rank evaluation: it sizes and builds the prior
// axis, fetches history, evaluates, and persists. The caller wires the
// EngineClient (LoadPlan + tree) before using the driver.
type RankDriver struct {
	client   *EngineClient
	store    QualificationHistoryStore
	plan     *config.CompensationPlan
	provider PeriodInputProvider
	seq      *period.Sequence
}

// NewRankDriver builds the period sequence from the plan. A missing start_date
// is a loud error (design BR6).
func NewRankDriver(
	client *EngineClient, store QualificationHistoryStore,
	plan *config.CompensationPlan, provider PeriodInputProvider,
) (*RankDriver, error) {
	if client == nil || store == nil || plan == nil || provider == nil {
		return nil, fmt.Errorf("rank driver: client, store, plan, and provider are all required")
	}
	if plan.Period.StartDate == nil || *plan.Period.StartDate == "" {
		return nil, fmt.Errorf("rank driver: plan period start_date is required")
	}
	seq, err := period.NewSequence(plan.Period.Length, *plan.Period.StartDate)
	if err != nil {
		return nil, fmt.Errorf("rank driver: %w", err)
	}
	return &RankDriver{client: client, store: store, plan: plan, provider: provider, seq: seq}, nil
}

// guardAfterStart rejects evaluation of a period before the plan begins (BR9).
func (d *RankDriver) guardAfterStart(asOf time.Time) error {
	if d.seq.IsBeforeStart(asOf) {
		return fmt.Errorf("rank driver: %s is before the plan start period", d.seq.Label(asOf))
	}
	return nil
}

// EvaluatePeriod evaluates and persists the period containing asOf. It builds
// the strictly-prior axis (sized by MaxHistoryDepth), fetches that history,
// and evaluates with persistence. The axis is empty only when the plan has no
// time gate (depth 0), so HEU-446's TimeGateWithoutHistory guard never trips.
//
// The error wraps *StructuresChangedError when the period was ranked on other
// saved structures and opts does not hold AcceptingChangedStructures.
func (d *RankDriver) EvaluatePeriod(ctx context.Context, structures ResolvedStructures, asOf time.Time, opts ...EvaluateRanksOption) (*EvaluationResultDTO, error) {
	if err := d.guardAfterStart(asOf); err != nil {
		return nil, err
	}
	periodID := d.seq.Label(asOf)
	inputs, err := d.provider.InputsFor(ctx, periodID)
	if err != nil {
		return nil, fmt.Errorf("rank driver: inputs for %s: %w", periodID, err)
	}
	// Normalize nil to empty. EvaluateRanksRequest.Distributors and .VolumeSources
	// have no omitempty, so a nil map/slice marshals to JSON null. Since HEU-626
	// the matching Rust EvaluationInputs fields read null as empty, so this is
	// belt and braces rather than a requirement — it keeps the wire bytes tidy
	// and predates the engine-side fix. Do not treat it as load-bearing: it only
	// ever bound Go callers, and a non-Go client sending null is fine now.
	// HistoryWindow and History do have omitempty, so they are omitted when
	// empty, not sent as null.
	if inputs.VolumeSources == nil {
		inputs.VolumeSources = []VolumeSourceDTO{}
	}
	// Copy distributors into a fresh map so the provider's stored inputs are never
	// mutated, normalizing each entry's nil ActiveProducts to []. The copy is the
	// load-bearing part; the normalization is the same belt-and-braces as above,
	// one level down, since the Rust active_products field now reads null as
	// empty too. A nil source map yields an empty {} here.
	distributors := make(map[string]DistributorPrimitivesDTO, len(inputs.Distributors))
	for k, dp := range inputs.Distributors {
		if dp.ActiveProducts == nil {
			dp.ActiveProducts = []string{}
		}
		distributors[k] = dp
	}
	inputs.Distributors = distributors
	depth := config.MaxHistoryDepth(d.plan)
	axis := d.seq.PriorLabels(asOf, depth) // DESC; nil when depth == 0
	ids, err := distributorIDs(inputs.Distributors)
	if err != nil {
		return nil, err
	}
	_, hist, err := BuildHistoryWindow(ctx, d.store, ids, axis)
	if err != nil {
		return nil, fmt.Errorf("rank driver: build history for %s: %w", periodID, err)
	}
	req := EvaluateRanksRequest{
		Distributors:  inputs.Distributors,
		VolumeSources: inputs.VolumeSources,
		HistoryWindow: axis,
		History:       hist,
	}
	// Last, so that opts cannot send the ranks to another period or store.
	opts = append(slices.Clone(opts), WithPersistence(periodID, d.store))
	result, err := d.client.EvaluateRanks(ctx, structures, req, opts...)
	if err != nil {
		return result, fmt.Errorf("rank driver: evaluate %s: %w", periodID, err)
	}
	return result, nil
}

// Backfill evaluates each period from the one containing from to the one
// containing to, oldest-first, with persistence on, so later periods read
// earlier periods' freshly persisted rows. It is fail-stop: the first failing
// period stops the run and is named in the error. On failure, periods evaluated
// before the failing one stay persisted; re-running re-evaluates and replaces
// them (SaveResult is a full replacement), so partial progress is safe to retry
// with the same structures.
//
// A period that was ranked on other saved structures is a failure, as in
// EvaluatePeriod.
func (d *RankDriver) Backfill(ctx context.Context, structures ResolvedStructures, from, to time.Time, opts ...EvaluateRanksOption) error {
	if err := d.guardAfterStart(from); err != nil {
		return err
	}
	starts := d.seq.PeriodStartsInRange(from, to)
	if len(starts) == 0 {
		return fmt.Errorf("rank driver: empty backfill range from=%s to=%s", from.Format("2006-01-02"), to.Format("2006-01-02"))
	}
	for _, asOf := range starts {
		if _, err := d.EvaluatePeriod(ctx, structures, asOf, opts...); err != nil {
			return fmt.Errorf("rank driver: backfill stopped at %s: %w", d.seq.Label(asOf), err)
		}
	}
	return nil
}

// distributorIDs parses the request's distributor map keys into sorted UUIDs.
// A non-UUID key is a loud error, named, before any engine call. The sort is for
// determinism only (e.g. stable logging); BuildHistoryWindow consumes the slice
// as an unordered set, so order does not affect output.
func distributorIDs(m map[string]DistributorPrimitivesDTO) ([]uuid.UUID, error) {
	ids := make([]uuid.UUID, 0, len(m))
	for k := range m {
		id, err := uuid.Parse(k)
		if err != nil {
			return nil, fmt.Errorf("rank driver: invalid distributor id %q: %w", k, err)
		}
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i].String() < ids[j].String() })
	return ids, nil
}
