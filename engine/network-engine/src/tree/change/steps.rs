//! The rule each step checks, and the change it makes.

use std::collections::{BTreeMap, HashSet};

use uuid::Uuid;

use super::journal::Journal;
use super::{ChangeTree, DetachedSubtree, Step, StepRefusal};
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
    pub(crate) move_subjects: Vec<NodeIndex>,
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

fn check_new_user<T: ChangeTree>(tree: &T, user_id: Uuid) -> Result<(), StepRefusal> {
    if user_id.is_nil() {
        return Err(TreeError::NilUserId.into());
    }
    if tree.arena().index.contains_key(&user_id) {
        return Err(TreeError::UserAlreadyExists(user_id).into());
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
    check_new_user(tree, user_id)?;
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
    check_new_user(tree, user_id)?;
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

fn move_node<T: ChangeTree>(
    _tree: &mut T,
    _j: &mut Journal,
    _p: &mut Progress,
    _i: usize,
    _user_id: Uuid,
    _parent_id: Uuid,
    _position: Option<u8>,
) -> Result<(), StepRefusal> {
    Ok(())
}

fn detach_leaf<T: ChangeTree>(
    _tree: &mut T,
    _j: &mut Journal,
    _p: &mut Progress,
    _i: usize,
    _user_id: Uuid,
) -> Result<(), StepRefusal> {
    Ok(())
}

fn detach_node<T: ChangeTree>(
    _tree: &mut T,
    _j: &mut Journal,
    _p: &mut Progress,
    _i: usize,
    _user_id: Uuid,
) -> Result<(), StepRefusal> {
    Ok(())
}

fn detach_subtree<T: ChangeTree>(
    _tree: &mut T,
    _j: &mut Journal,
    _p: &mut Progress,
    _i: usize,
    _user_id: Uuid,
    _to_tank: bool,
) -> Result<(), StepRefusal> {
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::tree::binary::BinaryTree;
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

    fn run_with(tree: &mut UnilevelTree, p: &mut Progress, first: usize, steps: &[Step]) {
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
}
