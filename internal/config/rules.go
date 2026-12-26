package config

import (
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/mlmforge/mlmforge/internal/dec"
	"github.com/shopspring/decimal"
)

// startDateLayout is RFC 3339 full-date, matching the schema's
// "format": "date" on /period/start_date.
const startDateLayout = "2006-01-02"

var one = decimal.NewFromInt(1)

// validateBusinessRules runs all business-rule checks against a parsed
// CompensationPlan. Returns a slice of ValidationError. An empty slice
// means the plan passed all checks.
func validateBusinessRules(plan *CompensationPlan) []ValidationError {
	var errs []ValidationError
	ranks := rankNames(plan)
	structs := structureNames(plan)

	errs = append(errs, validateEnvelope(plan)...)
	errs = append(errs, validateCurrency(plan)...)
	errs = append(errs, validateMinorUnits(plan)...)
	errs = append(errs, validateRankNames(plan)...)
	errs = append(errs, validateStructureNames(plan)...)
	errs = append(errs, validateStructureIDs(plan)...)
	errs = append(errs, validatePeriod(plan)...)
	errs = append(errs, validateRanks(plan, structs)...)
	errs = append(errs, validateRankThresholds(plan)...)
	errs = append(errs, validateDistributorCountFields(plan)...)
	errs = append(errs, validateStructureRefs(plan, ranks)...)
	errs = append(errs, validateCompression(plan, ranks)...)
	errs = append(errs, validateBonuses(plan, ranks)...)
	errs = append(errs, validateRateKeyWidths(plan)...)
	errs = append(errs, validatePlacement(plan, structs)...)
	errs = append(errs, validateEligibility(plan)...)
	errs = append(errs, validatePassUp(plan)...)
	errs = append(errs, validateBoardPlanCompanion(plan)...)
	errs = append(errs, validateStreamlineCompanion(plan)...)
	errs = append(errs, validateStreamlineCommission(plan)...)
	errs = append(errs, validateCrossFieldRules(plan, ranks)...)
	return limitErrors(errs)
}

// validatePeriod checks that start_date is present and is a valid YYYY-MM-DD
// date.
func validatePeriod(plan *CompensationPlan) []ValidationError {
	if plan.Period.StartDate == nil || *plan.Period.StartDate == "" {
		return []ValidationError{{
			Path:     "/period/start_date",
			Code:     "missing_required_field",
			Message:  "start_date is required",
			Severity: SeverityError,
		}}
	}
	if _, err := time.Parse(startDateLayout, *plan.Period.StartDate); err != nil {
		return []ValidationError{{
			Path:     "/period/start_date",
			Code:     "invalid_value",
			Message:  fmt.Sprintf("start_date %s is not a valid YYYY-MM-DD date", quoteKey(*plan.Period.StartDate)),
			Severity: SeverityError,
		}}
	}
	return nil
}

// --- Helpers ---

// structureNames returns a set of defined structure names for fast lookup.
func structureNames(plan *CompensationPlan) map[string]bool {
	names := make(map[string]bool, len(plan.Structures))
	for _, s := range plan.Structures {
		names[s.Name] = true
	}
	return names
}

// rankNames returns a set of defined rank names for fast lookup.
func rankNames(plan *CompensationPlan) map[string]bool {
	names := make(map[string]bool, len(plan.Ranks))
	for _, r := range plan.Ranks {
		names[r.Name] = true
	}
	return names
}

// getRateTable extracts the rate table from a resolved commission config.
// Returns nil if the commission type does not have a rate table.
func getRateTable(commission Commission) map[string]map[string]dec.Amount {
	switch rc := commission.(type) {
	case *UnilevelCommission:
		return rc.RateTable
	case *MatrixCommission:
		return rc.RateTable
	case *StairstepCommission:
		return rc.RateTable
	case *GenerationCommission:
		return rc.RateTable
	default:
		return nil
	}
}

// validateU8MapKeys appends an error for each key of a level/depth-keyed rate
// map that is not representable as a u8 (0-255).
func validateU8MapKeys(m map[string]dec.Amount, path string) []ValidationError {
	var errs []ValidationError

	// Sorted so the reported spelling pair is stable. Go map iteration order is
	// randomized, and a collision message that names a different key each run is
	// not something a plan author can act on.
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	seen := make(map[uint64]string, len(keys))
	for _, key := range keys {
		// ParseUint(_, 10, 8) accepts exactly a Rust u8 key: digits only (no
		// sign), 0-255. This matches the schema propertyNames pattern, so the
		// bypass-path Go guard is as strict as the happy-path schema gate (Atoi
		// would leak signed forms like "-0" that Rust u8 rejects).
		n, err := strconv.ParseUint(key, 10, 8)
		if err != nil {
			errs = append(errs, ValidationError{
				Path:     path + "/" + pointerToken(key),
				Code:     "invalid_value",
				Message:  fmt.Sprintf("rate key %s must be an integer in [0, 255]", quoteKey(key)),
				Severity: SeverityError,
			})
			continue
		}

		// The schema pattern is `^0*(...)`, so "1" and "01" are both valid
		// property names that name the same Rust u8 entry. One rate would
		// silently win. The engine rejects this (HEU-648); catching it here
		// means the author gets a path and both spellings instead of a serde
		// message from the worker.
		if prev, dup := seen[n]; dup {
			errs = append(errs, ValidationError{
				Path:     path,
				Code:     "duplicate_value",
				Message:  fmt.Sprintf("rate keys %s and %s both mean level %d; use one spelling", quoteKey(prev), quoteKey(key), n),
				Severity: SeverityError,
			})
			continue
		}
		seen[n] = key
	}
	return errs
}

// validateRateTableU8Keys applies validateU8MapKeys to the inner (level) keys of
// a rank-by-level rate table. Outer keys are rank names (String on both sides)
// and are not checked here.
func validateRateTableU8Keys(rt map[string]map[string]dec.Amount, path string) []ValidationError {
	var errs []ValidationError
	for _, rank := range slices.Sorted(maps.Keys(rt)) {
		errs = append(errs, validateU8MapKeys(rt[rank], path+"/"+pointerToken(rank))...)
	}
	return errs
}

// validateRateKeyWidths checks that every level/depth-keyed rate map uses keys
// representable as a u8 (0-255). Rank-name-keyed maps (rank_rates, amounts) are
// not checked.
func validateRateKeyWidths(plan *CompensationPlan) []ValidationError {
	var errs []ValidationError

	// Bonus rate maps.
	if plan.Bonuses.Matching != nil {
		errs = append(errs, validateU8MapKeys(plan.Bonuses.Matching.Rates, "/bonuses/matching/rates")...)
	}
	if plan.Bonuses.LeadershipDevelopment != nil {
		errs = append(errs, validateU8MapKeys(plan.Bonuses.LeadershipDevelopment.Rates, "/bonuses/leadership_development/rates")...)
	}
	if plan.Bonuses.Infinity != nil {
		errs = append(errs, validateU8MapKeys(plan.Bonuses.Infinity.DecreasingRates, "/bonuses/infinity/decreasing_rates")...)
	}
	if plan.Bonuses.MatrixCompletion != nil {
		errs = append(errs, validateU8MapKeys(plan.Bonuses.MatrixCompletion.PerLevel, "/bonuses/matrix_completion/per_level")...)
	}
	if plan.Bonuses.FastStart != nil {
		errs = append(errs, validateRateTableU8Keys(plan.Bonuses.FastStart.RateTable, "/bonuses/fast_start/rate_table")...)
	}

	// Per-structure commission rate maps.
	for i, s := range plan.Structures {
		base := fmt.Sprintf("/structures/%d/commission", i)
		switch rc := s.resolvedCommission.(type) {
		case *GenerationCommission:
			errs = append(errs, validateU8MapKeys(rc.Generation.GenerationRates, base+"/generation/generation_rates")...)
		case *StairstepCommission:
			if rc.Breakaway != nil && rc.Breakaway.Overrides.Generation != nil {
				errs = append(errs, validateU8MapKeys(rc.Breakaway.Overrides.Generation.GenerationRates, base+"/breakaway/overrides/generation/generation_rates")...)
			}
		}
		// Rank-by-level rate tables (Unilevel/Matrix/Stairstep/Generation): inner keys.
		errs = append(errs, validateRateTableU8Keys(getRateTable(s.resolvedCommission), base+"/rate_table")...)
	}

	return errs
}

// rankOrdinalMap returns a map from rank name to ordinal.
func rankOrdinalMap(plan *CompensationPlan) map[string]uint16 {
	m := make(map[string]uint16, len(plan.Ranks))
	for _, r := range plan.Ranks {
		m[r.Name] = r.Ordinal
	}
	return m
}

// --- Name rules ---

// validateRankNames checks that rank names are non-empty and unique.
func validateRankNames(plan *CompensationPlan) []ValidationError {
	var errs []ValidationError
	seen := make(map[string]bool)
	for i, r := range plan.Ranks {
		if r.Name == "" {
			errs = append(errs, ValidationError{
				Path:     fmt.Sprintf("/ranks/%d/name", i),
				Code:     "missing_required_field",
				Message:  fmt.Sprintf("rank at index %d has an empty name", i),
				Severity: SeverityError,
			})
			// Keeping "" out of seen stops a second empty name being
			// reported as a duplicate on top of its own error.
			continue
		}
		if seen[r.Name] {
			errs = append(errs, ValidationError{
				Path:     "/ranks",
				Code:     "duplicate_rank_name",
				Message:  fmt.Sprintf("duplicate rank name: %s", quoteKey(r.Name)),
				Severity: SeverityError,
			})
		}
		seen[r.Name] = true
	}
	return errs
}

// validateStructureNames checks for duplicate structure names.
func validateStructureNames(plan *CompensationPlan) []ValidationError {
	var errs []ValidationError
	seen := make(map[string]bool)
	for _, s := range plan.Structures {
		if seen[s.Name] {
			errs = append(errs, ValidationError{
				Path:     "/structures",
				Code:     "duplicate_structure_name",
				Message:  fmt.Sprintf("duplicate structure name: %s", quoteKey(s.Name)),
				Severity: SeverityError,
			})
		}
		seen[s.Name] = true
	}
	return errs
}

// validateStructureIDs checks for structures that share an ID.
func validateStructureIDs(plan *CompensationPlan) []ValidationError {
	var errs []ValidationError
	names := make(map[PlanStructureID]string, len(plan.Structures))
	for i, s := range plan.Structures {
		first, repeated := names[s.ID]
		if !repeated {
			names[s.ID] = s.Name
			continue
		}
		errs = append(errs, ValidationError{
			Path:     fmt.Sprintf("/structures/%d/id", i),
			Code:     "duplicate_structure_id",
			Message:  fmt.Sprintf("structures %s and %s have the same `id`, %s; each structure needs its own. If one of them is new, give it a new UUID.", quoteKey(first), quoteKey(s.Name), s.ID),
			Severity: SeverityError,
		})
	}
	return errs
}

// --- Rank rules ---

// validateRanks checks rank ordinals, structure references, and cross-field
// constraints within rank definitions.
func validateRanks(plan *CompensationPlan, structs map[string]bool) []ValidationError {
	var errs []ValidationError
	ordinals := rankOrdinalMap(plan)

	// Ordinals must be strictly ascending with no duplicates.
	seen := make(map[uint16]string, len(plan.Ranks))
	var prevOrdinal uint16
	hasPrev := false
	for i, r := range plan.Ranks {
		if r.Ordinal == 0 {
			errs = append(errs, ValidationError{
				Path:     fmt.Sprintf("/ranks/%d/ordinal", i),
				Code:     "value_out_of_range",
				Message:  fmt.Sprintf("rank %s has ordinal %d; ordinals start at 1", quoteKey(r.Name), r.Ordinal),
				Severity: SeverityError,
			})
		}
		if existing, dup := seen[r.Ordinal]; dup {
			errs = append(errs, ValidationError{
				Path:     fmt.Sprintf("/ranks/%d/ordinal", i),
				Code:     "ordering_violation",
				Message:  fmt.Sprintf("rank %s has duplicate ordinal %d (same as %s)", quoteKey(r.Name), r.Ordinal, quoteKey(existing)),
				Severity: SeverityError,
			})
		} else if hasPrev && r.Ordinal <= prevOrdinal {
			errs = append(errs, ValidationError{
				Path:     fmt.Sprintf("/ranks/%d/ordinal", i),
				Code:     "ordering_violation",
				Message:  fmt.Sprintf("rank %s ordinal %d is not ascending (previous was %d)", quoteKey(r.Name), r.Ordinal, prevOrdinal),
				Severity: SeverityError,
			})
		}
		seen[r.Ordinal] = r.Name
		prevOrdinal = r.Ordinal
		hasPrev = true

		// qualified_structures must reference defined structures.
		for j, qs := range r.QualifiedStructures {
			if !structs[qs] {
				errs = append(errs, ValidationError{
					Path:     fmt.Sprintf("/ranks/%d/qualified_structures/%d", i, j),
					Code:     "undefined_reference",
					Message:  fmt.Sprintf("rank %s references undefined structure %s in qualified_structures", quoteKey(r.Name), quoteKey(qs)),
					Severity: SeverityError,
				})
			}
		}

		// qualification.structures[].structure must reference defined structures.
		for j, sq := range r.Qualification.Structures {
			if !structs[sq.Structure] {
				errs = append(errs, ValidationError{
					Path:     fmt.Sprintf("/ranks/%d/qualification/structures/%d/structure", i, j),
					Code:     "undefined_reference",
					Message:  fmt.Sprintf("rank %s qualification references undefined structure %s", quoteKey(r.Name), quoteKey(sq.Structure)),
					Severity: SeverityError,
				})
			}

			capPath := fmt.Sprintf("/ranks/%d/qualification/structures/%d/max_group_volume_per_leg", i, j)
			fractionPath := fmt.Sprintf("/ranks/%d/qualification/structures/%d/max_group_volume_per_leg_fraction", i, j)
			fraction := sq.MaxGroupVolumePerLegFraction
			if sq.MaxGroupVolumePerLeg.IsNegative() {
				errs = append(errs, ValidationError{
					Path:     capPath,
					Code:     "value_out_of_range",
					Message:  fmt.Sprintf("rank %s structure %s max_group_volume_per_leg must be non-negative, got %v", quoteKey(r.Name), quoteKey(sq.Structure), sq.MaxGroupVolumePerLeg),
					Severity: SeverityError,
				})
			} else if sq.MaxGroupVolumePerLeg.IsPositive() && sq.GroupVolume.IsPositive() && sq.MaxGroupVolumePerLeg.GreaterThanOrEqual(sq.GroupVolume.Decimal) {
				errs = append(errs, ValidationError{
					Path:     capPath,
					Code:     "cross_field_dependency",
					Message:  fmt.Sprintf("rank %s structure %s max_group_volume_per_leg (%v) is at or above group_volume (%v)", quoteKey(r.Name), quoteKey(sq.Structure), sq.MaxGroupVolumePerLeg, sq.GroupVolume),
					Severity: SeverityWarning,
				})
			}
			if fraction.IsNegative() || fraction.GreaterThan(one) {
				errs = append(errs, ValidationError{
					Path:     fractionPath,
					Code:     "value_out_of_range",
					Message:  fmt.Sprintf("rank %s structure %s max_group_volume_per_leg_fraction must be a fraction in [0, 1], got %v", quoteKey(r.Name), quoteKey(sq.Structure), fraction),
					Severity: SeverityError,
				})
			}
			if sq.MaxGroupVolumePerLeg.IsPositive() && fraction.IsPositive() {
				errs = append(errs, ValidationError{
					Path:     fractionPath,
					Code:     "cross_field_dependency",
					Message:  fmt.Sprintf("rank %s structure %s sets both max_group_volume_per_leg and max_group_volume_per_leg_fraction", quoteKey(r.Name), quoteKey(sq.Structure)),
					Severity: SeverityError,
				})
			}

			// distributor_count.min_rank must reference a lower-ordinal rank.
			if sq.DistributorCount != nil && sq.DistributorCount.MinRank != "" {
				refOrd, exists := ordinals[sq.DistributorCount.MinRank]
				if !exists {
					errs = append(errs, ValidationError{
						Path:     fmt.Sprintf("/ranks/%d/qualification/structures/%d/distributor_count/min_rank", i, j),
						Code:     "undefined_reference",
						Message:  fmt.Sprintf("rank %s distributor_count references undefined rank %s", quoteKey(r.Name), quoteKey(sq.DistributorCount.MinRank)),
						Severity: SeverityError,
					})
				} else if refOrd >= r.Ordinal {
					errs = append(errs, ValidationError{
						Path:     fmt.Sprintf("/ranks/%d/qualification/structures/%d/distributor_count/min_rank", i, j),
						Code:     "ordering_violation",
						Message:  fmt.Sprintf("rank %s distributor_count.min_rank %s must be lower ordinal than %d", quoteKey(r.Name), quoteKey(sq.DistributorCount.MinRank), r.Ordinal),
						Severity: SeverityError,
					})
				}
			}

			// leg_quality contains_rank predicates: min_rank must reference a
			// defined rank of lower ordinal than this rank. Mirrors the
			// distributor_count.min_rank check above.
			for k, lq := range sq.LegQuality {
				// Skip predicates the rank check does not apply to: a
				// contains_personal_volume predicate has no min_rank, and an
				// empty min_rank on a contains_rank predicate is a malformed
				// predicate the JSON schema already rejects (its contains_rank
				// variant requires a non-empty min_rank). Skipping here avoids
				// a confusing undefined_reference for "".
				if lq.Predicate.Type != "contains_rank" || lq.Predicate.MinRank == "" {
					continue
				}
				refOrd, exists := ordinals[lq.Predicate.MinRank]
				if !exists {
					errs = append(errs, ValidationError{
						Path:     fmt.Sprintf("/ranks/%d/qualification/structures/%d/leg_quality/%d/predicate/min_rank", i, j, k),
						Code:     "undefined_reference",
						Message:  fmt.Sprintf("rank %s leg_quality references undefined rank %s", quoteKey(r.Name), quoteKey(lq.Predicate.MinRank)),
						Severity: SeverityError,
					})
				} else if refOrd >= r.Ordinal {
					errs = append(errs, ValidationError{
						Path:     fmt.Sprintf("/ranks/%d/qualification/structures/%d/leg_quality/%d/predicate/min_rank", i, j, k),
						Code:     "ordering_violation",
						Message:  fmt.Sprintf("rank %s leg_quality.min_rank %s must be lower ordinal than %d", quoteKey(r.Name), quoteKey(lq.Predicate.MinRank), r.Ordinal),
						Severity: SeverityError,
					})
				}
			}
		}

		if r.Qualification.Window != nil {
			w := r.Qualification.Window
			if _, exists := ordinals[w.ThresholdRank]; !exists {
				errs = append(errs, ValidationError{
					Path:     fmt.Sprintf("/ranks/%d/qualification/window/threshold_rank", i),
					Code:     "undefined_reference",
					Message:  fmt.Sprintf("rank %s window references undefined rank %s", quoteKey(r.Name), quoteKey(w.ThresholdRank)),
					Severity: SeverityError,
				})
			}
			if w.QualifyingPeriods < 1 || w.WindowPeriods < 1 {
				errs = append(errs, ValidationError{
					Path:     fmt.Sprintf("/ranks/%d/qualification/window", i),
					Code:     "cross_field_dependency",
					Message:  fmt.Sprintf("rank %s window qualifying_periods and window_periods must each be >= 1", quoteKey(r.Name)),
					Severity: SeverityError,
				})
			} else if w.QualifyingPeriods > w.WindowPeriods {
				errs = append(errs, ValidationError{
					Path:     fmt.Sprintf("/ranks/%d/qualification/window", i),
					Code:     "cross_field_dependency",
					Message:  fmt.Sprintf("rank %s qualifying_periods (%d) exceeds window_periods (%d)", quoteKey(r.Name), w.QualifyingPeriods, w.WindowPeriods),
					Severity: SeverityError,
				})
			}
		}

		if r.Qualification.Tenure != nil {
			t := r.Qualification.Tenure
			if _, exists := ordinals[t.ThresholdRank]; !exists {
				errs = append(errs, ValidationError{
					Path:     fmt.Sprintf("/ranks/%d/qualification/tenure/threshold_rank", i),
					Code:     "undefined_reference",
					Message:  fmt.Sprintf("rank %s tenure references undefined rank %s", quoteKey(r.Name), quoteKey(t.ThresholdRank)),
					Severity: SeverityError,
				})
			}
			if t.Periods < 1 {
				errs = append(errs, ValidationError{
					Path:     fmt.Sprintf("/ranks/%d/qualification/tenure", i),
					Code:     "cross_field_dependency",
					Message:  fmt.Sprintf("rank %s tenure periods must be >= 1", quoteKey(r.Name)),
					Severity: SeverityError,
				})
			}
		}
	}

	errs = append(errs, validateBaseRank(plan)...)
	return errs
}

// validateBaseRank checks that the lowest rank sets no qualification requirement.
func validateBaseRank(plan *CompensationPlan) []ValidationError {
	if len(plan.Ranks) == 0 {
		return nil
	}
	baseIdx := 0
	for i, r := range plan.Ranks {
		if r.Ordinal < plan.Ranks[baseIdx].Ordinal {
			baseIdx = i
		}
	}
	base := plan.Ranks[baseIdx]
	q := base.Qualification
	var errs []ValidationError
	refuse := func(path, what string) {
		errs = append(errs, ValidationError{
			Path:     fmt.Sprintf("/ranks/%d/qualification", baseIdx) + path,
			Code:     "base_rank_has_requirements",
			Message:  fmt.Sprintf("base rank %s %s; the lowest rank must require nothing", quoteKey(base.Name), what),
			Severity: SeverityError,
		})
	}
	if len(q.RequiredProducts) > 0 {
		refuse("/required_products", fmt.Sprintf("requires products %s", listNames(q.RequiredProducts)))
	}
	if q.Window != nil {
		refuse("/window", "has a window")
	}
	if q.Tenure != nil {
		refuse("/tenure", "has a tenure requirement")
	}
	for j, sq := range q.Structures {
		at := fmt.Sprintf("/structures/%d", j)
		for _, f := range []struct {
			name  string
			value dec.Amount
		}{
			{"personal_volume", sq.PersonalVolume},
			{"group_volume", sq.GroupVolume},
			{"min_retail_volume", sq.MinRetailVolume},
		} {
			if !f.value.IsZero() {
				refuse(at+"/"+f.name, fmt.Sprintf("sets %s %v on structure %s", f.name, f.value, quoteKey(sq.Structure)))
			}
		}
		if sq.DistributorCount != nil {
			refuse(at+"/distributor_count", fmt.Sprintf("sets distributor_count on structure %s", quoteKey(sq.Structure)))
		}
		if len(sq.LegQuality) > 0 {
			refuse(at+"/leg_quality", fmt.Sprintf("sets leg_quality on structure %s", quoteKey(sq.Structure)))
		}
	}
	return errs
}

// validateRankThresholds checks that no rank volume threshold is negative.
func validateRankThresholds(plan *CompensationPlan) []ValidationError {
	var errs []ValidationError
	for i, r := range plan.Ranks {
		for j, sq := range r.Qualification.Structures {
			at := fmt.Sprintf("/ranks/%d/qualification/structures/%d", i, j)
			check := func(path, field string, v dec.Amount) {
				if !v.IsNegative() {
					return
				}
				errs = append(errs, ValidationError{
					Path:     at + path,
					Code:     "value_out_of_range",
					Message:  fmt.Sprintf("rank %s structure %s %s must be non-negative, got %v", quoteKey(r.Name), quoteKey(sq.Structure), field, v),
					Severity: SeverityError,
				})
			}
			check("/personal_volume", "personal_volume", sq.PersonalVolume)
			check("/group_volume", "group_volume", sq.GroupVolume)
			check("/min_retail_volume", "min_retail_volume", sq.MinRetailVolume)
			if sq.DistributorCount != nil {
				check("/distributor_count/min_leg_group_volume", "distributor_count.min_leg_group_volume", sq.DistributorCount.MinLegGroupVolume)
			}
			for k, lq := range sq.LegQuality {
				if lq.Predicate.Type == "contains_personal_volume" {
					check(fmt.Sprintf("/leg_quality/%d/predicate/min_personal_volume", k),
						fmt.Sprintf("leg_quality[%d].predicate.min_personal_volume", k), lq.Predicate.MinPersonalVolume)
				}
			}
		}
	}
	return errs
}

// validateDistributorCountFields checks that a distributor_count block names a min_rank and a search_mode.
func validateDistributorCountFields(plan *CompensationPlan) []ValidationError {
	var errs []ValidationError
	for i, r := range plan.Ranks {
		for j, sq := range r.Qualification.Structures {
			dc := sq.DistributorCount
			if dc == nil {
				continue
			}
			for _, f := range []struct {
				name  string
				value string
			}{
				{"min_rank", dc.MinRank},
				{"search_mode", dc.SearchMode},
			} {
				if f.value != "" {
					continue
				}
				errs = append(errs, ValidationError{
					Path:     fmt.Sprintf("/ranks/%d/qualification/structures/%d/distributor_count/%s", i, j, f.name),
					Code:     "missing_required_field",
					Message:  fmt.Sprintf("rank %s structure %s distributor_count.%s is required", quoteKey(r.Name), quoteKey(sq.Structure), f.name),
					Severity: SeverityError,
				})
			}
		}
	}
	return errs
}

// validateStructureRefs checks cross-references within structure definitions,
// including boundary_rank references and binary pairing constraints.
func validateStructureRefs(plan *CompensationPlan, ranks map[string]bool) []ValidationError {
	var errs []ValidationError

	for i, s := range plan.Structures {
		switch rc := s.resolvedCommission.(type) {
		case *GenerationCommission:
			if rc.Generation.MaxGenerations < 1 {
				errs = append(errs, ValidationError{
					Path:     fmt.Sprintf("/structures/%d/commission/generation/max_generations", i),
					Code:     "value_out_of_range",
					Message:  "max_generations must be >= 1 (per-rank overrides may be 0)",
					Severity: SeverityError,
				})
			}
			if rc.Generation.BoundaryRank != "" && !ranks[rc.Generation.BoundaryRank] {
				errs = append(errs, ValidationError{
					Path:     fmt.Sprintf("/structures/%d/commission/generation/boundary_rank", i),
					Code:     "undefined_reference",
					Message:  fmt.Sprintf("structure %s generation boundary_rank references undefined rank %s", quoteKey(s.Name), quoteKey(rc.Generation.BoundaryRank)),
					Severity: SeverityError,
				})
			}
			for _, rankName := range slices.Sorted(maps.Keys(rc.Generation.MaxGenerationsPerRank)) {
				if !ranks[rankName] {
					errs = append(errs, ValidationError{
						Path:     fmt.Sprintf("/structures/%d/commission/generation/max_generations_per_rank", i),
						Code:     "undefined_reference",
						Message:  fmt.Sprintf("structure %s generation max_generations_per_rank references undefined rank %s", quoteKey(s.Name), quoteKey(rankName)),
						Severity: SeverityError,
					})
				}
			}
		case *StairstepCommission:
			if rc.Breakaway != nil {
				if rc.Breakaway.ThresholdRank != "" && !ranks[rc.Breakaway.ThresholdRank] {
					errs = append(errs, ValidationError{
						Path:     fmt.Sprintf("/structures/%d/commission/breakaway/threshold_rank", i),
						Code:     "undefined_reference",
						Message:  fmt.Sprintf("structure %s breakaway threshold_rank references undefined rank %s", quoteKey(s.Name), quoteKey(rc.Breakaway.ThresholdRank)),
						Severity: SeverityError,
					})
				}
				if rc.Breakaway.Overrides.Differential != nil {
					for _, rankName := range slices.Sorted(maps.Keys(rc.Breakaway.Overrides.Differential.RankRates)) {
						if !ranks[rankName] {
							errs = append(errs, ValidationError{
								Path:     fmt.Sprintf("/structures/%d/commission/breakaway/overrides/differential/rank_rates", i),
								Code:     "undefined_reference",
								Message:  fmt.Sprintf("structure %s breakaway differential rank_rates references undefined rank %s", quoteKey(s.Name), quoteKey(rankName)),
								Severity: SeverityError,
							})
						}
					}
				}
				if diff := rc.Breakaway.Overrides.Differential; diff != nil {
					path := fmt.Sprintf("/structures/%d/commission/breakaway/overrides/differential/min_override", i)
					switch diff.MinOverride.Type {
					case "rate":
						if diff.MinOverride.Value.IsNegative() || diff.MinOverride.Value.GreaterThan(one) {
							errs = append(errs, ValidationError{
								Path:     path,
								Code:     "out_of_range",
								Message:  fmt.Sprintf("structure %s breakaway differential min_override is a rate, so it must be in [0, 1], got %v", quoteKey(s.Name), diff.MinOverride.Value),
								Severity: SeverityError,
							})
						}
					case "currency":
						if diff.MinOverride.Value.IsNegative() {
							errs = append(errs, ValidationError{
								Path:     path,
								Code:     "out_of_range",
								Message:  fmt.Sprintf("structure %s breakaway differential min_override is currency, so it must be non-negative, got %v", quoteKey(s.Name), diff.MinOverride.Value),
								Severity: SeverityError,
							})
						}
					default:
						errs = append(errs, ValidationError{
							Path:     path,
							Code:     "undefined_reference",
							Message:  fmt.Sprintf("structure %s breakaway differential min_override type is %s, want \"rate\" or \"currency\"", quoteKey(s.Name), quoteKey(diff.MinOverride.Type)),
							Severity: SeverityError,
						})
					}
				}
				if rc.Breakaway.Overrides.FixedOverride != nil {
					for _, rankName := range slices.Sorted(maps.Keys(rc.Breakaway.Overrides.FixedOverride.RankRates)) {
						if !ranks[rankName] {
							errs = append(errs, ValidationError{
								Path:     fmt.Sprintf("/structures/%d/commission/breakaway/overrides/fixed_override/rank_rates", i),
								Code:     "undefined_reference",
								Message:  fmt.Sprintf("structure %s breakaway fixed_override rank_rates references undefined rank %s", quoteKey(s.Name), quoteKey(rankName)),
								Severity: SeverityError,
							})
						}
					}
				}
				if gen := rc.Breakaway.Overrides.Generation; gen != nil && gen.MaxGenerations < 1 {
					errs = append(errs, ValidationError{
						Path:     fmt.Sprintf("/structures/%d/commission/breakaway/overrides/generation/max_generations", i),
						Code:     "value_out_of_range",
						Message:  "max_generations must be >= 1",
						Severity: SeverityError,
					})
				}
				if rc.Breakaway.Overrides.Generation != nil && rc.Breakaway.Overrides.Generation.BoundaryRank != "" {
					if !ranks[rc.Breakaway.Overrides.Generation.BoundaryRank] {
						errs = append(errs, ValidationError{
							Path:     fmt.Sprintf("/structures/%d/commission/breakaway/overrides/generation/boundary_rank", i),
							Code:     "undefined_reference",
							Message:  fmt.Sprintf("structure %s breakaway generation boundary_rank references undefined rank %s", quoteKey(s.Name), quoteKey(rc.Breakaway.Overrides.Generation.BoundaryRank)),
							Severity: SeverityError,
						})
					}
				}
				// Multi-tier overrides: non-empty tiers, rate in [0, 1], and
				// at most 255 tiers. The schema also enforces these, but
				// rules.go owns the breakaway invariants alongside the
				// reference checks above. The 255 cap mirrors the engine's u8
				// depth floor: a 256th tier would panic the calculator.
				if rc.Breakaway.Overrides.Type == overrideStrategyMultiTier {
					tierCount := len(rc.Breakaway.Overrides.Tiers)
					if tierCount == 0 {
						errs = append(errs, ValidationError{
							Path:     fmt.Sprintf("/structures/%d/commission/breakaway/overrides/tiers", i),
							Code:     "invalid_value",
							Message:  fmt.Sprintf("structure %s breakaway multi_tier overrides must have at least one tier", quoteKey(s.Name)),
							Severity: SeverityError,
						})
					}
					if tierCount > 255 {
						errs = append(errs, ValidationError{
							Path:     fmt.Sprintf("/structures/%d/commission/breakaway/overrides/tiers", i),
							Code:     "invalid_value",
							Message:  fmt.Sprintf("structure %s breakaway multi_tier overrides has %d tiers; at most 255 are allowed", quoteKey(s.Name), tierCount),
							Severity: SeverityError,
						})
					}
					for k, tier := range rc.Breakaway.Overrides.Tiers {
						if tier.Rate.IsNegative() || tier.Rate.GreaterThan(one) {
							errs = append(errs, ValidationError{
								Path:     fmt.Sprintf("/structures/%d/commission/breakaway/overrides/tiers/%d/rate", i, k),
								Code:     "invalid_value",
								Message:  fmt.Sprintf("structure %s breakaway tier %d rate %s must be in [0, 1]", quoteKey(s.Name), k, tier.Rate),
								Severity: SeverityError,
							})
						}
					}
				}
			}
		case *StreamlineCommission:
			for _, level := range slices.Sorted(maps.Keys(rc.DynamicCompression)) {
				sl := rc.DynamicCompression[level]
				if sl.MinRank != "" && !ranks[sl.MinRank] {
					errs = append(errs, ValidationError{
						Path:     fmt.Sprintf("/structures/%d/commission/dynamic_compression/%s/min_rank", i, pointerToken(level)),
						Code:     "undefined_reference",
						Message:  fmt.Sprintf("structure %s dynamic_compression level %s references undefined rank %s", quoteKey(s.Name), quoteKey(level), quoteKey(sl.MinRank)),
						Severity: SeverityError,
					})
				}
			}
			if rc.Streams != nil {
				if rc.Streams.AdditionalPerRank == nil {
					errs = append(errs, ValidationError{
						Path:     fmt.Sprintf("/structures/%d/commission/streams/additional_per_rank", i),
						Code:     "missing_required_field",
						Message:  fmt.Sprintf("structure %s streams block is missing required additional_per_rank (use {} for none)", quoteKey(s.Name)),
						Severity: SeverityError,
					})
				}
				for _, rankName := range slices.Sorted(maps.Keys(rc.Streams.AdditionalPerRank)) {
					if !ranks[rankName] {
						errs = append(errs, ValidationError{
							Path:     fmt.Sprintf("/structures/%d/commission/streams/additional_per_rank", i),
							Code:     "undefined_reference",
							Message:  fmt.Sprintf("additional_per_rank references unknown rank %s", quoteKey(rankName)),
							Severity: SeverityError,
						})
					}
				}
			}
		case *BinaryCommission:
			if rc.Pairing != nil && rc.Pairing.CarryForwardCap != nil && rc.Pairing.VolumeAfterPayout != "carry_forward" {
				errs = append(errs, ValidationError{
					Path:     fmt.Sprintf("/structures/%d/commission/pairing/carry_forward_cap", i),
					Code:     "cross_field_dependency",
					Message:  fmt.Sprintf("structure %s has carry_forward_cap set but volume_after_payout is %s, not \"carry_forward\"", quoteKey(s.Name), quoteKey(rc.Pairing.VolumeAfterPayout)),
					Severity: SeverityError,
				})
			}
		}
	}

	return errs
}

// compressionOf extracts the compression config from a resolved commission config.
// Returns nil if the commission has none.
func compressionOf(commission Commission) *CompressionConfig {
	switch rc := commission.(type) {
	case *UnilevelCommission:
		return rc.Compression
	case *MatrixCommission:
		return rc.Compression
	case *StairstepCommission:
		return rc.Compression
	case *GenerationCommission:
		return rc.Compression
	default:
		return nil
	}
}

// validateCompression checks that a skip_below_rank block names a defined rank,
// enabled or not.
func validateCompression(plan *CompensationPlan, ranks map[string]bool) []ValidationError {
	var errs []ValidationError
	for i, s := range plan.Structures {
		c := compressionOf(s.resolvedCommission)
		if c == nil || c.Mode != compressionModeSkipBelowRank {
			continue
		}
		path := fmt.Sprintf("/structures/%d/commission/compression/rank_threshold", i)
		if c.RankThreshold == nil {
			errs = append(errs, ValidationError{
				Path:     path,
				Code:     "missing_required_field",
				Message:  fmt.Sprintf("structure %s compression rank_threshold is required when mode is %s", quoteKey(s.Name), c.Mode),
				Severity: SeverityError,
			})
			continue
		}
		if !ranks[*c.RankThreshold] {
			errs = append(errs, ValidationError{
				Path:     path,
				Code:     "undefined_reference",
				Message:  fmt.Sprintf("structure %s compression rank_threshold references undefined rank %s", quoteKey(s.Name), quoteKey(*c.RankThreshold)),
				Severity: SeverityError,
			})
		}
	}
	return errs
}

// --- Bonus rules ---

// validateBonuses checks bonus program configuration for referential integrity
// and cross-section dependencies.
func validateBonuses(plan *CompensationPlan, ranks map[string]bool) []ValidationError {
	var errs []ValidationError

	// pay_once_only requires track_achieved_rank.
	if plan.Bonuses.RankAdvancement != nil && plan.Bonuses.RankAdvancement.PayOnceOnly && !plan.RankTracking.TrackAchievedRank {
		errs = append(errs, ValidationError{
			Path:     "/bonuses/rank_advancement/pay_once_only",
			Code:     "cross_section_dependency",
			Message:  "pay_once_only requires rank_tracking.track_achieved_rank to be true",
			Severity: SeverityError,
		})
	}

	// matched_commission_types values are structure type names (e.g., "unilevel", "binary"),
	// NOT commission method names (e.g., "level", "pairing"). The field name is historical.
	if plan.Bonuses.Matching != nil {
		structureTypes := make(map[string]bool, len(plan.Structures))
		for _, s := range plan.Structures {
			structureTypes[s.Type] = true
		}
		validTypes := make([]string, 0, len(structureTypes))
		for t := range structureTypes {
			validTypes = append(validTypes, t)
		}
		sort.Strings(validTypes)
		for _, ct := range plan.Bonuses.Matching.MatchedCommissionTypes {
			if !structureTypes[ct] {
				errs = append(errs, ValidationError{
					Path:     "/bonuses/matching/matched_commission_types",
					Code:     "undefined_reference",
					Message:  fmt.Sprintf("matched_commission_types references unknown structure type %s (valid types: %s)", quoteKey(ct), listNames(validTypes)),
					Severity: SeverityError,
				})
			}
		}
	}

	// rank_advancement amounts must reference defined ranks.
	if plan.Bonuses.RankAdvancement != nil {
		for _, rankName := range slices.Sorted(maps.Keys(plan.Bonuses.RankAdvancement.Amounts)) {
			if !ranks[rankName] {
				errs = append(errs, ValidationError{
					Path:     "/bonuses/rank_advancement/amounts",
					Code:     "undefined_reference",
					Message:  fmt.Sprintf("rank_advancement references undefined rank %s", quoteKey(rankName)),
					Severity: SeverityError,
				})
			}
		}
	}

	// lifestyle tier min_rank must reference defined ranks.
	if plan.Bonuses.Lifestyle != nil {
		for i, tier := range plan.Bonuses.Lifestyle.Tiers {
			if tier.MinRank != "" && !ranks[tier.MinRank] {
				errs = append(errs, ValidationError{
					Path:     fmt.Sprintf("/bonuses/lifestyle/tiers/%d/min_rank", i),
					Code:     "undefined_reference",
					Message:  fmt.Sprintf("lifestyle tier references undefined rank %s", quoteKey(tier.MinRank)),
					Severity: SeverityError,
				})
			}
		}
	}

	// pool qualification min_rank must reference defined ranks.
	for i, pool := range plan.Bonuses.Pool {
		if pool.Qualification.MinRank != nil && *pool.Qualification.MinRank != "" && !ranks[*pool.Qualification.MinRank] {
			errs = append(errs, ValidationError{
				Path:     fmt.Sprintf("/bonuses/pool/%d/qualification/min_rank", i),
				Code:     "undefined_reference",
				Message:  fmt.Sprintf("pool %s qualification references undefined rank %s", quoteKey(pool.Name), quoteKey(*pool.Qualification.MinRank)),
				Severity: SeverityError,
			})
		}
	}

	return errs
}

// --- Placement rules ---

// validatePlacement checks placement configuration for cross-field consistency
// and structure reference integrity.
func validatePlacement(plan *CompensationPlan, structs map[string]bool) []ValidationError {
	var errs []ValidationError

	// donated_placement_enabled requires donated_placement_restriction.
	if plan.Placement.DonatedPlacementEnabled && plan.Placement.DonatedPlacementRestriction == nil {
		errs = append(errs, ValidationError{
			Path:     "/placement/donated_placement_enabled",
			Code:     "cross_field_dependency",
			Message:  "donated_placement_enabled is true but donated_placement_restriction is not set",
			Severity: SeverityError,
		})
	}

	// holding_tank.applicable_structures must reference defined structures.
	if plan.Placement.HoldingTank != nil {
		for _, name := range plan.Placement.HoldingTank.ApplicableStructures {
			if !structs[name] {
				errs = append(errs, ValidationError{
					Path:     "/placement/holding_tank/applicable_structures",
					Code:     "undefined_reference",
					Message:  fmt.Sprintf("applicable_structures references unknown structure %s", quoteKey(name)),
					Severity: SeverityError,
				})
			}
		}
	}

	return errs
}

// --- Eligibility rules ---

// validateEligibility checks commission eligibility configuration.
func validateEligibility(plan *CompensationPlan) []ValidationError {
	var errs []ValidationError

	// Active leg tiers must be sorted by ascending min_active_legs.
	tiers := plan.CommissionEligibility.ActiveLegTiers
	if len(tiers) > 1 {
		sorted := sort.SliceIsSorted(tiers, func(i, j int) bool {
			return tiers[i].MinActiveLegs < tiers[j].MinActiveLegs
		})
		if !sorted {
			errs = append(errs, ValidationError{
				Path:     "/commission_eligibility/active_leg_tiers",
				Code:     "ordering_violation",
				Message:  "active_leg_tiers must be sorted by ascending min_active_legs",
				Severity: SeverityError,
			})
		}
	}

	// When tiers are configured, at least one must have min_active_legs == 0
	// to serve as the base depth. Without a catch-all tier, distributors who
	// don't meet any tier would fall through to unlimited depth, defeating
	// the purpose of configuring tiers.
	if len(tiers) > 0 {
		hasBaseTier := false
		for _, tier := range tiers {
			if tier.MinActiveLegs == 0 {
				hasBaseTier = true
				break
			}
		}
		if !hasBaseTier {
			errs = append(errs, ValidationError{
				Path:     "/commission_eligibility/active_leg_tiers",
				Code:     "missing_base_tier",
				Message:  "active_leg_tiers must include a tier with min_active_legs=0 as the base depth",
				Severity: SeverityError,
			})
		}
	}

	// An unlimited depth tier (MaxCommissionDepth == 0) must be the last entry.
	for i, tier := range tiers {
		if tier.MaxCommissionDepth == 0 && i != len(tiers)-1 {
			errs = append(errs, ValidationError{
				Path:     fmt.Sprintf("/commission_eligibility/active_leg_tiers/%d", i),
				Code:     "ordering_violation",
				Message:  "active_leg_tier with unlimited depth (max_commission_depth=0) must be the last entry",
				Severity: SeverityError,
			})
			break
		}
	}

	return errs
}

// --- Pass-up rules ---

// validatePassUp checks pass_up configuration on unilevel structures and
// rejects pass_up on non-unilevel structures.
func validatePassUp(plan *CompensationPlan) []ValidationError {
	var errs []ValidationError

	// Reject pass_up on non-unilevel structures. Only UnilevelCommission
	// has a PassUp field in Go; other commission types silently drop it
	// during deserialization. Check the raw commission map to catch it.
	for i, s := range plan.Structures {
		if s.Type == "unilevel" {
			continue
		}
		var raw map[string]any
		if err := s.CommissionRaw.Decode(&raw); err == nil {
			if _, hasPassUp := raw["pass_up"]; hasPassUp {
				errs = append(errs, ValidationError{
					Path:     fmt.Sprintf("/structures/%d/commission/pass_up", i),
					Code:     "unsupported_field",
					Message:  "pass_up is only supported on unilevel structures",
					Severity: SeverityError,
				})
			}
		}
	}

	// Validate pass_up configuration on unilevel structures.
	for i, s := range plan.Structures {
		if s.Type != "unilevel" {
			continue
		}

		commission, ok := s.resolvedCommission.(*UnilevelCommission)
		if !ok || commission == nil {
			continue
		}

		if commission.PassUp == nil {
			continue
		}

		if commission.PassUp.Count < 1 {
			errs = append(errs, ValidationError{
				Path:     fmt.Sprintf("/structures/%d/commission/pass_up/count", i),
				Code:     "value_out_of_range",
				Message:  "pass_up count must be >= 1",
				Severity: SeverityError,
			})
		}
	}

	return errs
}

// --- Board plan rules ---

// validateBoardPlanCompanion checks that any board_plan structure has at least
// one companion unilevel structure. Board plans use cycling-based commissions
// and need a unilevel structure to handle non-cycling commissions like level
// overrides and matching bonuses.
func validateBoardPlanCompanion(plan *CompensationPlan) []ValidationError {
	var hasBoardPlan bool
	for _, s := range plan.Structures {
		if s.Type == "board_plan" {
			hasBoardPlan = true
			break
		}
	}
	if !hasBoardPlan {
		return nil
	}

	for _, s := range plan.Structures {
		if s.Type == "unilevel" {
			return nil
		}
	}

	return []ValidationError{{
		Path:     "/structures",
		Code:     "missing_companion_structure",
		Message:  "board_plan structures require at least one companion unilevel structure",
		Severity: SeverityError,
	}}
}

// validateStreamlineCompanion checks that streamline structures have a companion unilevel.
func validateStreamlineCompanion(plan *CompensationPlan) []ValidationError {
	var hasStreamline bool
	for _, s := range plan.Structures {
		if s.Type == "streamline" {
			hasStreamline = true
			break
		}
	}
	if !hasStreamline {
		return nil
	}

	for _, s := range plan.Structures {
		if s.Type == "unilevel" {
			return nil
		}
	}

	return []ValidationError{{
		Path:     "/structures",
		Code:     "missing_companion_structure",
		Message:  "streamline structures require at least one companion unilevel structure",
		Severity: SeverityError,
	}}
}

// validateStreamlineCommission checks streamline-specific commission rules.
// Rank references are validated by validateStructureRefs, not here.
func validateStreamlineCommission(plan *CompensationPlan) []ValidationError {
	var errs []ValidationError

	for i, s := range plan.Structures {
		if s.Type != "streamline" {
			continue
		}
		c, ok := s.resolvedCommission.(*StreamlineCommission)
		if !ok {
			continue
		}

		path := fmt.Sprintf("/structures/%d/commission", i)

		// At least one level.
		if len(c.DynamicCompression) == 0 {
			errs = append(errs, ValidationError{
				Path:     path + "/dynamic_compression",
				Code:     "empty_compression_table",
				Message:  "streamline requires at least one level in dynamic_compression",
				Severity: SeverityError,
			})
			continue
		}

		// Sort level keys to check sequentiality.
		var levelNums []int
		for _, key := range slices.Sorted(maps.Keys(c.DynamicCompression)) {
			n, err := strconv.Atoi(key)
			if err != nil || n < 1 {
				errs = append(errs, ValidationError{
					Path:     path + "/dynamic_compression/" + pointerToken(key),
					Code:     "invalid_level_key",
					Message:  fmt.Sprintf("level key %s must be a positive integer", quoteKey(key)),
					Severity: SeverityError,
				})
				continue
			}
			levelNums = append(levelNums, n)
		}
		sort.Ints(levelNums)

		// Check sequential from 1.
		for j, n := range levelNums {
			if n != j+1 {
				problem := fmt.Sprintf("got level %d where level %d belongs", n, j+1)
				if n <= j {
					problem = fmt.Sprintf("but level %d is given more than once", n)
				}
				errs = append(errs, ValidationError{
					Path:     path + "/dynamic_compression",
					Code:     "non_sequential_levels",
					Message:  "levels must be sequential starting from 1, " + problem,
					Severity: SeverityError,
				})
				break
			}
		}

		// Check percent values. Rank references are already validated
		// by validateStructureRefs, so no duplicate check here.
		for _, key := range slices.Sorted(maps.Keys(c.DynamicCompression)) {
			level := c.DynamicCompression[key]
			levelPath := path + "/dynamic_compression/" + pointerToken(key)
			if level.Percent.IsNegative() || level.Percent.GreaterThan(one) {
				errs = append(errs, ValidationError{
					Path:     levelPath + "/percent",
					Code:     "percent_out_of_range",
					Message:  fmt.Sprintf("percent must be between 0 and 1, got %s", level.Percent),
					Severity: SeverityError,
				})
			}
		}

		// Depth must accommodate all valid levels.
		if int(c.CommissionableDepth) < len(levelNums) {
			errs = append(errs, ValidationError{
				Path:     path + "/commissionable_depth",
				Code:     "depth_less_than_levels",
				Message:  fmt.Sprintf("commissionable_depth (%d) must be >= number of valid levels (%d)", c.CommissionableDepth, len(levelNums)),
				Severity: SeverityError,
			})
		}
	}

	return errs
}

// --- Warnings ---

// validateCrossFieldRules checks cross-field constraints that can't be validated
// per-field. Produces both warnings and hard errors.
func validateCrossFieldRules(plan *CompensationPlan, ranks map[string]bool) []ValidationError {
	var errs []ValidationError

	// Long payout lag.
	if plan.Period.PayoutLagDays > 30 {
		errs = append(errs, ValidationError{
			Path:     "/period/payout_lag_days",
			Code:     "long_payout_lag",
			Message:  fmt.Sprintf("payout_lag_days is %d, which exceeds 30 days", plan.Period.PayoutLagDays),
			Severity: SeverityWarning,
		})
	}

	// Rate table completeness: every defined rank should have an entry.
	for i, s := range plan.Structures {
		rateTable := getRateTable(s.resolvedCommission)
		if rateTable != nil {
			var missing []string
			for name := range ranks {
				if _, ok := rateTable[name]; !ok {
					missing = append(missing, name)
				}
			}
			if len(missing) > 0 {
				sort.Strings(missing)
				errs = append(errs, ValidationError{
					Path:     fmt.Sprintf("/structures/%d/commission/rate_table", i),
					Code:     "incomplete_rate_table",
					Message:  fmt.Sprintf("structure %s rate_table is missing ranks: %s", quoteKey(s.Name), listNames(missing)),
					Severity: SeverityWarning,
				})
			}
		}
	}

	// Matrix structure checks: spillover restriction (error) and size warning.
	for i, s := range plan.Structures {
		if s.Structure == nil {
			continue
		}
		if sd := s.Structure.SpilloverDirection; sd != "" && sd != "breadth_first" {
			errs = append(errs, ValidationError{
				Path:     fmt.Sprintf("/structures/%d/structure/spillover_direction", i),
				Code:     "invalid_value",
				Message:  fmt.Sprintf("matrix %s spillover_direction %s is not supported; only \"breadth_first\" is allowed", quoteKey(s.Name), quoteKey(sd)),
				Severity: SeverityError,
			})
		}
		// Matrix size warning: width^height > 1,000,000.
		if s.Structure.Width > 0 && s.Structure.Height > 0 {
			size := math.Pow(float64(s.Structure.Width), float64(s.Structure.Height))
			if size > 1_000_000 {
				errs = append(errs, ValidationError{
					Path:     fmt.Sprintf("/structures/%d/structure", i),
					Code:     "large_matrix",
					Message:  fmt.Sprintf("matrix %s has width^height = %.0f, which exceeds 1,000,000", quoteKey(s.Name), size),
					Severity: SeverityWarning,
				})
			}
		}
	}

	// search_mode "first_levels" needs a depth of at least 1.
	for i, r := range plan.Ranks {
		for j, sq := range r.Qualification.Structures {
			if sq.DistributorCount != nil && sq.DistributorCount.SearchMode == "first_levels" {
				observed := ""
				switch {
				case sq.DistributorCount.SearchDepth == nil:
					observed = "search_depth is not set"
				case *sq.DistributorCount.SearchDepth == 0:
					observed = "search_depth is 0"
				}
				if observed != "" {
					errs = append(errs, ValidationError{
						Path:     fmt.Sprintf("/ranks/%d/qualification/structures/%d/distributor_count/search_depth", i, j),
						Code:     "missing_search_depth",
						Message:  fmt.Sprintf("rank %s distributor_count uses search_mode \"first_levels\" but %s", quoteKey(r.Name), observed),
						Severity: SeverityError,
					})
				}
			}
		}
	}

	// payout.base_currency must match volume.base_currency.
	if plan.Payout.BaseCurrency != plan.Volume.BaseCurrency {
		errs = append(errs, ValidationError{
			Path:     "/payout/base_currency",
			Code:     "currency_mismatch",
			Message:  fmt.Sprintf("payout base_currency %s does not match volume base_currency %s", quoteKey(plan.Payout.BaseCurrency), quoteKey(plan.Volume.BaseCurrency)),
			Severity: SeverityError,
		})
	}

	return errs
}

var envelopeLimit = decimal.New(1, 15)

const envelopeMaxScale = 10

// validateEnvelope refuses any authored decimal at or beyond 10^15 in
// magnitude, or with more than 10 decimal places.
func validateEnvelope(plan *CompensationPlan) []ValidationError {
	var errs []ValidationError
	check := func(path string, a dec.Amount) {
		written := a.StringFixed(a.Scale())
		var message string
		switch {
		case a.Abs().GreaterThanOrEqual(envelopeLimit):
			message = fmt.Sprintf("%s is not below 10^15 in absolute value", written)
		case a.Scale() > envelopeMaxScale:
			message = fmt.Sprintf("%s has %d decimal places, and an authored value may have at most %d", written, a.Scale(), envelopeMaxScale)
		default:
			return
		}
		errs = append(errs, ValidationError{
			Path:     path,
			Code:     "out_of_envelope",
			Message:  message,
			Severity: SeverityError,
		})
	}
	walkAmounts(reflect.ValueOf(plan).Elem(), "", check)
	for i, s := range plan.Structures {
		if s.resolvedCommission != nil {
			walkAmounts(reflect.ValueOf(s.resolvedCommission), fmt.Sprintf("/structures/%d/commission", i), check)
		}
	}
	return errs
}

var (
	amountType   = reflect.TypeOf(dec.Amount{})
	yamlNodeType = reflect.TypeOf(yaml.Node{})
)

// walkAmounts calls visit for every dec.Amount reachable from v. The path is
// built from yaml tags.
func walkAmounts(v reflect.Value, path string, visit func(string, dec.Amount)) {
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			walkAmounts(v.Elem(), path, visit)
		}
	case reflect.Struct:
		if v.Type() == amountType {
			visit(path, v.Interface().(dec.Amount))
			return
		}
		if v.Type() == yamlNodeType {
			return
		}
		t := v.Type()
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if !f.IsExported() {
				continue
			}
			name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
			if name == "-" {
				continue
			}
			if name == "" {
				name = strings.ToLower(f.Name)
			}
			walkAmounts(v.Field(i), path+"/"+name, visit)
		}
	case reflect.Slice, reflect.Array:
		for i := 0; i < v.Len(); i++ {
			walkAmounts(v.Index(i), path+"/"+strconv.Itoa(i), visit)
		}
	case reflect.Map:
		keys := v.MapKeys()
		sort.Slice(keys, func(i, j int) bool { return fmt.Sprint(keys[i]) < fmt.Sprint(keys[j]) })
		for _, k := range keys {
			walkAmounts(v.MapIndex(k), path+"/"+pointerToken(fmt.Sprint(k)), visit)
		}
	}
}
