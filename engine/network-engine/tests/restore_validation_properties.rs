mod common;

use std::collections::{BTreeMap, BTreeSet, HashSet};

use common::streamline_ops::{Op, build_engine, fresh_id, ops, picks, plan};
use network_engine::streamline::StreamlineEngine;
use network_engine::streamline::change::StreamStep;
use network_engine::tree::binary::BinaryTree;
use network_engine::tree::change::{ChangeError, ChangeSets, Step, StepRefusal};
use network_engine::tree::error::TreeError;
use network_engine::tree::matrix::MatrixTree;
use network_engine::tree::unilevel::UnilevelTree;
use proptest::prelude::*;
use proptest::test_runner::TestCaseError;
use serde::{Serialize, de::DeserializeOwned};
use uuid::Uuid;

/// The steps that remove `user`: its subtree when `whole`, else `user` alone.
fn removal<T: ChangeSets>(tree: &T, root: Uuid, user: Uuid, whole: bool) -> Vec<Step> {
    let below = tree.get_subtree(user).unwrap();
    let leaving: HashSet<Uuid> = if whole {
        below.iter().map(|n| n.user_id).collect()
    } else {
        HashSet::from([user])
    };
    let mut steps: Vec<Step> = below
        .iter()
        .filter(|n| leaving.contains(&n.user_id))
        .flat_map(|n| n.sponsored.iter())
        .filter(|recruit| !leaving.contains(recruit))
        .map(|recruit| Step::SetSponsor {
            user_id: *recruit,
            sponsor_id: root,
        })
        .collect();
    steps.push(if whole {
        Step::DetachSubtree {
            user_id: user,
            to_tank: true,
        }
    } else {
        Step::DetachLeaf { user_id: user }
    });
    steps
}

/// Removes `target`, unless it is the root, or has children and `whole` is false.
fn remove_step<T: ChangeSets>(tree: &mut T, live: &mut Vec<Uuid>, target: Uuid, whole: bool) {
    let steps = removal(tree, live[0], target, whole);
    match tree.apply_change(&steps) {
        Ok(result) => live.retain(|u| !result.tombstoned.contains(u)),
        Err(ChangeError::StepRefused {
            reason: StepRefusal::RootCannotDetach(_) | StepRefusal::Tree(TreeError::HasChildren(..)),
            ..
        }) => {}
        Err(e) => panic!("removing {target} returned an error: {e}"),
    }
}

fn unilevel_step(tree: &mut UnilevelTree, live: &mut Vec<Uuid>, next: &mut usize, op: Op) {
    let (kind, a, b, _) = op;
    if live.is_empty() {
        let id = fresh_id(next);
        tree.add_root(id, *next as i64).unwrap();
        live.push(id);
        return;
    }
    if kind < 5 {
        let id = fresh_id(next);
        let parent = live[a % live.len()];
        let sponsor = live[b % live.len()];
        if let Err(e) = tree.add_node(id, parent, sponsor, *next as i64) {
            panic!("adding {id} under {parent} sponsored by {sponsor} returned an error: {e}");
        }
        live.push(id);
    } else {
        let target = live[a % live.len()];
        remove_step(tree, live, target, false);
    }
}

fn binary_step(tree: &mut BinaryTree, live: &mut Vec<Uuid>, next: &mut usize, op: Op) {
    let (kind, a, b, c) = op;
    if live.is_empty() {
        let id = fresh_id(next);
        tree.add_root(id, *next as i64).unwrap();
        live.push(id);
        return;
    }
    if kind < 5 {
        let id = fresh_id(next);
        let parent = live[a % live.len()];
        let sponsor = live[b % live.len()];
        let position = c % 2;
        let occupied = !tree.get_branch(parent, position).unwrap().is_empty();
        match tree.add_node(id, parent, position, sponsor, *next as i64) {
            Ok(_) => live.push(id),
            Err(TreeError::PositionOccupied {
                user_id,
                position: taken,
            }) if occupied && user_id == parent && taken == position => {}
            Err(e) => panic!(
                "adding {id} under {parent} at position {position} sponsored by {sponsor} returned an error: {e}"
            ),
        }
    } else {
        let target = live[a % live.len()];
        remove_step(tree, live, target, false);
    }
}

fn matrix_step(tree: &mut MatrixTree, live: &mut Vec<Uuid>, next: &mut usize, op: Op) {
    let (kind, a, b, c) = op;
    if live.is_empty() {
        let id = fresh_id(next);
        tree.add_root(id, *next as i64).unwrap();
        live.push(id);
        return;
    }
    let width = tree.width();
    if kind < 5 {
        let id = fresh_id(next);
        let sponsor = live[b % live.len()];
        let parent = live[a % live.len()];
        let position = (c % usize::from(width)) as u8;
        let occupied = !tree
            .get_branch(parent, usize::from(position))
            .unwrap()
            .is_empty();
        match tree.add_node_at(id, sponsor, parent, position, *next as i64) {
            Ok(_) => live.push(id),
            Err(TreeError::PositionOccupied {
                user_id,
                position: taken,
            }) if occupied && user_id == parent && taken == usize::from(position) => {}
            Err(e) => panic!(
                "adding {id} under {parent} at position {position} sponsored by {sponsor} returned an error: {e}"
            ),
        }
    } else {
        let target = live[a % live.len()];
        remove_step(tree, live, target, c % 2 == 1);
    }
}

/// Plans one change set and applies it.
fn streamline_step(engine: &mut StreamlineEngine, _: &mut Vec<Uuid>, next: &mut usize, op: Op) {
    *next += 1;
    let steps = plan(engine, op, *next as i64);
    let _ = engine.apply_stream_change(&steps);
}

/// Asserts that a structure restored mid-sequence stays equal to the original
/// under the remaining ops.
fn assert_restored_twin_tracks_original<T>(
    mut tree: T,
    ops: &[Op],
    split: usize,
    step: fn(&mut T, &mut Vec<Uuid>, &mut usize, Op),
) -> Result<(), TestCaseError>
where
    T: Serialize + DeserializeOwned,
{
    let split = split % (ops.len() + 1);
    let (mut live, mut next) = (Vec::new(), 0);
    for &op in &ops[..split] {
        step(&mut tree, &mut live, &mut next, op);
    }
    let snapshot = serde_json::to_string(&tree).unwrap();
    let mut twin: T = serde_json::from_str(&snapshot).unwrap();
    prop_assert_eq!(
        serde_json::to_value(&twin).unwrap(),
        serde_json::to_value(&tree).unwrap(),
        "state differs right after restore from {}",
        snapshot
    );
    let (mut twin_live, mut twin_next) = (live.clone(), next);
    for &op in &ops[split..] {
        step(&mut tree, &mut live, &mut next, op);
        step(&mut twin, &mut twin_live, &mut twin_next, op);
        prop_assert_eq!(
            &twin_live,
            &live,
            "live users differ after {:?}; restored from {}",
            op,
            snapshot
        );
        prop_assert_eq!(
            serde_json::to_value(&twin).unwrap(),
            serde_json::to_value(&tree).unwrap(),
            "state differs after {:?}; restored from {}",
            op,
            snapshot
        );
    }
    Ok(())
}

proptest! {
    #[test]
    fn unilevel_mutators_leave_a_restorable_tree(ops in ops()) {
        let mut tree = UnilevelTree::new();
        let (mut live, mut next) = (Vec::new(), 0);
        for op in ops {
            unilevel_step(&mut tree, &mut live, &mut next, op);
            prop_assert_eq!(
                tree.validate_restored(),
                Ok(()),
                "after {:?}; state {}",
                op,
                serde_json::to_string(&tree).unwrap()
            );
        }
        let restored: UnilevelTree =
            serde_json::from_str(&serde_json::to_string(&tree).unwrap()).unwrap();
        prop_assert_eq!(restored.validate_restored(), Ok(()));
        prop_assert_eq!(
            serde_json::to_value(&restored).unwrap(),
            serde_json::to_value(&tree).unwrap(),
            "the restored re-export differs from the original"
        );
    }

    #[test]
    fn binary_mutators_leave_a_restorable_tree(ops in ops()) {
        let mut tree = BinaryTree::new();
        let (mut live, mut next) = (Vec::new(), 0);
        for op in ops {
            binary_step(&mut tree, &mut live, &mut next, op);
            prop_assert_eq!(
                tree.validate_restored(),
                Ok(()),
                "after {:?}; state {}",
                op,
                serde_json::to_string(&tree).unwrap()
            );
        }
        let restored: BinaryTree =
            serde_json::from_str(&serde_json::to_string(&tree).unwrap()).unwrap();
        prop_assert_eq!(restored.validate_restored(), Ok(()));
        prop_assert_eq!(
            serde_json::to_value(&restored).unwrap(),
            serde_json::to_value(&tree).unwrap(),
            "the restored re-export differs from the original"
        );
    }

    #[test]
    fn matrix_mutators_leave_a_restorable_tree(width in 2u8..5, ops in ops()) {
        let mut tree = MatrixTree::new(width).unwrap();
        let (mut live, mut next) = (Vec::new(), 0);
        for op in ops {
            matrix_step(&mut tree, &mut live, &mut next, op);
            prop_assert_eq!(
                tree.validate_restored(),
                Ok(()),
                "after {:?}; state {}",
                op,
                serde_json::to_string(&tree).unwrap()
            );
        }
        let restored: MatrixTree =
            serde_json::from_str(&serde_json::to_string(&tree).unwrap()).unwrap();
        prop_assert_eq!(restored.validate_restored(), Ok(()));
        prop_assert_eq!(
            serde_json::to_value(&restored).unwrap(),
            serde_json::to_value(&tree).unwrap(),
            "the restored re-export differs from the original"
        );
    }

    #[test]
    fn unilevel_restored_tree_tracks_the_original(ops in ops(), split in 0usize..80) {
        assert_restored_twin_tracks_original(UnilevelTree::new(), &ops, split, unilevel_step)?;
    }

    #[test]
    fn binary_restored_tree_tracks_the_original(ops in ops(), split in 0usize..80) {
        assert_restored_twin_tracks_original(BinaryTree::new(), &ops, split, binary_step)?;
    }

    #[test]
    fn matrix_restored_tree_tracks_the_original(
        width in 2u8..5,
        ops in ops(),
        split in 0usize..80,
    ) {
        let tree = MatrixTree::new(width).unwrap();
        assert_restored_twin_tracks_original(tree, &ops, split, matrix_step)?;
    }

    #[test]
    fn streamline_restored_engine_tracks_the_original(
        members in 1usize..30,
        picks in picks(),
        split in 0usize..60,
    ) {
        let engine = build_engine(members);
        assert_restored_twin_tracks_original(engine, &picks, split, streamline_step)?;
    }
}

/// Names each shape restore has to check that the last change set led to.
fn restore_shapes(
    engine: &StreamlineEngine,
    seats_of_leaver: usize,
    frozen_before: &[u32],
) -> BTreeSet<&'static str> {
    let mut shapes = BTreeSet::new();
    let mut owned: BTreeMap<Uuid, usize> = BTreeMap::new();
    for stream in engine.list_streams() {
        let ownerless = stream.owner_id.is_nil();
        for (name, is) in [
            ("frozen", stream.frozen),
            (
                "frozen with recruits",
                stream.frozen && stream.member_count > 1,
            ),
            ("ownerless", ownerless),
            (
                "frozen owner left",
                ownerless && frozen_before.contains(&stream.id),
            ),
        ] {
            if is {
                shapes.insert(name);
            }
        }
        if !ownerless {
            *owned.entry(stream.owner_id).or_default() += 1;
        }
    }
    if owned.values().any(|&n| n >= 2) {
        shapes.insert("two or more owned");
    }
    if seats_of_leaver >= 2 {
        shapes.insert("multi-seat member removed");
    }
    shapes
}

/// How many generated streamline sequences reached each shape that restore has to check.
#[test]
fn streamline_generator_reaches_every_restore_shape() {
    use proptest::strategy::ValueTree;
    use proptest::test_runner::TestRunner;

    const CASES: usize = 2048;
    let mut runner = TestRunner::deterministic();
    let mut reached: BTreeMap<&str, usize> = BTreeMap::new();
    for _ in 0..CASES {
        let sequence = picks().new_tree(&mut runner).unwrap().current();
        let mut engine = StreamlineEngine::without_settings();
        let mut saw = BTreeSet::new();
        for (at, pick) in (1i64..).zip(sequence) {
            let steps = plan(&engine, pick, at);
            let frozen: Vec<u32> = engine
                .list_streams()
                .iter()
                .filter(|s| s.frozen)
                .map(|s| s.id)
                .collect();
            let leaver_seats = steps.iter().find_map(|step| match step {
                StreamStep::Leave { user_id } => engine.get_member_streams(*user_id),
                _ => None,
            });
            let leaver_seats = leaver_seats.map_or(0, Vec::len);
            if engine.apply_stream_change(&steps).is_ok() {
                saw.extend(restore_shapes(&engine, leaver_seats, &frozen));
            }
        }
        for name in saw {
            *reached.entry(name).or_default() += 1;
        }
    }
    eprintln!("restore reach over {CASES} cases: {reached:?}");
    for name in [
        "frozen",
        "frozen with recruits",
        "ownerless",
        "two or more owned",
        "frozen owner left",
        "multi-seat member removed",
    ] {
        let count = reached.get(name).copied().unwrap_or(0);
        assert!(
            count * 256 >= 10 * CASES,
            "{name} in {count} of {CASES} cases, under 10 per 256"
        );
    }
}
