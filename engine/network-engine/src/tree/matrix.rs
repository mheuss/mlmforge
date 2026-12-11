use std::collections::HashMap;

use serde::{Deserialize, Serialize};
use uuid::Uuid;

use super::arena::Arena;
use super::change::StepRefusal;
use super::change::journal::{Journal, SlotEntry};
use super::error::TreeError;
use super::node::{Node, NodeIndex};
use crate::config::matrix::SpilloverDirection;
use crate::snapshot::SnapshotConsistencyError;
use crate::types::TreePosition;

/// Arena-backed matrix tree with fixed-width positional placement.
///
/// Each node has exactly `width` child slots (0..width-1).
/// Depth is unlimited. Width is immutable after construction.
#[derive(Serialize, Deserialize)]
pub struct MatrixTree {
    arena: Arena,
    width: u8,
    #[serde(skip, default = "breadth_first")]
    spillover: SpilloverDirection,
    slots: HashMap<NodeIndex, Vec<Option<NodeIndex>>>,
}

/// The spillover direction a restored tree takes.
fn breadth_first() -> SpilloverDirection {
    SpilloverDirection::BreadthFirst
}

impl MatrixTree {
    pub fn new(width: u8, spillover: SpilloverDirection) -> Result<Self, TreeError> {
        if width < 2 {
            return Err(TreeError::InvalidWidth(width));
        }
        if matches!(spillover, SpilloverDirection::DepthFirst) {
            return Err(TreeError::UnsupportedSpillover);
        }
        Ok(Self {
            arena: Arena::new(),
            width,
            spillover,
            slots: HashMap::new(),
        })
    }

    /// Prove a restored tree's stored values are in range and live, that each
    /// live non-root node is a child in exactly one child slot, and that each
    /// parent's slots match its children.
    pub fn validate_restored(&self) -> Result<(), SnapshotConsistencyError> {
        // A restore does not run the constructor, so the range it enforces has
        // to be re-established here. A width below 2 is not inert: placement
        // still succeeds against it.
        if self.width < 2 {
            return Err(SnapshotConsistencyError::MatrixWidthTooSmall { width: self.width });
        }
        if matches!(self.spillover, SpilloverDirection::DepthFirst) {
            return Err(SnapshotConsistencyError::MatrixSpilloverUnsupported);
        }
        self.arena.validate_restored()?;
        // Keep the lowest-slot fault rather than returning on the first one
        // found: self.slots is a HashMap with a randomized hasher, so
        // returning early makes which entry gets named vary between runs on
        // the same input. Still one pass.
        let mut fault: Option<(usize, SnapshotConsistencyError)> = None;
        for (parent, children) in &self.slots {
            let found = self.arena.check_slot_index(parent.0).err().or_else(|| {
                if children.len() != usize::from(self.width) {
                    return Some(SnapshotConsistencyError::ChildSlotWidthMismatch {
                        slot: parent.0,
                        found: children.len(),
                        width: self.width,
                    });
                }
                children
                    .iter()
                    .flatten()
                    .find_map(|child| self.arena.check_slot_index(child.0).err())
            });
            if let Some(err) = found {
                if fault.as_ref().is_none_or(|(held, _)| parent.0 < *held) {
                    fault = Some((parent.0, err));
                }
            }
        }
        if let Some((_, err)) = fault {
            return Err(err);
        }
        // A live node the map has forgotten panics on the next query rather
        // than returning a wrong answer.
        self.arena.check_every_live_node_has_a_slot(&self.slots)?;
        self.arena
            .check_every_live_node_is_slotted_once(&self.slots)?;
        self.arena.check_children_match_slots(&self.slots)?;
        Ok(())
    }

    /// The fixed number of child slots per node. Immutable after construction.
    pub fn width(&self) -> u8 {
        self.width
    }

    /// The spillover direction this tree was constructed with.
    pub fn spillover(&self) -> SpilloverDirection {
        self.spillover
    }

    /// Refuses a root this tree cannot take. Changes nothing.
    pub fn check_add_root(&self, user_id: Uuid) -> Result<(), TreeError> {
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
        self.slots.insert(idx, vec![None; self.width as usize]);
        Ok(idx)
    }

    /// Internal helper for tests.
    #[cfg(test)]
    pub(crate) fn get_node(&self, user_id: Uuid) -> Result<&Node, TreeError> {
        let idx = self.arena.resolve(user_id)?;
        Ok(self.arena.node(idx))
    }

    /// Rebuilds a node's children Vec from its slot map.
    ///
    /// Children appear in slot order: 0 first, then 1, etc.
    /// Only occupied slots are included.
    fn rebuild_children(&mut self, parent_idx: NodeIndex) {
        let slots = self
            .slots
            .get(&parent_idx)
            .expect("slots entry missing for node -- arena and slots map out of sync");
        let children: Vec<NodeIndex> = slots.iter().flatten().copied().collect();
        self.arena.node_mut(parent_idx).children = children;
    }

    /// Refuses an explicit placement this tree cannot take. Changes nothing.
    pub fn check_add_node_at(
        &self,
        user_id: Uuid,
        sponsor_id: Uuid,
        parent_id: Uuid,
        position: u8,
    ) -> Result<(), TreeError> {
        Arena::check_user_id(user_id)?;
        if self.arena.root.is_none() {
            return Err(TreeError::TreeEmpty);
        }
        if position >= self.width {
            return Err(TreeError::PositionBeyondWidth {
                user_id: parent_id,
                position: position as usize,
                width: self.width as usize,
            });
        }
        if self.arena.index.contains_key(&user_id) {
            return Err(TreeError::UserAlreadyExists(user_id));
        }
        let parent_idx = self.arena.resolve(parent_id)?;
        self.arena.resolve(sponsor_id).map_err(|e| match e {
            TreeError::UserNotFound(id) => TreeError::SponsorNotFound(id),
            other => other,
        })?;
        let parent_slots = self
            .slots
            .get(&parent_idx)
            .expect("slots entry missing for node -- arena and slots map out of sync");
        if parent_slots[position as usize].is_some() {
            return Err(TreeError::PositionOccupied {
                user_id: parent_id,
                position: position as usize,
            });
        }
        Ok(())
    }

    /// Adds a node at an explicit parent and position.
    ///
    /// This is the admin-controlled placement path. The caller
    /// specifies exactly which parent slot receives the new node.
    /// Position must be in 0..width-1, and the slot must be empty.
    pub fn add_node_at(
        &mut self,
        user_id: Uuid,
        sponsor_id: Uuid,
        parent_id: Uuid,
        position: u8,
        enrolled_at: i64,
    ) -> Result<NodeIndex, TreeError> {
        self.check_add_node_at(user_id, sponsor_id, parent_id, position)?;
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
        self.slots.insert(idx, vec![None; self.width as usize]);

        let parent_slots = self
            .slots
            .get_mut(&parent_idx)
            .expect("slots entry missing for node -- arena and slots map out of sync");
        parent_slots[position as usize] = Some(idx);
        self.rebuild_children(parent_idx);

        self.arena.node_mut(sponsor_idx).sponsored.push(idx);
        Ok(idx)
    }

    // --- Custom position methods (slot-based logic) ---

    /// Computes a full position snapshot for a user.
    ///
    /// For matrix trees, position is determined by the parent's slots
    /// map rather than children Vec index. Downline counts are keyed
    /// by slot position (0..width-1).
    pub fn get_position(&self, user_id: Uuid) -> Result<TreePosition, TreeError> {
        let idx = self.arena.resolve(user_id)?;
        let mut pos = self.arena.get_position(idx);

        // For matrix, position is determined by slots, not children Vec index.
        if let Some(parent_idx) = self.arena.node(idx).parent {
            let parent_slots = self
                .slots
                .get(&parent_idx)
                .expect("slots entry missing for node -- arena and slots map out of sync");
            for (slot_pos, slot) in parent_slots.iter().enumerate() {
                if *slot == Some(idx) {
                    pos.position = slot_pos;
                    break;
                }
            }
        }

        // Override downline_counts to use slot positions, not children Vec indices.
        let node_slots = self
            .slots
            .get(&idx)
            .expect("slots entry missing for node -- arena and slots map out of sync");
        pos.downline_counts.clear();
        for (slot_pos, slot) in node_slots.iter().enumerate() {
            let count = match slot {
                Some(child_idx) => self.arena.count_subtree(*child_idx),
                None => 0,
            };
            pos.downline_counts.insert(slot_pos, count);
        }

        Ok(pos)
    }

    /// Returns the subtree under a matrix slot position.
    ///
    /// Results include the child at the given position and all of
    /// its descendants, in BFS order.
    pub fn get_branch(&self, user_id: Uuid, position: usize) -> Result<Vec<&Node>, TreeError> {
        let idx = self.arena.resolve(user_id)?;
        let node_slots = self
            .slots
            .get(&idx)
            .expect("slots entry missing for node -- arena and slots map out of sync");

        if position >= self.width as usize {
            return Err(TreeError::PositionBeyondWidth {
                user_id,
                position,
                width: self.width as usize,
            });
        }

        match node_slots[position] {
            Some(child_idx) => Ok(self.arena.collect_subtree(child_idx)),
            None => Ok(vec![]),
        }
    }

    /// Counts nodes in the subtree under a matrix slot position.
    ///
    /// The count includes the child at the given position and all of
    /// its descendants.
    pub fn count_branch(&self, user_id: Uuid, position: usize) -> Result<usize, TreeError> {
        let idx = self.arena.resolve(user_id)?;
        let node_slots = self
            .slots
            .get(&idx)
            .expect("slots entry missing for node -- arena and slots map out of sync");

        if position >= self.width as usize {
            return Err(TreeError::PositionBeyondWidth {
                user_id,
                position,
                width: self.width as usize,
            });
        }

        match node_slots[position] {
            Some(child_idx) => Ok(1 + self.arena.count_subtree(child_idx)),
            None => Ok(0),
        }
    }

    /// Provides read access to the arena for commission calculators
    /// and other crate-internal consumers.
    #[allow(dead_code)] // Will be used by commission calculators.
    pub(crate) fn arena(&self) -> &Arena {
        &self.arena
    }
}

impl_arena_delegations!(MatrixTree);
impl_tree_navigator!(MatrixTree);

impl std::fmt::Debug for MatrixTree {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        let root_id = self.arena.root.map(|idx| self.arena.node(idx).user_id);
        write!(
            f,
            "MatrixTree {{ nodes: {}, root: {:?}, width: {} }}",
            self.arena.node_count(),
            root_id,
            self.width
        )
    }
}

impl crate::tree::change::ChangeTree for MatrixTree {
    fn arena(&self) -> &Arena {
        &self.arena
    }
    fn arena_mut(&mut self) -> &mut Arena {
        &mut self.arena
    }

    fn check_slot(&self, parent: NodeIndex, position: Option<u8>) -> Result<(), StepRefusal> {
        let parent_id = self.arena.node(parent).user_id;
        let position = position.ok_or(StepRefusal::PositionRequired(parent_id))?;
        if position >= self.width {
            return Err(TreeError::PositionBeyondWidth {
                user_id: parent_id,
                position: position as usize,
                width: self.width as usize,
            }
            .into());
        }
        if self.slots[&parent][position as usize].is_some() {
            return Err(TreeError::PositionOccupied {
                user_id: parent_id,
                position: position as usize,
            }
            .into());
        }
        Ok(())
    }

    fn attach(
        &mut self,
        j: &mut Journal,
        child: NodeIndex,
        parent: NodeIndex,
        position: Option<u8>,
    ) {
        let Some(position) = position else {
            panic!("attach got no position for parent at index {}", parent.0);
        };
        let position = position as usize;
        j.record_slot(parent, self.slot_entry(parent));
        self.slots
            .get_mut(&parent)
            .unwrap_or_else(|| panic!("no slot entry for parent at index {}", parent.0))
            [position] = Some(child);
        j.node_mut(&mut self.arena, parent);
        self.rebuild_children(parent);
        j.node_mut(&mut self.arena, child).parent = Some(parent);
    }

    fn detach_from_parent(&mut self, j: &mut Journal, child: NodeIndex) {
        if let Some(parent) = self.arena.node(child).parent {
            j.record_slot(parent, self.slot_entry(parent));
            let slots = self
                .slots
                .get_mut(&parent)
                .unwrap_or_else(|| panic!("no slot entry for parent at index {}", parent.0));
            for slot in slots.iter_mut() {
                if *slot == Some(child) {
                    *slot = None;
                }
            }
            j.node_mut(&mut self.arena, parent);
            self.rebuild_children(parent);
        }
        j.node_mut(&mut self.arena, child).parent = None;
    }

    fn position_of(&self, child: NodeIndex) -> Option<u8> {
        let parent = self.arena.node(child).parent?;
        self.slots[&parent]
            .iter()
            .position(|s| *s == Some(child))
            .map(|p| p as u8)
    }

    fn slot_entry(&self, idx: NodeIndex) -> Option<SlotEntry> {
        self.slots.get(&idx).map(|s| SlotEntry::Matrix(s.clone()))
    }

    fn put_slot_entry(&mut self, idx: NodeIndex, entry: Option<SlotEntry>) {
        match entry {
            Some(SlotEntry::Matrix(s)) => {
                self.slots.insert(idx, s);
            }
            None => {
                self.slots.remove(&idx);
            }
            Some(SlotEntry::Binary(_)) => unreachable!(
                "matrix tree was handed a binary slot entry for index {}",
                idx.0
            ),
        }
    }

    fn add_slot_entry(&mut self, j: &mut Journal, idx: NodeIndex) {
        j.record_slot(idx, self.slot_entry(idx));
        self.slots.insert(idx, vec![None; self.width as usize]);
    }

    fn remove_slot_entry(&mut self, j: &mut Journal, idx: NodeIndex) {
        j.record_slot(idx, self.slot_entry(idx));
        self.slots.remove(&idx);
    }

    fn slot_conflict(&self, parent: NodeIndex) -> bool {
        let Some(slots) = self.slots.get(&parent) else {
            return true;
        };
        let occupied: Vec<NodeIndex> = slots.iter().flatten().copied().collect();
        let mut unique = occupied.clone();
        unique.sort();
        unique.dedup();
        unique.len() != occupied.len() || occupied != self.arena.node(parent).children
    }

    fn validate(&self) -> Result<(), SnapshotConsistencyError> {
        self.validate_restored()
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::config::matrix::SpilloverDirection;
    use crate::test_support::change_set::ChangeSetBuilder;
    use crate::tree::change::journal::Journal;
    use crate::tree::change::{ChangeSets, ChangeTree, StepRefusal};
    use crate::tree::test_helpers::test_uuid;

    fn matrix_pair() -> (MatrixTree, NodeIndex) {
        let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 0).unwrap();
        tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 0, 0)
            .unwrap();
        let child = tree.arena.resolve(test_uuid(2)).unwrap();
        (tree, child)
    }

    #[test]
    fn validate_restored_rejects_a_live_node_with_no_index_entry() {
        let (mut tree, child) = matrix_pair();
        tree.arena.index.remove(&test_uuid(2));

        assert_eq!(
            tree.validate_restored(),
            Err(SnapshotConsistencyError::NodeNotIndexed {
                slot: child.0,
                user_id: test_uuid(2),
            })
        );
    }

    #[test]
    fn validate_restored_accepts_a_healthy_tree() {
        let (tree, _) = matrix_pair();

        assert_eq!(tree.validate_restored(), Ok(()));
    }

    #[test]
    fn validate_restored_rejects_a_root_that_has_a_sponsor() {
        let (mut tree, _) = matrix_pair();
        let root = tree.arena.root.unwrap();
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
    fn validate_restored_rejects_a_live_node_no_parent_slots() {
        let (mut tree, child) = matrix_pair();
        for children in tree.slots.values_mut() {
            for slot in children.iter_mut() {
                if *slot == Some(child) {
                    *slot = None;
                }
            }
        }

        assert_eq!(
            tree.validate_restored(),
            Err(SnapshotConsistencyError::LiveNodeNotSlotted {
                slot: child.0,
                user_id: test_uuid(2),
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_child_in_two_parent_slots() {
        let (mut tree, child) = matrix_pair();
        tree.add_node_at(test_uuid(3), test_uuid(1), test_uuid(1), 1, 0)
            .unwrap();
        let other_parent = tree.arena.resolve(test_uuid(3)).unwrap();
        tree.slots.get_mut(&other_parent).unwrap()[0] = Some(child);

        assert!(
            matches!(
                tree.validate_restored(),
                Err(SnapshotConsistencyError::ChildSlotRepeated { slot, .. }) if slot == child.0
            ),
            "expected ChildSlotRepeated naming slot {}",
            child.0
        );
    }

    #[test]
    fn validate_restored_rejects_a_child_in_two_slots_of_one_parent() {
        // One parent, two of its own slots.
        let (mut tree, child) = matrix_pair();
        let root = tree.arena.root.expect("matrix_pair sets a root");
        tree.slots.get_mut(&root).unwrap()[1] = Some(child);

        assert_eq!(
            tree.validate_restored(),
            Err(SnapshotConsistencyError::ChildSlottedTwiceUnderOneParent {
                slot: child.0,
                parent: root.0,
            })
        );
    }

    #[test]
    fn validate_restored_rejects_the_root_in_a_child_slot() {
        let (mut tree, child) = matrix_pair();
        let root = tree.arena.root.expect("matrix_pair sets a root");
        tree.slots.get_mut(&child).unwrap()[0] = Some(root);

        assert_eq!(
            tree.validate_restored(),
            Err(SnapshotConsistencyError::RootSlottedAsChild { parent: child.0 })
        );
    }

    #[test]
    fn validate_restored_rejects_a_node_slotted_under_itself() {
        let (mut tree, child) = matrix_pair();
        tree.slots.get_mut(&child).unwrap()[0] = Some(child);

        assert_eq!(
            tree.validate_restored(),
            Err(SnapshotConsistencyError::NodeSlottedUnderItself { slot: child.0 })
        );
    }

    #[test]
    fn validate_restored_accepts_output_placed_by_add_node_at() {
        let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 0).unwrap();
        tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 0, 10)
            .unwrap();
        tree.add_node_at(test_uuid(3), test_uuid(1), test_uuid(1), 1, 20)
            .unwrap();
        tree.add_node_at(test_uuid(4), test_uuid(1), test_uuid(2), 0, 30)
            .unwrap();

        assert_eq!(tree.validate_restored(), Ok(()));
        crate::tree::test_helpers::assert_live_nodes_are_slotted_once(&tree.arena, &tree.slots);
    }

    #[test]
    fn validate_restored_names_the_same_unslotted_node_every_run() {
        // The constructor is inside the loop. One tree repeats its own map
        // order, so looping over a single instance proves nothing.
        for _ in 0..64 {
            let (mut tree, low) = matrix_pair();
            tree.add_node_at(test_uuid(3), test_uuid(1), test_uuid(1), 1, 0)
                .unwrap();
            let high = tree.arena.resolve(test_uuid(3)).unwrap();
            assert!(low.0 < high.0, "the fixture must put the lower slot first");
            for children in tree.slots.values_mut() {
                for slot in children.iter_mut() {
                    if *slot == Some(low) || *slot == Some(high) {
                        *slot = None;
                    }
                }
            }

            assert_eq!(
                tree.validate_restored(),
                Err(SnapshotConsistencyError::LiveNodeNotSlotted {
                    slot: low.0,
                    user_id: test_uuid(2),
                }),
                "the lowest slot should win regardless of hash order"
            );
        }
    }

    #[test]
    fn engine_output_slots_every_live_node_exactly_once() {
        let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 0).unwrap();
        for n in 2..=12u8 {
            tree.add_node_at(
                test_uuid(n),
                test_uuid(1),
                test_uuid(n / 2),
                n % 2,
                n as i64,
            )
            .unwrap();
        }
        // Sponsored by the node this test removes.
        tree.add_node_at(test_uuid(13), test_uuid(12), test_uuid(6), 1, 13)
            .unwrap();
        assert!(
            tree.get_node(test_uuid(12)).unwrap().children.is_empty(),
            "user 12 has children"
        );

        tree.apply_change(
            &ChangeSetBuilder::new()
                .set_sponsor(test_uuid(13), test_uuid(1))
                .detach_leaf(test_uuid(12))
                .build(),
        )
        .unwrap();
        assert!(
            tree.arena.nodes.iter().any(|n| n.user_id == Uuid::nil()),
            "the removal should have left a tombstone to skip"
        );

        // The production entry point, not just the slot walk. Without this
        // the guards are never run against engine output.
        assert_eq!(
            tree.validate_restored(),
            Ok(()),
            "validate_restored refused the tree after the removal"
        );
        crate::tree::test_helpers::assert_live_nodes_are_slotted_once(&tree.arena, &tree.slots);
    }

    #[test]
    fn validate_restored_surfaces_an_arena_fault() {
        // Proves the arena delegation is present.
        let (mut tree, _) = matrix_pair();
        tree.arena.index.insert(test_uuid(3), NodeIndex(99));

        assert_eq!(
            tree.validate_restored(),
            Err(SnapshotConsistencyError::IndexSlotOutOfRange {
                user_id: test_uuid(3),
                slot: 99,
                node_count: 2,
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_child_its_parent_does_not_list() {
        let (mut tree, child) = matrix_pair();
        let root = tree.arena.root.expect("matrix_pair sets a root");
        tree.arena.nodes[root.0].children.clear();

        assert_eq!(
            tree.validate_restored(),
            Err(SnapshotConsistencyError::EdgeNotReciprocated {
                field: "parent",
                slot: child.0,
                target: root.0,
                reverse_field: "children",
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_slot_holding_a_node_children_omits() {
        for _ in 0..64 {
            let (mut tree, child) = matrix_pair();
            let root = tree.arena.root.expect("matrix_pair sets a root");
            tree.add_node_at(test_uuid(3), test_uuid(1), test_uuid(2), 0, 0)
                .unwrap();
            let grandchild = tree.arena.resolve(test_uuid(3)).unwrap();
            tree.slots.get_mut(&child).unwrap()[0] = None;
            tree.slots.get_mut(&root).unwrap()[1] = Some(grandchild);

            assert_eq!(
                tree.validate_restored(),
                Err(SnapshotConsistencyError::ChildrenDisagreeWithSlots {
                    slot: root.0,
                    children: vec![child.0],
                    slotted: vec![child.0, grandchild.0],
                }),
                "the lowest parent slot should win regardless of hash order"
            );
        }
    }

    #[test]
    fn validate_restored_rejects_children_naming_a_node_no_slot_of_the_parent_holds() {
        let (mut tree, child) = matrix_pair();
        let root = tree.arena.root.expect("matrix_pair sets a root");
        tree.add_node_at(test_uuid(3), test_uuid(1), test_uuid(1), 1, 0)
            .unwrap();
        let second = tree.arena.resolve(test_uuid(3)).unwrap();
        tree.slots.get_mut(&root).unwrap()[1] = None;
        tree.slots.get_mut(&child).unwrap()[0] = Some(second);

        assert_eq!(
            tree.validate_restored(),
            Err(SnapshotConsistencyError::ChildrenDisagreeWithSlots {
                slot: root.0,
                children: vec![child.0, second.0],
                slotted: vec![child.0],
            })
        );
    }

    #[test]
    fn validate_restored_rejects_children_out_of_slot_order() {
        let (mut tree, left) = matrix_pair();
        let root = tree.arena.root.expect("matrix_pair sets a root");
        tree.add_node_at(test_uuid(3), test_uuid(1), test_uuid(1), 1, 0)
            .unwrap();
        let right = tree.arena.resolve(test_uuid(3)).unwrap();
        tree.arena.nodes[root.0].children = vec![right, left];

        assert_eq!(
            tree.validate_restored(),
            Err(SnapshotConsistencyError::ChildrenDisagreeWithSlots {
                slot: root.0,
                children: vec![right.0, left.0],
                slotted: vec![left.0, right.0],
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_width_below_two() {
        // The constructor rejects this; a restore does not run it. A width of
        // 1 is a chain, and add_node succeeds on it.
        let (mut tree, _) = matrix_pair();
        tree.width = 1;

        assert_eq!(
            tree.validate_restored(),
            Err(SnapshotConsistencyError::MatrixWidthTooSmall { width: 1 })
        );
    }

    #[test]
    fn validate_restored_rejects_depth_first_spillover() {
        let (mut tree, _) = matrix_pair();
        tree.spillover = SpilloverDirection::DepthFirst;

        assert_eq!(
            tree.validate_restored(),
            Err(SnapshotConsistencyError::MatrixSpilloverUnsupported)
        );
    }

    #[test]
    fn validate_restored_names_the_same_slots_offender_every_run() {
        for _ in 0..64 {
            let (mut tree, _) = matrix_pair();
            tree.slots.insert(NodeIndex(98), vec![None, None]);
            tree.slots.insert(NodeIndex(99), vec![None, None]);

            assert_eq!(
                tree.validate_restored(),
                Err(SnapshotConsistencyError::ChildSlotOutOfRange {
                    slot: 98,
                    node_count: 2,
                }),
                "the lowest slot should win regardless of hash order"
            );
        }
    }

    #[test]
    fn validate_restored_rejects_a_slots_key_past_the_end() {
        // The key is checked before the width, so the vector here is a valid
        // length and only the key is wrong.
        let (mut tree, _) = matrix_pair();
        tree.slots.insert(NodeIndex(99), vec![None, None]);

        assert_eq!(
            tree.validate_restored(),
            Err(SnapshotConsistencyError::ChildSlotOutOfRange {
                slot: 99,
                node_count: 2,
            })
        );
    }

    #[test]
    fn validate_restored_reports_a_bad_key_before_a_bad_width() {
        // One entry carrying both faults. With the checks reversed the error
        // would name a slot the arena does not have, which is a message an
        // operator cannot act on.
        let (mut tree, _) = matrix_pair();
        tree.slots.insert(NodeIndex(99), vec![None]);

        assert_eq!(
            tree.validate_restored(),
            Err(SnapshotConsistencyError::ChildSlotOutOfRange {
                slot: 99,
                node_count: 2,
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_child_value_past_the_end() {
        let (mut tree, _) = matrix_pair();
        let root = tree.arena.resolve(test_uuid(1)).unwrap();
        tree.slots.insert(root, vec![Some(NodeIndex(99)), None]);

        assert_eq!(
            tree.validate_restored(),
            Err(SnapshotConsistencyError::ChildSlotOutOfRange {
                slot: 99,
                node_count: 2,
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_slot_vector_shorter_than_width() {
        // get_branch(position) indexes this vector, so a short one is a
        // second panic path.
        let (mut tree, _) = matrix_pair();
        let root = tree.arena.resolve(test_uuid(1)).unwrap();
        tree.slots.insert(root, vec![None]);

        assert_eq!(
            tree.validate_restored(),
            Err(SnapshotConsistencyError::ChildSlotWidthMismatch {
                slot: root.0,
                found: 1,
                width: 2,
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_slot_vector_longer_than_width() {
        let (mut tree, _) = matrix_pair();
        let root = tree.arena.resolve(test_uuid(1)).unwrap();
        tree.slots.get_mut(&root).unwrap().push(None);

        assert_eq!(
            tree.validate_restored(),
            Err(SnapshotConsistencyError::ChildSlotWidthMismatch {
                slot: root.0,
                found: 3,
                width: 2,
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_live_node_with_no_slots_entry() {
        let (mut tree, child) = matrix_pair();
        tree.slots.remove(&child);

        assert_eq!(
            tree.validate_restored(),
            Err(SnapshotConsistencyError::SlotEntryMissing {
                slot: child.0,
                user_id: test_uuid(2),
            })
        );
    }

    #[test]
    fn new_with_valid_width() {
        let tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst);
        assert!(tree.is_ok());
    }

    #[test]
    fn new_with_width_one_fails() {
        let tree = MatrixTree::new(1, SpilloverDirection::BreadthFirst);
        assert!(matches!(tree, Err(TreeError::InvalidWidth(1))));
    }

    #[test]
    fn new_with_width_zero_fails() {
        let tree = MatrixTree::new(0, SpilloverDirection::BreadthFirst);
        assert!(matches!(tree, Err(TreeError::InvalidWidth(0))));
    }

    #[test]
    fn new_with_width_two_succeeds() {
        let tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst);
        assert!(tree.is_ok());
    }

    #[test]
    fn new_with_depth_first_spillover_fails() {
        let tree = MatrixTree::new(3, SpilloverDirection::DepthFirst);
        assert!(matches!(tree, Err(TreeError::UnsupportedSpillover)));
    }

    #[test]
    fn width_returns_configured_width() {
        let tree = MatrixTree::new(4, SpilloverDirection::BreadthFirst).unwrap();
        assert_eq!(tree.width(), 4);
    }

    #[test]
    fn spillover_returns_configured_direction() {
        let tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        assert_eq!(tree.spillover(), SpilloverDirection::BreadthFirst);
    }

    #[test]
    fn add_root_succeeds() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        let result = tree.add_root(test_uuid(1), 1000);
        assert!(result.is_ok());
    }

    #[test]
    fn add_root_twice_fails() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        let result = tree.add_root(test_uuid(2), 2000);
        assert!(matches!(result, Err(TreeError::RootAlreadyExists)));
    }

    #[test]
    fn add_root_initializes_slots() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        let idx = tree.arena.resolve(test_uuid(1)).unwrap();
        let slots = tree.slots.get(&idx).unwrap();
        assert_eq!(slots.len(), 3);
        assert!(slots.iter().all(|s| s.is_none()));
    }

    #[test]
    fn add_root_depth_is_zero() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        let node = tree.get_node(test_uuid(1)).unwrap();
        assert_eq!(node.depth, 0);
    }

    // --- add_node_at tests ---

    #[test]
    fn add_node_at_explicit_position() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        let result = tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 0, 2000);
        assert!(result.is_ok());
    }

    #[test]
    fn add_node_at_sets_depth() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 0, 2000)
            .unwrap();
        tree.add_node_at(test_uuid(3), test_uuid(1), test_uuid(2), 1, 3000)
            .unwrap();
        let node2 = tree.get_node(test_uuid(2)).unwrap();
        assert_eq!(node2.depth, 1);
        let node3 = tree.get_node(test_uuid(3)).unwrap();
        assert_eq!(node3.depth, 2);
    }

    #[test]
    fn add_node_at_sets_sponsor() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        // Add node2 under root, sponsored by root.
        tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 0, 2000)
            .unwrap();
        // Add node3 under root, but sponsored by node2 (sponsor != parent).
        tree.add_node_at(test_uuid(3), test_uuid(2), test_uuid(1), 1, 3000)
            .unwrap();
        let node3 = tree.get_node(test_uuid(3)).unwrap();
        let sponsor_idx = node3.sponsor.unwrap();
        let sponsor = tree.arena.node(sponsor_idx);
        assert_eq!(sponsor.user_id, test_uuid(2));
    }

    #[test]
    fn add_node_at_position_occupied_fails() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 0, 2000)
            .unwrap();
        let result = tree.add_node_at(test_uuid(3), test_uuid(1), test_uuid(1), 0, 3000);
        assert!(matches!(result, Err(TreeError::PositionOccupied { .. })));
    }

    #[test]
    fn add_node_at_invalid_position_fails() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        let result = tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 3, 2000);
        assert!(matches!(
            result,
            Err(TreeError::PositionBeyondWidth { position: 3, .. })
        ));
    }

    #[test]
    fn add_node_at_duplicate_user_fails() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 0, 2000)
            .unwrap();
        let result = tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 1, 3000);
        assert!(matches!(result, Err(TreeError::UserAlreadyExists(_))));
    }

    #[test]
    fn add_node_at_parent_not_found_fails() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        let result = tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(99), 0, 2000);
        assert!(matches!(result, Err(TreeError::UserNotFound(_))));
    }

    #[test]
    fn add_node_at_sponsor_not_found_fails() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        let result = tree.add_node_at(test_uuid(2), test_uuid(99), test_uuid(1), 0, 2000);
        assert!(matches!(result, Err(TreeError::SponsorNotFound(_))));
    }

    #[test]
    fn add_node_at_on_empty_tree_fails() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        let result = tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 0, 2000);
        assert!(matches!(result, Err(TreeError::TreeEmpty)));
    }

    #[test]
    fn add_node_at_fills_correct_slot() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 2, 2000)
            .unwrap();
        let root_idx = tree.arena.resolve(test_uuid(1)).unwrap();
        let child_idx = tree.arena.resolve(test_uuid(2)).unwrap();
        let slots = tree.slots.get(&root_idx).unwrap();
        assert!(slots[0].is_none());
        assert!(slots[1].is_none());
        assert_eq!(slots[2], Some(child_idx));
    }

    #[test]
    fn add_node_at_all_positions() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 0, 2000)
            .unwrap();
        tree.add_node_at(test_uuid(3), test_uuid(1), test_uuid(1), 1, 3000)
            .unwrap();
        tree.add_node_at(test_uuid(4), test_uuid(1), test_uuid(1), 2, 4000)
            .unwrap();
        let root_idx = tree.arena.resolve(test_uuid(1)).unwrap();
        let slots = tree.slots.get(&root_idx).unwrap();
        assert!(slots.iter().all(|s| s.is_some()));
        let children = tree.arena.node(root_idx).children.len();
        assert_eq!(children, 3);
    }

    // --- TreeNavigator / query tests ---

    #[test]
    fn get_position_root() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        let pos = tree.get_position(test_uuid(1)).unwrap();
        assert_eq!(pos.position, 0);
        assert!(pos.parent_user_id.is_none());
        assert_eq!(pos.depth, 0);
        assert_eq!(pos.child_count, 0);
    }

    #[test]
    fn get_position_reports_correct_slot() {
        // Place node at slot 2 of a 3-wide tree.
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 2, 2000)
            .unwrap();
        let pos = tree.get_position(test_uuid(2)).unwrap();
        assert_eq!(pos.position, 2);
    }

    #[test]
    fn get_position_downline_counts_by_slot() {
        // 3-wide tree: root has 3 children, grandchild under slot 0.
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 0, 2000)
            .unwrap();
        tree.add_node_at(test_uuid(3), test_uuid(1), test_uuid(1), 1, 3000)
            .unwrap();
        tree.add_node_at(test_uuid(4), test_uuid(1), test_uuid(1), 2, 4000)
            .unwrap();
        // Grandchild under node2 (slot 0 of root).
        tree.add_node_at(test_uuid(5), test_uuid(2), test_uuid(2), 0, 5000)
            .unwrap();

        let pos = tree.get_position(test_uuid(1)).unwrap();
        // Slot 0 has node2 which has 1 descendant (node5).
        assert_eq!(pos.downline_counts[&0], 1);
        // Slots 1 and 2 have nodes with no descendants.
        assert_eq!(pos.downline_counts[&1], 0);
        assert_eq!(pos.downline_counts[&2], 0);
    }

    #[test]
    fn get_position_open_slots_on_leaf() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 0, 2000)
            .unwrap();

        // Node 2 is a leaf. All 3 slot downline counts should be 0.
        let pos = tree.get_position(test_uuid(2)).unwrap();
        assert_eq!(pos.downline_counts.len(), 3);
        assert_eq!(pos.downline_counts[&0], 0);
        assert_eq!(pos.downline_counts[&1], 0);
        assert_eq!(pos.downline_counts[&2], 0);
    }

    #[test]
    fn get_branch_returns_subtree() {
        // 3-wide tree: root -> [node2, node3, node4], node2 -> [node5]
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 0, 2000)
            .unwrap();
        tree.add_node_at(test_uuid(3), test_uuid(1), test_uuid(1), 1, 3000)
            .unwrap();
        tree.add_node_at(test_uuid(4), test_uuid(1), test_uuid(1), 2, 4000)
            .unwrap();
        tree.add_node_at(test_uuid(5), test_uuid(2), test_uuid(2), 0, 5000)
            .unwrap();

        let branch = tree.get_branch(test_uuid(1), 0).unwrap();
        let ids: Vec<Uuid> = branch.iter().map(|n| n.user_id).collect();
        assert!(ids.contains(&test_uuid(2)));
        assert!(ids.contains(&test_uuid(5)));
        assert!(!ids.contains(&test_uuid(3)));
        assert!(!ids.contains(&test_uuid(4)));
    }

    #[test]
    fn get_branch_empty_slot_returns_empty() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 0, 2000)
            .unwrap();
        // Slot 1 is empty.
        let branch = tree.get_branch(test_uuid(1), 1).unwrap();
        assert!(branch.is_empty());
    }

    #[test]
    fn get_branch_invalid_position_fails() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        let result = tree.get_branch(test_uuid(1), 3);
        assert!(matches!(
            result,
            Err(TreeError::PositionBeyondWidth { position: 3, .. })
        ));
    }

    #[test]
    fn count_branch_invalid_position_fails() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        assert!(matches!(
            tree.count_branch(test_uuid(1), 3),
            Err(TreeError::PositionBeyondWidth {
                position: 3,
                width: 3,
                ..
            })
        ));
    }

    #[test]
    fn count_branch_matches_get_branch_len() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 0, 2000)
            .unwrap();
        tree.add_node_at(test_uuid(3), test_uuid(2), test_uuid(2), 1, 3000)
            .unwrap();

        let branch = tree.get_branch(test_uuid(1), 0).unwrap();
        let count = tree.count_branch(test_uuid(1), 0).unwrap();
        assert_eq!(count, branch.len());
        assert_eq!(count, 2);
    }

    #[test]
    fn contains_works() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        assert!(tree.contains(test_uuid(1)));
        assert!(!tree.contains(test_uuid(99)));
    }

    #[test]
    fn get_upline_and_downline() {
        // Chain: root -> node2 -> node3
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 0, 2000)
            .unwrap();
        tree.add_node_at(test_uuid(3), test_uuid(2), test_uuid(2), 0, 3000)
            .unwrap();

        let upline = tree.get_upline(test_uuid(3), 0).unwrap();
        assert_eq!(upline.len(), 2);
        assert_eq!(upline[0].user_id, test_uuid(2));
        assert_eq!(upline[1].user_id, test_uuid(1));

        let downline = tree.get_downline(test_uuid(1), 0).unwrap();
        assert_eq!(downline.len(), 2);
        assert_eq!(downline[0].user_id, test_uuid(2));
        assert_eq!(downline[1].user_id, test_uuid(3));
    }

    #[test]
    fn is_descendant_of_works() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 0, 2000)
            .unwrap();
        tree.add_node_at(test_uuid(3), test_uuid(2), test_uuid(2), 0, 3000)
            .unwrap();

        assert!(tree.is_descendant_of(test_uuid(3), test_uuid(1)).unwrap());
        assert!(!tree.is_descendant_of(test_uuid(1), test_uuid(3)).unwrap());
        assert!(!tree.is_descendant_of(test_uuid(1), test_uuid(1)).unwrap());
    }

    #[test]
    fn sponsor_traversals() {
        // root sponsors node2, node2 sponsors node3.
        let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 0, 2000)
            .unwrap();
        tree.add_node_at(test_uuid(3), test_uuid(2), test_uuid(2), 0, 3000)
            .unwrap();

        // get_sponsor
        let sponsor = tree.get_sponsor(test_uuid(3)).unwrap().unwrap();
        assert_eq!(sponsor.user_id, test_uuid(2));

        // get_sponsored
        let sponsored = tree.get_sponsored(test_uuid(1)).unwrap();
        assert_eq!(sponsored.len(), 1);
        assert_eq!(sponsored[0].user_id, test_uuid(2));

        // get_sponsor_upline
        let upline = tree.get_sponsor_upline(test_uuid(3), 0).unwrap();
        assert_eq!(upline.len(), 2);
        assert_eq!(upline[0].user_id, test_uuid(2));
        assert_eq!(upline[1].user_id, test_uuid(1));
    }

    // --- Debug tests ---

    #[test]
    fn debug_shows_node_count_and_width() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 0, 2000)
            .unwrap();

        let debug = format!("{:?}", tree);
        assert!(debug.contains("nodes: 2"));
        assert!(debug.contains("width: 3"));
        assert!(debug.contains("MatrixTree"));
    }

    #[test]
    fn snapshot_round_trip() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 0, 2000)
            .unwrap();
        tree.add_node_at(test_uuid(3), test_uuid(1), test_uuid(1), 1, 3000)
            .unwrap();
        tree.add_node_at(test_uuid(4), test_uuid(1), test_uuid(1), 2, 4000)
            .unwrap();
        // Root sponsors this one, and its parent is test_uuid(2).
        tree.add_node_at(test_uuid(5), test_uuid(1), test_uuid(2), 0, 5000)
            .unwrap();

        let json = serde_json::to_string(&tree).unwrap();
        let restored: MatrixTree = serde_json::from_str(&json).unwrap();

        // Verify all nodes exist in restored tree.
        assert!(restored.contains(test_uuid(1)));
        assert!(restored.contains(test_uuid(2)));
        assert!(restored.contains(test_uuid(3)));
        assert!(restored.contains(test_uuid(4)));
        assert!(restored.contains(test_uuid(5)));

        // Verify structure is preserved.
        let children = restored.get_children(test_uuid(1)).unwrap();
        assert_eq!(children.len(), 3);

        // Verify the placement under test_uuid(2) is preserved.
        let children_of_2 = restored.get_children(test_uuid(2)).unwrap();
        assert_eq!(children_of_2.len(), 1);
        assert_eq!(children_of_2[0].user_id, test_uuid(5));

        // Verify depths are preserved.
        let pos = restored.get_position(test_uuid(5)).unwrap();
        assert_eq!(pos.depth, 2);

        // Verify sponsor links are preserved.
        let sponsor = restored.get_sponsor(test_uuid(5)).unwrap();
        assert_eq!(sponsor.unwrap().user_id, test_uuid(1));
    }

    #[test]
    fn a_snapshot_leaves_out_the_spillover() {
        let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 0, 2000)
            .unwrap();
        tree.add_node_at(test_uuid(3), test_uuid(1), test_uuid(1), 1, 3000)
            .unwrap();

        let json = serde_json::to_value(&tree).unwrap();
        let restored: MatrixTree = serde_json::from_value(json.clone()).unwrap();

        let mut keys: Vec<&String> = json.as_object().unwrap().keys().collect();
        keys.sort();
        assert_eq!(keys, ["arena", "slots", "width"]);
        assert_eq!(restored.validate_restored(), Ok(()));
        assert_eq!(restored.spillover(), SpilloverDirection::BreadthFirst);
        assert!(restored.contains(test_uuid(3)));
    }

    #[test]
    fn check_add_root_and_add_root_refuse_a_nil_user_id() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();

        assert_eq!(tree.check_add_root(Uuid::nil()), Err(TreeError::NilUserId));
        assert_eq!(tree.add_root(Uuid::nil(), 1000), Err(TreeError::NilUserId));
        assert!(tree.arena.root.is_none());
    }

    #[test]
    fn check_add_node_at_and_add_node_at_refuse_a_nil_user_id() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();

        assert_eq!(
            tree.check_add_node_at(Uuid::nil(), test_uuid(1), test_uuid(1), 0),
            Err(TreeError::NilUserId)
        );
        assert_eq!(
            tree.add_node_at(Uuid::nil(), test_uuid(1), test_uuid(1), 0, 2000),
            Err(TreeError::NilUserId)
        );
        assert_eq!(tree.arena.node_count(), 1);
    }

    #[test]
    fn check_add_root_refuses_what_add_root_refuses_and_changes_nothing() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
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
    fn check_add_node_at_refuses_what_add_node_at_refuses_and_changes_nothing() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        assert_eq!(
            tree.check_add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 0),
            Err(TreeError::TreeEmpty)
        );
        assert_eq!(
            tree.check_add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 3),
            Err(TreeError::TreeEmpty),
            "the empty-tree check runs before the width check"
        );
        tree.add_root(test_uuid(1), 1000).unwrap();

        assert_eq!(
            tree.check_add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 2),
            Ok(())
        );
        assert!(
            !tree.contains(test_uuid(2)),
            "a passing check must not add the node"
        );
        assert_eq!(
            tree.check_add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 3),
            Err(TreeError::PositionBeyondWidth {
                user_id: test_uuid(1),
                position: 3,
                width: 3
            })
        );
        assert_eq!(
            tree.check_add_node_at(test_uuid(2), test_uuid(98), test_uuid(1), 0),
            Err(TreeError::SponsorNotFound(test_uuid(98)))
        );
        assert_eq!(
            tree.check_add_node_at(test_uuid(2), test_uuid(1), test_uuid(97), 0),
            Err(TreeError::UserNotFound(test_uuid(97)))
        );

        tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 0, 2000)
            .unwrap();
        assert_eq!(
            tree.check_add_node_at(test_uuid(3), test_uuid(1), test_uuid(1), 0),
            Err(TreeError::PositionOccupied {
                user_id: test_uuid(1),
                position: 0
            })
        );
        assert_eq!(
            tree.check_add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 1),
            Err(TreeError::UserAlreadyExists(test_uuid(2)))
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

    #[test]
    fn change_tree_check_slot_refuses_bad_positions() {
        let (tree, child) = change_matrix_pair();
        let root = tree.arena.node(child).parent.unwrap();
        assert_eq!(
            ChangeTree::check_slot(&tree, root, None),
            Err(StepRefusal::PositionRequired(test_uuid(1)))
        );
        assert!(matches!(
            ChangeTree::check_slot(&tree, root, Some(3)),
            Err(StepRefusal::Tree(TreeError::PositionBeyondWidth {
                width: 3,
                ..
            }))
        ));
        assert!(matches!(
            ChangeTree::check_slot(&tree, root, Some(0)),
            Err(StepRefusal::Tree(TreeError::PositionOccupied {
                position: 0,
                ..
            }))
        ));
        assert_eq!(ChangeTree::check_slot(&tree, root, Some(1)), Ok(()));
    }

    #[test]
    fn change_tree_attach_then_detach_restores_the_tree() {
        let (mut tree, child) = change_matrix_pair();
        let root = tree.arena.node(child).parent.unwrap();
        let before = serde_json::to_value(&tree).unwrap();
        let mut j = Journal::start(ChangeTree::arena(&tree));
        let n = j.alloc(ChangeTree::arena_mut(&mut tree), change_node(9));
        tree.add_slot_entry(&mut j, n);
        tree.attach(&mut j, n, root, Some(1));
        assert_eq!(tree.arena.node(root).children, vec![child, n]);
        tree.detach_from_parent(&mut j, n);
        tree.remove_slot_entry(&mut j, n);
        j.tombstone(ChangeTree::arena_mut(&mut tree), n);
        j.restore(&mut tree);
        assert_eq!(serde_json::to_value(&tree).unwrap(), before);
    }

    #[test]
    fn change_tree_attach_keeps_children_in_slot_order() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        let root = tree.add_root(test_uuid(1), 0).unwrap();
        let mut j = Journal::start(ChangeTree::arena(&tree));
        let a = j.alloc(ChangeTree::arena_mut(&mut tree), change_node(2));
        tree.add_slot_entry(&mut j, a);
        let b = j.alloc(ChangeTree::arena_mut(&mut tree), change_node(3));
        tree.add_slot_entry(&mut j, b);
        tree.attach(&mut j, a, root, Some(1));
        tree.attach(&mut j, b, root, Some(0));
        assert_eq!(tree.arena.node(root).children, vec![b, a]);
        assert_eq!(tree.position_of(a), Some(1));
        assert_eq!(tree.position_of(b), Some(0));
    }

    #[test]
    fn change_tree_detach_of_an_existing_child_restores() {
        let (mut tree, child) = change_matrix_pair();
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
        let (tree, child) = change_matrix_pair();
        let root = tree.arena.node(child).parent.unwrap();
        assert_eq!(tree.position_of(child), Some(0));
        assert_eq!(tree.position_of(root), None);
    }

    #[test]
    fn change_tree_slot_conflict_reads_the_slot_map() {
        let (tree, child) = change_matrix_pair();
        let root = tree.arena.node(child).parent.unwrap();
        assert!(!tree.slot_conflict(root));

        let (mut doubled, child) = change_matrix_pair();
        doubled.slots.get_mut(&root).unwrap()[1] = Some(child);
        doubled.arena.nodes[root.0].children.push(child);
        assert!(doubled.slot_conflict(root));

        let (mut cleared, _) = change_matrix_pair();
        cleared.slots.get_mut(&root).unwrap()[0] = None;
        assert!(cleared.slot_conflict(root));
    }

    fn change_matrix_pair() -> (MatrixTree, NodeIndex) {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 0).unwrap();
        tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 0, 0)
            .unwrap();
        let child = tree.arena.resolve(test_uuid(2)).unwrap();
        (tree, child)
    }

    #[test]
    fn final_checks_refuse_a_corrupted_slot_entry() {
        use crate::tree::change::checks::final_checks;
        use crate::tree::change::steps::{Progress, run_step};
        use crate::tree::change::{ChangeError, FinalCheck, Step};
        let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 0).unwrap();
        let mut j = Journal::start(tree.arena());
        let mut p = Progress::default();
        let step = Step::Place {
            user_id: test_uuid(2),
            parent_id: test_uuid(1),
            position: Some(0),
            sponsor_id: test_uuid(1),
            enrolled_at: 0,
        };
        run_step(&mut tree, &mut j, &mut p, 0, &step).unwrap();
        let child = tree.arena.resolve(test_uuid(2)).unwrap();
        let root = tree.arena.node(child).parent.unwrap();
        tree.slots.get_mut(&root).unwrap()[1] = Some(child);
        assert_eq!(
            final_checks(&tree, &j, &p),
            Err(ChangeError::FinalStateRefused {
                check: FinalCheck::SlotMap,
                users: vec![test_uuid(1)]
            })
        );
    }
}
