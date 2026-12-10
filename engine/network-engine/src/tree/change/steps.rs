//! The rule each step checks, and the change it makes.

use std::collections::{BTreeMap, BTreeSet, HashSet};

use uuid::Uuid;

use super::journal::Journal;
use super::{ChangeTree, DetachedMember, DetachedSubtree, Step, StepRefusal};
use crate::tree::error::TreeError;
use crate::tree::node::{Node, NodeIndex};

/// What the steps of one change set did so far.
#[derive(Default)]
pub(crate) struct Progress {
    /// Each node a step placed, moved, re-sponsored or orphaned, with the last such step.
    pub(crate) touched: BTreeMap<NodeIndex, usize>,
    /// Each node a step left with no sponsor, with the first such step since it last had one.
    pub(crate) lost_sponsor: BTreeMap<NodeIndex, usize>,
    pub(crate) placed: HashSet<NodeIndex>,
    pub(crate) move_subjects: BTreeSet<NodeIndex>,
    pub(crate) tombstoned: Vec<Uuid>,
    pub(crate) detached: Vec<DetachedSubtree>,
}

/// Runs one step against the tree as earlier steps left it.
pub(crate) fn run_step<T: ChangeTree>(
    tree: &mut T,
    j: &mut Journal,
    p: &mut Progress,
    i: usize,
    step: &Step,
) -> Result<(), StepRefusal> {
    match *step {
        Step::PlaceRoot {
            user_id,
            enrolled_at,
        } => place_root(tree, j, p, i, user_id, enrolled_at),
        Step::Place {
            user_id,
            parent_id,
            position,
            sponsor_id,
            enrolled_at,
        } => place(
            tree,
            j,
            p,
            i,
            user_id,
            parent_id,
            position,
            sponsor_id,
            enrolled_at,
        ),
        Step::Move {
            user_id,
            parent_id,
            position,
        } => move_node(tree, j, p, i, user_id, parent_id, position),
        Step::DetachLeaf { user_id } => detach_leaf(tree, j, p, i, user_id),
        Step::DetachNode { user_id } => detach_node(tree, j, p, i, user_id),
        Step::DetachSubtree { user_id, to_tank } => detach_subtree(tree, j, p, i, user_id, to_tank),
        Step::SetSponsor {
            user_id,
            sponsor_id,
        } => set_sponsor(tree, j, p, i, user_id, sponsor_id),
    }
}

fn check_new_user<T: ChangeTree>(tree: &T, p: &Progress, user_id: Uuid) -> Result<(), StepRefusal> {
    if user_id.is_nil() {
        return Err(TreeError::NilUserId.into());
    }
    if tree.arena().index.contains_key(&user_id) {
        return Err(TreeError::UserAlreadyExists(user_id).into());
    }
    if p.tombstoned.contains(&user_id) {
        return Err(StepRefusal::DetachedUserCannotBePlaced(user_id));
    }
    tree.check_new_user(user_id)?;
    Ok(())
}

fn new_node(user_id: Uuid, sponsor: Option<NodeIndex>, depth: u32, enrolled_at: i64) -> Node {
    Node {
        user_id,
        parent: None,
        children: Vec::new(),
        sponsor,
        sponsored: Vec::new(),
        depth,
        enrolled_at,
    }
}

fn place_root<T: ChangeTree>(
    tree: &mut T,
    j: &mut Journal,
    p: &mut Progress,
    i: usize,
    user_id: Uuid,
    enrolled_at: i64,
) -> Result<(), StepRefusal> {
    if user_id.is_nil() {
        return Err(TreeError::NilUserId.into());
    }
    if tree.arena().root.is_some() {
        return Err(TreeError::RootAlreadyExists.into());
    }
    check_new_user(tree, p, user_id)?;
    let idx = j.alloc(tree.arena_mut(), new_node(user_id, None, 0, enrolled_at));
    j.set_index(tree.arena_mut(), user_id, Some(idx));
    j.set_root(tree.arena_mut(), Some(idx));
    tree.add_slot_entry(j, idx);
    p.placed.insert(idx);
    p.lost_sponsor.remove(&idx);
    p.touched.insert(idx, i);
    Ok(())
}

#[allow(clippy::too_many_arguments)]
fn place<T: ChangeTree>(
    tree: &mut T,
    j: &mut Journal,
    p: &mut Progress,
    i: usize,
    user_id: Uuid,
    parent_id: Uuid,
    position: Option<u8>,
    sponsor_id: Uuid,
    enrolled_at: i64,
) -> Result<(), StepRefusal> {
    check_new_user(tree, p, user_id)?;
    let parent = tree.arena().resolve(parent_id)?;
    let sponsor = tree
        .arena()
        .index
        .get(&sponsor_id)
        .copied()
        .ok_or(TreeError::SponsorNotFound(sponsor_id))?;
    tree.check_slot(parent, position)?;
    let depth = tree.arena().node(parent).depth + 1;
    let idx = j.alloc(
        tree.arena_mut(),
        new_node(user_id, Some(sponsor), depth, enrolled_at),
    );
    j.set_index(tree.arena_mut(), user_id, Some(idx));
    tree.add_slot_entry(j, idx);
    tree.attach(j, idx, parent, position);
    j.node_mut(tree.arena_mut(), sponsor).sponsored.push(idx);
    p.placed.insert(idx);
    p.lost_sponsor.remove(&idx);
    p.touched.insert(idx, i);
    Ok(())
}

fn set_sponsor<T: ChangeTree>(
    tree: &mut T,
    j: &mut Journal,
    p: &mut Progress,
    i: usize,
    user_id: Uuid,
    sponsor_id: Uuid,
) -> Result<(), StepRefusal> {
    let user = tree.arena().resolve(user_id)?;
    let sponsor = tree
        .arena()
        .index
        .get(&sponsor_id)
        .copied()
        .ok_or(TreeError::SponsorNotFound(sponsor_id))?;
    if user == sponsor {
        return Err(StepRefusal::SponsorIsSelf(user_id));
    }
    if tree.arena().root == Some(user) {
        return Err(StepRefusal::RootCannotTakeSponsor(user_id));
    }
    let mut cursor = Some(sponsor);
    for _ in 0..=tree.arena().nodes.len() {
        match cursor {
            Some(c) if c == user => {
                return Err(StepRefusal::SponsorCycle {
                    user_id,
                    sponsor_id,
                });
            }
            Some(c) => cursor = tree.arena().nodes[c.0].sponsor,
            None => break,
        }
    }
    if let Some(old) = tree.arena().node(user).sponsor {
        if !tree.arena().nodes[old.0].user_id.is_nil() {
            j.node_mut(tree.arena_mut(), old)
                .sponsored
                .retain(|&s| s != user);
        }
    }
    j.node_mut(tree.arena_mut(), user).sponsor = Some(sponsor);
    j.node_mut(tree.arena_mut(), sponsor).sponsored.push(user);
    p.touched.insert(user, i);
    p.lost_sponsor.remove(&user);
    Ok(())
}

/// Tombstones one node whose parent link is already handled.
fn tombstone_node<T: ChangeTree>(
    tree: &mut T,
    j: &mut Journal,
    p: &mut Progress,
    i: usize,
    idx: NodeIndex,
) {
    let node = tree.arena().node(idx).clone();
    if let Some(s) = node.sponsor {
        if !tree.arena().nodes[s.0].user_id.is_nil() {
            j.node_mut(tree.arena_mut(), s)
                .sponsored
                .retain(|&r| r != idx);
        }
    }
    for r in node.sponsored {
        if !tree.arena().nodes[r.0].user_id.is_nil() {
            j.node_mut(tree.arena_mut(), r).sponsor = None;
            p.touched.insert(r, i);
            p.lost_sponsor.entry(r).or_insert(i);
        }
    }
    if tree.arena().root == Some(idx) {
        j.set_root(tree.arena_mut(), None);
    }
    j.set_index(tree.arena_mut(), node.user_id, None);
    tree.remove_slot_entry(j, idx);
    j.tombstone(tree.arena_mut(), idx);
    p.touched.remove(&idx);
    p.lost_sponsor.remove(&idx);
    p.move_subjects.remove(&idx);
    p.tombstoned.push(node.user_id);
}

fn detach_leaf<T: ChangeTree>(
    tree: &mut T,
    j: &mut Journal,
    p: &mut Progress,
    i: usize,
    user_id: Uuid,
) -> Result<(), StepRefusal> {
    let idx = tree.arena().resolve(user_id)?;
    if tree.arena().root == Some(idx) {
        return Err(StepRefusal::RootCannotDetach(user_id));
    }
    let children = tree.arena().node(idx).children.len();
    if children > 0 {
        return Err(TreeError::HasChildren(user_id, children).into());
    }
    tree.detach_from_parent(j, idx);
    tombstone_node(tree, j, p, i, idx);
    Ok(())
}

fn detach_node<T: ChangeTree>(
    tree: &mut T,
    j: &mut Journal,
    p: &mut Progress,
    i: usize,
    user_id: Uuid,
) -> Result<(), StepRefusal> {
    let idx = tree.arena().resolve(user_id)?;
    if tree.arena().root == Some(idx) {
        return Err(StepRefusal::RootCannotDetach(user_id));
    }
    for child in tree.arena().node(idx).children.clone() {
        tree.detach_from_parent(j, child);
        p.touched.insert(child, i);
    }
    tree.detach_from_parent(j, idx);
    tombstone_node(tree, j, p, i, idx);
    Ok(())
}

fn detach_subtree<T: ChangeTree>(
    tree: &mut T,
    j: &mut Journal,
    p: &mut Progress,
    i: usize,
    user_id: Uuid,
    to_tank: bool,
) -> Result<(), StepRefusal> {
    let idx = tree.arena().resolve(user_id)?;
    if tree.arena().root == Some(idx) {
        return Err(StepRefusal::RootCannotDetach(user_id));
    }
    let mut order = Vec::new();
    let mut queue = std::collections::VecDeque::from(tree.arena().node(idx).children.clone());
    while let Some(n) = queue.pop_front() {
        order.push(n);
        queue.extend(tree.arena().node(n).children.iter().copied());
    }
    order.push(idx);
    let sponsor_id = |t: &T, n: NodeIndex| {
        t.arena()
            .node(n)
            .sponsor
            .map(|s| t.arena().nodes[s.0].user_id)
    };
    let members = order
        .iter()
        .map(|&n| DetachedMember {
            user_id: tree.arena().node(n).user_id,
            sponsor_id: sponsor_id(tree, n),
            enrolled_at: tree.arena().node(n).enrolled_at,
        })
        .collect();
    tree.detach_from_parent(j, idx);
    for &n in &order {
        tombstone_node(tree, j, p, i, n);
    }
    p.detached.push(DetachedSubtree {
        step_index: i,
        to_tank,
        members,
    });
    Ok(())
}

fn move_node<T: ChangeTree>(
    tree: &mut T,
    j: &mut Journal,
    p: &mut Progress,
    i: usize,
    user_id: Uuid,
    parent_id: Uuid,
    position: Option<u8>,
) -> Result<(), StepRefusal> {
    let idx = tree.arena().resolve(user_id)?;
    let parent = tree.arena().resolve(parent_id)?;
    if tree.arena().root == Some(idx) {
        return Err(StepRefusal::RootCannotMove(user_id));
    }
    let mut cursor = Some(parent);
    for _ in 0..=tree.arena().nodes.len() {
        match cursor {
            Some(c) if c == idx => {
                return Err(StepRefusal::TargetInsideOwnSubtree { user_id, parent_id });
            }
            Some(c) => cursor = tree.arena().nodes[c.0].parent,
            None => break,
        }
    }
    tree.detach_from_parent(j, idx);
    tree.check_slot(parent, position)?;
    tree.attach(j, idx, parent, position);
    p.move_subjects.insert(idx);
    p.touched.insert(idx, i);
    Ok(())
}

/// Sets the depth of every placed or moved node and of its descendants.
pub(crate) fn recompute_depths<T: ChangeTree>(tree: &mut T, j: &mut Journal, p: &Progress) {
    let starts: Vec<NodeIndex> = p
        .placed
        .iter()
        .chain(p.move_subjects.iter())
        .copied()
        .collect();
    let mut visited: HashSet<NodeIndex> = HashSet::new();
    for start in starts {
        if visited.contains(&start) || tree.arena().nodes[start.0].user_id.is_nil() {
            continue;
        }
        let mut hops = 0u32;
        let mut cursor = start;
        let mut reached_root = false;
        for _ in 0..=tree.arena().nodes.len() {
            match tree.arena().nodes[cursor.0].parent {
                Some(up) => {
                    hops += 1;
                    cursor = up;
                }
                None => {
                    reached_root = tree.arena().root == Some(cursor);
                    break;
                }
            }
        }
        if !reached_root {
            continue;
        }
        let mut queue = std::collections::VecDeque::from([(start, hops)]);
        while let Some((n, depth)) = queue.pop_front() {
            if !visited.insert(n) {
                continue;
            }
            if tree.arena().nodes[n.0].depth != depth {
                j.node_mut(tree.arena_mut(), n).depth = depth;
            }
            for &c in &tree.arena().nodes[n.0].children {
                queue.push_back((c, depth + 1));
            }
        }
    }
}

/// Every live non-root node this change set placed, or that a step moved or whose parent, slot or depth changed.
pub(crate) fn moved_nodes<T: ChangeTree>(
    tree: &T,
    j: &Journal,
    p: &Progress,
) -> Vec<super::MovedNode> {
    let arena = tree.arena();
    let mut candidates: Vec<NodeIndex> =
        j.recorded_nodes().chain(p.placed.iter().copied()).collect();
    candidates.sort();
    candidates.dedup();
    let mut moved: Vec<super::MovedNode> = candidates
        .into_iter()
        .filter_map(|idx| {
            let now = &arena.nodes[idx.0];
            if now.user_id.is_nil() {
                return None;
            }
            let changed = p.placed.contains(&idx) || {
                let prior = j.prior_node(idx)?;
                prior.user_id == now.user_id
                    && (prior.parent != now.parent
                        || prior.depth != now.depth
                        || p.move_subjects.contains(&idx))
            };
            let parent = now.parent?;
            changed.then(|| super::MovedNode {
                user_id: now.user_id,
                parent_id: arena.nodes[parent.0].user_id,
                position: tree.position_of(idx),
                depth: now.depth,
            })
        })
        .collect();
    moved.sort_by_key(|m| m.user_id);
    moved
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::config::matrix::SpilloverDirection;
    use crate::test_support::change_set::ChangeSetBuilder;
    use crate::tree::binary::BinaryTree;
    use crate::tree::change::MovedNode;
    use crate::tree::matrix::{MatrixTree, PruningMode};
    use crate::tree::test_helpers::test_uuid;
    use crate::tree::unilevel::UnilevelTree;

    fn run<T: ChangeTree>(tree: &mut T, steps: &[Step]) -> Result<(), StepRefusal> {
        let mut j = Journal::start(tree.arena());
        let mut p = Progress::default();
        for (i, step) in steps.iter().enumerate() {
            run_step(tree, &mut j, &mut p, i, step)?;
        }
        Ok(())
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

    fn sponsor(n: u8, sponsor: u8) -> Step {
        Step::SetSponsor {
            user_id: test_uuid(n),
            sponsor_id: test_uuid(sponsor),
        }
    }

    fn uni(steps: &[Step]) -> UnilevelTree {
        let mut tree = UnilevelTree::new();
        run(&mut tree, steps).unwrap();
        tree
    }

    fn idx<T: ChangeTree>(tree: &T, n: u8) -> NodeIndex {
        tree.arena().index[&test_uuid(n)]
    }

    #[test]
    fn place_root_refuses_a_second_root() {
        let mut tree = uni(&[root(1)]);
        assert_eq!(
            run(&mut tree, &[root(2)]),
            Err(StepRefusal::Tree(TreeError::RootAlreadyExists))
        );
    }

    #[test]
    fn place_root_refuses_the_nil_user() {
        let mut tree = UnilevelTree::new();
        let step = Step::PlaceRoot {
            user_id: Uuid::nil(),
            enrolled_at: 0,
        };
        assert_eq!(
            run(&mut tree, &[step]),
            Err(StepRefusal::Tree(TreeError::NilUserId))
        );
    }

    #[test]
    fn place_refuses_a_user_already_placed() {
        let mut tree = uni(&[root(1), place(2, 1, 1)]);
        assert_eq!(
            run(&mut tree, &[place(2, 1, 1)]),
            Err(StepRefusal::Tree(TreeError::UserAlreadyExists(test_uuid(
                2
            ))))
        );
    }

    #[test]
    fn place_refuses_a_missing_parent() {
        let mut tree = uni(&[root(1)]);
        assert_eq!(
            run(&mut tree, &[place(3, 9, 1)]),
            Err(StepRefusal::Tree(TreeError::UserNotFound(test_uuid(9))))
        );
    }

    #[test]
    fn place_refuses_a_missing_sponsor() {
        let mut tree = uni(&[root(1)]);
        assert_eq!(
            run(&mut tree, &[place(3, 1, 9)]),
            Err(StepRefusal::Tree(TreeError::SponsorNotFound(test_uuid(9))))
        );
    }

    #[test]
    fn place_refuses_a_bad_slot() {
        let mut tree = BinaryTree::new();
        let at = |n: u8| Step::Place {
            user_id: test_uuid(n),
            parent_id: test_uuid(1),
            position: Some(0),
            sponsor_id: test_uuid(1),
            enrolled_at: n as i64,
        };
        run(&mut tree, &[root(1), at(2)]).unwrap();
        assert!(matches!(
            run(&mut tree, &[at(3)]),
            Err(StepRefusal::Tree(TreeError::PositionOccupied {
                position: 0,
                ..
            }))
        ));
    }

    #[test]
    fn place_sets_depth_sponsor_and_sponsored() {
        let tree = uni(&[root(1), place(2, 1, 1), place(3, 2, 1)]);
        let arena = tree.arena();
        let three = arena.node(idx(&tree, 3));
        assert_eq!(three.depth, 2);
        assert_eq!(three.parent, Some(idx(&tree, 2)));
        assert_eq!(three.sponsor, Some(idx(&tree, 1)));
        assert_eq!(
            arena.node(idx(&tree, 1)).sponsored.last(),
            Some(&idx(&tree, 3))
        );
        assert_eq!(arena.node(idx(&tree, 2)).children, vec![idx(&tree, 3)]);
    }

    #[test]
    fn set_sponsor_refuses_self() {
        let mut tree = uni(&[root(1), place(2, 1, 1)]);
        assert_eq!(
            run(&mut tree, &[sponsor(2, 2)]),
            Err(StepRefusal::SponsorIsSelf(test_uuid(2)))
        );
    }

    #[test]
    fn set_sponsor_refuses_the_root() {
        let mut tree = uni(&[root(1), place(2, 1, 1)]);
        assert_eq!(
            run(&mut tree, &[sponsor(1, 2)]),
            Err(StepRefusal::RootCannotTakeSponsor(test_uuid(1)))
        );
    }

    #[test]
    fn set_sponsor_refuses_a_cycle() {
        let mut tree = uni(&[root(1), place(2, 1, 1), place(3, 1, 2)]);
        assert_eq!(
            run(&mut tree, &[sponsor(2, 3)]),
            Err(StepRefusal::SponsorCycle {
                user_id: test_uuid(2),
                sponsor_id: test_uuid(3)
            })
        );
    }

    #[test]
    fn set_sponsor_moves_the_recruit_to_the_end_of_the_new_list() {
        let mut tree = uni(&[
            root(1),
            place(2, 1, 1),
            place(3, 1, 1),
            place(4, 1, 2),
            place(5, 1, 3),
        ]);
        run(&mut tree, &[sponsor(4, 3)]).unwrap();
        let arena = tree.arena();
        assert!(!arena.node(idx(&tree, 2)).sponsored.contains(&idx(&tree, 4)));
        assert_eq!(
            arena.node(idx(&tree, 3)).sponsored,
            vec![idx(&tree, 5), idx(&tree, 4)]
        );
        assert_eq!(arena.node(idx(&tree, 4)).sponsor, Some(idx(&tree, 3)));
    }

    fn run_with<T: ChangeTree>(tree: &mut T, p: &mut Progress, first: usize, steps: &[Step]) {
        let mut j = Journal::start(tree.arena());
        for (k, step) in steps.iter().enumerate() {
            run_step(tree, &mut j, p, first + k, step).unwrap();
        }
    }

    #[test]
    fn place_root_sets_root_index_depth_and_progress() {
        let mut tree = UnilevelTree::new();
        let mut p = Progress::default();
        run_with(&mut tree, &mut p, 0, &[root(1)]);
        let one = idx(&tree, 1);
        assert_eq!(tree.arena().root, Some(one));
        assert_eq!(tree.arena().node(one).depth, 0);
        assert_eq!(tree.arena().node(one).sponsor, None);
        assert!(p.placed.contains(&one));
        assert_eq!(p.touched.get(&one), Some(&0));
    }

    #[test]
    fn place_root_refuses_the_nil_user_before_an_existing_root() {
        let mut tree = uni(&[root(1)]);
        let step = Step::PlaceRoot {
            user_id: Uuid::nil(),
            enrolled_at: 0,
        };
        assert_eq!(
            run(&mut tree, &[step]),
            Err(StepRefusal::Tree(TreeError::NilUserId))
        );
    }

    #[test]
    fn place_names_the_missing_parent_before_the_missing_sponsor() {
        let mut tree = uni(&[root(1)]);
        assert_eq!(
            run(&mut tree, &[place(3, 8, 9)]),
            Err(StepRefusal::Tree(TreeError::UserNotFound(test_uuid(8))))
        );
    }

    #[test]
    fn place_clears_a_lost_sponsor_entry_left_on_its_slot() {
        let mut tree = uni(&[root(1)]);
        let mut p = Progress::default();
        let next = NodeIndex(tree.arena().nodes.len());
        p.lost_sponsor.insert(next, 0);
        run_with(&mut tree, &mut p, 1, &[place(2, 1, 1)]);
        assert_eq!(idx(&tree, 2), next);
        assert!(!p.lost_sponsor.contains_key(&next));
    }

    #[test]
    fn set_sponsor_clears_the_lost_sponsor_entry() {
        let mut tree = uni(&[root(1), place(2, 1, 1), place(3, 1, 1)]);
        let mut p = Progress::default();
        let three = idx(&tree, 3);
        p.lost_sponsor.insert(three, 0);
        run_with(&mut tree, &mut p, 1, &[sponsor(3, 2)]);
        assert!(!p.lost_sponsor.contains_key(&three));
        assert_eq!(p.touched.get(&three), Some(&1));
    }

    #[test]
    fn set_sponsor_to_the_current_sponsor_moves_the_recruit_to_the_end() {
        let mut tree = uni(&[root(1), place(2, 1, 1), place(3, 1, 1)]);
        run(&mut tree, &[sponsor(2, 1)]).unwrap();
        let arena = tree.arena();
        assert_eq!(
            arena.node(idx(&tree, 1)).sponsored,
            vec![idx(&tree, 3), idx(&tree, 2)]
        );
    }

    fn leaf(n: u8) -> Step {
        Step::DetachLeaf {
            user_id: test_uuid(n),
        }
    }

    fn at(n: u8, parent: u8, position: u8, sponsor: u8) -> Step {
        Step::Place {
            user_id: test_uuid(n),
            parent_id: test_uuid(parent),
            position: Some(position),
            sponsor_id: test_uuid(sponsor),
            enrolled_at: n as i64,
        }
    }

    fn matrix_with_subtree() -> MatrixTree {
        let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
        run(
            &mut tree,
            &[
                root(1),
                at(2, 1, 0, 1),
                at(3, 1, 1, 2),
                at(4, 2, 0, 2),
                at(5, 2, 1, 1),
                at(8, 4, 0, 4),
            ],
        )
        .unwrap();
        tree
    }

    #[test]
    fn place_root_clears_a_lost_sponsor_entry_left_on_its_slot() {
        let mut tree = UnilevelTree::new();
        let mut p = Progress::default();
        p.lost_sponsor.insert(NodeIndex(0), 0);
        run_with(&mut tree, &mut p, 1, &[root(1)]);
        assert_eq!(idx(&tree, 1), NodeIndex(0));
        assert!(p.lost_sponsor.is_empty());
    }

    #[test]
    fn detach_leaf_refuses_a_node_with_children() {
        let mut tree = uni(&[root(1), place(2, 1, 1), place(3, 2, 1)]);
        assert_eq!(
            run(&mut tree, &[leaf(2)]),
            Err(StepRefusal::Tree(TreeError::HasChildren(test_uuid(2), 1)))
        );
    }

    #[test]
    fn detach_leaf_refuses_a_lone_root() {
        let mut tree = uni(&[root(1)]);
        assert_eq!(
            run(&mut tree, &[leaf(1)]),
            Err(StepRefusal::RootCannotDetach(test_uuid(1)))
        );
    }

    #[test]
    fn detach_leaf_refuses_the_root_while_orphans_remain() {
        let mut tree = uni(&[root(1), place(2, 1, 1), place(3, 2, 2), place(4, 2, 2)]);
        let steps = [
            Step::DetachNode {
                user_id: test_uuid(2),
            },
            leaf(1),
            root(9),
        ];
        assert_eq!(
            run(&mut tree, &steps),
            Err(StepRefusal::RootCannotDetach(test_uuid(1)))
        );
    }

    #[test]
    fn detach_leaf_refuses_the_root_once_it_is_the_last_node() {
        let mut tree = uni(&[root(1), place(2, 1, 1)]);
        assert_eq!(
            run(&mut tree, &[leaf(2), leaf(1)]),
            Err(StepRefusal::RootCannotDetach(test_uuid(1)))
        );
    }

    #[test]
    fn detach_leaf_refuses_a_root_with_children_as_the_root() {
        let mut tree = uni(&[root(1), place(2, 1, 1)]);
        assert_eq!(
            run(&mut tree, &[leaf(1)]),
            Err(StepRefusal::RootCannotDetach(test_uuid(1)))
        );
    }

    #[test]
    fn detach_node_refuses_the_root() {
        let mut tree = uni(&[root(1), place(2, 1, 1)]);
        assert_eq!(
            run(
                &mut tree,
                &ChangeSetBuilder::new().detach_node(test_uuid(1)).build()
            ),
            Err(StepRefusal::RootCannotDetach(test_uuid(1)))
        );
    }

    #[test]
    fn detach_subtree_refuses_the_root() {
        let mut tree = uni(&[root(1), place(2, 1, 1)]);
        assert_eq!(
            run(
                &mut tree,
                &ChangeSetBuilder::new()
                    .detach_subtree(test_uuid(1), false)
                    .build()
            ),
            Err(StepRefusal::RootCannotDetach(test_uuid(1)))
        );
    }

    #[test]
    fn detach_node_leaves_children_parentless_and_touched() {
        let mut tree = uni(&[root(1), place(2, 1, 1), place(3, 2, 1), place(4, 2, 1)]);
        let (three, four) = (idx(&tree, 3), idx(&tree, 4));
        let mut p = Progress::default();
        run_with(
            &mut tree,
            &mut p,
            0,
            &[Step::DetachNode {
                user_id: test_uuid(2),
            }],
        );
        assert_eq!(tree.arena().node(three).parent, None);
        assert_eq!(tree.arena().node(four).parent, None);
        assert_eq!(p.touched.get(&three), Some(&0));
        assert_eq!(p.touched.get(&four), Some(&0));
        assert!(!tree.arena().index.contains_key(&test_uuid(2)));
    }

    #[test]
    fn detach_clears_the_sponsor_of_each_recruit() {
        let mut tree = uni(&[root(1), place(2, 1, 1), place(4, 1, 2)]);
        let four = idx(&tree, 4);
        let mut p = Progress::default();
        run_with(&mut tree, &mut p, 0, &[leaf(2)]);
        assert_eq!(tree.arena().node(four).sponsor, None);
        assert_eq!(p.touched.get(&four), Some(&0));
        assert_eq!(p.lost_sponsor.get(&four), Some(&0));
    }

    #[test]
    fn a_tombstone_clears_its_progress_entries() {
        let mut tree = uni(&[root(1), place(2, 1, 1), place(3, 1, 2), place(4, 1, 1)]);
        let three = idx(&tree, 3);
        let mut p = Progress::default();
        p.move_subjects.insert(three);
        run_with(&mut tree, &mut p, 0, &[leaf(2)]);
        assert_eq!(p.touched.get(&three), Some(&0));
        run_with(&mut tree, &mut p, 1, &[leaf(3)]);
        assert!(!p.touched.contains_key(&three));
        assert!(!p.lost_sponsor.contains_key(&three));
        assert!(!p.move_subjects.contains(&three));
        run_with(&mut tree, &mut p, 2, &[place(5, 1, 4), leaf(4)]);
        assert_eq!(idx(&tree, 5), three);
        assert_eq!(p.lost_sponsor.get(&three), Some(&3));
    }

    #[test]
    fn detach_subtree_tombstones_descendants_breadth_first_then_the_user() {
        let mut tree = matrix_with_subtree();
        let mut p = Progress::default();
        run_with(
            &mut tree,
            &mut p,
            0,
            &[Step::DetachSubtree {
                user_id: test_uuid(2),
                to_tank: false,
            }],
        );
        assert_eq!(
            p.tombstoned,
            vec![test_uuid(4), test_uuid(5), test_uuid(8), test_uuid(2)]
        );
    }

    #[test]
    fn detach_subtree_frees_slots_in_the_order_holding_tank_removal_does() {
        let mut removed = matrix_with_subtree();
        let result = removed
            .remove_node(test_uuid(2), PruningMode::HoldingTank)
            .unwrap();
        assert!(!result.responsored.is_empty());
        let mut changed = matrix_with_subtree();
        let mut steps = vec![Step::DetachSubtree {
            user_id: test_uuid(2),
            to_tank: true,
        }];
        for r in &result.responsored {
            steps.push(Step::SetSponsor {
                user_id: r.user_id,
                sponsor_id: r.new_sponsor_id,
            });
        }
        run(&mut changed, &steps).unwrap();
        assert_eq!(changed.arena().free_list, removed.arena().free_list);
    }

    #[test]
    fn detach_subtree_records_members_with_their_current_sponsor() {
        let mut tree = matrix_with_subtree();
        let mut p = Progress::default();
        run_with(
            &mut tree,
            &mut p,
            0,
            &[Step::DetachSubtree {
                user_id: test_uuid(2),
                to_tank: true,
            }],
        );
        let member = |n: u8, s: u8| DetachedMember {
            user_id: test_uuid(n),
            sponsor_id: Some(test_uuid(s)),
            enrolled_at: n as i64,
        };
        assert_eq!(
            p.detached,
            vec![DetachedSubtree {
                step_index: 0,
                to_tank: true,
                members: vec![member(4, 2), member(5, 1), member(8, 4), member(2, 1)],
            }]
        );
    }

    fn run_all<T: ChangeTree>(tree: &mut T, steps: &[Step]) -> (Journal, Progress) {
        let mut j = Journal::start(tree.arena());
        let mut p = Progress::default();
        for (i, step) in steps.iter().enumerate() {
            run_step(tree, &mut j, &mut p, i, step).unwrap();
        }
        (j, p)
    }

    fn mv(n: u8, parent: u8, position: Option<u8>) -> Step {
        Step::Move {
            user_id: test_uuid(n),
            parent_id: test_uuid(parent),
            position,
        }
    }

    fn promote_tree() -> MatrixTree {
        let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
        run(
            &mut tree,
            &[
                root(1),
                at(2, 1, 0, 1),
                at(4, 2, 0, 1),
                at(5, 2, 1, 1),
                at(8, 4, 0, 1),
            ],
        )
        .unwrap();
        tree
    }

    fn promote_steps() -> Vec<Step> {
        vec![
            Step::DetachNode {
                user_id: test_uuid(2),
            },
            mv(4, 1, Some(0)),
            mv(5, 4, Some(1)),
        ]
    }

    #[test]
    fn move_refuses_the_root() {
        let mut tree = uni(&[root(1), place(2, 1, 1)]);
        assert_eq!(
            run(&mut tree, &[mv(1, 2, None)]),
            Err(StepRefusal::RootCannotMove(test_uuid(1)))
        );
    }

    #[test]
    fn move_refuses_a_target_inside_its_own_subtree() {
        let mut tree = uni(&[root(1), place(2, 1, 1), place(3, 2, 1), place(4, 3, 1)]);
        assert_eq!(
            run(&mut tree, &[mv(2, 4, None)]),
            Err(StepRefusal::TargetInsideOwnSubtree {
                user_id: test_uuid(2),
                parent_id: test_uuid(4)
            })
        );
        assert_eq!(
            run(&mut tree, &[mv(2, 2, None)]),
            Err(StepRefusal::TargetInsideOwnSubtree {
                user_id: test_uuid(2),
                parent_id: test_uuid(2)
            })
        );
    }

    #[test]
    fn move_refuses_an_occupied_slot() {
        let mut tree = BinaryTree::new();
        run(
            &mut tree,
            &[root(1), at(2, 1, 0, 1), at(3, 1, 1, 1), at(4, 2, 0, 1)],
        )
        .unwrap();
        assert!(matches!(
            run(&mut tree, &[mv(4, 1, Some(1))]),
            Err(StepRefusal::Tree(TreeError::PositionOccupied {
                position: 1,
                ..
            }))
        ));
    }

    #[test]
    fn move_into_its_own_current_slot_is_allowed() {
        let mut tree = BinaryTree::new();
        run(&mut tree, &[root(1), at(2, 1, 0, 1)]).unwrap();
        let (mut j, p) = run_all(&mut tree, &[mv(2, 1, Some(0))]);
        recompute_depths(&mut tree, &mut j, &p);
        assert_eq!(
            moved_nodes(&tree, &j, &p),
            vec![MovedNode {
                user_id: test_uuid(2),
                parent_id: test_uuid(1),
                position: Some(0),
                depth: 1
            }]
        );
    }

    #[test]
    fn unilevel_move_appends_to_the_new_parent() {
        let mut tree = uni(&[root(1), place(2, 1, 1), place(3, 1, 1), place(4, 2, 1)]);
        run(&mut tree, &[mv(4, 1, None)]).unwrap();
        assert_eq!(
            tree.arena().node(idx(&tree, 1)).children,
            vec![idx(&tree, 2), idx(&tree, 3), idx(&tree, 4)]
        );
    }

    #[test]
    fn promote_shape_recomputes_depths() {
        let mut tree = promote_tree();
        let (mut j, p) = run_all(&mut tree, &promote_steps());
        recompute_depths(&mut tree, &mut j, &p);
        let depth = |n: u8| tree.arena().node(idx(&tree, n)).depth;
        assert_eq!((depth(4), depth(5), depth(8)), (1, 2, 2));
    }

    #[test]
    fn moved_lists_every_live_node_whose_parent_slot_or_depth_changed() {
        let mut tree = promote_tree();
        let (mut j, p) = run_all(&mut tree, &promote_steps());
        recompute_depths(&mut tree, &mut j, &p);
        let m = |n: u8, parent: u8, position: u8, depth: u32| MovedNode {
            user_id: test_uuid(n),
            parent_id: test_uuid(parent),
            position: Some(position),
            depth,
        };
        let mut expected = vec![m(4, 1, 0, 1), m(5, 4, 1, 2), m(8, 4, 0, 2)];
        expected.sort_by_key(|x| x.user_id);
        assert_eq!(moved_nodes(&tree, &j, &p), expected);
    }

    #[test]
    fn depths_follow_the_final_shape_when_a_parent_moves_after_its_child() {
        let mut tree = uni(&[root(1), place(2, 1, 1), place(3, 1, 1), place(4, 3, 1)]);
        let (mut j, p) = run_all(&mut tree, &[mv(4, 2, None), place(5, 2, 1), mv(2, 3, None)]);
        recompute_depths(&mut tree, &mut j, &p);
        let depth = |n: u8| tree.arena().node(idx(&tree, n)).depth;
        assert_eq!((depth(2), depth(4), depth(5)), (2, 3, 3));
    }
}
