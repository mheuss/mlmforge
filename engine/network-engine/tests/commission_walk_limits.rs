//! Drives each calculator that returns walks to its size limit and one past it.

mod common;

use std::collections::{BTreeMap, HashMap};

use common::{
    build_base_plan, build_matrix_plan, build_same_rank_generation_plan, build_stairstep_plan,
    build_unilevel_plan, member_snapshot, permissive_eligibility, snapshot_with_rank,
    uuid_from_index,
};
use network_engine::commission::{
    CalculationError, DistributorSnapshot, VolumeSource, WalkKind, calculate_generation,
    calculate_matrix, calculate_stairstep, calculate_streamline, calculate_unilevel,
};
use network_engine::config::stairstep::{BreakawayGenerationConfig, OverrideStrategy};
use network_engine::config::streamline::{
    FreezeOnDemotion, StreamAssignmentMode, StreamlineCommissionConfig, StreamlineLevel,
};
use network_engine::config::{StreamlineStructureConfig, StructureConfig};
use network_engine::d;
use network_engine::streamline::engine::{StreamlineConfig, StreamlineEngine};
use network_engine::test_support::{plan_structure_id, test_plan_identity};
use network_engine::tree::matrix::MatrixTree;
use network_engine::tree::unilevel::UnilevelTree;
use uuid::Uuid;

/// A tree where each person sits under the one before.
fn chain(len: usize) -> UnilevelTree {
    let mut tree = UnilevelTree::new();
    tree.add_root(uuid_from_index(0), 0).unwrap();
    for i in 1..len {
        let above = uuid_from_index(i - 1);
        tree.add_node(uuid_from_index(i), above, above, i as i64)
            .unwrap();
    }
    tree
}

/// `count` purchases by one person.
fn purchases(person: usize, count: usize) -> Vec<VolumeSource> {
    vec![
        VolumeSource {
            source_id: uuid_from_index(person),
            cv_amount: d!(1.0),
        };
        count
    ]
}

/// One snapshot per rank, in tree order.
fn ranked(ranks: &[&str]) -> HashMap<Uuid, DistributorSnapshot> {
    ranks
        .iter()
        .enumerate()
        .map(|(i, rank)| (uuid_from_index(i), snapshot_with_rank(rank)))
        .collect()
}

const ONE_RECORD_OVER: CalculationError = CalculationError::TooManyWalkRecords {
    reached: 300_001,
    limit: 300_000,
};

#[test]
fn unilevel_returns_600_000_steps_and_refuses_the_next_one() {
    let (plan, structure) = build_unilevel_plan(255);
    let tree = chain(251);
    let snapshots = (0..251)
        .map(|i| (uuid_from_index(i), member_snapshot()))
        .collect();
    let calculate = |volume: &[VolumeSource]| {
        let identity = test_plan_identity();
        calculate_unilevel(&tree, &plan, &structure, &snapshots, volume, &identity)
    };

    let mut volume = purchases(250, 2_400);
    let result = calculate(&volume).unwrap();
    let steps: usize = result.walks.iter().map(|w| w.steps.len()).sum();
    assert_eq!(steps, 600_000);

    volume.extend(purchases(250, 1));
    assert_eq!(
        calculate(&volume).map(|r| r.walks.len()).unwrap_err(),
        CalculationError::TooManyWalkSteps {
            reached: 600_001,
            limit: 600_000,
        }
    );
}

#[test]
fn matrix_returns_300_000_records_and_refuses_the_next_one() {
    let (plan, structure) = build_matrix_plan(3, 5, 5);
    let mut tree = MatrixTree::new(3).unwrap();
    tree.add_root(uuid_from_index(0), 0).unwrap();
    let snapshots = ranked(&["member"]);
    let calculate = |volume: &[VolumeSource]| {
        let identity = test_plan_identity();
        calculate_matrix(&tree, &plan, &structure, &snapshots, volume, &identity)
    };

    let result = calculate(&purchases(0, 300_000)).unwrap();
    assert_eq!(result.walks.len(), 300_000);

    let refusal = calculate(&purchases(0, 300_001))
        .map(|r| r.walks.len())
        .unwrap_err();
    assert_eq!(refusal, ONE_RECORD_OVER);
}

#[test]
fn stairstep_does_not_count_its_override_walks() {
    let (_, mut structure) = build_stairstep_plan(5);
    let Some(breakaway) = structure.breakaway.as_mut() else {
        panic!("the plan has no breakaway");
    };
    let OverrideStrategy::SingleWalk {
        generation_overrides,
        ..
    } = &mut breakaway.overrides
    else {
        panic!("the plan is not single-walk");
    };
    *generation_overrides = Some(BreakawayGenerationConfig {
        max_generations: 3,
        rates: BTreeMap::from([(1, d!(0.05)), (2, d!(0.03))]),
        boundary_rank: "director".to_string(),
    });
    let (mut plan, _) = build_stairstep_plan(5);
    plan.structures = vec![StructureConfig::Stairstep(structure.clone())];
    let tree = chain(4);
    let snapshots = ranked(&["director", "director", "director", "member"]);
    let calculate = |volume: &[VolumeSource]| {
        let identity = test_plan_identity();
        calculate_stairstep(&tree, &plan, &structure, &snapshots, volume, &identity)
    };

    let result = calculate(&purchases(3, 300_000)).unwrap();
    assert_eq!(result.walks.len(), 300_000);
    assert!(
        result.earnings.iter().any(|e| e.walk.is_none()),
        "expected an override earning; got {} earnings, all with a walk",
        result.earnings.len()
    );

    let refusal = calculate(&purchases(3, 300_001))
        .map(|r| r.walks.len())
        .unwrap_err();
    assert_eq!(refusal, ONE_RECORD_OVER);
}

#[test]
fn same_rank_generation_counts_walks_with_no_steps() {
    let (plan, structure) = build_same_rank_generation_plan(3);
    let tree = chain(3);
    let snapshots = ranked(&["director", "silver", "associate"]);
    let calculate = |volume: &[VolumeSource]| {
        let identity = test_plan_identity();
        calculate_generation(&tree, &plan, &structure, &snapshots, volume, &identity)
    };

    let result = calculate(&purchases(0, 100_000)).unwrap();
    assert_eq!(result.walks.len(), 300_000);
    assert!(result.walks.iter().all(|w| w.steps.is_empty()));

    let refusal = calculate(&purchases(0, 100_001))
        .map(|r| r.walks.len())
        .unwrap_err();
    assert_eq!(refusal, ONE_RECORD_OVER);
}

#[test]
fn generation_counts_its_level_and_generation_walks_together() {
    let (mut plan, mut structure) = build_same_rank_generation_plan(3);
    let (_, unilevel) = build_unilevel_plan(5);
    structure.level_commission = Some(unilevel.level_commission);
    structure.level_commissions_enabled = true;
    plan.structures = vec![StructureConfig::Generation(structure.clone())];
    let tree = chain(3);
    let snapshots = ranked(&["director", "silver", "associate"]);
    let calculate = |volume: &[VolumeSource]| {
        let identity = test_plan_identity();
        calculate_generation(&tree, &plan, &structure, &snapshots, volume, &identity)
    };

    // Each purchase makes one level walk and one generation walk per rank.
    let result = calculate(&purchases(0, 75_000)).unwrap();
    let count = |kind| result.walks.iter().filter(|w| w.kind == kind).count();
    assert_eq!(count(WalkKind::Level), 75_000);
    assert_eq!(count(WalkKind::Generation), 225_000);

    let refusal = calculate(&purchases(0, 75_001))
        .map(|r| r.walks.len())
        .unwrap_err();
    assert_eq!(refusal, ONE_RECORD_OVER);
}

#[test]
fn streamline_counts_walks_across_streams() {
    let config = StreamlineConfig {
        assignment_mode: StreamAssignmentMode::SponsorStream,
        enrollment_stream_choice: false,
        freeze_on_demotion: FreezeOnDemotion::FreezeOwner,
    };
    let mut engine = StreamlineEngine::new(config, 1000);
    engine
        .add_member(uuid_from_index(0), uuid_from_index(9), 1001, None)
        .unwrap();
    engine.expand_streams(uuid_from_index(0), 2, 1002).unwrap();

    let structure = StreamlineStructureConfig {
        id: plan_structure_id(1),
        name: "Test".to_string(),
        streamline_commission: StreamlineCommissionConfig {
            volume_to_dollar_multiplier: Some(d!(1.0)),
            max_depth: 5,
            levels: vec![StreamlineLevel {
                level: 1,
                min_rank: "member".to_string(),
                percent: d!(0.05),
            }],
            stream_config: None,
        },
    };
    let plan = build_base_plan(
        permissive_eligibility(),
        StructureConfig::Streamline(structure.clone()),
        "Test",
    );
    let snapshots = ranked(&["member"]);
    let calculate = |volume: &[VolumeSource]| {
        let identity = test_plan_identity();
        calculate_streamline(&engine, &plan, &structure, &snapshots, volume, &identity)
    };

    let result = calculate(&purchases(0, 150_000)).unwrap();
    assert_eq!(result.walks.len(), 300_000);
    let first_stream = result.walks.iter().filter(|w| w.stream_id == Some(1));
    assert_eq!(first_stream.count(), 150_000);

    let refusal = calculate(&purchases(0, 150_001))
        .map(|r| r.walks.len())
        .unwrap_err();
    assert_eq!(refusal, ONE_RECORD_OVER);
}
