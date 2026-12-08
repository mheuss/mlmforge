//! Records each cell's prior value before its first change in a change set.

use std::collections::{HashMap, HashSet};

use uuid::Uuid;

use super::ChangeTree;
use crate::tree::arena::Arena;
use crate::tree::node::{Node, NodeIndex};

/// A slot-map entry, for the tree types that keep one.
#[derive(Debug, Clone, PartialEq)]
pub(crate) enum SlotEntry {
    Binary([Option<NodeIndex>; 2]),
    Matrix(Vec<Option<NodeIndex>>),
}

/// Prior values of every cell a change set touched.
pub(crate) struct Journal {
    nodes_len: usize,
    nodes: HashMap<usize, Node>,
    index: Vec<(Uuid, Option<NodeIndex>)>,
    seen_index: HashSet<Uuid>,
    free_list: Option<Vec<NodeIndex>>,
    root: Option<Option<NodeIndex>>,
    slots: Vec<(NodeIndex, Option<SlotEntry>)>,
    seen_slots: HashSet<NodeIndex>,
}

impl Journal {
    /// Starts a journal for one change set.
    pub(crate) fn start(arena: &Arena) -> Self {
        Journal {
            nodes_len: arena.nodes.len(),
            nodes: HashMap::new(),
            index: Vec::new(),
            seen_index: HashSet::new(),
            free_list: None,
            root: None,
            slots: Vec::new(),
            seen_slots: HashSet::new(),
        }
    }

    fn record_node(&mut self, arena: &Arena, idx: NodeIndex) {
        if idx.0 < self.nodes_len && !self.nodes.contains_key(&idx.0) {
            self.nodes.insert(idx.0, arena.nodes[idx.0].clone());
        }
    }

    fn record_free_list(&mut self, arena: &Arena) {
        if self.free_list.is_none() {
            self.free_list = Some(arena.free_list.clone());
        }
    }

    /// Records a node, then hands it back for writing.
    pub(crate) fn node_mut<'a>(&mut self, arena: &'a mut Arena, idx: NodeIndex) -> &'a mut Node {
        assert!(
            arena.nodes[idx.0].user_id != Uuid::nil(),
            "accessed tombstoned slot at index {}",
            idx.0
        );
        self.record_node(arena, idx);
        &mut arena.nodes[idx.0]
    }

    /// The node's value before this change set, if the journal recorded it.
    pub(crate) fn prior_node(&self, idx: NodeIndex) -> Option<&Node> {
        self.nodes.get(&idx.0)
    }

    /// Every pre-existing node this change set wrote to.
    pub(crate) fn recorded_nodes(&self) -> impl Iterator<Item = NodeIndex> + '_ {
        self.nodes.keys().map(|&i| NodeIndex(i))
    }

    /// Allocates a slot through the arena, recording what it overwrites.
    pub(crate) fn alloc(&mut self, arena: &mut Arena, node: Node) -> NodeIndex {
        self.record_free_list(arena);
        if let Some(&reused) = arena.free_list.last() {
            self.record_node(arena, reused);
        }
        arena.alloc_slot(node)
    }

    /// Tombstones a slot through the arena, recording what it clears.
    pub(crate) fn tombstone(&mut self, arena: &mut Arena, idx: NodeIndex) {
        self.record_node(arena, idx);
        self.record_free_list(arena);
        arena.tombstone(idx);
    }

    /// Sets or clears one index entry.
    pub(crate) fn set_index(&mut self, arena: &mut Arena, user: Uuid, value: Option<NodeIndex>) {
        if self.seen_index.insert(user) {
            self.index.push((user, arena.index.get(&user).copied()));
        }
        match value {
            Some(i) => {
                arena.index.insert(user, i);
            }
            None => {
                arena.index.remove(&user);
            }
        }
    }

    /// Sets the root.
    pub(crate) fn set_root(&mut self, arena: &mut Arena, root: Option<NodeIndex>) {
        if self.root.is_none() {
            self.root = Some(arena.root);
        }
        arena.root = root;
    }

    /// Records a slot entry before the caller changes it.
    pub(crate) fn record_slot(&mut self, idx: NodeIndex, prior: Option<SlotEntry>) {
        if self.seen_slots.insert(idx) {
            self.slots.push((idx, prior));
        }
    }

    /// Puts every recorded cell back.
    pub(crate) fn restore<T: ChangeTree + ?Sized>(self, tree: &mut T) {
        for (idx, prior) in self.slots.into_iter().rev() {
            tree.put_slot_entry(idx, prior);
        }
        let arena = tree.arena_mut();
        arena.nodes.truncate(self.nodes_len);
        for (i, node) in self.nodes {
            arena.nodes[i] = node;
        }
        for (user, prior) in self.index.into_iter().rev() {
            match prior {
                Some(i) => {
                    arena.index.insert(user, i);
                }
                None => {
                    arena.index.remove(&user);
                }
            }
        }
        if let Some(free_list) = self.free_list {
            arena.free_list = free_list;
        }
        if let Some(root) = self.root {
            arena.root = root;
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::snapshot::SnapshotConsistencyError;
    use crate::tree::change::{ChangeTree, StepRefusal};
    use crate::tree::error::TreeError;
    use crate::tree::node::Node;
    use crate::tree::test_helpers::test_uuid;

    #[derive(serde::Serialize)]
    struct Bare {
        arena: Arena,
        #[serde(skip)]
        slots: HashMap<NodeIndex, SlotEntry>,
    }

    impl ChangeTree for Bare {
        fn arena(&self) -> &Arena {
            &self.arena
        }
        fn arena_mut(&mut self) -> &mut Arena {
            &mut self.arena
        }
        fn check_slot(&self, _: NodeIndex, _: Option<u8>) -> Result<(), StepRefusal> {
            Ok(())
        }
        fn attach(&mut self, _: &mut Journal, _: NodeIndex, _: NodeIndex, _: Option<u8>) {}
        fn detach_from_parent(&mut self, _: &mut Journal, _: NodeIndex) {}
        fn position_of(&self, _: NodeIndex) -> Option<u8> {
            None
        }
        fn slot_entry(&self, idx: NodeIndex) -> Option<SlotEntry> {
            self.slots.get(&idx).cloned()
        }
        fn put_slot_entry(&mut self, idx: NodeIndex, entry: Option<SlotEntry>) {
            match entry {
                Some(e) => {
                    self.slots.insert(idx, e);
                }
                None => {
                    self.slots.remove(&idx);
                }
            }
        }
        fn add_slot_entry(&mut self, j: &mut Journal, idx: NodeIndex) {
            j.record_slot(idx, self.slot_entry(idx));
            self.slots.insert(idx, SlotEntry::Binary([None, None]));
        }
        fn remove_slot_entry(&mut self, j: &mut Journal, idx: NodeIndex) {
            j.record_slot(idx, self.slot_entry(idx));
            self.slots.remove(&idx);
        }
        fn check_new_user(&self, _: Uuid) -> Result<(), TreeError> {
            Ok(())
        }
        fn validate(&self) -> Result<(), SnapshotConsistencyError> {
            self.arena.validate_restored()
        }
    }

    fn node(n: u8, parent: Option<NodeIndex>, depth: u32) -> Node {
        Node {
            user_id: test_uuid(n),
            parent,
            children: vec![],
            sponsor: None,
            sponsored: vec![],
            depth,
            enrolled_at: n as i64,
        }
    }

    fn two_live_nodes_and_two_free_slots() -> Bare {
        let mut arena = Arena::new();
        let root = arena.alloc_slot(node(1, None, 0));
        arena.index.insert(test_uuid(1), root);
        arena.root = Some(root);
        for n in [2u8, 3, 4] {
            let i = arena.alloc_slot(node(n, Some(root), 1));
            arena.index.insert(test_uuid(n), i);
            arena.nodes[root.0].children.push(i);
        }
        for n in [3u8, 2] {
            let i = arena.index.remove(&test_uuid(n)).unwrap();
            arena.nodes[root.0].children.retain(|&c| c != i);
            arena.tombstone(i);
        }
        let slots = [root, NodeIndex(3)]
            .into_iter()
            .map(|i| (i, SlotEntry::Binary([None, None])))
            .collect();
        Bare { arena, slots }
    }

    #[test]
    fn restore_undoes_alloc_tombstone_index_root_and_free_list() {
        let mut tree = two_live_nodes_and_two_free_slots();
        let before = serde_json::to_value(&tree).unwrap();
        let mut j = Journal::start(tree.arena());

        let reused_first = j.alloc(tree.arena_mut(), node(9, None, 0));
        let reused_second = j.alloc(tree.arena_mut(), node(10, None, 0));
        let appended = j.alloc(tree.arena_mut(), node(11, None, 0));
        j.set_index(tree.arena_mut(), test_uuid(9), Some(reused_first));
        j.set_index(tree.arena_mut(), test_uuid(4), None);
        let four = NodeIndex(3);
        j.tombstone(tree.arena_mut(), four);
        j.set_root(tree.arena_mut(), None);
        j.node_mut(tree.arena_mut(), NodeIndex(0)).depth = 7;
        assert_eq!(
            [reused_first, reused_second, appended],
            [NodeIndex(1), NodeIndex(2), NodeIndex(4)]
        );

        j.restore(&mut tree);
        assert_eq!(serde_json::to_value(&tree).unwrap(), before);
    }

    #[test]
    fn restore_keeps_the_free_list_order() {
        let mut tree = two_live_nodes_and_two_free_slots();
        let order_before = tree.arena.free_list.clone();
        let mut j = Journal::start(tree.arena());
        j.alloc(tree.arena_mut(), node(9, None, 0));
        j.alloc(tree.arena_mut(), node(10, None, 0));
        j.restore(&mut tree);
        assert_eq!(tree.arena.free_list, order_before);
    }

    #[test]
    fn a_cell_is_recorded_once() {
        let mut tree = two_live_nodes_and_two_free_slots();
        let mut j = Journal::start(tree.arena());
        j.node_mut(tree.arena_mut(), NodeIndex(0)).depth = 5;
        j.node_mut(tree.arena_mut(), NodeIndex(0)).depth = 6;
        assert_eq!(j.prior_node(NodeIndex(0)).unwrap().depth, 0);
        j.restore(&mut tree);
        assert_eq!(tree.arena.nodes[0].depth, 0);
    }

    #[test]
    fn restore_brings_back_a_live_node_whose_slot_was_tombstoned_then_reused() {
        let mut tree = two_live_nodes_and_two_free_slots();
        let before = serde_json::to_value(&tree).unwrap();
        let four = NodeIndex(3);
        let mut j = Journal::start(tree.arena());
        j.set_index(tree.arena_mut(), test_uuid(4), None);
        j.tombstone(tree.arena_mut(), four);
        let mut reused = None;
        for n in [9u8, 10, 11] {
            let i = j.alloc(tree.arena_mut(), node(n, None, 0));
            if i == four {
                reused = Some(i);
            }
        }
        assert_eq!(reused, Some(four));
        j.restore(&mut tree);
        assert_eq!(serde_json::to_value(&tree).unwrap(), before);
    }

    #[test]
    fn restore_puts_slot_entries_back() {
        let mut tree = two_live_nodes_and_two_free_slots();
        let slots_before = tree.slots.clone();
        let mut j = Journal::start(tree.arena());
        let added = j.alloc(tree.arena_mut(), node(9, None, 0));
        tree.add_slot_entry(&mut j, added);
        tree.remove_slot_entry(&mut j, NodeIndex(3));
        tree.add_slot_entry(&mut j, NodeIndex(3));
        tree.slots
            .insert(NodeIndex(0), SlotEntry::Binary([Some(added), None]));
        j.record_slot(NodeIndex(0), slots_before.get(&NodeIndex(0)).cloned());
        assert_ne!(tree.slots, slots_before);
        j.restore(&mut tree);
        assert_eq!(tree.slots, slots_before);
    }

    #[test]
    #[should_panic(expected = "accessed tombstoned slot")]
    fn node_mut_refuses_a_tombstoned_slot() {
        let mut tree = two_live_nodes_and_two_free_slots();
        let mut j = Journal::start(tree.arena());
        j.node_mut(tree.arena_mut(), NodeIndex(1));
    }
}
