//! Shared level-commission walk logic.
//!
//! Extracts the common prep phase and walk loop used by the unilevel,
//! matrix, stairstep (Walk 1), generation, and streamline commission
//! calculators. Each calculator remains a standalone public function
//! that delegates to these shared internals.
//!
//! Binary uses pairing mechanics, not level-based walks.

use std::collections::{BTreeMap, HashMap, HashSet};
use uuid::Uuid;

use crate::config::CompensationPlan;
use crate::config::PassUpConfig;
use crate::config::commission::{CompressionConfig, CompressionMode};
use crate::config::eligibility::{ActiveLegTier, CommissionEligibility};
use crate::decimal::{AuthoredDec, Dec};
use crate::tree::navigator::TreeNavigator;
use crate::tree::node::Node;

use super::is_eligible;
use super::types::{
    CalculationError, CommissionEarning, DistributorSnapshot, StepOutcome, VolumeSource, Walk,
    WalkKind, WalkStep, WalkStop,
};
use super::walk_collector::WalkCollector;

// ---------------------------------------------------------------------------
// Types
// ---------------------------------------------------------------------------

/// Cached eligibility result for a single distributor.
///
/// Built during the prep phase and consumed by the walk phase via
/// O(1) HashMap lookups.
pub(crate) struct EligibilityResult {
    pub eligible: bool,
    /// Per-distributor earning depth limit from active leg tiers.
    /// None means no tier restriction (use config max_depth).
    pub max_earning_depth: Option<u8>,
}

/// Precomputed pass-up skip sets for the walk loop.
///
/// For each distributor with sponsored recruits, maps their user_id
/// to the set of volume source IDs that should cause this distributor
/// to be skipped during the walk.
pub(crate) struct PassUpContext {
    pub skip_sets: HashMap<Uuid, HashSet<Uuid>>,
}

/// Configuration for a level-based commission walk.
///
/// Built once per calculation from the structure config. Bundles
/// parameters that are identical across unilevel, matrix, and
/// stairstep Walk 1. The caller computes any plan-specific values
/// (e.g., matrix height ceiling) before constructing this struct.
pub(crate) struct LevelWalkConfig<'a> {
    /// Realistic max_depth values are 1-20, and a 255-level commission plan
    /// does not exist, but the full u8 range is valid config and the schema
    /// publishes it. The walk counts levels in u16 so the break below fires
    /// even at max_depth 255, where a u8 counter would saturate and never
    /// exceed it. The engine does not rely on the Go pipeline having run
    /// (HEU-517), so the counter, not upstream validation, is what makes
    /// this safe.
    pub max_depth: u8,
    pub broad_pct: Dec,
    pub multiplier: Dec,
    pub compression: Option<&'a CompressionConfig>,
    pub threshold_ordinal: Option<u16>,
    pub rank_ordinals: &'a HashMap<&'a str, u16>,
    pub rate_table: &'a BTreeMap<String, BTreeMap<u8, AuthoredDec>>,
    /// Optional pass-up skip sets. When present, distributors are
    /// skipped (without consuming a level) for volume sources in
    /// their skip set.
    pub pass_up: Option<&'a PassUpContext>,
    /// Per-level minimum rank thresholds for dynamic compression.
    /// When present, overrides the uniform compression check.
    /// Index = level-1 (0-based), value = minimum rank ordinal.
    /// Used by streamline. None for all other calculators.
    pub dynamic_thresholds: Option<&'a [u16]>,
    /// A node the walk records as forfeited instead of paying.
    pub withheld_earner: Option<Uuid>,
}

// ---------------------------------------------------------------------------
// Prep utilities (tree-agnostic)
// ---------------------------------------------------------------------------

/// Build rank name -> ordinal map from the plan's rank definitions.
///
/// The keys are exactly the plan's rank names, so every lookup of a
/// validated snapshot rank hits.
pub(crate) fn build_rank_ordinals(plan: &CompensationPlan) -> HashMap<&str, u16> {
    plan.ranks
        .iter()
        .map(|r| (r.name.as_str(), r.ordinal))
        .collect()
}

/// Reject a snapshot rank that is not a rank in the plan's ladder.
///
/// On `Ok`, every rank in `snapshots` names a rank in `plan.ranks`. The empty
/// string names none, so it is rejected like any other undefined rank.
pub(crate) fn validate_snapshot_ranks(
    plan: &CompensationPlan,
    snapshots: &HashMap<Uuid, DistributorSnapshot>,
) -> Result<(), CalculationError> {
    let known: HashSet<&str> = plan.ranks.iter().map(|r| r.name.as_str()).collect();
    let offender = snapshots
        .iter()
        .filter(|(_, s)| !known.contains(s.rank.as_str()))
        .min_by_key(|(id, _)| **id);
    match offender {
        Some((user_id, s)) => Err(CalculationError::UnknownSnapshotRank(
            *user_id,
            s.rank.clone(),
        )),
        None => Ok(()),
    }
}

/// The lowest user ID whose personal volume is negative, with that volume.
pub(crate) fn lowest_negative_volume(
    volumes: impl IntoIterator<Item = (Uuid, AuthoredDec)>,
) -> Option<(Uuid, AuthoredDec)> {
    volumes
        .into_iter()
        .filter(|(_, volume)| volume.is_negative())
        .min_by_key(|(id, _)| *id)
}

/// The lowest required user ID that `entries` has no entry for.
pub(crate) fn lowest_missing<V>(
    required: impl IntoIterator<Item = Uuid>,
    entries: &HashMap<Uuid, V>,
) -> Option<Uuid> {
    required
        .into_iter()
        .filter(|id| !entries.contains_key(id))
        .min()
}

/// Reject a snapshot whose personal volume is negative.
///
/// On `Err`, the user ID is the lowest among the offending snapshots.
pub(crate) fn validate_snapshot_volumes(
    snapshots: &HashMap<Uuid, DistributorSnapshot>,
) -> Result<(), CalculationError> {
    let volumes = snapshots.iter().map(|(id, s)| (*id, s.personal_volume));
    match lowest_negative_volume(volumes) {
        Some((user_id, volume)) => Err(CalculationError::InvalidPersonalVolume(user_id, volume)),
        None => Ok(()),
    }
}

/// Reject a required user ID that has no snapshot.
///
/// On `Err`, the user ID is the lowest among the missing ones.
pub(crate) fn validate_snapshot_coverage(
    required: impl IntoIterator<Item = Uuid>,
    snapshots: &HashMap<Uuid, DistributorSnapshot>,
) -> Result<(), CalculationError> {
    match lowest_missing(required, snapshots) {
        Some(user_id) => Err(CalculationError::DistributorNotInSnapshot(user_id)),
        None => Ok(()),
    }
}

/// Run the snapshot checks in a fixed order.
pub(crate) fn validate_snapshots(
    plan: &CompensationPlan,
    snapshots: &HashMap<Uuid, DistributorSnapshot>,
    required: impl IntoIterator<Item = Uuid>,
) -> Result<(), CalculationError> {
    // Rank first, so an unknown rank surfaces ahead of a bad volume.
    validate_snapshot_ranks(plan, snapshots)?;
    validate_snapshot_volumes(snapshots)?;
    validate_snapshot_coverage(required, snapshots)
}

/// Resolve the SkipBelowRank threshold ordinal from compression config.
///
/// Returns `Some(ordinal)` when compression is configured with
/// SkipBelowRank mode and the threshold rank exists in the plan.
/// Returns `None` otherwise (with warnings for misconfiguration).
pub(crate) fn resolve_threshold_ordinal(
    compression: Option<&CompressionConfig>,
    rank_ordinals: &HashMap<&str, u16>,
) -> Option<u16> {
    compression.and_then(|c| {
        if matches!(c.mode, CompressionMode::SkipBelowRank) {
            match &c.rank_threshold {
                None => {
                    tracing::warn!(
                        "SkipBelowRank compression enabled but rank_threshold is not set; compression will have no effect"
                    );
                    None
                }
                Some(name) => {
                    let ordinal = rank_ordinals.get(name.as_str()).copied();
                    if ordinal.is_none() {
                        tracing::warn!(
                            rank_threshold = name.as_str(),
                            "SkipBelowRank compression rank_threshold not found in plan ranks; compression will have no effect"
                        );
                    }
                    ordinal
                }
            }
        } else {
            None
        }
    })
}

/// Determine per-distributor max earning depth from active leg tiers.
///
/// Returns `Some(depth)` if a tier limits the distributor, or `None`
/// if no tier restriction applies (use config max_depth as ceiling).
///
/// Tiers must be sorted ascending by `min_active_legs`. The caller
/// (Go validation pipeline) enforces this via business rules requiring
/// a base tier with min_active_legs=0.
pub(crate) fn determine_max_depth(active_leg_count: u16, tiers: &[ActiveLegTier]) -> Option<u8> {
    if tiers.is_empty() {
        return None;
    }

    // Walk in reverse to find the highest qualifying tier.
    for tier in tiers.iter().rev() {
        if active_leg_count >= tier.min_active_legs {
            return if tier.max_commission_depth == 0 {
                None // unlimited
            } else {
                Some(u8::try_from(tier.max_commission_depth).unwrap_or(u8::MAX))
            };
        }
    }

    None // no tier matched, use config max_depth
}

/// Validate that a volume source's CV amount is non-negative.
pub(crate) fn validate_cv(source: &VolumeSource) -> Result<(), CalculationError> {
    if source.cv_amount.is_negative() {
        return Err(CalculationError::InvalidCvAmount(
            source.source_id,
            source.cv_amount,
        ));
    }
    Ok(())
}

/// Validate one volume source against the tree and the period's snapshots,
/// returning its upline so a caller that needs to walk doesn't re-fetch it.
///
/// The three checks run in a fixed order — CV, then tree membership, then
/// snapshot membership — because callers assert on the specific error. A caller
/// that cannot use this function must reproduce that order rather than choose
/// its own.
pub(crate) fn validate_source<'t, T: TreeNavigator>(
    tree: &'t T,
    snapshots: &HashMap<Uuid, DistributorSnapshot>,
    source: &VolumeSource,
) -> Result<Vec<&'t Node>, CalculationError> {
    validate_cv(source)?;

    let upline = tree
        .get_upline(source.source_id, 0)
        .map_err(|_| CalculationError::SourceNotInTree(source.source_id))?;

    if !snapshots.contains_key(&source.source_id) {
        return Err(CalculationError::SourceNotInSnapshot(source.source_id));
    }

    Ok(upline)
}

/// Sort earnings by (earner_id, source_id, level, walk) for deterministic
/// output.
///
/// Without sorting, the order depends on BFS traversal and volume
/// source iteration, both of which can vary across runs. The level
/// tiebreaker ensures deterministic ordering when multiple tiers emit
/// earnings for the same (earner_id, source_id) pair.
///
/// The walk key covers a case level cannot: stairstep runs two walks over
/// the same source, and one ancestor can earn from both at the same level.
/// An unrecorded walk sorts first, since `Option`'s own `Ord` puts `None`
/// before any `Some`.
///
/// Stairstep is why this key exists. It pays one ancestor from two walks for
/// the same source, so `(earner_id, source_id, level)` is not unique there.
/// An earning with no recorded walk sorts before any `Some`.
///
/// The streamline case this comment used to cite is not a tie, and the reason
/// is simpler than the sort keys. `walk_order::assign_indexes` numbers a
/// response's walks by position, so every walk in it holds a distinct index by
/// construction. The sort keys decide which index a walk gets, never whether
/// two walks differ. So two earnings from different walks cannot tie here at
/// all, whatever their kind, stream or rank.
///
/// That leaves two earnings from the same walk. Within one walk the upline is
/// a path visited once, with the level advancing as it goes, so no node earns
/// twice at one level for one source.
///
/// `sort_by` stays stable anyway. Those two paths are the ones this comment
/// walks through, and stairstep Walk 2 is not among them: its earnings all
/// carry `walk: None` and so tie each other on the fourth key, leaving the
/// first three to separate them. The output is a persisted audit record,
/// `sort_unstable_by` would buy nothing measurable at these sizes, and an
/// emitter that did produce a tie would reorder rows silently rather than
/// fail.
pub(crate) fn sort_earnings(earnings: &mut [CommissionEarning]) {
    earnings.sort_by(|a, b| {
        a.earner_id
            .cmp(&b.earner_id)
            .then_with(|| a.source_id.cmp(&b.source_id))
            .then_with(|| a.level.cmp(&b.level))
            .then_with(|| a.walk.cmp(&b.walk))
    });
}

// ---------------------------------------------------------------------------
// Prep functions (generic over TreeNavigator)
// ---------------------------------------------------------------------------

/// Count how many personally sponsored distributors are commission-eligible.
///
/// Active leg tiers are defined in terms of personally sponsored frontline
/// legs, not placement children. In a matrix with spillover, placement
/// parent can differ from sponsor. Uses `get_sponsored` (sponsor edges)
/// per decision 021.
pub(crate) fn count_active_legs<T: TreeNavigator>(
    tree: &T,
    user_id: Uuid,
    snapshots: &HashMap<Uuid, DistributorSnapshot>,
    eligibility: &CommissionEligibility,
) -> u16 {
    let sponsored = match tree.get_sponsored(user_id) {
        Ok(s) => s,
        Err(_) => return 0,
    };

    sponsored
        .iter()
        .filter(|node| {
            snapshots
                .get(&node.user_id)
                .map(|s| is_eligible(s, eligibility))
                .unwrap_or(false)
        })
        .count() as u16
}

/// Evaluate eligibility for all distributors in the snapshot map.
///
/// Builds a cache of eligibility + depth limits used by the walk phase.
/// Runs once before any upline walks begin.
pub(crate) fn evaluate_eligibility<T: TreeNavigator>(
    snapshots: &HashMap<Uuid, DistributorSnapshot>,
    tree: &T,
    eligibility: &CommissionEligibility,
) -> HashMap<Uuid, EligibilityResult> {
    evaluate_eligibility_with(snapshots, eligibility, |user_id| {
        count_active_legs(tree, user_id, snapshots, eligibility)
    })
}

/// Evaluate eligibility for all distributors in the snapshot map, taking each
/// one's active-leg count from `active_legs`.
pub(crate) fn evaluate_eligibility_with(
    snapshots: &HashMap<Uuid, DistributorSnapshot>,
    eligibility: &CommissionEligibility,
    active_legs: impl Fn(Uuid) -> u16,
) -> HashMap<Uuid, EligibilityResult> {
    let mut results = HashMap::with_capacity(snapshots.len());

    for (user_id, snapshot) in snapshots {
        let eligible = is_eligible(snapshot, eligibility);

        let active_leg_count = if eligible && !eligibility.active_leg_tiers.is_empty() {
            active_legs(*user_id)
        } else {
            0
        };

        let max_earning_depth =
            determine_max_depth(active_leg_count, &eligibility.active_leg_tiers);

        results.insert(
            *user_id,
            EligibilityResult {
                eligible,
                max_earning_depth,
            },
        );
    }

    results
}

/// Build pass-up context by computing skip sets for each distributor.
///
/// For each participant, determines their first N sponsored recruits
/// (ordered by enrolled_at with UUID tiebreak) and builds a set of
/// source IDs that should cause this distributor to be skipped in the walk.
///
/// With includes_commissions = false, only direct recruit IDs are in the set.
/// With includes_commissions = true, the full subtree of each passed-up
/// recruit is included.
pub(crate) fn build_pass_up_context<T: TreeNavigator>(
    tree: &T,
    pass_up: &PassUpConfig,
    participant_ids: &[Uuid],
) -> PassUpContext {
    let mut skip_sets = HashMap::new();

    for &user_id in participant_ids {
        let mut sponsored = match tree.get_sponsored(user_id) {
            Ok(nodes) => nodes,
            Err(_) => continue,
        };

        if sponsored.is_empty() {
            continue;
        }

        // Sort by enrolled_at, tiebreak by UUID for determinism.
        sponsored.sort_by(|a, b| {
            a.enrolled_at
                .cmp(&b.enrolled_at)
                .then_with(|| a.user_id.cmp(&b.user_id))
        });

        let count = usize::from(pass_up.count).min(sponsored.len());
        let passed_up_recruits = &sponsored[..count];

        let mut skip_set = HashSet::new();

        for recruit in passed_up_recruits {
            skip_set.insert(recruit.user_id);

            if pass_up.includes_commissions {
                if let Ok(descendants) = tree.get_downline(recruit.user_id, 0) {
                    for desc in descendants {
                        skip_set.insert(desc.user_id);
                    }
                }
            }
        }

        if !skip_set.is_empty() {
            skip_sets.insert(user_id, skip_set);
        }
    }

    PassUpContext { skip_sets }
}

// ---------------------------------------------------------------------------
// Walk function
// ---------------------------------------------------------------------------

/// Log a warning if broad_commission_percent is outside [0.0, 1.0].
///
/// Called once during config construction. The debug_assert catches
/// this in development; the tracing::warn surfaces it in production.
pub(crate) fn validate_broad_pct(broad_pct: Dec) {
    let in_range = !broad_pct.is_negative() && broad_pct <= Dec::ONE;
    debug_assert!(
        in_range,
        "broad_commission_percent out of range: {}",
        broad_pct
    );
    if !in_range {
        tracing::warn!(
            broad_percent = %broad_pct,
            "broad_commission_percent outside [0.0, 1.0]; commissions may be overstated"
        );
    }
}

/// Walk the upline from each volume source, producing level commission
/// earnings and a record of each traversal.
///
/// This is the shared walk loop used by unilevel, matrix, generation's
/// optional level commissions, streamline, and stairstep (Walk 1). Each
/// calculator builds a `LevelWalkConfig` with its own parameters and
/// delegates to this function.
///
/// **Appends one `Walk` per volume source to the caller's collector.** The
/// collector is caller-owned so one calculator can accumulate walks across
/// several calls: stairstep calls once per source, streamline once per
/// stream. Each walk's `index` is a collector id, not its final index; see
/// `Walk::index`.
///
/// The `should_stop` callback is checked for each upline node, after the
/// `max_depth` break and before every other decision. That ordering is
/// wire-visible: a node where both would fire reports `MaxDepthReached`,
/// which `WalkStop` records as normative. Unilevel, matrix, generation and
/// streamline pass `|_| false`. Stairstep passes a closure that checks
/// breakaway set membership.
///
/// Returns earnings unsorted. Sorting happens in `walk_order::assemble`,
/// after collector ids are remapped to final walk indexes.
pub(crate) fn walk_level_commissions<T: TreeNavigator>(
    tree: &T,
    config: &LevelWalkConfig,
    eligibility_cache: &HashMap<Uuid, EligibilityResult>,
    snapshots: &HashMap<Uuid, DistributorSnapshot>,
    volume: &[VolumeSource],
    // Takes Uuid, not &Node. The closure only needs the ID for set
    // membership checks (e.g., breakaway detection). Passing Uuid
    // keeps captures simple — just &HashSet<Uuid>. If a future use
    // case needs node data in the stop decision, widen then.
    should_stop: impl Fn(Uuid) -> bool,
    // Collector, per the plan's Architectural Decision 1. Walks are pushed
    // carrying a collector id in `index`; `walk_order::assign_indexes`
    // replaces it with the real index once every walk in the response exists.
    walks: &mut WalkCollector,
) -> Result<Vec<CommissionEarning>, CalculationError> {
    let mut all_earnings = Vec::new();

    for source in volume {
        let upline = validate_source(tree, snapshots, source)?;

        // Unique because the id is read immediately before exactly one push,
        // with nothing else writing to `walks` in between. A future emitter
        // sharing this collector must preserve that.
        debug_assert!(
            walks.len() <= u32::MAX as usize,
            "walk collector exceeded u32 before narrowing"
        );
        let collector_id = walks.len() as u32;
        let mut steps: Vec<WalkStep> = Vec::new();
        let mut stop = WalkStop::RootReached;
        let mut stopped_at: Option<Uuid> = None;

        let mut level: u16 = 1;

        for node in &upline {
            if level > u16::from(config.max_depth) {
                stop = WalkStop::MaxDepthReached;
                stopped_at = Some(node.user_id);
                break;
            }

            // Past the break, level fits in u8 by construction:
            // level <= max_depth <= u8::MAX. This is the only narrowing
            // point, and it is below the break on purpose. The break is the
            // whole guarantee, so assert it rather than only documenting it:
            // a future edit that moves the break or increments level above
            // this line would otherwise truncate silently and emit earnings
            // at wrong levels. A bare debug_assert is the convention for a
            // by-construction invariant on a hot path (tree/arena.rs:44, :54,
            // :77). The debug_assert + tracing::warn pairing used by
            // validate_broad_pct below is for caller-supplied values, where
            // the warn branch is actually reachable in release.
            //
            // The saturating_add(1) increments below are likewise safe only
            // because max_depth is u8, which caps level at 256. On a u16
            // max_depth they would resaturate at u16::MAX and reintroduce
            // exactly the bug this counter widening fixed.
            debug_assert!(
                level <= u16::from(u8::MAX),
                "level {level} exceeds u8 before narrowing"
            );
            let level_u8 = level as u8;

            if should_stop(node.user_id) {
                stop = WalkStop::BoundaryReached;
                stopped_at = Some(node.user_id);
                break;
            }

            // Pass-up check: structural skip based on tree relationships,
            // independent of snapshot presence. Skip without consuming a
            // level, same as compression.
            if let Some(ctx) = config.pass_up {
                if ctx
                    .skip_sets
                    .get(&node.user_id)
                    .is_some_and(|set| set.contains(&source.source_id))
                {
                    continue;
                }
            }

            let snapshot = snapshots
                .get(&node.user_id)
                .ok_or(CalculationError::UplineNotInSnapshot(node.user_id))?;

            let elig = eligibility_cache.get(&node.user_id);
            let node_eligible = elig.is_some_and(|e| e.eligible);

            // Dynamic compression check (streamline).
            // When dynamic thresholds are configured, each level has its own
            // minimum rank ordinal. Replaces the standard compression check.
            if let Some(thresholds) = config.dynamic_thresholds {
                let threshold_idx = level.saturating_sub(1) as usize;
                if threshold_idx < thresholds.len() {
                    let min_ordinal = thresholds[threshold_idx];
                    if min_ordinal > 0 {
                        let dist_ordinal = config
                            .rank_ordinals
                            .get(snapshot.rank.as_str())
                            .copied()
                            .unwrap_or(0);
                        if dist_ordinal < min_ordinal {
                            continue; // skip without consuming level
                        }
                    }
                }
            } else {
                // Standard compression check (unilevel, matrix, stairstep).
                let should_compress = match config.compression.filter(|c| c.enabled) {
                    Some(compress) => match compress.mode {
                        CompressionMode::SkipInactive => !node_eligible,
                        CompressionMode::SkipBelowRank => {
                            let dist_ordinal = config
                                .rank_ordinals
                                .get(snapshot.rank.as_str())
                                .copied()
                                .unwrap_or(0);
                            config
                                .threshold_ordinal
                                .map(|t| dist_ordinal < t)
                                .unwrap_or(false)
                        }
                    },
                    None => false,
                };

                if should_compress {
                    continue; // skip without consuming level
                }
            }

            if config.withheld_earner == Some(node.user_id) {
                walks.push_step(
                    &mut steps,
                    WalkStep {
                        node_id: node.user_id,
                        outcome: StepOutcome::Forfeited,
                        consumed: true,
                        earner_rank: Some(snapshot.rank.clone()),
                    },
                )?;
                level = level.saturating_add(1);
                continue;
            }

            // Not compressed. Check if eligible.
            if !node_eligible {
                walks.push_step(
                    &mut steps,
                    WalkStep {
                        node_id: node.user_id,
                        outcome: StepOutcome::Forfeited,
                        consumed: true,
                        earner_rank: Some(snapshot.rank.clone()),
                    },
                )?;
                level = level.saturating_add(1); // forfeit level
                continue;
            }

            // Check per-distributor depth limit from active leg tiers
            if let Some(max_personal) = elig.and_then(|e| e.max_earning_depth) {
                if level > u16::from(max_personal) {
                    walks.push_step(
                        &mut steps,
                        WalkStep {
                            node_id: node.user_id,
                            outcome: StepOutcome::Forfeited,
                            consumed: true,
                            earner_rank: Some(snapshot.rank.clone()),
                        },
                    )?;
                    level = level.saturating_add(1);
                    continue;
                }
            }

            // Rate table lookup
            let rate = config
                .rate_table
                .get(&snapshot.rank)
                .and_then(|levels| levels.get(&level_u8))
                .copied()
                .unwrap_or(AuthoredDec::ZERO);

            if rate > AuthoredDec::ZERO {
                walks.push_step(
                    &mut steps,
                    WalkStep {
                        node_id: node.user_id,
                        outcome: StepOutcome::Paid,
                        consumed: true,
                        earner_rank: Some(snapshot.rank.clone()),
                    },
                )?;
                all_earnings.push(CommissionEarning {
                    earner_id: node.user_id,
                    source_id: source.source_id,
                    level: level_u8,
                    rate: Some(rate.dec()),
                    cv_amount: source.cv_amount.dec(),
                    dollar_amount: source
                        .cv_amount
                        .dec()
                        .try_mul(config.broad_pct)?
                        .try_mul(config.multiplier)?
                        .try_mul(rate)?,
                    walk: Some(collector_id),
                });
            } else {
                // Eligible and uncompressed, but the rate table had no entry
                // for this rank at this level, so the lookup above fell back
                // to zero. The level is still consumed by the increment below,
                // so this is a forfeit and not a skip. Omitting this step
                // leaves steps.len() short of the counter for every zero-rate
                // node, which compiles and passes every fixture.
                walks.push_step(
                    &mut steps,
                    WalkStep {
                        node_id: node.user_id,
                        outcome: StepOutcome::Forfeited,
                        consumed: true,
                        earner_rank: Some(snapshot.rank.clone()),
                    },
                )?;
            }

            level = level.saturating_add(1);
        }

        walks.push(Walk {
            index: collector_id,
            source_id: source.source_id,
            kind: WalkKind::Level,
            stream_id: None,
            rank: None,
            steps,
            stop,
            stopped_at,
        })?;
    }

    Ok(all_earnings)
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::commission::test_helpers::uuid_from_index;
    use crate::config::PassUpConfig;
    use crate::config::commission::{CompressionConfig, CompressionMode};
    use crate::config::eligibility::ActiveLegTier;
    use crate::tree::test_helpers::test_uuid;
    use crate::tree::unilevel::UnilevelTree;
    use crate::{assert_d, d};

    // --- build_rank_ordinals ---

    #[test]
    fn build_rank_ordinals_maps_names_to_ordinals() {
        let plan = crate::commission::test_helpers::build_test_plan(
            crate::commission::test_helpers::default_eligibility(),
            crate::config::StructureConfig::Unilevel(crate::config::UnilevelStructureConfig {
                id: crate::test_support::plan_structure_id(1),
                name: "Test".to_string(),
                level_commission: crate::config::commission::LevelCommissionConfig {
                    broad_commission_percent: d!(0.40),
                    volume_to_dollar_multiplier: None,
                    max_depth: 5,
                    rate_table: std::collections::BTreeMap::new(),
                },
                compression: None,
                pass_up: None,
            }),
            "Test",
        );

        let ordinals = build_rank_ordinals(&plan);
        assert_eq!(ordinals.get("associate"), Some(&1));
    }

    // --- validate_snapshot_ranks ---

    fn test_plan_with_ranks(ranks: &[(&str, u16)]) -> CompensationPlan {
        let mut plan = crate::commission::test_helpers::build_test_plan(
            crate::commission::test_helpers::default_eligibility(),
            crate::config::StructureConfig::Unilevel(crate::config::UnilevelStructureConfig {
                id: crate::test_support::plan_structure_id(1),
                name: "Test".to_string(),
                level_commission: crate::config::commission::LevelCommissionConfig {
                    broad_commission_percent: d!(0.40),
                    volume_to_dollar_multiplier: None,
                    max_depth: 5,
                    rate_table: std::collections::BTreeMap::new(),
                },
                compression: None,
                pass_up: None,
            }),
            "Test",
        );
        plan.ranks = ranks
            .iter()
            .map(|(name, ordinal)| {
                crate::commission::test_helpers::make_rank(name, *ordinal, vec![])
            })
            .collect();
        plan
    }

    #[test]
    fn validate_snapshot_ranks_accepts_a_rank_in_the_ladder() {
        let plan = test_plan_with_ranks(&[("associate", 1)]);
        let mut snapshots = HashMap::new();
        snapshots.insert(test_uuid(1), snapshot_with_rank("associate"));

        assert!(validate_snapshot_ranks(&plan, &snapshots).is_ok());
    }

    #[test]
    fn validate_snapshot_ranks_rejects_an_empty_rank() {
        let plan = test_plan_with_ranks(&[("associate", 1)]);
        let mut snapshots = HashMap::new();
        snapshots.insert(test_uuid(1), snapshot_with_rank(""));

        assert_eq!(
            validate_snapshot_ranks(&plan, &snapshots),
            Err(CalculationError::UnknownSnapshotRank(
                test_uuid(1),
                String::new()
            ))
        );
    }

    #[test]
    fn validate_snapshot_ranks_names_the_lowest_user_id_when_one_offender_is_empty() {
        // HashMap iteration order varies per run, so without a deterministic
        // tie-break this would name a different user on different runs.
        //
        // The map is rebuilt inside the loop on purpose. Reusing one map
        // would repeat a single iteration order rather than sample several.
        let plan = test_plan_with_ranks(&[("associate", 1)]);

        for _ in 0..32 {
            let mut snapshots = HashMap::new();
            snapshots.insert(test_uuid(3), snapshot_with_rank("diamond"));
            snapshots.insert(test_uuid(1), snapshot_with_rank(""));
            snapshots.insert(test_uuid(2), snapshot_with_rank("associate"));

            assert_eq!(
                validate_snapshot_ranks(&plan, &snapshots),
                Err(CalculationError::UnknownSnapshotRank(
                    test_uuid(1),
                    String::new()
                ))
            );
        }
    }

    #[test]
    fn validate_snapshot_ranks_rejects_a_rank_not_in_the_ladder() {
        let plan = test_plan_with_ranks(&[("associate", 1)]);
        let mut snapshots = HashMap::new();
        snapshots.insert(test_uuid(1), snapshot_with_rank("diamond"));

        assert_eq!(
            validate_snapshot_ranks(&plan, &snapshots),
            Err(CalculationError::UnknownSnapshotRank(
                test_uuid(1),
                "diamond".to_string()
            ))
        );
    }

    #[test]
    fn validate_snapshot_ranks_reports_the_lowest_offending_user_id() {
        // HashMap iteration order varies per run, so without min_by_key this
        // test names a different user on different runs of the same input.
        let plan = test_plan_with_ranks(&[("associate", 1)]);
        let mut snapshots = HashMap::new();
        snapshots.insert(test_uuid(3), snapshot_with_rank("diamond"));
        snapshots.insert(test_uuid(1), snapshot_with_rank("platinum"));
        snapshots.insert(test_uuid(2), snapshot_with_rank("associate"));

        assert_eq!(
            validate_snapshot_ranks(&plan, &snapshots),
            Err(CalculationError::UnknownSnapshotRank(
                test_uuid(1),
                "platinum".to_string()
            ))
        );
    }

    #[test]
    fn validate_snapshot_ranks_accepts_an_empty_map() {
        let plan = test_plan_with_ranks(&[("associate", 1)]);
        let snapshots = HashMap::new();

        assert!(validate_snapshot_ranks(&plan, &snapshots).is_ok());
    }

    // --- validate_snapshot_volumes ---

    fn snapshot_with_pv(pv: AuthoredDec) -> DistributorSnapshot {
        DistributorSnapshot {
            personal_volume: pv,
            ..snapshot_with_rank("associate")
        }
    }

    fn assert_rejects_volume(pv: AuthoredDec) {
        let mut snapshots = HashMap::new();
        snapshots.insert(test_uuid(1), snapshot_with_pv(pv));

        let err = validate_snapshot_volumes(&snapshots).unwrap_err();
        assert!(
            matches!(
                err,
                CalculationError::InvalidPersonalVolume(id, observed)
                    if id == test_uuid(1) && observed == pv
            ),
            "got {err:?}"
        );
    }

    #[test]
    fn validate_snapshot_volumes_rejects_a_negative_value() {
        assert_rejects_volume(d!(-0.5));
    }

    #[test]
    fn validate_snapshot_volumes_accepts_zero_negative_zero_and_positive_values() {
        let mut snapshots = HashMap::new();
        snapshots.insert(test_uuid(1), snapshot_with_pv(d!(0.0)));
        snapshots.insert(test_uuid(2), snapshot_with_pv(d!(-0.0)));
        snapshots.insert(test_uuid(3), snapshot_with_pv(d!(150.0)));

        assert_eq!(validate_snapshot_volumes(&snapshots), Ok(()));
    }

    #[test]
    fn validate_snapshot_volumes_reports_the_lowest_offending_user_id() {
        // Rebuilt inside the loop so each pass samples a fresh HashMap order.
        for _ in 0..32 {
            let mut snapshots = HashMap::new();
            snapshots.insert(test_uuid(3), snapshot_with_pv(d!(-3.0)));
            snapshots.insert(test_uuid(1), snapshot_with_pv(d!(-1.0)));
            snapshots.insert(test_uuid(4), snapshot_with_pv(d!(-4.0)));
            snapshots.insert(test_uuid(2), snapshot_with_pv(d!(150.0)));

            assert_eq!(
                validate_snapshot_volumes(&snapshots),
                Err(CalculationError::InvalidPersonalVolume(
                    test_uuid(1),
                    d!(-1.0)
                ))
            );
        }
    }

    #[test]
    fn validate_snapshot_volumes_accepts_an_empty_map() {
        assert_eq!(validate_snapshot_volumes(&HashMap::new()), Ok(()));
    }

    #[test]
    fn invalid_personal_volume_message_states_the_user_and_the_observed_value() {
        let err = CalculationError::InvalidPersonalVolume(test_uuid(1), d!(-0.5));

        assert_eq!(
            err.to_string(),
            format!(
                "snapshot for {} has personal_volume -0.5; it must not be negative",
                test_uuid(1)
            )
        );
    }

    // --- validate_snapshot_coverage ---

    #[test]
    fn validate_snapshot_coverage_accepts_when_every_required_id_has_a_snapshot() {
        let mut snapshots = HashMap::new();
        snapshots.insert(test_uuid(1), snapshot_with_rank("associate"));
        snapshots.insert(test_uuid(2), snapshot_with_rank("associate"));

        assert_eq!(
            validate_snapshot_coverage([test_uuid(1), test_uuid(2)], &snapshots),
            Ok(())
        );
    }

    #[test]
    fn validate_snapshot_coverage_ignores_a_snapshot_no_id_requires() {
        let mut snapshots = HashMap::new();
        snapshots.insert(test_uuid(1), snapshot_with_rank("associate"));
        snapshots.insert(test_uuid(9), snapshot_with_rank("associate"));

        assert_eq!(
            validate_snapshot_coverage([test_uuid(1)], &snapshots),
            Ok(())
        );
    }

    #[test]
    fn validate_snapshot_coverage_reports_the_lowest_missing_user_id() {
        let mut snapshots = HashMap::new();
        snapshots.insert(test_uuid(2), snapshot_with_rank("associate"));

        // Missing in the order 5, 1, 3: the lowest is neither first nor last.
        assert_eq!(
            validate_snapshot_coverage(
                [test_uuid(5), test_uuid(2), test_uuid(1), test_uuid(3)],
                &snapshots
            ),
            Err(CalculationError::DistributorNotInSnapshot(test_uuid(1)))
        );
    }

    #[test]
    fn validate_snapshot_coverage_accepts_an_empty_requirement() {
        assert_eq!(
            validate_snapshot_coverage(std::iter::empty(), &HashMap::new()),
            Ok(())
        );
    }

    // --- lowest_negative_volume and lowest_missing ---

    #[test]
    fn lowest_negative_volume_names_the_lowest_negative_user() {
        // The lower ID has the smaller negative amount, so picking by volume fails.
        let volumes: [(Uuid, AuthoredDec); 3] = [
            (test_uuid(3), d!(-5)),
            (test_uuid(1), d!(0)),
            (test_uuid(2), d!(-1)),
        ];
        assert_eq!(
            lowest_negative_volume(volumes),
            Some((test_uuid(2), d!(-1)))
        );
    }

    #[test]
    fn lowest_negative_volume_finds_none_when_no_volume_is_negative() {
        let volumes: [(Uuid, AuthoredDec); 1] = [(test_uuid(1), d!(0))];
        assert_eq!(lowest_negative_volume(volumes), None);
    }

    #[test]
    fn lowest_missing_reads_a_map_of_any_value() {
        let counts: HashMap<Uuid, u32> = HashMap::from([(test_uuid(2), 1)]);
        assert_eq!(
            lowest_missing([test_uuid(4), test_uuid(2), test_uuid(3)], &counts),
            Some(test_uuid(3))
        );
        assert_eq!(lowest_missing([test_uuid(2)], &counts), None);
    }

    // --- validate_snapshots ---

    #[test]
    fn validate_snapshots_reports_an_unknown_rank_before_a_bad_volume() {
        // The bad volume sits on the lower user ID, so only the check order
        // can make the rank error win.
        let plan = test_plan_with_ranks(&[("associate", 1)]);
        let mut snapshots = HashMap::new();
        snapshots.insert(test_uuid(1), snapshot_with_pv(d!(-2.0)));
        snapshots.insert(test_uuid(2), snapshot_with_rank("diamond"));

        assert_eq!(
            validate_snapshots(&plan, &snapshots, [test_uuid(1), test_uuid(2)]),
            Err(CalculationError::UnknownSnapshotRank(
                test_uuid(2),
                "diamond".to_string()
            ))
        );
    }

    #[test]
    fn validate_snapshots_rejects_a_bad_volume_when_every_rank_is_known() {
        let plan = test_plan_with_ranks(&[("associate", 1)]);
        let mut snapshots = HashMap::new();
        snapshots.insert(test_uuid(1), snapshot_with_pv(d!(-2.0)));

        assert_eq!(
            validate_snapshots(&plan, &snapshots, [test_uuid(1)]),
            Err(CalculationError::InvalidPersonalVolume(
                test_uuid(1),
                d!(-2.0)
            ))
        );
    }

    #[test]
    fn validate_snapshots_reports_a_bad_volume_before_a_missing_snapshot() {
        // The missing snapshot sits on the lower user ID, so only the check
        // order can make the volume error win.
        let plan = test_plan_with_ranks(&[("associate", 1)]);
        let mut snapshots = HashMap::new();
        snapshots.insert(test_uuid(2), snapshot_with_pv(d!(-2.0)));

        assert_eq!(
            validate_snapshots(&plan, &snapshots, [test_uuid(1), test_uuid(2)]),
            Err(CalculationError::InvalidPersonalVolume(
                test_uuid(2),
                d!(-2.0)
            ))
        );
    }

    #[test]
    fn validate_snapshots_rejects_a_missing_snapshot_when_ranks_and_volumes_pass() {
        let plan = test_plan_with_ranks(&[("associate", 1)]);
        let mut snapshots = HashMap::new();
        snapshots.insert(test_uuid(2), snapshot_with_rank("associate"));

        assert_eq!(
            validate_snapshots(&plan, &snapshots, [test_uuid(1), test_uuid(2)]),
            Err(CalculationError::DistributorNotInSnapshot(test_uuid(1)))
        );
    }

    #[test]
    fn validate_source_rejects_a_source_with_no_snapshot() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 0).unwrap();
        let source = VolumeSource {
            source_id: test_uuid(1),
            cv_amount: d!(100.0),
        };

        assert_eq!(
            validate_source(&tree, &HashMap::new(), &source).unwrap_err(),
            CalculationError::SourceNotInSnapshot(test_uuid(1))
        );
    }

    // --- resolve_threshold_ordinal ---

    #[test]
    fn resolve_threshold_ordinal_none_when_no_compression() {
        let ordinals = HashMap::new();
        assert!(resolve_threshold_ordinal(None, &ordinals).is_none());
    }

    #[test]
    fn resolve_threshold_ordinal_none_for_skip_inactive() {
        let config = CompressionConfig {
            enabled: true,
            mode: CompressionMode::SkipInactive,
            rank_threshold: None,
        };
        let ordinals = HashMap::new();
        assert!(resolve_threshold_ordinal(Some(&config), &ordinals).is_none());
    }

    #[test]
    fn resolve_threshold_ordinal_returns_ordinal_for_skip_below_rank() {
        let config = CompressionConfig {
            enabled: true,
            mode: CompressionMode::SkipBelowRank,
            rank_threshold: Some("silver".to_string()),
        };
        let mut ordinals = HashMap::new();
        ordinals.insert("silver", 2u16);
        assert_eq!(resolve_threshold_ordinal(Some(&config), &ordinals), Some(2));
    }

    #[test]
    fn resolve_threshold_ordinal_none_when_rank_not_found() {
        let config = CompressionConfig {
            enabled: true,
            mode: CompressionMode::SkipBelowRank,
            rank_threshold: Some("gold".to_string()),
        };
        let ordinals = HashMap::new();
        assert!(resolve_threshold_ordinal(Some(&config), &ordinals).is_none());
    }

    #[test]
    fn resolve_threshold_ordinal_none_when_no_rank_threshold_set() {
        let config = CompressionConfig {
            enabled: true,
            mode: CompressionMode::SkipBelowRank,
            rank_threshold: None,
        };
        let ordinals = HashMap::new();
        assert!(resolve_threshold_ordinal(Some(&config), &ordinals).is_none());
    }

    // --- determine_max_depth ---

    #[test]
    fn determine_max_depth_no_tiers() {
        assert_eq!(determine_max_depth(5, &[]), None);
    }

    #[test]
    fn determine_max_depth_matches_highest_qualifying_tier() {
        let tiers = vec![
            ActiveLegTier {
                min_active_legs: 0,
                max_commission_depth: 3,
            },
            ActiveLegTier {
                min_active_legs: 3,
                max_commission_depth: 5,
            },
        ];
        assert_eq!(determine_max_depth(3, &tiers), Some(5));
        assert_eq!(determine_max_depth(2, &tiers), Some(3));
    }

    #[test]
    fn determine_max_depth_zero_means_unlimited() {
        let tiers = vec![ActiveLegTier {
            min_active_legs: 0,
            max_commission_depth: 0,
        }];
        assert_eq!(determine_max_depth(0, &tiers), None);
    }

    // --- validate_cv ---

    #[test]
    fn validate_cv_accepts_positive() {
        let source = VolumeSource {
            source_id: uuid_from_index(1),
            cv_amount: d!(100.0),
        };
        assert!(validate_cv(&source).is_ok());
    }

    #[test]
    fn validate_cv_accepts_zero() {
        let source = VolumeSource {
            source_id: uuid_from_index(1),
            cv_amount: d!(0.0),
        };
        assert!(validate_cv(&source).is_ok());
    }

    #[test]
    fn validate_cv_rejects_negative() {
        let source = VolumeSource {
            source_id: uuid_from_index(1),
            cv_amount: d!(-1.0),
        };
        assert!(validate_cv(&source).is_err());
    }

    // --- sort_earnings ---

    #[test]
    fn sort_earnings_breaks_ties_by_level() {
        let mut earnings = vec![
            CommissionEarning {
                earner_id: uuid_from_index(1),
                source_id: uuid_from_index(2),
                level: 3,
                rate: Some(d!(0.01)),
                cv_amount: d!(100.0),
                dollar_amount: d!(1.0),
                walk: None,
            },
            CommissionEarning {
                earner_id: uuid_from_index(1),
                source_id: uuid_from_index(2),
                level: 1,
                rate: Some(d!(0.05)),
                cv_amount: d!(100.0),
                dollar_amount: d!(5.0),
                walk: None,
            },
        ];
        sort_earnings(&mut earnings);
        assert_eq!(earnings[0].level, 1);
        assert_eq!(earnings[1].level, 3);
    }

    #[test]
    fn sort_earnings_breaks_level_ties_by_walk() {
        // Stairstep pays one ancestor from two walks for the same source, so
        // (earner_id, source_id, level) is not unique. Design 029 is explicit
        // that this is why the walk index exists. Without this tiebreaker the
        // order of two such earnings depends on the input order, and the
        // persisted record inherits that.
        let mut earnings = vec![
            CommissionEarning {
                earner_id: uuid_from_index(1),
                source_id: uuid_from_index(2),
                level: 1,
                rate: Some(d!(0.05)),
                cv_amount: d!(100.0),
                dollar_amount: d!(5.0),
                walk: Some(3),
            },
            CommissionEarning {
                earner_id: uuid_from_index(1),
                source_id: uuid_from_index(2),
                level: 1,
                rate: Some(d!(0.05)),
                cv_amount: d!(100.0),
                dollar_amount: d!(5.0),
                walk: Some(1),
            },
        ];
        sort_earnings(&mut earnings);
        assert_eq!(earnings[0].walk, Some(1));
        assert_eq!(earnings[1].walk, Some(3));
    }

    #[test]
    fn sort_earnings_ranks_level_above_walk() {
        // Every other sort test holds one of the two constant, so the suite
        // passes with these two keys swapped. Both vary here, in opposition:
        // level says the first row sorts last, walk says it sorts first.
        // Level must win.
        let mut earnings = vec![
            CommissionEarning {
                earner_id: uuid_from_index(1),
                source_id: uuid_from_index(2),
                level: 2,
                rate: Some(d!(0.05)),
                cv_amount: d!(100.0),
                dollar_amount: d!(5.0),
                walk: Some(1),
            },
            CommissionEarning {
                earner_id: uuid_from_index(1),
                source_id: uuid_from_index(2),
                level: 1,
                rate: Some(d!(0.05)),
                cv_amount: d!(100.0),
                dollar_amount: d!(5.0),
                walk: Some(5),
            },
        ];
        sort_earnings(&mut earnings);
        assert_eq!(
            (earnings[0].level, earnings[0].walk),
            (1, Some(5)),
            "level must outrank walk"
        );
        assert_eq!((earnings[1].level, earnings[1].walk), (2, Some(1)));
    }

    #[test]
    fn sort_earnings_orders_an_unrecorded_walk_before_a_recorded_one() {
        // Stairstep Walk 2 earnings carry None. They have to land somewhere
        // deterministic rather than wherever the input put them. None sorts
        // first, which is what Option's own Ord gives us; this pins it so a
        // change to that ordering is a deliberate one.
        let mut earnings = vec![
            CommissionEarning {
                earner_id: uuid_from_index(1),
                source_id: uuid_from_index(2),
                level: 1,
                rate: Some(d!(0.05)),
                cv_amount: d!(100.0),
                dollar_amount: d!(5.0),
                walk: Some(0),
            },
            CommissionEarning {
                earner_id: uuid_from_index(1),
                source_id: uuid_from_index(2),
                level: 1,
                rate: Some(d!(0.05)),
                cv_amount: d!(100.0),
                dollar_amount: d!(5.0),
                walk: None,
            },
        ];
        sort_earnings(&mut earnings);
        assert_eq!(earnings[0].walk, None);
        assert_eq!(earnings[1].walk, Some(0));
    }

    #[test]
    fn sort_earnings_by_earner_then_source() {
        let mut earnings = vec![
            CommissionEarning {
                earner_id: uuid_from_index(2),
                source_id: uuid_from_index(1),
                level: 1,
                rate: Some(d!(0.05)),
                cv_amount: d!(100.0),
                dollar_amount: d!(2.0),
                walk: None,
            },
            CommissionEarning {
                earner_id: uuid_from_index(1),
                source_id: uuid_from_index(2),
                level: 1,
                rate: Some(d!(0.05)),
                cv_amount: d!(100.0),
                dollar_amount: d!(2.0),
                walk: None,
            },
            CommissionEarning {
                earner_id: uuid_from_index(1),
                source_id: uuid_from_index(1),
                level: 1,
                rate: Some(d!(0.05)),
                cv_amount: d!(100.0),
                dollar_amount: d!(2.0),
                walk: None,
            },
        ];

        sort_earnings(&mut earnings);

        assert_eq!(earnings[0].earner_id, uuid_from_index(1));
        assert_eq!(earnings[0].source_id, uuid_from_index(1));
        assert_eq!(earnings[1].earner_id, uuid_from_index(1));
        assert_eq!(earnings[1].source_id, uuid_from_index(2));
        assert_eq!(earnings[2].earner_id, uuid_from_index(2));
    }

    // --- count_active_legs ---

    #[test]
    fn count_active_legs_counts_eligible_sponsored() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 0).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 0)
            .unwrap();
        tree.add_node(test_uuid(3), test_uuid(1), test_uuid(1), 0)
            .unwrap();

        let elig = crate::commission::test_helpers::default_eligibility();
        let mut snapshots = HashMap::new();
        snapshots.insert(
            test_uuid(1),
            crate::commission::test_helpers::eligible_snapshot(),
        );
        snapshots.insert(
            test_uuid(2),
            crate::commission::test_helpers::eligible_snapshot(),
        );
        snapshots.insert(
            test_uuid(3),
            DistributorSnapshot {
                personal_volume: d!(0.0), // below min
                ..crate::commission::test_helpers::eligible_snapshot()
            },
        );

        assert_eq!(count_active_legs(&tree, test_uuid(1), &snapshots, &elig), 1);
    }

    #[test]
    fn count_active_legs_user_not_in_tree() {
        let tree = UnilevelTree::new();
        let elig = crate::commission::test_helpers::default_eligibility();
        let snapshots = HashMap::new();
        assert_eq!(
            count_active_legs(&tree, test_uuid(99), &snapshots, &elig),
            0
        );
    }

    // --- evaluate_eligibility ---

    #[test]
    fn evaluate_eligibility_caches_all_distributors() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 0).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 0)
            .unwrap();

        let elig = crate::commission::test_helpers::default_eligibility();
        let mut snapshots = HashMap::new();
        snapshots.insert(
            test_uuid(1),
            crate::commission::test_helpers::eligible_snapshot(),
        );
        snapshots.insert(
            test_uuid(2),
            DistributorSnapshot {
                personal_volume: d!(0.0), // ineligible
                ..crate::commission::test_helpers::eligible_snapshot()
            },
        );

        let cache = evaluate_eligibility(&snapshots, &tree, &elig);

        assert!(cache.get(&test_uuid(1)).unwrap().eligible);
        assert!(!cache.get(&test_uuid(2)).unwrap().eligible);
    }

    // --- Additional tests from code quality review ---

    #[test]
    fn determine_max_depth_no_tier_matches_with_nonempty_tiers() {
        // Tiers exist but active_leg_count is below all thresholds
        let tiers = vec![ActiveLegTier {
            min_active_legs: 5,
            max_commission_depth: 10,
        }];
        assert_eq!(determine_max_depth(2, &tiers), None);
    }

    // --- walk_level_commissions ---

    /// Builds a linear unilevel chain `depth` nodes below the root, all
    /// eligible. Node 0 is the root; node `depth` is the bottom.
    fn deep_chain(depth: u16) -> (UnilevelTree, HashMap<Uuid, DistributorSnapshot>) {
        use crate::tree::test_helpers::test_uuid_u16;

        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid_u16(0), 0).unwrap();
        let mut snapshots = HashMap::new();
        snapshots.insert(
            test_uuid_u16(0),
            crate::commission::test_helpers::eligible_snapshot(),
        );
        for i in 1..=depth {
            tree.add_node(
                test_uuid_u16(i),
                test_uuid_u16(i - 1),
                test_uuid_u16(i - 1),
                i as i64,
            )
            .unwrap();
            snapshots.insert(
                test_uuid_u16(i),
                crate::commission::test_helpers::eligible_snapshot(),
            );
        }
        (tree, snapshots)
    }

    /// A rate table that pays at every level from 1 to 255.
    fn full_depth_rate_table() -> BTreeMap<String, BTreeMap<u8, AuthoredDec>> {
        let mut rates = BTreeMap::new();
        for l in 1..=255u8 {
            rates.insert(l, d!(0.01));
        }
        let mut table = BTreeMap::new();
        table.insert("associate".to_string(), rates);
        table
    }

    fn test_rate_table() -> BTreeMap<String, BTreeMap<u8, AuthoredDec>> {
        let mut table = BTreeMap::new();
        let mut rates = BTreeMap::new();
        rates.insert(1, d!(0.05));
        rates.insert(2, d!(0.04));
        rates.insert(3, d!(0.03));
        table.insert("associate".to_string(), rates);
        table
    }

    fn test_walk_config<'a>(
        rank_ordinals: &'a HashMap<&'a str, u16>,
        rate_table: &'a BTreeMap<String, BTreeMap<u8, AuthoredDec>>,
    ) -> LevelWalkConfig<'a> {
        LevelWalkConfig {
            max_depth: 5,
            broad_pct: d!(0.40),
            multiplier: d!(1.0),
            compression: None,
            threshold_ordinal: None,
            rank_ordinals,
            rate_table,
            pass_up: None,
            dynamic_thresholds: None,
            withheld_earner: None,
        }
    }

    /// A chain of `depth` eligible nodes.
    fn eligible_chain(depth: u8) -> (UnilevelTree, HashMap<Uuid, DistributorSnapshot>) {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(0), 0).unwrap();
        for i in 1..depth {
            tree.add_node(
                test_uuid(i),
                test_uuid(i - 1),
                test_uuid(i - 1),
                i64::from(i),
            )
            .unwrap();
        }
        let snapshots = (0..depth)
            .map(|i| {
                (
                    test_uuid(i),
                    crate::commission::test_helpers::eligible_snapshot(),
                )
            })
            .collect();
        (tree, snapshots)
    }

    #[test]
    fn walk_level_commissions_records_one_walk_per_source() {
        let (tree, snapshots) = eligible_chain(3);
        let elig = crate::commission::test_helpers::default_eligibility();
        let cache = evaluate_eligibility(&snapshots, &tree, &elig);
        let rank_ordinals = HashMap::from([("associate", 1u16)]);
        let rate_table = test_rate_table();
        let config = test_walk_config(&rank_ordinals, &rate_table);
        let volume = vec![VolumeSource {
            source_id: test_uuid(2),
            cv_amount: d!(100.0),
        }];

        let mut walks = WalkCollector::new();
        let earnings = walk_level_commissions(
            &tree,
            &config,
            &cache,
            &snapshots,
            &volume,
            |_| false,
            &mut walks,
        )
        .unwrap();

        assert_eq!(walks.len(), 1, "one volume source is one walk");
        assert_eq!(walks[0].kind, WalkKind::Level);
        assert_eq!(walks[0].source_id, test_uuid(2));
        assert_eq!(walks[0].stop, WalkStop::RootReached);
        assert!(
            walks[0].stopped_at.is_none(),
            "root_reached must not name a node"
        );
        assert_eq!(
            walks[0]
                .steps
                .iter()
                .filter(|s| s.outcome == StepOutcome::Paid)
                .count(),
            earnings.len(),
            "one paid step per earning"
        );
    }

    #[test]
    fn consumed_steps_reconstruct_the_level_counter() {
        // Two forfeit causes in one walk, because they take different code
        // paths and a test with only one cannot tell you the other was
        // recorded.
        //
        //   1. An ineligible node forfeits via the `continue` branch.
        //   2. A node past the rate table's deepest level is eligible and
        //      uncompressed, reaches the loop tail, gets 0.0 from
        //      `unwrap_or`, and forfeits via the trailing increment.
        //
        // Case 2 needs max_depth > the deepest rate_table key. With the
        // usual depth-3 table this test passes whether or not the loop-tail
        // step is recorded, which is the bug it exists to catch.
        let (tree, mut snapshots) = eligible_chain(5);
        snapshots.insert(
            test_uuid(3),
            DistributorSnapshot {
                rank: "associate".to_string(),
                personal_volume: d!(0.0),
                status: "active".to_string(),
                has_order_in_period: true,
            },
        );

        let elig = crate::commission::test_helpers::default_eligibility();
        let cache = evaluate_eligibility(&snapshots, &tree, &elig);
        let rank_ordinals = HashMap::from([("associate", 1u16)]);
        let mut rate_table = BTreeMap::new();
        let mut rates = BTreeMap::new();
        rates.insert(1, d!(0.05));
        rates.insert(2, d!(0.04));
        rate_table.insert("associate".to_string(), rates);
        let mut config = test_walk_config(&rank_ordinals, &rate_table);
        config.max_depth = 5;

        let volume = vec![VolumeSource {
            source_id: test_uuid(4),
            cv_amount: d!(100.0),
        }];

        let mut walks = WalkCollector::new();
        let earnings = walk_level_commissions(
            &tree,
            &config,
            &cache,
            &snapshots,
            &volume,
            |_| false,
            &mut walks,
        )
        .unwrap();

        let consumed = walks[0].steps.iter().filter(|s| s.consumed).count();
        let paid = walks[0]
            .steps
            .iter()
            .filter(|s| s.outcome == StepOutcome::Paid)
            .count();
        let forfeited = walks[0]
            .steps
            .iter()
            .filter(|s| s.outcome == StepOutcome::Forfeited)
            .count();

        // Exact counts, not `consumed > paid`. The upline is nodes 3, 2, 1, 0:
        // node 3 is ineligible and forfeits via the `continue` branch, node 2
        // earns at level 2, and nodes 1 and 0 sit at levels 3 and 4 where the
        // rate table has no entry, so they forfeit via the loop tail.
        //
        // `consumed > paid` would hold from the ineligible node alone and pass
        // with the loop-tail step deleted. Verified by deleting it.
        assert_eq!(paid, 1, "one node earns");
        assert_eq!(paid, earnings.len(), "a paid step for every earning");
        assert_eq!(
            forfeited, 3,
            "one ineligible forfeit and two zero-rate forfeits"
        );
        assert_eq!(
            consumed, 4,
            "every visited node consumed a level, so steps reconstruct the counter"
        );
        // The reconstruction property the test's name claims, stated
        // positionally rather than as a net count: the step at index k was
        // decided at level k+1. That catches a spurious or missing step
        // anywhere in the sequence, not only a change in the total.
        //
        // The previous form asserted `consumed == max_level + 2`, where the
        // 2 was the count of trailing zero-rate forfeits in this particular
        // chain. Adding a node broke it for reasons unrelated to the
        // behavior under test.
        for (i, step) in walks[0].steps.iter().enumerate() {
            if step.outcome == StepOutcome::Paid {
                assert!(
                    earnings
                        .iter()
                        .any(|e| e.earner_id == step.node_id && e.level as usize == i + 1),
                    "the paid step at index {i} must reconstruct to level {}",
                    i + 1
                );
            }
        }
    }

    #[test]
    fn a_missing_upline_snapshot_errors_with_compression_on() {
        // Compression must not rescue a node with no snapshot. Move the
        // lookup below the compression branch and this node is skipped
        // instead of reported, so the call returns Ok and this test fails.
        let (tree, mut snapshots) = eligible_chain(4);
        snapshots.remove(&test_uuid(2));

        let elig = crate::commission::test_helpers::default_eligibility();
        let cache = evaluate_eligibility(&snapshots, &tree, &elig);
        let rank_ordinals = HashMap::from([("associate", 1u16)]);
        let rate_table = test_rate_table();
        let compression = CompressionConfig {
            enabled: true,
            mode: CompressionMode::SkipInactive,
            rank_threshold: None,
        };
        let mut config = test_walk_config(&rank_ordinals, &rate_table);
        config.compression = Some(&compression);

        let volume = vec![VolumeSource {
            source_id: test_uuid(3),
            cv_amount: d!(100.0),
        }];

        let mut walks = WalkCollector::new();
        let result = walk_level_commissions(
            &tree,
            &config,
            &cache,
            &snapshots,
            &volume,
            |_| false,
            &mut walks,
        );

        assert_eq!(
            result.unwrap_err(),
            CalculationError::UplineNotInSnapshot(test_uuid(2))
        );
    }

    #[test]
    fn a_missing_upline_snapshot_errors_with_compression_off() {
        let (tree, mut snapshots) = eligible_chain(4);
        snapshots.remove(&test_uuid(2));

        let elig = crate::commission::test_helpers::default_eligibility();
        let cache = evaluate_eligibility(&snapshots, &tree, &elig);
        let rank_ordinals = HashMap::from([("associate", 1u16)]);
        let rate_table = test_rate_table();
        let config = test_walk_config(&rank_ordinals, &rate_table);
        assert!(
            config.compression.is_none() && config.dynamic_thresholds.is_none(),
            "expected config to carry no compression and no dynamic thresholds"
        );

        let volume = vec![VolumeSource {
            source_id: test_uuid(3),
            cv_amount: d!(100.0),
        }];

        let mut walks = WalkCollector::new();
        let result = walk_level_commissions(
            &tree,
            &config,
            &cache,
            &snapshots,
            &volume,
            |_| false,
            &mut walks,
        );

        assert_eq!(
            result.unwrap_err(),
            CalculationError::UplineNotInSnapshot(test_uuid(2))
        );
    }

    #[test]
    fn a_per_distributor_depth_cap_records_a_forfeit() {
        // An active-leg tier caps how deep one distributor earns. Past that
        // cap the node forfeits rather than skipping, so the level still
        // advances and a step is owed.
        let (tree, snapshots) = eligible_chain(4);
        let elig = CommissionEligibility {
            minimum_pv: d!(100.0),
            require_order_in_period: false,
            eligible_statuses: vec!["active".to_string()],
            active_leg_tiers: vec![ActiveLegTier {
                min_active_legs: 0,
                max_commission_depth: 1,
            }],
        };
        let cache = evaluate_eligibility(&snapshots, &tree, &elig);
        assert_eq!(
            cache.get(&test_uuid(1)).and_then(|e| e.max_earning_depth),
            Some(1),
            "the tier must actually cap this distributor, or the test proves nothing"
        );

        let rank_ordinals = HashMap::from([("associate", 1u16)]);
        let rate_table = test_rate_table();
        let config = test_walk_config(&rank_ordinals, &rate_table);
        let volume = vec![VolumeSource {
            source_id: test_uuid(3),
            cv_amount: d!(100.0),
        }];

        let mut walks = WalkCollector::new();
        walk_level_commissions(
            &tree,
            &config,
            &cache,
            &snapshots,
            &volume,
            |_| false,
            &mut walks,
        )
        .unwrap();

        assert!(
            walks[0]
                .steps
                .iter()
                .any(|s| s.outcome == StepOutcome::Forfeited && s.consumed),
            "a node past its depth cap must record a consumed forfeit"
        );
    }

    #[test]
    fn every_kind_of_step_is_refused_at_the_limit() {
        // The second node up takes the case's branch. A third node follows it,
        // so a step recorded past the limit makes the count 3.
        for case in ["paid", "withheld", "ineligible", "depth cap", "no rate"] {
            let (tree, mut snapshots) = eligible_chain(4);
            let mut elig = crate::commission::test_helpers::default_eligibility();
            let mut rate_table = test_rate_table();
            let mut withheld_earner = None;
            match case {
                "withheld" => withheld_earner = Some(test_uuid(1)),
                "ineligible" => {
                    snapshots.get_mut(&test_uuid(1)).unwrap().personal_volume = d!(0.0);
                }
                "depth cap" => {
                    elig.active_leg_tiers = vec![ActiveLegTier {
                        min_active_legs: 0,
                        max_commission_depth: 1,
                    }];
                }
                "no rate" => {
                    rate_table.get_mut("associate").unwrap().remove(&2);
                }
                _ => {}
            }
            let cache = evaluate_eligibility(&snapshots, &tree, &elig);
            let rank_ordinals = HashMap::from([("associate", 1u16)]);
            let mut config = test_walk_config(&rank_ordinals, &rate_table);
            config.withheld_earner = withheld_earner;
            let volume = vec![VolumeSource {
                source_id: test_uuid(3),
                cv_amount: d!(100.0),
            }];

            let mut walks = WalkCollector::with_limits(1, 10);
            let result = walk_level_commissions(
                &tree,
                &config,
                &cache,
                &snapshots,
                &volume,
                |_| false,
                &mut walks,
            );

            assert_eq!(
                result.unwrap_err(),
                CalculationError::TooManyWalkSteps {
                    reached: 2,
                    limit: 1
                },
                "case: {case}"
            );
        }
    }

    #[test]
    fn a_root_source_records_a_walk_with_no_steps() {
        // The shape a reader is most likely to mishandle: the source is the
        // root, so the upline is empty and the walk is correct and empty.
        let (tree, snapshots) = eligible_chain(1);
        let elig = crate::commission::test_helpers::default_eligibility();
        let cache = evaluate_eligibility(&snapshots, &tree, &elig);
        let rank_ordinals = HashMap::from([("associate", 1u16)]);
        let rate_table = test_rate_table();
        let config = test_walk_config(&rank_ordinals, &rate_table);
        let volume = vec![VolumeSource {
            source_id: test_uuid(0),
            cv_amount: d!(100.0),
        }];

        let mut walks = WalkCollector::new();
        let earnings = walk_level_commissions(
            &tree,
            &config,
            &cache,
            &snapshots,
            &volume,
            |_| false,
            &mut walks,
        )
        .unwrap();

        assert_eq!(
            walks.len(),
            1,
            "a walk is emitted even with nothing to visit"
        );
        assert!(walks[0].steps.is_empty());
        assert_eq!(walks[0].stop, WalkStop::RootReached);
        assert!(walks[0].stopped_at.is_none());
        assert!(earnings.is_empty());
    }

    #[test]
    fn a_depth_capped_walk_does_not_claim_the_root() {
        let (tree, snapshots) = eligible_chain(4);
        let elig = crate::commission::test_helpers::default_eligibility();
        let cache = evaluate_eligibility(&snapshots, &tree, &elig);
        let rank_ordinals = HashMap::from([("associate", 1u16)]);
        let rate_table = test_rate_table();
        let mut config = test_walk_config(&rank_ordinals, &rate_table);
        config.max_depth = 2;

        let volume = vec![VolumeSource {
            source_id: test_uuid(3),
            cv_amount: d!(100.0),
        }];

        let mut walks = WalkCollector::new();
        walk_level_commissions(
            &tree,
            &config,
            &cache,
            &snapshots,
            &volume,
            |_| false,
            &mut walks,
        )
        .unwrap();

        assert_eq!(walks[0].stop, WalkStop::MaxDepthReached);
        assert_eq!(
            walks[0].stopped_at,
            Some(test_uuid(0)),
            "names the specific node the cap stopped at, not merely some node"
        );
        assert!(
            !walks[0]
                .steps
                .iter()
                .any(|s| Some(s.node_id) == walks[0].stopped_at),
            "stopped_at names the node the walk did NOT visit"
        );
    }

    #[test]
    fn a_boundary_stop_names_the_rejected_node() {
        let (tree, snapshots) = eligible_chain(4);
        let elig = crate::commission::test_helpers::default_eligibility();
        let cache = evaluate_eligibility(&snapshots, &tree, &elig);
        let rank_ordinals = HashMap::from([("associate", 1u16)]);
        let rate_table = test_rate_table();
        let config = test_walk_config(&rank_ordinals, &rate_table);
        let volume = vec![VolumeSource {
            source_id: test_uuid(3),
            cv_amount: d!(100.0),
        }];

        let mut walks = WalkCollector::new();
        walk_level_commissions(
            &tree,
            &config,
            &cache,
            &snapshots,
            &volume,
            |id| id == test_uuid(1),
            &mut walks,
        )
        .unwrap();

        assert_eq!(walks[0].stop, WalkStop::BoundaryReached);
        assert_eq!(walks[0].stopped_at, Some(test_uuid(1)));
    }

    #[test]
    fn walk_basic_single_level() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(0), 0).unwrap();
        tree.add_node(test_uuid(1), test_uuid(0), test_uuid(0), 1)
            .unwrap();

        let elig = crate::commission::test_helpers::default_eligibility();
        let mut snapshots = HashMap::new();
        snapshots.insert(
            test_uuid(0),
            crate::commission::test_helpers::eligible_snapshot(),
        );
        snapshots.insert(
            test_uuid(1),
            crate::commission::test_helpers::eligible_snapshot(),
        );

        let cache = evaluate_eligibility(&snapshots, &tree, &elig);
        let rank_ordinals = HashMap::from([("associate", 1u16)]);
        let rate_table = test_rate_table();
        let config = test_walk_config(&rank_ordinals, &rate_table);

        let volume = vec![VolumeSource {
            source_id: test_uuid(1),
            cv_amount: d!(100.0),
        }];

        let result = walk_level_commissions(
            &tree,
            &config,
            &cache,
            &snapshots,
            &volume,
            |_| false,
            &mut WalkCollector::new(),
        )
        .unwrap();

        assert_eq!(result.len(), 1);
        assert_eq!(result[0].earner_id, test_uuid(0));
        assert_eq!(result[0].level, 1);
        assert_eq!(result[0].rate, Some(d!(0.05)));
        assert_d!(result[0].dollar_amount, 2.0); // 100 * 0.40 * 1.0 * 0.05
    }

    #[test]
    fn walk_terminates_at_max_depth_255() {
        use crate::tree::test_helpers::test_uuid_u16;

        // 300 nodes below the root, so the source has 300 ancestors. With a
        // u8 counter the break `level > max_depth` is unreachable at 255: the
        // counter saturates and every ancestor past 255 keeps earning at
        // level 255. The walk must stop instead (HEU-612).
        let (tree, snapshots) = deep_chain(300);
        let elig = crate::commission::test_helpers::default_eligibility();
        let cache = evaluate_eligibility(&snapshots, &tree, &elig);
        let rank_ordinals = HashMap::from([("associate", 1u16)]);
        let rate_table = full_depth_rate_table();

        let config = LevelWalkConfig {
            max_depth: 255,
            broad_pct: d!(0.40),
            multiplier: d!(1.0),
            compression: None,
            threshold_ordinal: None,
            rank_ordinals: &rank_ordinals,
            rate_table: &rate_table,
            pass_up: None,
            dynamic_thresholds: None,
            withheld_earner: None,
        };

        let volume = vec![VolumeSource {
            source_id: test_uuid_u16(300),
            cv_amount: d!(100.0),
        }];

        let result = walk_level_commissions(
            &tree,
            &config,
            &cache,
            &snapshots,
            &volume,
            |_| false,
            &mut WalkCollector::new(),
        )
        .unwrap();

        assert_eq!(result.len(), 255, "walk must pay exactly 255 levels");
        assert_eq!(result[0].level, 1);
        assert_eq!(result[254].level, 255);
        assert_eq!(result[254].earner_id, test_uuid_u16(45)); // 300 - 255
    }

    #[test]
    fn walk_terminates_at_max_depth_254() {
        use crate::tree::test_helpers::test_uuid_u16;

        // The value one below the newly reachable break. 255 is the case the
        // u8 counter could not reach; 254 is the neighbour that proves the
        // widening did not shift the boundary by one (design risk 2).
        let (tree, snapshots) = deep_chain(300);
        let elig = crate::commission::test_helpers::default_eligibility();
        let cache = evaluate_eligibility(&snapshots, &tree, &elig);
        let rank_ordinals = HashMap::from([("associate", 1u16)]);
        let rate_table = full_depth_rate_table();

        let config = LevelWalkConfig {
            max_depth: 254,
            broad_pct: d!(0.40),
            multiplier: d!(1.0),
            compression: None,
            threshold_ordinal: None,
            rank_ordinals: &rank_ordinals,
            rate_table: &rate_table,
            pass_up: None,
            dynamic_thresholds: None,
            withheld_earner: None,
        };

        let volume = vec![VolumeSource {
            source_id: test_uuid_u16(300),
            cv_amount: d!(100.0),
        }];

        let result = walk_level_commissions(
            &tree,
            &config,
            &cache,
            &snapshots,
            &volume,
            |_| false,
            &mut WalkCollector::new(),
        )
        .unwrap();

        assert_eq!(result.len(), 254);
        assert_eq!(result[0].level, 1);
        assert_eq!(result[253].level, 254);
        assert_eq!(result[253].earner_id, test_uuid_u16(46)); // 300 - 254
    }

    #[test]
    fn walk_earning_level_stays_u8() {
        use crate::tree::test_helpers::test_uuid_u16;

        // CommissionEarning.level is the public wire type. Widening the walk
        // counter must not widen it (HEU-612 requirement 2). This one is a
        // compatibility guard, not a red test: it passes before the fix too,
        // and its job is to fail if a later change widens the wire type.
        let (tree, snapshots) = deep_chain(300);
        let elig = crate::commission::test_helpers::default_eligibility();
        let cache = evaluate_eligibility(&snapshots, &tree, &elig);
        let rank_ordinals = HashMap::from([("associate", 1u16)]);
        let rate_table = full_depth_rate_table();

        let config = LevelWalkConfig {
            max_depth: 255,
            broad_pct: d!(0.40),
            multiplier: d!(1.0),
            compression: None,
            threshold_ordinal: None,
            rank_ordinals: &rank_ordinals,
            rate_table: &rate_table,
            pass_up: None,
            dynamic_thresholds: None,
            withheld_earner: None,
        };

        let volume = vec![VolumeSource {
            source_id: test_uuid_u16(300),
            cv_amount: d!(100.0),
        }];

        let result = walk_level_commissions(
            &tree,
            &config,
            &cache,
            &snapshots,
            &volume,
            |_| false,
            &mut WalkCollector::new(),
        )
        .unwrap();

        let deepest: u8 = result[254].level;
        assert_eq!(deepest, 255);
    }

    #[test]
    fn walk_should_stop_breaks_at_callback() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(0), 0).unwrap();
        tree.add_node(test_uuid(1), test_uuid(0), test_uuid(0), 1)
            .unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2)
            .unwrap();

        let elig = crate::commission::test_helpers::default_eligibility();
        let mut snapshots = HashMap::new();
        for i in 0..3u8 {
            snapshots.insert(
                test_uuid(i),
                crate::commission::test_helpers::eligible_snapshot(),
            );
        }

        let cache = evaluate_eligibility(&snapshots, &tree, &elig);
        let rank_ordinals = HashMap::from([("associate", 1u16)]);
        let rate_table = test_rate_table();
        let config = test_walk_config(&rank_ordinals, &rate_table);

        let volume = vec![VolumeSource {
            source_id: test_uuid(2),
            cv_amount: d!(100.0),
        }];

        // Stop at node 0 (the root). Only node 1 should earn.
        let stop_set: std::collections::HashSet<Uuid> = [test_uuid(0)].into_iter().collect();
        let result = walk_level_commissions(
            &tree,
            &config,
            &cache,
            &snapshots,
            &volume,
            |id| stop_set.contains(&id),
            &mut WalkCollector::new(),
        )
        .unwrap();

        assert_eq!(result.len(), 1);
        assert_eq!(result[0].earner_id, test_uuid(1));
        assert_eq!(result[0].level, 1);
    }

    #[test]
    fn walk_source_not_in_tree_returns_error() {
        let tree = UnilevelTree::new();
        let rank_ordinals = HashMap::new();
        let rate_table = BTreeMap::new();
        let config = test_walk_config(&rank_ordinals, &rate_table);
        let snapshots = HashMap::new();
        let cache = HashMap::new();

        let volume = vec![VolumeSource {
            source_id: test_uuid(99),
            cv_amount: d!(100.0),
        }];

        let result = walk_level_commissions(
            &tree,
            &config,
            &cache,
            &snapshots,
            &volume,
            |_| false,
            &mut WalkCollector::new(),
        );
        assert!(matches!(result, Err(CalculationError::SourceNotInTree(_))));
    }

    #[test]
    fn walk_respects_max_depth() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(0), 0).unwrap();
        for i in 1..=5u8 {
            tree.add_node(test_uuid(i), test_uuid(i - 1), test_uuid(i - 1), i as i64)
                .unwrap();
        }

        let elig = crate::commission::test_helpers::default_eligibility();
        let mut snapshots = HashMap::new();
        for i in 0..=5u8 {
            snapshots.insert(
                test_uuid(i),
                crate::commission::test_helpers::eligible_snapshot(),
            );
        }

        let cache = evaluate_eligibility(&snapshots, &tree, &elig);
        let rank_ordinals = HashMap::from([("associate", 1u16)]);
        let rate_table = test_rate_table(); // only has levels 1-3

        let mut config = test_walk_config(&rank_ordinals, &rate_table);
        config.max_depth = 2;

        let volume = vec![VolumeSource {
            source_id: test_uuid(5),
            cv_amount: d!(100.0),
        }];

        let result = walk_level_commissions(
            &tree,
            &config,
            &cache,
            &snapshots,
            &volume,
            |_| false,
            &mut WalkCollector::new(),
        )
        .unwrap();

        // max_depth=2, so only levels 1 and 2 earn
        assert_eq!(result.len(), 2);
        for earning in &result {
            assert!(earning.level <= 2);
        }
    }

    // --- build_pass_up_context ---

    #[test]
    fn build_pass_up_basic_two_up() {
        // S->A->[R1(t=100), R2(t=200), R3(t=300)], count=2, includes=false.
        // A's skip set = {R1, R2}.
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 0).unwrap(); // S
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 0)
            .unwrap(); // A
        tree.add_node(test_uuid(3), test_uuid(2), test_uuid(2), 100)
            .unwrap(); // R1
        tree.add_node(test_uuid(4), test_uuid(2), test_uuid(2), 200)
            .unwrap(); // R2
        tree.add_node(test_uuid(5), test_uuid(2), test_uuid(2), 300)
            .unwrap(); // R3

        let config = PassUpConfig {
            count: 2,
            includes_commissions: false,
        };

        let participants = vec![test_uuid(1), test_uuid(2)];
        let ctx = build_pass_up_context(&tree, &config, &participants);

        let skip = ctx
            .skip_sets
            .get(&test_uuid(2))
            .expect("A should have a skip set");
        assert_eq!(skip.len(), 2);
        assert!(skip.contains(&test_uuid(3))); // R1
        assert!(skip.contains(&test_uuid(4))); // R2
        assert!(!skip.contains(&test_uuid(5))); // R3 not passed
    }

    #[test]
    fn build_pass_up_enrollment_order_not_insertion_order() {
        // R1 inserted first (t=300), R2 inserted second (t=200).
        // count=1. A's skip set = {R2} (earlier enrollment).
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 0).unwrap(); // S
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 0)
            .unwrap(); // A
        tree.add_node(test_uuid(3), test_uuid(2), test_uuid(2), 300)
            .unwrap(); // R1 (later enrollment)
        tree.add_node(test_uuid(4), test_uuid(2), test_uuid(2), 200)
            .unwrap(); // R2 (earlier enrollment)

        let config = PassUpConfig {
            count: 1,
            includes_commissions: false,
        };

        let participants = vec![test_uuid(2)];
        let ctx = build_pass_up_context(&tree, &config, &participants);

        let skip = ctx
            .skip_sets
            .get(&test_uuid(2))
            .expect("A should have a skip set");
        assert_eq!(skip.len(), 1);
        assert!(skip.contains(&test_uuid(4))); // R2 enrolled earlier
    }

    #[test]
    fn build_pass_up_exactly_count_recruits_all_passed() {
        // A has exactly 2 recruits, count=2. Both passed.
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 0).unwrap(); // S
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 0)
            .unwrap(); // A
        tree.add_node(test_uuid(3), test_uuid(2), test_uuid(2), 100)
            .unwrap(); // R1
        tree.add_node(test_uuid(4), test_uuid(2), test_uuid(2), 200)
            .unwrap(); // R2

        let config = PassUpConfig {
            count: 2,
            includes_commissions: false,
        };

        let participants = vec![test_uuid(2)];
        let ctx = build_pass_up_context(&tree, &config, &participants);

        let skip = ctx
            .skip_sets
            .get(&test_uuid(2))
            .expect("A should have a skip set");
        assert_eq!(skip.len(), 2);
        assert!(skip.contains(&test_uuid(3)));
        assert!(skip.contains(&test_uuid(4)));
    }

    #[test]
    fn build_pass_up_includes_commissions_true_includes_descendants() {
        // S->A->R1->D1, count=1, includes=true.
        // A's skip set = {R1, D1}.
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 0).unwrap(); // S
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 0)
            .unwrap(); // A
        tree.add_node(test_uuid(3), test_uuid(2), test_uuid(2), 100)
            .unwrap(); // R1
        tree.add_node(test_uuid(4), test_uuid(3), test_uuid(3), 200)
            .unwrap(); // D1 (child of R1)

        let config = PassUpConfig {
            count: 1,
            includes_commissions: true,
        };

        let participants = vec![test_uuid(2)];
        let ctx = build_pass_up_context(&tree, &config, &participants);

        let skip = ctx
            .skip_sets
            .get(&test_uuid(2))
            .expect("A should have a skip set");
        assert_eq!(skip.len(), 2);
        assert!(skip.contains(&test_uuid(3))); // R1
        assert!(skip.contains(&test_uuid(4))); // D1
    }

    #[test]
    fn build_pass_up_includes_commissions_false_excludes_descendants() {
        // Same tree as above, but includes=false. A's skip set = {R1} only.
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 0).unwrap(); // S
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 0)
            .unwrap(); // A
        tree.add_node(test_uuid(3), test_uuid(2), test_uuid(2), 100)
            .unwrap(); // R1
        tree.add_node(test_uuid(4), test_uuid(3), test_uuid(3), 200)
            .unwrap(); // D1 (child of R1)

        let config = PassUpConfig {
            count: 1,
            includes_commissions: false,
        };

        let participants = vec![test_uuid(2)];
        let ctx = build_pass_up_context(&tree, &config, &participants);

        let skip = ctx
            .skip_sets
            .get(&test_uuid(2))
            .expect("A should have a skip set");
        assert_eq!(skip.len(), 1);
        assert!(skip.contains(&test_uuid(3))); // R1 only
        assert!(!skip.contains(&test_uuid(4))); // D1 excluded
    }

    #[test]
    fn build_pass_up_fewer_recruits_than_count() {
        // A has 1 recruit, count=3. That 1 is passed.
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 0).unwrap(); // S
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 0)
            .unwrap(); // A
        tree.add_node(test_uuid(3), test_uuid(2), test_uuid(2), 100)
            .unwrap(); // R1

        let config = PassUpConfig {
            count: 3,
            includes_commissions: false,
        };

        let participants = vec![test_uuid(2)];
        let ctx = build_pass_up_context(&tree, &config, &participants);

        let skip = ctx
            .skip_sets
            .get(&test_uuid(2))
            .expect("A should have a skip set");
        assert_eq!(skip.len(), 1);
        assert!(skip.contains(&test_uuid(3)));
    }

    #[test]
    fn build_pass_up_no_sponsored_recruits_no_entry() {
        // S has no sponsored recruits (only a root). No entry in skip_sets.
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 0).unwrap(); // S

        let config = PassUpConfig {
            count: 2,
            includes_commissions: false,
        };

        let participants = vec![test_uuid(1)];
        let ctx = build_pass_up_context(&tree, &config, &participants);

        assert!(!ctx.skip_sets.contains_key(&test_uuid(1)));
    }

    #[test]
    fn build_pass_up_enrolled_at_tiebreak_by_uuid() {
        // Two recruits with the same enrolled_at. Deterministic tiebreak by UUID.
        // test_uuid(3) < test_uuid(4) in UUID ordering, so test_uuid(3) is passed.
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 0).unwrap(); // S
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 0)
            .unwrap(); // A
        tree.add_node(test_uuid(4), test_uuid(2), test_uuid(2), 100)
            .unwrap(); // R2 (higher UUID)
        tree.add_node(test_uuid(3), test_uuid(2), test_uuid(2), 100)
            .unwrap(); // R1 (lower UUID, same enrolled_at)

        let config = PassUpConfig {
            count: 1,
            includes_commissions: false,
        };

        let participants = vec![test_uuid(2)];
        let ctx = build_pass_up_context(&tree, &config, &participants);

        let skip = ctx
            .skip_sets
            .get(&test_uuid(2))
            .expect("A should have a skip set");
        assert_eq!(skip.len(), 1);
        assert!(skip.contains(&test_uuid(3))); // lower UUID wins tiebreak
    }

    // --- Dynamic threshold tests (streamline) ---

    fn snapshot_with_rank(rank: &str) -> DistributorSnapshot {
        DistributorSnapshot {
            rank: rank.to_string(),
            personal_volume: d!(150.0),
            status: "active".to_string(),
            has_order_in_period: true,
        }
    }

    fn test_walk_config_with_thresholds<'a>(
        rank_ordinals: &'a HashMap<&'a str, u16>,
        rate_table: &'a BTreeMap<String, BTreeMap<u8, AuthoredDec>>,
        thresholds: &'a [u16],
    ) -> LevelWalkConfig<'a> {
        LevelWalkConfig {
            max_depth: 5,
            broad_pct: d!(0.0),
            multiplier: d!(1.0),
            compression: None,
            threshold_ordinal: None,
            rank_ordinals,
            rate_table,
            pass_up: None,
            dynamic_thresholds: Some(thresholds),
            withheld_earner: None,
        }
    }

    #[test]
    fn dynamic_thresholds_skips_below_rank() {
        // Chain: 0 → 1 → 2 → 3 → 4
        // Volume at node 0. Walk upline from 0.
        // Thresholds: level 1 requires ordinal 1 (bronze), level 2 requires ordinal 2 (silver).
        // Node 1 is bronze (ordinal 1) → qualifies for level 1.
        // Node 2 is associate (ordinal 0) → below threshold for level 1 → skipped.
        // Node 3 is silver (ordinal 2) → qualifies for level 1 (because level counter didn't advance).
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(0), 0).unwrap();
        tree.add_node(test_uuid(1), test_uuid(0), test_uuid(0), 1)
            .unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(0), 2)
            .unwrap();
        tree.add_node(test_uuid(3), test_uuid(2), test_uuid(0), 3)
            .unwrap();
        tree.add_node(test_uuid(4), test_uuid(3), test_uuid(0), 4)
            .unwrap();

        let elig = crate::commission::test_helpers::default_eligibility();
        let mut snapshots = HashMap::new();
        let ranks = ["associate", "bronze", "associate", "silver", "associate"];
        for (i, rank) in ranks.iter().enumerate() {
            snapshots.insert(test_uuid(i as u8), snapshot_with_rank(rank));
        }
        let eligibility_cache = evaluate_eligibility(&snapshots, &tree, &elig);

        let rank_ordinals: HashMap<&str, u16> =
            [("associate", 0_u16), ("bronze", 1), ("silver", 2)]
                .into_iter()
                .collect();

        let mut rate_table = BTreeMap::new();
        let mut rates = BTreeMap::new();
        rates.insert(1, d!(0.05));
        rates.insert(2, d!(0.04));
        for rank in ["associate", "bronze", "silver"] {
            rate_table.insert(rank.to_string(), rates.clone());
        }

        // Level 1 needs ordinal >= 1 (bronze), level 2 also needs >= 1 (bronze).
        let thresholds = [1_u16, 1];
        let config = test_walk_config_with_thresholds(&rank_ordinals, &rate_table, &thresholds);
        // Volume at node 4 (bottom). Walk goes upline: 3, 2, 1, 0.
        let volume = vec![VolumeSource {
            source_id: test_uuid(4),
            cv_amount: d!(100.0),
        }];

        let earnings = walk_level_commissions(
            &tree,
            &config,
            &eligibility_cache,
            &snapshots,
            &volume,
            |_| false,
            &mut WalkCollector::new(),
        )
        .unwrap();

        // Node 3 (silver, ordinal 2) earns at level 1.
        // Node 2 (associate, ordinal 0) skipped — below threshold for level 2.
        // Node 1 (bronze, ordinal 1) earns at level 2.
        // Node 0 (associate) skipped — no more rate table levels.
        assert_eq!(earnings.len(), 2);
        let earner_ids: Vec<Uuid> = earnings.iter().map(|e| e.earner_id).collect();
        assert!(earner_ids.contains(&test_uuid(3)));
        assert!(earner_ids.contains(&test_uuid(1)));
        assert!(!earner_ids.contains(&test_uuid(2)));
    }

    #[test]
    fn dynamic_thresholds_all_zero_everyone_qualifies() {
        // Monoline behavior: all thresholds are 0, everyone qualifies.
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(0), 0).unwrap();
        tree.add_node(test_uuid(1), test_uuid(0), test_uuid(0), 1)
            .unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(0), 2)
            .unwrap();

        let elig = crate::commission::test_helpers::default_eligibility();
        let mut snapshots = HashMap::new();
        for i in 0..3 {
            snapshots.insert(test_uuid(i), snapshot_with_rank("associate"));
        }
        let eligibility_cache = evaluate_eligibility(&snapshots, &tree, &elig);

        let rank_ordinals: HashMap<&str, u16> = [("associate", 0_u16)].into_iter().collect();
        let mut rate_table = BTreeMap::new();
        let mut rates = BTreeMap::new();
        rates.insert(1, d!(0.05));
        rates.insert(2, d!(0.04));
        rate_table.insert("associate".to_string(), rates);

        let thresholds = [0_u16, 0];
        let config = test_walk_config_with_thresholds(&rank_ordinals, &rate_table, &thresholds);
        // Volume at node 2 (bottom). Walk goes upline: 1, 0.
        let volume = vec![VolumeSource {
            source_id: test_uuid(2),
            cv_amount: d!(100.0),
        }];

        let earnings = walk_level_commissions(
            &tree,
            &config,
            &eligibility_cache,
            &snapshots,
            &volume,
            |_| false,
            &mut WalkCollector::new(),
        )
        .unwrap();

        // Both nodes 1 and 0 earn (everyone qualifies with zero thresholds).
        assert_eq!(earnings.len(), 2);
    }

    #[test]
    fn dynamic_thresholds_none_existing_behavior_unchanged() {
        // Regression: when dynamic_thresholds is None, standard compression still works.
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(0), 0).unwrap();
        tree.add_node(test_uuid(1), test_uuid(0), test_uuid(0), 1)
            .unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(0), 2)
            .unwrap();

        // Node 1 is ineligible, compression enabled with SkipInactive.
        let mut snapshots = HashMap::new();
        snapshots.insert(
            test_uuid(0),
            crate::commission::test_helpers::eligible_snapshot(),
        );
        snapshots.insert(
            test_uuid(1),
            DistributorSnapshot {
                rank: "associate".to_string(),
                personal_volume: d!(0.0),
                status: "inactive".to_string(),
                has_order_in_period: false,
            },
        );
        snapshots.insert(
            test_uuid(2),
            crate::commission::test_helpers::eligible_snapshot(),
        );

        let elig = crate::commission::test_helpers::default_eligibility();
        let eligibility_cache = evaluate_eligibility(&snapshots, &tree, &elig);

        let rank_ordinals: HashMap<&str, u16> = [("associate", 1_u16)].into_iter().collect();
        let rate_table = test_rate_table();
        let compression = CompressionConfig {
            enabled: true,
            mode: CompressionMode::SkipInactive,
            rank_threshold: None,
        };

        let config = LevelWalkConfig {
            max_depth: 5,
            broad_pct: d!(0.0),
            multiplier: d!(1.0),
            compression: Some(&compression),
            threshold_ordinal: None,
            rank_ordinals: &rank_ordinals,
            rate_table: &rate_table,
            pass_up: None,
            dynamic_thresholds: None,
            withheld_earner: None,
        };

        // Volume at node 2 (bottom). Walk goes upline: 1, 0.
        let volume = vec![VolumeSource {
            source_id: test_uuid(2),
            cv_amount: d!(100.0),
        }];

        let earnings = walk_level_commissions(
            &tree,
            &config,
            &eligibility_cache,
            &snapshots,
            &volume,
            |_| false,
            &mut WalkCollector::new(),
        )
        .unwrap();

        // Node 1 is compressed (inactive). Node 0 earns at level 1.
        assert_eq!(earnings.len(), 1);
        assert_eq!(earnings[0].earner_id, test_uuid(0));
        assert_eq!(earnings[0].level, 1);
    }

    #[test]
    fn dynamic_thresholds_level_counter_does_not_advance_on_skip() {
        // 3-node chain: 0 → 1 → 2
        // Threshold for level 1 = ordinal 2 (silver).
        // Node 1 is bronze (ordinal 1) → skipped, level stays at 1.
        // Node 2 is silver (ordinal 2) → earns at level 1 (not 2).
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(0), 0).unwrap();
        tree.add_node(test_uuid(1), test_uuid(0), test_uuid(0), 1)
            .unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(0), 2)
            .unwrap();

        let elig = crate::commission::test_helpers::default_eligibility();
        let mut snapshots = HashMap::new();
        // Node 0 = silver (will earn), node 1 = bronze (will be skipped), node 2 = associate (volume source).
        snapshots.insert(test_uuid(0), snapshot_with_rank("silver"));
        snapshots.insert(test_uuid(1), snapshot_with_rank("bronze"));
        snapshots.insert(test_uuid(2), snapshot_with_rank("associate"));
        let eligibility_cache = evaluate_eligibility(&snapshots, &tree, &elig);

        let rank_ordinals: HashMap<&str, u16> =
            [("associate", 0_u16), ("bronze", 1), ("silver", 2)]
                .into_iter()
                .collect();

        let mut rate_table = BTreeMap::new();
        let mut rates = BTreeMap::new();
        rates.insert(1, d!(0.05));
        rates.insert(2, d!(0.04));
        for rank in ["associate", "bronze", "silver"] {
            rate_table.insert(rank.to_string(), rates.clone());
        }

        // Level 1 needs silver (ordinal 2).
        let thresholds = [2_u16, 2];
        let config = test_walk_config_with_thresholds(&rank_ordinals, &rate_table, &thresholds);
        // Volume at node 2 (bottom). Walk goes upline: 1, 0.
        let volume = vec![VolumeSource {
            source_id: test_uuid(2),
            cv_amount: d!(100.0),
        }];

        let earnings = walk_level_commissions(
            &tree,
            &config,
            &eligibility_cache,
            &snapshots,
            &volume,
            |_| false,
            &mut WalkCollector::new(),
        )
        .unwrap();

        // Node 1 (bronze, ordinal 1) skipped — below threshold for level 1.
        // Node 0 (silver, ordinal 2) earns at level 1 (not 2, because level didn't advance on skip).
        assert_eq!(earnings.len(), 1);
        assert_eq!(earnings[0].earner_id, test_uuid(0));
        assert_eq!(earnings[0].level, 1);
    }
}
