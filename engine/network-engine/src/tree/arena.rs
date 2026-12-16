use std::collections::{HashMap, HashSet, VecDeque};

use serde::{Deserialize, Serialize};
use uuid::Uuid;

use super::error::TreeError;
use super::node::{Node, NodeIndex, Responsored};
use crate::snapshot::SnapshotConsistencyError;
use crate::types::TreePosition;

/// Shared arena storage for all tree types.
///
/// Owns the contiguous node Vec, UUID-to-index map, free list, and root.
/// Tree type wrappers (UnilevelTree, BinaryTree) delegate storage and
/// traversal operations to Arena while enforcing their own shape constraints.
#[derive(Serialize, Deserialize)]
pub(crate) struct Arena {
    pub(crate) nodes: Vec<Node>,
    pub(crate) index: HashMap<Uuid, NodeIndex>,
    pub(crate) free_list: Vec<NodeIndex>,
    pub(crate) root: Option<NodeIndex>,
}

#[cfg(test)]
thread_local! {
    static SPONSOR_WALK_VISITS: std::cell::Cell<usize> =
        const { std::cell::Cell::new(0) };
}

impl Arena {
    pub(crate) fn new() -> Self {
        Self {
            nodes: Vec::new(),
            index: HashMap::new(),
            free_list: Vec::new(),
            root: None,
        }
    }

    /// Prove a restored arena is consistent, its free list included, before
    /// any operation runs on it.
    pub(crate) fn validate_restored(&self) -> Result<(), SnapshotConsistencyError> {
        let node_count = self.nodes.len();

        // index -> nodes
        //
        // Keep the lowest-user_id fault rather than returning on the first one
        // found: self.index is a HashMap with a randomized hasher, so returning
        // early makes which offender gets named vary between runs on the same
        // input. Still one pass.
        let mut fault: Option<(Uuid, SnapshotConsistencyError)> = None;
        for (user_id, idx) in &self.index {
            // Liveness before equality. A tombstone's user_id is Uuid::nil(),
            // so an index entry of nil -> tombstoned slot satisfies the
            // equality check and the node pass then skips the tombstone. The
            // entry would survive both passes.
            let found = match self.nodes.get(idx.0) {
                None => Some(SnapshotConsistencyError::IndexSlotOutOfRange {
                    user_id: *user_id,
                    slot: idx.0,
                    node_count,
                }),
                Some(slot) if slot.user_id == Uuid::nil() => {
                    Some(SnapshotConsistencyError::IndexSlotTombstoned {
                        user_id: *user_id,
                        slot: idx.0,
                    })
                }
                Some(slot) if slot.user_id != *user_id => {
                    Some(SnapshotConsistencyError::IndexSlotMismatch {
                        user_id: *user_id,
                        slot: idx.0,
                        found: slot.user_id,
                    })
                }
                Some(_) => None,
            };
            if let Some(err) = found {
                if fault.as_ref().is_none_or(|(held, _)| user_id < held) {
                    fault = Some((*user_id, err));
                }
            }
        }
        if let Some((_, err)) = fault {
            return Err(err);
        }

        // nodes -> index, and every edge on every live node
        for (slot, node) in self.nodes.iter().enumerate() {
            if node.user_id == Uuid::nil() {
                // A tombstone is cleared to nil with empty fields. Hold a
                // restored one to that shape here rather than trusting the
                // liveness checks elsewhere to keep it unreachable.
                let stale = if node.parent.is_some() {
                    Some("parent")
                } else if node.sponsor.is_some() {
                    Some("sponsor")
                } else if !node.children.is_empty() {
                    Some("child")
                } else if !node.sponsored.is_empty() {
                    Some("sponsored node")
                } else {
                    None
                };
                if let Some(field) = stale {
                    return Err(SnapshotConsistencyError::TombstoneNotCleared { slot, field });
                }
                continue;
            }
            if self.index.get(&node.user_id) != Some(&NodeIndex(slot)) {
                return Err(SnapshotConsistencyError::NodeNotIndexed {
                    slot,
                    user_id: node.user_id,
                });
            }
            self.check_edge("parent", slot, node.parent)?;
            self.check_edge("sponsor", slot, node.sponsor)?;
            for child in &node.children {
                self.check_edge("children", slot, Some(*child))?;
            }
            for sponsored in &node.sponsored {
                self.check_edge("sponsored", slot, Some(*sponsored))?;
            }
        }

        // depth
        //
        // Runs after the edge pass, which is what establishes that a parent
        // index is in range and live. A downline walk subtracts a start depth
        // from a node's own, so a child shallower than its parent underflows.
        for (slot, node) in self.nodes.iter().enumerate() {
            if node.user_id == Uuid::nil() {
                continue;
            }
            match node.parent {
                None => {
                    if node.depth != 0 {
                        return Err(SnapshotConsistencyError::NodeDepthNotZero {
                            slot,
                            user_id: node.user_id,
                            depth: node.depth,
                        });
                    }
                }
                Some(parent) => {
                    // checked_add, not +1: slot order can reach a child before
                    // the parent whose own depth this pass would reject, and a
                    // forged parent at u32::MAX would overflow here first.
                    let parent_depth = self.nodes[parent.0].depth;
                    if Some(node.depth) != parent_depth.checked_add(1) {
                        return Err(SnapshotConsistencyError::NodeDepthMismatch {
                            slot,
                            user_id: node.user_id,
                            depth: node.depth,
                            parent_slot: parent.0,
                            parent_depth,
                        });
                    }
                }
            }
        }

        // free_list
        let mut seen = HashSet::new();
        for idx in &self.free_list {
            let slot =
                self.nodes
                    .get(idx.0)
                    .ok_or(SnapshotConsistencyError::FreeSlotOutOfRange {
                        slot: idx.0,
                        node_count,
                    })?;
            if slot.user_id != Uuid::nil() {
                return Err(SnapshotConsistencyError::FreeSlotNotTombstoned {
                    slot: idx.0,
                    found: slot.user_id,
                });
            }
            if !seen.insert(idx.0) {
                return Err(SnapshotConsistencyError::FreeSlotRepeated { slot: idx.0 });
            }
        }
        if let Some((slot, _)) = self
            .nodes
            .iter()
            .enumerate()
            .find(|(slot, node)| node.user_id == Uuid::nil() && !seen.contains(slot))
        {
            return Err(SnapshotConsistencyError::TombstoneNotFree { slot });
        }

        // root
        if let Some(root) = self.root {
            let slot = self
                .nodes
                .get(root.0)
                .ok_or(SnapshotConsistencyError::RootOutOfRange {
                    slot: root.0,
                    node_count,
                })?;
            if slot.user_id == Uuid::nil() {
                return Err(SnapshotConsistencyError::RootTombstoned { slot: root.0 });
            }
            if let Some(sponsor) = slot.sponsor {
                return Err(SnapshotConsistencyError::RootHasSponsor {
                    slot: root.0,
                    user_id: slot.user_id,
                    sponsor: sponsor.0,
                });
            }
        }

        // Must run after the edge pass, which range-checks every target the checks
        // below index by.
        self.check_reciprocal("children", "parent", children_of, parent_of)?;
        self.check_single_root()?;
        self.check_reciprocal("sponsored", "sponsor", sponsored_of, sponsor_of)?;
        self.check_sponsor_chains_end()?;
        self.check_non_roots_sponsored()?;

        Ok(())
    }

    /// Prove a child-slot map entry is in range and names a live slot.
    pub(crate) fn check_slot_index(&self, slot: usize) -> Result<(), SnapshotConsistencyError> {
        let node = self
            .nodes
            .get(slot)
            .ok_or(SnapshotConsistencyError::ChildSlotOutOfRange {
                slot,
                node_count: self.nodes.len(),
            })?;
        if node.user_id == Uuid::nil() {
            return Err(SnapshotConsistencyError::ChildSlotTombstoned { slot });
        }
        Ok(())
    }

    /// Prove every live node has a child-slot entry.
    pub(crate) fn check_every_live_node_has_a_slot<V>(
        &self,
        slots: &HashMap<NodeIndex, V>,
    ) -> Result<(), SnapshotConsistencyError> {
        for (slot, node) in self.nodes.iter().enumerate() {
            // Skipping tombstones is load-bearing: every tree that has had a
            // node removed carries one, and they hold no slot entry.
            if node.user_id == Uuid::nil() {
                continue;
            }
            if !slots.contains_key(&NodeIndex(slot)) {
                return Err(SnapshotConsistencyError::SlotEntryMissing {
                    slot,
                    user_id: node.user_id,
                });
            }
        }
        Ok(())
    }

    /// Prove every live non-root node is a child in exactly one child slot.
    pub(crate) fn check_every_live_node_is_slotted_once<C>(
        &self,
        slots: &HashMap<NodeIndex, C>,
    ) -> Result<(), SnapshotConsistencyError>
    where
        for<'a> &'a C: IntoIterator<Item = &'a Option<NodeIndex>>,
    {
        // Records every parent slot naming each child, duplicates included, so
        // the parents of a repeat come from this walk rather than a re-scan.
        // A re-scan needs an arm for "no parent", which cannot happen and so
        // cannot be tested.
        let mut parents_of: HashMap<NodeIndex, (usize, Vec<usize>)> = HashMap::new();
        // Each fault holds its lowest candidate. `slots` is a HashMap with a
        // randomized hasher, so returning on the first one found would name a
        // different offender between runs on one input.
        let mut root_as_child: Option<usize> = None;
        let mut self_as_child: Option<usize> = None;
        for (parent, children) in slots {
            for child in children.into_iter().flatten() {
                if self.root == Some(*child) && root_as_child.is_none_or(|held| parent.0 < held) {
                    root_as_child = Some(parent.0);
                }
                if *child == *parent && self_as_child.is_none_or(|held| parent.0 < held) {
                    self_as_child = Some(parent.0);
                }
                parents_of
                    .entry(*child)
                    .and_modify(|(_, rest)| rest.push(parent.0))
                    .or_insert((parent.0, Vec::new()));
            }
        }

        if let Some(parent) = root_as_child {
            return Err(SnapshotConsistencyError::RootSlottedAsChild { parent });
        }
        if let Some(slot) = self_as_child {
            return Err(SnapshotConsistencyError::NodeSlottedUnderItself { slot });
        }

        let repeat = parents_of
            .iter()
            .filter(|(_, (_, rest))| !rest.is_empty())
            .map(|(child, _)| *child)
            .min_by_key(|child| child.0);
        if let Some(child) = repeat {
            let (first, rest) = &parents_of[&child];
            let mut distinct: Vec<usize> = std::iter::once(*first)
                .chain(rest.iter().copied())
                .collect();
            distinct.sort_unstable();
            distinct.dedup();
            // Built from `once(first)`, and dedup never empties a non-empty
            // vec, so index 0 holds.
            let first_parent = distinct[0];
            return match distinct.get(1).copied() {
                Some(second_parent) => Err(SnapshotConsistencyError::ChildSlotRepeated {
                    slot: child.0,
                    first_parent,
                    second_parent,
                    parent_count: distinct.len(),
                }),
                None => Err(SnapshotConsistencyError::ChildSlottedTwiceUnderOneParent {
                    slot: child.0,
                    parent: first_parent,
                }),
            };
        }

        // This loop's order decides which miss gets reported, so keep it in
        // slot order rather than reordering or filtering first.
        for (slot, node) in self.nodes.iter().enumerate() {
            if node.user_id == Uuid::nil() || self.root == Some(NodeIndex(slot)) {
                continue;
            }
            if !parents_of.contains_key(&NodeIndex(slot)) {
                return Err(SnapshotConsistencyError::LiveNodeNotSlotted {
                    slot,
                    user_id: node.user_id,
                });
            }
        }
        Ok(())
    }

    /// Prove each parent's occupied child slots, in slot order, equal its children.
    pub(crate) fn check_children_match_slots<C>(
        &self,
        slots: &HashMap<NodeIndex, C>,
    ) -> Result<(), SnapshotConsistencyError>
    where
        for<'a> &'a C: IntoIterator<Item = &'a Option<NodeIndex>>,
    {
        // Lowest parent slot wins: slots is a HashMap with a randomized hasher.
        let mut fault: Option<(usize, SnapshotConsistencyError)> = None;
        for (parent, entry) in slots {
            let slotted: Vec<NodeIndex> = entry.into_iter().flatten().copied().collect();
            let children = &self.nodes[parent.0].children;
            if slotted != *children && fault.as_ref().is_none_or(|(held, _)| parent.0 < *held) {
                fault = Some((
                    parent.0,
                    SnapshotConsistencyError::ChildrenDisagreeWithSlots {
                        slot: parent.0,
                        children: children.iter().map(|c| c.0).collect(),
                        slotted: slotted.iter().map(|c| c.0).collect(),
                    },
                ));
            }
        }
        match fault {
            Some((_, err)) => Err(err),
            None => Ok(()),
        }
    }

    fn check_edge(
        &self,
        field: &'static str,
        slot: usize,
        target: Option<NodeIndex>,
    ) -> Result<(), SnapshotConsistencyError> {
        let Some(target) = target else {
            return Ok(());
        };
        let found = self
            .nodes
            .get(target.0)
            .ok_or(SnapshotConsistencyError::EdgeOutOfRange {
                field,
                slot,
                target: target.0,
                node_count: self.nodes.len(),
            })?;
        if found.user_id == Uuid::nil() {
            return Err(SnapshotConsistencyError::EdgeTombstoned {
                field,
                slot,
                target: target.0,
            });
        }
        Ok(())
    }

    /// Prove every edge listed downward is named back upward exactly once, and the reverse.
    fn check_reciprocal(
        &self,
        down_field: &'static str,
        up_field: &'static str,
        down: fn(&Node) -> &[NodeIndex],
        up: fn(&Node) -> Option<NodeIndex>,
    ) -> Result<(), SnapshotConsistencyError> {
        let mut listed: HashSet<(usize, usize)> = HashSet::new();
        for (slot, node) in self.nodes.iter().enumerate() {
            if node.user_id == Uuid::nil() {
                continue;
            }
            for target in down(node) {
                if !listed.insert((slot, target.0)) {
                    return Err(SnapshotConsistencyError::EdgeRepeated {
                        field: down_field,
                        slot,
                        target: target.0,
                    });
                }
                if up(&self.nodes[target.0]) != Some(NodeIndex(slot)) {
                    return Err(SnapshotConsistencyError::EdgeNotReciprocated {
                        field: down_field,
                        slot,
                        target: target.0,
                        reverse_field: up_field,
                    });
                }
            }
        }
        for (slot, node) in self.nodes.iter().enumerate() {
            if node.user_id == Uuid::nil() {
                continue;
            }
            if let Some(target) = up(node) {
                if !listed.contains(&(target.0, slot)) {
                    return Err(SnapshotConsistencyError::EdgeNotReciprocated {
                        field: up_field,
                        slot,
                        target: target.0,
                        reverse_field: down_field,
                    });
                }
            }
        }
        Ok(())
    }

    /// Prove a populated arena names a root and holds no other parentless node.
    fn check_single_root(&self) -> Result<(), SnapshotConsistencyError> {
        let live_count = self
            .nodes
            .iter()
            .filter(|node| node.user_id != Uuid::nil())
            .count();
        let Some(root) = self.root else {
            if live_count > 0 {
                return Err(SnapshotConsistencyError::RootMissing { live_count });
            }
            return Ok(());
        };
        for (slot, node) in self.nodes.iter().enumerate() {
            if node.user_id == Uuid::nil() || node.parent.is_some() || slot == root.0 {
                continue;
            }
            return Err(SnapshotConsistencyError::ParentlessNodeNotRoot {
                slot,
                user_id: node.user_id,
                root: root.0,
            });
        }
        Ok(())
    }

    /// Prove every live node other than the root names a sponsor.
    fn check_non_roots_sponsored(&self) -> Result<(), SnapshotConsistencyError> {
        let Some(root) = self.root else {
            return Ok(());
        };
        for (slot, node) in self.nodes.iter().enumerate() {
            if node.user_id == Uuid::nil() || node.sponsor.is_some() || slot == root.0 {
                continue;
            }
            return Err(SnapshotConsistencyError::SponsorlessNodeNotRoot {
                slot,
                user_id: node.user_id,
                root: root.0,
            });
        }
        Ok(())
    }

    /// Prove every sponsor chain ends.
    fn check_sponsor_chains_end(&self) -> Result<(), SnapshotConsistencyError> {
        #[derive(Clone, Copy, PartialEq)]
        enum Visit {
            Unseen,
            OnWalk,
            Done,
        }
        let mut visits = vec![Visit::Unseen; self.nodes.len()];
        for (start, node) in self.nodes.iter().enumerate() {
            if node.user_id == Uuid::nil() || visits[start] == Visit::Done {
                continue;
            }
            let mut walk = Vec::new();
            let mut current = Some(NodeIndex(start));
            while let Some(idx) = current {
                match visits[idx.0] {
                    Visit::Done => break,
                    Visit::OnWalk => {
                        return Err(SnapshotConsistencyError::SponsorChainRevisits {
                            start,
                            revisited: idx.0,
                        });
                    }
                    Visit::Unseen => {}
                }
                #[cfg(test)]
                SPONSOR_WALK_VISITS.with(|count| count.set(count.get() + 1));
                visits[idx.0] = Visit::OnWalk;
                walk.push(idx.0);
                current = self.nodes[idx.0].sponsor;
            }
            for slot in walk {
                visits[slot] = Visit::Done;
            }
        }
        Ok(())
    }

    /// Resolves a user ID to a NodeIndex.
    pub(crate) fn resolve(&self, user_id: Uuid) -> Result<NodeIndex, TreeError> {
        self.index
            .get(&user_id)
            .copied()
            .ok_or(TreeError::UserNotFound(user_id))
    }

    /// Direct arena access by index.
    pub(crate) fn node(&self, idx: NodeIndex) -> &Node {
        let n = &self.nodes[idx.0];
        // A debug_assert! here lets a release build return the freed slot's zeroed node.
        assert!(
            n.user_id != uuid::Uuid::nil(),
            "accessed tombstoned slot at index {}",
            idx.0
        );
        n
    }

    /// Mutable arena access by index.
    pub(crate) fn node_mut(&mut self, idx: NodeIndex) -> &mut Node {
        // A debug_assert! here lets a release build return the freed slot's zeroed node.
        assert!(
            self.nodes[idx.0].user_id != uuid::Uuid::nil(),
            "accessed tombstoned slot at index {}",
            idx.0
        );
        &mut self.nodes[idx.0]
    }

    /// Allocates a slot in the arena. Reuses tombstoned slots from the
    /// free list when available. Otherwise appends to the Vec.
    pub(crate) fn alloc_slot(&mut self, node: Node) -> NodeIndex {
        if let Some(free_idx) = self.free_list.pop() {
            self.nodes[free_idx.0] = node;
            free_idx
        } else {
            let idx = NodeIndex(self.nodes.len());
            self.nodes.push(node);
            idx
        }
    }

    /// Refuses the nil UUID, which the arena reserves for freed slots.
    pub(crate) fn check_user_id(user_id: Uuid) -> Result<(), TreeError> {
        if user_id.is_nil() {
            return Err(TreeError::NilUserId);
        }
        Ok(())
    }

    /// Clears a slot and adds it to the free list for reuse.
    pub(crate) fn tombstone(&mut self, idx: NodeIndex) {
        debug_assert!(
            !self.free_list.contains(&idx),
            "double tombstone at index {}",
            idx.0
        );
        self.nodes[idx.0] = Node {
            user_id: Uuid::nil(),
            parent: None,
            children: Vec::new(),
            sponsor: None,
            sponsored: Vec::new(),
            depth: 0,
            enrolled_at: 0,
        };
        self.free_list.push(idx);
    }

    /// Finds the nearest sponsor of `idx` that is not in `removed`.
    fn surviving_sponsor(
        &self,
        idx: NodeIndex,
        removed: &HashSet<NodeIndex>,
    ) -> Result<Option<NodeIndex>, TreeError> {
        let bound = self.nodes.len();
        let mut current = self.nodes[idx.0].sponsor;
        // A chain longer than the slot count has revisited a node.
        for _ in 0..bound {
            let Some(candidate) = current else {
                return Ok(None);
            };
            if !removed.contains(&candidate) {
                return Ok(Some(candidate));
            }
            current = self.nodes[candidate.0].sponsor;
        }
        Err(TreeError::SponsorCycle {
            user_id: self.nodes[idx.0].user_id,
            bound,
        })
    }

    /// The recruits of `idx` that are not themselves in `removed`.
    fn surviving_recruits(&self, idx: NodeIndex, removed: &HashSet<NodeIndex>) -> Vec<NodeIndex> {
        self.nodes[idx.0]
            .sponsored
            .iter()
            .copied()
            .filter(|s| !removed.contains(s))
            .collect()
    }

    /// Reports whether every node in `removed` can give up its recruits.
    ///
    /// Call before any mutation.
    pub(crate) fn check_sponsored_removable(&self, removed: &[NodeIndex]) -> Result<(), TreeError> {
        let removed_set: HashSet<NodeIndex> = removed.iter().copied().collect();
        // The first failing node in the caller's order is the one reported, so
        // the error does not depend on hash order.
        for &idx in removed {
            let survivors = self.surviving_recruits(idx, &removed_set);
            if survivors.is_empty() {
                continue;
            }
            let Some(target) = self.surviving_sponsor(idx, &removed_set)? else {
                return Err(TreeError::SponsorlessWithRecruits {
                    user_id: self.nodes[idx.0].user_id,
                    surviving_sponsored: survivors.len(),
                });
            };
            // A target that is one of the recruits being moved would end up
            // sponsoring itself, and the upward walk would never terminate.
            if survivors.contains(&target) {
                return Err(TreeError::SponsorCycle {
                    user_id: self.nodes[idx.0].user_id,
                    bound: self.nodes.len(),
                });
            }
        }
        Ok(())
    }

    /// Moves the recruits of every node in `removed` onto their nearest
    /// surviving sponsor, and reports who moved.
    pub(crate) fn reparent_sponsored(&mut self, removed: &[NodeIndex]) -> Vec<Responsored> {
        let removed_set: HashSet<NodeIndex> = removed.iter().copied().collect();
        // Plan in the caller's order, so the moves come out in that order
        // rather than hash order.
        let mut planned: HashSet<NodeIndex> = HashSet::new();
        // Resolve every target before moving anything. The apply loop writes
        // the sponsor field this walk reads, so folding the two together
        // would change the answer for later entries.
        let plan: Vec<(NodeIndex, Vec<NodeIndex>, Option<NodeIndex>)> = removed
            .iter()
            .copied()
            // A repeat would move the same recruits twice and push them onto
            // the target's list twice, so it is skipped here, in release too,
            // where a debug_assert would not catch it.
            .filter(|idx| planned.insert(*idx))
            .map(|idx| {
                let survivors = self.surviving_recruits(idx, &removed_set);
                // Skip the sponsor walk when there is nothing to move.
                let target = if survivors.is_empty() {
                    None
                } else {
                    self.surviving_sponsor(idx, &removed_set)
                        .expect("sponsor chain did not terminate")
                };
                (idx, survivors, target)
            })
            .collect();

        let mut moved = Vec::new();
        for (idx, survivors, target) in plan {
            for s in survivors {
                self.nodes[s.0].sponsor = target;
                if let Some(target_idx) = target {
                    self.nodes[target_idx.0].sponsored.push(s);
                    moved.push(Responsored {
                        user_id: self.nodes[s.0].user_id,
                        new_sponsor_id: self.nodes[target_idx.0].user_id,
                    });
                }
            }
            self.nodes[idx.0].sponsored.clear();
        }
        moved
    }

    /// Returns the number of live nodes (total slots minus free slots).
    pub(crate) fn node_count(&self) -> usize {
        self.nodes.len() - self.free_list.len()
    }

    // --- Shared placement traversals ---

    /// Walks upward from a node toward the root, following placement parent links.
    ///
    /// Returns ancestors in order from immediate parent to root.
    /// The starting node is not included in the result.
    ///
    /// Depth 0 means walk all the way to root. Any other value limits
    /// the walk to that many levels up.
    pub(crate) fn walk_upline(&self, start_idx: NodeIndex, depth: u32) -> Vec<&Node> {
        let mut result = Vec::new();
        let mut current = self.nodes[start_idx.0].parent;
        let mut steps = 0u32;

        while let Some(parent_idx) = current {
            if depth > 0 && steps >= depth {
                break;
            }
            result.push(&self.nodes[parent_idx.0]);
            current = self.nodes[parent_idx.0].parent;
            steps += 1;
        }

        result
    }

    /// Walks downward from a node in BFS order, following placement children.
    ///
    /// Returns descendants in breadth-first order. The starting node
    /// is not included in the result.
    ///
    /// Depth 0 means walk all levels. Any other value limits the walk
    /// to that many levels below the starting node.
    pub(crate) fn bfs_downline(&self, start_idx: NodeIndex, depth: u32) -> Vec<&Node> {
        let start_depth = self.nodes[start_idx.0].depth;
        let mut result = Vec::new();
        let mut queue = VecDeque::new();

        for &child_idx in &self.nodes[start_idx.0].children {
            queue.push_back(child_idx);
        }

        while let Some(idx) = queue.pop_front() {
            let node = &self.nodes[idx.0];
            let relative_depth = node.depth - start_depth;

            result.push(node);

            if depth == 0 || relative_depth < depth {
                for &child_idx in &node.children {
                    queue.push_back(child_idx);
                }
            }
        }

        result
    }

    /// Counts descendants without allocating a result Vec.
    pub(crate) fn count_downline(&self, start_idx: NodeIndex, depth: u32) -> usize {
        let start_depth = self.nodes[start_idx.0].depth;
        let mut count = 0;
        let mut queue = VecDeque::new();

        for &child_idx in &self.nodes[start_idx.0].children {
            queue.push_back(child_idx);
        }

        while let Some(idx) = queue.pop_front() {
            let node = &self.nodes[idx.0];
            let relative_depth = node.depth - start_depth;

            count += 1;

            if depth == 0 || relative_depth < depth {
                for &child_idx in &node.children {
                    queue.push_back(child_idx);
                }
            }
        }

        count
    }

    /// Returns all nodes in the subtree under a specific child position.
    ///
    /// Results include the child at the given position and all of
    /// its descendants, in BFS order.
    pub(crate) fn get_branch(
        &self,
        parent_idx: NodeIndex,
        position: usize,
    ) -> Result<Vec<&Node>, TreeError> {
        let node = &self.nodes[parent_idx.0];

        if position >= node.children.len() {
            return Err(TreeError::PositionOutOfRange {
                user_id: node.user_id,
                position,
                child_count: node.children.len(),
            });
        }

        let branch_root = node.children[position];
        let mut result = Vec::new();
        let mut queue = VecDeque::new();
        queue.push_back(branch_root);

        while let Some(current) = queue.pop_front() {
            result.push(&self.nodes[current.0]);
            for &child_idx in &self.nodes[current.0].children {
                queue.push_back(child_idx);
            }
        }

        Ok(result)
    }

    /// Counts nodes in the subtree under a specific child position.
    pub(crate) fn count_branch(
        &self,
        parent_idx: NodeIndex,
        position: usize,
    ) -> Result<usize, TreeError> {
        let node = &self.nodes[parent_idx.0];

        if position >= node.children.len() {
            return Err(TreeError::PositionOutOfRange {
                user_id: node.user_id,
                position,
                child_count: node.children.len(),
            });
        }

        let branch_root = node.children[position];
        let mut count = 0;
        let mut queue = VecDeque::new();
        queue.push_back(branch_root);

        while let Some(current) = queue.pop_front() {
            count += 1;
            for &child_idx in &self.nodes[current.0].children {
                queue.push_back(child_idx);
            }
        }

        Ok(count)
    }

    /// Counts all descendants of a node, not including the node itself.
    ///
    /// Equivalent to `count_downline(idx, 0)` but reads more clearly
    /// when used for branch counting where depth limits don't apply.
    pub(crate) fn count_subtree(&self, start_idx: NodeIndex) -> usize {
        self.count_downline(start_idx, 0)
    }

    /// Collects a node and all its descendants in BFS order.
    ///
    /// Unlike `bfs_downline`, this includes the starting node itself.
    /// Used by slot-based trees (binary, matrix) for branch collection.
    pub(crate) fn collect_subtree(&self, root_idx: NodeIndex) -> Vec<&Node> {
        let mut result = Vec::new();
        let mut queue = VecDeque::new();
        queue.push_back(root_idx);
        while let Some(current) = queue.pop_front() {
            result.push(self.node(current));
            for &child_idx in &self.node(current).children {
                queue.push_back(child_idx);
            }
        }
        result
    }

    /// Checks whether user_idx is a descendant of ancestor_idx.
    pub(crate) fn is_descendant_of(&self, user_idx: NodeIndex, ancestor_idx: NodeIndex) -> bool {
        if user_idx == ancestor_idx {
            return false;
        }

        let mut current_idx = user_idx;
        loop {
            match self.nodes[current_idx.0].parent {
                Some(parent_idx) => {
                    if parent_idx == ancestor_idx {
                        return true;
                    }
                    current_idx = parent_idx;
                }
                None => return false,
            }
        }
    }

    /// Computes a full position snapshot for a user.
    pub(crate) fn get_position(&self, idx: NodeIndex) -> TreePosition {
        let node = &self.nodes[idx.0];

        let parent_user_id = node
            .parent
            .map(|parent_idx| self.nodes[parent_idx.0].user_id);

        let sponsor_user_id = node
            .sponsor
            .map(|sponsor_idx| self.nodes[sponsor_idx.0].user_id);

        let position = if let Some(parent_idx) = node.parent {
            self.nodes[parent_idx.0]
                .children
                .iter()
                .position(|&child_idx| child_idx == idx)
                .expect("node not found in parent's children list — tree is corrupt")
        } else {
            0
        };

        let mut downline_counts = HashMap::new();
        for (child_pos, &child_idx) in node.children.iter().enumerate() {
            let count = self.count_subtree(child_idx);
            downline_counts.insert(child_pos, count);
        }

        TreePosition {
            user_id: node.user_id,
            parent_user_id,
            sponsor_user_id,
            position,
            depth: node.depth,
            child_count: node.children.len(),
            downline_counts,
            enrolled_at: node.enrolled_at,
        }
    }

    // --- Sponsor traversals ---

    /// Returns the sponsor of a node, or None if the node has no sponsor (root).
    pub(crate) fn get_sponsor(&self, idx: NodeIndex) -> Option<&Node> {
        self.nodes[idx.0]
            .sponsor
            .map(|sponsor_idx| &self.nodes[sponsor_idx.0])
    }

    /// Walks upward following sponsor links.
    ///
    /// Returns sponsors in order from immediate sponsor to the root sponsor.
    /// The starting node is not included.
    ///
    /// Depth 0 means walk all the way. Any other value limits the walk.
    pub(crate) fn walk_sponsor_upline(&self, start_idx: NodeIndex, depth: u32) -> Vec<&Node> {
        let mut result = Vec::new();
        let mut current = self.nodes[start_idx.0].sponsor;
        let mut steps = 0u32;

        while let Some(sponsor_idx) = current {
            if depth > 0 && steps >= depth {
                break;
            }
            result.push(&self.nodes[sponsor_idx.0]);
            current = self.nodes[sponsor_idx.0].sponsor;
            steps += 1;
        }

        result
    }

    /// Returns the direct recruits of a node (the sponsored Vec).
    pub(crate) fn get_sponsored(&self, idx: NodeIndex) -> Vec<&Node> {
        self.nodes[idx.0]
            .sponsored
            .iter()
            .map(|&child_idx| &self.nodes[child_idx.0])
            .collect()
    }
}

fn parent_of(node: &Node) -> Option<NodeIndex> {
    node.parent
}

fn children_of(node: &Node) -> &[NodeIndex] {
    &node.children
}

fn sponsor_of(node: &Node) -> Option<NodeIndex> {
    node.sponsor
}

fn sponsored_of(node: &Node) -> &[NodeIndex] {
    &node.sponsored
}

/// Generates shared UUID-accepting query methods that delegate to Arena.
///
/// All tree types share these exact implementations. Methods that vary
/// per tree type (get_position, get_branch, count_branch) are NOT
/// included and must be implemented manually.
macro_rules! impl_arena_delegations {
    ($tree_type:ty) => {
        impl $tree_type {
            /// Returns true if the tree contains a node with this user_id.
            pub fn contains(&self, user_id: Uuid) -> bool {
                self.arena.index.contains_key(&user_id)
            }

            /// Returns every user ID in the tree.
            pub fn user_ids(&self) -> Vec<Uuid> {
                self.arena.index.keys().copied().collect()
            }

            pub fn get_parent(&self, user_id: Uuid) -> Result<Option<&Node>, TreeError> {
                let idx = self.arena.resolve(user_id)?;
                match self.arena.node(idx).parent {
                    Some(parent_idx) => Ok(Some(self.arena.node(parent_idx))),
                    None => Ok(None),
                }
            }

            pub fn get_children(&self, user_id: Uuid) -> Result<Vec<&Node>, TreeError> {
                let idx = self.arena.resolve(user_id)?;
                let children = self
                    .arena
                    .node(idx)
                    .children
                    .iter()
                    .map(|&child_idx| self.arena.node(child_idx))
                    .collect();
                Ok(children)
            }

            /// Walks upward from a node toward the root.
            ///
            /// Returns ancestors in order from immediate parent to root.
            /// The starting node is not included in the result.
            ///
            /// Depth 0 means walk all the way to root. Any other value limits
            /// the walk to that many levels up.
            pub fn get_upline(&self, user_id: Uuid, depth: u32) -> Result<Vec<&Node>, TreeError> {
                let idx = self.arena.resolve(user_id)?;
                Ok(self.arena.walk_upline(idx, depth))
            }

            /// Walks downward from a node, returning descendants in BFS order.
            ///
            /// The starting node is not included in the result.
            ///
            /// Depth 0 means walk all levels. Any other value limits the walk
            /// to that many levels below the starting node.
            pub fn get_downline(&self, user_id: Uuid, depth: u32) -> Result<Vec<&Node>, TreeError> {
                let idx = self.arena.resolve(user_id)?;
                Ok(self.arena.bfs_downline(idx, depth))
            }

            /// Counts descendants without allocating a result Vec.
            ///
            /// Depth 0 means count all descendants. Any other value limits
            /// the count to that many levels below.
            pub fn count_downline(&self, user_id: Uuid, depth: u32) -> Result<usize, TreeError> {
                let idx = self.arena.resolve(user_id)?;
                Ok(self.arena.count_downline(idx, depth))
            }

            /// Checks whether `user_id` is a descendant of `ancestor_id`.
            ///
            /// A node is not considered a descendant of itself.
            pub fn is_descendant_of(
                &self,
                user_id: Uuid,
                ancestor_id: Uuid,
            ) -> Result<bool, TreeError> {
                let ancestor_idx = self.arena.resolve(ancestor_id)?;
                if user_id == ancestor_id {
                    return Ok(false);
                }
                let user_idx = self.arena.resolve(user_id)?;
                Ok(self.arena.is_descendant_of(user_idx, ancestor_idx))
            }

            /// Returns the sponsor of a node, or None if the node has no sponsor (root).
            pub fn get_sponsor(&self, user_id: Uuid) -> Result<Option<&Node>, TreeError> {
                let idx = self.arena.resolve(user_id)?;
                Ok(self.arena.get_sponsor(idx))
            }

            /// Walks upward following sponsor links.
            ///
            /// Returns sponsors in order from immediate sponsor to the root sponsor.
            /// The starting node is not included.
            ///
            /// Depth 0 means walk all the way. Any other value limits the walk.
            pub fn get_sponsor_upline(
                &self,
                user_id: Uuid,
                depth: u32,
            ) -> Result<Vec<&Node>, TreeError> {
                let idx = self.arena.resolve(user_id)?;
                Ok(self.arena.walk_sponsor_upline(idx, depth))
            }

            /// Returns the direct recruits of a node.
            pub fn get_sponsored(&self, user_id: Uuid) -> Result<Vec<&Node>, TreeError> {
                let idx = self.arena.resolve(user_id)?;
                Ok(self.arena.get_sponsored(idx))
            }
        }
    };
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::tree::test_helpers::{test_uuid, test_uuid_u16};

    fn make_node(user_id: Uuid, parent: Option<NodeIndex>, depth: u32) -> Node {
        Node {
            user_id,
            parent,
            children: Vec::new(),
            sponsor: None,
            sponsored: Vec::new(),
            depth,
            enrolled_at: 0,
        }
    }

    #[test]
    fn resolve_existing_user() {
        let mut arena = Arena::new();
        let idx = arena.alloc_slot(make_node(test_uuid(1), None, 0));
        arena.index.insert(test_uuid(1), idx);
        assert_eq!(arena.resolve(test_uuid(1)).unwrap(), idx);
    }

    #[test]
    fn resolve_missing_user_fails() {
        let arena = Arena::new();
        assert!(matches!(
            arena.resolve(test_uuid(99)),
            Err(TreeError::UserNotFound(_))
        ));
    }

    #[test]
    fn alloc_reuses_free_slots() {
        let mut arena = Arena::new();
        let idx = arena.alloc_slot(make_node(test_uuid(1), None, 0));
        arena.tombstone(idx);
        let idx2 = arena.alloc_slot(make_node(test_uuid(2), None, 0));
        assert_eq!(idx, idx2);
        assert_eq!(arena.nodes.len(), 1);
    }

    #[test]
    #[should_panic(expected = "accessed tombstoned slot")]
    fn node_panics_on_a_freed_slot() {
        let mut arena = Arena::new();
        let idx = arena.alloc_slot(make_node(test_uuid(1), None, 0));
        arena.tombstone(idx);
        let _ = arena.node(idx);
    }

    #[test]
    #[should_panic(expected = "accessed tombstoned slot")]
    fn node_mut_panics_on_a_freed_slot() {
        let mut arena = Arena::new();
        let idx = arena.alloc_slot(make_node(test_uuid(1), None, 0));
        arena.tombstone(idx);
        let _ = arena.node_mut(idx);
    }

    #[test]
    fn tombstone_clears_node() {
        let mut arena = Arena::new();
        let idx = arena.alloc_slot(make_node(test_uuid(1), None, 0));
        arena.tombstone(idx);
        assert_eq!(arena.nodes[idx.0].user_id, Uuid::nil());
    }

    #[test]
    fn node_count_excludes_tombstoned() {
        let mut arena = Arena::new();
        let idx1 = arena.alloc_slot(make_node(test_uuid(1), None, 0));
        arena.alloc_slot(make_node(test_uuid(2), Some(idx1), 1));
        assert_eq!(arena.node_count(), 2);
        arena.tombstone(idx1);
        assert_eq!(arena.node_count(), 1);
    }

    #[test]
    fn walk_upline_to_root() {
        let mut arena = Arena::new();
        let root = arena.alloc_slot(make_node(test_uuid(1), None, 0));
        let child = arena.alloc_slot(make_node(test_uuid(2), Some(root), 1));
        let grandchild = arena.alloc_slot(make_node(test_uuid(3), Some(child), 2));
        let upline = arena.walk_upline(grandchild, 0);
        assert_eq!(upline.len(), 2);
        assert_eq!(upline[0].user_id, test_uuid(2));
        assert_eq!(upline[1].user_id, test_uuid(1));
    }

    #[test]
    fn walk_upline_with_depth_limit() {
        let mut arena = Arena::new();
        let root = arena.alloc_slot(make_node(test_uuid(1), None, 0));
        let child = arena.alloc_slot(make_node(test_uuid(2), Some(root), 1));
        let grandchild = arena.alloc_slot(make_node(test_uuid(3), Some(child), 2));
        let upline = arena.walk_upline(grandchild, 1);
        assert_eq!(upline.len(), 1);
        assert_eq!(upline[0].user_id, test_uuid(2));
    }

    #[test]
    fn bfs_downline_returns_all_descendants() {
        let mut arena = Arena::new();
        let root = arena.alloc_slot(make_node(test_uuid(1), None, 0));
        let c1 = arena.alloc_slot(make_node(test_uuid(2), Some(root), 1));
        let c2 = arena.alloc_slot(make_node(test_uuid(3), Some(root), 1));
        arena.alloc_slot(make_node(test_uuid(4), Some(c1), 2));
        arena.node_mut(root).children = vec![c1, c2];
        arena.node_mut(c1).children = vec![NodeIndex(3)];
        let downline = arena.bfs_downline(root, 0);
        assert_eq!(downline.len(), 3);
    }

    #[test]
    fn is_descendant_of_self_returns_false() {
        let mut arena = Arena::new();
        let root = arena.alloc_slot(make_node(test_uuid(1), None, 0));
        assert!(!arena.is_descendant_of(root, root));
    }

    #[test]
    fn sponsor_traversal() {
        let mut arena = Arena::new();
        let root = arena.alloc_slot(make_node(test_uuid(1), None, 0));
        let mut child_node = make_node(test_uuid(2), Some(root), 1);
        child_node.sponsor = Some(root);
        let child = arena.alloc_slot(child_node);
        arena.node_mut(root).sponsored.push(child);

        let sponsor = arena.get_sponsor(child);
        assert_eq!(sponsor.unwrap().user_id, test_uuid(1));

        let sponsored = arena.get_sponsored(root);
        assert_eq!(sponsored.len(), 1);
        assert_eq!(sponsored[0].user_id, test_uuid(2));

        let upline = arena.walk_sponsor_upline(child, 0);
        assert_eq!(upline.len(), 1);
        assert_eq!(upline[0].user_id, test_uuid(1));
    }

    fn live_arena() -> Arena {
        let mut arena = Arena::new();
        let root = arena.alloc_slot(Node {
            user_id: test_uuid(1),
            parent: None,
            children: vec![],
            sponsor: None,
            sponsored: vec![],
            depth: 0,
            enrolled_at: 0,
        });
        arena.index.insert(test_uuid(1), root);
        arena.root = Some(root);
        arena
    }

    #[test]
    fn validate_restored_accepts_a_consistent_arena() {
        assert!(live_arena().validate_restored().is_ok());
    }

    #[test]
    fn validate_restored_rejects_an_index_slot_past_the_end() {
        let mut arena = live_arena();
        arena.index.insert(test_uuid(2), NodeIndex(99));

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::IndexSlotOutOfRange {
                user_id: test_uuid(2),
                slot: 99,
                node_count: 1,
            })
        );
    }

    #[test]
    fn validate_restored_rejects_an_index_slot_holding_someone_else() {
        let mut arena = live_arena();
        arena.index.insert(test_uuid(2), NodeIndex(0));

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::IndexSlotMismatch {
                user_id: test_uuid(2),
                slot: 0,
                found: test_uuid(1),
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_live_node_with_no_index_entry() {
        let mut arena = live_arena();
        arena.index.clear();

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::NodeNotIndexed {
                slot: 0,
                user_id: test_uuid(1),
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_parent_edge_past_the_end() {
        let mut arena = live_arena();
        arena.nodes[0].parent = Some(NodeIndex(99));

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::EdgeOutOfRange {
                field: "parent",
                slot: 0,
                target: 99,
                node_count: 1,
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_child_edge_naming_a_tombstone() {
        let mut arena = live_arena();
        let dead = arena.alloc_slot(Node {
            user_id: test_uuid(2),
            parent: None,
            children: vec![],
            sponsor: None,
            sponsored: vec![],
            depth: 1,
            enrolled_at: 0,
        });
        arena.tombstone(dead);
        arena.nodes[0].children = vec![dead];

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::EdgeTombstoned {
                field: "children",
                slot: 0,
                target: dead.0,
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_nil_index_entry_on_a_tombstone() {
        // Both ids are Uuid::nil(), so an equality-only check passes and the
        // node pass skips tombstones. Liveness has to be tested first.
        let mut arena = live_arena();
        let dead = arena.alloc_slot(Node {
            user_id: test_uuid(2),
            parent: None,
            children: vec![],
            sponsor: None,
            sponsored: vec![],
            depth: 1,
            enrolled_at: 0,
        });
        arena.tombstone(dead);
        arena.index.insert(Uuid::nil(), dead);

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::IndexSlotTombstoned {
                user_id: Uuid::nil(),
                slot: dead.0,
            })
        );
    }

    #[test]
    fn validate_restored_checks_every_edge_field() {
        // The implementation checks parent, sponsor, children and sponsored.
        // Assert all four rather than two, so a copy-paste omission fails here
        // rather than in a restored snapshot.
        for field in ["parent", "sponsor", "children", "sponsored"] {
            let mut arena = live_arena();
            match field {
                "parent" => arena.nodes[0].parent = Some(NodeIndex(99)),
                "sponsor" => arena.nodes[0].sponsor = Some(NodeIndex(99)),
                "children" => arena.nodes[0].children = vec![NodeIndex(99)],
                _ => arena.nodes[0].sponsored = vec![NodeIndex(99)],
            }
            assert_eq!(
                arena.validate_restored(),
                Err(SnapshotConsistencyError::EdgeOutOfRange {
                    field,
                    slot: 0,
                    target: 99,
                    node_count: 1,
                }),
                "{field} was not checked"
            );
        }
    }

    #[test]
    fn validate_restored_rejects_a_tombstone_that_kept_any_edge() {
        // The implementation checks parent, sponsor, children and sponsored in
        // one if/else-if chain. Assert all four, so deleting an arm fails here
        // rather than in a restored snapshot. This also pins the four field
        // strings, which the operator reads back in the message.
        for (field, expected) in [
            ("parent", "parent"),
            ("sponsor", "sponsor"),
            ("children", "child"),
            ("sponsored", "sponsored node"),
        ] {
            let mut arena = live_arena();
            let dead = arena.alloc_slot(make_node(test_uuid(2), None, 1));
            arena.tombstone(dead);
            match field {
                "parent" => arena.nodes[dead.0].parent = Some(NodeIndex(0)),
                "sponsor" => arena.nodes[dead.0].sponsor = Some(NodeIndex(0)),
                "children" => arena.nodes[dead.0].children = vec![NodeIndex(0)],
                _ => arena.nodes[dead.0].sponsored = vec![NodeIndex(0)],
            }

            assert_eq!(
                arena.validate_restored(),
                Err(SnapshotConsistencyError::TombstoneNotCleared {
                    slot: dead.0,
                    field: expected,
                }),
                "a tombstone keeping {field} was not rejected"
            );
        }
    }

    #[test]
    fn validate_restored_names_the_same_offender_every_run() {
        // The index is a HashMap with a randomized hasher, so a per-run
        // iteration order would make a two-fault arena report either one. A
        // rejection an operator cannot reproduce is worse than a slower check.
        // Fresh arena each iteration, so each gets its own hasher seed.
        for _ in 0..64 {
            let mut arena = live_arena();
            arena.index.insert(test_uuid(3), NodeIndex(98));
            arena.index.insert(test_uuid(2), NodeIndex(99));

            assert_eq!(
                arena.validate_restored(),
                Err(SnapshotConsistencyError::IndexSlotOutOfRange {
                    user_id: test_uuid(2),
                    slot: 99,
                    node_count: 1,
                }),
                "the lowest user_id should win regardless of hash order"
            );
        }
    }

    #[test]
    fn validate_restored_rejects_a_free_slot_past_the_end() {
        let mut arena = live_arena();
        arena.free_list.push(NodeIndex(99));

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::FreeSlotOutOfRange {
                slot: 99,
                node_count: 1,
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_root_sponsored_by_its_own_child() {
        let mut arena = arena_with_a_child(1);
        assert_eq!(arena.nodes[1].sponsor, None);
        arena.nodes[0].sponsor = Some(NodeIndex(1));
        arena.nodes[1].sponsored = vec![NodeIndex(0)];

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::RootHasSponsor {
                slot: 0,
                user_id: test_uuid(1),
                sponsor: 1,
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_root_that_sponsors_itself() {
        let mut arena = live_arena();
        arena.nodes[0].sponsor = Some(NodeIndex(0));
        arena.nodes[0].sponsored = vec![NodeIndex(0)];

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::RootHasSponsor {
                slot: 0,
                user_id: test_uuid(1),
                sponsor: 0,
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_non_root_with_no_sponsor() {
        let arena = arena_with_a_child(1);
        assert_eq!(arena.nodes[1].sponsor, None);

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::SponsorlessNodeNotRoot {
                slot: 1,
                user_id: test_uuid(2),
                root: 0,
            })
        );
    }

    #[test]
    fn validate_restored_names_the_lowest_sponsorless_slot() {
        let mut arena = arena_with_a_child(1);
        let second = arena.alloc_slot(make_node(test_uuid(3), Some(NodeIndex(0)), 1));
        arena.index.insert(test_uuid(3), second);
        arena.nodes[0].children.push(second);

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::SponsorlessNodeNotRoot {
                slot: 1,
                user_id: test_uuid(2),
                root: 0,
            })
        );
    }

    #[test]
    fn validate_restored_reports_a_parentless_node_before_a_sponsorless_one() {
        let mut arena = live_arena();
        let loose = arena.alloc_slot(make_node(test_uuid(2), None, 0));
        arena.index.insert(test_uuid(2), loose);

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::ParentlessNodeNotRoot {
                slot: 1,
                user_id: test_uuid(2),
                root: 0,
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_root_naming_a_tombstone() {
        // In range and dead, rather than out of range.
        let mut arena = live_arena();
        let dead = arena.alloc_slot(make_node(test_uuid(2), None, 1));
        arena.tombstone(dead);
        arena.root = Some(dead);

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::RootTombstoned { slot: dead.0 })
        );
    }

    #[test]
    fn validate_restored_rejects_a_free_slot_that_is_not_a_tombstone() {
        let mut arena = live_arena();
        arena.free_list.push(NodeIndex(0));

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::FreeSlotNotTombstoned {
                slot: 0,
                found: test_uuid(1),
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_repeated_free_slot() {
        // alloc_slot pops from free_list, so a repeat hands one slot to two
        // nodes and the second silently overwrites the first.
        let mut arena = live_arena();
        let dead = arena.alloc_slot(Node {
            user_id: test_uuid(2),
            parent: None,
            children: vec![],
            sponsor: None,
            sponsored: vec![],
            depth: 1,
            enrolled_at: 0,
        });
        arena.tombstone(dead);
        arena.free_list.push(dead);

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::FreeSlotRepeated { slot: dead.0 })
        );
    }

    fn arena_with_two_tombstones() -> (Arena, NodeIndex, NodeIndex) {
        let mut arena = live_arena();
        let mut dead = [NodeIndex(0); 2];
        for (n, slot) in dead.iter_mut().enumerate() {
            *slot = arena.alloc_slot(Node {
                user_id: test_uuid(10 + n as u8),
                parent: None,
                children: vec![],
                sponsor: None,
                sponsored: vec![],
                depth: 1,
                enrolled_at: 0,
            });
        }
        for slot in dead {
            arena.tombstone(slot);
        }
        (arena, dead[0], dead[1])
    }

    #[test]
    fn validate_restored_accepts_a_free_list_naming_every_tombstone() {
        let (arena, _, _) = arena_with_two_tombstones();

        assert_eq!(arena.validate_restored(), Ok(()));
    }

    #[test]
    fn validate_restored_rejects_a_tombstone_the_free_list_leaves_out() {
        let (mut arena, first, second) = arena_with_two_tombstones();
        arena.free_list.retain(|idx| *idx != second);
        assert!(arena.free_list.contains(&first));

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::TombstoneNotFree { slot: second.0 })
        );
    }

    #[test]
    fn validate_restored_reports_a_missing_tombstone_before_a_tombstoned_root() {
        let mut arena = live_arena();
        let dead = arena.alloc_slot(make_node(test_uuid(2), None, 1));
        arena.tombstone(dead);
        arena.root = Some(dead);
        arena.free_list.clear();

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::TombstoneNotFree { slot: dead.0 })
        );
    }

    #[test]
    fn validate_restored_names_the_lowest_tombstone_the_free_list_leaves_out() {
        let (mut arena, first, second) = arena_with_two_tombstones();
        assert!(first.0 < second.0);
        arena.free_list.clear();

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::TombstoneNotFree { slot: first.0 })
        );
    }

    #[test]
    fn validate_restored_reports_a_bad_free_slot_before_a_missing_tombstone() {
        let (mut arena, _, _) = arena_with_two_tombstones();
        arena.free_list.clear();
        arena.free_list.push(NodeIndex(99));

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::FreeSlotOutOfRange {
                slot: 99,
                node_count: arena.nodes.len(),
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_root_past_the_end() {
        let mut arena = live_arena();
        arena.root = Some(NodeIndex(99));

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::RootOutOfRange {
                slot: 99,
                node_count: 1,
            })
        );
    }

    #[test]
    fn validate_restored_accepts_an_empty_arena() {
        assert!(Arena::new().validate_restored().is_ok());
    }

    fn arena_with_a_child(child_depth: u32) -> Arena {
        let mut arena = live_arena();
        let root = arena.root.expect("live_arena sets a root");
        let child = arena.alloc_slot(make_node(test_uuid(2), Some(root), child_depth));
        arena.index.insert(test_uuid(2), child);
        arena.nodes[root.0].children.push(child);
        arena
    }

    /// Gives the child from `arena_with_a_child` the root as its sponsor.
    fn sponsor_the_child(mut arena: Arena) -> Arena {
        arena.nodes[1].sponsor = Some(NodeIndex(0));
        arena.nodes[0].sponsored.push(NodeIndex(1));
        arena
    }

    #[test]
    fn validate_restored_accepts_a_child_one_below_its_parent() {
        assert!(
            sponsor_the_child(arena_with_a_child(1))
                .validate_restored()
                .is_ok()
        );
    }

    #[test]
    fn validate_restored_rejects_a_child_shallower_than_its_parent() {
        // The subtraction in a downline walk underflows on this shape.
        let mut arena = arena_with_a_child(1);
        let mid = NodeIndex(1);
        let leaf = arena.alloc_slot(make_node(test_uuid(3), Some(mid), 0));
        arena.index.insert(test_uuid(3), leaf);
        arena.nodes[mid.0].children.push(leaf);

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::NodeDepthMismatch {
                slot: 2,
                user_id: test_uuid(3),
                depth: 0,
                parent_slot: 1,
                parent_depth: 1,
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_child_deeper_than_one_below_its_parent() {
        assert_eq!(
            arena_with_a_child(2).validate_restored(),
            Err(SnapshotConsistencyError::NodeDepthMismatch {
                slot: 1,
                user_id: test_uuid(2),
                depth: 2,
                parent_slot: 0,
                parent_depth: 0,
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_parentless_node_below_the_surface() {
        // Adding a child to this one overflows depth + 1.
        let mut arena = live_arena();
        arena.nodes[0].depth = u32::MAX;

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::NodeDepthNotZero {
                slot: 0,
                user_id: test_uuid(1),
                depth: u32::MAX,
            })
        );
    }

    #[test]
    fn validate_restored_names_the_same_depth_offender_every_run() {
        let mut arena = arena_with_a_child(1);
        let root = arena.root.expect("live_arena sets a root");
        let second = arena.alloc_slot(make_node(test_uuid(3), Some(root), 9));
        arena.index.insert(test_uuid(3), second);
        arena.nodes[root.0].children.push(second);
        arena.nodes[1].depth = 9;

        for _ in 0..8 {
            assert_eq!(
                arena.validate_restored(),
                Err(SnapshotConsistencyError::NodeDepthMismatch {
                    slot: 1,
                    user_id: test_uuid(2),
                    depth: 9,
                    parent_slot: 0,
                    parent_depth: 0,
                })
            );
        }
    }

    #[test]
    fn validate_restored_ignores_the_depth_on_a_tombstone() {
        let mut arena = sponsor_the_child(arena_with_a_child(1));
        let dead = arena.alloc_slot(make_node(test_uuid(4), None, 42));
        arena.tombstone(dead);

        assert!(arena.validate_restored().is_ok());
    }

    #[test]
    fn validate_restored_rejects_a_parent_edge_the_parent_does_not_list() {
        let mut arena = arena_with_a_child(1);
        arena.nodes[0].children.clear();

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::EdgeNotReciprocated {
                field: "parent",
                slot: 1,
                target: 0,
                reverse_field: "children",
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_child_edge_the_child_does_not_name() {
        let mut arena = arena_with_a_child(1);
        let leaf = arena.alloc_slot(make_node(test_uuid(3), Some(NodeIndex(1)), 2));
        arena.index.insert(test_uuid(3), leaf);
        arena.nodes[1].children.push(leaf);
        arena.nodes[0].children.push(leaf);

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::EdgeNotReciprocated {
                field: "children",
                slot: 0,
                target: 2,
                reverse_field: "parent",
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_child_listed_twice() {
        let mut arena = arena_with_a_child(1);
        arena.nodes[0].children.push(NodeIndex(1));

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::EdgeRepeated {
                field: "children",
                slot: 0,
                target: 1,
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_populated_arena_with_no_root() {
        let mut arena = arena_with_a_child(1);
        arena.root = None;

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::RootMissing { live_count: 2 })
        );
    }

    #[test]
    fn validate_restored_rejects_a_parentless_node_that_is_not_the_root() {
        let mut arena = live_arena();
        let stray = arena.alloc_slot(make_node(test_uuid(2), None, 0));
        arena.index.insert(test_uuid(2), stray);

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::ParentlessNodeNotRoot {
                slot: 1,
                user_id: test_uuid(2),
                root: 0,
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_root_that_has_a_parent() {
        let mut arena = live_arena();
        let top = arena.alloc_slot(make_node(test_uuid(2), None, 0));
        arena.index.insert(test_uuid(2), top);
        arena.nodes[top.0].children.push(NodeIndex(0));
        arena.nodes[0].parent = Some(top);
        arena.nodes[0].depth = 1;

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::ParentlessNodeNotRoot {
                slot: 1,
                user_id: test_uuid(2),
                root: 0,
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_root_whose_parent_is_its_own_child() {
        let mut arena = arena_with_a_child(1);
        let child = NodeIndex(1);
        arena.nodes[0].parent = Some(child);
        arena.nodes[child.0].children.push(NodeIndex(0));

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::NodeDepthMismatch {
                slot: 0,
                user_id: test_uuid(1),
                depth: 0,
                parent_slot: 1,
                parent_depth: 1,
            })
        );
    }

    #[test]
    fn validate_restored_accepts_an_arena_of_tombstones_with_no_root() {
        let mut arena = live_arena();
        arena.index.clear();
        arena.root = None;
        arena.tombstone(NodeIndex(0));

        assert!(arena.validate_restored().is_ok());
    }

    #[test]
    fn validate_restored_rejects_a_parent_cycle_by_depth() {
        let mut arena = live_arena();
        let a = arena.alloc_slot(make_node(test_uuid(2), Some(NodeIndex(2)), 1));
        let b = arena.alloc_slot(make_node(test_uuid(3), Some(NodeIndex(1)), 1));
        arena.index.insert(test_uuid(2), a);
        arena.index.insert(test_uuid(3), b);
        arena.nodes[a.0].children.push(b);
        arena.nodes[b.0].children.push(a);

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::NodeDepthMismatch {
                slot: 1,
                user_id: test_uuid(2),
                depth: 1,
                parent_slot: 2,
                parent_depth: 1,
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_children_cycle() {
        let mut arena = arena_with_a_child(1);
        arena.nodes[1].children.push(NodeIndex(0));

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::EdgeNotReciprocated {
                field: "children",
                slot: 1,
                target: 0,
                reverse_field: "parent",
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_sponsor_edge_the_sponsor_does_not_list() {
        let mut arena = arena_with_a_child(1);
        arena.nodes[1].sponsor = Some(NodeIndex(0));

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::EdgeNotReciprocated {
                field: "sponsor",
                slot: 1,
                target: 0,
                reverse_field: "sponsored",
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_sponsored_edge_the_recruit_does_not_name() {
        let mut arena = arena_with_a_child(1);
        arena.nodes[0].sponsored.push(NodeIndex(1));

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::EdgeNotReciprocated {
                field: "sponsored",
                slot: 0,
                target: 1,
                reverse_field: "sponsor",
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_recruit_listed_twice() {
        let mut arena = arena_with_a_child(1);
        arena.nodes[1].sponsor = Some(NodeIndex(0));
        arena.nodes[0].sponsored = vec![NodeIndex(1), NodeIndex(1)];

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::EdgeRepeated {
                field: "sponsored",
                slot: 0,
                target: 1,
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_sponsor_cycle() {
        let mut arena = arena_with_a_child(1);
        let leaf = arena.alloc_slot(make_node(test_uuid(3), Some(NodeIndex(1)), 2));
        arena.index.insert(test_uuid(3), leaf);
        arena.nodes[1].children.push(leaf);
        arena.nodes[1].sponsor = Some(leaf);
        arena.nodes[1].sponsored = vec![leaf];
        arena.nodes[leaf.0].sponsor = Some(NodeIndex(1));
        arena.nodes[leaf.0].sponsored = vec![NodeIndex(1)];

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::SponsorChainRevisits {
                start: 1,
                revisited: 1,
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_node_that_sponsors_itself() {
        let mut arena = arena_with_a_child(1);
        arena.nodes[1].sponsor = Some(NodeIndex(1));
        arena.nodes[1].sponsored = vec![NodeIndex(1)];

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::SponsorChainRevisits {
                start: 1,
                revisited: 1,
            })
        );
    }

    #[test]
    fn validate_restored_names_where_a_chain_enters_a_sponsor_cycle() {
        let mut arena = arena_with_a_child(1);
        let a = arena.alloc_slot(make_node(test_uuid(3), Some(NodeIndex(0)), 1));
        let b = arena.alloc_slot(make_node(test_uuid(4), Some(NodeIndex(0)), 1));
        arena.index.insert(test_uuid(3), a);
        arena.index.insert(test_uuid(4), b);
        arena.nodes[0].children.extend([a, b]);
        arena.nodes[1].sponsor = Some(a);
        arena.nodes[a.0].sponsor = Some(b);
        arena.nodes[b.0].sponsor = Some(a);
        arena.nodes[a.0].sponsored = vec![NodeIndex(1), b];
        arena.nodes[b.0].sponsored = vec![a];

        assert_eq!(
            arena.validate_restored(),
            Err(SnapshotConsistencyError::SponsorChainRevisits {
                start: 1,
                revisited: 2,
            })
        );
    }

    #[test]
    fn validate_restored_accepts_sponsor_chains_that_meet() {
        let mut arena = arena_with_a_child(1);
        let second = arena.alloc_slot(make_node(test_uuid(3), Some(NodeIndex(0)), 1));
        arena.index.insert(test_uuid(3), second);
        arena.nodes[0].children.push(second);
        arena.nodes[1].sponsor = Some(NodeIndex(0));
        arena.nodes[second.0].sponsor = Some(NodeIndex(0));
        arena.nodes[0].sponsored = vec![NodeIndex(1), second];

        assert!(arena.validate_restored().is_ok());
    }

    #[test]
    fn sponsor_walk_visits_each_node_once_on_a_long_chain() {
        const CHAIN: u16 = 1000;
        let mut arena = live_arena();
        for k in 1..CHAIN {
            let above = NodeIndex(usize::from(k) - 1);
            let user = test_uuid_u16(k + 1);
            let idx = arena.alloc_slot(make_node(user, Some(above), u32::from(k)));
            arena.index.insert(user, idx);
            arena.nodes[idx.0].sponsor = Some(above);
            arena.nodes[above.0].children.push(idx);
            arena.nodes[above.0].sponsored.push(idx);
        }
        SPONSOR_WALK_VISITS.with(|count| count.set(0));

        assert_eq!(arena.validate_restored(), Ok(()));
        let visits = SPONSOR_WALK_VISITS.with(|count| count.get());
        assert!(
            visits >= usize::from(CHAIN) && visits <= 2 * usize::from(CHAIN),
            "the sponsor walk made {visits} visits over {CHAIN} nodes"
        );
    }

    #[test]
    fn surviving_sponsor_returns_the_sponsor_when_it_is_not_being_removed() {
        let mut arena = Arena::new();
        let root = arena.alloc_slot(make_node(test_uuid(1), None, 0));
        let mid = arena.alloc_slot(make_node(test_uuid(2), Some(root), 1));
        arena.nodes[mid.0].sponsor = Some(root);

        assert_eq!(
            arena.surviving_sponsor(mid, &[mid].into_iter().collect()),
            Ok(Some(root))
        );
    }

    #[test]
    fn surviving_sponsor_walks_past_a_sponsor_that_is_also_being_removed() {
        let mut arena = Arena::new();
        let root = arena.alloc_slot(make_node(test_uuid(1), None, 0));
        let mid = arena.alloc_slot(make_node(test_uuid(2), Some(root), 1));
        let leaf = arena.alloc_slot(make_node(test_uuid(3), Some(mid), 2));
        arena.nodes[mid.0].sponsor = Some(root);
        arena.nodes[leaf.0].sponsor = Some(mid);

        assert_eq!(
            arena.surviving_sponsor(leaf, &[leaf, mid].into_iter().collect()),
            Ok(Some(root))
        );
    }

    #[test]
    fn surviving_sponsor_returns_none_when_every_sponsor_is_being_removed() {
        let mut arena = Arena::new();
        let root = arena.alloc_slot(make_node(test_uuid(1), None, 0));
        let mid = arena.alloc_slot(make_node(test_uuid(2), Some(root), 1));
        arena.nodes[mid.0].sponsor = Some(root);

        assert_eq!(
            arena.surviving_sponsor(mid, &[mid, root].into_iter().collect()),
            Ok(None)
        );
    }

    #[test]
    fn surviving_sponsor_returns_none_for_a_node_with_no_sponsor() {
        let mut arena = Arena::new();
        let root = arena.alloc_slot(make_node(test_uuid(1), None, 0));

        assert_eq!(
            arena.surviving_sponsor(root, &[root].into_iter().collect()),
            Ok(None)
        );
    }

    #[test]
    fn check_sponsored_removable_allows_a_node_with_no_recruits() {
        let mut arena = Arena::new();
        let root = arena.alloc_slot(make_node(test_uuid(1), None, 0));

        assert_eq!(arena.check_sponsored_removable(&[root]), Ok(()));
    }

    #[test]
    fn check_sponsored_removable_allows_recruits_when_a_sponsor_survives() {
        let mut arena = Arena::new();
        let root = arena.alloc_slot(make_node(test_uuid(1), None, 0));
        let mid = arena.alloc_slot(make_node(test_uuid(2), Some(root), 1));
        let leaf = arena.alloc_slot(make_node(test_uuid(3), Some(mid), 2));
        arena.nodes[mid.0].sponsor = Some(root);
        arena.nodes[mid.0].sponsored = vec![leaf];
        arena.nodes[leaf.0].sponsor = Some(mid);

        assert_eq!(arena.check_sponsored_removable(&[mid]), Ok(()));
    }

    #[test]
    fn check_sponsored_removable_refuses_recruits_with_no_surviving_sponsor() {
        let mut arena = Arena::new();
        let root = arena.alloc_slot(make_node(test_uuid(1), None, 0));
        let orphan = arena.alloc_slot(make_node(test_uuid(2), Some(root), 1));
        let leaf = arena.alloc_slot(make_node(test_uuid(3), Some(orphan), 2));
        arena.nodes[orphan.0].sponsored = vec![leaf];
        arena.nodes[leaf.0].sponsor = Some(orphan);

        assert_eq!(
            arena.check_sponsored_removable(&[orphan]),
            Err(TreeError::SponsorlessWithRecruits {
                user_id: test_uuid(2),
                surviving_sponsored: 1,
            })
        );
    }

    #[test]
    fn check_sponsored_removable_ignores_recruits_that_are_also_being_removed() {
        let mut arena = Arena::new();
        let root = arena.alloc_slot(make_node(test_uuid(1), None, 0));
        let orphan = arena.alloc_slot(make_node(test_uuid(2), Some(root), 1));
        let leaf = arena.alloc_slot(make_node(test_uuid(3), Some(orphan), 2));
        arena.nodes[orphan.0].sponsored = vec![leaf];
        arena.nodes[leaf.0].sponsor = Some(orphan);
        assert!(arena.nodes[orphan.0].sponsor.is_none());

        assert_eq!(arena.check_sponsored_removable(&[orphan, leaf]), Ok(()));
    }

    #[test]
    fn reparent_sponsored_moves_recruits_onto_the_surviving_sponsor() {
        let mut arena = Arena::new();
        let root = arena.alloc_slot(make_node(test_uuid(1), None, 0));
        let mid = arena.alloc_slot(make_node(test_uuid(2), Some(root), 1));
        let leaf = arena.alloc_slot(make_node(test_uuid(3), Some(mid), 2));
        arena.nodes[root.0].sponsored = vec![mid];
        arena.nodes[mid.0].sponsor = Some(root);
        arena.nodes[mid.0].sponsored = vec![leaf];
        arena.nodes[leaf.0].sponsor = Some(mid);

        arena.reparent_sponsored(&[mid]);

        assert_eq!(arena.nodes[leaf.0].sponsor, Some(root));
        assert!(arena.nodes[root.0].sponsored.contains(&leaf));
        assert!(arena.nodes[mid.0].sponsored.is_empty());
    }

    #[test]
    fn reparent_sponsored_moves_a_repeated_node_s_recruits_once() {
        let mut arena = Arena::new();
        let root = arena.alloc_slot(make_node(test_uuid(1), None, 0));
        let mid = arena.alloc_slot(make_node(test_uuid(2), Some(root), 1));
        let leaf = arena.alloc_slot(make_node(test_uuid(3), Some(mid), 2));
        arena.nodes[root.0].sponsored = vec![mid];
        arena.nodes[mid.0].sponsor = Some(root);
        arena.nodes[mid.0].sponsored = vec![leaf];
        arena.nodes[leaf.0].sponsor = Some(mid);

        let moved = arena.reparent_sponsored(&[mid, mid]);

        assert_eq!(moved.len(), 1);
        let times_listed = arena.nodes[root.0]
            .sponsored
            .iter()
            .filter(|s| **s == leaf)
            .count();
        assert_eq!(times_listed, 1);
    }

    #[test]
    fn reparent_sponsored_leaves_a_recruit_that_is_also_being_removed() {
        let mut arena = Arena::new();
        let root = arena.alloc_slot(make_node(test_uuid(1), None, 0));
        let mid = arena.alloc_slot(make_node(test_uuid(2), Some(root), 1));
        let leaf = arena.alloc_slot(make_node(test_uuid(3), Some(mid), 2));
        arena.nodes[mid.0].sponsor = Some(root);
        arena.nodes[mid.0].sponsored = vec![leaf];
        arena.nodes[leaf.0].sponsor = Some(mid);

        arena.reparent_sponsored(&[mid, leaf]);

        assert!(!arena.nodes[root.0].sponsored.contains(&leaf));
    }

    /// Eight recruiters, each sponsoring one recruit, and the recruiters in
    /// reverse slot order.
    fn eight_recruiters(sponsored_by_root: bool) -> (Arena, NodeIndex, Vec<NodeIndex>) {
        let mut arena = Arena::new();
        let root = arena.alloc_slot(make_node(test_uuid(1), None, 0));
        let mut recruiters = Vec::new();
        for n in 0..8 {
            let recruiter = arena.alloc_slot(make_node(test_uuid(10 + n), Some(root), 1));
            let recruit = arena.alloc_slot(make_node(test_uuid(20 + n), Some(root), 1));
            arena.nodes[recruiter.0].sponsor = sponsored_by_root.then_some(root);
            arena.nodes[recruiter.0].sponsored = vec![recruit];
            arena.nodes[recruit.0].sponsor = Some(recruiter);
            recruiters.insert(0, recruiter);
        }
        (arena, root, recruiters)
    }

    #[test]
    fn reparent_sponsored_moves_recruits_in_the_order_it_was_given() {
        let (mut arena, root, recruiters) = eight_recruiters(true);
        let recruits: Vec<NodeIndex> = recruiters
            .iter()
            .map(|r| arena.nodes[r.0].sponsored[0])
            .collect();

        let moved = arena.reparent_sponsored(&recruiters);

        let expected: Vec<Responsored> = (20..28)
            .rev()
            .map(|n| Responsored {
                user_id: test_uuid(n),
                new_sponsor_id: test_uuid(1),
            })
            .collect();
        assert_eq!(moved, expected);
        assert_eq!(arena.nodes[root.0].sponsored, recruits);
    }

    #[test]
    fn check_sponsored_removable_names_the_first_failing_node_it_was_given() {
        let (arena, _, recruiters) = eight_recruiters(false);

        // One call could agree by luck.
        for _ in 0..256 {
            assert_eq!(
                arena.check_sponsored_removable(&recruiters),
                Err(TreeError::SponsorlessWithRecruits {
                    user_id: test_uuid(17),
                    surviving_sponsored: 1,
                })
            );
        }
    }

    /// R sponsors A, A sponsors B, B sponsors C. A and B are both removed and
    /// C survives.
    fn sponsor_chain() -> (Arena, NodeIndex, NodeIndex, NodeIndex, NodeIndex) {
        let mut arena = Arena::new();
        let r = arena.alloc_slot(make_node(test_uuid(1), None, 0));
        let a = arena.alloc_slot(make_node(test_uuid(2), Some(r), 1));
        let b = arena.alloc_slot(make_node(test_uuid(3), Some(a), 2));
        let c = arena.alloc_slot(make_node(test_uuid(4), Some(b), 3));
        arena.nodes[a.0].sponsor = Some(r);
        arena.nodes[b.0].sponsor = Some(a);
        arena.nodes[c.0].sponsor = Some(b);
        arena.nodes[r.0].sponsored = vec![a];
        arena.nodes[a.0].sponsored = vec![b];
        arena.nodes[b.0].sponsored = vec![c];
        (arena, r, a, b, c)
    }

    #[test]
    fn one_call_over_the_whole_removed_set_walks_past_a_removed_sponsor() {
        let (mut arena, r, a, b, c) = sponsor_chain();

        arena.reparent_sponsored(&[a, b]);

        assert_eq!(arena.nodes[c.0].sponsor, Some(r));
        assert!(arena.nodes[r.0].sponsored.contains(&c));
    }

    #[test]
    fn a_recruit_is_never_made_its_own_sponsor() {
        // Two siblings sponsoring each other.
        let mut arena = Arena::new();
        let r = arena.alloc_slot(make_node(test_uuid(1), None, 0));
        let a = arena.alloc_slot(make_node(test_uuid(2), Some(r), 1));
        let b = arena.alloc_slot(make_node(test_uuid(3), Some(r), 1));
        arena.nodes[a.0].sponsor = Some(b);
        arena.nodes[b.0].sponsor = Some(a);
        arena.nodes[a.0].sponsored = vec![b];
        arena.nodes[b.0].sponsored = vec![a];

        assert_eq!(
            arena.check_sponsored_removable(&[a]),
            Err(TreeError::SponsorCycle {
                user_id: test_uuid(2),
                bound: 3,
            })
        );
    }

    #[test]
    fn a_cycle_with_no_survivors_to_move_does_not_panic_the_repair() {
        let mut arena = Arena::new();
        let a = arena.alloc_slot(make_node(test_uuid(1), None, 0));
        let b = arena.alloc_slot(make_node(test_uuid(2), Some(a), 1));
        arena.nodes[a.0].sponsor = Some(b);
        arena.nodes[b.0].sponsor = Some(a);

        // Both cycle members are in the removed set, so the walk never leaves
        // it and exhausts the bound. Neither has a surviving recruit, so the
        // check never walks at all.
        assert_eq!(arena.check_sponsored_removable(&[a, b]), Ok(()));
        arena.reparent_sponsored(&[a, b]);
    }

    #[test]
    fn reparenting_node_by_node_between_tombstones_reaches_the_same_answer() {
        let (mut arena, r, a, b, c) = sponsor_chain();

        arena.reparent_sponsored(&[a]);
        arena.tombstone(a);
        arena.reparent_sponsored(&[b]);

        assert_eq!(arena.nodes[c.0].sponsor, Some(r));
    }

    #[test]
    fn surviving_sponsor_reports_a_cycle_rather_than_an_absent_sponsor() {
        let mut arena = Arena::new();
        let a = arena.alloc_slot(make_node(test_uuid(1), None, 0));
        let b = arena.alloc_slot(make_node(test_uuid(2), Some(a), 1));
        arena.nodes[a.0].sponsor = Some(b);
        arena.nodes[b.0].sponsor = Some(a);

        assert_eq!(
            arena.surviving_sponsor(b, &[b, a].into_iter().collect()),
            Err(TreeError::SponsorCycle {
                user_id: test_uuid(2),
                bound: 2,
            })
        );
    }
}
