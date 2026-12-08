//! Reads a whole subtree in one call, for planning.

use std::collections::VecDeque;

use uuid::Uuid;

use super::{ChangeTree, SubtreeNode};
use crate::tree::error::TreeError;
use crate::tree::node::NodeIndex;

/// Every node in `user_id`'s subtree, breadth-first, children in order.
pub(crate) fn subtree<T: ChangeTree>(
    tree: &T,
    user_id: Uuid,
) -> Result<Vec<SubtreeNode>, TreeError> {
    let arena = tree.arena();
    let start = arena.resolve(user_id)?;
    let id = |n: NodeIndex| arena.node(n).user_id;
    let mut out = Vec::new();
    let mut queue = VecDeque::from([start]);
    while let Some(n) = queue.pop_front() {
        let node = arena.node(n);
        out.push(SubtreeNode {
            user_id: node.user_id,
            parent_id: node.parent.map(id),
            position: tree.position_of(n),
            depth: node.depth,
            sponsor_id: node.sponsor.map(id),
            enrolled_at: node.enrolled_at,
            sponsored: node.sponsored.iter().map(|&s| id(s)).collect(),
        });
        queue.extend(node.children.iter().copied());
    }
    Ok(out)
}

#[cfg(test)]
mod tests {
    use uuid::Uuid;

    use crate::config::matrix::SpilloverDirection;
    use crate::tree::change::{ChangeSets, Step, SubtreeNode};
    use crate::tree::error::TreeError;
    use crate::tree::matrix::MatrixTree;
    use crate::tree::test_helpers::test_uuid;
    use crate::tree::unilevel::UnilevelTree;

    fn u(n: u8) -> Uuid {
        test_uuid(n)
    }

    fn put(n: u8, parent: u8, position: Option<u8>, sponsor: u8) -> Step {
        Step::Place {
            user_id: u(n),
            parent_id: u(parent),
            position,
            sponsor_id: u(sponsor),
            enrolled_at: 100 + n as i64,
        }
    }

    fn root() -> Step {
        Step::PlaceRoot {
            user_id: u(1),
            enrolled_at: 101,
        }
    }

    fn ids(entries: &[SubtreeNode]) -> Vec<Uuid> {
        entries.iter().map(|e| e.user_id).collect()
    }

    fn unilevel() -> UnilevelTree {
        let mut tree = UnilevelTree::new();
        tree.apply_change(&[
            root(),
            put(2, 1, None, 1),
            put(3, 1, None, 1),
            put(4, 2, None, 2),
        ])
        .unwrap();
        tree
    }

    #[test]
    fn subtree_walks_breadth_first_in_child_order() {
        let entries = unilevel().get_subtree(u(1)).unwrap();
        assert_eq!(ids(&entries), vec![u(1), u(2), u(3), u(4)]);
    }

    #[test]
    fn subtree_entries_carry_parent_position_depth_sponsor_and_sponsored() {
        let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
        tree.apply_change(&[
            root(),
            put(2, 1, Some(0), 1),
            put(3, 1, Some(1), 1),
            put(4, 2, Some(1), 2),
            put(6, 4, Some(0), 4),
            put(7, 3, Some(0), 4),
        ])
        .unwrap();

        let entries = tree.get_subtree(u(4)).unwrap();

        assert_eq!(ids(&entries), vec![u(4), u(6)]);
        assert_eq!(
            entries[0],
            SubtreeNode {
                user_id: u(4),
                parent_id: Some(u(2)),
                position: Some(1),
                depth: 2,
                sponsor_id: Some(u(2)),
                enrolled_at: 104,
                sponsored: vec![u(6), u(7)],
            }
        );
    }

    #[test]
    fn subtree_visits_children_in_slot_order() {
        let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
        tree.apply_change(&[root(), put(3, 1, Some(1), 1), put(2, 1, Some(0), 1)])
            .unwrap();

        let entries = tree.get_subtree(u(1)).unwrap();

        assert_eq!(ids(&entries), vec![u(1), u(2), u(3)]);
    }

    #[test]
    fn subtree_of_a_missing_user_is_refused() {
        assert_eq!(
            unilevel().get_subtree(u(99)),
            Err(TreeError::UserNotFound(u(99)))
        );
    }

    #[test]
    fn the_root_entry_has_no_parent() {
        let entries = unilevel().get_subtree(u(1)).unwrap();
        assert_eq!(entries[0].parent_id, None);
        assert_eq!(entries[0].position, None);
    }
}
