mod common;

use std::collections::HashSet;

use common::uuid_from_index;
use network_engine::config::streamline::StreamAssignmentMode;
use network_engine::streamline::StreamlineError;
use network_engine::streamline::engine::{StreamlineConfig, StreamlineEngine};
use network_engine::tree::binary::BinaryTree;
use network_engine::tree::change::{ChangeError, ChangeSets, Step, StepRefusal};
use network_engine::tree::error::TreeError;
use network_engine::tree::matrix::MatrixTree;
use network_engine::tree::unilevel::UnilevelTree;
use proptest::prelude::*;
use proptest::test_runner::TestCaseError;
use serde::{Serialize, de::DeserializeOwned};
use uuid::Uuid;

/// One random operation: a kind and three random picks.
type Op = (u8, usize, usize, usize);

fn ops() -> impl Strategy<Value = Vec<Op>> {
    prop::collection::vec((0u8..8, 0usize..64, 0usize..64, 0usize..8), 1..80)
}

fn fresh_id(next: &mut usize) -> Uuid {
    *next += 1;
    uuid_from_index(*next)
}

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

fn streamline_step(engine: &mut StreamlineEngine, live: &mut Vec<Uuid>, next: &mut usize, op: Op) {
    let (kind, a, b, c) = op;
    let timestamp = 1000 + *next as i64;
    if live.is_empty() || kind <= 5 {
        let id = fresh_id(next);
        let mut streams = engine.list_streams();
        streams.sort_by_key(|stream| (stream.created_at, stream.id));
        let owners: Vec<Uuid> = streams
            .iter()
            .map(|stream| stream.owner_id)
            .filter(|owner| live.contains(owner))
            .collect();
        let sponsor = if live.is_empty() {
            uuid_from_index(0)
        } else if b % 2 == 0 && !owners.is_empty() {
            owners[b / 2 % owners.len()]
        } else {
            live[b % live.len()]
        };
        let stream_override = if c % 3 == 0 {
            Some((c / 3) as u32 + 1)
        } else {
            None
        };
        match engine.add_member(id, sponsor, timestamp, stream_override) {
            Ok(_) => live.push(id),
            Err(
                StreamlineError::StreamChoiceNotAllowed
                | StreamlineError::StreamNotFound(_)
                | StreamlineError::StreamFrozen(_)
                | StreamlineError::SponsorNotInStream(_, _)
                | StreamlineError::NoStreamsAvailable,
            ) => {}
            Err(e) => panic!(
                "adding {id} sponsored by {sponsor} with stream override {stream_override:?} returned an error: {e}"
            ),
        }
        return;
    }
    let target = live[a % live.len()];
    match kind {
        6 => {
            if let Err(e) = engine.remove_member(target, timestamp) {
                panic!("removing {target} returned an error: {e}");
            }
        }
        _ if c % 2 == 0 => {
            let total = (c / 2) as u32 + 1;
            if let Err(e) = engine.expand_streams(target, total, timestamp) {
                panic!("expanding {target} to {total} streams returned an error: {e}");
            }
        }
        _ => {
            let total = (b % 5) as u32;
            let owns_a_stream = engine
                .list_streams()
                .iter()
                .any(|stream| stream.owner_id == target);
            match engine.update_stream_allowance(target, total, timestamp) {
                Ok(_) => {}
                Err(StreamlineError::NoOwnedStreams(owner))
                    if owner == target && !owns_a_stream => {}
                Err(e) => {
                    panic!("setting {target}'s stream allowance to {total} returned an error: {e}")
                }
            }
        }
    }
    live.retain(|u| engine.contains_member(*u));
}

fn streamline_config(round_robin: bool, choice: bool, freeze: bool) -> StreamlineConfig {
    StreamlineConfig {
        assignment_mode: if round_robin {
            StreamAssignmentMode::RoundRobin
        } else {
            StreamAssignmentMode::SponsorStream
        },
        enrollment_stream_choice: choice,
        freeze_on_demotion: freeze,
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
        freeze in any::<bool>(),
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
        freeze in any::<bool>(),
        ops in ops(),
        split in 0usize..80,
    ) {
        let engine = StreamlineEngine::new(streamline_config(round_robin, choice, freeze), 1000);
        assert_restored_twin_tracks_original(engine, &ops, split, streamline_step)?;
    }
}
