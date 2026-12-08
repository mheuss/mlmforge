//! Checks the state a change set leaves before it is kept.

use std::collections::{HashMap, HashSet, VecDeque};

use uuid::Uuid;

use super::journal::Journal;
use super::steps::Progress;
use super::{ChangeError, ChangeTree, FinalCheck};
use crate::tree::node::NodeIndex;

/// Runs every final-state check, then the sponsorless check.
pub(crate) fn final_checks<T: ChangeTree>(
    tree: &T,
    j: &Journal,
    p: &Progress,
) -> Result<(), ChangeError> {
    let arena = tree.arena();
    let live = |n: NodeIndex| !arena.nodes[n.0].user_id.is_nil();
    let mut examined: Vec<NodeIndex> = p.touched.keys().copied().filter(|&n| live(n)).collect();
    let mut seen: HashSet<NodeIndex> = HashSet::new();
    for &start in &p.move_subjects {
        if live(start) {
            let mut queue = VecDeque::from([start]);
            while let Some(n) = queue.pop_front() {
                if !seen.insert(n) {
                    continue;
                }
                examined.push(n);
                queue.extend(arena.nodes[n.0].children.iter().copied());
            }
        }
    }
    examined.sort();
    examined.dedup();

    let failing = |check: FinalCheck, bad: &dyn Fn(NodeIndex) -> bool| -> Result<(), ChangeError> {
        let mut users: Vec<Uuid> = examined
            .iter()
            .copied()
            .filter(|&n| bad(n))
            .map(|n| arena.nodes[n.0].user_id)
            .collect();
        if users.is_empty() {
            return Ok(());
        }
        users.sort();
        Err(ChangeError::FinalStateRefused { check, users })
    };

    failing(FinalCheck::Orphan, &|n| {
        arena.root != Some(n) && arena.nodes[n.0].parent.is_none()
    })?;
    let mut listed: HashMap<NodeIndex, HashMap<NodeIndex, usize>> = HashMap::new();
    for &n in &examined {
        if let Some(parent) = arena.nodes[n.0].parent {
            listed.entry(parent).or_insert_with(|| {
                let mut counts = HashMap::new();
                for &c in &arena.nodes[parent.0].children {
                    *counts.entry(c).or_insert(0) += 1;
                }
                counts
            });
        }
    }
    failing(FinalCheck::Slot, &|n| match arena.nodes[n.0].parent {
        Some(parent) => listed[&parent].get(&n).copied().unwrap_or(0) != 1,
        None => false,
    })?;
    let mut parents: Vec<NodeIndex> = j
        .recorded_nodes()
        .chain(p.placed.iter().copied())
        .chain(examined.iter().filter_map(|&n| arena.nodes[n.0].parent))
        .filter(|&n| live(n))
        .collect();
    parents.sort();
    parents.dedup();
    let mut conflicts: Vec<Uuid> = parents
        .into_iter()
        .filter(|&n| tree.slot_conflict(n))
        .map(|n| arena.nodes[n.0].user_id)
        .collect();
    if !conflicts.is_empty() {
        conflicts.sort();
        return Err(ChangeError::FinalStateRefused {
            check: FinalCheck::SlotMap,
            users: conflicts,
        });
    }
    failing(FinalCheck::Depth, &|n| {
        let expected = match arena.nodes[n.0].parent {
            Some(parent) => arena.nodes[parent.0].depth + 1,
            None => 0,
        };
        arena.nodes[n.0].depth != expected
    })?;
    failing(FinalCheck::DanglingSponsor, &|n| {
        arena.nodes[n.0]
            .sponsor
            .is_some_and(|s| arena.nodes[s.0].user_id.is_nil())
    })?;
    check_sponsorless(tree, p)
}

/// Refuses a change set that leaves a touched live non-root node without a sponsor.
pub(crate) fn check_sponsorless<T: ChangeTree>(tree: &T, p: &Progress) -> Result<(), ChangeError> {
    let arena = tree.arena();
    for (&n, &step_index) in &p.touched {
        let node = &arena.nodes[n.0];
        if node.user_id.is_nil() || arena.root == Some(n) {
            continue;
        }
        if node.sponsor.is_none() {
            let step_index = p.lost_sponsor.get(&n).copied().unwrap_or(step_index);
            return Err(ChangeError::SponsorlessNonRoot {
                user_id: node.user_id,
                step_index,
            });
        }
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::tree::change::Step;
    use crate::tree::change::steps::{recompute_depths, run_step};
    use crate::tree::test_helpers::test_uuid;
    use crate::tree::unilevel::UnilevelTree;

    fn apply<T: ChangeTree>(tree: &mut T, steps: &[Step]) -> (Journal, Progress) {
        let mut j = Journal::start(tree.arena());
        let mut p = Progress::default();
        for (i, step) in steps.iter().enumerate() {
            run_step(tree, &mut j, &mut p, i, step).unwrap();
        }
        recompute_depths(tree, &mut j, &p);
        (j, p)
    }

    fn checked<T: ChangeTree>(tree: &mut T, steps: &[Step]) -> Result<(), ChangeError> {
        let (j, p) = apply(tree, steps);
        final_checks(tree, &j, &p)
    }

    fn root(n: u8) -> Step {
        Step::PlaceRoot {
            user_id: test_uuid(n),
            enrolled_at: n as i64,
        }
    }

    fn place(n: u8, parent: u8, sponsor: u8) -> Step {
        Step::Place {
            user_id: test_uuid(n),
            parent_id: test_uuid(parent),
            position: None,
            sponsor_id: test_uuid(sponsor),
            enrolled_at: n as i64,
        }
    }

    fn mv(n: u8, parent: u8) -> Step {
        Step::Move {
            user_id: test_uuid(n),
            parent_id: test_uuid(parent),
            position: None,
        }
    }

    fn leaf(n: u8) -> Step {
        Step::DetachLeaf {
            user_id: test_uuid(n),
        }
    }

    fn idx<T: ChangeTree>(tree: &T, n: u8) -> NodeIndex {
        tree.arena().index[&test_uuid(n)]
    }

    /// Root 1 with children 2 and 3. Under 3 sit 4, sponsored by 2, and 5.
    fn base() -> UnilevelTree {
        let mut tree = UnilevelTree::new();
        apply(
            &mut tree,
            &[
                root(1),
                place(2, 1, 1),
                place(3, 1, 1),
                place(4, 3, 2),
                place(5, 3, 1),
            ],
        );
        tree
    }

    #[test]
    fn an_orphan_left_by_detach_node_is_refused() {
        let mut tree = base();
        let users = vec![test_uuid(4), test_uuid(5)];
        assert_eq!(
            checked(
                &mut tree,
                &[Step::DetachNode {
                    user_id: test_uuid(3)
                }]
            ),
            Err(ChangeError::FinalStateRefused {
                check: FinalCheck::Orphan,
                users
            })
        );
    }

    #[test]
    fn a_corrupted_depth_is_refused() {
        let mut tree = base();
        let (mut j, p) = apply(&mut tree, &[mv(4, 1)]);
        let four = idx(&tree, 4);
        j.node_mut(tree.arena_mut(), four).depth = 7;
        assert_eq!(
            final_checks(&tree, &j, &p),
            Err(ChangeError::FinalStateRefused {
                check: FinalCheck::Depth,
                users: vec![test_uuid(4)]
            })
        );
    }

    #[test]
    fn a_corrupted_slot_is_refused() {
        let mut tree = base();
        let (mut j, p) = apply(&mut tree, &[place(6, 1, 1)]);
        let (one, six) = (idx(&tree, 1), idx(&tree, 6));
        j.node_mut(tree.arena_mut(), one)
            .children
            .retain(|&c| c != six);
        assert_eq!(
            final_checks(&tree, &j, &p),
            Err(ChangeError::FinalStateRefused {
                check: FinalCheck::Slot,
                users: vec![test_uuid(6)]
            })
        );
    }

    #[test]
    fn a_child_listed_twice_by_its_parent_is_refused() {
        let mut tree = base();
        let (mut j, p) = apply(&mut tree, &[place(6, 1, 1), place(7, 1, 2)]);
        let (one, six) = (idx(&tree, 1), idx(&tree, 6));
        j.node_mut(tree.arena_mut(), one).children.push(six);
        assert_eq!(
            final_checks(&tree, &j, &p),
            Err(ChangeError::FinalStateRefused {
                check: FinalCheck::Slot,
                users: vec![test_uuid(6)]
            })
        );
    }

    #[test]
    fn siblings_each_listed_once_pass_the_slot_check() {
        let mut tree = base();
        let (j, p) = apply(&mut tree, &[place(6, 1, 1), place(7, 1, 2), place(8, 6, 1)]);
        assert_eq!(final_checks(&tree, &j, &p), Ok(()));
    }

    #[test]
    fn sponsorless_names_the_step_that_cleared_the_sponsor() {
        let mut tree = base();
        assert_eq!(
            checked(&mut tree, &[leaf(2), mv(4, 1)]),
            Err(ChangeError::SponsorlessNonRoot {
                user_id: test_uuid(4),
                step_index: 0
            })
        );
    }

    #[test]
    fn a_sponsor_edge_to_a_tombstone_is_refused() {
        let mut tree = base();
        let five = idx(&tree, 5);
        let (mut j, p) = apply(&mut tree, &[leaf(5), mv(4, 1)]);
        let four = idx(&tree, 4);
        j.node_mut(tree.arena_mut(), four).sponsor = Some(five);
        assert_eq!(
            final_checks(&tree, &j, &p),
            Err(ChangeError::FinalStateRefused {
                check: FinalCheck::DanglingSponsor,
                users: vec![test_uuid(4)]
            })
        );
    }

    #[test]
    fn a_recruit_left_without_a_sponsor_is_refused() {
        let mut tree = base();
        assert_eq!(
            checked(&mut tree, &[leaf(2)]),
            Err(ChangeError::SponsorlessNonRoot {
                user_id: test_uuid(4),
                step_index: 0
            })
        );
    }

    #[test]
    fn the_same_recruit_with_a_set_sponsor_passes() {
        let mut tree = base();
        let set = Step::SetSponsor {
            user_id: test_uuid(4),
            sponsor_id: test_uuid(1),
        };
        assert_eq!(checked(&mut tree, &[leaf(2), set]), Ok(()));
    }

    #[test]
    fn an_untouched_sponsorless_node_passes() {
        let mut tree = base();
        let four = idx(&tree, 4);
        tree.arena_mut().nodes[four.0].sponsor = None;
        assert_eq!(checked(&mut tree, &[place(6, 1, 1)]), Ok(()));
    }

    #[test]
    fn a_corrupted_depth_below_a_moved_node_is_refused() {
        let mut tree = base();
        let (mut j, p) = apply(&mut tree, &[mv(3, 2)]);
        let five = idx(&tree, 5);
        j.node_mut(tree.arena_mut(), five).depth = 9;
        assert_eq!(
            final_checks(&tree, &j, &p),
            Err(ChangeError::FinalStateRefused {
                check: FinalCheck::Depth,
                users: vec![test_uuid(5)]
            })
        );
    }

    #[test]
    fn a_new_root_with_a_recruit_passes() {
        let mut tree = UnilevelTree::new();
        assert_eq!(checked(&mut tree, &[root(1), place(2, 1, 1)]), Ok(()));
    }

    #[test]
    fn the_subtree_walk_ends_on_a_children_cycle() {
        let mut tree = base();
        let (mut j, p) = apply(&mut tree, &[mv(3, 2)]);
        let (three, five) = (idx(&tree, 3), idx(&tree, 5));
        j.node_mut(tree.arena_mut(), five).children.push(three);
        assert!(matches!(
            final_checks(&tree, &j, &p),
            Ok(()) | Err(ChangeError::FinalStateRefused { .. })
        ));
    }
}
