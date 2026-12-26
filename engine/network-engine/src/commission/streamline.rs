//! Streamline commission calculator.
//!
//! Iterates streams in the engine, builds a LevelWalkConfig with dynamic
//! compression thresholds, and calls the shared walk per stream.

use std::collections::{BTreeMap, HashMap};
use uuid::Uuid;

use crate::config::eligibility::CommissionEligibility;
use crate::config::{CompensationPlan, StreamlineStructureConfig};
use crate::decimal::{AuthoredDec, Dec};
use crate::streamline::StreamlineEngine;

use super::types::{
    CalculationError, CommissionCalculationResult, DistributorSnapshot, PlanIdentity, VolumeSource,
};
use super::walk_collector::WalkCollector;
use super::{finalize, walk, walk_order};

/// Calculate streamline commissions across every stream.
///
/// Rejects an invalid dynamic-compression config, a snapshot naming a rank the
/// plan does not define, a snapshot whose personal_volume is negative, and a
/// stream member with no snapshot, frozen streams included. Also rejects volume
/// it cannot pay: a source with a negative CV amount, or a source held by no
/// stream. Fails when the walks are over a size limit, or when an exact result
/// cannot be held.
pub fn calculate_streamline(
    engine: &StreamlineEngine,
    plan: &CompensationPlan,
    structure: &StreamlineStructureConfig,
    snapshots: &HashMap<Uuid, DistributorSnapshot>,
    volume: &[VolumeSource],
    plan_identity: &PlanIdentity,
) -> Result<CommissionCalculationResult, CalculationError> {
    let minor_units = finalize::plan_minor_units(plan)?;
    let rank_ordinals = walk::build_rank_ordinals(plan);

    // Place each threshold at its declared level rather than at its position.
    // walk.rs reads thresholds[level - 1] and the rate table is keyed by the
    // declared level, so a position fill desynchronizes the two whenever the
    // table is not contiguous. validate() rejects such tables; this keeps the
    // pairing correct on any path that reaches here without it (HEU-612).
    //
    // Empty min_rank means no threshold (ordinal 0).
    //
    // An empty table is the third member of this guard family and the one with
    // the worst failure mode. Without this it falls through: max_level is 0,
    // slots is empty, the gap map over an empty vec yields Ok, and the walk
    // gets dynamic_thresholds: Some(&[]) — no level gated, no rate in the
    // table, so every rate falls to zero and the call pays nobody without
    // saying why. validate() rejects it at load; this covers the direct
    // caller (HEU-670).
    if structure.streamline_commission.levels.is_empty() {
        return Err(CalculationError::ConfigError(
            "streamline dynamic_compression is empty; no level can pay".to_string(),
        ));
    }

    let max_level = structure
        .streamline_commission
        .levels
        .iter()
        .map(|l| l.level)
        .max()
        .expect("levels is non-empty; guarded above");
    let mut slots: Vec<Option<u16>> = vec![None; usize::from(max_level)];

    for level in &structure.streamline_commission.levels {
        // Levels are 1-based. A declared 0 would underflow the index below,
        // and a panic in the worker is worse than the bug being fixed.
        if level.level < 1 {
            return Err(CalculationError::ConfigError(
                "streamline dynamic_compression level 0 is invalid; levels are 1-based".to_string(),
            ));
        }
        let ordinal = if level.min_rank.is_empty() {
            0
        } else {
            rank_ordinals
                .get(level.min_rank.as_str())
                .copied()
                .ok_or_else(|| {
                    CalculationError::ConfigError(format!(
                        "streamline level {} references unknown rank {:?}",
                        level.level, level.min_rank
                    ))
                })?
        };
        // In bounds: slots is sized to max_level, and the guard above proved
        // level.level >= 1.
        slots[usize::from(level.level) - 1] = Some(ordinal);
    }

    // A gap means no threshold was declared for that level. There is no safe
    // default here: 0 pays everyone, and every other value gates somebody.
    // Refuse.
    let thresholds: Vec<u16> = slots
        .into_iter()
        .enumerate()
        .map(|(idx, slot)| {
            slot.ok_or_else(|| {
                CalculationError::ConfigError(format!(
                    "streamline dynamic_compression has no entry for level {}",
                    idx + 1
                ))
            })
        })
        .collect::<Result<_, _>>()?;

    walk::validate_snapshots(plan, snapshots, engine.member_ids())?;

    let multiplier = structure
        .streamline_commission
        .volume_to_dollar_multiplier
        .unwrap_or(plan.volume.volume_to_dollar_multiplier);

    // Build a rate table where every rank maps to the same per-level percents.
    // The dynamic threshold check handles rank gating separately.
    let mut level_rates = BTreeMap::new();
    for level in &structure.streamline_commission.levels {
        level_rates.insert(level.level, level.percent);
    }
    let mut rate_table: BTreeMap<String, BTreeMap<u8, AuthoredDec>> = BTreeMap::new();
    for rank in &plan.ranks {
        rate_table.insert(rank.name.clone(), level_rates.clone());
    }

    // Validate every source before any stream is walked.
    //
    // The checks run per source rather than per check across the slice, so a
    // faulty source's first failing check is the error that surfaces.
    for source in volume {
        walk::validate_cv(source)?;
        if !engine.contains_member(source.source_id) {
            return Err(CalculationError::SourceNotInTree(source.source_id));
        }
        if !snapshots.contains_key(&source.source_id) {
            return Err(CalculationError::SourceNotInSnapshot(source.source_id));
        }
    }

    let max_depth = structure.streamline_commission.max_depth;

    let mut all_earnings = Vec::new();
    // Outside the per-stream loop on purpose: one collector accumulates every
    // stream's walks, so their ids stay unique across the response.
    let mut walks = WalkCollector::new();

    let leg_counts = active_leg_counts(engine, snapshots, &plan.eligibility);
    let eligibility_cache =
        walk::evaluate_eligibility_with(snapshots, &plan.eligibility, |user_id| {
            leg_counts.get(&user_id).copied().unwrap_or(0)
        });

    // Visit streams in id order so a failed calculation names the same operands every run.
    let mut streams: Vec<_> = engine.all_streams().collect();
    streams.sort_unstable_by_key(|stream| stream.id);
    for stream in streams {
        // Filter volume to sources that are members of this stream.
        let stream_volume: Vec<&VolumeSource> = volume
            .iter()
            .filter(|v| stream.tree.contains(v.source_id))
            .collect();

        if stream_volume.is_empty() {
            continue;
        }

        let config = walk::LevelWalkConfig {
            max_depth,
            broad_pct: Dec::ONE,
            multiplier: multiplier.dec(),
            compression: None,
            threshold_ordinal: None,
            rank_ordinals: &rank_ordinals,
            rate_table: &rate_table,
            pass_up: None,
            dynamic_thresholds: Some(&thresholds),
            withheld_earner: stream.frozen.then_some(stream.owner_id),
        };

        // Convert filtered refs to owned slice for the walk.
        let owned_volume: Vec<VolumeSource> = stream_volume.iter().map(|v| (*v).clone()).collect();

        // The walks this stream is about to append start here.
        let stream_walks_from = walks.len();

        let earnings = walk::walk_level_commissions(
            &stream.tree.numbered(),
            &config,
            &eligibility_cache,
            snapshots,
            &owned_volume,
            |_| false,
            &mut walks,
        )?;

        // Stamp the stream on exactly the walks it produced.
        walks.stamp_stream(stream_walks_from, stream.id);

        all_earnings.extend(earnings);
    }

    Ok(walk_order::assemble(
        all_earnings,
        walks.into_walks(),
        volume,
        &rank_ordinals,
        plan_identity,
        minor_units,
    ))
}

/// Count each person's eligible personal recruits, for active-leg tiers.
pub(crate) fn active_leg_counts(
    engine: &StreamlineEngine,
    snapshots: &HashMap<Uuid, DistributorSnapshot>,
    eligibility: &CommissionEligibility,
) -> HashMap<Uuid, u16> {
    let mut counts: HashMap<Uuid, u16> = HashMap::new();
    for (recruit, sponsor) in engine.true_sponsors() {
        let eligible = snapshots
            .get(recruit)
            .is_some_and(|snapshot| super::is_eligible(snapshot, eligibility));
        if eligible {
            let count = counts.entry(*sponsor).or_default();
            *count = count.saturating_add(1);
        }
    }
    counts
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::commission::StepOutcome;
    use crate::commission::test_helpers;
    use crate::config::streamline::{
        FreezeOnDemotion, StreamAssignmentMode, StreamlineCommissionConfig, StreamlineLevel,
    };
    use crate::streamline::engine::StreamlineConfig;
    use crate::{assert_d, d};

    fn test_uuid(n: u8) -> Uuid {
        crate::tree::test_helpers::test_uuid(n)
    }

    fn make_structure(levels: Vec<StreamlineLevel>, max_depth: u8) -> StreamlineStructureConfig {
        StreamlineStructureConfig {
            id: crate::test_support::plan_structure_id(1),
            name: "test_streamline".to_string(),
            streamline_commission: StreamlineCommissionConfig {
                volume_to_dollar_multiplier: Some(d!(1.0)),
                max_depth,
                levels,
                stream_config: None,
            },
        }
    }

    fn make_engine(n_members: u8) -> StreamlineEngine {
        let config = StreamlineConfig {
            assignment_mode: StreamAssignmentMode::SponsorStream,
            enrollment_stream_choice: false,
            freeze_on_demotion: FreezeOnDemotion::FreezeOwner,
        };
        let mut engine = StreamlineEngine::new(config, 1000);
        for i in 1..=n_members {
            if i == 1 {
                engine
                    .add_member(test_uuid(i), test_uuid(99), 1000 + i as i64, None)
                    .unwrap();
            } else {
                engine
                    .add_member(test_uuid(i), test_uuid(1), 1000 + i as i64, None)
                    .unwrap();
            }
        }
        engine
    }

    fn rank_def(name: &str, ordinal: u16) -> crate::config::rank::RankDefinition {
        test_helpers::make_rank(name, ordinal, vec!["test_streamline".to_string()])
    }

    fn level(n: u8, min_rank: &str, percent: AuthoredDec) -> StreamlineLevel {
        StreamlineLevel {
            level: n,
            min_rank: min_rank.to_string(),
            percent,
        }
    }

    #[test]
    fn a_removed_members_recruits_count_as_active_legs_of_its_sponsor() {
        let config = StreamlineConfig {
            assignment_mode: StreamAssignmentMode::SponsorStream,
            enrollment_stream_choice: false,
            freeze_on_demotion: FreezeOnDemotion::FreezeOwner,
        };
        let mut engine = StreamlineEngine::new(config, 1000);
        engine
            .add_member(test_uuid(1), test_uuid(99), 1001, None)
            .unwrap();
        for (member, sponsor) in [(2, 1), (3, 2), (4, 2)] {
            engine
                .add_member(
                    test_uuid(member),
                    test_uuid(sponsor),
                    1000 + member as i64,
                    None,
                )
                .unwrap();
        }
        engine.remove_member(test_uuid(2), 1010).unwrap();
        let stream = engine.get_stream(1).unwrap();
        for member in [3, 4] {
            let sponsor = stream.tree.get_sponsor(test_uuid(member)).unwrap();
            assert_eq!(sponsor.map(|s| s.user_id), Some(test_uuid(1)));
        }

        let structure = make_structure(
            vec![
                level(1, "associate", d!(0.05)),
                level(2, "associate", d!(0.04)),
            ],
            5,
        );
        let eligibility = crate::config::eligibility::CommissionEligibility {
            active_leg_tiers: vec![
                crate::config::eligibility::ActiveLegTier {
                    min_active_legs: 0,
                    max_commission_depth: 1,
                },
                crate::config::eligibility::ActiveLegTier {
                    min_active_legs: 2,
                    max_commission_depth: 2,
                },
            ],
            ..test_helpers::default_eligibility()
        };
        let mut plan = test_helpers::build_test_plan(
            eligibility,
            crate::config::StructureConfig::Streamline(structure.clone()),
            "test_streamline",
        );
        plan.ranks = vec![rank_def("associate", 1)];

        let snapshots: HashMap<Uuid, DistributorSnapshot> = (1..=4)
            .map(|i| (test_uuid(i), test_helpers::eligible_snapshot()))
            .collect();
        let volume = vec![VolumeSource {
            source_id: test_uuid(4),
            cv_amount: d!(100.0),
        }];

        let earnings = calculate_streamline(
            &engine,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;

        let earners: Vec<(Uuid, u8)> = earnings.iter().map(|e| (e.earner_id, e.level)).collect();
        assert_eq!(earners, vec![(test_uuid(1), 2), (test_uuid(3), 1)]);
    }

    #[test]
    fn a_streamline_pays_the_same_after_people_leave_as_after_a_restore_or_a_fresh_build() {
        use crate::streamline::change::StreamStep;

        let join = |n: u8| StreamStep::Join {
            user_id: test_uuid(n),
            stream_id: 1,
            sponsor_id: None,
            enrolled_at: n as i64,
        };
        let leave = |n: u8| StreamStep::Leave {
            user_id: test_uuid(n),
        };
        let built = |people: &[u8]| {
            let mut engine = StreamlineEngine::without_settings();
            let mut steps = vec![StreamStep::OpenStreams {
                first_stream_id: 1,
                count: 1,
                owner_id: test_uuid(people[0]),
                created_at: people[0] as i64,
            }];
            steps.extend(people[1..].iter().map(|&n| join(n)));
            engine.apply_stream_change(&steps).unwrap();
            engine
        };
        let ownerless = StreamStep::SetOwner {
            stream_ids: vec![1],
            owner_id: None,
        };
        let mut changed = built(&[1, 2, 3, 4, 5, 6, 7, 8]);
        for steps in [
            vec![leave(1), ownerless.clone()],
            vec![leave(4)],
            vec![leave(8)],
        ] {
            changed.apply_stream_change(&steps).unwrap();
        }
        let saved = serde_json::to_string(&changed).unwrap();
        let restored: StreamlineEngine = serde_json::from_str(&saved).unwrap();
        assert_eq!(restored.validate_restored(), Ok(()));
        let mut fresh = built(&[2, 3, 5, 6, 7]);
        fresh.apply_stream_change(&[ownerless]).unwrap();

        let structure = make_structure(
            vec![
                level(1, "associate", d!(0.05)),
                level(2, "associate", d!(0.04)),
                level(3, "associate", d!(0.03)),
            ],
            2,
        );
        let mut plan = test_helpers::build_test_plan(
            test_helpers::default_eligibility(),
            crate::config::StructureConfig::Streamline(structure.clone()),
            "test_streamline",
        );
        plan.ranks = vec![rank_def("associate", 1)];
        let snapshots: HashMap<Uuid, DistributorSnapshot> = (1..=8)
            .map(|n| (test_uuid(n), test_helpers::eligible_snapshot()))
            .collect();
        let volume: Vec<VolumeSource> = [2, 3, 5, 6, 7]
            .into_iter()
            .map(|n| VolumeSource {
                source_id: test_uuid(n),
                cv_amount: d!(100.0),
            })
            .collect();
        let pay = |engine: &StreamlineEngine| {
            calculate_streamline(
                engine,
                &plan,
                &structure,
                &snapshots,
                &volume,
                &crate::test_support::test_plan_identity(),
            )
            .unwrap()
        };

        let paid = pay(&changed);

        let earnings: Vec<(Uuid, Uuid, u8)> = paid
            .earnings
            .iter()
            .map(|e| (e.earner_id, e.source_id, e.level))
            .collect();
        let expected: Vec<(Uuid, Uuid, u8)> = [
            (2, 3, 1),
            (2, 5, 2),
            (3, 5, 1),
            (3, 6, 2),
            (5, 6, 1),
            (5, 7, 2),
            (6, 7, 1),
        ]
        .into_iter()
        .map(|(earner, source, level)| (test_uuid(earner), test_uuid(source), level))
        .collect();
        assert_eq!(earnings, expected);
        let paid = serde_json::to_value(&paid).unwrap();
        assert_eq!(serde_json::to_value(pay(&restored)).unwrap(), paid);
        assert_eq!(serde_json::to_value(pay(&fresh)).unwrap(), paid);
    }

    #[test]
    fn every_streamline_walk_carries_its_stream_id() {
        let engine = make_engine(5);
        let levels = vec![
            StreamlineLevel {
                level: 1,
                min_rank: "bronze".to_string(),
                percent: d!(0.05),
            },
            StreamlineLevel {
                level: 2,
                min_rank: "bronze".to_string(),
                percent: d!(0.04),
            },
            StreamlineLevel {
                level: 3,
                min_rank: "silver".to_string(),
                percent: d!(0.03),
            },
        ];
        let structure = make_structure(levels, 5);

        let mut plan = test_helpers::build_test_plan(
            test_helpers::default_eligibility(),
            crate::config::StructureConfig::Streamline(structure.clone()),
            "test_streamline",
        );
        // Add multiple ranks.
        plan.ranks = vec![
            crate::config::rank::RankDefinition {
                name: "associate".to_string(),
                ordinal: 1,
                qualification: crate::config::rank::RankQualification {
                    structures: vec![],
                    required_products: vec![],
                    window: None,
                    tenure: None,
                },
                qualified_structures: vec!["test_streamline".to_string()],
                demotion_policy: crate::config::rank::DemotionPolicy::PromotionOnly,
            },
            crate::config::rank::RankDefinition {
                name: "bronze".to_string(),
                ordinal: 2,
                qualification: crate::config::rank::RankQualification {
                    structures: vec![],
                    required_products: vec![],
                    window: None,
                    tenure: None,
                },
                qualified_structures: vec!["test_streamline".to_string()],
                demotion_policy: crate::config::rank::DemotionPolicy::PromotionOnly,
            },
            crate::config::rank::RankDefinition {
                name: "silver".to_string(),
                ordinal: 3,
                qualification: crate::config::rank::RankQualification {
                    structures: vec![],
                    required_products: vec![],
                    window: None,
                    tenure: None,
                },
                qualified_structures: vec!["test_streamline".to_string()],
                demotion_policy: crate::config::rank::DemotionPolicy::PromotionOnly,
            },
        ];

        let mut snapshots = HashMap::new();
        // Chain: 1 → 2 → 3 → 4 → 5
        // Node 1 = silver, 2 = bronze, 3 = associate, 4 = bronze, 5 = associate
        let ranks = ["silver", "bronze", "associate", "bronze", "associate"];
        for (i, rank) in ranks.iter().enumerate() {
            snapshots.insert(
                test_uuid((i + 1) as u8),
                DistributorSnapshot {
                    rank: rank.to_string(),
                    personal_volume: d!(150.0),
                    status: "active".to_string(),
                    has_order_in_period: true,
                },
            );
        }

        // Volume at node 5 (bottom of chain).
        let volume = vec![VolumeSource {
            source_id: test_uuid(5),
            cv_amount: d!(100.0),
        }];

        let result = calculate_streamline(
            &engine,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap();

        assert!(!result.walks.is_empty(), "the fixture must produce a walk");

        // Every streamline walk names the stream it came from, so walks from
        // different streams never tie on the stream key.
        for w in &result.walks {
            assert!(
                w.stream_id.is_some(),
                "a streamline walk must carry its stream id, got {w:?}"
            );
        }

        // No determinism check here. It would be vacuous: this fixture has a
        // single stream, and re-running against the same `StreamlineEngine`
        // reuses one `HashMap` with a fixed `RandomState`, so the iteration
        // order is identical by construction rather than by the sort.
        // `walk_order::tests::streams_sort_ascending_within_a_kind` pins the
        // ordering one layer down, where it can actually fail.
    }

    #[test]
    fn single_stream_dynamic_compression() {
        let engine = make_engine(5);
        let levels = vec![
            StreamlineLevel {
                level: 1,
                min_rank: "bronze".to_string(),
                percent: d!(0.05),
            },
            StreamlineLevel {
                level: 2,
                min_rank: "bronze".to_string(),
                percent: d!(0.04),
            },
            StreamlineLevel {
                level: 3,
                min_rank: "silver".to_string(),
                percent: d!(0.03),
            },
        ];
        let structure = make_structure(levels, 5);

        let mut plan = test_helpers::build_test_plan(
            test_helpers::default_eligibility(),
            crate::config::StructureConfig::Streamline(structure.clone()),
            "test_streamline",
        );
        // Add multiple ranks.
        plan.ranks = vec![
            crate::config::rank::RankDefinition {
                name: "associate".to_string(),
                ordinal: 1,
                qualification: crate::config::rank::RankQualification {
                    structures: vec![],
                    required_products: vec![],
                    window: None,
                    tenure: None,
                },
                qualified_structures: vec!["test_streamline".to_string()],
                demotion_policy: crate::config::rank::DemotionPolicy::PromotionOnly,
            },
            crate::config::rank::RankDefinition {
                name: "bronze".to_string(),
                ordinal: 2,
                qualification: crate::config::rank::RankQualification {
                    structures: vec![],
                    required_products: vec![],
                    window: None,
                    tenure: None,
                },
                qualified_structures: vec!["test_streamline".to_string()],
                demotion_policy: crate::config::rank::DemotionPolicy::PromotionOnly,
            },
            crate::config::rank::RankDefinition {
                name: "silver".to_string(),
                ordinal: 3,
                qualification: crate::config::rank::RankQualification {
                    structures: vec![],
                    required_products: vec![],
                    window: None,
                    tenure: None,
                },
                qualified_structures: vec!["test_streamline".to_string()],
                demotion_policy: crate::config::rank::DemotionPolicy::PromotionOnly,
            },
        ];

        let mut snapshots = HashMap::new();
        // Chain: 1 → 2 → 3 → 4 → 5
        // Node 1 = silver, 2 = bronze, 3 = associate, 4 = bronze, 5 = associate
        let ranks = ["silver", "bronze", "associate", "bronze", "associate"];
        for (i, rank) in ranks.iter().enumerate() {
            snapshots.insert(
                test_uuid((i + 1) as u8),
                DistributorSnapshot {
                    rank: rank.to_string(),
                    personal_volume: d!(150.0),
                    status: "active".to_string(),
                    has_order_in_period: true,
                },
            );
        }

        // Volume at node 5 (bottom of chain).
        let volume = vec![VolumeSource {
            source_id: test_uuid(5),
            cv_amount: d!(100.0),
        }];

        let earnings = calculate_streamline(
            &engine,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;

        // Walk upline from 5: 4 (bronze, qualifies L1), 3 (associate, skipped L2),
        // 2 (bronze, qualifies L2), 1 (silver, qualifies L3).
        //
        // Assert the shape, not the count. Ungated, the walk pays 4, 3 and 2 —
        // also three earnings, so a length check passes either way and never
        // sees the compression this test is named for.
        let shape: Vec<(Uuid, u8, Option<Dec>)> = earnings
            .iter()
            .map(|e| (e.earner_id, e.level, e.rate))
            .collect();
        assert_eq!(
            shape,
            vec![
                (test_uuid(1), 3, Some(d!(0.03))),
                (test_uuid(2), 2, Some(d!(0.04))),
                (test_uuid(4), 1, Some(d!(0.05))),
            ]
        );
    }

    #[test]
    fn an_owner_earns_from_a_recruit_in_their_earned_stream() {
        let config = StreamlineConfig {
            assignment_mode: StreamAssignmentMode::SponsorStream,
            enrollment_stream_choice: true,
            freeze_on_demotion: FreezeOnDemotion::FreezeOwner,
        };
        let mut engine = StreamlineEngine::new(config, 1000);
        engine
            .add_member(test_uuid(1), test_uuid(99), 1000, None)
            .unwrap();
        engine.expand_streams(test_uuid(1), 2, 1001).unwrap();
        engine
            .add_member(test_uuid(2), test_uuid(1), 1002, Some(2))
            .unwrap();

        let structure = make_structure(vec![level(1, "associate", d!(0.10))], 5);
        let plan = test_helpers::build_test_plan(
            test_helpers::default_eligibility(),
            crate::config::StructureConfig::Streamline(structure.clone()),
            "test_streamline",
        );
        let snapshots: HashMap<Uuid, DistributorSnapshot> = (1..=2)
            .map(|i| (test_uuid(i), test_helpers::eligible_snapshot()))
            .collect();
        let volume = vec![VolumeSource {
            source_id: test_uuid(2),
            cv_amount: d!(100.0),
        }];

        let result = calculate_streamline(
            &engine,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap();

        let earners: Vec<(Uuid, u8)> = result
            .earnings
            .iter()
            .map(|e| (e.earner_id, e.level))
            .collect();
        assert_eq!(earners, vec![(test_uuid(1), 1)]);
        assert_eq!(result.walks[0].stream_id, Some(2));
    }

    #[test]
    fn an_owners_own_purchase_walks_each_seat_and_pays_nobody() {
        let mut engine = make_engine(1);
        engine.expand_streams(test_uuid(1), 2, 1001).unwrap();

        let structure = make_structure(vec![level(1, "associate", d!(0.10))], 5);
        let plan = test_helpers::build_test_plan(
            test_helpers::default_eligibility(),
            crate::config::StructureConfig::Streamline(structure.clone()),
            "test_streamline",
        );
        let snapshots: HashMap<Uuid, DistributorSnapshot> =
            HashMap::from([(test_uuid(1), test_helpers::eligible_snapshot())]);
        let volume = vec![VolumeSource {
            source_id: test_uuid(1),
            cv_amount: d!(100.0),
        }];

        let result = calculate_streamline(
            &engine,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap();

        assert!(result.earnings.is_empty());
        let walked: Vec<(Option<u32>, usize)> = result
            .walks
            .iter()
            .map(|w| (w.stream_id, w.steps.len()))
            .collect();
        assert_eq!(walked, vec![(Some(1), 0), (Some(2), 0)]);
    }

    fn two_tier_plan(
        structure: &StreamlineStructureConfig,
        two_leg_depth: u16,
    ) -> CompensationPlan {
        let eligibility = crate::config::eligibility::CommissionEligibility {
            active_leg_tiers: vec![
                crate::config::eligibility::ActiveLegTier {
                    min_active_legs: 0,
                    max_commission_depth: 1,
                },
                crate::config::eligibility::ActiveLegTier {
                    min_active_legs: 2,
                    max_commission_depth: two_leg_depth,
                },
            ],
            ..test_helpers::default_eligibility()
        };
        let mut plan = test_helpers::build_test_plan(
            eligibility,
            crate::config::StructureConfig::Streamline(structure.clone()),
            "test_streamline",
        );
        plan.ranks = vec![rank_def("associate", 1)];
        plan
    }

    fn earners_of(
        engine: &StreamlineEngine,
        plan: &CompensationPlan,
        structure: &StreamlineStructureConfig,
        sources: &[u8],
        ineligible: &[u8],
    ) -> Vec<(Uuid, Uuid, u8)> {
        let snapshots: HashMap<Uuid, DistributorSnapshot> = engine
            .member_ids()
            .map(|id| {
                let mut snapshot = test_helpers::eligible_snapshot();
                if ineligible.iter().any(|&n| test_uuid(n) == id) {
                    snapshot.personal_volume = d!(0.0);
                }
                (id, snapshot)
            })
            .collect();
        let volume: Vec<VolumeSource> = sources
            .iter()
            .map(|&n| VolumeSource {
                source_id: test_uuid(n),
                cv_amount: d!(100.0),
            })
            .collect();
        let mut earners: Vec<(Uuid, Uuid, u8)> = calculate_streamline(
            engine,
            plan,
            structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings
        .iter()
        .map(|e| (e.earner_id, e.source_id, e.level))
        .collect();
        earners.sort();
        earners
    }

    /// Member 1 sits atop streams 1 and 2, with recruit 2 in stream 1 and
    /// recruit 3 in stream 2. Member 4 is under 2, and member 5 is under 3.
    fn one_recruit_in_each_of_two_streams() -> (StreamlineEngine, StreamlineStructureConfig) {
        let config = StreamlineConfig {
            assignment_mode: StreamAssignmentMode::SponsorStream,
            enrollment_stream_choice: true,
            freeze_on_demotion: FreezeOnDemotion::FreezeOwner,
        };
        let mut engine = StreamlineEngine::new(config, 1000);
        engine
            .add_member(test_uuid(1), test_uuid(99), 1000, None)
            .unwrap();
        engine.expand_streams(test_uuid(1), 2, 1001).unwrap();
        engine
            .add_member(test_uuid(2), test_uuid(1), 1002, None)
            .unwrap();
        engine
            .add_member(test_uuid(3), test_uuid(1), 1003, Some(2))
            .unwrap();
        engine
            .add_member(test_uuid(4), test_uuid(2), 1004, None)
            .unwrap();
        engine
            .add_member(test_uuid(5), test_uuid(3), 1005, None)
            .unwrap();
        let structure = make_structure(
            vec![
                level(1, "associate", d!(0.05)),
                level(2, "associate", d!(0.04)),
            ],
            5,
        );
        (engine, structure)
    }

    #[test]
    fn active_legs_count_per_person_across_streams() {
        let (engine, structure) = one_recruit_in_each_of_two_streams();
        let plan = two_tier_plan(&structure, 2);

        let mut expected = vec![
            (test_uuid(1), test_uuid(4), 2),
            (test_uuid(1), test_uuid(5), 2),
            (test_uuid(2), test_uuid(4), 1),
            (test_uuid(3), test_uuid(5), 1),
        ];
        expected.sort();
        assert_eq!(
            earners_of(&engine, &plan, &structure, &[4, 5], &[]),
            expected
        );
    }

    #[test]
    fn an_ineligible_recruit_is_not_an_active_leg() {
        let (engine, structure) = one_recruit_in_each_of_two_streams();
        let plan = two_tier_plan(&structure, 2);

        assert_eq!(
            earners_of(&engine, &plan, &structure, &[4, 5], &[3]),
            vec![(test_uuid(2), test_uuid(4), 1)]
        );
    }

    #[test]
    fn a_removed_roots_recruits_stop_counting_as_legs_of_the_new_root() {
        let mut engine = make_engine(1);
        for (member, sponsor) in [(2, 1), (3, 1), (4, 1), (5, 4)] {
            engine
                .add_member(
                    test_uuid(member),
                    test_uuid(sponsor),
                    1000 + member as i64,
                    None,
                )
                .unwrap();
        }
        engine.remove_member(test_uuid(1), 1010).unwrap();
        let stream = engine.get_stream(1).unwrap();
        for member in [3, 4] {
            let sponsor = stream.tree.get_sponsor(test_uuid(member)).unwrap();
            assert_eq!(sponsor.map(|s| s.user_id), Some(test_uuid(2)));
        }
        let structure = make_structure(
            vec![
                level(1, "associate", d!(0.05)),
                level(2, "associate", d!(0.04)),
                level(3, "associate", d!(0.03)),
            ],
            5,
        );
        let plan = two_tier_plan(&structure, 3);

        assert_eq!(
            earners_of(&engine, &plan, &structure, &[5], &[]),
            vec![(test_uuid(4), test_uuid(5), 1)]
        );
    }

    #[test]
    fn a_frozen_stream_the_source_is_not_in_leaves_its_pay_alone() {
        let config = StreamlineConfig {
            assignment_mode: StreamAssignmentMode::SponsorStream,
            enrollment_stream_choice: false,
            freeze_on_demotion: FreezeOnDemotion::FreezeOwner,
        };
        let mut engine = StreamlineEngine::new(config, 1000);
        engine
            .add_member(test_uuid(1), test_uuid(99), 1000, None)
            .unwrap();
        engine
            .add_member(test_uuid(2), test_uuid(1), 1001, None)
            .unwrap();
        engine.expand_streams(test_uuid(1), 2, 1002).unwrap();
        // Freeze stream 2.
        engine
            .update_stream_allowance(test_uuid(1), 1, 2000)
            .unwrap();

        let levels = vec![StreamlineLevel {
            level: 1,
            min_rank: "associate".to_string(),
            percent: d!(0.10),
        }];
        let structure = make_structure(levels, 5);

        let plan = test_helpers::build_test_plan(
            test_helpers::default_eligibility(),
            crate::config::StructureConfig::Streamline(structure.clone()),
            "test_streamline",
        );

        let mut snapshots = HashMap::new();
        for i in 1..=2 {
            snapshots.insert(test_uuid(i), test_helpers::eligible_snapshot());
        }

        let volume = vec![VolumeSource {
            source_id: test_uuid(2),
            cv_amount: d!(100.0),
        }];

        let earnings = calculate_streamline(
            &engine,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;
        // Node 1 earns from node 2's volume in stream 1.
        assert_eq!(earnings.len(), 1);
        assert_eq!(earnings[0].earner_id, test_uuid(1));
    }

    #[test]
    fn monoline_no_rank_gating() {
        let engine = make_engine(3);
        // All min_rank = "associate", so no level gates anyone out.
        let levels = vec![
            StreamlineLevel {
                level: 1,
                min_rank: "associate".to_string(),
                percent: d!(0.10),
            },
            StreamlineLevel {
                level: 2,
                min_rank: "associate".to_string(),
                percent: d!(0.05),
            },
        ];
        let structure = make_structure(levels, 5);

        let plan = test_helpers::build_test_plan(
            test_helpers::default_eligibility(),
            crate::config::StructureConfig::Streamline(structure.clone()),
            "test_streamline",
        );

        let mut snapshots = HashMap::new();
        for i in 1..=3 {
            snapshots.insert(test_uuid(i), test_helpers::eligible_snapshot());
        }

        // Volume at node 3. Walk upline: 2, 1.
        let volume = vec![VolumeSource {
            source_id: test_uuid(3),
            cv_amount: d!(100.0),
        }];

        let earnings = calculate_streamline(
            &engine,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;
        // Both nodes 2 and 1 earn (no rank gating = monoline).
        assert_eq!(earnings.len(), 2);
    }

    #[test]
    fn an_owner_alone_in_two_streams_earns_nothing() {
        let config = StreamlineConfig {
            assignment_mode: StreamAssignmentMode::SponsorStream,
            enrollment_stream_choice: false,
            freeze_on_demotion: FreezeOnDemotion::FreezeOwner,
        };
        let mut engine = StreamlineEngine::new(config, 1000);
        engine
            .add_member(test_uuid(1), test_uuid(99), 1000, None)
            .unwrap();
        engine.expand_streams(test_uuid(1), 2, 1001).unwrap();

        let levels = vec![StreamlineLevel {
            level: 1,
            min_rank: "associate".to_string(),
            percent: d!(0.10),
        }];
        let structure = make_structure(levels, 5);

        let plan = test_helpers::build_test_plan(
            test_helpers::default_eligibility(),
            crate::config::StructureConfig::Streamline(structure.clone()),
            "test_streamline",
        );

        let mut snapshots = HashMap::new();
        snapshots.insert(test_uuid(1), test_helpers::eligible_snapshot());

        // Member 1 is the top member of both streams.
        let volume = vec![VolumeSource {
            source_id: test_uuid(1),
            cv_amount: d!(100.0),
        }];

        let earnings = calculate_streamline(
            &engine,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;
        // Nobody sits above member 1 in either stream.
        assert_eq!(earnings.len(), 0);
    }

    #[test]
    fn max_depth_cutoff() {
        let engine = make_engine(5);
        let levels = vec![
            StreamlineLevel {
                level: 1,
                min_rank: "associate".to_string(),
                percent: d!(0.10),
            },
            StreamlineLevel {
                level: 2,
                min_rank: "associate".to_string(),
                percent: d!(0.05),
            },
        ];
        // Max depth = 2 but chain is 4 deep.
        let structure = make_structure(levels, 2);

        let plan = test_helpers::build_test_plan(
            test_helpers::default_eligibility(),
            crate::config::StructureConfig::Streamline(structure.clone()),
            "test_streamline",
        );

        let mut snapshots = HashMap::new();
        for i in 1..=5 {
            snapshots.insert(test_uuid(i), test_helpers::eligible_snapshot());
        }

        let volume = vec![VolumeSource {
            source_id: test_uuid(5),
            cv_amount: d!(100.0),
        }];

        let earnings = calculate_streamline(
            &engine,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
        .earnings;
        // Only 2 levels paid (depth cutoff), not 4.
        assert_eq!(earnings.len(), 2);
    }

    #[test]
    fn calculate_streamline_refuses_an_unknown_plan_currency() {
        let engine = make_engine(5);
        let structure = make_structure(vec![level(1, "associate", d!(0.10))], 5);
        let mut plan = test_helpers::build_test_plan(
            test_helpers::default_eligibility(),
            crate::config::StructureConfig::Streamline(structure.clone()),
            "test_streamline",
        );
        plan.volume.base_currency = "ZZZ".to_string();
        let err = calculate_streamline(
            &engine,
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
    fn calculate_streamline_rejects_a_rank_not_in_the_ladder() {
        let engine = make_engine(5);
        let structure = make_structure(
            vec![
                level(1, "associate", d!(0.10)),
                level(2, "bronze", d!(0.05)),
            ],
            5,
        );
        let mut plan = test_helpers::build_test_plan(
            test_helpers::default_eligibility(),
            crate::config::StructureConfig::Streamline(structure.clone()),
            "test_streamline",
        );
        // Ordinals are 1-based. HEU-723.
        plan.ranks = vec![rank_def("associate", 1), rank_def("bronze", 2)];

        // Node 1 asserts a rank the ladder does not hold.
        let mut snapshots = HashMap::new();
        let ranks = ["diamond", "bronze", "associate", "bronze", "associate"];
        for (i, rank) in ranks.iter().enumerate() {
            snapshots.insert(
                test_uuid((i + 1) as u8),
                DistributorSnapshot {
                    rank: rank.to_string(),
                    personal_volume: d!(150.0),
                    status: "active".to_string(),
                    has_order_in_period: true,
                },
            );
        }

        let volume = vec![VolumeSource {
            source_id: test_uuid(5),
            cv_amount: d!(100.0),
        }];

        let err = calculate_streamline(
            &engine,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap_err();

        assert_eq!(
            err,
            CalculationError::UnknownSnapshotRank(test_uuid(1), "diamond".to_string())
        );
    }

    #[test]
    fn calculate_streamline_rejects_a_negative_personal_volume() {
        let engine = make_engine(5);
        let structure = make_structure(
            vec![
                level(1, "associate", d!(0.10)),
                level(2, "bronze", d!(0.05)),
            ],
            5,
        );
        let mut plan = test_helpers::build_test_plan(
            test_helpers::default_eligibility(),
            crate::config::StructureConfig::Streamline(structure.clone()),
            "test_streamline",
        );
        plan.ranks = vec![rank_def("associate", 1), rank_def("bronze", 2)];

        let mut snapshots = HashMap::new();
        let ranks = ["associate", "bronze", "associate", "bronze", "associate"];
        for (i, rank) in ranks.iter().enumerate() {
            snapshots.insert(
                test_uuid((i + 1) as u8),
                DistributorSnapshot {
                    rank: rank.to_string(),
                    personal_volume: d!(150.0),
                    status: "active".to_string(),
                    has_order_in_period: true,
                },
            );
        }
        snapshots.get_mut(&test_uuid(1)).unwrap().personal_volume = d!(-0.5);

        let volume = vec![VolumeSource {
            source_id: test_uuid(5),
            cv_amount: d!(100.0),
        }];

        let err = calculate_streamline(
            &engine,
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
                    if id == test_uuid(1) && pv == d!(-0.5)
            ),
            "got {err:?}"
        );
    }

    /// Records the boundary of what the ladder check buys: a rank the plan
    /// defines is accepted even if the distributor has not earned it, so an
    /// over-claim still clears a level threshold.
    ///
    /// This pins the narrow half. Streamline maps every rank to the same
    /// per-level percents, so here an over-claim moves qualification only. In
    /// unilevel and matrix the rate row is keyed by the asserted rank, so it
    /// moves price too, and nothing pins that. HEU-714.
    ///
    /// The neighbouring shuffled-table test asserts the same shape for a
    /// different reason. This one is what fails if the ladder check ever grows
    /// an entitlement check.
    #[test]
    fn an_in_ladder_over_claim_clears_a_level_threshold() {
        let engine = make_engine(5);
        let structure = make_structure(
            vec![
                level(1, "associate", d!(0.10)),
                level(2, "bronze", d!(0.05)),
                level(3, "silver", d!(0.02)),
            ],
            5,
        );
        let mut plan = test_helpers::build_test_plan(
            test_helpers::default_eligibility(),
            crate::config::StructureConfig::Streamline(structure.clone()),
            "test_streamline",
        );
        // Ordinals are 1-based. HEU-723.
        plan.ranks = vec![
            rank_def("associate", 1),
            rank_def("bronze", 2),
            rank_def("silver", 3),
        ];

        // Chain 1 -> 2 -> 3 -> 4 -> 5. Volume at 5 walks up 4, 3, 2, 1.
        // Node 1 asserts silver, which the ladder holds, so the check passes it
        // through and the level-3 threshold is cleared.
        let mut snapshots = HashMap::new();
        let ranks = ["silver", "bronze", "associate", "bronze", "associate"];
        for (i, rank) in ranks.iter().enumerate() {
            snapshots.insert(
                test_uuid((i + 1) as u8),
                DistributorSnapshot {
                    rank: rank.to_string(),
                    personal_volume: d!(150.0),
                    status: "active".to_string(),
                    has_order_in_period: true,
                },
            );
        }

        let volume = vec![VolumeSource {
            source_id: test_uuid(5),
            cv_amount: d!(100.0),
        }];

        let earnings = calculate_streamline(
            &engine,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .expect("an in-ladder rank is accepted")
        .earnings;

        let top = earnings
            .iter()
            .find(|e| e.earner_id == test_uuid(1))
            .expect("the asserted silver rank did not clear the level-3 threshold");
        assert_eq!(
            earnings
                .iter()
                .filter(|e| e.earner_id == test_uuid(1))
                .count(),
            1
        );
        assert_eq!(top.level, 3);
        assert_eq!(top.rate, Some(d!(0.02)));
        assert_d!(top.dollar_amount, 2.0);
    }

    /// Pins the rank check above the per-source checks. This input is bad on
    /// both counts, so only the check order decides which error surfaces.
    #[test]
    fn streamline_unknown_rank_wins_over_invalid_cv() {
        let engine = make_engine(5);
        let structure = make_structure(
            vec![
                level(1, "associate", d!(0.10)),
                level(2, "bronze", d!(0.05)),
            ],
            5,
        );
        let mut plan = test_helpers::build_test_plan(
            test_helpers::default_eligibility(),
            crate::config::StructureConfig::Streamline(structure.clone()),
            "test_streamline",
        );
        plan.ranks = vec![rank_def("associate", 1), rank_def("bronze", 2)];

        let mut snapshots = HashMap::new();
        let ranks = ["diamond", "bronze", "associate", "bronze", "associate"];
        for (i, rank) in ranks.iter().enumerate() {
            snapshots.insert(
                test_uuid((i + 1) as u8),
                DistributorSnapshot {
                    rank: rank.to_string(),
                    personal_volume: d!(150.0),
                    status: "active".to_string(),
                    has_order_in_period: true,
                },
            );
        }

        let volume = vec![VolumeSource {
            source_id: test_uuid(5),
            cv_amount: d!(-50.0),
        }];

        let err = calculate_streamline(
            &engine,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap_err();

        assert_eq!(
            err,
            CalculationError::UnknownSnapshotRank(test_uuid(1), "diamond".to_string())
        );
    }

    /// Pins the rank check below all four dynamic-compression config guards: a
    /// broken plan still reports before one bad snapshot rank. This input is
    /// bad on both counts.
    ///
    /// Declares level 2 and not level 1, which trips the gap guard, the last
    /// of the four. Tripping the first would leave the test green for a
    /// placement between any two of them.
    #[test]
    fn streamline_config_error_wins_over_unknown_rank() {
        let engine = make_engine(5);
        let structure = make_structure(vec![level(2, "associate", d!(0.10))], 5);
        let mut plan = test_helpers::build_test_plan(
            test_helpers::default_eligibility(),
            crate::config::StructureConfig::Streamline(structure.clone()),
            "test_streamline",
        );
        plan.ranks = vec![rank_def("associate", 1), rank_def("bronze", 2)];

        let mut snapshots = HashMap::new();
        snapshots.insert(
            test_uuid(1),
            DistributorSnapshot {
                rank: "diamond".to_string(),
                personal_volume: d!(150.0),
                status: "active".to_string(),
                has_order_in_period: true,
            },
        );

        let volume = vec![VolumeSource {
            source_id: test_uuid(5),
            cv_amount: d!(100.0),
        }];

        let err = calculate_streamline(
            &engine,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .unwrap_err();

        // Pins which of the four guards fired, so the docblock above stays
        // true if a refactor changes the order.
        match err {
            CalculationError::ConfigError(msg) => {
                assert!(msg.contains("no entry for level 1"), "wrong guard: {msg}")
            }
            other => panic!("expected ConfigError, got {other:?}"),
        }
    }

    #[test]
    fn shuffled_table_pairs_threshold_to_declared_level() {
        // calculate_streamline is reachable without validate(), so a shuffled
        // table must pair each threshold with its own declared level's rate,
        // not with its position in the vector (HEU-612).
        let engine = make_engine(5);

        let sorted = vec![
            level(1, "associate", d!(0.10)),
            level(2, "bronze", d!(0.05)),
            level(3, "silver", d!(0.02)),
        ];
        let shuffled = vec![
            level(3, "silver", d!(0.02)),
            level(1, "associate", d!(0.10)),
            level(2, "bronze", d!(0.05)),
        ];

        let run = |levels: Vec<StreamlineLevel>| {
            let structure = make_structure(levels, 5);
            let mut plan = test_helpers::build_test_plan(
                test_helpers::default_eligibility(),
                crate::config::StructureConfig::Streamline(structure.clone()),
                "test_streamline",
            );
            plan.ranks = vec![
                rank_def("associate", 1),
                rank_def("bronze", 2),
                rank_def("silver", 3),
            ];

            let mut snapshots = HashMap::new();
            // Chain 1 -> 2 -> 3 -> 4 -> 5. Volume at 5 walks up 4, 3, 2, 1.
            let ranks = ["silver", "bronze", "associate", "bronze", "associate"];
            for (i, rank) in ranks.iter().enumerate() {
                snapshots.insert(
                    test_uuid((i + 1) as u8),
                    DistributorSnapshot {
                        rank: rank.to_string(),
                        personal_volume: d!(150.0),
                        status: "active".to_string(),
                        has_order_in_period: true,
                    },
                );
            }

            let volume = vec![VolumeSource {
                source_id: test_uuid(5),
                cv_amount: d!(100.0),
            }];

            calculate_streamline(
                &engine,
                &plan,
                &structure,
                &snapshots,
                &volume,
                &crate::test_support::test_plan_identity(),
            )
            .unwrap()
            .earnings
        };

        let from_sorted = run(sorted);
        let from_shuffled = run(shuffled);
        assert_eq!(from_sorted, from_shuffled);

        // Pin the shape too. Equality alone would still hold if rank gating
        // were accidentally disabled on both runs, which is the failure this
        // test is least able to see.
        //
        // Walk up from 5: node 4 is bronze and level 1 needs associate, so it
        // earns at level 1 and 0.10. Node 3 is associate and level 2 needs
        // bronze, so it is compressed without consuming the level. Node 2 is
        // bronze and earns at level 2 and 0.05. Node 1 is silver and level 3
        // needs silver, so it earns at level 3 and 0.02.
        //
        // calculate_streamline ends with walk_order::assemble, which sorts by
        // (earner_id, source_id, level, walk). test_uuid puts the index in the
        // leading byte, so the earners come back ascending: 1, 2, 4.
        let shape: Vec<(Uuid, u8, Option<Dec>)> = from_shuffled
            .iter()
            .map(|e| (e.earner_id, e.level, e.rate))
            .collect();
        assert_eq!(
            shape,
            vec![
                (test_uuid(1), 3, Some(d!(0.02))),
                (test_uuid(2), 2, Some(d!(0.05))),
                (test_uuid(4), 1, Some(d!(0.10))),
            ]
        );
    }

    #[test]
    fn gapped_table_errors_rather_than_paying() {
        // apex sits at 65535 here. This test turns only on the error, so that
        // value does not change its outcome.
        let engine = make_engine(5);
        let levels = vec![level(1, "associate", d!(0.10)), level(3, "apex", d!(0.02))];
        let structure = make_structure(levels, 5);

        let mut plan = test_helpers::build_test_plan(
            test_helpers::default_eligibility(),
            crate::config::StructureConfig::Streamline(structure.clone()),
            "test_streamline",
        );
        plan.ranks = vec![rank_def("associate", 1), rank_def("apex", 65535)];

        let mut snapshots = HashMap::new();
        for i in 1..=5u8 {
            snapshots.insert(
                test_uuid(i),
                DistributorSnapshot {
                    rank: "apex".to_string(),
                    personal_volume: d!(150.0),
                    status: "active".to_string(),
                    has_order_in_period: true,
                },
            );
        }

        let volume = vec![VolumeSource {
            source_id: test_uuid(5),
            cv_amount: d!(100.0),
        }];

        let err = calculate_streamline(
            &engine,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .expect_err("a gapped table must not produce earnings");
        match err {
            CalculationError::ConfigError(msg) => {
                assert!(msg.contains("level 2"), "unexpected message: {msg}");
            }
            other => panic!("expected ConfigError, got {other:?}"),
        }
    }

    #[test]
    fn empty_table_errors_rather_than_paying_nobody() {
        // The third guard. Before HEU-670 this returned Ok(vec![]) and paid
        // nobody, which is quieter and worse than the gap case beside it.
        let engine = make_engine(3);
        let structure = make_structure(vec![], 5);

        let plan = test_helpers::build_test_plan(
            test_helpers::default_eligibility(),
            crate::config::StructureConfig::Streamline(structure.clone()),
            "test_streamline",
        );

        let mut snapshots = HashMap::new();
        for i in 1..=3u8 {
            snapshots.insert(test_uuid(i), test_helpers::eligible_snapshot());
        }

        let volume = vec![VolumeSource {
            source_id: test_uuid(3),
            cv_amount: d!(100.0),
        }];

        let err = calculate_streamline(
            &engine,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .expect_err("an empty table must not silently pay nobody");
        match err {
            CalculationError::ConfigError(msg) => {
                assert!(msg.contains("is empty"), "unexpected message: {msg}");
            }
            other => panic!("expected ConfigError, got {other:?}"),
        }
    }

    #[test]
    fn level_zero_errors_rather_than_panicking() {
        // Levels are 1-based. A declared level of 0 would underflow the index.
        let engine = make_engine(3);
        let levels = vec![level(0, "associate", d!(0.10))];
        let structure = make_structure(levels, 5);

        let plan = test_helpers::build_test_plan(
            test_helpers::default_eligibility(),
            crate::config::StructureConfig::Streamline(structure.clone()),
            "test_streamline",
        );

        let mut snapshots = HashMap::new();
        for i in 1..=3u8 {
            snapshots.insert(test_uuid(i), test_helpers::eligible_snapshot());
        }

        let volume = vec![VolumeSource {
            source_id: test_uuid(3),
            cv_amount: d!(100.0),
        }];

        let err = calculate_streamline(
            &engine,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .expect_err("level 0 must be rejected, not panic");
        match err {
            CalculationError::ConfigError(msg) => {
                // Pin the message: the shared fixture could otherwise satisfy
                // this test with an unrelated ConfigError.
                assert!(msg.contains("1-based"), "unexpected message: {msg}");
            }
            other => panic!("expected ConfigError, got {other:?}"),
        }
    }

    /// Engine with members 1..=5, a plan and structure that pay, and a snapshot
    /// for every member.
    fn validation_fixture() -> (
        StreamlineEngine,
        CompensationPlan,
        StreamlineStructureConfig,
        HashMap<Uuid, DistributorSnapshot>,
    ) {
        let engine = make_engine(5);
        let structure = make_structure(vec![level(1, "associate", d!(0.10))], 5);
        let plan = test_helpers::build_test_plan(
            test_helpers::default_eligibility(),
            crate::config::StructureConfig::Streamline(structure.clone()),
            "test_streamline",
        );
        let mut snapshots = HashMap::new();
        for i in 1..=5 {
            snapshots.insert(test_uuid(i), test_helpers::eligible_snapshot());
        }
        (engine, plan, structure, snapshots)
    }

    #[test]
    fn source_in_no_stream_returns_source_not_in_tree() {
        let (engine, plan, structure, snapshots) = validation_fixture();
        let volume = vec![VolumeSource {
            source_id: test_uuid(99),
            cv_amount: d!(100.0),
        }];

        let result = calculate_streamline(
            &engine,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        );

        assert!(matches!(
            result,
            Err(CalculationError::SourceNotInTree(id)) if id == test_uuid(99)
        ));
    }

    #[test]
    fn invalid_cv_wins_over_source_not_in_tree() {
        let (engine, plan, structure, snapshots) = validation_fixture();
        let volume = vec![VolumeSource {
            source_id: test_uuid(99),
            cv_amount: d!(-1.0),
        }];

        let result = calculate_streamline(
            &engine,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        );

        assert!(matches!(
            result,
            Err(CalculationError::InvalidCvAmount(id, _)) if id == test_uuid(99)
        ));
    }

    #[test]
    fn stream_member_with_no_snapshot_returns_distributor_not_in_snapshot() {
        let (engine, plan, structure, mut snapshots) = validation_fixture();
        snapshots.remove(&test_uuid(3));
        let volume = vec![VolumeSource {
            source_id: test_uuid(3),
            cv_amount: d!(100.0),
        }];

        let result = calculate_streamline(
            &engine,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        );

        assert_eq!(
            result.unwrap_err(),
            CalculationError::DistributorNotInSnapshot(test_uuid(3))
        );
    }

    fn earnings_from_member_three(engine: &StreamlineEngine) -> Vec<(Uuid, Uuid, u8, Dec)> {
        let structure = make_structure(vec![level(1, "associate", d!(0.10))], 5);
        let plan = test_helpers::build_test_plan(
            test_helpers::default_eligibility(),
            crate::config::StructureConfig::Streamline(structure.clone()),
            "test_streamline",
        );
        let mut snapshots = HashMap::new();
        for i in [2, 3] {
            snapshots.insert(test_uuid(i), test_helpers::eligible_snapshot());
        }
        let volume = vec![VolumeSource {
            source_id: test_uuid(3),
            cv_amount: d!(100.0),
        }];
        calculate_streamline(
            engine,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .expect("expected ok")
        .earnings
        .iter()
        .map(|e| (e.earner_id, e.source_id, e.level, e.dollar_amount))
        .collect()
    }

    #[test]
    fn a_re_bootstrapped_engine_pays_like_a_fresh_one() {
        let config = StreamlineConfig {
            assignment_mode: StreamAssignmentMode::SponsorStream,
            enrollment_stream_choice: false,
            freeze_on_demotion: FreezeOnDemotion::NoEffect,
        };
        let mut fresh = StreamlineEngine::new(config.clone(), 1000);
        fresh
            .add_member(test_uuid(2), test_uuid(1), 1002, None)
            .unwrap();
        fresh
            .add_member(test_uuid(3), test_uuid(2), 1003, None)
            .unwrap();

        let mut rebuilt = StreamlineEngine::new(config, 1000);
        rebuilt
            .add_member(test_uuid(1), test_uuid(99), 1001, None)
            .unwrap();
        rebuilt.remove_member(test_uuid(1), 1001).unwrap();
        rebuilt
            .add_member(test_uuid(2), test_uuid(1), 1002, None)
            .unwrap();
        rebuilt
            .add_member(test_uuid(3), test_uuid(2), 1003, None)
            .unwrap();

        let fresh_earnings = earnings_from_member_three(&fresh);
        assert_eq!(
            fresh_earnings,
            vec![(test_uuid(2), test_uuid(3), 1, d!(10.0))],
            "the fresh engine should pay member 2 on member 3's volume"
        );
        assert_eq!(earnings_from_member_three(&rebuilt), fresh_earnings);
    }

    /// A member held only by a frozen stream still needs a snapshot, even with
    /// no volume.
    #[test]
    fn frozen_stream_member_with_no_snapshot_is_rejected() {
        let (mut engine, plan, structure, mut snapshots) = validation_fixture();
        // Dropping the owner's allowance to 0 freezes every stream it owns.
        engine
            .update_stream_allowance(test_uuid(1), 0, 2000)
            .unwrap();
        snapshots.remove(&test_uuid(3));
        let volume: Vec<VolumeSource> = vec![];

        let result = calculate_streamline(
            &engine,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        );

        assert_eq!(
            result.unwrap_err(),
            CalculationError::DistributorNotInSnapshot(test_uuid(3))
        );
    }

    /// Member 1 owns stream 1 with 2 below them and 3 below 2, and stream 1 is frozen.
    fn frozen_chain_of_three() -> StreamlineEngine {
        let mut engine = make_engine(2);
        engine
            .add_member(test_uuid(3), test_uuid(2), 1003, None)
            .unwrap();
        engine
            .update_stream_allowance(test_uuid(1), 0, 2000)
            .unwrap();
        assert!(engine.get_stream(1).unwrap().frozen);
        engine
    }

    fn frozen_walk(owner_rank: &str) -> CommissionCalculationResult {
        let engine = frozen_chain_of_three();
        let structure = make_structure(
            vec![level(1, "associate", d!(0.10)), level(2, "gold", d!(0.05))],
            5,
        );
        let mut plan = test_helpers::build_test_plan(
            test_helpers::default_eligibility(),
            crate::config::StructureConfig::Streamline(structure.clone()),
            "test_streamline",
        );
        plan.ranks = vec![rank_def("associate", 1), rank_def("gold", 2)];
        let mut snapshots: HashMap<Uuid, DistributorSnapshot> = (1..=3)
            .map(|i| (test_uuid(i), test_helpers::eligible_snapshot()))
            .collect();
        snapshots.get_mut(&test_uuid(1)).unwrap().rank = owner_rank.to_string();
        calculate_streamline(
            &engine,
            &plan,
            &structure,
            &snapshots,
            &[VolumeSource {
                source_id: test_uuid(3),
                cv_amount: d!(100.0),
            }],
            &crate::test_support::test_plan_identity(),
        )
        .unwrap()
    }

    #[test]
    fn a_frozen_stream_pays_its_non_owner_members() {
        let result = frozen_walk("gold");
        let earners: Vec<(Uuid, u8)> = result
            .earnings
            .iter()
            .map(|e| (e.earner_id, e.level))
            .collect();
        assert_eq!(earners, vec![(test_uuid(2), 1)]);
    }

    #[test]
    fn a_frozen_owner_who_clears_compression_is_forfeited() {
        let result = frozen_walk("gold");
        let steps: Vec<(Uuid, StepOutcome)> = result.walks[0]
            .steps
            .iter()
            .map(|s| (s.node_id, s.outcome))
            .collect();
        assert_eq!(
            steps,
            vec![
                (test_uuid(2), StepOutcome::Paid),
                (test_uuid(1), StepOutcome::Forfeited)
            ]
        );
    }

    #[test]
    fn a_frozen_owner_below_rank_is_compressed_and_not_forfeited() {
        let result = frozen_walk("associate");
        let nodes: Vec<Uuid> = result.walks[0].steps.iter().map(|s| s.node_id).collect();
        assert_eq!(nodes, vec![test_uuid(2)]);
    }

    /// A frozen owner still earns in a stream someone else owns.
    #[test]
    fn a_frozen_owner_is_paid_in_a_stream_they_do_not_own() {
        let (mut engine, plan, structure, _) = validation_fixture();
        let owned = engine
            .expand_streams(test_uuid(2), 2, 1010)
            .unwrap()
            .new_stream_ids;
        assert_eq!(owned.len(), 1);
        engine
            .update_stream_allowance(test_uuid(2), 0, 2000)
            .unwrap();
        let stream = engine.get_stream(owned[0]).unwrap();
        assert!(stream.frozen, "member 2's own stream should be frozen");
        assert_eq!(stream.owner_id, test_uuid(2));

        assert_eq!(
            earners_of(&engine, &plan, &structure, &[3], &[]),
            vec![(test_uuid(2), test_uuid(3), 1)]
        );
    }

    /// A source in a frozen stream pays the members above it, except the owner.
    #[test]
    fn a_frozen_streams_source_pays_its_non_owner_upline() {
        let (mut engine, plan, structure, snapshots) = validation_fixture();
        engine
            .update_stream_allowance(test_uuid(1), 0, 2000)
            .unwrap();
        let volume = vec![VolumeSource {
            source_id: test_uuid(3),
            cv_amount: d!(100.0),
        }];

        let result = calculate_streamline(
            &engine,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        )
        .expect("expected ok from a frozen-only source");

        let earners: Vec<Uuid> = result.earnings.iter().map(|e| e.earner_id).collect();
        assert_eq!(earners, vec![test_uuid(2)]);
    }

    /// Pins that streamline refuses a member with no snapshot that sits upline
    /// of the source.
    #[test]
    fn missing_upline_snapshot_errors() {
        let (engine, plan, structure, mut snapshots) = validation_fixture();
        snapshots.remove(&test_uuid(4));

        let volume = vec![VolumeSource {
            source_id: test_uuid(5),
            cv_amount: d!(100.0),
        }];

        let result = calculate_streamline(
            &engine,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        );

        assert_eq!(
            result.unwrap_err(),
            CalculationError::DistributorNotInSnapshot(test_uuid(4))
        );
    }

    /// Faults resolve per source in input order, not per check across the
    /// slice. The first source's tree fault must beat the second source's negative CV.
    #[test]
    fn faults_resolve_per_source_in_input_order() {
        let (engine, plan, structure, snapshots) = validation_fixture();
        let volume = vec![
            VolumeSource {
                source_id: test_uuid(99),
                cv_amount: d!(100.0),
            },
            VolumeSource {
                source_id: test_uuid(3),
                cv_amount: d!(-1.0),
            },
        ];

        let result = calculate_streamline(
            &engine,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        );

        assert_eq!(
            result.unwrap_err(),
            CalculationError::SourceNotInTree(test_uuid(99))
        );
    }

    /// A missing snapshot is reported before any source's CV is checked.
    #[test]
    fn missing_snapshot_beats_an_invalid_cv() {
        let (engine, plan, structure, mut snapshots) = validation_fixture();
        snapshots.remove(&test_uuid(3));
        let volume = vec![
            VolumeSource {
                source_id: test_uuid(3),
                cv_amount: d!(100.0),
            },
            VolumeSource {
                source_id: test_uuid(4),
                cv_amount: d!(-1.0),
            },
        ];

        let result = calculate_streamline(
            &engine,
            &plan,
            &structure,
            &snapshots,
            &volume,
            &crate::test_support::test_plan_identity(),
        );

        assert_eq!(
            result.unwrap_err(),
            CalculationError::DistributorNotInSnapshot(test_uuid(3))
        );
    }

    /// One stream holding `a` and its child `b`, as snapshot JSON.
    fn one_stream_snapshot(a: u8, b: u8) -> serde_json::Value {
        let config = StreamlineConfig {
            assignment_mode: StreamAssignmentMode::SponsorStream,
            enrollment_stream_choice: false,
            freeze_on_demotion: FreezeOnDemotion::FreezeOwner,
        };
        let mut engine = StreamlineEngine::new(config, 1000);
        engine
            .add_member(test_uuid(a), test_uuid(99), 1000, None)
            .unwrap();
        engine
            .add_member(test_uuid(b), test_uuid(a), 1001, None)
            .unwrap();
        serde_json::to_value(&engine).unwrap()
    }

    /// Two streams, neither frozen: 1 -> 2 as stream 1 and 3 -> 4 as stream 2.
    fn two_stream_snapshot() -> String {
        let mut first = one_stream_snapshot(1, 2);
        let second = one_stream_snapshot(3, 4);
        let mut stream = second["streams"]["1"].clone();
        stream["id"] = serde_json::json!(2);
        first["streams"]["2"] = stream;
        for user in [3u8, 4] {
            first["user_streams"][test_uuid(user).to_string()] = serde_json::json!([2]);
        }
        first["stream_owners"][test_uuid(3).to_string()] = serde_json::json!([2]);
        first["true_sponsors"][test_uuid(4).to_string()] =
            serde_json::json!(test_uuid(3).to_string());
        first["next_stream_id"] = serde_json::json!(3);
        first.to_string()
    }

    #[test]
    fn streams_name_the_same_failing_operands_on_every_run() {
        let structure = StreamlineStructureConfig {
            id: crate::test_support::plan_structure_id(1),
            name: "test_streamline".to_string(),
            streamline_commission: StreamlineCommissionConfig {
                volume_to_dollar_multiplier: Some(d!(0.0000000001)),
                max_depth: 5,
                levels: vec![StreamlineLevel {
                    level: 1,
                    min_rank: "associate".to_string(),
                    percent: d!(0.0000000001),
                }],
                stream_config: None,
            },
        };
        let plan = test_helpers::build_test_plan(
            test_helpers::default_eligibility(),
            crate::config::StructureConfig::Streamline(structure.clone()),
            "test_streamline",
        );
        let volume = vec![
            VolumeSource {
                source_id: test_uuid(2),
                cv_amount: d!(0.0000000001),
            },
            VolumeSource {
                source_id: test_uuid(4),
                cv_amount: d!(0.0000000003),
            },
        ];
        let json = two_stream_snapshot();
        let mut seen = std::collections::BTreeSet::new();
        // Restored inside the loop so each pass samples a fresh HashMap order.
        for _ in 0..32 {
            let engine: StreamlineEngine = serde_json::from_str(&json).unwrap();
            engine.validate_restored().unwrap();
            let snapshots: HashMap<Uuid, DistributorSnapshot> = (1..=4)
                .map(|i| (test_uuid(i), test_helpers::eligible_snapshot()))
                .collect();
            let err = calculate_streamline(
                &engine,
                &plan,
                &structure,
                &snapshots,
                &volume,
                &crate::test_support::test_plan_identity(),
            )
            .unwrap_err();
            seen.insert(err.to_string());
        }
        assert_eq!(seen.len(), 1, "distinct errors across runs: {seen:?}");
        let only = seen.first().unwrap();
        assert!(only.contains("0.00000000000000000001 and"), "{only}");
    }

    proptest::proptest! {
        #[test]
        fn per_person_and_per_stream_leg_counts_agree_without_expansion_or_root_removal(
            ops in proptest::collection::vec((0usize..64, proptest::bool::ANY), 1..40)
        ) {
            let mut engine = make_engine(1);
            let mut live = vec![test_uuid(1)];
            let mut next: u8 = 2;
            for (pick, remove) in ops {
                if remove && live.len() > 1 {
                    let target = live[1 + pick % (live.len() - 1)];
                    engine.remove_member(target, 2000).unwrap();
                    live.retain(|user| *user != target);
                } else {
                    let sponsor = live[pick % live.len()];
                    engine
                        .add_member(test_uuid(next), sponsor, 1000 + next as i64, None)
                        .unwrap();
                    live.push(test_uuid(next));
                    next += 1;
                }
            }
            proptest::prop_assert_eq!(engine.list_streams().len(), 1);
            let snapshots: HashMap<Uuid, DistributorSnapshot> = (1..next)
                .map(|n| (test_uuid(n), test_helpers::eligible_snapshot()))
                .collect();
            let eligibility = test_helpers::default_eligibility();

            let per_person = active_leg_counts(&engine, &snapshots, &eligibility);

            let tree = &engine.get_stream(1).unwrap().tree.numbered();
            for user in &live {
                proptest::prop_assert_eq!(
                    per_person.get(user).copied().unwrap_or(0),
                    walk::count_active_legs(tree, *user, &snapshots, &eligibility),
                    "member {}", user
                );
            }
        }
    }

    #[test]
    fn a_member_in_a_joined_and_an_earned_stream_pays_their_upline_once() {
        let config = StreamlineConfig {
            assignment_mode: StreamAssignmentMode::SponsorStream,
            enrollment_stream_choice: true,
            freeze_on_demotion: FreezeOnDemotion::FreezeOwner,
        };
        let mut engine = StreamlineEngine::new(config, 1000);
        let (a, b, c) = (test_uuid(1), test_uuid(2), test_uuid(3));
        engine.add_member(a, test_uuid(99), 1000, None).unwrap();
        let joined = engine.add_member(b, a, 1001, None).unwrap().stream_id;
        let earned = *engine
            .expand_streams(b, 2, 1002)
            .unwrap()
            .new_stream_ids
            .first()
            .expect("the expansion creates a stream");
        engine.add_member(c, b, 1003, Some(earned)).unwrap();

        let structure = make_structure(
            vec![
                level(1, "associate", d!(0.10)),
                level(2, "associate", d!(0.05)),
            ],
            5,
        );
        let plan = test_helpers::build_test_plan(
            test_helpers::default_eligibility(),
            crate::config::StructureConfig::Streamline(structure.clone()),
            "test_streamline",
        );
        let snapshots: HashMap<Uuid, DistributorSnapshot> = [a, b, c]
            .into_iter()
            .map(|id| (id, test_helpers::eligible_snapshot()))
            .collect();
        let run = |source: Uuid| {
            calculate_streamline(
                &engine,
                &plan,
                &structure,
                &snapshots,
                &[VolumeSource {
                    source_id: source,
                    cv_amount: d!(100.0),
                }],
                &crate::test_support::test_plan_identity(),
            )
            .unwrap()
        };
        let paid = |result: &CommissionCalculationResult| -> Vec<(Uuid, u8, Dec, Option<u32>)> {
            result
                .earnings
                .iter()
                .map(|e| {
                    let walk = result
                        .walks
                        .iter()
                        .find(|w| Some(w.index) == e.walk)
                        .expect("an earning names a walk in the result");
                    (e.earner_id, e.level, e.dollar_amount, walk.stream_id)
                })
                .collect()
        };

        let b_buys = run(b);
        assert_eq!(paid(&b_buys), vec![(a, 1, d!(10.0), Some(joined))]);
        let walked: Vec<Option<u32>> = b_buys.walks.iter().map(|w| w.stream_id).collect();
        assert_eq!(walked.len(), 2, "{walked:?}");
        assert!(
            walked.contains(&Some(joined)) && walked.contains(&Some(earned)),
            "{walked:?}"
        );
        for walk in &b_buys.walks {
            let expected_steps = usize::from(walk.stream_id == Some(joined));
            assert_eq!(walk.steps.len(), expected_steps, "walk {walk:?}");
        }

        let c_buys = run(c);
        assert_eq!(paid(&c_buys), vec![(b, 1, d!(10.0), Some(earned))]);
    }
}
