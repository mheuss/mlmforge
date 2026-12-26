use serde::{Deserialize, Serialize};
use uuid::Uuid;

use super::arena::Arena;
use super::change::StepRefusal;
use super::change::journal::{Journal, SlotEntry};
use super::error::TreeError;
use super::node::{Node, NodeIndex, Responsored};
use crate::snapshot::SnapshotConsistencyError;
use crate::types::TreePosition;

/// Arena-backed unilevel tree.
///
/// All nodes live in a shared `Arena`. Width is unbounded — every user
/// can enroll unlimited direct children. Position is the child's index
/// in the parent's children Vec.
#[derive(Clone, Serialize, Deserialize)]
pub struct UnilevelTree {
    arena: Arena,
}

impl Default for UnilevelTree {
    fn default() -> Self {
        Self::new()
    }
}

impl UnilevelTree {
    pub fn new() -> Self {
        Self {
            arena: Arena::new(),
        }
    }

    /// Prove a restored tree's stored indexes are in range and live, that the
    /// parent edges form one rooted tree whose root has no sponsor, that every
    /// other live node has a sponsor, and that every sponsor chain ends.
    pub fn validate_restored(&self) -> Result<(), SnapshotConsistencyError> {
        self.arena.validate_restored()
    }

    /// Refuses a root this tree cannot take. Changes nothing.
    pub(crate) fn check_add_root(&self, user_id: Uuid) -> Result<(), TreeError> {
        Arena::check_user_id(user_id)?;
        if self.arena.root.is_some() {
            return Err(TreeError::RootAlreadyExists);
        }
        if self.arena.index.contains_key(&user_id) {
            return Err(TreeError::UserAlreadyExists(user_id));
        }
        Ok(())
    }

    pub fn add_root(&mut self, user_id: Uuid, enrolled_at: i64) -> Result<NodeIndex, TreeError> {
        self.check_add_root(user_id)?;

        let node = Node {
            user_id,
            parent: None,
            children: Vec::new(),
            sponsor: None,
            sponsored: Vec::new(),
            depth: 0,
            enrolled_at,
        };

        let idx = self.arena.alloc_slot(node);
        self.arena.index.insert(user_id, idx);
        self.arena.root = Some(idx);
        Ok(idx)
    }

    /// Internal helper for tests.
    #[cfg(test)]
    pub(crate) fn get_node(&self, user_id: Uuid) -> Result<&Node, TreeError> {
        let idx = self.arena.resolve(user_id)?;
        Ok(self.arena.node(idx))
    }

    /// Refuses a placement this tree cannot take. Changes nothing.
    pub(crate) fn check_add_node(
        &self,
        user_id: Uuid,
        parent_id: Uuid,
        sponsor_id: Uuid,
    ) -> Result<(), TreeError> {
        Arena::check_user_id(user_id)?;
        if self.arena.index.contains_key(&user_id) {
            return Err(TreeError::UserAlreadyExists(user_id));
        }
        self.arena.resolve(parent_id)?;
        self.arena.resolve(sponsor_id).map_err(|e| match e {
            TreeError::UserNotFound(id) => TreeError::SponsorNotFound(id),
            other => other,
        })?;
        Ok(())
    }

    /// Adds a child node under an existing parent.
    ///
    /// The child's position is determined by insertion order — it becomes
    /// the last element in the parent's children Vec.
    ///
    /// `sponsor_id` identifies who recruited this user. In unilevel trees,
    /// this is often the same as `parent_id`, but the API does not assume that.
    pub fn add_node(
        &mut self,
        user_id: Uuid,
        parent_id: Uuid,
        sponsor_id: Uuid,
        enrolled_at: i64,
    ) -> Result<NodeIndex, TreeError> {
        self.check_add_node(user_id, parent_id, sponsor_id)?;
        let parent_idx = self.arena.resolve(parent_id)?;
        let sponsor_idx = self.arena.resolve(sponsor_id)?;
        let parent_depth = self.arena.node(parent_idx).depth;

        let node = Node {
            user_id,
            parent: Some(parent_idx),
            children: Vec::new(),
            sponsor: Some(sponsor_idx),
            sponsored: Vec::new(),
            depth: parent_depth + 1,
            enrolled_at,
        };

        let idx = self.arena.alloc_slot(node);
        self.arena.index.insert(user_id, idx);
        self.arena.node_mut(parent_idx).children.push(idx);
        self.arena.node_mut(sponsor_idx).sponsored.push(idx);
        Ok(idx)
    }

    /// Refuses a removal this tree cannot make. Changes nothing.
    pub(crate) fn check_remove_node(&self, user_id: Uuid) -> Result<(), TreeError> {
        let idx = self.arena.resolve(user_id)?;
        if self.arena.root == Some(idx) {
            return Err(TreeError::CannotRemoveRoot);
        }
        self.check_remove_node_allowing_root(user_id)
    }

    /// Refuses a removal this tree cannot make, but allows the root's.
    /// Changes nothing.
    fn check_remove_node_allowing_root(&self, user_id: Uuid) -> Result<(), TreeError> {
        let idx = self.arena.resolve(user_id)?;
        let child_count = self.arena.node(idx).children.len();
        if child_count > 0 {
            return Err(TreeError::HasChildren(user_id, child_count));
        }
        self.arena.check_sponsored_removable(&[idx])
    }

    /// Removes a leaf node, other than the root, from the tree.
    pub(crate) fn remove_node(&mut self, user_id: Uuid) -> Result<Vec<Responsored>, TreeError> {
        self.check_remove_node(user_id)?;
        self.remove_node_allowing_root(user_id)
    }

    /// Removes a leaf node from the tree, even when it is the root.
    pub(crate) fn remove_node_allowing_root(
        &mut self,
        user_id: Uuid,
    ) -> Result<Vec<Responsored>, TreeError> {
        self.check_remove_node_allowing_root(user_id)?;
        let idx = self.arena.resolve(user_id)?;

        // Remove from parent's children list
        if let Some(parent_idx) = self.arena.node(idx).parent {
            self.arena
                .node_mut(parent_idx)
                .children
                .retain(|&child_idx| child_idx != idx);
        }

        // Remove from sponsor's sponsored list
        if let Some(sponsor_idx) = self.arena.node(idx).sponsor {
            self.arena
                .node_mut(sponsor_idx)
                .sponsored
                .retain(|&s| s != idx);
        }

        if self.arena.root == Some(idx) {
            self.arena.root = None;
        }

        let moved = self.arena.reparent_sponsored(&[idx]);
        self.arena.index.remove(&user_id);
        self.arena.tombstone(idx);
        Ok(moved)
    }

    /// Computes a full position snapshot for a user.
    pub fn get_position(&self, user_id: Uuid) -> Result<TreePosition, TreeError> {
        let idx = self.arena.resolve(user_id)?;
        Ok(self.arena.get_position(idx))
    }

    /// Returns all nodes in the subtree under a specific child position.
    pub fn get_branch(&self, user_id: Uuid, position: usize) -> Result<Vec<&Node>, TreeError> {
        let idx = self.arena.resolve(user_id)?;
        self.arena.get_branch(idx, position)
    }

    /// Counts nodes in the subtree under a specific child position.
    pub fn count_branch(&self, user_id: Uuid, position: usize) -> Result<usize, TreeError> {
        let idx = self.arena.resolve(user_id)?;
        self.arena.count_branch(idx, position)
    }

    /// Provides read access to the arena for commission calculators
    /// and other crate-internal consumers.
    #[allow(dead_code)] // Will be used by commission calculators.
    pub(crate) fn arena(&self) -> &Arena {
        &self.arena
    }
}

impl_arena_delegations!(UnilevelTree);
impl_tree_navigator!(UnilevelTree);

impl std::fmt::Debug for UnilevelTree {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        let root_id = self.arena.root.map(|idx| self.arena.node(idx).user_id);
        write!(
            f,
            "UnilevelTree {{ nodes: {}, root: {:?} }}",
            self.arena.node_count(),
            root_id
        )
    }
}

impl crate::tree::change::ChangeTree for UnilevelTree {
    fn arena(&self) -> &Arena {
        &self.arena
    }
    fn arena_mut(&mut self) -> &mut Arena {
        &mut self.arena
    }

    fn check_slot(&self, parent: NodeIndex, position: Option<u8>) -> Result<(), StepRefusal> {
        match position {
            None => Ok(()),
            Some(position) => Err(StepRefusal::PositionNotAllowed {
                parent_id: self.arena.node(parent).user_id,
                position,
            }),
        }
    }

    fn attach(&mut self, j: &mut Journal, child: NodeIndex, parent: NodeIndex, _: Option<u8>) {
        j.node_mut(&mut self.arena, parent).children.push(child);
        j.node_mut(&mut self.arena, child).parent = Some(parent);
    }

    fn detach_from_parent(&mut self, j: &mut Journal, child: NodeIndex) {
        if let Some(parent) = self.arena.node(child).parent {
            j.node_mut(&mut self.arena, parent)
                .children
                .retain(|&c| c != child);
        }
        j.node_mut(&mut self.arena, child).parent = None;
    }

    fn position_of(&self, _: NodeIndex) -> Option<u8> {
        None
    }
    fn slot_entry(&self, _: NodeIndex) -> Option<SlotEntry> {
        None
    }
    fn put_slot_entry(&mut self, _: NodeIndex, _: Option<SlotEntry>) {}
    fn add_slot_entry(&mut self, _: &mut Journal, _: NodeIndex) {}
    fn remove_slot_entry(&mut self, _: &mut Journal, _: NodeIndex) {}
    fn validate(&self) -> Result<(), SnapshotConsistencyError> {
        self.validate_restored()
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::tree::change::journal::Journal;
    use crate::tree::change::{ChangeTree, StepRefusal};
    use crate::tree::test_helpers::{test_uuid, test_uuid_u16};

    #[test]
    fn validate_restored_accepts_a_healthy_tree() {
        // Paired with the fault test below. Without this, a body hard-coded to
        // Err would pass that one.
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 0).unwrap();

        assert_eq!(tree.validate_restored(), Ok(()));
    }

    #[test]
    fn validate_restored_rejects_a_root_that_has_a_sponsor() {
        let mut tree = UnilevelTree::new();
        let root = tree.add_root(test_uuid(1), 0).unwrap();
        tree.arena.nodes[root.0].sponsor = Some(root);
        tree.arena.nodes[root.0].sponsored.push(root);

        assert_eq!(
            tree.validate_restored(),
            Err(SnapshotConsistencyError::RootHasSponsor {
                slot: 0,
                user_id: test_uuid(1),
                sponsor: 0,
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_non_root_with_no_sponsor() {
        let mut tree = UnilevelTree::new();
        let root = tree.add_root(test_uuid(1), 0).unwrap();
        let child = tree
            .add_node(test_uuid(2), test_uuid(1), test_uuid(1), 1)
            .unwrap();
        tree.arena.nodes[child.0].sponsor = None;
        tree.arena.nodes[root.0].sponsored.clear();

        assert_eq!(
            tree.validate_restored(),
            Err(SnapshotConsistencyError::SponsorlessNodeNotRoot {
                slot: child.0,
                user_id: test_uuid(2),
                root: root.0,
            })
        );
    }

    #[test]
    fn validate_restored_surfaces_an_arena_fault() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 0).unwrap();
        tree.arena.index.insert(test_uuid(2), NodeIndex(99));

        assert!(matches!(
            tree.validate_restored(),
            Err(SnapshotConsistencyError::IndexSlotOutOfRange { .. })
        ));
    }

    #[test]
    fn validate_restored_rejects_a_child_its_parent_does_not_list() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 0).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 0)
            .unwrap();
        tree.arena.nodes[0].children.clear();

        assert_eq!(
            tree.validate_restored(),
            Err(SnapshotConsistencyError::EdgeNotReciprocated {
                field: "parent",
                slot: 1,
                target: 0,
                reverse_field: "children",
            })
        );
    }

    #[test]
    fn add_root_to_empty_tree() {
        let mut tree = UnilevelTree::new();
        let result = tree.add_root(test_uuid(1), 1000);
        assert!(result.is_ok());
    }

    #[test]
    fn add_root_sets_depth_zero() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        let node = tree.get_node(test_uuid(1)).unwrap();
        assert_eq!(node.depth, 0);
    }

    #[test]
    fn add_root_twice_fails() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        let result = tree.add_root(test_uuid(2), 2000);
        assert!(matches!(result, Err(TreeError::RootAlreadyExists)));
    }

    #[test]
    fn add_node_under_root() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        let result = tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2000);
        assert!(result.is_ok());
    }

    #[test]
    fn add_node_sets_depth_from_parent() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2000)
            .unwrap();
        tree.add_node(test_uuid(3), test_uuid(2), test_uuid(2), 3000)
            .unwrap();
        let node = tree.get_node(test_uuid(3)).unwrap();
        assert_eq!(node.depth, 2);
    }

    #[test]
    fn add_node_appends_to_parent_children() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2000)
            .unwrap();
        tree.add_node(test_uuid(3), test_uuid(1), test_uuid(1), 3000)
            .unwrap();
        let parent = tree.get_node(test_uuid(1)).unwrap();
        assert_eq!(parent.children.len(), 2);
    }

    #[test]
    fn add_duplicate_user_fails() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        let result = tree.add_node(test_uuid(1), test_uuid(1), test_uuid(1), 2000);
        assert!(matches!(result, Err(TreeError::UserAlreadyExists(_))));
    }

    #[test]
    fn add_node_with_missing_parent_fails() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        let result = tree.add_node(test_uuid(2), test_uuid(99), test_uuid(1), 2000);
        assert!(matches!(result, Err(TreeError::UserNotFound(_))));
    }

    #[test]
    fn add_node_with_missing_sponsor_fails() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        let result = tree.add_node(test_uuid(2), test_uuid(1), test_uuid(99), 2000);
        assert_eq!(result, Err(TreeError::SponsorNotFound(test_uuid(99))));
        assert!(!tree.contains(test_uuid(2)));
    }

    #[test]
    fn add_node_with_missing_parent_and_sponsor_reports_the_parent() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        let result = tree.add_node(test_uuid(2), test_uuid(99), test_uuid(98), 2000);
        assert_eq!(result, Err(TreeError::UserNotFound(test_uuid(99))));
    }

    #[test]
    fn remove_leaf_node() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2000)
            .unwrap();
        let result = tree.remove_node(test_uuid(2));
        assert!(result.is_ok());
    }

    #[test]
    fn remove_node_clears_from_parent_children() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2000)
            .unwrap();
        tree.remove_node(test_uuid(2)).unwrap();
        let parent = tree.get_node(test_uuid(1)).unwrap();
        assert!(parent.children.is_empty());
    }

    #[test]
    fn remove_node_with_children_fails() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2000)
            .unwrap();
        tree.add_node(test_uuid(3), test_uuid(2), test_uuid(1), 3000)
            .unwrap();
        let result = tree.remove_node(test_uuid(2));
        assert!(matches!(result, Err(TreeError::HasChildren(_, 1))));
    }

    #[test]
    fn remove_root_fails() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        let before = serde_json::to_value(&tree).unwrap();

        assert_eq!(
            tree.remove_node(test_uuid(1)),
            Err(TreeError::CannotRemoveRoot)
        );
        assert_eq!(serde_json::to_value(&tree).unwrap(), before);
    }

    #[test]
    fn remove_node_allowing_root_removes_a_childless_root() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();

        assert_eq!(tree.remove_node_allowing_root(test_uuid(1)), Ok(vec![]));
        assert!(!tree.contains(test_uuid(1)));
        assert!(
            tree.add_root(test_uuid(2), 2000).is_ok(),
            "the tree should take a new root"
        );
    }

    #[test]
    fn remove_node_allowing_root_refuses_a_root_with_children() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2000)
            .unwrap();
        let before = serde_json::to_value(&tree).unwrap();

        assert_eq!(
            tree.remove_node_allowing_root(test_uuid(1)),
            Err(TreeError::HasChildren(test_uuid(1), 1))
        );
        assert_eq!(serde_json::to_value(&tree).unwrap(), before);
    }

    #[test]
    fn check_remove_node_refuses_the_root_and_changes_nothing() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        for with_child in [false, true] {
            if with_child {
                tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2000)
                    .unwrap();
            }
            let before = serde_json::to_value(&tree).unwrap();

            assert_eq!(
                tree.check_remove_node(test_uuid(1)),
                Err(TreeError::CannotRemoveRoot),
                "with a child: {with_child}"
            );
            assert_eq!(serde_json::to_value(&tree).unwrap(), before);
        }
    }

    #[test]
    fn remove_nonexistent_user_fails() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        let result = tree.remove_node(test_uuid(99));
        assert!(matches!(result, Err(TreeError::UserNotFound(_))));
    }

    #[test]
    fn removed_slot_is_reused_by_next_add() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2000)
            .unwrap();
        tree.remove_node(test_uuid(2)).unwrap();
        tree.add_node(test_uuid(3), test_uuid(1), test_uuid(1), 3000)
            .unwrap();
        // Arena should still have only 2 slots, not 3
        assert_eq!(tree.arena.nodes.len(), 2);
    }

    #[test]
    fn get_parent_returns_parent_node() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2000)
            .unwrap();
        let parent = tree.get_parent(test_uuid(2)).unwrap();
        assert_eq!(parent.unwrap().user_id, test_uuid(1));
    }

    #[test]
    fn get_parent_of_root_returns_none() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        let parent = tree.get_parent(test_uuid(1)).unwrap();
        assert!(parent.is_none());
    }

    #[test]
    fn get_parent_of_nonexistent_user_fails() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        let result = tree.get_parent(test_uuid(99));
        assert!(matches!(result, Err(TreeError::UserNotFound(_))));
    }

    #[test]
    fn get_children_returns_direct_children_in_position_order() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2000)
            .unwrap();
        tree.add_node(test_uuid(3), test_uuid(1), test_uuid(1), 3000)
            .unwrap();
        tree.add_node(test_uuid(4), test_uuid(1), test_uuid(1), 4000)
            .unwrap();
        let children = tree.get_children(test_uuid(1)).unwrap();
        assert_eq!(children.len(), 3);
        assert_eq!(children[0].user_id, test_uuid(2));
        assert_eq!(children[1].user_id, test_uuid(3));
        assert_eq!(children[2].user_id, test_uuid(4));
    }

    #[test]
    fn get_children_of_leaf_returns_empty() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        let children = tree.get_children(test_uuid(1)).unwrap();
        assert!(children.is_empty());
    }

    #[test]
    fn get_upline_returns_ancestors_to_root() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2000)
            .unwrap();
        tree.add_node(test_uuid(3), test_uuid(2), test_uuid(2), 3000)
            .unwrap();
        tree.add_node(test_uuid(4), test_uuid(3), test_uuid(3), 4000)
            .unwrap();
        // depth 0 = all the way to root
        let upline = tree.get_upline(test_uuid(4), 0).unwrap();
        assert_eq!(upline.len(), 3);
        assert_eq!(upline[0].user_id, test_uuid(3)); // immediate parent
        assert_eq!(upline[1].user_id, test_uuid(2));
        assert_eq!(upline[2].user_id, test_uuid(1)); // root
    }

    #[test]
    fn get_upline_with_depth_limit() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2000)
            .unwrap();
        tree.add_node(test_uuid(3), test_uuid(2), test_uuid(2), 3000)
            .unwrap();
        tree.add_node(test_uuid(4), test_uuid(3), test_uuid(3), 4000)
            .unwrap();
        let upline = tree.get_upline(test_uuid(4), 2).unwrap();
        assert_eq!(upline.len(), 2);
        assert_eq!(upline[0].user_id, test_uuid(3));
        assert_eq!(upline[1].user_id, test_uuid(2));
    }

    #[test]
    fn get_upline_of_root_returns_empty() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        let upline = tree.get_upline(test_uuid(1), 0).unwrap();
        assert!(upline.is_empty());
    }

    #[test]
    fn get_downline_returns_all_descendants() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2000)
            .unwrap();
        tree.add_node(test_uuid(3), test_uuid(1), test_uuid(1), 3000)
            .unwrap();
        tree.add_node(test_uuid(4), test_uuid(2), test_uuid(2), 4000)
            .unwrap();
        // depth 0 = all levels
        let downline = tree.get_downline(test_uuid(1), 0).unwrap();
        assert_eq!(downline.len(), 3);
    }

    #[test]
    fn get_downline_with_depth_limit() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2000)
            .unwrap();
        tree.add_node(test_uuid(3), test_uuid(2), test_uuid(2), 3000)
            .unwrap();
        tree.add_node(test_uuid(4), test_uuid(3), test_uuid(3), 4000)
            .unwrap();
        // depth 1 = direct children only
        let downline = tree.get_downline(test_uuid(1), 1).unwrap();
        assert_eq!(downline.len(), 1);
        assert_eq!(downline[0].user_id, test_uuid(2));
    }

    #[test]
    fn get_downline_returns_bfs_order() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2000)
            .unwrap();
        tree.add_node(test_uuid(3), test_uuid(1), test_uuid(1), 3000)
            .unwrap();
        tree.add_node(test_uuid(4), test_uuid(2), test_uuid(2), 4000)
            .unwrap();
        tree.add_node(test_uuid(5), test_uuid(2), test_uuid(2), 5000)
            .unwrap();
        let downline = tree.get_downline(test_uuid(1), 0).unwrap();
        // BFS: level 1 first (2, 3), then level 2 (4, 5)
        assert_eq!(downline[0].user_id, test_uuid(2));
        assert_eq!(downline[1].user_id, test_uuid(3));
        assert_eq!(downline[2].user_id, test_uuid(4));
        assert_eq!(downline[3].user_id, test_uuid(5));
    }

    #[test]
    fn get_downline_of_leaf_returns_empty() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        let downline = tree.get_downline(test_uuid(1), 0).unwrap();
        assert!(downline.is_empty());
    }

    #[test]
    fn get_position_returns_correct_metadata() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2000)
            .unwrap();
        tree.add_node(test_uuid(3), test_uuid(1), test_uuid(1), 3000)
            .unwrap();
        // Add grandchildren under uuid(2)
        tree.add_node(test_uuid(4), test_uuid(2), test_uuid(2), 4000)
            .unwrap();
        tree.add_node(test_uuid(5), test_uuid(2), test_uuid(2), 5000)
            .unwrap();

        let pos = tree.get_position(test_uuid(2)).unwrap();
        assert_eq!(pos.user_id, test_uuid(2));
        assert_eq!(pos.parent_user_id, Some(test_uuid(1)));
        assert_eq!(pos.position, 0); // first child of root
        assert_eq!(pos.depth, 1);
        assert_eq!(pos.child_count, 2);
    }

    #[test]
    fn get_position_includes_downline_counts() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2000)
            .unwrap();
        tree.add_node(test_uuid(3), test_uuid(1), test_uuid(1), 3000)
            .unwrap();
        tree.add_node(test_uuid(4), test_uuid(2), test_uuid(2), 4000)
            .unwrap();
        tree.add_node(test_uuid(5), test_uuid(2), test_uuid(2), 5000)
            .unwrap();
        tree.add_node(test_uuid(6), test_uuid(4), test_uuid(4), 6000)
            .unwrap();

        let pos = tree.get_position(test_uuid(1)).unwrap();
        // Branch 0 (under uuid(2)): uuid(4), uuid(5), uuid(6) = 3 descendants
        // Branch 1 (under uuid(3)): 0 descendants
        assert_eq!(pos.downline_counts[&0], 3);
        assert_eq!(pos.downline_counts[&1], 0);
    }

    #[test]
    fn get_position_root_has_no_parent() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        let pos = tree.get_position(test_uuid(1)).unwrap();
        assert!(pos.parent_user_id.is_none());
        assert_eq!(pos.position, 0);
    }

    #[test]
    fn get_branch_returns_subtree_under_position() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2000)
            .unwrap();
        tree.add_node(test_uuid(3), test_uuid(1), test_uuid(1), 3000)
            .unwrap();
        tree.add_node(test_uuid(4), test_uuid(2), test_uuid(2), 4000)
            .unwrap();
        tree.add_node(test_uuid(5), test_uuid(2), test_uuid(2), 5000)
            .unwrap();
        // Branch at position 0 under root = everything under uuid(2)
        let branch = tree.get_branch(test_uuid(1), 0).unwrap();
        let ids: Vec<Uuid> = branch.iter().map(|n| n.user_id).collect();
        assert!(ids.contains(&test_uuid(2)));
        assert!(ids.contains(&test_uuid(4)));
        assert!(ids.contains(&test_uuid(5)));
        assert!(!ids.contains(&test_uuid(3)));
    }

    #[test]
    fn get_branch_position_out_of_range_fails() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2000)
            .unwrap();
        let result = tree.get_branch(test_uuid(1), 5);
        assert!(matches!(result, Err(TreeError::PositionOutOfRange { .. })));
    }

    #[test]
    fn get_branch_returns_bfs_order() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2000)
            .unwrap();
        tree.add_node(test_uuid(3), test_uuid(2), test_uuid(2), 3000)
            .unwrap();
        tree.add_node(test_uuid(4), test_uuid(3), test_uuid(3), 4000)
            .unwrap();
        let branch = tree.get_branch(test_uuid(1), 0).unwrap();
        assert_eq!(branch[0].user_id, test_uuid(2));
        assert_eq!(branch[1].user_id, test_uuid(3));
        assert_eq!(branch[2].user_id, test_uuid(4));
    }

    #[test]
    fn count_downline_matches_get_downline_len() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2000)
            .unwrap();
        tree.add_node(test_uuid(3), test_uuid(1), test_uuid(1), 3000)
            .unwrap();
        tree.add_node(test_uuid(4), test_uuid(2), test_uuid(2), 4000)
            .unwrap();
        let count = tree.count_downline(test_uuid(1), 0).unwrap();
        let downline = tree.get_downline(test_uuid(1), 0).unwrap();
        assert_eq!(count, downline.len());
        assert_eq!(count, 3);
    }

    #[test]
    fn count_downline_respects_depth_limit() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2000)
            .unwrap();
        tree.add_node(test_uuid(3), test_uuid(2), test_uuid(2), 3000)
            .unwrap();
        tree.add_node(test_uuid(4), test_uuid(3), test_uuid(3), 4000)
            .unwrap();
        assert_eq!(tree.count_downline(test_uuid(1), 1).unwrap(), 1);
        assert_eq!(tree.count_downline(test_uuid(1), 2).unwrap(), 2);
        assert_eq!(tree.count_downline(test_uuid(1), 0).unwrap(), 3);
    }

    #[test]
    fn count_branch_matches_get_branch_len() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2000)
            .unwrap();
        tree.add_node(test_uuid(3), test_uuid(1), test_uuid(1), 3000)
            .unwrap();
        tree.add_node(test_uuid(4), test_uuid(2), test_uuid(2), 4000)
            .unwrap();
        let count = tree.count_branch(test_uuid(1), 0).unwrap();
        let branch = tree.get_branch(test_uuid(1), 0).unwrap();
        assert_eq!(count, branch.len());
        assert_eq!(count, 2); // uuid(2) + uuid(4)
    }

    #[test]
    fn count_branch_position_out_of_range_fails() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        let result = tree.count_branch(test_uuid(1), 0);
        assert!(matches!(result, Err(TreeError::PositionOutOfRange { .. })));
    }

    #[test]
    fn is_descendant_of_direct_child() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2000)
            .unwrap();
        assert!(tree.is_descendant_of(test_uuid(2), test_uuid(1)).unwrap());
    }

    #[test]
    fn is_descendant_of_deep_descendant() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2000)
            .unwrap();
        tree.add_node(test_uuid(3), test_uuid(2), test_uuid(2), 3000)
            .unwrap();
        tree.add_node(test_uuid(4), test_uuid(3), test_uuid(3), 4000)
            .unwrap();
        assert!(tree.is_descendant_of(test_uuid(4), test_uuid(1)).unwrap());
    }

    #[test]
    fn is_descendant_of_returns_false_for_sibling() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2000)
            .unwrap();
        tree.add_node(test_uuid(3), test_uuid(1), test_uuid(1), 3000)
            .unwrap();
        assert!(!tree.is_descendant_of(test_uuid(2), test_uuid(3)).unwrap());
    }

    #[test]
    fn is_descendant_of_returns_false_for_ancestor() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2000)
            .unwrap();
        // Parent is not a descendant of child
        assert!(!tree.is_descendant_of(test_uuid(1), test_uuid(2)).unwrap());
    }

    #[test]
    fn is_descendant_of_self_returns_false() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        assert!(!tree.is_descendant_of(test_uuid(1), test_uuid(1)).unwrap());
    }

    // --- Edge cases ---

    #[test]
    fn operations_on_empty_tree_fail() {
        let tree = UnilevelTree::new();
        assert!(matches!(
            tree.get_parent(test_uuid(1)),
            Err(TreeError::UserNotFound(_))
        ));
        assert!(matches!(
            tree.get_children(test_uuid(1)),
            Err(TreeError::UserNotFound(_))
        ));
        assert!(matches!(
            tree.get_downline(test_uuid(1), 0),
            Err(TreeError::UserNotFound(_))
        ));
    }

    #[test]
    fn single_node_tree() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        assert!(tree.get_parent(test_uuid(1)).unwrap().is_none());
        assert!(tree.get_children(test_uuid(1)).unwrap().is_empty());
        assert!(tree.get_upline(test_uuid(1), 0).unwrap().is_empty());
        assert!(tree.get_downline(test_uuid(1), 0).unwrap().is_empty());
        assert_eq!(tree.count_downline(test_uuid(1), 0).unwrap(), 0);
        assert!(!tree.is_descendant_of(test_uuid(1), test_uuid(1)).unwrap());
    }

    #[test]
    fn deep_chain_1000_nodes() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid_u16(0), 0).unwrap();
        for i in 1..=1000u16 {
            tree.add_node(
                test_uuid_u16(i),
                test_uuid_u16(i - 1),
                test_uuid_u16(i - 1),
                i as i64,
            )
            .unwrap();
        }
        // No stack overflow from iterative BFS
        let downline = tree.get_downline(test_uuid_u16(0), 0).unwrap();
        assert_eq!(downline.len(), 1000);
        // Deepest node's upline is 1000 long
        let upline = tree.get_upline(test_uuid_u16(1000), 0).unwrap();
        assert_eq!(upline.len(), 1000);
    }

    #[test]
    fn wide_fan_1000_children() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid_u16(0), 0).unwrap();
        for i in 1..=1000u16 {
            tree.add_node(
                test_uuid_u16(i),
                test_uuid_u16(0),
                test_uuid_u16(0),
                i as i64,
            )
            .unwrap();
        }
        let children = tree.get_children(test_uuid_u16(0)).unwrap();
        assert_eq!(children.len(), 1000);
        assert_eq!(tree.count_downline(test_uuid_u16(0), 0).unwrap(), 1000);
    }

    // --- Sponsor tests ---

    #[test]
    fn sponsor_is_set_on_add_node() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2000)
            .unwrap();
        let sponsor = tree.get_sponsor(test_uuid(2)).unwrap();
        assert_eq!(sponsor.unwrap().user_id, test_uuid(1));
    }

    #[test]
    fn sponsor_different_from_parent() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2000)
            .unwrap();
        tree.add_node(test_uuid(3), test_uuid(2), test_uuid(1), 3000)
            .unwrap();
        let parent = tree.get_parent(test_uuid(3)).unwrap().unwrap();
        let sponsor = tree.get_sponsor(test_uuid(3)).unwrap().unwrap();
        assert_eq!(parent.user_id, test_uuid(2));
        assert_eq!(sponsor.user_id, test_uuid(1));
    }

    #[test]
    fn get_sponsored_returns_recruits() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2000)
            .unwrap();
        tree.add_node(test_uuid(3), test_uuid(1), test_uuid(1), 3000)
            .unwrap();
        let sponsored = tree.get_sponsored(test_uuid(1)).unwrap();
        assert_eq!(sponsored.len(), 2);
    }

    #[test]
    fn get_sponsor_upline_walks_sponsor_chain() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2000)
            .unwrap();
        tree.add_node(test_uuid(3), test_uuid(2), test_uuid(2), 3000)
            .unwrap();
        let upline = tree.get_sponsor_upline(test_uuid(3), 0).unwrap();
        assert_eq!(upline.len(), 2);
        assert_eq!(upline[0].user_id, test_uuid(2));
        assert_eq!(upline[1].user_id, test_uuid(1));
    }

    #[test]
    fn remove_node_clears_sponsor_link() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2000)
            .unwrap();
        tree.remove_node(test_uuid(2)).unwrap();
        let sponsored = tree.get_sponsored(test_uuid(1)).unwrap();
        assert!(sponsored.is_empty());
    }

    #[test]
    fn root_has_no_sponsor() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        let sponsor = tree.get_sponsor(test_uuid(1)).unwrap();
        assert!(sponsor.is_none());
    }

    #[test]
    fn snapshot_round_trip() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2000)
            .unwrap();
        tree.add_node(test_uuid(3), test_uuid(1), test_uuid(1), 3000)
            .unwrap();
        tree.add_node(test_uuid(4), test_uuid(2), test_uuid(2), 4000)
            .unwrap();

        let json = serde_json::to_string(&tree).unwrap();
        let restored: UnilevelTree = serde_json::from_str(&json).unwrap();

        // Verify all nodes exist in restored tree.
        assert!(restored.contains(test_uuid(1)));
        assert!(restored.contains(test_uuid(2)));
        assert!(restored.contains(test_uuid(3)));
        assert!(restored.contains(test_uuid(4)));

        // Verify structure is preserved.
        let children = restored.get_children(test_uuid(1)).unwrap();
        assert_eq!(children.len(), 2);
        assert_eq!(children[0].user_id, test_uuid(2));
        assert_eq!(children[1].user_id, test_uuid(3));

        let grandchild = restored.get_children(test_uuid(2)).unwrap();
        assert_eq!(grandchild.len(), 1);
        assert_eq!(grandchild[0].user_id, test_uuid(4));

        // Verify depths are preserved.
        let pos = restored.get_position(test_uuid(4)).unwrap();
        assert_eq!(pos.depth, 2);

        // Verify sponsor links are preserved.
        let sponsor = restored.get_sponsor(test_uuid(4)).unwrap();
        assert_eq!(sponsor.unwrap().user_id, test_uuid(2));
    }

    #[test]
    fn removing_a_recruiter_promotes_their_recruits_to_the_grandsponsor() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 0).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 1)
            .unwrap();
        // Placed under 1 so 2 is childless and reaches the tombstone, but
        // sponsored by 2 so the edge under test outlives its target.
        tree.add_node(test_uuid(3), test_uuid(1), test_uuid(2), 2)
            .unwrap();

        // Without this the test passes even if the fixture stops building the
        // edge under test.
        let before = tree.get_sponsor(test_uuid(3)).unwrap().unwrap();
        assert_eq!(before.user_id, test_uuid(2));

        tree.remove_node(test_uuid(2)).unwrap();

        assert_eq!(tree.validate_restored(), Ok(()));
        let sponsor = tree.get_sponsor(test_uuid(3)).unwrap().unwrap();
        assert_eq!(sponsor.user_id, test_uuid(1));
    }

    #[test]
    fn removal_reports_the_users_it_re_sponsored() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 0).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 1)
            .unwrap();
        tree.add_node(test_uuid(3), test_uuid(1), test_uuid(2), 2)
            .unwrap();

        let moved = tree.remove_node(test_uuid(2)).unwrap();

        assert_eq!(
            moved,
            vec![Responsored {
                user_id: test_uuid(3),
                new_sponsor_id: test_uuid(1),
            }]
        );
    }

    #[test]
    fn a_removal_that_moves_nobody_reports_an_empty_list() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 0).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 1)
            .unwrap();

        let moved = tree.remove_node(test_uuid(2)).unwrap();

        assert!(moved.is_empty());
    }

    #[test]
    fn a_reused_slot_does_not_capture_a_survivors_sponsor_edge() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 0).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 1)
            .unwrap();
        tree.add_node(test_uuid(3), test_uuid(1), test_uuid(2), 2)
            .unwrap();

        let before = tree.get_sponsor(test_uuid(3)).unwrap().unwrap();
        assert_eq!(before.user_id, test_uuid(2));

        tree.remove_node(test_uuid(2)).unwrap();
        tree.add_node(test_uuid(4), test_uuid(1), test_uuid(1), 3)
            .unwrap();
        assert_eq!(
            tree.arena.nodes.len(),
            3,
            "4 must land in the slot 2 vacated, or this tests nothing about reuse"
        );

        assert_eq!(tree.validate_restored(), Ok(()));
        let sponsor = tree.get_sponsor(test_uuid(3)).unwrap().unwrap();
        assert_ne!(
            sponsor.user_id,
            test_uuid(4),
            "the survivor must not be sponsored by whoever reused the slot"
        );
        assert_eq!(sponsor.user_id, test_uuid(1));
    }

    #[test]
    fn removing_a_node_with_no_recruits_and_no_sponsor_still_works() {
        let mut tree = UnilevelTree::new();
        let root = tree.add_root(test_uuid(1), 0).unwrap();
        let two = tree
            .add_node(test_uuid(2), test_uuid(1), test_uuid(1), 1)
            .unwrap();
        tree.arena.node_mut(two).sponsor = None;
        tree.arena.node_mut(root).sponsored.clear();

        assert!(tree.remove_node(test_uuid(2)).is_ok());
    }

    #[test]
    fn removing_a_sponsorless_node_with_recruits_is_refused_and_changes_nothing() {
        let mut tree = UnilevelTree::new();
        let root = tree.add_root(test_uuid(1), 0).unwrap();
        let two = tree
            .add_node(test_uuid(2), test_uuid(1), test_uuid(1), 1)
            .unwrap();
        tree.add_node(test_uuid(3), test_uuid(1), test_uuid(2), 2)
            .unwrap();
        tree.arena.node_mut(two).sponsor = None;
        tree.arena.node_mut(root).sponsored.clear();
        let before = serde_json::to_value(&tree).unwrap();
        let refused = TreeError::SponsorlessWithRecruits {
            user_id: test_uuid(2),
            surviving_sponsored: 1,
        };

        assert_eq!(tree.remove_node(test_uuid(2)), Err(refused));
        assert_eq!(serde_json::to_value(&tree).unwrap(), before);
    }

    #[test]
    fn check_add_root_and_add_root_refuse_a_nil_user_id() {
        let mut tree = UnilevelTree::new();

        assert_eq!(tree.check_add_root(Uuid::nil()), Err(TreeError::NilUserId));
        assert_eq!(tree.add_root(Uuid::nil(), 1000), Err(TreeError::NilUserId));
        assert!(tree.arena.root.is_none());
    }

    #[test]
    fn check_add_node_and_add_node_refuse_a_nil_user_id() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();

        assert_eq!(
            tree.check_add_node(Uuid::nil(), test_uuid(1), test_uuid(1)),
            Err(TreeError::NilUserId)
        );
        assert_eq!(
            tree.add_node(Uuid::nil(), test_uuid(1), test_uuid(1), 2000),
            Err(TreeError::NilUserId)
        );
        assert_eq!(tree.arena.node_count(), 1);
    }

    #[test]
    fn a_nil_user_id_cannot_take_a_freed_slot() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2000)
            .unwrap();
        tree.remove_node(test_uuid(2)).unwrap();
        assert_eq!(tree.arena.free_list.len(), 1);

        assert_eq!(
            tree.add_node(Uuid::nil(), test_uuid(1), test_uuid(1), 3000),
            Err(TreeError::NilUserId)
        );
        assert_eq!(tree.arena.free_list.len(), 1);
        assert!(!tree.arena.index.contains_key(&Uuid::nil()));
    }

    #[test]
    fn check_add_root_refuses_what_add_root_refuses_and_changes_nothing() {
        let mut tree = UnilevelTree::new();
        assert_eq!(tree.check_add_root(test_uuid(1)), Ok(()));
        assert!(
            !tree.contains(test_uuid(1)),
            "a passing check must not add the root"
        );

        tree.add_root(test_uuid(1), 1000).unwrap();
        assert_eq!(
            tree.check_add_root(test_uuid(2)),
            Err(TreeError::RootAlreadyExists)
        );
    }

    #[test]
    fn check_add_node_refuses_what_add_node_refuses_and_changes_nothing() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();

        assert_eq!(
            tree.check_add_node(test_uuid(2), test_uuid(1), test_uuid(1)),
            Ok(())
        );
        assert!(
            !tree.contains(test_uuid(2)),
            "a passing check must not add the node"
        );
        assert_eq!(
            tree.check_add_node(test_uuid(1), test_uuid(1), test_uuid(1)),
            Err(TreeError::UserAlreadyExists(test_uuid(1)))
        );
        assert_eq!(
            tree.check_add_node(test_uuid(2), test_uuid(99), test_uuid(1)),
            Err(TreeError::UserNotFound(test_uuid(99)))
        );
        assert_eq!(
            tree.check_add_node(test_uuid(2), test_uuid(1), test_uuid(98)),
            Err(TreeError::SponsorNotFound(test_uuid(98)))
        );
    }

    #[test]
    fn check_remove_node_refuses_what_remove_node_refuses_and_changes_nothing() {
        let mut tree = UnilevelTree::new();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), test_uuid(1), 2000)
            .unwrap();
        tree.add_node(test_uuid(3), test_uuid(2), test_uuid(1), 3000)
            .unwrap();

        assert_eq!(tree.check_remove_node(test_uuid(3)), Ok(()));
        assert!(
            tree.contains(test_uuid(3)),
            "a passing check must not remove the node"
        );
        assert_eq!(
            tree.check_remove_node(test_uuid(2)),
            Err(TreeError::HasChildren(test_uuid(2), 1))
        );
        assert_eq!(
            tree.check_remove_node(test_uuid(99)),
            Err(TreeError::UserNotFound(test_uuid(99)))
        );
    }

    fn change_node(n: u8) -> Node {
        Node {
            user_id: test_uuid(n),
            parent: None,
            children: vec![],
            sponsor: None,
            sponsored: vec![],
            depth: 1,
            enrolled_at: n as i64,
        }
    }

    fn change_uni_pair() -> (UnilevelTree, NodeIndex, NodeIndex) {
        let mut tree = UnilevelTree::new();
        let root = tree.add_root(test_uuid(1), 0).unwrap();
        let child = tree
            .add_node(test_uuid(2), test_uuid(1), test_uuid(1), 0)
            .unwrap();
        (tree, root, child)
    }

    #[test]
    fn change_tree_check_slot_refuses_bad_positions() {
        let (tree, root, _) = change_uni_pair();
        assert_eq!(
            ChangeTree::check_slot(&tree, root, Some(0)),
            Err(StepRefusal::PositionNotAllowed {
                parent_id: test_uuid(1),
                position: 0
            })
        );
        assert_eq!(ChangeTree::check_slot(&tree, root, None), Ok(()));
    }

    #[test]
    fn change_tree_attach_then_detach_restores_the_tree() {
        let (mut tree, root, _) = change_uni_pair();
        let before = serde_json::to_value(&tree).unwrap();
        let mut j = Journal::start(ChangeTree::arena(&tree));
        let n = j.alloc(ChangeTree::arena_mut(&mut tree), change_node(9));
        tree.add_slot_entry(&mut j, n);
        tree.attach(&mut j, n, root, None);
        assert_eq!(tree.arena.node(root).children.len(), 2);
        tree.detach_from_parent(&mut j, n);
        tree.remove_slot_entry(&mut j, n);
        j.tombstone(ChangeTree::arena_mut(&mut tree), n);
        j.restore(&mut tree);
        assert_eq!(serde_json::to_value(&tree).unwrap(), before);
    }

    #[test]
    fn change_tree_detach_of_an_existing_child_restores() {
        let (mut tree, _, child) = change_uni_pair();
        let before = serde_json::to_value(&tree).unwrap();
        let mut j = Journal::start(ChangeTree::arena(&tree));
        tree.detach_from_parent(&mut j, child);
        assert_eq!(tree.arena.node(child).parent, None);
        assert_ne!(serde_json::to_value(&tree).unwrap(), before);
        j.restore(&mut tree);
        assert_eq!(serde_json::to_value(&tree).unwrap(), before);
    }

    #[test]
    fn change_tree_position_of_reads_the_slot() {
        let (tree, _, child) = change_uni_pair();
        assert_eq!(tree.position_of(child), None);
    }

    #[test]
    fn change_tree_slot_conflict_is_false() {
        let (tree, root, child) = change_uni_pair();
        assert!(!tree.slot_conflict(root));
        assert!(!tree.slot_conflict(child));
    }
}
