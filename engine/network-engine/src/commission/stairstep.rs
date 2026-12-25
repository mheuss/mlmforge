//! Stairstep breakaway commission calculator.
//!
//! In a stairstep plan, downline groups "break away" when their leader
//! reaches a threshold rank. Walk 1 pays level commissions within each
//! group, stopping at breakaway boundaries. Walk 2 pays differential
//! and generation overrides on breakaway group volume.

use std::collections::{HashMap, HashSet};
use uuid::Uuid;

use crate::config::stairstep::{BreakawayTier, MinOverride, MultiTierConfig};
use crate::config::{CompensationPlan, StairstepStructureConfig};
use crate::decimal::{AuthoredDec, Dec, NumericError};
use crate::tree::unilevel::UnilevelTree;

use super::generation::{GenerationEntry, count_generations_upward};
use super::types::{
    CalculationError, CommissionCalculationResult, CommissionEarning, DistributorSnapshot,
    PlanIdentity, VolumeSource,
};
use super::walk_collector::WalkCollector;
use super::{finalize, walk, walk_order};

// ---------------------------------------------------------------------------
// Prep phase internal types
// ---------------------------------------------------------------------------

/// Aggregated prep phase results used by the walk phases.
struct PrepResult {
    eligibility: HashMap<Uuid, walk::EligibilityResult>,
    breakaways: HashSet<Uuid>,
    group_volumes: HashMap<Uuid, Dec>,
    group_leaders: HashMap<Uuid, Uuid>,
    /// First-Line Split-Out Group counts. Distributor X's count is the
    /// number of breakaways B whose nearest breakaway-or-root ancestor is
    /// X. Used by the multi-tier override walk for the
    /// `min_split_out_groups` gate.
    first_line_split_outs: HashMap<Uuid, u32>,
}

// ---------------------------------------------------------------------------
// Prep phase functions
// ---------------------------------------------------------------------------

/// Identify distributors whose rank meets or exceeds the breakaway threshold.
///
/// A distributor is "broken away" when their rank ordinal is greater than
/// or equal to the threshold rank's ordinal. This ensures that a
/// senior_director is detected as breakaway when the threshold is director.
///
/// Returns an empty set if the structure has no breakaway config.
fn identify_breakaways(
    structure: &StairstepStructureConfig,
    snapshots: &HashMap<Uuid, DistributorSnapshot>,
    rank_ordinals: &HashMap<&str, u16>,
) -> HashSet<Uuid> {
    let threshold = match &structure.breakaway {
        Some(b) => &b.threshold_rank,
        None => return HashSet::new(),
    };

    let threshold_ordinal = match rank_ordinals.get(threshold.as_str()).copied() {
        Some(ord) => ord,
        None => {
            tracing::warn!(
                threshold_rank = threshold.as_str(),
                "breakaway threshold_rank not found in plan ranks; no distributors will be treated as breakaway"
            );
            return HashSet::new();
        }
    };

    snapshots
        .iter()
        .filter(|(_, snap)| {
            rank_ordinals.get(snap.rank.as_str()).copied().unwrap_or(0) >= threshold_ordinal
        })
        .map(|(id, _)| *id)
        .collect()
}

/// Each group leader's total volume, and each distributor's group leader.
type GroupVolumes = (HashMap<Uuid, Dec>, HashMap<Uuid, Uuid>);

/// Build group volume aggregations and group leader assignments.
///
/// For each distributor, the "group leader" is the nearest breakaway
/// ancestor (or themselves if they are breakaway). If no breakaway
/// ancestor exists, the root of the tree (or the distributor itself
/// if it has no upline) is the leader.
///
/// Each distributor's personal volume is accumulated into their group
/// leader's entry in the group volumes map.
///
/// Note: `BreakawayConfig::exclude_breakaway_gv` controls whether
/// breakaway group volume is excluded from the upline's totals for
/// rank qualification. Rank qualification happens upstream of the
/// calculator. By the time we run, snapshots already contain final
/// ranks. This function does not use that flag.
fn build_group_volumes(
    tree: &UnilevelTree,
    snapshots: &HashMap<Uuid, DistributorSnapshot>,
    breakaways: &HashSet<Uuid>,
) -> Result<GroupVolumes, NumericError> {
    let mut group_volumes: HashMap<Uuid, Dec> = HashMap::new();
    let mut group_leaders: HashMap<Uuid, Uuid> = HashMap::new();

    // Sum in user-id order, not hash order, so a failed addition names the same operands every run.
    let mut user_ids: Vec<&Uuid> = snapshots.keys().collect();
    user_ids.sort();
    for user_id in user_ids {
        let snapshot = &snapshots[user_id];
        let leader = find_group_leader(tree, *user_id, breakaways);
        group_leaders.insert(*user_id, leader);
        let total = group_volumes.entry(leader).or_insert(Dec::ZERO);
        *total = total.try_add(snapshot.personal_volume)?;
    }

    Ok((group_volumes, group_leaders))
}

/// The ids in `set`, in ascending order.
fn sorted_ids(set: &HashSet<Uuid>) -> Vec<Uuid> {
    let mut ids: Vec<Uuid> = set.iter().copied().collect();
    ids.sort_unstable();
    ids
}

/// Find the group leader for a distributor.
///
/// If the distributor is breakaway, they are their own group leader.
/// Otherwise, walk upline to find the nearest breakaway ancestor.
/// If no breakaway ancestor exists, use the root (last node in upline,
/// or self if no upline).
fn find_group_leader(tree: &UnilevelTree, user_id: Uuid, breakaways: &HashSet<Uuid>) -> Uuid {
    if breakaways.contains(&user_id) {
        return user_id;
    }

    let upline = match tree.get_upline(user_id, 0) {
        Ok(nodes) => nodes,
        Err(_) => return user_id,
    };

    for node in &upline {
        if breakaways.contains(&node.user_id) {
            return node.user_id;
        }
    }

    // No breakaway ancestor. Root is the last in upline, or self.
    upline.last().map(|n| n.user_id).unwrap_or(user_id)
}

/// Count each distributor's First-Line Split-Out Groups.
///
/// A breakaway `B` is a First-Line Split-Out of its nearest
/// breakaway-or-root ancestor. A breakaway at the root has no parent
/// and is not attributed to anyone.
fn count_first_line_split_outs(
    tree: &UnilevelTree,
    breakaways: &HashSet<Uuid>,
) -> HashMap<Uuid, u32> {
    let mut counts: HashMap<Uuid, u32> = HashMap::new();
    for &breakaway_id in breakaways {
        let parent_id = match tree.get_parent(breakaway_id) {
            Ok(Some(parent)) => parent.user_id,
            Ok(None) => continue, // root breakaway — not attributed to anyone
            Err(_) => continue,   // breakaway not in tree — defensive skip
        };
        let owner = find_group_leader(tree, parent_id, breakaways);
        *counts.entry(owner).or_insert(0) += 1;
    }
    counts
}

/// Run the full prep phase: eligibility, breakaway detection, group volumes.
fn prep(
    tree: &UnilevelTree,
    plan: &CompensationPlan,
    structure: &StairstepStructureConfig,
    snapshots: &HashMap<Uuid, DistributorSnapshot>,
    rank_ordinals: &HashMap<&str, u16>,
) -> Result<PrepResult, NumericError> {
    let eligibility = walk::evaluate_eligibility(snapshots, tree, &plan.eligibility);
    let breakaways = identify_breakaways(structure, snapshots, rank_ordinals);
    let (group_volumes, group_leaders) = build_group_volumes(tree, snapshots, &breakaways)?;
    let first_line_split_outs = count_first_line_split_outs(tree, &breakaways);

    Ok(PrepResult {
        eligibility,
        breakaways,
        group_volumes,
        group_leaders,
        first_line_split_outs,
    })
}

// ---------------------------------------------------------------------------
// Walk 2: Override earnings (differential or fixed)
// ---------------------------------------------------------------------------

/// What a generation-1 ancestor earns on one breakaway leg.
///
/// `Rate` multiplies the leg's pool. `Nothing` means this ancestor does not
/// earn and the walk keeps climbing.
#[derive(Debug, Clone, Copy, PartialEq)]
enum Gen1Payout {
    Rate(Dec),
    /// A fixed currency amount drawn from the leg's pool.
    Currency(Dec),
    Nothing,
}

/// Resolve what a generation-1 ancestor earns on a breakaway leg.
///
/// Differential: ancestor_rate - breakaway_rate. A positive gap is paid as it
/// stands, even when it is smaller than the floor. A gap of zero or less falls
/// back to `min_override`, but only when the ancestor has a rate of its own
/// and the floor is above zero; otherwise nothing is earned.
/// FixedOverride: flat rate from rank_rates lookup.
fn resolve_gen1_payout(
    mode: &crate::config::stairstep::OverrideMode,
    ancestor_rank: &str,
    breakaway_rank: &str,
) -> Result<Gen1Payout, NumericError> {
    match mode {
        crate::config::stairstep::OverrideMode::Differential(diff) => {
            let rate_of = |rank: &str| {
                diff.rank_rates
                    .get(rank)
                    .copied()
                    .unwrap_or(AuthoredDec::ZERO)
            };
            let ancestor_rate = rate_of(ancestor_rank);
            let breakaway_rate = rate_of(breakaway_rank);
            let gap = ancestor_rate.dec().try_sub(breakaway_rate)?;
            if gap > Dec::ZERO {
                return Ok(Gen1Payout::Rate(gap));
            }
            if ancestor_rate <= AuthoredDec::ZERO {
                return Ok(Gen1Payout::Nothing);
            }
            Ok(match diff.min_override {
                MinOverride::Rate { value } if value > AuthoredDec::ZERO => {
                    Gen1Payout::Rate(value.dec())
                }
                MinOverride::Currency { value } if value > AuthoredDec::ZERO => {
                    Gen1Payout::Currency(value.dec())
                }
                _ => Gen1Payout::Nothing,
            })
        }
        crate::config::stairstep::OverrideMode::FixedOverride(fixed) => Ok(
            match fixed
                .rank_rates
                .get(ancestor_rank)
                .copied()
                .unwrap_or(AuthoredDec::ZERO)
            {
                r if r > AuthoredDec::ZERO => Gen1Payout::Rate(r.dec()),
                _ => Gen1Payout::Nothing,
            },
        ),
    }
}

/// Walk 2 produces override earnings on breakaway group volume.
///
/// The breakaway config's `OverrideStrategy` selects the walk:
/// - **SingleWalk:** one override walk. Delegates to
///   [`walk_single_overrides`].
/// - **MultiTier:** an ordered ladder of override tiers. Delegates to
///   [`walk_multi_tier_overrides`].
fn walk_overrides(
    tree: &UnilevelTree,
    structure: &StairstepStructureConfig,
    snapshots: &HashMap<Uuid, DistributorSnapshot>,
    prep: &PrepResult,
    rank_ordinals: &HashMap<&str, u16>,
    multiplier: Dec,
) -> Result<Vec<CommissionEarning>, CalculationError> {
    let breakaway_cfg = match &structure.breakaway {
        Some(b) => b,
        None => return Ok(Vec::new()),
    };

    match &breakaway_cfg.overrides {
        crate::config::stairstep::OverrideStrategy::SingleWalk { .. } => {
            walk_single_overrides(tree, structure, snapshots, prep, rank_ordinals, multiplier)
        }
        crate::config::stairstep::OverrideStrategy::MultiTier(cfg) => {
            Ok(walk_multi_tier_overrides(tree, cfg, prep, multiplier)?)
        }
    }
}

/// Run the single override walk for a breakaway plan.
///
/// Two override modes determine how the rate is resolved:
/// - **Differential:** ancestor_rate - breakaway_rate, falling back to
///   `min_override` when the gap is zero or negative and both the ancestor
///   rate and the floor are above zero. Otherwise nothing is earned.
///   A currency floor larger than the leg's pool is not paid, and the walk
///   climbs past that ancestor rather than stopping, so a higher one with a
///   real gap can still earn.
/// - **FixedOverride:** flat per-rank rate lookup, independent of the
///   breakaway leader's rank.
///
/// Both modes use `resolve_gen1_payout` for generation-1 (or non-generation)
/// rate resolution. When generation overrides are configured, generation 1
/// uses the mode-specific rate. Generations 2+ use rates from the
/// generation override table regardless of mode.
///
/// Dollar amounts use the broad commission percent (read from
/// `structure.level_commission` at function entry) because overrides pay
/// from the same commission pool as level commissions. The pool is
/// `cv * broad_pct * multiplier`, then split by rate.
///
/// # Invariant
///
/// Callers must dispatch on `OverrideStrategy` before invoking. This
/// function only handles `OverrideStrategy::SingleWalk` and panics on
/// any other strategy. The only caller, [`walk_overrides`], already
/// filters on the `SingleWalk` arm and returns early when
/// `structure.breakaway` is `None`.
fn walk_single_overrides(
    tree: &UnilevelTree,
    structure: &StairstepStructureConfig,
    snapshots: &HashMap<Uuid, DistributorSnapshot>,
    prep: &PrepResult,
    rank_ordinals: &HashMap<&str, u16>,
    multiplier: Dec,
) -> Result<Vec<CommissionEarning>, CalculationError> {
    // broad_pct is read inside this function so the multi-tier dispatch
    // path does not carry it as an unused parameter. Walk 1
    // (walk_level_commissions) still consumes broad_pct via
    // LevelWalkConfig; calculate_stairstep validates it once at entry.
    let broad_pct = structure.level_commission.broad_commission_percent;

    // walk_overrides has already returned early when breakaway is None,
    // so we can unwrap here. The MultiTier arm below is similarly
    // unreachable.
    let breakaway_cfg = structure
        .breakaway
        .as_ref()
        .expect("walk_single_overrides called without breakaway config; walk_overrides should have returned early");

    let (override_mode, generation_overrides) = match &breakaway_cfg.overrides {
        crate::config::stairstep::OverrideStrategy::SingleWalk {
            mode,
            generation_overrides,
        } => (mode, generation_overrides),
        crate::config::stairstep::OverrideStrategy::MultiTier(_) => {
            unreachable!(
                "walk_single_overrides called with MultiTier; walk_overrides should have dispatched"
            )
        }
    };

    let mut earnings = Vec::new();

    // Pre-build generation override candidates if configured. This set
    // is the same for every breakaway, so we build it once rather than
    // per-iteration.
    let gen_override_candidates = generation_overrides.as_ref().and_then(|gen_cfg| {
        let boundary_ordinal = match rank_ordinals.get(gen_cfg.boundary_rank.as_str()).copied() {
            Some(ord) => ord,
            None => {
                tracing::warn!(
                    boundary_rank = gen_cfg.boundary_rank.as_str(),
                    "generation override boundary_rank not found in plan ranks; generation overrides will be skipped"
                );
                return None;
            }
        };

        Some(
            snapshots
                .iter()
                .filter(|(_, snap)| {
                    rank_ordinals.get(snap.rank.as_str()).copied().unwrap_or(0) >= boundary_ordinal
                })
                .map(|(id, _)| *id)
                .collect::<HashSet<Uuid>>(),
        )
    });

    // Visit breakaways in id order so a failed calculation names the same operands every run.
    for breakaway_id in sorted_ids(&prep.breakaways) {
        let group_vol = prep
            .group_volumes
            .get(&breakaway_id)
            .copied()
            .unwrap_or(Dec::ZERO);

        if group_vol <= Dec::ZERO {
            continue;
        }

        let breakaway_rank = match snapshots.get(&breakaway_id) {
            Some(s) => &s.rank,
            None => return Err(CalculationError::DistributorNotInSnapshot(breakaway_id)),
        };

        if let (Some(gen_cfg), Some(override_candidates)) =
            (generation_overrides, gen_override_candidates.as_ref())
        {
            // --- Generation override mode ---
            let boundary_check = |_: Uuid| -> bool { true };

            let gen_entries = count_generations_upward(
                tree,
                breakaway_id,
                override_candidates,
                &boundary_check,
                gen_cfg.max_generations,
                false,
            );

            for entry in &gen_entries {
                let ancestor_eligible = prep
                    .eligibility
                    .get(&entry.earner_id)
                    .is_some_and(|e| e.eligible);
                if !ancestor_eligible {
                    continue;
                }

                let pool = group_vol.try_mul(broad_pct)?.try_mul(multiplier)?;
                if entry.generation == 1 {
                    let ancestor_rank = snapshots
                        .get(&entry.earner_id)
                        .map(|s| s.rank.as_str())
                        .ok_or(CalculationError::UplineNotInSnapshot(entry.earner_id))?;

                    let (rate, dollar_amount) =
                        match resolve_gen1_payout(override_mode, ancestor_rank, breakaway_rank)? {
                            Gen1Payout::Nothing => continue,
                            Gen1Payout::Rate(r) => (Some(r), pool.try_mul(r)?),
                            Gen1Payout::Currency(amount) => {
                                if amount > pool {
                                    continue;
                                }
                                (None, amount)
                            }
                        };

                    earnings.push(CommissionEarning {
                        earner_id: entry.earner_id,
                        source_id: breakaway_id,
                        level: entry.generation,
                        rate,
                        cv_amount: group_vol,
                        dollar_amount,
                        // Permanent in protocol v2. This is Walk 2, which
                        // design 029 excludes from instrumentation, so the
                        // null is a recorded gap rather than a placeholder.
                        walk: None,
                    });
                } else {
                    // Generation 2+: rate from generation override table
                    let rate = gen_cfg
                        .rates
                        .get(&entry.generation)
                        .copied()
                        .unwrap_or(AuthoredDec::ZERO);

                    if rate > AuthoredDec::ZERO {
                        earnings.push(CommissionEarning {
                            earner_id: entry.earner_id,
                            source_id: breakaway_id,
                            level: entry.generation,
                            rate: Some(rate.dec()),
                            cv_amount: group_vol,
                            dollar_amount: pool.try_mul(rate)?,
                            // Walk 2. Permanently null in v2, see above.
                            walk: None,
                        });
                    }
                }
            }
        } else {
            // --- No generation overrides ---
            // Walk upline from breakaway. First qualifying ancestor earns.
            let upline = match tree.get_upline(breakaway_id, 0) {
                Ok(nodes) => nodes,
                Err(_) => continue,
            };

            for node in &upline {
                let ancestor_eligible = prep
                    .eligibility
                    .get(&node.user_id)
                    .is_some_and(|e| e.eligible);
                if !ancestor_eligible {
                    continue;
                }

                let ancestor_rank = match snapshots.get(&node.user_id) {
                    Some(s) => s.rank.as_str(),
                    None => return Err(CalculationError::UplineNotInSnapshot(node.user_id)),
                };

                let pool = group_vol.try_mul(broad_pct)?.try_mul(multiplier)?;
                let (rate, dollar_amount) =
                    match resolve_gen1_payout(override_mode, ancestor_rank, breakaway_rank)? {
                        Gen1Payout::Nothing => continue,
                        Gen1Payout::Rate(r) => (Some(r), pool.try_mul(r)?),
                        Gen1Payout::Currency(amount) => {
                            if amount > pool {
                                continue;
                            }
                            (None, amount)
                        }
                    };

                earnings.push(CommissionEarning {
                    earner_id: node.user_id,
                    source_id: breakaway_id,
                    level: 1,
                    rate,
                    cv_amount: group_vol,
                    dollar_amount,
                    // Walk 2. Permanently null in v2, per design 029.
                    walk: None,
                });

                // Without generation overrides, stop after first qualifying ancestor.
                break;
            }
        }
    }

    Ok(earnings)
}

/// True if this ancestor qualifies as the earner for the given tier:
/// at the tier's depth floor or farther upline, currently eligible, and
/// meeting the tier's `min_split_out_groups` gate.
fn qualifies_for_tier(
    entry: &GenerationEntry,
    depth_floor: u8,
    tier: &BreakawayTier,
    prep: &PrepResult,
) -> bool {
    entry.generation >= depth_floor
        && prep
            .eligibility
            .get(&entry.earner_id)
            .is_some_and(|e| e.eligible)
        && prep
            .first_line_split_outs
            .get(&entry.earner_id)
            .copied()
            .unwrap_or(0)
            >= u32::from(tier.min_split_out_groups)
}

/// Walk 2, multi-tier branch. For each Split-Out Group, find each tier's
/// nearest qualifying earner among the split-out ancestors.
///
/// Each tier pays its rate to the nearest split-out ancestor at or below
/// the tier's depth floor that meets the `min_split_out_groups` gate. The
/// walk is shared across tiers: one `count_generations_upward` call per
/// source produces the ordered ancestor list, and per-tier filters scan
/// that single result.
///
/// Multi-tier rates are effective rates. The dollar formula is
/// `group_vol * multiplier * tier.rate` — no `broad_pct` factor.
fn walk_multi_tier_overrides(
    tree: &UnilevelTree,
    config: &MultiTierConfig,
    prep: &PrepResult,
    multiplier: Dec,
) -> Result<Vec<CommissionEarning>, NumericError> {
    let mut earnings = Vec::new();
    let always_boundary = |_: Uuid| true;

    // Visit breakaways in id order so a failed calculation names the same operands every run.
    for source_id in sorted_ids(&prep.breakaways) {
        let group_vol = prep
            .group_volumes
            .get(&source_id)
            .copied()
            .unwrap_or(Dec::ZERO);
        if group_vol <= Dec::ZERO {
            continue;
        }

        // Ordered split-out ancestors; generation 1 is the nearest.
        // u8::MAX, not the tier count — a tier's qualifier may sit far up.
        let ancestors = count_generations_upward(
            tree,
            source_id,
            &prep.breakaways,
            &always_boundary,
            u8::MAX,
            false,
        );

        for (tier_index, tier) in config.tiers.iter().enumerate() {
            let depth_floor = u8::try_from(tier_index + 1)
                .expect("more than 255 tiers — should be rejected by JSON schema and Go validator");

            let earner = ancestors
                .iter()
                .find(|entry| qualifies_for_tier(entry, depth_floor, tier, prep));

            if let Some(entry) = earner {
                earnings.push(CommissionEarning {
                    earner_id: entry.earner_id,
                    source_id,
                    level: depth_floor,
                    rate: Some(tier.rate.dec()),
                    cv_amount: group_vol,
                    dollar_amount: group_vol.try_mul(multiplier)?.try_mul(tier.rate)?,
                    // Walk 2. Permanently null in v2, per design 029.
                    walk: None,
                });
            }
        }
    }

    Ok(earnings)
}

// ---------------------------------------------------------------------------
// Public entry point
// ---------------------------------------------------------------------------

/// Calculate stairstep commissions for a set of volume events.
///
/// Three-phase approach (ADR-017):
/// 1. **Prep** — evaluate eligibility, detect breakaways by rank ordinal,
///    aggregate personal volume into group buckets, assign group leaders.
/// 2. **Walk 1** — level commissions within each group. Walks upline from
///    each volume source, stopping at breakaway boundaries. Supports
///    SkipInactive and SkipBelowRank compression.
/// 3. **Walk 2** — differential and generation overrides on breakaway group
///    volume. Each breakaway's qualified upline earns the rate differential
///    between their rank and the breakaway's rank.
///
/// # Parameters
///
/// * `tree` — the unilevel placement tree.
/// * `plan` — the full compensation plan (used for rank ordinals,
///   eligibility rules, and volume multiplier).
/// * `structure` — stairstep-specific config (level rates, breakaway
///   thresholds, differential rates, generation overrides).
/// * `snapshots` — current-period distributor data (rank, PV, status).
/// * `volume` — volume events to process. Each produces level earnings
///   and may trigger override earnings on breakaway groups.
///
/// # Returns
///
/// A [`CommissionCalculationResult`]: the earnings, the walks that produced
/// them, and the identity of the plan they were calculated under. Earnings are
/// sorted by `(earner_id, source_id, level, walk)`.
///
/// Level earnings have `source_id` equal to the original volume source and a
/// `walk` index into `walks`. Override earnings have `source_id` equal to the
/// breakaway distributor and `walk: None`: Walk 2 is not instrumented, which
/// design 029 records as a deliberate gap.
///
/// # Errors
///
/// Returns [`CalculationError`] if a snapshot names a rank the plan does not
/// define, if a snapshot has a negative personal_volume, if a distributor in
/// the tree has no snapshot, if a volume source is not found in the tree, if a
/// volume source has a negative cv_amount, if the walks are over a size limit,
/// or if an exact result cannot be held.
pub fn calculate_stairstep(
    tree: &UnilevelTree,
    plan: &CompensationPlan,
    structure: &StairstepStructureConfig,
    snapshots: &HashMap<Uuid, DistributorSnapshot>,
    volume: &[VolumeSource],
    plan_identity: &PlanIdentity,
) -> Result<CommissionCalculationResult, CalculationError> {
    let minor_units = finalize::plan_minor_units(plan)?;
    walk::validate_snapshots(plan, snapshots, tree.user_ids())?;
    let rank_ordinals = walk::build_rank_ordinals(plan);
    let prep_result = prep(tree, plan, structure, snapshots, &rank_ordinals)?;

    let broad_pct = structure.level_commission.broad_commission_percent.dec();
    walk::validate_broad_pct(broad_pct);

    let multiplier = structure
        .level_commission
        .volume_to_dollar_multiplier
        .unwrap_or(plan.volume.volume_to_dollar_multiplier)
        .dec();

    let compression = structure.compression.as_ref();
    let threshold_ordinal = walk::resolve_threshold_ordinal(compression, &rank_ordinals);

    let config = walk::LevelWalkConfig {
        max_depth: structure.level_commission.max_depth,
        broad_pct,
        multiplier,
        compression,
        threshold_ordinal,
        rank_ordinals: &rank_ordinals,
        rate_table: &structure.level_commission.rate_table,
        pass_up: None,
        dynamic_thresholds: None,
        withheld_earner: None,
    };

    // Walk 1: level commissions, stopping at breakaway boundaries.
    //
    // The breakaway boundary check depends on which source is being
    // walked (each source has its own group leader). We call
    // walk_level_commissions per-source so the stop closure captures
    // the correct source_leader for each iteration.
    let mut all_earnings = Vec::new();
    // Outside the per-source loop on purpose: stairstep calls the walk once
    // per source, so one collector accumulates them and their ids stay unique.
    let mut walks = WalkCollector::new();

    for source in volume {
        let source_leader = prep_result
            .group_leaders
            .get(&source.source_id)
            .copied()
            .unwrap_or(source.source_id);

        let source_earnings = walk::walk_level_commissions(
            tree,
            &config,
            &prep_result.eligibility,
            snapshots,
            std::slice::from_ref(source),
            |id| {
                prep_result
                    .group_leaders
                    .get(&id)
                    .map(|&leader| leader != source_leader)
                    .unwrap_or(false)
            },
            &mut walks,
        )?;
        all_earnings.extend(source_earnings);
    }

    // Walk 2: differential and generation overrides (stairstep-specific)
    let override_earnings = walk_overrides(
        tree,
        structure,
        snapshots,
        &prep_result,
        &rank_ordinals,
        multiplier,
    )?;
    all_earnings.extend(override_earnings);

    Ok(walk_order::assemble(
        all_earnings,
        walks.into_walks(),
        volume,
        &rank_ordinals,
        plan_identity,
        minor_units,
    ))
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::commission::test_helpers::{build_test_plan, default_eligibility};
    use crate::config::commission::LevelCommissionConfig;
    use crate::config::eligibility::CommissionEligibility;
    use crate::config::rank::{DemotionPolicy, RankDefinition, RankQualification};
    use crate::config::stairstep::{
        BreakawayConfig, BreakawayGenerationConfig, BreakawayTier, DifferentialConfig,
        FixedOverrideConfig, MinOverride, MultiTierConfig, OverrideMode, OverrideStrategy,
    };
    use crate::config::{StairstepStructureConfig, StructureConfig};
    use crate::{assert_d, d};
    use std::collections::BTreeMap;

    use crate::commission::test_helpers::uuid_from_index as uuid;

    #[test]
    fn calculate_stairstep_refuses_an_unknown_plan_currency() {
        let tree = build_chain(3);
        let structure = test_stairstep_structure();
        let mut plan = build_test_stairstep_plan(default_eligibility(), structure.clone());
        plan.volume.base_currency = "ZZZ".to_string();
        let err = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &HashMap::new(),
            &[],
            &crate::test_support::test_plan_identity(),
        )
        .unwrap_err();
        assert_eq!(err, CalculationError::UnknownCurrency("ZZZ".to_string()));
    }

    #[test]
    fn calculate_stairstep_rejects_a_rank_not_in_the_ladder() {
        let tree = build_chain(3);
        let structure = test_stairstep_structure();
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("diamond", d!(150.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("associate", d!(150.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("associate", d!(150.0)));

        let volume = vec![VolumeSource {
            source_id: uuid(2),
            cv_amount: d!(100.0),
        }];

        let err = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap_err();

        assert_eq!(
            err,
            CalculationError::UnknownSnapshotRank(uuid(0), "diamond".to_string())
        );
    }

    #[test]
    fn calculate_stairstep_rejects_a_negative_personal_volume() {
        let tree = build_chain(3);
        let structure = test_stairstep_structure();
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("associate", d!(150.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("associate", d!(-0.5)));
        snapshots.insert(uuid(2), snapshot_with_rank("associate", d!(150.0)));

        let volume = vec![VolumeSource {
            source_id: uuid(2),
            cv_amount: d!(100.0),
        }];

        let err = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap_err();

        assert!(
            matches!(
                err,
                CalculationError::InvalidPersonalVolume(id, pv)
                    if id == uuid(1) && pv == d!(-0.5)
            ),
            "got {err:?}"
        );
    }

    #[test]
    fn stairstep_rejects_a_negative_personal_volume_off_every_walked_upline() {
        // uuid(3) hangs off the root, away from the only source's upline.
        let mut tree = build_chain(3);
        tree.add_node(uuid(3), uuid(0), uuid(0), 3).unwrap();
        let structure = test_stairstep_structure();
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("associate", d!(150.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("associate", d!(150.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("associate", d!(150.0)));
        snapshots.insert(uuid(3), snapshot_with_rank("associate", d!(-0.5)));

        let volume = vec![VolumeSource {
            source_id: uuid(2),
            cv_amount: d!(100.0),
        }];

        let err = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap_err();

        assert!(
            matches!(
                err,
                CalculationError::InvalidPersonalVolume(id, pv)
                    if id == uuid(3) && pv == d!(-0.5)
            ),
            "got {err:?}"
        );
    }

    /// Pins the rank check above the per-source checks, per design decision 2.
    /// This input is bad on both counts: only the check order decides which
    /// error surfaces. Unlike the broad_pct pin below, this one holds in
    /// release.
    #[test]
    fn stairstep_unknown_rank_wins_over_invalid_cv() {
        let tree = build_chain(3);
        let structure = test_stairstep_structure();
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("diamond", d!(150.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("associate", d!(150.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("associate", d!(150.0)));

        let volume = vec![VolumeSource {
            source_id: uuid(2),
            cv_amount: d!(-50.0),
        }];

        let err = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap_err();

        assert_eq!(
            err,
            CalculationError::UnknownSnapshotRank(uuid(0), "diamond".to_string())
        );
    }

    /// Pins the rank check ahead of `validate_broad_pct`, which panics rather
    /// than returning. An `Err` here means the rank check ran first; a panic
    /// means it did not.
    ///
    /// Weaker than the unilevel pin of the same shape: here `validate_broad_pct`
    /// runs after `prep`, so this permits the check to sit below the whole prep
    /// phase. It does not pin the check to the first statement.
    ///
    /// Debug-only on purpose. Without `debug_assertions` the discriminator is
    /// compiled out and this test would pass on the ordering it exists to
    /// reject, so it is removed rather than left to pass falsely.
    #[test]
    #[cfg(debug_assertions)]
    fn stairstep_unknown_rank_is_rejected_before_the_broad_pct_guard() {
        let tree = build_chain(3);
        let mut structure = test_stairstep_structure();
        // Deliberately out of range. This value is the discriminator, not a typo.
        structure.level_commission.broad_commission_percent = d!(1.5);
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("diamond", d!(150.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("associate", d!(150.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("associate", d!(150.0)));

        let volume = vec![VolumeSource {
            source_id: uuid(2),
            cv_amount: d!(100.0),
        }];

        let err = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap_err();

        assert_eq!(
            err,
            CalculationError::UnknownSnapshotRank(uuid(0), "diamond".to_string())
        );
    }

    fn build_chain(len: usize) -> UnilevelTree {
        let mut tree = UnilevelTree::new();
        tree.add_root(uuid(0), 0).unwrap();
        for i in 1..len {
            tree.add_node(uuid(i), uuid(i - 1), uuid(i - 1), i as i64)
                .unwrap();
        }
        tree
    }

    fn snapshot_with_rank(rank: &str, pv: AuthoredDec) -> DistributorSnapshot {
        DistributorSnapshot {
            rank: rank.to_string(),
            personal_volume: pv,
            status: "active".to_string(),
            has_order_in_period: true,
        }
    }

    fn test_stairstep_rate_table() -> BTreeMap<String, BTreeMap<u8, AuthoredDec>> {
        let mut table = BTreeMap::new();

        let mut associate = BTreeMap::new();
        for level in 1..=5 {
            associate.insert(level, d!(0.05));
        }
        table.insert("associate".to_string(), associate);

        let mut director = BTreeMap::new();
        for level in 1..=5 {
            director.insert(level, d!(0.05));
        }
        table.insert("director".to_string(), director);

        table
    }

    fn test_stairstep_structure() -> StairstepStructureConfig {
        StairstepStructureConfig {
            id: crate::test_support::plan_structure_id(1),
            name: "Test".to_string(),
            level_commission: LevelCommissionConfig {
                broad_commission_percent: d!(0.40),
                volume_to_dollar_multiplier: None,
                max_depth: 5,
                rate_table: test_stairstep_rate_table(),
            },
            compression: None,
            breakaway: Some(BreakawayConfig {
                threshold_rank: "director".to_string(),
                exclude_breakaway_gv: true,
                overrides: OverrideStrategy::SingleWalk {
                    mode: OverrideMode::Differential(DifferentialConfig {
                        rank_rates: {
                            let mut m = BTreeMap::new();
                            m.insert("director".to_string(), d!(0.10));
                            m.insert("senior_director".to_string(), d!(0.15));
                            m
                        },
                        min_override: MinOverride::Rate { value: d!(0.02) },
                    }),
                    generation_overrides: None,
                },
            }),
        }
    }

    /// Overwrite the differential floor on a structure built by
    /// `test_stairstep_structure`.
    fn set_min_override(structure: &mut StairstepStructureConfig, floor: MinOverride) {
        let breakaway = structure
            .breakaway
            .as_mut()
            .expect("test structure has a breakaway");
        match &mut breakaway.overrides {
            OverrideStrategy::SingleWalk { mode, .. } => match mode {
                OverrideMode::Differential(diff) => diff.min_override = floor,
                OverrideMode::FixedOverride(_) => panic!("test structure is differential"),
            },
            OverrideStrategy::MultiTier(_) => panic!("test structure is single-walk"),
        }
    }

    fn build_test_stairstep_plan(
        eligibility: CommissionEligibility,
        structure: StairstepStructureConfig,
    ) -> CompensationPlan {
        let mut plan = build_test_plan(eligibility, StructureConfig::Stairstep(structure), "Test");
        plan.ranks = vec![
            RankDefinition {
                name: "associate".to_string(),
                ordinal: 1,
                qualification: RankQualification {
                    structures: vec![],
                    required_products: vec![],
                    window: None,
                    tenure: None,
                },
                qualified_structures: vec!["Test".to_string()],
                demotion_policy: DemotionPolicy::PromotionOnly,
            },
            RankDefinition {
                name: "director".to_string(),
                ordinal: 2,
                qualification: RankQualification {
                    structures: vec![],
                    required_products: vec![],
                    window: None,
                    tenure: None,
                },
                qualified_structures: vec!["Test".to_string()],
                demotion_policy: DemotionPolicy::PromotionOnly,
            },
            RankDefinition {
                name: "senior_director".to_string(),
                ordinal: 3,
                qualification: RankQualification {
                    structures: vec![],
                    required_products: vec![],
                    window: None,
                    tenure: None,
                },
                qualified_structures: vec!["Test".to_string()],
                demotion_policy: DemotionPolicy::PromotionOnly,
            },
        ];
        plan
    }

    // --- Prep phase tests ---

    fn test_rank_ordinals() -> HashMap<&'static str, u16> {
        let mut m = HashMap::new();
        m.insert("associate", 1);
        m.insert("director", 2);
        m.insert("senior_director", 3);
        m
    }

    #[test]
    fn identify_breakaways_finds_threshold_rank() {
        let structure = test_stairstep_structure();
        let rank_ordinals = test_rank_ordinals();
        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("associate", d!(150.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("associate", d!(150.0)));
        snapshots.insert(uuid(3), snapshot_with_rank("director", d!(150.0)));

        let breakaways = identify_breakaways(&structure, &snapshots, &rank_ordinals);

        assert_eq!(breakaways.len(), 2);
        assert!(breakaways.contains(&uuid(1)));
        assert!(breakaways.contains(&uuid(3)));
        assert!(!breakaways.contains(&uuid(0)));
        assert!(!breakaways.contains(&uuid(2)));
    }

    #[test]
    fn identify_breakaways_includes_ranks_above_threshold() {
        let structure = test_stairstep_structure();
        let rank_ordinals = test_rank_ordinals();
        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("associate", d!(150.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("senior_director", d!(150.0)));

        let breakaways = identify_breakaways(&structure, &snapshots, &rank_ordinals);

        assert_eq!(breakaways.len(), 2);
        assert!(breakaways.contains(&uuid(1)), "director meets threshold");
        assert!(
            breakaways.contains(&uuid(2)),
            "senior_director exceeds threshold"
        );
        assert!(!breakaways.contains(&uuid(0)), "associate below threshold");
    }

    #[test]
    fn identify_breakaways_empty_when_no_breakaway_config() {
        let mut structure = test_stairstep_structure();
        structure.breakaway = None;
        let rank_ordinals = test_rank_ordinals();

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("director", d!(150.0)));

        let breakaways = identify_breakaways(&structure, &snapshots, &rank_ordinals);

        assert!(breakaways.is_empty());
    }

    #[test]
    fn group_volumes_no_breakaway() {
        // Tree: 0 -> 1 -> 2 -> 3
        // No breakaways. All volume flows to root.
        let tree = build_chain(4);
        let breakaways = HashSet::new();

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("associate", d!(100.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("associate", d!(200.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("associate", d!(300.0)));
        snapshots.insert(uuid(3), snapshot_with_rank("associate", d!(400.0)));

        let (group_volumes, group_leaders) =
            build_group_volumes(&tree, &snapshots, &breakaways).unwrap();

        // All distributors should have root (uuid(0)) as their group leader
        for i in 0..4 {
            assert_eq!(
                group_leaders[&uuid(i)],
                uuid(0),
                "distributor {} should have root as group leader",
                i
            );
        }

        // Root's group volume should be the sum of all PV
        assert_d!(
            group_volumes[&uuid(0)],
            1000.0,
            "root group volume should be 1000.0, got {}",
            group_volumes[&uuid(0)]
        );
    }

    #[test]
    fn group_volumes_with_breakaway() {
        // Tree: 0 -> 1 -> 2 -> 3
        // uuid(1) is breakaway (director).
        // uuid(0) is root, not breakaway.
        // Expected:
        //   uuid(0)'s group: just uuid(0) = 100 PV
        //   uuid(1)'s group: uuid(1), uuid(2), uuid(3) = 200+300+400 = 900 PV
        let tree = build_chain(4);
        let mut breakaways = HashSet::new();
        breakaways.insert(uuid(1));

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("associate", d!(100.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("director", d!(200.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("associate", d!(300.0)));
        snapshots.insert(uuid(3), snapshot_with_rank("associate", d!(400.0)));

        let (group_volumes, group_leaders) =
            build_group_volumes(&tree, &snapshots, &breakaways).unwrap();

        // uuid(0) is its own leader (root, no breakaway ancestor)
        assert_eq!(group_leaders[&uuid(0)], uuid(0));
        // uuid(1) is breakaway, so its own leader
        assert_eq!(group_leaders[&uuid(1)], uuid(1));
        // uuid(2) and uuid(3) belong to uuid(1)'s group
        assert_eq!(group_leaders[&uuid(2)], uuid(1));
        assert_eq!(group_leaders[&uuid(3)], uuid(1));

        assert_d!(
            group_volumes[&uuid(0)],
            100.0,
            "root group volume = {}",
            group_volumes[&uuid(0)]
        );
        assert_d!(
            group_volumes[&uuid(1)],
            900.0,
            "breakaway group volume = {}",
            group_volumes[&uuid(1)]
        );
    }

    #[test]
    fn group_volumes_multiple_breakaways() {
        // Tree: 0 -> 1 -> 2 -> 3 -> 4
        // uuid(1) and uuid(3) are breakaway.
        // Expected groups:
        //   uuid(0): just uuid(0) = 100
        //   uuid(1): uuid(1), uuid(2) = 200 + 300 = 500
        //   uuid(3): uuid(3), uuid(4) = 400 + 500 = 900
        let tree = build_chain(5);
        let mut breakaways = HashSet::new();
        breakaways.insert(uuid(1));
        breakaways.insert(uuid(3));

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("associate", d!(100.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("director", d!(200.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("associate", d!(300.0)));
        snapshots.insert(uuid(3), snapshot_with_rank("director", d!(400.0)));
        snapshots.insert(uuid(4), snapshot_with_rank("associate", d!(500.0)));

        let (group_volumes, group_leaders) =
            build_group_volumes(&tree, &snapshots, &breakaways).unwrap();

        assert_eq!(group_leaders[&uuid(0)], uuid(0));
        assert_eq!(group_leaders[&uuid(1)], uuid(1));
        assert_eq!(group_leaders[&uuid(2)], uuid(1));
        assert_eq!(group_leaders[&uuid(3)], uuid(3));
        assert_eq!(group_leaders[&uuid(4)], uuid(3));

        assert_d!(group_volumes[&uuid(0)], 100.0);
        assert_d!(group_volumes[&uuid(1)], 500.0);
        assert_d!(group_volumes[&uuid(3)], 900.0);
    }

    // --- Walk 1 tests ---

    #[test]
    fn no_breakaways_behaves_like_unilevel() {
        // Tree: 0 -> 1 -> 2
        // No breakaway config. Should behave exactly like unilevel.
        let tree = build_chain(3);
        let mut structure = test_stairstep_structure();
        structure.breakaway = None;
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("associate", d!(150.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("associate", d!(150.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("associate", d!(150.0)));

        let volume = vec![VolumeSource {
            source_id: uuid(2),
            cv_amount: d!(100.0),
        }];

        let result = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;

        assert_eq!(result.len(), 2);

        // uuid(1) at level 1: 100 * 0.40 * 1.0 * 0.05 = 2.0
        let e1 = result.iter().find(|e| e.earner_id == uuid(1)).unwrap();
        assert_eq!(e1.level, 1);
        assert_d!(e1.dollar_amount, 2.0);

        // uuid(0) at level 2: 100 * 0.40 * 1.0 * 0.05 = 2.0
        let e0 = result.iter().find(|e| e.earner_id == uuid(0)).unwrap();
        assert_eq!(e0.level, 2);
        assert_d!(e0.dollar_amount, 2.0);
    }

    #[test]
    fn level_commissions_stop_at_breakaway() {
        // Tree: 0(assoc) -> 1(director) -> 2(assoc) -> 3(assoc)
        // uuid(1) is breakaway (director rank = threshold).
        // Volume from uuid(3).
        // Walk from uuid(3): uuid(2) is in uuid(1)'s group (level 1).
        // uuid(1) is breakaway, its own group leader. Source uuid(3)
        // belongs to uuid(1)'s group, so uuid(1) is also in the same
        // group. uuid(0) belongs to a different group -> stop.
        let tree = build_chain(4);
        let structure = test_stairstep_structure();
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("associate", d!(150.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("associate", d!(150.0)));
        snapshots.insert(uuid(3), snapshot_with_rank("associate", d!(150.0)));

        let volume = vec![VolumeSource {
            source_id: uuid(3),
            cv_amount: d!(100.0),
        }];

        let result = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;

        // uuid(2) earns at level 1, uuid(1) earns at level 2.
        // uuid(0) is in a different group, so the walk stops before it.
        assert_eq!(result.len(), 2);

        let earner_ids: Vec<Uuid> = result.iter().map(|e| e.earner_id).collect();
        assert!(earner_ids.contains(&uuid(1)));
        assert!(earner_ids.contains(&uuid(2)));
        assert!(!earner_ids.contains(&uuid(0)));
    }

    #[test]
    fn missing_snapshot_ancestor_errors() {
        // Tree: 0 -> 1 -> 2 -> 3, volume from node 3, node 1 has no snapshot.
        let tree = build_chain(4);
        let mut structure = test_stairstep_structure();
        structure.breakaway = None;
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("associate", d!(150.0)));
        // uuid(1) intentionally omitted — no snapshot
        snapshots.insert(uuid(2), snapshot_with_rank("associate", d!(150.0)));
        snapshots.insert(uuid(3), snapshot_with_rank("associate", d!(150.0)));

        let volume = vec![VolumeSource {
            source_id: uuid(3),
            cv_amount: d!(100.0),
        }];

        let result = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        );

        assert_eq!(
            result.unwrap_err(),
            CalculationError::DistributorNotInSnapshot(uuid(1))
        );
    }

    /// Node 1 is the breakaway. Node 0, above it, has no snapshot.
    #[test]
    fn walk_two_ancestor_with_no_snapshot_is_rejected() {
        let tree = build_chain(4);
        let structure = test_stairstep_structure();
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(1), snapshot_with_rank("director", d!(200.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("associate", d!(300.0)));
        snapshots.insert(uuid(3), snapshot_with_rank("associate", d!(400.0)));

        let volume = vec![VolumeSource {
            source_id: uuid(3),
            cv_amount: d!(100.0),
        }];

        let result = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        );

        assert_eq!(
            result.unwrap_err(),
            CalculationError::DistributorNotInSnapshot(uuid(0))
        );
    }

    /// Node 4 sits in breakaway node 1's group but off the walked path.
    #[test]
    fn group_volume_member_with_no_snapshot_is_rejected() {
        let mut tree = build_chain(4);
        tree.add_node(uuid(4), uuid(1), uuid(1), 4).unwrap();
        let structure = test_stairstep_structure();
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("senior_director", d!(150.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("director", d!(200.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("associate", d!(300.0)));
        snapshots.insert(uuid(3), snapshot_with_rank("associate", d!(400.0)));

        let volume = vec![VolumeSource {
            source_id: uuid(3),
            cv_amount: d!(100.0),
        }];

        let result = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        );

        assert_eq!(
            result.unwrap_err(),
            CalculationError::DistributorNotInSnapshot(uuid(4))
        );
    }

    #[test]
    fn single_node_empty_result() {
        // Single root, volume from root. No upline -> no earnings.
        let mut tree = UnilevelTree::new();
        tree.add_root(uuid(0), 0).unwrap();

        let structure = test_stairstep_structure();
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("associate", d!(150.0)));

        let volume = vec![VolumeSource {
            source_id: uuid(0),
            cv_amount: d!(100.0),
        }];

        let result = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;

        assert!(result.is_empty());
    }

    // --- Walk 2: Differential override tests ---

    #[test]
    fn single_breakaway_differential_override() {
        // Tree: 0(senior_director) -> 1(director) -> 2(assoc) -> 3(assoc)
        // Node 1 is breakaway (director = threshold_rank).
        // Node 0 is senior_director, earns override on node 1's group volume.
        // Differential = senior_director rate (0.15) - director rate (0.10) = 0.05
        // Group volume for node 1 = 200 + 300 + 400 = 900
        // Dollar amount = 900 * 0.40 * 1.0 * 0.05 = 18.0
        let tree = build_chain(4);
        let structure = test_stairstep_structure();
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("senior_director", d!(150.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("director", d!(200.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("associate", d!(300.0)));
        snapshots.insert(uuid(3), snapshot_with_rank("associate", d!(400.0)));

        // Volume from node 3 to trigger Walk 1 and Walk 2.
        let volume = vec![VolumeSource {
            source_id: uuid(3),
            cv_amount: d!(100.0),
        }];

        let result = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;

        // Walk 2 should produce an override earning for node 0
        let override_earning = result
            .iter()
            .find(|e| e.earner_id == uuid(0) && e.source_id == uuid(1))
            .expect("node 0 should earn override on breakaway node 1");

        assert_eq!(override_earning.level, 1);
        assert_d!(override_earning.rate.expect("earning has a rate"), 0.05);
        assert_d!(override_earning.cv_amount, 900.0);
        assert_d!(override_earning.dollar_amount, 18.0);
    }

    #[test]
    fn zero_differential_skipped() {
        // Tree: 0(director) -> 1(director) -> 2(assoc)
        // Both nodes 0 and 1 are director. Differential = 0. min_override = 0.0.
        // No override earnings should be produced.
        let tree = build_chain(3);
        let mut structure = test_stairstep_structure();
        match &mut structure.breakaway.as_mut().unwrap().overrides {
            OverrideStrategy::SingleWalk { mode, .. } => match mode {
                OverrideMode::Differential(diff) => {
                    diff.min_override = MinOverride::Rate { value: d!(0.0) }
                }
                OverrideMode::FixedOverride(_) => panic!("expected Differential override mode"),
            },
            OverrideStrategy::MultiTier(_) => panic!("expected SingleWalk override strategy"),
        }
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("associate", d!(150.0)));

        let volume = vec![VolumeSource {
            source_id: uuid(2),
            cv_amount: d!(100.0),
        }];

        let result = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;

        // No override earnings with source_id == uuid(1)
        let override_earnings: Vec<_> = result.iter().filter(|e| e.source_id == uuid(1)).collect();
        assert!(
            override_earnings.is_empty(),
            "zero differential with zero min_override should produce no earnings"
        );
    }

    #[test]
    fn resolve_gen1_payout_reports_a_rate_for_a_differential_gap() {
        let mut rank_rates = BTreeMap::new();
        rank_rates.insert("manager".to_string(), d!(0.10));
        rank_rates.insert("member".to_string(), d!(0.04));
        let mode = OverrideMode::Differential(DifferentialConfig {
            rank_rates,
            min_override: MinOverride::Rate { value: d!(0.0) },
        });

        match resolve_gen1_payout(&mode, "manager", "member").unwrap() {
            Gen1Payout::Rate(r) => assert_d!(r, 0.06, "got {r}"),
            other => panic!("expected a rate, got {other:?}"),
        }
    }

    #[test]
    fn resolve_gen1_payout_reports_nothing_when_the_gap_is_zero_and_no_floor() {
        let mut rank_rates = BTreeMap::new();
        rank_rates.insert("manager".to_string(), d!(0.10));
        let mode = OverrideMode::Differential(DifferentialConfig {
            rank_rates,
            min_override: MinOverride::Rate { value: d!(0.0) },
        });

        assert!(matches!(
            resolve_gen1_payout(&mode, "manager", "manager").unwrap(),
            Gen1Payout::Nothing
        ));
    }

    #[test]
    fn min_override_floor_applied() {
        // Tree: 0(director) -> 1(director) -> 2(assoc)
        // Both are director. Differential = 0. min_override = 0.02.
        // Node 0 should earn override at min_override rate.
        // Group volume for node 1 = 150 + 150 = 300
        // Dollar amount = 300 * 0.40 * 1.0 * 0.02 = 2.40
        let tree = build_chain(3);
        let structure = test_stairstep_structure();
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("associate", d!(150.0)));

        let volume = vec![VolumeSource {
            source_id: uuid(2),
            cv_amount: d!(100.0),
        }];

        let result = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;

        let override_earning = result
            .iter()
            .find(|e| e.earner_id == uuid(0) && e.source_id == uuid(1))
            .expect("node 0 should earn min_override on breakaway node 1");

        assert_d!(override_earning.rate.expect("earning has a rate"), 0.02);
        assert_d!(override_earning.cv_amount, 300.0);
        assert_d!(override_earning.dollar_amount, 2.40);
    }

    #[test]
    fn currency_min_override_pays_a_fixed_amount_with_no_rate() {
        // Same shape as min_override_floor_applied: both nodes are director,
        // so the differential is zero and the floor is what pays. The leg's
        // pool is 300 * 0.40 * 1.0 = 120.00, which covers a 5.00 floor.
        let tree = build_chain(3);
        let mut structure = test_stairstep_structure();
        set_min_override(&mut structure, MinOverride::Currency { value: d!(5.0) });
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("associate", d!(150.0)));

        let volume = vec![VolumeSource {
            source_id: uuid(2),
            cv_amount: d!(100.0),
        }];

        let result = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;

        let override_earning = result
            .iter()
            .find(|e| e.earner_id == uuid(0) && e.source_id == uuid(1))
            .expect("node 0 should earn the currency floor on breakaway node 1");

        assert_eq!(
            override_earning.rate, None,
            "a currency floor applied no rate, so there is none to report"
        );
        assert_d!(override_earning.dollar_amount, 5.0);
    }

    #[test]
    fn currency_min_override_pays_nothing_when_the_pool_cannot_cover_it() {
        // The leg's pool is 120.00. A 10_000.00 floor has nowhere to come from,
        // so it pays what it would have paid with no floor configured at all.
        let tree = build_chain(3);
        let mut structure = test_stairstep_structure();
        set_min_override(
            &mut structure,
            MinOverride::Currency {
                value: d!(10_000.0),
            },
        );
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("associate", d!(150.0)));

        let volume = vec![VolumeSource {
            source_id: uuid(2),
            cv_amount: d!(100.0),
        }];

        let result = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;

        assert!(
            !result.iter().any(|e| e.walk.is_none()),
            "the ancestor that reached the floor could not cover it, so it earns \
             nothing; node 0 is the root here, so no one above it earns either: \
             {result:?}"
        );
    }

    #[test]
    fn currency_min_override_exactly_equal_to_the_pool_is_payable() {
        // The leg's pool is 300 * 0.40 * 1.0 = 120.00. A floor of exactly
        // 120.00 is coverable and must pay.
        let tree = build_chain(3);
        let mut structure = test_stairstep_structure();
        set_min_override(&mut structure, MinOverride::Currency { value: d!(120.0) });
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("associate", d!(150.0)));

        let volume = vec![VolumeSource {
            source_id: uuid(2),
            cv_amount: d!(100.0),
        }];

        let result = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;

        let earned = result
            .iter()
            .find(|e| e.earner_id == uuid(0) && e.source_id == uuid(1))
            .expect("a floor equal to the pool is coverable and must pay");
        assert_eq!(earned.rate, None);
        assert_d!(earned.dollar_amount, 120.0);
    }

    #[test]
    fn currency_min_override_equal_to_a_pool_of_a_fraction_of_a_large_leg() {
        // The pool is 2_913_000 * 0.29 * 1.0 = 844770, and a floor of
        // 844770.00 covers it exactly.
        let tree = build_chain(3);
        let mut structure = test_stairstep_structure();
        structure.level_commission.broad_commission_percent = d!(0.29);
        set_min_override(
            &mut structure,
            MinOverride::Currency {
                value: d!(844_770.0),
            },
        );
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("director", d!(1_456_500.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("director", d!(1_456_500.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("associate", d!(1_456_500.0)));

        let volume = vec![VolumeSource {
            source_id: uuid(2),
            cv_amount: d!(100.0),
        }];

        let result = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;

        let earned = result
            .iter()
            .find(|e| e.earner_id == uuid(0) && e.source_id == uuid(1))
            .expect("a floor equal to the pool is coverable and must pay");
        assert_eq!(earned.rate, None);
        assert_d!(earned.dollar_amount, 844_770.0);
    }

    #[test]
    fn currency_min_override_a_hair_over_the_pool_is_not_payable() {
        // One cent above the pool is a real shortfall, not rounding.
        let tree = build_chain(3);
        let mut structure = test_stairstep_structure();
        set_min_override(&mut structure, MinOverride::Currency { value: d!(120.01) });
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("associate", d!(150.0)));

        let volume = vec![VolumeSource {
            source_id: uuid(2),
            cv_amount: d!(100.0),
        }];

        let result = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;

        assert!(
            !result.iter().any(|e| e.walk.is_none()),
            "a cent above the pool is a real shortfall, so that ancestor earns \
             nothing; node 0 is the root here, so no one above it earns either: \
             {result:?}"
        );
    }

    #[test]
    fn currency_min_override_unaffordable_on_the_generation_branch_pays_nothing() {
        // The negative case for the generation branch's own pool guard. The
        // affordable test beside this one passes with that guard deleted; this
        // one does not. Generation 1 cannot cover the floor and earns nothing,
        // and generation 2 still earns from the table.
        let tree = build_chain(4);
        let mut structure = test_stairstep_structure();
        set_min_override(
            &mut structure,
            MinOverride::Currency {
                value: d!(10_000.0),
            },
        );
        let OverrideStrategy::SingleWalk {
            generation_overrides,
            ..
        } = &mut structure.breakaway.as_mut().unwrap().overrides
        else {
            panic!("expected SingleWalk override strategy");
        };
        *generation_overrides = Some(BreakawayGenerationConfig {
            max_generations: 3,
            rates: {
                let mut m = BTreeMap::new();
                m.insert(2, d!(0.03));
                m
            },
            boundary_rank: "director".to_string(),
        });
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("senior_director", d!(150.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(3), snapshot_with_rank("associate", d!(150.0)));

        let volume = vec![
            VolumeSource {
                source_id: uuid(2),
                cv_amount: d!(150.0),
            },
            VolumeSource {
                source_id: uuid(3),
                cv_amount: d!(150.0),
            },
        ];

        let result = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;

        assert!(
            !result
                .iter()
                .any(|e| e.source_id == uuid(2) && e.level == 1 && e.walk.is_none()),
            "generation 1 cannot cover the floor, so it earns nothing: {result:?}"
        );
        let gen2 = result
            .iter()
            .find(|e| e.source_id == uuid(2) && e.level == 2 && e.walk.is_none())
            .expect("generation 2 still earns from the generation rate table");
        assert_d!(gen2.rate.expect("a table rate"), 0.03);
    }

    #[test]
    fn currency_min_override_pays_on_the_generation_branch_too() {
        // This one drives the generation branch, whose currency arm is a
        // separate copy of the code the no-generation branch runs. A structure
        // built without generation_overrides cannot reach it.
        //
        // Tree: 0(sr_dir) -> 1(director) -> 2(director) -> 3(assoc)
        // Node 2 breaks away. Generation 1 is node 1, equal rank to the
        // leader, so it reaches the floor. Pool is 300 * 0.40 = 120.00.
        let tree = build_chain(4);
        let mut structure = test_stairstep_structure();
        set_min_override(&mut structure, MinOverride::Currency { value: d!(5.0) });
        let OverrideStrategy::SingleWalk {
            generation_overrides,
            ..
        } = &mut structure.breakaway.as_mut().unwrap().overrides
        else {
            panic!("expected SingleWalk override strategy");
        };
        *generation_overrides = Some(BreakawayGenerationConfig {
            max_generations: 3,
            rates: {
                let mut m = BTreeMap::new();
                m.insert(2, d!(0.03));
                m
            },
            boundary_rank: "director".to_string(),
        });
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("senior_director", d!(150.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(3), snapshot_with_rank("associate", d!(150.0)));

        let volume = vec![
            VolumeSource {
                source_id: uuid(2),
                cv_amount: d!(150.0),
            },
            VolumeSource {
                source_id: uuid(3),
                cv_amount: d!(150.0),
            },
        ];

        let result = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;

        let gen1 = result
            .iter()
            .find(|e| e.source_id == uuid(2) && e.level == 1 && e.walk.is_none())
            .expect("generation 1 must earn the currency floor");
        assert_eq!(gen1.earner_id, uuid(1));
        assert_eq!(
            gen1.rate, None,
            "a currency floor applied no rate on the generation branch either"
        );
        assert_d!(gen1.dollar_amount, 5.0);
    }

    #[test]
    fn a_pool_too_small_for_the_floor_does_not_stop_the_walk() {
        // Tree: 0(sr_dir) -> 1(director) -> 2(director) -> 3(assoc)
        // Node 2 is the breakaway. Node 1 is equal rank, so it reaches the
        // floor and cannot afford it. Node 0 outranks the leader and has a
        // real 0.05 gap, so it must still earn.
        //
        // This is the test behind the design's "nothing regresses" claim.
        // Turn the pool-too-small `continue` into a `break` and node 0 stops
        // earning.
        let tree = build_chain(4);
        let mut structure = test_stairstep_structure();
        set_min_override(
            &mut structure,
            MinOverride::Currency {
                value: d!(10_000.0),
            },
        );
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("senior_director", d!(150.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(3), snapshot_with_rank("associate", d!(150.0)));

        let volume = vec![VolumeSource {
            source_id: uuid(3),
            cv_amount: d!(100.0),
        }];

        let result = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;

        let earned = result
            .iter()
            .find(|e| e.earner_id == uuid(0) && e.source_id == uuid(2) && e.walk.is_none())
            .expect(
                "node 0 must still earn its differential past a leg that cannot carry the floor",
            );
        assert_d!(earned.rate.expect("a differential gap is a rate"), 0.05);
    }

    #[test]
    fn breakaway_at_root_no_override() {
        // Tree: 0(director) only. Node 0 is breakaway, no ancestors above.
        // No override earnings.
        let mut tree = UnilevelTree::new();
        tree.add_root(uuid(0), 0).unwrap();

        let structure = test_stairstep_structure();
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("director", d!(150.0)));

        let volume = vec![VolumeSource {
            source_id: uuid(0),
            cv_amount: d!(100.0),
        }];

        let result = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;

        // No override earnings (source_id == uuid(0) as breakaway)
        let override_earnings: Vec<_> = result.iter().filter(|e| e.source_id == uuid(0)).collect();
        assert!(
            override_earnings.is_empty(),
            "breakaway at root should have no override earnings"
        );
    }

    #[test]
    fn compression_applies_to_levels_not_overrides() {
        // Tree: 0(senior_director) -> 1(inactive assoc) -> 2(director) -> 3(assoc)
        // SkipInactive compression is enabled.
        // Walk 1: node 1 is compressed out.
        // Walk 2: node 0 should still earn override on breakaway node 2.
        // Node 1 being inactive should not block the override walk.
        use crate::config::commission::CompressionConfig;

        let tree = build_chain(4);
        let mut structure = test_stairstep_structure();
        structure.compression = Some(CompressionConfig {
            enabled: true,
            mode: crate::config::commission::CompressionMode::SkipInactive,
            rank_threshold: None,
        });
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("senior_director", d!(150.0)));
        // Node 1 is inactive (PV below minimum 100)
        snapshots.insert(uuid(1), snapshot_with_rank("associate", d!(50.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(3), snapshot_with_rank("associate", d!(150.0)));

        let volume = vec![VolumeSource {
            source_id: uuid(3),
            cv_amount: d!(100.0),
        }];

        let result = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;

        // Node 0 should earn override on breakaway node 2's group volume
        // Group volume for node 2: 150 + 150 = 300 (node 2 + node 3)
        // Differential = 0.15 - 0.10 = 0.05
        // Dollar amount = 300 * 0.40 * 1.0 * 0.05 = 6.0
        let override_earning = result
            .iter()
            .find(|e| e.earner_id == uuid(0) && e.source_id == uuid(2))
            .expect("node 0 should earn override despite inactive node 1 in between");

        assert_d!(override_earning.rate.expect("earning has a rate"), 0.05);
        assert_d!(override_earning.cv_amount, 300.0);
        assert_d!(override_earning.dollar_amount, 6.0);
    }

    // --- Walk 2: Generation override tests ---

    #[test]
    fn stairstep_walk_two_earnings_carry_null_walk() {
        // The invariant the doc comment describes, made executable. Walk 1 is
        // instrumented and its earnings reference a real walk; Walk 2 is not,
        // and design 029 records that as a deliberate gap rather than an
        // oversight. Without this test the gap is only prose.
        let tree = build_chain(5);
        let mut structure = test_stairstep_structure();
        let OverrideStrategy::SingleWalk {
            generation_overrides,
            ..
        } = &mut structure.breakaway.as_mut().unwrap().overrides
        else {
            panic!("expected SingleWalk override strategy");
        };
        *generation_overrides = Some(BreakawayGenerationConfig {
            max_generations: 3,
            rates: {
                let mut m = BTreeMap::new();
                m.insert(1, d!(0.05));
                m.insert(2, d!(0.03));
                m.insert(3, d!(0.01));
                m
            },
            boundary_rank: "director".to_string(),
        });
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("senior_director", d!(150.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("associate", d!(150.0)));
        snapshots.insert(uuid(3), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(4), snapshot_with_rank("associate", d!(150.0)));

        // Two sources on purpose. Stairstep calls the level walk once per
        // source rather than once with the slice, because `should_stop`
        // captures a per-source group leader. At one source both designs
        // produce one walk, so the count below could not tell them apart.
        let volume = vec![
            VolumeSource {
                source_id: uuid(4),
                cv_amount: d!(100.0),
            },
            VolumeSource {
                source_id: uuid(2),
                cv_amount: d!(100.0),
            },
        ];

        let result = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap();

        assert_eq!(
            result.walks.len(),
            volume.len(),
            "one Walk 1 per volume source, got {:?}",
            result.walks.iter().map(|w| w.source_id).collect::<Vec<_>>()
        );

        let with_walk = result.earnings.iter().filter(|e| e.walk.is_some()).count();
        let without = result.earnings.iter().filter(|e| e.walk.is_none()).count();
        assert!(with_walk > 0, "Walk 1 must produce instrumented earnings");
        assert!(
            without > 0,
            "this fixture must produce Walk 2 earnings, or the test proves nothing"
        );

        // Every recorded reference resolves; the nulls stay null.
        let indexes: Vec<u32> = result.walks.iter().map(|w| w.index).collect();
        for e in &result.earnings {
            if let Some(w) = e.walk {
                assert!(indexes.contains(&w), "earning references walk {w}");
            }
        }

        // And no walk claims to be a generation walk: Walk 2 emits none.
        assert!(
            result
                .walks
                .iter()
                .all(|w| w.kind == crate::commission::WalkKind::Level),
            "Walk 2 must not emit a generation walk"
        );
    }

    #[test]
    fn generation_overrides_multi_breakaway() {
        // Tree: 0(senior_director) -> 1(director) -> 2(assoc) -> 3(director) -> 4(assoc)
        // Breakaways: nodes 1 and 3 (both director = threshold_rank).
        // Generation overrides configured with boundary_rank = "director".
        //
        // For breakaway node 3:
        //   Generation 1: node 1 (next breakaway up, director = boundary)
        //     Differential: director rate (0.10) - director rate (0.10) = 0.
        //     min_override = 0.02, so rate = 0.02.
        //   Generation 2: node 0 (senior_director, boundary check: rank >= director)
        //     Rate from generation_overrides.rates[2] = 0.03
        //
        // For breakaway node 1:
        //   Generation 1: node 0 (senior_director, boundary)
        //     Differential: 0.15 - 0.10 = 0.05
        //
        //   No generation 2 (no more ancestors).
        let tree = build_chain(5);
        let mut structure = test_stairstep_structure();
        let OverrideStrategy::SingleWalk {
            generation_overrides,
            ..
        } = &mut structure.breakaway.as_mut().unwrap().overrides
        else {
            panic!("expected SingleWalk override strategy");
        };
        *generation_overrides = Some(BreakawayGenerationConfig {
            max_generations: 3,
            rates: {
                let mut m = BTreeMap::new();
                m.insert(1, d!(0.05));
                m.insert(2, d!(0.03));
                m.insert(3, d!(0.01));
                m
            },
            boundary_rank: "director".to_string(),
        });
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("senior_director", d!(150.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("director", d!(200.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("associate", d!(300.0)));
        snapshots.insert(uuid(3), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(4), snapshot_with_rank("associate", d!(150.0)));

        let volume = vec![VolumeSource {
            source_id: uuid(4),
            cv_amount: d!(100.0),
        }];

        let result = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;

        // --- Override earnings for breakaway node 1 (source_id = uuid(1)) ---
        // Node 0 earns differential override on node 1's group volume
        // Group volume for node 1: 200 + 300 = 500
        // Differential = 0.15 - 0.10 = 0.05
        // Dollar = 500 * 0.40 * 1.0 * 0.05 = 10.0
        let node0_on_node1 = result
            .iter()
            .find(|e| e.earner_id == uuid(0) && e.source_id == uuid(1))
            .expect("node 0 should earn differential override on breakaway node 1");
        assert_eq!(node0_on_node1.level, 1);
        assert_d!(node0_on_node1.rate.expect("earning has a rate"), 0.05);
        assert_d!(node0_on_node1.cv_amount, 500.0);
        assert_d!(node0_on_node1.dollar_amount, 10.0);

        // --- Override earnings for breakaway node 3 (source_id = uuid(3)) ---
        // Group volume for node 3: 150 + 150 = 300

        // Generation 1: node 1 earns differential on node 3
        // Differential = 0.10 - 0.10 = 0, min_override = 0.02
        // Dollar = 300 * 0.40 * 1.0 * 0.02 = 2.40
        let node1_on_node3 = result
            .iter()
            .find(|e| e.earner_id == uuid(1) && e.source_id == uuid(3))
            .expect("node 1 should earn gen-1 differential on breakaway node 3");
        assert_eq!(node1_on_node3.level, 1);
        assert_d!(node1_on_node3.rate.expect("earning has a rate"), 0.02);
        assert_d!(node1_on_node3.cv_amount, 300.0);
        assert_d!(node1_on_node3.dollar_amount, 2.40);

        // Generation 2: node 0 earns generation override on node 3
        // Rate from generation_overrides.rates[2] = 0.03
        // Dollar = 300 * 0.40 * 1.0 * 0.03 = 3.60
        let node0_on_node3 = result
            .iter()
            .find(|e| e.earner_id == uuid(0) && e.source_id == uuid(3))
            .expect("node 0 should earn gen-2 override on breakaway node 3");
        assert_eq!(node0_on_node3.level, 2);
        assert_d!(node0_on_node3.rate.expect("earning has a rate"), 0.03);
        assert_d!(node0_on_node3.cv_amount, 300.0);
        assert_d!(node0_on_node3.dollar_amount, 3.60);
    }

    // --- FixedOverride tests ---

    fn test_fixed_override_structure() -> StairstepStructureConfig {
        StairstepStructureConfig {
            id: crate::test_support::plan_structure_id(1),
            name: "Test".to_string(),
            level_commission: LevelCommissionConfig {
                broad_commission_percent: d!(0.40),
                volume_to_dollar_multiplier: None,
                max_depth: 5,
                rate_table: test_stairstep_rate_table(),
            },
            compression: None,
            breakaway: Some(BreakawayConfig {
                threshold_rank: "director".to_string(),
                exclude_breakaway_gv: true,
                overrides: OverrideStrategy::SingleWalk {
                    mode: OverrideMode::FixedOverride(FixedOverrideConfig {
                        rank_rates: {
                            let mut m = BTreeMap::new();
                            m.insert("director".to_string(), d!(0.05));
                            m.insert("senior_director".to_string(), d!(0.08));
                            m
                        },
                    }),
                    generation_overrides: None,
                },
            }),
        }
    }

    #[test]
    fn fixed_override_basic() {
        // Tree: 0(sr_dir) -> 1(director) -> 2(assoc)
        // Node 1 is a breakaway (director >= threshold).
        // Node 0 earns fixed override on node 1's group volume.
        // Group vol for node 1 = 150 (node 1) + 150 (node 2) = 300
        // Rate for sr_director = 0.08
        // Dollar = 300 * 0.40 * 1.0 * 0.08 = 9.60
        let tree = build_chain(3);
        let structure = test_fixed_override_structure();
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("senior_director", d!(150.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("associate", d!(150.0)));

        let volume = vec![
            VolumeSource {
                source_id: uuid(1),
                cv_amount: d!(150.0),
            },
            VolumeSource {
                source_id: uuid(2),
                cv_amount: d!(150.0),
            },
        ];

        let result = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;

        // Override earnings: node 0 earns on breakaway node 1's group
        let override_earnings: Vec<_> = result.iter().filter(|e| e.source_id == uuid(1)).collect();
        assert_eq!(override_earnings.len(), 1);

        let earning = &override_earnings[0];
        assert_eq!(earning.earner_id, uuid(0));
        assert_d!(earning.rate.expect("earning has a rate"), 0.08);
        assert_d!(earning.cv_amount, 300.0);
        assert_d!(earning.dollar_amount, 9.60);
    }

    #[test]
    fn fixed_override_same_rank_still_earns() {
        // Unlike Differential (which produces zero when ranks match),
        // FixedOverride pays the flat rate regardless of the breakaway's rank.
        // Tree: 0(director) -> 1(director) -> 2(assoc)
        // Rate for director = 0.05
        // Group vol for node 1 = 150 + 150 = 300
        // Dollar = 300 * 0.40 * 1.0 * 0.05 = 6.00
        let tree = build_chain(3);
        let structure = test_fixed_override_structure();
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("associate", d!(150.0)));

        let volume = vec![
            VolumeSource {
                source_id: uuid(1),
                cv_amount: d!(150.0),
            },
            VolumeSource {
                source_id: uuid(2),
                cv_amount: d!(150.0),
            },
        ];

        let result = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;

        let override_earnings: Vec<_> = result.iter().filter(|e| e.source_id == uuid(1)).collect();
        assert_eq!(override_earnings.len(), 1);

        let earning = &override_earnings[0];
        assert_eq!(earning.earner_id, uuid(0));
        assert_d!(earning.rate.expect("earning has a rate"), 0.05);
        assert_d!(earning.dollar_amount, 6.00);
    }

    #[test]
    fn fixed_override_no_rate_for_rank_skips() {
        // Tree: 0(associate) -> 1(director) -> 2(assoc)
        // Node 0 is associate, not in fixed_override rank_rates. No earning.
        let tree = build_chain(3);
        let structure = test_fixed_override_structure();
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("associate", d!(150.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("associate", d!(150.0)));

        let volume = vec![
            VolumeSource {
                source_id: uuid(1),
                cv_amount: d!(150.0),
            },
            VolumeSource {
                source_id: uuid(2),
                cv_amount: d!(150.0),
            },
        ];

        let result = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;

        let override_earnings: Vec<_> = result.iter().filter(|e| e.source_id == uuid(1)).collect();
        assert!(
            override_earnings.is_empty(),
            "associate has no fixed override rate, should earn nothing"
        );
    }

    #[test]
    fn walk_climbs_past_an_ancestor_that_earns_nothing() {
        // Tree: 0(sr_dir) -> 1(assoc) -> 2(director) -> 3(assoc)
        // Node 2 is the breakaway. Walking up from it, node 1 is eligible but
        // its rank has no fixed_override rate, so it earns nothing. Node 0
        // does have a rate and must still be reached.
        //
        // This is the test that tells `continue` from `break` at the
        // non-earner. Turn that `continue` into a `break` and node 0 stops
        // earning, which is money silently not paid.
        let tree = build_chain(4);
        let structure = test_fixed_override_structure();
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("senior_director", d!(150.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("associate", d!(150.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(3), snapshot_with_rank("associate", d!(150.0)));

        let volume = vec![
            VolumeSource {
                source_id: uuid(2),
                cv_amount: d!(150.0),
            },
            VolumeSource {
                source_id: uuid(3),
                cv_amount: d!(150.0),
            },
        ];

        let result = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;

        let earned = result
            .iter()
            .find(|e| e.earner_id == uuid(0) && e.source_id == uuid(2) && e.walk.is_none())
            .expect("node 0 must earn the override on node 2 despite node 1 earning nothing");
        assert_eq!(earned.rate, Some(d!(0.08)));
        // 300 group volume * 0.40 broad_pct * 1.0 multiplier * 0.08
        assert_d!(earned.cv_amount, 300.0);
        assert_d!(earned.dollar_amount, 9.60);
    }

    #[test]
    fn generation_walk_keeps_paying_past_a_generation_that_earns_nothing() {
        // Tree: 0(sr_dir) -> 1(director) -> 2(director) -> 3(assoc)
        // Node 2 is the breakaway. director is the generation boundary but is
        // removed from rank_rates, so generation 1 earns nothing while
        // generation 2 still has a rate.
        //
        // The sibling of walk_climbs_past_an_ancestor_that_earns_nothing, for
        // the other call site. Turn that `continue` into a `break` and it
        // leaves the gen_entries loop, dropping every later generation too.
        let tree = build_chain(4);
        let mut structure = test_fixed_override_structure();
        let OverrideStrategy::SingleWalk {
            mode,
            generation_overrides,
        } = &mut structure.breakaway.as_mut().unwrap().overrides
        else {
            panic!("expected SingleWalk override strategy");
        };
        let OverrideMode::FixedOverride(fixed) = mode else {
            panic!("expected FixedOverride mode");
        };
        fixed.rank_rates.remove("director");
        *generation_overrides = Some(BreakawayGenerationConfig {
            max_generations: 3,
            rates: {
                let mut m = BTreeMap::new();
                m.insert(2, d!(0.03));
                m
            },
            boundary_rank: "director".to_string(),
        });
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("senior_director", d!(150.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(3), snapshot_with_rank("associate", d!(150.0)));

        let volume = vec![
            VolumeSource {
                source_id: uuid(2),
                cv_amount: d!(150.0),
            },
            VolumeSource {
                source_id: uuid(3),
                cv_amount: d!(150.0),
            },
        ];

        let result = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;

        assert!(
            !result
                .iter()
                .any(|e| e.source_id == uuid(2) && e.level == 1 && e.walk.is_none()),
            "generation 1 has no rate, so it must not earn"
        );
        let gen2 = result
            .iter()
            .find(|e| e.source_id == uuid(2) && e.level == 2 && e.walk.is_none())
            .expect("generation 2 must still earn after generation 1 earned nothing");
        assert_eq!(gen2.earner_id, uuid(0));
        assert_d!(gen2.rate.expect("earning has a rate"), 0.03);
        // 300 group volume * 0.40 broad_pct * 1.0 multiplier * 0.03
        assert_d!(gen2.dollar_amount, 3.60);
    }

    #[test]
    fn fixed_override_with_generation_overrides() {
        // Tree: 0(sr_dir) -> 1(director) -> 2(director) -> 3(assoc)
        // Node 2 is a breakaway. Node 1 is also a breakaway (generation boundary).
        // From node 2's perspective:
        //   Gen 1 = node 1 (director, rate = 0.05 from fixed_override)
        //   Gen 2 = node 0 (sr_director, generation rate = 0.03)
        // Group vol for node 2 = 150 (node 2) + 150 (node 3) = 300
        // Gen 1 dollar = 300 * 0.40 * 1.0 * 0.05 = 6.00
        // Gen 2 dollar = 300 * 0.40 * 1.0 * 0.03 = 3.60
        let tree = build_chain(4);
        let mut structure = test_fixed_override_structure();
        let OverrideStrategy::SingleWalk {
            generation_overrides,
            ..
        } = &mut structure.breakaway.as_mut().unwrap().overrides
        else {
            panic!("expected SingleWalk override strategy");
        };
        *generation_overrides = Some(BreakawayGenerationConfig {
            max_generations: 3,
            rates: {
                let mut m = BTreeMap::new();
                m.insert(1, d!(0.05)); // unused for gen 1 (uses fixed rate)
                m.insert(2, d!(0.03));
                m
            },
            boundary_rank: "director".to_string(),
        });
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("senior_director", d!(150.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(3), snapshot_with_rank("associate", d!(150.0)));

        let volume = vec![
            VolumeSource {
                source_id: uuid(2),
                cv_amount: d!(150.0),
            },
            VolumeSource {
                source_id: uuid(3),
                cv_amount: d!(150.0),
            },
        ];

        let result = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;

        // Override earnings on breakaway node 2's group
        let mut override_earnings: Vec<_> =
            result.iter().filter(|e| e.source_id == uuid(2)).collect();
        override_earnings.sort_by_key(|e| e.level);

        // Gen 1: node 1 earns flat fixed rate for director
        let gen1 = override_earnings.iter().find(|e| e.level == 1).unwrap();
        assert_eq!(gen1.earner_id, uuid(1));
        assert_d!(gen1.rate.expect("earning has a rate"), 0.05);
        assert_d!(gen1.dollar_amount, 6.00);

        // Gen 2: node 0 earns generation override rate
        let gen2 = override_earnings.iter().find(|e| e.level == 2).unwrap();
        assert_eq!(gen2.earner_id, uuid(0));
        assert_d!(gen2.rate.expect("earning has a rate"), 0.03);
        assert_d!(gen2.dollar_amount, 3.60);
    }

    // --- First-Line Split-Out counting tests ---

    #[test]
    fn count_first_line_split_outs_chain_each_owns_one() {
        // Chain: 0 -> 1 -> 2 -> 3. Breakaways: {1, 2, 3}.
        // Each breakaway's nearest breakaway-or-root ancestor:
        //   uuid(1) -> parent is uuid(0) (root, not a breakaway) -> owner uuid(0).
        //   uuid(2) -> parent is uuid(1) (breakaway) -> owner uuid(1).
        //   uuid(3) -> parent is uuid(2) (breakaway) -> owner uuid(2).
        // So uuid(0), uuid(1), uuid(2) each have 1 First-Line Split-Out.
        let tree = build_chain(4);
        let breakaways: HashSet<Uuid> = [uuid(1), uuid(2), uuid(3)].into_iter().collect();

        let counts = count_first_line_split_outs(&tree, &breakaways);

        assert_eq!(counts.get(&uuid(0)).copied().unwrap_or(0), 1);
        assert_eq!(counts.get(&uuid(1)).copied().unwrap_or(0), 1);
        assert_eq!(counts.get(&uuid(2)).copied().unwrap_or(0), 1);
        // uuid(3) is a leaf breakaway and owns no one.
        assert_eq!(counts.get(&uuid(3)).copied().unwrap_or(0), 0);
    }

    #[test]
    fn count_first_line_split_outs_root_breakaway_not_attributed() {
        // Chain: 0 -> 1. Breakaways: {0}. uuid(0) is at the root.
        // Root breakaway has no parent, so it is not attributed to anyone.
        // No First-Line Split-Out counts are produced.
        let tree = build_chain(2);
        let breakaways: HashSet<Uuid> = [uuid(0)].into_iter().collect();

        let counts = count_first_line_split_outs(&tree, &breakaways);

        assert!(
            counts.is_empty(),
            "root breakaway should not be attributed to anyone; got {counts:?}",
        );
    }

    #[test]
    fn count_first_line_split_outs_non_breakaway_between_two_breakaways() {
        // Chain: 0 -> 1 -> 2 -> 3. Breakaways: {0, 3}. uuid(1) and uuid(2) are not breakaways.
        // uuid(3)'s parent is uuid(2). The nearest breakaway-or-root ancestor of uuid(2) is uuid(0).
        // So uuid(3) is a First-Line Split-Out of uuid(0). uuid(0) gets count 1.
        let tree = build_chain(4);
        let breakaways: HashSet<Uuid> = [uuid(0), uuid(3)].into_iter().collect();

        let counts = count_first_line_split_outs(&tree, &breakaways);

        assert_eq!(counts.get(&uuid(0)).copied().unwrap_or(0), 1);
        // No other distributors should be attributed.
        assert_eq!(counts.len(), 1);
    }

    #[test]
    fn count_first_line_split_outs_breakaway_not_in_tree_silently_skipped() {
        // Defensive case: the breakaway set carries an id that isn't in the
        // tree (e.g., a stale snapshot key). `tree.get_parent(id)` returns
        // `Err(TreeError::UserNotFound)` rather than `Ok(None)`, exercising
        // a different branch of `count_first_line_split_outs` than the
        // root-breakaway case. The function must silently skip and continue
        // tallying the remaining breakaways — never panic.
        let tree = build_chain(3); // {0, 1, 2} in the tree
        let phantom = uuid(99); // not in the tree
        let breakaways: HashSet<Uuid> = [uuid(1), uuid(2), phantom].into_iter().collect();

        let counts = count_first_line_split_outs(&tree, &breakaways);

        // The in-tree breakaways are tallied as usual: uuid(0) owns uuid(1)
        // (count 1), uuid(1) owns uuid(2) (count 1). The phantom contributes
        // nothing.
        assert_eq!(counts.get(&uuid(0)).copied().unwrap_or(0), 1);
        assert_eq!(counts.get(&uuid(1)).copied().unwrap_or(0), 1);
        assert!(
            !counts.contains_key(&phantom),
            "phantom id should not appear in the counts map"
        );
    }

    // --- Multi-tier override walk tests ---

    fn test_multi_tier_structure(tiers: Vec<BreakawayTier>) -> StairstepStructureConfig {
        StairstepStructureConfig {
            id: crate::test_support::plan_structure_id(1),
            name: "Test".to_string(),
            level_commission: LevelCommissionConfig {
                broad_commission_percent: d!(0.40),
                volume_to_dollar_multiplier: None,
                max_depth: 5,
                rate_table: test_stairstep_rate_table(),
            },
            compression: None,
            breakaway: Some(BreakawayConfig {
                threshold_rank: "director".to_string(),
                exclude_breakaway_gv: true,
                overrides: OverrideStrategy::MultiTier(MultiTierConfig { tiers }),
            }),
        }
    }

    /// Every distinct error text `calculate_stairstep` returns across repeated runs.
    fn errors_across_runs(
        structure: &StairstepStructureConfig,
        ranks_and_pvs: &[(&str, AuthoredDec)],
    ) -> std::collections::BTreeSet<String> {
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());
        let mut seen = std::collections::BTreeSet::new();
        // Rebuilt inside the loop so each pass samples a fresh HashMap order.
        for _ in 0..32 {
            let tree = build_chain(ranks_and_pvs.len());
            let snapshots: HashMap<Uuid, DistributorSnapshot> = ranks_and_pvs
                .iter()
                .enumerate()
                .map(|(i, (rank, pv))| (uuid(i), snapshot_with_rank(rank, *pv)))
                .collect();
            let err = calculate_stairstep(
                &tree,
                &plan,
                structure,
                &snapshots,
                &[],
                &crate::test_support::test_plan_identity(),
            )
            .unwrap_err();
            seen.insert(err.to_string());
        }
        seen
    }

    #[test]
    fn single_walk_names_the_same_failing_breakaway_on_every_run() {
        let mut structure = test_stairstep_structure();
        structure.level_commission.volume_to_dollar_multiplier = Some(d!(900_000_000_000_000));
        let seen = errors_across_runs(
            &structure,
            &[
                ("senior_director", d!(150)),
                ("director", d!(900_000_000_000_000)),
                ("associate", d!(150)),
                ("director", d!(800_000_000_000_000)),
                ("associate", d!(150)),
            ],
        );
        assert_eq!(seen.len(), 1, "distinct errors across runs: {seen:?}");
        let only = seen.first().unwrap();
        assert!(only.contains("360000000000060"), "{only}");
    }

    #[test]
    fn multi_tier_names_the_same_failing_breakaway_on_every_run() {
        let mut structure = test_multi_tier_structure(vec![BreakawayTier {
            min_split_out_groups: 1,
            rate: d!(0.05),
        }]);
        structure.level_commission.volume_to_dollar_multiplier = Some(d!(900_000_000_000_000));
        let seen = errors_across_runs(
            &structure,
            &[
                ("director", d!(150)),
                ("director", d!(900_000_000_000_000)),
                ("associate", d!(150)),
                ("director", d!(800_000_000_000_000)),
                ("associate", d!(150)),
            ],
        );
        assert_eq!(seen.len(), 1, "distinct errors across runs: {seen:?}");
        let only = seen.first().unwrap();
        assert!(only.contains("900000000000150"), "{only}");
    }

    #[test]
    fn multi_tier_walk_two_earnings_also_carry_null_walk() {
        // Plan gotcha 7: Task 10 must cover all three Walk 2 dispatch paths,
        // not one. The SingleWalk test above exercises walk_single_overrides.
        // This one exercises walk_multi_tier_overrides, which is a different
        // arm of the dispatch and the path where two design revisions already
        // described the behaviour wrongly.
        let tree = build_chain(4);
        let structure = test_multi_tier_structure(vec![BreakawayTier {
            min_split_out_groups: 1,
            rate: d!(0.05),
        }]);
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(3), snapshot_with_rank("associate", d!(150.0)));

        let volume = vec![VolumeSource {
            source_id: uuid(3),
            cv_amount: d!(100.0),
        }];

        let result = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap();

        // The multi-tier override earnings are Walk 2, so they carry no walk.
        let overrides: Vec<_> = result
            .earnings
            .iter()
            .filter(|e| e.source_id != uuid(3))
            .collect();
        assert!(
            !overrides.is_empty(),
            "this fixture must produce multi-tier override earnings"
        );
        for e in &overrides {
            assert_eq!(
                e.walk, None,
                "a multi-tier Walk 2 earning must carry a null walk, got {e:?}"
            );
        }

        // And the split from Task 4 holds on this path too: Walk 2 goes
        // through the uninstrumented wrapper, so no generation walk exists.
        assert!(
            result
                .walks
                .iter()
                .all(|w| w.kind == crate::commission::WalkKind::Level),
            "multi-tier Walk 2 must not emit a generation walk, got {:?}",
            result.walks.iter().map(|w| w.kind).collect::<Vec<_>>()
        );
    }

    #[test]
    fn multi_tier_single_tier_pays_nearest_qualifier() {
        // Chain: 0(director) -> 1(director) -> 2(director) -> 3(assoc)
        // Breakaways: uuid(0), uuid(1), uuid(2).
        // First-Line Split-Outs:
        //   uuid(0): owns uuid(1) (count 1).
        //   uuid(1): owns uuid(2) (count 1).
        //   uuid(2): no children breakaways (count 0).
        // Tier 0: depth_floor=1, min_split_out_groups=1, rate=0.05.
        // For source uuid(2): split-out ancestors are uuid(1) (gen 1), uuid(0) (gen 2).
        //   At gen >= 1: uuid(1) has count 1 >= 1, so uuid(1) earns at depth_floor 1.
        // For source uuid(1): split-out ancestors are uuid(0) (gen 1).
        //   At gen >= 1: uuid(0) has count 1 >= 1, so uuid(0) earns at depth_floor 1.
        // For source uuid(0): root breakaway, no ancestors -> no earning.
        let tree = build_chain(4);
        let structure = test_multi_tier_structure(vec![BreakawayTier {
            min_split_out_groups: 1,
            rate: d!(0.05),
        }]);
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(3), snapshot_with_rank("associate", d!(150.0)));

        // Each source feeds its own group_volume map entry. Volume here is
        // for the calculator's source list; the multi-tier walk uses
        // group_volumes built during prep.
        let volume = vec![VolumeSource {
            source_id: uuid(3),
            cv_amount: d!(100.0),
        }];

        let result = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;

        // Override earning on uuid(2)'s group (uuid(2) PV + uuid(3) PV = 150 + 150 = 300).
        // Earner: uuid(1). Rate: 0.05. Dollar = 300 * 1.0 * 0.05 = 15.0.
        let on_uuid2 = result
            .iter()
            .find(|e| e.source_id == uuid(2) && e.earner_id == uuid(1))
            .expect("uuid(1) should earn tier 1 on uuid(2)'s group");
        assert_eq!(on_uuid2.level, 1);
        assert_d!(on_uuid2.rate.expect("earning has a rate"), 0.05);
        assert_d!(on_uuid2.cv_amount, 300.0);
        assert_d!(on_uuid2.dollar_amount, 15.0);

        // Override earning on uuid(1)'s group (uuid(1) PV alone = 150).
        // Earner: uuid(0). Rate: 0.05. Dollar = 150 * 1.0 * 0.05 = 7.5.
        let on_uuid1 = result
            .iter()
            .find(|e| e.source_id == uuid(1) && e.earner_id == uuid(0))
            .expect("uuid(0) should earn tier 1 on uuid(1)'s group");
        assert_eq!(on_uuid1.level, 1);
        assert_d!(on_uuid1.rate.expect("earning has a rate"), 0.05);
        assert_d!(on_uuid1.cv_amount, 150.0);
        assert_d!(on_uuid1.dollar_amount, 7.5);

        // uuid(0) is a root breakaway and has no override earnings on itself.
        let on_uuid0: Vec<_> = result.iter().filter(|e| e.source_id == uuid(0)).collect();
        assert!(
            on_uuid0.is_empty(),
            "root breakaway should not generate override earnings: {on_uuid0:?}",
        );
    }

    #[test]
    fn multi_tier_nearest_fails_gate_farther_ancestor_earns() {
        // Tree:
        //        0(director, has 2 First-Line Split-Outs)
        //        /                \
        //   1(director)        4(director, leaf)
        //       |
        //   2(director)
        //       |
        //   3(director, source)
        //
        // Breakaways: {0, 1, 2, 3, 4}.
        // First-Line Split-Outs:
        //   uuid(0): owns uuid(1) (parent uuid(0)) and uuid(4) (parent uuid(0)). Count 2.
        //   uuid(1): owns uuid(2). Count 1.
        //   uuid(2): owns uuid(3). Count 1.
        //   uuid(3), uuid(4): own none. Count 0.
        //
        // Tier 0: depth_floor=1, min_split_out_groups=2, rate=0.05.
        // For source uuid(3): split-out ancestors are uuid(2), uuid(1), uuid(0).
        // uuid(2) count 1 fails, uuid(1) count 1 fails, uuid(0) count 2 qualifies.
        // uuid(0) earns at depth_floor 1.
        let mut tree = UnilevelTree::new();
        tree.add_root(uuid(0), 0).unwrap();
        tree.add_node(uuid(1), uuid(0), uuid(0), 1).unwrap();
        tree.add_node(uuid(2), uuid(1), uuid(1), 2).unwrap();
        tree.add_node(uuid(3), uuid(2), uuid(2), 3).unwrap();
        tree.add_node(uuid(4), uuid(0), uuid(0), 4).unwrap();

        let structure = test_multi_tier_structure(vec![BreakawayTier {
            min_split_out_groups: 2,
            rate: d!(0.05),
        }]);
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(3), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(4), snapshot_with_rank("director", d!(150.0)));

        // Pump volume on uuid(3) so the calculator runs the full pipeline.
        let volume = vec![VolumeSource {
            source_id: uuid(3),
            cv_amount: d!(100.0),
        }];

        let result = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;

        // Override earning on uuid(3)'s group: uuid(3) PV alone = 150.
        // uuid(2) (gen 1) count 1 fails; uuid(1) (gen 2) count 1 fails;
        // uuid(0) (gen 3) count 2 >= 2, qualifies. uuid(0) earns at depth_floor 1.
        let on_uuid3 = result
            .iter()
            .find(|e| e.source_id == uuid(3))
            .expect("expected one override earning on uuid(3)'s group");
        assert_eq!(on_uuid3.earner_id, uuid(0));
        assert_eq!(on_uuid3.level, 1);
        assert_d!(on_uuid3.rate.expect("earning has a rate"), 0.05);
        assert_d!(on_uuid3.cv_amount, 150.0);
        assert_d!(on_uuid3.dollar_amount, 7.5);

        // No earnings from uuid(1) or uuid(2) on uuid(3)'s group:
        // they fail the min_split_out_groups gate.
        let other_earners_on_uuid3: Vec<_> = result
            .iter()
            .filter(|e| e.source_id == uuid(3) && e.earner_id != uuid(0))
            .collect();
        assert!(
            other_earners_on_uuid3.is_empty(),
            "non-qualifying ancestors must not earn: {other_earners_on_uuid3:?}",
        );
    }

    #[test]
    fn multi_tier_no_qualifying_ancestor_no_earning() {
        // Chain: 0(director) -> 1(director) -> 2(assoc)
        // Breakaways: uuid(0), uuid(1).
        // First-Line Split-Outs:
        //   uuid(0): owns uuid(1) (count 1).
        //   uuid(1): owns none (count 0).
        // Tier 0: depth_floor=1, min_split_out_groups=5, rate=0.05.
        // For source uuid(1): split-out ancestors are uuid(0) (gen 1).
        //   uuid(0) count 1 fails min 5. No earning.
        // For source uuid(0): root breakaway, no ancestors.
        let tree = build_chain(3);
        let structure = test_multi_tier_structure(vec![BreakawayTier {
            min_split_out_groups: 5,
            rate: d!(0.05),
        }]);
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("associate", d!(150.0)));

        let volume = vec![VolumeSource {
            source_id: uuid(2),
            cv_amount: d!(100.0),
        }];

        let result = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;

        // No override earnings on uuid(1)'s group: no ancestor qualifies.
        let on_uuid1: Vec<_> = result.iter().filter(|e| e.source_id == uuid(1)).collect();
        assert!(
            on_uuid1.is_empty(),
            "no ancestor should qualify: {on_uuid1:?}",
        );
    }

    #[test]
    fn multi_tier_breakaway_at_root_no_earning() {
        // Single root, uuid(0) is breakaway. No ancestors. No earning.
        let mut tree = UnilevelTree::new();
        tree.add_root(uuid(0), 0).unwrap();

        let structure = test_multi_tier_structure(vec![BreakawayTier {
            min_split_out_groups: 1,
            rate: d!(0.05),
        }]);
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("director", d!(150.0)));

        let volume = vec![VolumeSource {
            source_id: uuid(0),
            cv_amount: d!(100.0),
        }];

        let result = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;

        // No override earnings sourced from uuid(0).
        let overrides: Vec<_> = result.iter().filter(|e| e.source_id == uuid(0)).collect();
        assert!(
            overrides.is_empty(),
            "breakaway at root must not earn overrides: {overrides:?}",
        );
    }

    #[test]
    fn multi_tier_depth_floor_partitions_chain_ancestors() {
        // The depth_floor filter partitions a uniform breakaway chain so each
        // tier's nearest qualifying ancestor is a distinct earner.
        //
        // Chain: 0(director) -> 1(director) -> 2(director) -> 3(director) -> 4(assoc)
        // Breakaways: {0, 1, 2, 3}.
        // First-Line Split-Outs:
        //   uuid(0): owns uuid(1). Count 1.
        //   uuid(1): owns uuid(2). Count 1.
        //   uuid(2): owns uuid(3). Count 1.
        //   uuid(3): owns none. Count 0.
        // Tiers:
        //   Tier 0: depth_floor=1, min_split_out_groups=1, rate=0.05.
        //   Tier 1: depth_floor=2, min_split_out_groups=1, rate=0.03.
        //   Tier 2: depth_floor=3, min_split_out_groups=1, rate=0.01.
        // For source uuid(3): split-out ancestors uuid(2) (gen 1), uuid(1) (gen 2), uuid(0) (gen 3).
        //   Tier 0: find gen>=1 with count>=1 -> uuid(2). Earns 0.05 at level 1.
        //   Tier 1: find gen>=2 with count>=1 -> uuid(1). Earns 0.03 at level 2.
        //   Tier 2: find gen>=3 with count>=1 -> uuid(0). Earns 0.01 at level 3.
        //
        // Bonus invariant: uuid(2) earns Tier 0 only (not Tier 1 or 2 even though
        // it has count 1, because gen 1 is below those tiers' depth floors).
        // The uuid(2) count assertion below locks this down: if the
        // `generation >= depth_floor` filter is removed, uuid(2) — the nearest
        // split-out for source uuid(3) — would also win Tiers 1 and 2 via
        // `.find()` order.
        //
        // For the converse case — one earner winning multiple tiers when a
        // nearer ancestor fails a gate — see
        // `multi_tier_single_earner_wins_multiple_tiers_when_nearer_fails_gate`.
        let tree = build_chain(5);
        let structure = test_multi_tier_structure(vec![
            BreakawayTier {
                min_split_out_groups: 1,
                rate: d!(0.05),
            },
            BreakawayTier {
                min_split_out_groups: 1,
                rate: d!(0.03),
            },
            BreakawayTier {
                min_split_out_groups: 1,
                rate: d!(0.01),
            },
        ]);
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(1), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(2), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(3), snapshot_with_rank("director", d!(150.0)));
        snapshots.insert(uuid(4), snapshot_with_rank("associate", d!(150.0)));

        // Volume on uuid(4) so uuid(3)'s group has volume.
        let volume = vec![VolumeSource {
            source_id: uuid(4),
            cv_amount: d!(100.0),
        }];

        let result = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;

        // uuid(3)'s group volume = uuid(3) PV + uuid(4) PV = 150 + 150 = 300.
        // Tier 0: uuid(2) earns 0.05 * 300 = 15.0 at level 1.
        let tier0 = result
            .iter()
            .find(|e| e.source_id == uuid(3) && e.earner_id == uuid(2))
            .expect("uuid(2) should earn tier 0 on uuid(3)'s group");
        assert_eq!(tier0.level, 1);
        assert_d!(tier0.rate.expect("earning has a rate"), 0.05);
        assert_d!(tier0.dollar_amount, 15.0);

        // Tier 1: uuid(1) earns 0.03 * 300 = 9.0 at level 2.
        let tier1 = result
            .iter()
            .find(|e| e.source_id == uuid(3) && e.earner_id == uuid(1))
            .expect("uuid(1) should earn tier 1 on uuid(3)'s group");
        assert_eq!(tier1.level, 2);
        assert_d!(tier1.rate.expect("earning has a rate"), 0.03);
        assert_d!(tier1.dollar_amount, 9.0);

        // Tier 2: uuid(0) earns 0.01 * 300 = 3.0 at level 3.
        let tier2 = result
            .iter()
            .find(|e| e.source_id == uuid(3) && e.earner_id == uuid(0))
            .expect("uuid(0) should earn tier 2 on uuid(3)'s group");
        assert_eq!(tier2.level, 3);
        assert_d!(tier2.rate.expect("earning has a rate"), 0.01);
        assert_d!(tier2.dollar_amount, 3.0);

        // Tier-count invariant: exactly one earner per tier on uuid(3)'s
        // group, so the source has exactly three override earnings. Catches
        // a regression where the per-tier `find()` accidentally emits more
        // than one earner.
        let on_uuid3 = result.iter().filter(|e| e.source_id == uuid(3)).count();
        assert_eq!(
            on_uuid3, 3,
            "expected exactly 3 override earnings on uuid(3)"
        );

        // Depth-floor invariant: uuid(2) sits at gen 1, so it qualifies only
        // for Tier 0. If the `generation >= depth_floor` filter is removed,
        // uuid(2) — the nearest split-out — would also win Tiers 1 and 2 by
        // `.find()` order, bumping its earning count from 1 to 3.
        let uuid2_earnings: Vec<_> = result.iter().filter(|e| e.earner_id == uuid(2)).collect();
        assert_eq!(
            uuid2_earnings.len(),
            1,
            "uuid(2) should earn exactly once (Tier 0 only)"
        );
    }

    #[test]
    fn multi_tier_single_earner_wins_multiple_tiers_when_nearer_fails_gate() {
        // One earner can win multiple consecutive tiers when nearer ancestors
        // fail the gate and the earner satisfies every relevant tier's
        // depth_floor and min_split_out_groups.
        //
        // Tree shape: uuid(0) is the root breakaway with five direct breakaway
        // children — uuid(1) through uuid(5). uuid(6) is a breakaway under
        // uuid(1) and serves as the source. The other branches (2..=5) exist
        // only to inflate uuid(0)'s First-Line Split-Out count.
        //
        //               uuid(0) [breakaway, count 5]
        //              / / | \ \
        //   uuid(1)  uuid(2)  uuid(3)  uuid(4)  uuid(5)
        //    |        ^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^
        //    |        breakaway siblings (count 0 each)
        //   uuid(6) [breakaway, source]
        //
        // First-Line Split-Outs:
        //   uuid(0): owns uuid(1..=5) -> count 5.
        //   uuid(1): owns uuid(6)    -> count 1.
        //   uuid(2..=5), uuid(6): no breakaway children -> count 0.
        //
        // Tiers:
        //   Tier 0: depth_floor=1, min_split_out_groups=2, rate=0.05.
        //   Tier 1: depth_floor=2, min_split_out_groups=2, rate=0.03.
        //
        // For source uuid(6): split-out ancestors uuid(1) (gen 1, count 1),
        // uuid(0) (gen 2, count 5).
        //   Tier 0 (df=1, min=2): uuid(1) fails the gate (count 1 < 2).
        //     .find() advances to uuid(0) (gen 2 >= 1, count 5 >= 2). uuid(0) wins.
        //   Tier 1 (df=2, min=2): uuid(1) is below df. .find() lands on uuid(0)
        //     (gen 2 >= 2, count 5 >= 2). uuid(0) wins.
        // So uuid(0) wins both tiers; uuid(1) wins nothing.
        let mut tree = UnilevelTree::new();
        tree.add_root(uuid(0), 0).unwrap();
        for sibling in 1..=5 {
            tree.add_node(uuid(sibling), uuid(0), uuid(0), sibling as i64)
                .unwrap();
        }
        tree.add_node(uuid(6), uuid(1), uuid(1), 6).unwrap();

        let structure = test_multi_tier_structure(vec![
            BreakawayTier {
                min_split_out_groups: 2,
                rate: d!(0.05),
            },
            BreakawayTier {
                min_split_out_groups: 2,
                rate: d!(0.03),
            },
        ]);
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        // All seven nodes get PV 200 so every node passes eligibility
        // (default_eligibility() requires PV >= 100). uuid(6) is the source
        // and its group volume = its PV (no descendants).
        let mut snapshots = HashMap::new();
        for id in 0..=6 {
            snapshots.insert(uuid(id), snapshot_with_rank("director", d!(200.0)));
        }

        let result = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &[],
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;

        // uuid(6)'s group volume = 200 (PV on uuid(6), no descendants).
        // Tier 0: uuid(0) earns 0.05 * 200 = 10.0 at level 1.
        let tier0 = result
            .iter()
            .find(|e| e.source_id == uuid(6) && e.earner_id == uuid(0) && e.level == 1)
            .expect("uuid(0) should win Tier 0 on uuid(6)'s group");
        assert_d!(tier0.rate.expect("earning has a rate"), 0.05);
        assert_d!(tier0.dollar_amount, 10.0);

        // Tier 1: uuid(0) earns 0.03 * 200 = 6.0 at level 2.
        let tier1 = result
            .iter()
            .find(|e| e.source_id == uuid(6) && e.earner_id == uuid(0) && e.level == 2)
            .expect("uuid(0) should win Tier 1 on uuid(6)'s group");
        assert_d!(tier1.rate.expect("earning has a rate"), 0.03);
        assert_d!(tier1.dollar_amount, 6.0);

        // uuid(0) wins both tiers: exactly two earnings, one per level.
        let uuid0_earnings: Vec<_> = result
            .iter()
            .filter(|e| e.earner_id == uuid(0) && e.source_id == uuid(6))
            .collect();
        assert_eq!(
            uuid0_earnings.len(),
            2,
            "uuid(0) should earn both Tier 0 and Tier 1 on uuid(6)"
        );

        // uuid(1) is the nearest split-out ancestor but fails every tier's
        // min_split_out_groups gate (count 1 < 2). It must not appear in the
        // override earnings for source uuid(6).
        let uuid1_overrides = result
            .iter()
            .any(|e| e.earner_id == uuid(1) && e.source_id == uuid(6));
        assert!(
            !uuid1_overrides,
            "uuid(1) fails the gate and must not earn any override on uuid(6)"
        );
    }

    #[test]
    fn multi_tier_six_tier_reference() {
        // CLAUDE.md reference-data mandate: a known-good hand-verified
        // scenario for the full six-tier ladder. Exercises the multi-tier
        // override walk against Oriflame's published rates.
        //
        // Chain: uuid(0) (root) -> uuid(1) -> ... -> uuid(6).
        // Every node has rank "director" == threshold_rank, so all seven
        // are breakaways. PV is 0 for uuid(0)..uuid(5) and 10_000 for
        // uuid(6). Eligibility is permissive. Multiplier is 1.0.
        //
        // First-Line Split-Outs: each of uuid(0)..uuid(5) owns the next
        // breakaway in the chain (count 1). uuid(6) owns none (count 0).
        // All six split-out ancestors of uuid(6) meet min_split_out_groups=1.
        //
        // Group volumes: uuid(6) is its own leader and accumulates
        // PV 10_000. uuid(0)..uuid(5) have group_vol 0 and are skipped.
        // `volume = vec![]` skips Walk 1, so the only earnings are the
        // six tier earnings on source uuid(6).
        //
        // For source uuid(6), split-out ancestors are uuid(5) (gen 1)
        // through uuid(0) (gen 6). Each tier pays its nearest ancestor at
        // or below its depth floor:
        //   Tier 0 (depth_floor 1): uuid(5) earns 0.05 * 10000 = 500.0
        //   Tier 1 (depth_floor 2): uuid(4) earns 0.02 * 10000 = 200.0
        //   Tier 2 (depth_floor 3): uuid(3) earns 0.01 * 10000 = 100.0
        //   Tier 3 (depth_floor 4): uuid(2) earns 0.005 * 10000 = 50.0
        //   Tier 4 (depth_floor 5): uuid(1) earns 0.0025 * 10000 = 25.0
        //   Tier 5 (depth_floor 6): uuid(0) earns 0.00125 * 10000 = 12.5
        let tree = build_chain(7);
        let structure = test_multi_tier_structure(vec![
            BreakawayTier {
                min_split_out_groups: 1,
                rate: d!(0.05),
            },
            BreakawayTier {
                min_split_out_groups: 1,
                rate: d!(0.02),
            },
            BreakawayTier {
                min_split_out_groups: 1,
                rate: d!(0.01),
            },
            BreakawayTier {
                min_split_out_groups: 1,
                rate: d!(0.005),
            },
            BreakawayTier {
                min_split_out_groups: 1,
                rate: d!(0.0025),
            },
            BreakawayTier {
                min_split_out_groups: 1,
                rate: d!(0.00125),
            },
        ]);
        // Permissive eligibility so uuid(0)..uuid(5) with PV 0 still earn.
        let eligibility = CommissionEligibility {
            minimum_pv: d!(0.0),
            require_order_in_period: false,
            eligible_statuses: vec![],
            active_leg_tiers: vec![],
        };
        let plan = build_test_stairstep_plan(eligibility, structure.clone());

        let mut snapshots = HashMap::new();
        for i in 0..=5 {
            snapshots.insert(uuid(i), snapshot_with_rank("director", d!(0.0)));
        }
        snapshots.insert(uuid(6), snapshot_with_rank("director", d!(10_000.0)));

        // `volume = vec![]` so only Walk 2 runs.
        let volume: Vec<VolumeSource> = vec![];

        let result = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;

        // Exactly six earnings, all on source uuid(6), one per tier.
        assert_eq!(
            result.len(),
            6,
            "expected exactly 6 override earnings, got {result:?}"
        );
        assert!(
            result.iter().all(|e| e.source_id == uuid(6)),
            "all earnings should be on uuid(6): {result:?}"
        );

        // Hand-verified expected (earner_id, level, rate, dollar_amount)
        // for each tier of the Oriflame ladder.
        let expected = [
            (uuid(5), 1u8, d!(0.05), d!(500.0)),
            (uuid(4), 2u8, d!(0.02), d!(200.0)),
            (uuid(3), 3u8, d!(0.01), d!(100.0)),
            (uuid(2), 4u8, d!(0.005), d!(50.0)),
            (uuid(1), 5u8, d!(0.0025), d!(25.0)),
            (uuid(0), 6u8, d!(0.00125), d!(12.5)),
        ];

        for (earner, level, rate, dollar_amount) in expected {
            let earning = result
                .iter()
                .find(|e| e.earner_id == earner && e.level == level)
                .unwrap_or_else(|| {
                    panic!("expected earning for earner {earner:?} at level {level}")
                });
            assert_eq!(
                earning.rate.expect("earning has a rate"),
                rate,
                "rate mismatch for {earner:?}: {earning:?}",
            );
            assert_d!(
                earning.cv_amount,
                10_000.0,
                "cv_amount mismatch for {earner:?}: {earning:?}",
            );
            assert_eq!(
                earning.dollar_amount, dollar_amount,
                "dollar_amount mismatch for {earner:?}: {earning:?}",
            );
        }
    }

    // ---- qualifies_for_tier ----

    /// Helper: build a minimal PrepResult covering only the fields
    /// qualifies_for_tier inspects (eligibility, first_line_split_outs).
    fn qualifies_prep(earner: Uuid, eligible: bool, first_line_count: u32) -> PrepResult {
        let mut eligibility = HashMap::new();
        eligibility.insert(
            earner,
            walk::EligibilityResult {
                eligible,
                max_earning_depth: None,
            },
        );
        let mut first_line_split_outs = HashMap::new();
        first_line_split_outs.insert(earner, first_line_count);
        PrepResult {
            eligibility,
            breakaways: HashSet::new(),
            group_volumes: HashMap::new(),
            group_leaders: HashMap::new(),
            first_line_split_outs,
        }
    }

    // Use the project's deterministic uuid helper (aliased as `uuid` at
    // mod-tests scope from `crate::commission::test_helpers::uuid_from_index`).
    // The raw `uuid` crate is shadowed inside this module; do not call
    // `uuid::Uuid::new_v4()` here.

    #[test]
    fn qualifies_for_tier_positive_case() {
        let earner = uuid(1);
        let entry = GenerationEntry {
            earner_id: earner,
            generation: 2,
        };
        let tier = BreakawayTier {
            min_split_out_groups: 1,
            rate: d!(0.05),
        };
        let prep = qualifies_prep(earner, true, 1);
        assert!(qualifies_for_tier(&entry, 2, &tier, &prep));
    }

    #[test]
    fn qualifies_for_tier_rejects_below_depth_floor() {
        let earner = uuid(1);
        // generation 1 is below depth_floor 2 (closer to the source); reject.
        let entry = GenerationEntry {
            earner_id: earner,
            generation: 1,
        };
        let tier = BreakawayTier {
            min_split_out_groups: 1,
            rate: d!(0.05),
        };
        let prep = qualifies_prep(earner, true, 1);
        assert!(!qualifies_for_tier(&entry, 2, &tier, &prep));
    }

    #[test]
    fn qualifies_for_tier_rejects_ineligible_earner() {
        let earner = uuid(1);
        let entry = GenerationEntry {
            earner_id: earner,
            generation: 2,
        };
        let tier = BreakawayTier {
            min_split_out_groups: 1,
            rate: d!(0.05),
        };
        let prep = qualifies_prep(earner, false, 1);
        assert!(!qualifies_for_tier(&entry, 2, &tier, &prep));
    }

    #[test]
    fn qualifies_for_tier_rejects_below_min_split_out_groups() {
        let earner = uuid(1);
        let entry = GenerationEntry {
            earner_id: earner,
            generation: 2,
        };
        let tier = BreakawayTier {
            min_split_out_groups: 2,
            rate: d!(0.05),
        };
        // First-line split-out count is 1, below the gate of 2; reject.
        let prep = qualifies_prep(earner, true, 1);
        assert!(!qualifies_for_tier(&entry, 2, &tier, &prep));
    }

    #[test]
    fn qualifies_for_tier_rejects_earner_absent_from_prep_maps() {
        // Pins the implementation choice: a lookup miss in either
        // `eligibility` or `first_line_split_outs` is treated as ineligible
        // / zero, not panic. Earner has no entry in either map.
        let known = uuid(1);
        let unknown = uuid(2);
        let entry = GenerationEntry {
            earner_id: unknown,
            generation: 2,
        };
        let tier = BreakawayTier {
            min_split_out_groups: 1,
            rate: d!(0.05),
        };
        let prep = qualifies_prep(known, true, 5);
        assert!(!qualifies_for_tier(&entry, 2, &tier, &prep));
    }

    /// Builds Walk 2's prep state directly, without the prep phase.
    fn handmade_prep(breakaway: Uuid, group_volume: Dec, eligible: &[Uuid]) -> PrepResult {
        PrepResult {
            eligibility: eligible
                .iter()
                .map(|id| {
                    (
                        *id,
                        walk::EligibilityResult {
                            eligible: true,
                            max_earning_depth: None,
                        },
                    )
                })
                .collect(),
            breakaways: HashSet::from([breakaway]),
            group_volumes: HashMap::from([(breakaway, group_volume)]),
            group_leaders: HashMap::new(),
            first_line_split_outs: HashMap::new(),
        }
    }

    #[test]
    fn walk_two_refuses_a_breakaway_with_no_snapshot() {
        let tree = build_chain(2);
        let structure = test_stairstep_structure();
        let snapshots =
            HashMap::from([(uuid(0), snapshot_with_rank("senior_director", d!(150.0)))]);
        let prep = handmade_prep(uuid(1), d!(900.0), &[uuid(0)]);

        assert_eq!(
            walk_overrides(
                &tree,
                &structure,
                &snapshots,
                &prep,
                &test_rank_ordinals(),
                d!(1.0)
            ),
            Err(CalculationError::DistributorNotInSnapshot(uuid(1)))
        );
    }

    #[test]
    fn walk_two_refuses_an_eligible_ancestor_with_no_snapshot() {
        let tree = build_chain(2);
        let structure = test_stairstep_structure();
        let snapshots = HashMap::from([(uuid(1), snapshot_with_rank("director", d!(200.0)))]);
        let prep = handmade_prep(uuid(1), d!(900.0), &[uuid(0)]);

        assert_eq!(
            walk_overrides(
                &tree,
                &structure,
                &snapshots,
                &prep,
                &test_rank_ordinals(),
                d!(1.0)
            ),
            Err(CalculationError::UplineNotInSnapshot(uuid(0)))
        );
    }

    #[test]
    fn currency_min_override_equal_to_a_pool_above_eight_billion_pays() {
        // HEU-717: 12_098_554_891 * 0.71 is 8_589_973_972.61 exactly.
        let tree = build_chain(3);
        let mut structure = test_stairstep_structure();
        structure.level_commission.broad_commission_percent = d!(0.71);
        set_min_override(
            &mut structure,
            MinOverride::Currency {
                value: d!(8_589_973_972.61),
            },
        );
        let plan = build_test_stairstep_plan(default_eligibility(), structure.clone());

        let mut snapshots = HashMap::new();
        snapshots.insert(uuid(0), snapshot_with_rank("director", d!(6_049_277_445.5)));
        snapshots.insert(uuid(1), snapshot_with_rank("director", d!(6_049_277_445.5)));
        snapshots.insert(
            uuid(2),
            snapshot_with_rank("associate", d!(6_049_277_445.5)),
        );
        let volume = vec![VolumeSource {
            source_id: uuid(2),
            cv_amount: d!(100),
        }];

        let result = calculate_stairstep(
            &tree,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;

        let earned = result
            .iter()
            .find(|e| e.earner_id == uuid(0) && e.source_id == uuid(1))
            .expect("a floor equal to the pool pays at any magnitude inside the envelope");
        assert_eq!(earned.rate, None);
        assert_d!(earned.dollar_amount, 8_589_973_972.61);
    }
}
