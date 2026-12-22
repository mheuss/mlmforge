mod common;

use std::collections::HashSet;

use common::streamline_ops::{
    Op, fresh_id, ops, removal_target, streamline_config, streamline_step,
};
use network_engine::config::streamline::FreezeOnDemotion;
use network_engine::streamline::engine::StreamlineEngine;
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
    fn streamline_mutators_leave_a_restorable_engine(
        round_robin in any::<bool>(),
        choice in any::<bool>(),
        freeze in prop_oneof![Just(FreezeOnDemotion::FreezeOwner), Just(FreezeOnDemotion::NoEffect)],
        ops in ops(),
    ) {
        let mut engine = StreamlineEngine::new(streamline_config(round_robin, choice, freeze), 1000);
        let (mut live, mut next) = (Vec::new(), 0);
        for op in ops {
            streamline_step(&mut engine, &mut live, &mut next, op);
            prop_assert_eq!(
                engine.validate_restored(),
                Ok(()),
                "after {:?}; state {}",
                op,
                serde_json::to_string(&engine).unwrap()
            );
        }
        let restored: StreamlineEngine =
            serde_json::from_str(&serde_json::to_string(&engine).unwrap()).unwrap();
        prop_assert_eq!(restored.validate_restored(), Ok(()));
        prop_assert_eq!(
            serde_json::to_value(&restored).unwrap(),
            serde_json::to_value(&engine).unwrap(),
            "the restored re-export differs from the original"
        );
    }

    #[test]
    fn streamline_restored_engine_tracks_the_original(
        round_robin in any::<bool>(),
        choice in any::<bool>(),
        freeze in prop_oneof![Just(FreezeOnDemotion::FreezeOwner), Just(FreezeOnDemotion::NoEffect)],
        ops in ops(),
        split in 0usize..80,
    ) {
        let engine = StreamlineEngine::new(streamline_config(round_robin, choice, freeze), 1000);
        assert_restored_twin_tracks_original(engine, &ops, split, streamline_step)?;
    }
}

/// How many generated streamline sequences reached each shape that restore has to check.
#[test]
fn streamline_generator_reaches_every_restore_shape() {
    use proptest::strategy::ValueTree;
    use proptest::test_runner::TestRunner;
    use std::collections::HashMap;

    let mut runner = TestRunner::deterministic();
    let (
        mut frozen,
        mut frozen_with_recruits,
        mut ownerless,
        mut two_owned,
        mut removal_after_expand,
        mut frozen_owner_left,
        mut multi_seat_removed,
        mut cases,
    ) = (0, 0, 0, 0, 0, 0, 0, 0);
    for round_robin in [false, true] {
        for choice in [false, true] {
            for freeze in [FreezeOnDemotion::FreezeOwner, FreezeOnDemotion::NoEffect] {
                for _ in 0..256 {
                    cases += 1;
                    let sequence = ops().new_tree(&mut runner).unwrap().current();
                    let mut engine =
                        StreamlineEngine::new(streamline_config(round_robin, choice, freeze), 1000);
                    let (mut live, mut next) = (Vec::new(), 0);
                    let (mut saw, mut expanded) = ([false; 7], false);
                    for op in sequence {
                        let (kind, a, b, c) = op;
                        let adds = live.is_empty() || kind <= 5;
                        let removes = !adds && kind == 6;
                        let expands = !adds && kind != 6 && c % 2 == 0;
                        let before = engine.stream_count();
                        let frozen_before: Vec<u32> = engine
                            .list_streams()
                            .iter()
                            .filter(|s| s.frozen && s.member_count > 1)
                            .map(|s| s.id)
                            .collect();
                        let removed_held_two_seats = removes
                            && engine
                                .get_member_streams(removal_target(&engine, &live, a, b))
                                .is_some_and(|ids| ids.len() >= 2);
                        streamline_step(&mut engine, &mut live, &mut next, op);
                        // Counts an expand that created a stream. An expand that only unfroze is not counted.
                        if expands && engine.stream_count() > before {
                            expanded = true;
                        }
                        if removes && expanded {
                            saw[3] = true;
                        }
                        saw[6] |= removed_held_two_seats;
                        let streams = engine.list_streams();
                        // A frozen stream with recruits whose owner just left.
                        saw[5] |= streams
                            .iter()
                            .any(|s| frozen_before.contains(&s.id) && s.owner_id.is_nil());
                        saw[0] |= streams.iter().any(|s| s.frozen);
                        saw[4] |= streams.iter().any(|s| s.frozen && s.member_count > 1);
                        saw[1] |= streams
                            .iter()
                            .any(|s| s.owner_id.is_nil() && s.member_count > 0);
                        let mut owned: HashMap<_, usize> = HashMap::new();
                        for s in streams.iter().filter(|s| !s.owner_id.is_nil()) {
                            *owned.entry(s.owner_id).or_default() += 1;
                        }
                        saw[2] |= owned.values().any(|&n| n >= 2);
                        if freeze == FreezeOnDemotion::NoEffect {
                            assert!(
                                !streams.iter().any(|s| s.frozen),
                                "no_effect froze a stream"
                            );
                        }
                    }
                    frozen += usize::from(saw[0]);
                    frozen_with_recruits += usize::from(saw[4]);
                    ownerless += usize::from(saw[1]);
                    two_owned += usize::from(saw[2]);
                    removal_after_expand += usize::from(saw[3]);
                    frozen_owner_left += usize::from(saw[5]);
                    multi_seat_removed += usize::from(saw[6]);
                }
            }
        }
    }
    eprintln!(
        "restore reach over {cases} cases: frozen {frozen}, frozen with recruits {frozen_with_recruits}, ownerless {ownerless}, two or more owned {two_owned}, removal after expand {removal_after_expand}, frozen owner left {frozen_owner_left}, multi-seat member removed {multi_seat_removed}"
    );
    for (name, count) in [
        ("frozen", frozen),
        ("frozen with recruits", frozen_with_recruits),
        ("ownerless", ownerless),
        ("two or more owned", two_owned),
        ("removal after expand", removal_after_expand),
        ("frozen owner left", frozen_owner_left),
        ("multi-seat member removed", multi_seat_removed),
    ] {
        assert!(count > 0, "the generator never reached a {name} state");
    }
    // Each restore property run should expect at least 10 of these.
    assert!(
        frozen_owner_left * 256 >= 10 * cases,
        "frozen owner left in {frozen_owner_left} of {cases} cases, under 10 per 256"
    );
}
