use std::collections::{HashMap, HashSet, VecDeque};

use serde::{Deserialize, Serialize};
use uuid::Uuid;

use super::arena::Arena;
use super::change::StepRefusal;
use super::change::journal::{Journal, SlotEntry};
use super::error::TreeError;
use super::node::{Node, NodeIndex, Responsored};
use crate::config::matrix::SpilloverDirection;
use crate::snapshot::SnapshotConsistencyError;
use crate::types::TreePosition;

/// Entry in the holding tank for nodes removed via HoldingTank pruning
/// or awaiting manual placement.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct HoldingTankEntry {
    pub user_id: Uuid,
    pub sponsor_user_id: Option<Uuid>,
    pub enrolled_at: i64,
}

/// A surviving node a removal moved, and where it now sits.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Relocation {
    pub user_id: Uuid,
    pub parent_id: Uuid,
    pub position: u8,
    pub depth: u32,
}

/// Result of a remove_node operation, describing what changed.
#[derive(Debug, Serialize, Deserialize)]
pub struct RemovalResult {
    pub removed: Uuid,
    pub promoted: Option<Uuid>,
    pub repositioned: Vec<Uuid>,
    pub moved_to_tank: Vec<Uuid>,
    pub relocated: Vec<Relocation>,
    pub responsored: Vec<Responsored>,
}

/// Pruning mode for matrix node removal.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
pub enum PruningMode {
    PromoteEarliest,
    HoldingTank,
}

/// Arena-backed matrix tree with fixed-width positional placement.
///
/// Each node has exactly `width` child slots (0..width-1).
/// Placement is either automatic (breadth-first spillover within
/// the sponsor's subtree) or explicit (admin override).
/// Depth is unlimited. Width is immutable after construction.
#[derive(Serialize, Deserialize)]
pub struct MatrixTree {
    arena: Arena,
    width: u8,
    #[serde(skip, default = "breadth_first")]
    spillover: SpilloverDirection,
    slots: HashMap<NodeIndex, Vec<Option<NodeIndex>>>,
    #[serde(skip)]
    holding_tank: Vec<HoldingTankEntry>,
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
            holding_tank: Vec::new(),
        })
    }

    /// Prove a restored tree's stored values are in range and live, that each
    /// live non-root node is a child in exactly one child slot, that each
    /// parent's slots match its children, that the holding tank names no
    /// nil, placed or repeated user and no nil sponsor, and that every sponsor
    /// chain through the holding tank ends.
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
        for (position, entry) in self.holding_tank.iter().enumerate() {
            if entry.user_id.is_nil() {
                return Err(SnapshotConsistencyError::HoldingTankUserNil { position });
            }
        }
        for (position, entry) in self.holding_tank.iter().enumerate() {
            if entry
                .sponsor_user_id
                .is_some_and(|sponsor| sponsor.is_nil())
            {
                return Err(SnapshotConsistencyError::HoldingTankSponsorNil { position });
            }
        }
        for entry in &self.holding_tank {
            if let Some(idx) = self.arena.index.get(&entry.user_id) {
                return Err(SnapshotConsistencyError::HoldingTankUserPlaced {
                    user_id: entry.user_id,
                    slot: idx.0,
                });
            }
        }
        // Runs after the placed check above, so a user who is both placed and
        // repeated is reported as placed, which is the more specific fault.
        //
        // Returns on the first repeat rather than holding the lowest. This
        // order is part of the payload, so the same input names the same
        // offender.
        let mut listed: HashSet<Uuid> = HashSet::new();
        for entry in &self.holding_tank {
            if !listed.insert(entry.user_id) {
                return Err(SnapshotConsistencyError::HoldingTankUserRepeated {
                    user_id: entry.user_id,
                });
            }
        }
        // After the repeat check, so each tank user names one sponsor.
        self.check_tank_sponsor_chains_end()?;
        // A live node the map has forgotten panics on the next query rather
        // than returning a wrong answer.
        self.arena.check_every_live_node_has_a_slot(&self.slots)?;
        self.arena
            .check_every_live_node_is_slotted_once(&self.slots)?;
        self.arena.check_children_match_slots(&self.slots)?;
        Ok(())
    }

    /// Prove every sponsor chain through the holding tank ends.
    fn check_tank_sponsor_chains_end(&self) -> Result<(), SnapshotConsistencyError> {
        #[derive(Clone, Copy, PartialEq)]
        enum Visit {
            Unseen,
            OnWalk,
            Done,
        }
        let position_of: HashMap<Uuid, usize> = self
            .holding_tank
            .iter()
            .enumerate()
            .map(|(position, entry)| (entry.user_id, position))
            .collect();
        let mut visits = vec![Visit::Unseen; self.holding_tank.len()];
        for (start, entry) in self.holding_tank.iter().enumerate() {
            if visits[start] == Visit::Done {
                continue;
            }
            let mut walk = Vec::new();
            let mut current = Some(start);
            while let Some(position) = current {
                match visits[position] {
                    Visit::Done => break,
                    Visit::OnWalk => {
                        return Err(SnapshotConsistencyError::HoldingTankSponsorChainRevisits {
                            start: entry.user_id,
                            revisited: self.holding_tank[position].user_id,
                        });
                    }
                    Visit::Unseen => {}
                }
                visits[position] = Visit::OnWalk;
                walk.push(position);
                current = self.holding_tank[position]
                    .sponsor_user_id
                    .and_then(|sponsor| position_of.get(&sponsor).copied());
            }
            for position in walk {
                visits[position] = Visit::Done;
            }
        }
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
        if self.holding_tank.iter().any(|e| e.user_id == user_id) {
            return Err(TreeError::UserInHoldingTank(user_id));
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
        if self.holding_tank.iter().any(|e| e.user_id == user_id) {
            return Err(TreeError::UserInHoldingTank(user_id));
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

    /// Finds the first open slot via BFS within a subtree.
    ///
    /// Starts at `start_idx` and scans each node's slots left to right.
    /// The first None slot wins. If all slots are full, enqueue children
    /// in position order and continue to the next level.
    fn find_spillover_slot(&self, start_idx: NodeIndex) -> Option<(NodeIndex, usize)> {
        let mut queue = VecDeque::new();
        queue.push_back(start_idx);

        while let Some(current) = queue.pop_front() {
            let slots = self
                .slots
                .get(&current)
                .expect("slots entry missing for node -- arena and slots map out of sync");

            for (pos, slot) in slots.iter().enumerate() {
                if slot.is_none() {
                    return Some((current, pos));
                }
            }

            // All slots full. Enqueue children in position order.
            for child_idx in slots.iter().flatten() {
                queue.push_back(*child_idx);
            }
        }

        None
    }

    /// Adds a node with automatic BFS spillover placement.
    ///
    /// The node is placed in the first available slot within the
    /// sponsor's subtree, found by breadth-first search. The sponsor
    /// becomes the node's sponsor, but the placement parent may differ.
    pub fn add_node(
        &mut self,
        user_id: Uuid,
        sponsor_id: Uuid,
        enrolled_at: i64,
    ) -> Result<NodeIndex, TreeError> {
        Arena::check_user_id(user_id)?;
        if self.arena.root.is_none() {
            return Err(TreeError::TreeEmpty);
        }
        if self.arena.index.contains_key(&user_id) {
            return Err(TreeError::UserAlreadyExists(user_id));
        }
        if self.holding_tank.iter().any(|e| e.user_id == user_id) {
            return Err(TreeError::UserInHoldingTank(user_id));
        }
        let sponsor_idx = self.arena.resolve(sponsor_id).map_err(|e| match e {
            TreeError::UserNotFound(id) => TreeError::SponsorNotFound(id),
            other => other,
        })?;

        let (parent_idx, position) = self
            .find_spillover_slot(sponsor_idx)
            .ok_or(TreeError::SubtreeFull(sponsor_id))?;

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
        parent_slots[position] = Some(idx);
        self.rebuild_children(parent_idx);

        self.arena.node_mut(sponsor_idx).sponsored.push(idx);
        Ok(idx)
    }

    // --- Node removal ---

    /// Refuses a removal this tree cannot make in `mode`. Changes nothing.
    pub fn check_remove_node(&self, user_id: Uuid, mode: PruningMode) -> Result<(), TreeError> {
        let idx = self.arena.resolve(user_id)?;
        if self.arena.root == Some(idx) {
            return Err(TreeError::CannotRemoveRoot);
        }
        self.arena
            .check_sponsored_removable(&self.removal_set(idx, mode))
    }

    /// Removes a node from the tree using the given pruning mode.
    ///
    /// PromoteEarliest: promotes the earliest-enrolled child to
    /// fill the removed node's slot, then repositions remaining
    /// children under the promoted node.
    ///
    /// HoldingTank: moves the removed node and its entire subtree to the
    /// holding tank. A recruit placed outside the subtree moves to a surviving
    /// sponsor and is listed in `responsored`.
    pub fn remove_node(
        &mut self,
        user_id: Uuid,
        mode: PruningMode,
    ) -> Result<RemovalResult, TreeError> {
        self.check_remove_node(user_id, mode)?;
        let idx = self.arena.resolve(user_id)?;

        match mode {
            PruningMode::PromoteEarliest => self.remove_promote_earliest(idx, user_id),
            PruningMode::HoldingTank => self.remove_to_holding_tank(idx, user_id),
        }
    }

    /// PromoteEarliest removal: if the node is a leaf, simply detach it.
    /// If it has children, promote the earliest-enrolled child into the
    /// removed node's position, then reposition remaining children.
    fn remove_promote_earliest(
        &mut self,
        idx: NodeIndex,
        user_id: Uuid,
    ) -> Result<RemovalResult, TreeError> {
        let parent_idx = self
            .arena
            .node(idx)
            .parent
            .expect("remove_promote_earliest called on root -- should be caught earlier");

        // Find this node's slot position in parent.
        let parent_slot_pos = self.find_slot_position(parent_idx, idx);

        let child_slots = self
            .slots
            .get(&idx)
            .expect("slots entry missing for node -- arena and slots map out of sync")
            .clone();
        let occupied_children: Vec<NodeIndex> = child_slots.iter().flatten().copied().collect();

        // Leaf node: simple removal.
        if occupied_children.is_empty() {
            let responsored = self.detach_and_tombstone(idx, user_id, parent_idx, parent_slot_pos);
            return Ok(RemovalResult {
                removed: user_id,
                promoted: None,
                repositioned: Vec::new(),
                moved_to_tank: Vec::new(),
                relocated: Vec::new(),
                responsored,
            });
        }

        // Find earliest-enrolled child.
        let promoted_idx = *occupied_children
            .iter()
            .min_by_key(|&&child_idx| self.arena.node(child_idx).enrolled_at)
            .expect("occupied_children is non-empty");
        let promoted_user_id = self.arena.node(promoted_idx).user_id;

        // Remaining children (not the promoted one).
        let remaining: Vec<NodeIndex> = occupied_children
            .iter()
            .copied()
            .filter(|&c| c != promoted_idx)
            .collect();

        let before: HashMap<NodeIndex, (Uuid, u8, u32)> = self
            .descendants(idx)
            .into_iter()
            .map(|n| (n, self.placement_of(n)))
            .collect();

        // Step 1: Detach promoted child from removed node's slots.
        let promoted_slot_pos = self.find_slot_position(idx, promoted_idx);
        let removed_slots = self
            .slots
            .get_mut(&idx)
            .expect("slots entry missing for node -- arena and slots map out of sync");
        removed_slots[promoted_slot_pos] = None;

        // Step 2: Move promoted node into removed node's slot under parent.
        let parent_slots = self
            .slots
            .get_mut(&parent_idx)
            .expect("slots entry missing for node -- arena and slots map out of sync");
        parent_slots[parent_slot_pos] = Some(promoted_idx);
        self.rebuild_children(parent_idx);

        // Update promoted node's parent to point to removed node's parent.
        self.arena.node_mut(promoted_idx).parent = Some(parent_idx);

        // Step 3: Move remaining children under promoted node.
        // First, transfer any existing children from the removed node's slots
        // to the promoted node's slots.
        let mut repositioned_ids = Vec::new();

        // Get the promoted node's current slots (its own children from before).
        // We need to merge remaining siblings into the promoted node's subtree.
        for &remaining_child in &remaining {
            // Try to place in promoted node's direct slots first.
            let promoted_slots = self
                .slots
                .get(&promoted_idx)
                .expect("slots entry missing for node -- arena and slots map out of sync")
                .clone();

            let direct_slot = promoted_slots.iter().position(|s| s.is_none());
            if let Some(slot_pos) = direct_slot {
                let promoted_slots_mut = self
                    .slots
                    .get_mut(&promoted_idx)
                    .expect("slots entry missing for node -- arena and slots map out of sync");
                promoted_slots_mut[slot_pos] = Some(remaining_child);
                self.arena.node_mut(remaining_child).parent = Some(promoted_idx);
            } else {
                // Promoted node's slots are full. Use BFS spillover within
                // promoted node's subtree.
                let (target_parent, target_pos) = self
                    .find_spillover_slot(promoted_idx)
                    .ok_or(TreeError::SubtreeFull(promoted_user_id))?;
                let target_slots = self
                    .slots
                    .get_mut(&target_parent)
                    .expect("slots entry missing for node -- arena and slots map out of sync");
                target_slots[target_pos] = Some(remaining_child);
                self.rebuild_children(target_parent);
                self.arena.node_mut(remaining_child).parent = Some(target_parent);
            }

            repositioned_ids.push(self.arena.node(remaining_child).user_id);
        }

        // Rebuild promoted node's children after all placements.
        self.rebuild_children(promoted_idx);

        // Step 4: Clean up removed node.
        if let Some(sponsor_idx) = self.arena.node(idx).sponsor {
            self.arena
                .node_mut(sponsor_idx)
                .sponsored
                .retain(|&s| s != idx);
        }
        let responsored = self.arena.reparent_sponsored(&[idx]);
        self.slots.remove(&idx);
        self.arena.index.remove(&user_id);
        self.arena.tombstone(idx);

        // Step 5: Recalculate depths for promoted node and all its descendants.
        self.recalculate_depths(promoted_idx);
        let relocated = self.relocations_from(promoted_idx, &before);

        Ok(RemovalResult {
            removed: user_id,
            promoted: Some(promoted_user_id),
            repositioned: repositioned_ids,
            moved_to_tank: Vec::new(),
            relocated,
            responsored,
        })
    }

    /// HoldingTank removal: moves the node and its entire subtree
    /// to the holding tank.
    fn remove_to_holding_tank(
        &mut self,
        idx: NodeIndex,
        user_id: Uuid,
    ) -> Result<RemovalResult, TreeError> {
        let parent_idx = self
            .arena
            .node(idx)
            .parent
            .expect("remove_to_holding_tank called on root -- should be caught earlier");

        let parent_slot_pos = self.find_slot_position(parent_idx, idx);

        let removed_set = self.removal_set(idx, PruningMode::HoldingTank);
        let descendants = removed_set[1..].to_vec();

        let responsored = self.arena.reparent_sponsored(&removed_set);

        // Pass 1: Build holding tank entries while all nodes are still live.
        // Sponsor user_ids must be resolved before any tombstoning.
        let mut tank_entries: Vec<(NodeIndex, HoldingTankEntry)> = Vec::new();
        for &desc_idx in &descendants {
            let desc = self.arena.node(desc_idx);
            tank_entries.push((
                desc_idx,
                HoldingTankEntry {
                    user_id: desc.user_id,
                    sponsor_user_id: desc.sponsor.map(|s| self.arena.node(s).user_id),
                    enrolled_at: desc.enrolled_at,
                },
            ));
        }
        let node = self.arena.node(idx);
        let node_sponsor_idx = node.sponsor;
        tank_entries.push((
            idx,
            HoldingTankEntry {
                user_id,
                sponsor_user_id: node.sponsor.map(|s| self.arena.node(s).user_id),
                enrolled_at: node.enrolled_at,
            },
        ));

        // Pass 2: Populate holding tank and collect moved_to_tank ids.
        let mut moved_to_tank = Vec::new();
        for (_, entry) in &tank_entries {
            moved_to_tank.push(entry.user_id);
            self.holding_tank.push(entry.clone());
        }

        // Pass 3: Clean up sponsor links and tombstone.
        for &desc_idx in &descendants {
            let desc_sponsor_idx = self.arena.node(desc_idx).sponsor;
            if let Some(sponsor_idx) = desc_sponsor_idx {
                if !removed_set.contains(&sponsor_idx) {
                    self.arena
                        .node_mut(sponsor_idx)
                        .sponsored
                        .retain(|&s| s != desc_idx);
                }
            }
            let desc_user_id = self.arena.node(desc_idx).user_id;
            self.slots.remove(&desc_idx);
            self.arena.index.remove(&desc_user_id);
            self.arena.tombstone(desc_idx);
        }

        // Clean up the removed node itself.
        if let Some(sponsor_idx) = node_sponsor_idx {
            if !removed_set.contains(&sponsor_idx) {
                self.arena
                    .node_mut(sponsor_idx)
                    .sponsored
                    .retain(|&s| s != idx);
            }
        }

        // Detach from parent.
        let parent_slots = self
            .slots
            .get_mut(&parent_idx)
            .expect("slots entry missing for node -- arena and slots map out of sync");
        parent_slots[parent_slot_pos] = None;
        self.rebuild_children(parent_idx);

        // Tombstone.
        self.slots.remove(&idx);
        self.arena.index.remove(&user_id);
        self.arena.tombstone(idx);

        Ok(RemovalResult {
            removed: user_id,
            promoted: None,
            repositioned: Vec::new(),
            moved_to_tank,
            relocated: Vec::new(),
            responsored,
        })
    }

    /// Returns entries from the holding tank.
    ///
    /// When `sponsor_id` is Some, returns only entries whose sponsor
    /// matches by Uuid comparison. When None, returns all entries.
    pub fn get_holding_tank(&self, sponsor_id: Option<Uuid>) -> Vec<&HoldingTankEntry> {
        match sponsor_id {
            Some(id) => self
                .holding_tank
                .iter()
                .filter(|entry| entry.sponsor_user_id == Some(id))
                .collect(),
            None => self.holding_tank.iter().collect(),
        }
    }

    /// Places a user from the holding tank into the tree at a specific
    /// parent and position.
    ///
    /// Validates the user id, position, parent existence, slot availability,
    /// and that the user is in the holding tank. It refuses a user whose stored
    /// sponsor is still in the holding tank. Restores the placed user's own
    /// sponsor link if that sponsor is still in the tree. It does not change any
    /// other node's sponsor.
    pub fn place_from_tank(
        &mut self,
        user_id: Uuid,
        parent_id: Uuid,
        position: u8,
    ) -> Result<(), TreeError> {
        Arena::check_user_id(user_id)?;
        if position >= self.width {
            return Err(TreeError::PositionBeyondWidth {
                user_id: parent_id,
                position: position as usize,
                width: self.width as usize,
            });
        }

        let parent_idx = self.arena.resolve(parent_id)?;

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

        // Find user in holding tank.
        let tank_pos = self
            .holding_tank
            .iter()
            .position(|entry| entry.user_id == user_id)
            .ok_or(TreeError::UserNotInHoldingTank(user_id))?;
        if let Some(sponsor_id) = self.holding_tank[tank_pos].sponsor_user_id {
            if self
                .holding_tank
                .iter()
                .any(|entry| entry.user_id == sponsor_id)
            {
                return Err(TreeError::SponsorInHoldingTank {
                    user_id,
                    sponsor_id,
                });
            }
        }
        let entry = self.holding_tank.remove(tank_pos);

        // Resolve sponsor: restore if the sponsor still exists in the tree.
        let sponsor_idx = entry
            .sponsor_user_id
            .and_then(|id| self.arena.resolve(id).ok());

        let parent_depth = self.arena.node(parent_idx).depth;

        let node = Node {
            user_id,
            parent: Some(parent_idx),
            children: Vec::new(),
            sponsor: sponsor_idx,
            sponsored: Vec::new(),
            depth: parent_depth + 1,
            enrolled_at: entry.enrolled_at,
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

        // Re-add to sponsor's sponsored list.
        if let Some(sponsor_idx) = sponsor_idx {
            self.arena.node_mut(sponsor_idx).sponsored.push(idx);
        }

        Ok(())
    }

    /// Detaches a leaf node from the tree and tombstones it.
    fn detach_and_tombstone(
        &mut self,
        idx: NodeIndex,
        user_id: Uuid,
        parent_idx: NodeIndex,
        parent_slot_pos: usize,
    ) -> Vec<Responsored> {
        // Clear parent slot.
        let parent_slots = self
            .slots
            .get_mut(&parent_idx)
            .expect("slots entry missing for node -- arena and slots map out of sync");
        parent_slots[parent_slot_pos] = None;
        self.rebuild_children(parent_idx);

        // Remove from sponsor's sponsored list.
        if let Some(sponsor_idx) = self.arena.node(idx).sponsor {
            self.arena
                .node_mut(sponsor_idx)
                .sponsored
                .retain(|&s| s != idx);
        }
        let moved = self.arena.reparent_sponsored(&[idx]);

        // Tombstone.
        self.slots.remove(&idx);
        self.arena.index.remove(&user_id);
        self.arena.tombstone(idx);
        moved
    }

    /// Recalculates depth for a node and all its descendants via BFS.
    fn recalculate_depths(&mut self, start_idx: NodeIndex) {
        let parent_depth = self
            .arena
            .node(start_idx)
            .parent
            .map(|p| self.arena.node(p).depth)
            .unwrap_or(0);
        self.arena.node_mut(start_idx).depth = if self.arena.node(start_idx).parent.is_some() {
            parent_depth + 1
        } else {
            0
        };

        let mut queue = VecDeque::new();
        queue.push_back(start_idx);

        while let Some(current) = queue.pop_front() {
            let current_depth = self.arena.node(current).depth;
            let children = self.arena.node(current).children.clone();
            for child_idx in children {
                self.arena.node_mut(child_idx).depth = current_depth + 1;
                queue.push_back(child_idx);
            }
        }
    }

    /// The parent, slot and depth of a node that is not the root.
    fn placement_of(&self, idx: NodeIndex) -> (Uuid, u8, u32) {
        let parent_idx = self
            .arena
            .node(idx)
            .parent
            .expect("placement_of called on the root");
        let position = self.find_slot_position(parent_idx, idx) as u8;
        (
            self.arena.node(parent_idx).user_id,
            position,
            self.arena.node(idx).depth,
        )
    }

    /// Each node under `start`, `start` included, whose placement differs from
    /// `before`, in breadth-first slot order.
    fn relocations_from(
        &self,
        start: NodeIndex,
        before: &HashMap<NodeIndex, (Uuid, u8, u32)>,
    ) -> Vec<Relocation> {
        let mut moved = Vec::new();
        let mut queue = VecDeque::from([start]);
        while let Some(current) = queue.pop_front() {
            let now = self.placement_of(current);
            if before.get(&current) != Some(&now) {
                let (parent_id, position, depth) = now;
                moved.push(Relocation {
                    user_id: self.arena.node(current).user_id,
                    parent_id,
                    position,
                    depth,
                });
            }
            let slots = self
                .slots
                .get(&current)
                .expect("slots entry missing for node -- arena and slots map out of sync");
            queue.extend(slots.iter().flatten().copied());
        }
        moved
    }

    /// The nodes a removal of `idx` in `mode` takes out of the tree.
    fn removal_set(&self, idx: NodeIndex, mode: PruningMode) -> Vec<NodeIndex> {
        match mode {
            PruningMode::PromoteEarliest => vec![idx],
            PruningMode::HoldingTank => {
                let mut set = vec![idx];
                set.extend(self.descendants(idx));
                set
            }
        }
    }

    /// Every live node under `idx`, breadth first, not counting `idx`.
    fn descendants(&self, idx: NodeIndex) -> Vec<NodeIndex> {
        let mut found = Vec::new();
        let mut queue: VecDeque<NodeIndex> =
            self.arena.node(idx).children.iter().copied().collect();
        while let Some(current) = queue.pop_front() {
            found.push(current);
            queue.extend(self.arena.node(current).children.iter().copied());
        }
        found
    }

    /// Finds the slot position of a child within a parent's slots.
    fn find_slot_position(&self, parent_idx: NodeIndex, child_idx: NodeIndex) -> usize {
        let parent_slots = self
            .slots
            .get(&parent_idx)
            .expect("slots entry missing for node -- arena and slots map out of sync");
        parent_slots
            .iter()
            .position(|s| *s == Some(child_idx))
            .expect("child not found in parent's slots -- tree is corrupt")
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

    fn check_new_user(&self, user_id: Uuid) -> Result<(), TreeError> {
        if self.holding_tank.iter().any(|e| e.user_id == user_id) {
            return Err(TreeError::UserInHoldingTank(user_id));
        }
        Ok(())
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

    fn tank_entry(user: u8, sponsor: Option<u8>) -> HoldingTankEntry {
        HoldingTankEntry {
            user_id: test_uuid(user),
            sponsor_user_id: sponsor.map(test_uuid),
            enrolled_at: 0,
        }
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
            "12 must be childless, or the removal reaches its own sponsee"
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
            "a sponsor edge outliving its target must not survive the removal"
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
    fn validate_restored_accepts_a_tree_after_promoting_out_an_internal_node() {
        let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 0).unwrap();
        for n in 2..=8u8 {
            tree.add_node(test_uuid(n), test_uuid(1), n as i64).unwrap();
        }
        tree.remove_node(test_uuid(2), PruningMode::PromoteEarliest)
            .unwrap();

        assert_eq!(tree.validate_restored(), Ok(()));
    }

    #[test]
    fn validate_restored_accepts_a_tree_after_a_subtree_goes_to_the_tank() {
        let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 0).unwrap();
        for n in 2..=8u8 {
            tree.add_node(test_uuid(n), test_uuid(1), n as i64).unwrap();
        }
        tree.remove_node(test_uuid(2), PruningMode::HoldingTank)
            .unwrap();
        assert!(
            !tree.holding_tank.is_empty(),
            "removing a node with descendants should fill the tank"
        );

        assert_eq!(tree.validate_restored(), Ok(()));
    }

    #[test]
    fn validate_restored_accepts_a_tree_after_placing_from_the_tank() {
        let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 0).unwrap();
        for n in 2..=8u8 {
            tree.add_node(test_uuid(n), test_uuid(1), n as i64).unwrap();
        }
        tree.remove_node(test_uuid(2), PruningMode::HoldingTank)
            .unwrap();
        let waiting = tree.holding_tank[0].user_id;
        let (parent, position) = tree
            .slots
            .iter()
            .find_map(|(parent, children)| {
                children
                    .iter()
                    .position(|c| c.is_none())
                    .map(|pos| (tree.arena.nodes[parent.0].user_id, pos as u8))
            })
            .expect("the tree should have an open slot after a removal");
        tree.place_from_tank(waiting, parent, position).unwrap();

        assert_eq!(tree.validate_restored(), Ok(()));
    }

    #[test]
    fn validate_restored_rejects_a_holding_tank_user_listed_twice() {
        let (mut tree, _) = matrix_pair();
        let waiting = HoldingTankEntry {
            user_id: test_uuid(9),
            sponsor_user_id: None,
            enrolled_at: 0,
        };
        tree.holding_tank.push(waiting.clone());
        tree.holding_tank.push(waiting);

        assert_eq!(
            tree.validate_restored(),
            Err(SnapshotConsistencyError::HoldingTankUserRepeated {
                user_id: test_uuid(9),
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_nil_holding_tank_entry() {
        let (mut tree, _) = matrix_pair();
        tree.holding_tank.push(tank_entry(9, None));
        tree.holding_tank.push(HoldingTankEntry {
            user_id: Uuid::nil(),
            sponsor_user_id: None,
            enrolled_at: 0,
        });

        assert_eq!(
            tree.validate_restored(),
            Err(SnapshotConsistencyError::HoldingTankUserNil { position: 1 })
        );
    }

    #[test]
    fn validate_restored_reports_a_nil_tank_entry_before_a_repeat() {
        let (mut tree, _) = matrix_pair();
        for _ in 0..2 {
            tree.holding_tank.push(HoldingTankEntry {
                user_id: Uuid::nil(),
                sponsor_user_id: None,
                enrolled_at: 0,
            });
        }

        assert_eq!(
            tree.validate_restored(),
            Err(SnapshotConsistencyError::HoldingTankUserNil { position: 0 })
        );
    }

    #[test]
    fn validate_restored_rejects_a_tank_entry_that_sponsors_itself() {
        let (mut tree, _) = matrix_pair();
        tree.holding_tank.push(tank_entry(9, Some(9)));

        assert_eq!(
            tree.validate_restored(),
            Err(SnapshotConsistencyError::HoldingTankSponsorChainRevisits {
                start: test_uuid(9),
                revisited: test_uuid(9),
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_tank_chain_into_a_self_loop() {
        let (mut tree, _) = matrix_pair();
        tree.holding_tank.push(tank_entry(9, Some(10)));
        tree.holding_tank.push(tank_entry(10, Some(10)));

        assert_eq!(
            tree.validate_restored(),
            Err(SnapshotConsistencyError::HoldingTankSponsorChainRevisits {
                start: test_uuid(9),
                revisited: test_uuid(10),
            })
        );
    }

    #[test]
    fn validate_restored_rejects_two_tank_entries_that_sponsor_each_other() {
        let (mut tree, _) = matrix_pair();
        tree.holding_tank.push(tank_entry(9, Some(10)));
        tree.holding_tank.push(tank_entry(10, Some(9)));

        assert_eq!(
            tree.validate_restored(),
            Err(SnapshotConsistencyError::HoldingTankSponsorChainRevisits {
                start: test_uuid(9),
                revisited: test_uuid(9),
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_tank_chain_into_a_cycle() {
        let (mut tree, _) = matrix_pair();
        tree.holding_tank.push(tank_entry(9, Some(10)));
        tree.holding_tank.push(tank_entry(10, Some(11)));
        tree.holding_tank.push(tank_entry(11, Some(10)));

        assert_eq!(
            tree.validate_restored(),
            Err(SnapshotConsistencyError::HoldingTankSponsorChainRevisits {
                start: test_uuid(9),
                revisited: test_uuid(10),
            })
        );
    }

    #[test]
    fn validate_restored_accepts_tank_chains_that_end_outside_the_tank() {
        let (mut tree, _) = matrix_pair();
        tree.holding_tank.push(tank_entry(9, Some(10)));
        tree.holding_tank.push(tank_entry(10, Some(1)));
        tree.holding_tank.push(tank_entry(11, None));
        tree.holding_tank.push(tank_entry(12, Some(50)));

        assert_eq!(tree.validate_restored(), Ok(()));
    }

    #[test]
    fn validate_restored_accepts_tank_chains_that_share_a_finished_tail() {
        let (mut tree, _) = matrix_pair();
        tree.holding_tank.push(tank_entry(9, Some(11)));
        tree.holding_tank.push(tank_entry(10, Some(11)));
        tree.holding_tank.push(tank_entry(11, Some(1)));

        assert_eq!(tree.validate_restored(), Ok(()));
    }

    #[test]
    fn validate_restored_reports_a_repeat_before_a_tank_sponsor_cycle() {
        let (mut tree, _) = matrix_pair();
        tree.holding_tank.push(tank_entry(9, None));
        tree.holding_tank.push(tank_entry(9, Some(10)));
        tree.holding_tank.push(tank_entry(10, Some(9)));

        assert_eq!(
            tree.validate_restored(),
            Err(SnapshotConsistencyError::HoldingTankUserRepeated {
                user_id: test_uuid(9),
            })
        );
    }

    #[test]
    fn validate_restored_names_the_same_tank_cycle_every_run() {
        for _ in 0..64 {
            let (mut tree, _) = matrix_pair();
            tree.holding_tank.push(tank_entry(11, Some(12)));
            tree.holding_tank.push(tank_entry(12, Some(11)));
            tree.holding_tank.push(tank_entry(9, Some(10)));
            tree.holding_tank.push(tank_entry(10, Some(9)));

            assert_eq!(
                tree.validate_restored(),
                Err(SnapshotConsistencyError::HoldingTankSponsorChainRevisits {
                    start: test_uuid(11),
                    revisited: test_uuid(11),
                })
            );
        }
    }

    #[test]
    fn validate_restored_rejects_a_nil_tank_sponsor() {
        let (mut tree, _) = matrix_pair();
        tree.holding_tank.push(HoldingTankEntry {
            user_id: test_uuid(9),
            sponsor_user_id: Some(Uuid::nil()),
            enrolled_at: 0,
        });

        assert_eq!(
            tree.validate_restored(),
            Err(SnapshotConsistencyError::HoldingTankSponsorNil { position: 0 })
        );
    }

    #[test]
    fn validate_restored_names_the_first_nil_tank_sponsor_in_tank_order() {
        let (mut tree, _) = matrix_pair();
        tree.holding_tank.push(tank_entry(9, None));
        for user in [10u8, 11] {
            tree.holding_tank.push(HoldingTankEntry {
                user_id: test_uuid(user),
                sponsor_user_id: Some(Uuid::nil()),
                enrolled_at: 0,
            });
        }

        assert_eq!(
            tree.validate_restored(),
            Err(SnapshotConsistencyError::HoldingTankSponsorNil { position: 1 })
        );
    }

    #[test]
    fn validate_restored_reports_a_nil_tank_user_before_a_nil_sponsor() {
        let (mut tree, _) = matrix_pair();
        tree.holding_tank.push(HoldingTankEntry {
            user_id: test_uuid(9),
            sponsor_user_id: Some(Uuid::nil()),
            enrolled_at: 0,
        });
        tree.holding_tank.push(HoldingTankEntry {
            user_id: Uuid::nil(),
            sponsor_user_id: None,
            enrolled_at: 0,
        });

        assert_eq!(
            tree.validate_restored(),
            Err(SnapshotConsistencyError::HoldingTankUserNil { position: 1 })
        );
    }

    #[test]
    fn validate_restored_accepts_the_tank_after_nested_removals_and_placements() {
        let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 0).unwrap();
        tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 0, 10)
            .unwrap();
        tree.add_node_at(test_uuid(3), test_uuid(2), test_uuid(2), 0, 20)
            .unwrap();
        tree.add_node_at(test_uuid(4), test_uuid(3), test_uuid(3), 0, 30)
            .unwrap();
        tree.add_node_at(test_uuid(5), test_uuid(2), test_uuid(2), 1, 40)
            .unwrap();
        tree.add_node_at(test_uuid(6), test_uuid(1), test_uuid(1), 1, 50)
            .unwrap();

        let pairs = |tree: &MatrixTree| -> Vec<(Uuid, Option<Uuid>)> {
            tree.holding_tank
                .iter()
                .map(|entry| (entry.user_id, entry.sponsor_user_id))
                .collect()
        };
        let pair = |user: u8, sponsor: u8| (test_uuid(user), Some(test_uuid(sponsor)));

        tree.remove_node(test_uuid(2), PruningMode::HoldingTank)
            .unwrap();
        assert_eq!(
            pairs(&tree),
            vec![pair(3, 2), pair(5, 2), pair(4, 3), pair(2, 1)],
            "the first removal should tank a chain three entries deep"
        );
        assert_eq!(tree.validate_restored(), Ok(()), "after the first removal");
        tree.place_from_tank(test_uuid(2), test_uuid(6), 0).unwrap();
        assert_eq!(tree.validate_restored(), Ok(()), "after placing 2");
        tree.place_from_tank(test_uuid(3), test_uuid(2), 0).unwrap();
        assert_eq!(tree.validate_restored(), Ok(()), "after placing 3");
        tree.remove_node(test_uuid(2), PruningMode::HoldingTank)
            .unwrap();
        assert_eq!(
            pairs(&tree),
            vec![pair(5, 2), pair(4, 3), pair(3, 2), pair(2, 1)],
            "the second removal should tank a chain listed out of sponsor order"
        );
        assert_eq!(tree.validate_restored(), Ok(()), "after the second removal");

        let restored: MatrixTree =
            serde_json::from_str(&serde_json::to_string(&tree).unwrap()).unwrap();
        assert_eq!(
            restored.validate_restored(),
            Ok(()),
            "after a serde round trip"
        );
    }

    #[test]
    fn validate_restored_accepts_a_holding_tank_of_distinct_users() {
        let (mut tree, _) = matrix_pair();
        for n in [9u8, 10] {
            tree.holding_tank.push(HoldingTankEntry {
                user_id: test_uuid(n),
                sponsor_user_id: None,
                enrolled_at: 0,
            });
        }

        assert_eq!(tree.validate_restored(), Ok(()));
    }

    #[test]
    fn validate_restored_reports_a_placed_tank_user_before_a_repeat() {
        // Placed is the more specific fault. A user who is both placed and
        // repeated must not be reported as merely repeated.
        let (mut tree, child) = matrix_pair();
        for _ in 0..2 {
            tree.holding_tank.push(HoldingTankEntry {
                user_id: test_uuid(2),
                sponsor_user_id: None,
                enrolled_at: 0,
            });
        }

        assert_eq!(
            tree.validate_restored(),
            Err(SnapshotConsistencyError::HoldingTankUserPlaced {
                user_id: test_uuid(2),
                slot: child.0,
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_holding_tank_user_who_is_also_placed() {
        let (mut tree, child) = matrix_pair();
        tree.holding_tank.push(HoldingTankEntry {
            user_id: test_uuid(2),
            sponsor_user_id: None,
            enrolled_at: 0,
        });

        assert_eq!(
            tree.validate_restored(),
            Err(SnapshotConsistencyError::HoldingTankUserPlaced {
                user_id: test_uuid(2),
                slot: child.0,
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

    // --- add_node (BFS spillover) tests ---

    #[test]
    fn add_node_places_in_sponsors_first_slot() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), 2000).unwrap();
        let node2 = tree.get_node(test_uuid(2)).unwrap();
        assert_eq!(node2.depth, 1);
        let parent_idx = node2.parent.unwrap();
        assert_eq!(tree.arena.node(parent_idx).user_id, test_uuid(1));
    }

    #[test]
    fn add_node_fills_sponsor_slots_left_to_right() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), 2000).unwrap();
        tree.add_node(test_uuid(3), test_uuid(1), 3000).unwrap();
        tree.add_node(test_uuid(4), test_uuid(1), 4000).unwrap();

        let root_idx = tree.arena.resolve(test_uuid(1)).unwrap();
        let slots = tree.slots.get(&root_idx).unwrap();
        let child_ids: Vec<Uuid> = slots
            .iter()
            .map(|s| tree.arena.node(s.unwrap()).user_id)
            .collect();
        assert_eq!(child_ids, vec![test_uuid(2), test_uuid(3), test_uuid(4)]);
    }

    #[test]
    fn add_node_spills_to_next_level() {
        let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        // Fill root's 2 slots.
        tree.add_node(test_uuid(2), test_uuid(1), 2000).unwrap();
        tree.add_node(test_uuid(3), test_uuid(1), 3000).unwrap();
        // Next node should spill to node2's first slot.
        tree.add_node(test_uuid(4), test_uuid(1), 4000).unwrap();
        let node4 = tree.get_node(test_uuid(4)).unwrap();
        let parent_idx = node4.parent.unwrap();
        assert_eq!(tree.arena.node(parent_idx).user_id, test_uuid(2));
        assert_eq!(node4.depth, 2);
    }

    #[test]
    fn add_node_bfs_order_fills_level_before_going_deeper() {
        // 2-wide tree, 7 nodes total (root + 6).
        // Expected BFS layout:
        //        1 (root)
        //       / \
        //      2   3
        //     / \ / \
        //    4  5 6  7
        let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        for i in 2..=7u8 {
            tree.add_node(test_uuid(i), test_uuid(1), i as i64 * 1000)
                .unwrap();
        }

        // Verify parents: 2 and 3 under root.
        let node2 = tree.get_node(test_uuid(2)).unwrap();
        assert_eq!(tree.arena.node(node2.parent.unwrap()).user_id, test_uuid(1));
        let node3 = tree.get_node(test_uuid(3)).unwrap();
        assert_eq!(tree.arena.node(node3.parent.unwrap()).user_id, test_uuid(1));

        // Verify 4 and 5 under node2.
        let node4 = tree.get_node(test_uuid(4)).unwrap();
        assert_eq!(tree.arena.node(node4.parent.unwrap()).user_id, test_uuid(2));
        let node5 = tree.get_node(test_uuid(5)).unwrap();
        assert_eq!(tree.arena.node(node5.parent.unwrap()).user_id, test_uuid(2));

        // Verify 6 and 7 under node3.
        let node6 = tree.get_node(test_uuid(6)).unwrap();
        assert_eq!(tree.arena.node(node6.parent.unwrap()).user_id, test_uuid(3));
        let node7 = tree.get_node(test_uuid(7)).unwrap();
        assert_eq!(tree.arena.node(node7.parent.unwrap()).user_id, test_uuid(3));
    }

    #[test]
    fn add_node_sponsor_differs_from_placement_parent() {
        let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        // Fill root's slots with nodes sponsored by root.
        tree.add_node(test_uuid(2), test_uuid(1), 2000).unwrap();
        tree.add_node(test_uuid(3), test_uuid(1), 3000).unwrap();
        // Next node: sponsored by root, but placed under node2 (spillover).
        tree.add_node(test_uuid(4), test_uuid(1), 4000).unwrap();
        let node4 = tree.get_node(test_uuid(4)).unwrap();
        let parent = tree.arena.node(node4.parent.unwrap());
        let sponsor = tree.arena.node(node4.sponsor.unwrap());
        assert_eq!(parent.user_id, test_uuid(2), "placement parent is node2");
        assert_eq!(sponsor.user_id, test_uuid(1), "sponsor is still root");
    }

    #[test]
    fn add_node_on_empty_tree_fails() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        let result = tree.add_node(test_uuid(2), test_uuid(1), 2000);
        assert!(matches!(result, Err(TreeError::TreeEmpty)));
    }

    #[test]
    fn add_node_sponsor_not_found_fails() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        let result = tree.add_node(test_uuid(2), test_uuid(99), 2000);
        assert!(matches!(result, Err(TreeError::SponsorNotFound(_))));
    }

    #[test]
    fn add_node_duplicate_user_fails() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), 2000).unwrap();
        let result = tree.add_node(test_uuid(2), test_uuid(1), 3000);
        assert!(matches!(result, Err(TreeError::UserAlreadyExists(_))));
    }

    #[test]
    fn add_node_spillover_stays_in_sponsor_subtree() {
        // Build a 2-wide tree with two branches.
        // Sponsor node2 directly. Spillover must stay in node2's subtree.
        let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        // Place node2 and node3 under root.
        tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 0, 2000)
            .unwrap();
        tree.add_node_at(test_uuid(3), test_uuid(1), test_uuid(1), 1, 3000)
            .unwrap();
        // Fill node2's slots.
        tree.add_node_at(test_uuid(4), test_uuid(2), test_uuid(2), 0, 4000)
            .unwrap();
        tree.add_node_at(test_uuid(5), test_uuid(2), test_uuid(2), 1, 5000)
            .unwrap();
        // Now add via spillover under node2. It must go to node4 or node5,
        // not node3 (which is outside node2's subtree).
        tree.add_node(test_uuid(6), test_uuid(2), 6000).unwrap();
        let node6 = tree.get_node(test_uuid(6)).unwrap();
        let parent_id = tree.arena.node(node6.parent.unwrap()).user_id;
        assert!(
            parent_id == test_uuid(4) || parent_id == test_uuid(5),
            "spillover should place within sponsor's subtree, got parent {:?}",
            parent_id
        );
        // Specifically, BFS order means node4 slot 0 first.
        assert_eq!(parent_id, test_uuid(4));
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

    // --- Pruning (PromoteEarliest) tests ---

    #[test]
    fn remove_leaf_node_promote_earliest() {
        // Remove a leaf node. No promotion needed.
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), 2000).unwrap();

        let result = tree
            .remove_node(test_uuid(2), PruningMode::PromoteEarliest)
            .unwrap();
        assert_eq!(result.removed, test_uuid(2));
        assert!(result.promoted.is_none());
        assert!(result.repositioned.is_empty());
        assert!(!tree.contains(test_uuid(2)));
    }

    #[test]
    fn remove_node_promotes_earliest_child() {
        // root -> [node2, node3]
        // node2 -> [node4, node5]
        // Remove node2. node4 enrolled first, so node4 is promoted.
        // node5 is repositioned under node4.
        let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 0, 2000)
            .unwrap();
        tree.add_node_at(test_uuid(3), test_uuid(1), test_uuid(1), 1, 3000)
            .unwrap();
        tree.add_node_at(test_uuid(4), test_uuid(2), test_uuid(2), 0, 4000)
            .unwrap();
        tree.add_node_at(test_uuid(5), test_uuid(2), test_uuid(2), 1, 5000)
            .unwrap();

        let result = tree
            .remove_node(test_uuid(2), PruningMode::PromoteEarliest)
            .unwrap();

        assert_eq!(result.removed, test_uuid(2));
        assert_eq!(result.promoted, Some(test_uuid(4)));
        assert!(result.repositioned.contains(&test_uuid(5)));
        assert!(!tree.contains(test_uuid(2)));

        // node4 should now be under root at slot 0.
        let pos4 = tree.get_position(test_uuid(4)).unwrap();
        assert_eq!(pos4.parent_user_id, Some(test_uuid(1)));
        assert_eq!(pos4.position, 0);

        // node5 should be under node4.
        let parent5 = tree.get_parent(test_uuid(5)).unwrap().unwrap();
        assert_eq!(parent5.user_id, test_uuid(4));
    }

    #[test]
    fn remove_node_promote_recalculates_depth() {
        // Chain: root -> node2 -> node3 -> node4
        // Remove node2. node3 promoted to root's slot.
        // node4 under node3. Depths must be recalculated.
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 0, 2000)
            .unwrap();
        tree.add_node_at(test_uuid(3), test_uuid(2), test_uuid(2), 0, 3000)
            .unwrap();
        tree.add_node_at(test_uuid(4), test_uuid(3), test_uuid(3), 0, 4000)
            .unwrap();

        // Before: node2=depth1, node3=depth2, node4=depth3
        assert_eq!(tree.get_node(test_uuid(4)).unwrap().depth, 3);

        tree.remove_node(test_uuid(2), PruningMode::PromoteEarliest)
            .unwrap();

        // After: node3=depth1 (promoted to root's slot), node4=depth2
        assert_eq!(tree.get_node(test_uuid(3)).unwrap().depth, 1);
        assert_eq!(tree.get_node(test_uuid(4)).unwrap().depth, 2);
    }

    #[test]
    fn remove_root_fails() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        let result = tree.remove_node(test_uuid(1), PruningMode::PromoteEarliest);
        assert!(matches!(result, Err(TreeError::CannotRemoveRoot)));
    }

    #[test]
    fn remove_nonexistent_user_fails() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        let result = tree.remove_node(test_uuid(99), PruningMode::PromoteEarliest);
        assert!(matches!(result, Err(TreeError::UserNotFound(_))));
    }

    #[test]
    fn remove_node_promote_preserves_sponsor_links() {
        // root sponsors node2, node2 sponsors node3 and node4.
        // Remove node2. Sponsor links for node3/node4 should stay.
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 0, 2000)
            .unwrap();
        tree.add_node_at(test_uuid(3), test_uuid(2), test_uuid(2), 0, 3000)
            .unwrap();
        tree.add_node_at(test_uuid(4), test_uuid(2), test_uuid(2), 1, 4000)
            .unwrap();

        tree.remove_node(test_uuid(2), PruningMode::PromoteEarliest)
            .unwrap();

        let root_sponsored = tree.get_sponsored(test_uuid(1)).unwrap();
        assert!(
            !root_sponsored.iter().any(|n| n.user_id == test_uuid(2)),
            "removed node should be cleared from sponsor's sponsored list"
        );

        // Both directions, so a repair that moved one and not the other fails.
        for n in [3u8, 4] {
            let sponsor = tree.get_sponsor(test_uuid(n)).unwrap().unwrap();
            assert_eq!(sponsor.user_id, test_uuid(1));
        }
        for n in [3u8, 4] {
            assert!(
                root_sponsored.iter().any(|s| s.user_id == test_uuid(n)),
                "the promoted recruit must appear in its new sponsor's list"
            );
        }
    }

    #[test]
    fn remove_node_promote_with_promoted_child_having_full_slots() {
        // Width-2 tree. Root has children A(2) and B(3).
        // A has children C(4) and D(5) -- A's slots are full.
        // Remove root is not allowed, so we set up:
        //   root -> [X(2)]
        //   X -> [A(3), B(4)]
        //   A -> [C(5), D(6)]   (A's slots are full)
        //
        // Remove X. A is promoted (enrolled_at=3000 < B's 4000).
        // B must spill into A's subtree via BFS (into C or D's slots).
        let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 0, 2000)
            .unwrap(); // X
        tree.add_node_at(test_uuid(3), test_uuid(2), test_uuid(2), 0, 3000)
            .unwrap(); // A
        tree.add_node_at(test_uuid(4), test_uuid(2), test_uuid(2), 1, 4000)
            .unwrap(); // B
        tree.add_node_at(test_uuid(5), test_uuid(3), test_uuid(3), 0, 5000)
            .unwrap(); // C
        tree.add_node_at(test_uuid(6), test_uuid(3), test_uuid(3), 1, 6000)
            .unwrap(); // D

        let result = tree
            .remove_node(test_uuid(2), PruningMode::PromoteEarliest)
            .unwrap();

        assert_eq!(result.removed, test_uuid(2));
        assert_eq!(result.promoted, Some(test_uuid(3))); // A promoted
        assert!(result.repositioned.contains(&test_uuid(4))); // B repositioned

        // A (test_uuid(3)) should now be under root at slot 0.
        let pos_a = tree.get_position(test_uuid(3)).unwrap();
        assert_eq!(pos_a.parent_user_id, Some(test_uuid(1)));
        assert_eq!(pos_a.position, 0);

        // B (test_uuid(4)) should have spilled into A's subtree.
        // A's direct slots are full (C and D), so B goes under C at slot 0.
        let parent_b = tree.get_parent(test_uuid(4)).unwrap().unwrap();
        let b_parent_id = parent_b.user_id;
        assert!(
            b_parent_id == test_uuid(5) || b_parent_id == test_uuid(6),
            "B should be placed under C or D (A's children), got {:?}",
            b_parent_id
        );
        // BFS order: C's slot 0 is checked first.
        assert_eq!(b_parent_id, test_uuid(5));

        // X should be gone.
        assert!(!tree.contains(test_uuid(2)));
    }

    // --- Pruning (HoldingTank) tests ---

    #[test]
    fn remove_leaf_to_holding_tank() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), 2000).unwrap();

        let result = tree
            .remove_node(test_uuid(2), PruningMode::HoldingTank)
            .unwrap();
        assert_eq!(result.removed, test_uuid(2));
        assert!(result.promoted.is_none());
        assert!(result.repositioned.is_empty());
        assert!(result.moved_to_tank.contains(&test_uuid(2)));
        assert!(!tree.contains(test_uuid(2)));

        let tank = tree.get_holding_tank(None);
        assert_eq!(tank.len(), 1);
        assert_eq!(tank[0].user_id, test_uuid(2));
    }

    fn tree_with_tanked_user() -> MatrixTree {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), 2000).unwrap();
        tree.remove_node(test_uuid(2), PruningMode::HoldingTank)
            .unwrap();
        tree
    }

    #[test]
    fn check_add_node_at_refuses_a_user_in_the_holding_tank() {
        let tree = tree_with_tanked_user();

        let result = tree.check_add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 1);

        assert_eq!(result, Err(TreeError::UserInHoldingTank(test_uuid(2))));
    }

    #[test]
    fn add_node_at_refuses_a_user_in_the_holding_tank() {
        let mut tree = tree_with_tanked_user();

        let result = tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 1, 3000);

        assert_eq!(result, Err(TreeError::UserInHoldingTank(test_uuid(2))));
        assert!(!tree.contains(test_uuid(2)));
        assert_eq!(tree.get_holding_tank(None).len(), 1);
    }

    #[test]
    fn add_node_refuses_a_user_in_the_holding_tank() {
        let mut tree = tree_with_tanked_user();

        let result = tree.add_node(test_uuid(2), test_uuid(1), 3000);

        assert_eq!(result, Err(TreeError::UserInHoldingTank(test_uuid(2))));
        assert!(!tree.contains(test_uuid(2)));
        assert_eq!(tree.get_holding_tank(None).len(), 1);
    }

    #[test]
    fn add_root_refuses_a_user_in_the_holding_tank() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.holding_tank.push(HoldingTankEntry {
            user_id: test_uuid(2),
            sponsor_user_id: None,
            enrolled_at: 0,
        });
        assert_eq!(tree.validate_restored(), Ok(()));

        let result = tree.add_root(test_uuid(2), 1000);

        assert_eq!(result, Err(TreeError::UserInHoldingTank(test_uuid(2))));
        assert!(!tree.contains(test_uuid(2)));
    }

    #[test]
    fn place_from_tank_refuses_a_nil_user_id() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.holding_tank.push(HoldingTankEntry {
            user_id: Uuid::nil(),
            sponsor_user_id: None,
            enrolled_at: 0,
        });
        assert_eq!(
            tree.validate_restored(),
            Err(SnapshotConsistencyError::HoldingTankUserNil { position: 0 })
        );

        assert_eq!(
            tree.place_from_tank(Uuid::nil(), test_uuid(1), 0),
            Err(TreeError::NilUserId)
        );
        assert_eq!(tree.holding_tank.len(), 1);
        assert!(!tree.arena.index.contains_key(&Uuid::nil()));
    }

    #[test]
    fn place_from_tank_still_places_a_tanked_user() {
        let mut tree = tree_with_tanked_user();

        tree.place_from_tank(test_uuid(2), test_uuid(1), 0).unwrap();

        assert!(tree.contains(test_uuid(2)));
        assert!(tree.get_holding_tank(None).is_empty());
    }

    #[test]
    fn remove_node_moves_subtree_to_holding_tank() {
        // root -> [node2]
        // node2 -> [node3, node4]
        // node3 -> [node5]
        // Remove node2: nodes 2, 3, 4, 5 all go to tank.
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 0, 2000)
            .unwrap();
        tree.add_node_at(test_uuid(3), test_uuid(2), test_uuid(2), 0, 3000)
            .unwrap();
        tree.add_node_at(test_uuid(4), test_uuid(2), test_uuid(2), 1, 4000)
            .unwrap();
        tree.add_node_at(test_uuid(5), test_uuid(3), test_uuid(3), 0, 5000)
            .unwrap();

        let result = tree
            .remove_node(test_uuid(2), PruningMode::HoldingTank)
            .unwrap();

        // 3 descendants + the node itself = 4 moved to tank.
        assert_eq!(result.moved_to_tank.len(), 4);
        assert!(!tree.contains(test_uuid(2)));
        assert!(!tree.contains(test_uuid(3)));
        assert!(!tree.contains(test_uuid(4)));
        assert!(!tree.contains(test_uuid(5)));

        let tank = tree.get_holding_tank(None);
        assert_eq!(tank.len(), 4);
    }

    #[test]
    fn holding_tank_preserves_sponsor() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), 2000).unwrap();
        tree.add_node(test_uuid(3), test_uuid(2), 3000).unwrap();

        // node3's sponsor is node2.
        tree.remove_node(test_uuid(3), PruningMode::HoldingTank)
            .unwrap();

        let tank = tree.get_holding_tank(None);
        assert_eq!(tank.len(), 1);
        assert_eq!(tank[0].sponsor_user_id, Some(test_uuid(2)));
    }

    #[test]
    fn holding_tank_preserves_enrolled_at() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), 2000).unwrap();

        tree.remove_node(test_uuid(2), PruningMode::HoldingTank)
            .unwrap();

        let tank = tree.get_holding_tank(None);
        assert_eq!(tank[0].enrolled_at, 2000);
    }

    #[test]
    fn remove_to_tank_clears_parent_slot() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 1, 2000)
            .unwrap();

        tree.remove_node(test_uuid(2), PruningMode::HoldingTank)
            .unwrap();

        let root_idx = tree.arena.resolve(test_uuid(1)).unwrap();
        let slots = tree.slots.get(&root_idx).unwrap();
        assert!(slots[1].is_none(), "slot 1 should be cleared after removal");
    }

    // --- place_from_tank tests ---

    #[test]
    fn place_from_tank_succeeds() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), 2000).unwrap();

        tree.remove_node(test_uuid(2), PruningMode::HoldingTank)
            .unwrap();
        tree.place_from_tank(test_uuid(2), test_uuid(1), 0).unwrap();

        assert!(tree.contains(test_uuid(2)));
        let parent = tree.get_parent(test_uuid(2)).unwrap().unwrap();
        assert_eq!(parent.user_id, test_uuid(1));
    }

    #[test]
    fn place_from_tank_removes_from_tank() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), 2000).unwrap();

        tree.remove_node(test_uuid(2), PruningMode::HoldingTank)
            .unwrap();
        assert_eq!(tree.get_holding_tank(None).len(), 1);

        tree.place_from_tank(test_uuid(2), test_uuid(1), 0).unwrap();
        assert!(tree.get_holding_tank(None).is_empty());
    }

    #[test]
    fn place_from_tank_restores_sponsor() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), 2000).unwrap();

        tree.remove_node(test_uuid(2), PruningMode::HoldingTank)
            .unwrap();
        tree.place_from_tank(test_uuid(2), test_uuid(1), 0).unwrap();

        let sponsor = tree.get_sponsor(test_uuid(2)).unwrap().unwrap();
        assert_eq!(sponsor.user_id, test_uuid(1));

        // Sponsor's sponsored list should contain the re-placed node.
        let sponsored = tree.get_sponsored(test_uuid(1)).unwrap();
        assert!(sponsored.iter().any(|n| n.user_id == test_uuid(2)));
    }

    #[test]
    fn place_from_tank_preserves_enrolled_at() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), 2000).unwrap();

        tree.remove_node(test_uuid(2), PruningMode::HoldingTank)
            .unwrap();
        tree.place_from_tank(test_uuid(2), test_uuid(1), 0).unwrap();

        let node = tree.get_node(test_uuid(2)).unwrap();
        assert_eq!(node.enrolled_at, 2000);
    }

    #[test]
    fn place_from_tank_user_not_in_tank_fails() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();

        let result = tree.place_from_tank(test_uuid(99), test_uuid(1), 0);
        assert!(matches!(result, Err(TreeError::UserNotInHoldingTank(_))));
    }

    #[test]
    fn place_from_tank_position_occupied_fails() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), 2000).unwrap();
        tree.add_node(test_uuid(3), test_uuid(1), 3000).unwrap();

        // Remove node3 to holding tank.
        tree.remove_node(test_uuid(3), PruningMode::HoldingTank)
            .unwrap();

        // Try to place at slot 0 where node2 is.
        let result = tree.place_from_tank(test_uuid(3), test_uuid(1), 0);
        assert!(matches!(result, Err(TreeError::PositionOccupied { .. })));
    }

    #[test]
    fn place_from_tank_invalid_position_fails() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), 2000).unwrap();

        tree.remove_node(test_uuid(2), PruningMode::HoldingTank)
            .unwrap();

        let result = tree.place_from_tank(test_uuid(2), test_uuid(1), 3);
        assert!(matches!(
            result,
            Err(TreeError::PositionBeyondWidth { position: 3, .. })
        ));
    }

    #[test]
    fn place_from_tank_parent_not_found_fails() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), 2000).unwrap();

        tree.remove_node(test_uuid(2), PruningMode::HoldingTank)
            .unwrap();

        let result = tree.place_from_tank(test_uuid(2), test_uuid(99), 0);
        assert!(matches!(result, Err(TreeError::UserNotFound(_))));
    }

    /// Nodes 2 and 4 in the holding tank, with 4 sponsored by 2, and node 3
    /// still under the root.
    fn tanked_sponsor_and_recruit() -> MatrixTree {
        let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 0).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), 1).unwrap();
        tree.add_node(test_uuid(3), test_uuid(1), 2).unwrap();
        tree.add_node(test_uuid(4), test_uuid(2), 3).unwrap();
        tree.remove_node(test_uuid(2), PruningMode::HoldingTank)
            .unwrap();
        tree
    }

    #[test]
    fn place_from_tank_refuses_a_recruit_whose_sponsor_is_in_the_tank() {
        let mut tree = tanked_sponsor_and_recruit();
        let before = serialized(&tree);

        let result = tree.place_from_tank(test_uuid(4), test_uuid(3), 0);

        assert_eq!(
            result,
            Err(TreeError::SponsorInHoldingTank {
                user_id: test_uuid(4),
                sponsor_id: test_uuid(2),
            })
        );
        assert_eq!(serialized(&tree), before);
        let tank: Vec<Uuid> = tree
            .get_holding_tank(None)
            .iter()
            .map(|e| e.user_id)
            .collect();
        assert_eq!(tank, vec![test_uuid(4), test_uuid(2)]);
    }

    #[test]
    fn place_from_tank_restores_a_recruit_placed_after_its_sponsor() {
        let mut tree = tanked_sponsor_and_recruit();

        tree.place_from_tank(test_uuid(2), test_uuid(1), 0).unwrap();
        tree.place_from_tank(test_uuid(4), test_uuid(3), 0).unwrap();

        let sponsor = tree.get_sponsor(test_uuid(4)).unwrap().unwrap();
        assert_eq!(sponsor.user_id, test_uuid(2));
        let recruits: Vec<Uuid> = tree
            .get_sponsored(test_uuid(2))
            .unwrap()
            .iter()
            .map(|n| n.user_id)
            .collect();
        assert_eq!(recruits, vec![test_uuid(4)]);
        assert_eq!(tree.validate_restored(), Ok(()));
    }

    #[test]
    fn place_from_tank_reports_an_occupied_slot_before_a_tanked_sponsor() {
        let mut tree = tanked_sponsor_and_recruit();
        let before = serialized(&tree);

        let result = tree.place_from_tank(test_uuid(4), test_uuid(1), 1);

        assert_eq!(
            result,
            Err(TreeError::PositionOccupied {
                user_id: test_uuid(1),
                position: 1,
            })
        );
        assert_eq!(serialized(&tree), before);
    }

    // --- get_holding_tank filter tests ---

    #[test]
    fn get_holding_tank_filters_by_sponsor() {
        // Build tree: root -> [A, B], A sponsors C, B sponsors D.
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 0, 2000)
            .unwrap(); // A
        tree.add_node_at(test_uuid(3), test_uuid(1), test_uuid(1), 1, 3000)
            .unwrap(); // B
        tree.add_node_at(test_uuid(4), test_uuid(2), test_uuid(2), 0, 4000)
            .unwrap(); // C, sponsored by A
        tree.add_node_at(test_uuid(5), test_uuid(3), test_uuid(3), 0, 5000)
            .unwrap(); // D, sponsored by B

        // Remove C and D to holding tank.
        tree.remove_node(test_uuid(4), PruningMode::HoldingTank)
            .unwrap();
        tree.remove_node(test_uuid(5), PruningMode::HoldingTank)
            .unwrap();

        // All entries.
        assert_eq!(tree.get_holding_tank(None).len(), 2);

        // Filter by sponsor A (test_uuid(2)): only C.
        let a_entries = tree.get_holding_tank(Some(test_uuid(2)));
        assert_eq!(a_entries.len(), 1);
        assert_eq!(a_entries[0].user_id, test_uuid(4));

        // Filter by sponsor B (test_uuid(3)): only D.
        let b_entries = tree.get_holding_tank(Some(test_uuid(3)));
        assert_eq!(b_entries.len(), 1);
        assert_eq!(b_entries[0].user_id, test_uuid(5));
    }

    #[test]
    fn get_holding_tank_unknown_sponsor_returns_empty() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), 2000).unwrap();

        tree.remove_node(test_uuid(2), PruningMode::HoldingTank)
            .unwrap();

        // Filter by a sponsor_id that doesn't exist in the tree.
        let entries = tree.get_holding_tank(Some(test_uuid(99)));
        assert!(
            entries.is_empty(),
            "unknown sponsor should return empty, got {} entries",
            entries.len()
        );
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
    fn a_snapshot_leaves_out_the_holding_tank_and_the_spillover() {
        let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 0, 2000)
            .unwrap();
        tree.add_node_at(test_uuid(3), test_uuid(1), test_uuid(1), 1, 3000)
            .unwrap();
        tree.remove_node(test_uuid(2), PruningMode::HoldingTank)
            .unwrap();
        assert_eq!(tree.get_holding_tank(None).len(), 1);

        let json = serde_json::to_value(&tree).unwrap();
        let restored: MatrixTree = serde_json::from_value(json.clone()).unwrap();

        let mut keys: Vec<&String> = json.as_object().unwrap().keys().collect();
        keys.sort();
        assert_eq!(keys, ["arena", "slots", "width"]);
        assert_eq!(restored.validate_restored(), Ok(()));
        assert!(restored.get_holding_tank(None).is_empty());
        assert_eq!(restored.spillover(), SpilloverDirection::BreadthFirst);
        assert!(restored.contains(test_uuid(3)));
    }

    #[test]
    fn holding_tank_removal_promotes_a_recruit_placed_outside_the_subtree() {
        let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 0).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), 1).unwrap();
        tree.add_node(test_uuid(3), test_uuid(1), 2).unwrap();
        // Sponsored by 2, placed under 3.
        tree.add_node_at(test_uuid(4), test_uuid(2), test_uuid(3), 0, 3)
            .unwrap();

        let under_2: Vec<_> = tree
            .get_downline(test_uuid(2), 0)
            .unwrap()
            .iter()
            .map(|n| n.user_id)
            .collect();
        assert!(
            !under_2.contains(&test_uuid(4)),
            "this test needs node 4 sponsored by 2 and placed outside its subtree"
        );
        let before = tree.get_sponsor(test_uuid(4)).unwrap().unwrap();
        assert_eq!(before.user_id, test_uuid(2));

        tree.remove_node(test_uuid(2), PruningMode::HoldingTank)
            .unwrap();

        assert_eq!(tree.validate_restored(), Ok(()));
        let sponsor = tree.get_sponsor(test_uuid(4)).unwrap().unwrap();
        assert_eq!(sponsor.user_id, test_uuid(1));
    }

    #[test]
    fn place_from_tank_leaves_a_responsored_recruit_with_its_new_sponsor() {
        let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 0).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), 1).unwrap();
        tree.add_node(test_uuid(3), test_uuid(1), 2).unwrap();
        // Sponsored by 2, placed under 3.
        tree.add_node_at(test_uuid(4), test_uuid(2), test_uuid(3), 0, 3)
            .unwrap();

        let result = tree
            .remove_node(test_uuid(2), PruningMode::HoldingTank)
            .unwrap();
        assert_eq!(
            result.responsored,
            vec![Responsored {
                user_id: test_uuid(4),
                new_sponsor_id: test_uuid(1),
            }]
        );

        tree.place_from_tank(test_uuid(2), test_uuid(1), 0).unwrap();

        let sponsor = tree.get_sponsor(test_uuid(4)).unwrap().unwrap();
        assert_eq!(sponsor.user_id, test_uuid(1));
        let recruits: Vec<Uuid> = tree
            .get_sponsored(test_uuid(2))
            .unwrap()
            .iter()
            .map(|n| n.user_id)
            .collect();
        assert!(
            !recruits.contains(&test_uuid(4)),
            "get_sponsored(2) returned {recruits:?}"
        );
        assert_eq!(tree.validate_restored(), Ok(()));
    }

    /// Root 1, with 2 under it and 3 under 2. Node 4 is sponsored by 2 but
    /// placed under 1, and node 5 is sponsored by 3 but placed under 4.
    fn tree_with_recruits_outside_a_subtree() -> MatrixTree {
        let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 0).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), 1).unwrap();
        tree.add_node(test_uuid(3), test_uuid(2), 2).unwrap();
        tree.add_node_at(test_uuid(4), test_uuid(2), test_uuid(1), 1, 3)
            .unwrap();
        tree.add_node_at(test_uuid(5), test_uuid(3), test_uuid(4), 0, 4)
            .unwrap();
        tree
    }

    #[test]
    fn holding_tank_removal_reports_moved_recruits_in_breadth_first_order() {
        // Removal is destructive, so each iteration builds its own tree.
        for _ in 0..256 {
            let mut tree = tree_with_recruits_outside_a_subtree();

            let result = tree
                .remove_node(test_uuid(2), PruningMode::HoldingTank)
                .unwrap();

            let moved: Vec<Uuid> = result.responsored.iter().map(|r| r.user_id).collect();
            assert_eq!(moved, vec![test_uuid(4), test_uuid(5)]);
        }
    }

    #[test]
    fn holding_tank_removal_appends_recruits_to_the_new_sponsor_in_breadth_first_order() {
        // Removal is destructive, so each iteration builds its own tree.
        for _ in 0..256 {
            let mut tree = tree_with_recruits_outside_a_subtree();

            tree.remove_node(test_uuid(2), PruningMode::HoldingTank)
                .unwrap();

            let sponsored: Vec<Uuid> = tree
                .get_sponsored(test_uuid(1))
                .unwrap()
                .iter()
                .map(|n| n.user_id)
                .collect();
            assert_eq!(sponsored, vec![test_uuid(4), test_uuid(5)]);
        }
    }

    #[test]
    fn holding_tank_removal_reports_the_breadth_first_sponsorless_recruiter() {
        // Removal is destructive, so each iteration builds its own tree.
        for _ in 0..256 {
            let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
            tree.add_root(test_uuid(1), 0).unwrap();
            // Nodes 3 and 5 go to the tank and lose their sponsors, so both
            // come back carrying none.
            tree.add_node(test_uuid(2), test_uuid(1), 1).unwrap();
            tree.add_node(test_uuid(3), test_uuid(2), 2).unwrap();
            tree.add_node(test_uuid(6), test_uuid(1), 3).unwrap();
            tree.add_node(test_uuid(5), test_uuid(6), 4).unwrap();
            tree.remove_node(test_uuid(3), PruningMode::HoldingTank)
                .unwrap();
            tree.remove_node(test_uuid(2), PruningMode::PromoteEarliest)
                .unwrap();
            tree.remove_node(test_uuid(5), PruningMode::HoldingTank)
                .unwrap();
            tree.remove_node(test_uuid(6), PruningMode::PromoteEarliest)
                .unwrap();
            tree.place_from_tank(test_uuid(3), test_uuid(1), 0).unwrap();
            tree.place_from_tank(test_uuid(5), test_uuid(3), 0).unwrap();
            // Each has a recruit outside the subtree a removal of 3 takes.
            tree.add_node_at(test_uuid(7), test_uuid(3), test_uuid(1), 1, 5)
                .unwrap();
            tree.add_node_at(test_uuid(8), test_uuid(5), test_uuid(7), 0, 6)
                .unwrap();

            let err = tree
                .remove_node(test_uuid(3), PruningMode::HoldingTank)
                .unwrap_err();

            assert_eq!(
                err,
                TreeError::SponsorlessWithRecruits {
                    user_id: test_uuid(3),
                    surviving_sponsored: 1,
                }
            );
        }
    }

    #[test]
    fn holding_tank_removal_reports_every_recruit_it_moved() {
        let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 0).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), 1).unwrap();
        tree.add_node(test_uuid(3), test_uuid(2), 2).unwrap();
        // Two survivors, sponsored from inside the subtree the tank removes.
        tree.add_node_at(test_uuid(4), test_uuid(2), test_uuid(1), 1, 3)
            .unwrap();
        tree.add_node_at(test_uuid(5), test_uuid(3), test_uuid(4), 0, 4)
            .unwrap();

        let result = tree
            .remove_node(test_uuid(2), PruningMode::HoldingTank)
            .unwrap();

        let mut moved = result.responsored.clone();
        moved.sort_by_key(|r| r.user_id);
        assert_eq!(
            moved,
            vec![
                Responsored {
                    user_id: test_uuid(4),
                    new_sponsor_id: test_uuid(1),
                },
                Responsored {
                    user_id: test_uuid(5),
                    new_sponsor_id: test_uuid(1),
                },
            ],
            "holding tank removal must report every recruit the subtree lost"
        );
    }

    #[test]
    fn promote_earliest_removal_reports_the_recruit_it_moved() {
        let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 0).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), 1).unwrap();
        tree.add_node_at(test_uuid(3), test_uuid(2), test_uuid(1), 1, 2)
            .unwrap();

        let result = tree
            .remove_node(test_uuid(2), PruningMode::PromoteEarliest)
            .unwrap();

        assert_eq!(
            result.responsored,
            vec![Responsored {
                user_id: test_uuid(3),
                new_sponsor_id: test_uuid(1),
            }]
        );
    }

    #[test]
    fn holding_tank_removal_walks_a_sponsor_chain_inside_the_removed_set() {
        let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 0).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), 1).unwrap();
        tree.add_node(test_uuid(3), test_uuid(2), 2).unwrap();
        // Sponsored by 3, placed outside 2's subtree, so it survives a tank
        // removal that takes both 2 and 3.
        tree.add_node_at(test_uuid(4), test_uuid(3), test_uuid(1), 1, 3)
            .unwrap();

        let removed_subtree: Vec<_> = tree
            .get_downline(test_uuid(2), 0)
            .unwrap()
            .iter()
            .map(|n| n.user_id)
            .collect();
        assert!(
            removed_subtree.contains(&test_uuid(3)),
            "this test needs 3 inside the removed subtree so the walk has two hops"
        );
        assert!(
            !removed_subtree.contains(&test_uuid(4)),
            "this test needs 4 outside it so 4 survives"
        );

        tree.remove_node(test_uuid(2), PruningMode::HoldingTank)
            .unwrap();

        assert_eq!(tree.validate_restored(), Ok(()));
        let sponsor = tree.get_sponsor(test_uuid(4)).unwrap().unwrap();
        assert_eq!(
            sponsor.user_id,
            test_uuid(1),
            "4's sponsor and its sponsor both died, so the walk goes two hops"
        );

        let entry_for_3 = tree
            .get_holding_tank(None)
            .into_iter()
            .find(|e| e.user_id == test_uuid(3))
            .expect("3 should be in the tank");
        assert_eq!(
            entry_for_3.sponsor_user_id,
            Some(test_uuid(2)),
            "the repair must not rewrite what a tank entry records"
        );
    }

    #[test]
    fn a_refused_removal_leaves_the_tree_untouched() {
        let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 0).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), 1).unwrap();
        tree.add_node(test_uuid(3), test_uuid(2), 2).unwrap();
        tree.remove_node(test_uuid(3), PruningMode::HoldingTank)
            .unwrap();
        tree.remove_node(test_uuid(2), PruningMode::PromoteEarliest)
            .unwrap();
        tree.place_from_tank(test_uuid(3), test_uuid(1), 1).unwrap();
        tree.add_node(test_uuid(4), test_uuid(3), 4).unwrap();

        let parent_before = tree.get_parent(test_uuid(4)).unwrap().unwrap().user_id;

        tree.remove_node(test_uuid(3), PruningMode::PromoteEarliest)
            .unwrap_err();

        assert_eq!(tree.validate_restored(), Ok(()));
        assert!(tree.contains(test_uuid(3)));
        assert!(tree.contains(test_uuid(4)));
        assert_eq!(
            tree.get_parent(test_uuid(4)).unwrap().unwrap().user_id,
            parent_before
        );
        assert_eq!(
            tree.get_sponsor(test_uuid(4)).unwrap().unwrap().user_id,
            test_uuid(3)
        );
    }

    #[test]
    fn removing_a_sponsorless_node_with_recruits_is_refused() {
        let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 0).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), 1).unwrap();
        tree.add_node(test_uuid(3), test_uuid(2), 2).unwrap();

        // 3 sits in the tank while its sponsor leaves, so it comes back with
        // no sponsor at all despite not being the root.
        tree.remove_node(test_uuid(3), PruningMode::HoldingTank)
            .unwrap();
        tree.remove_node(test_uuid(2), PruningMode::PromoteEarliest)
            .unwrap();
        tree.place_from_tank(test_uuid(3), test_uuid(1), 1).unwrap();
        assert!(
            tree.get_sponsor(test_uuid(3)).unwrap().is_none(),
            "this test needs node 3 back in the tree carrying no sponsor"
        );

        tree.add_node(test_uuid(4), test_uuid(3), 4).unwrap();

        let err = tree
            .remove_node(test_uuid(3), PruningMode::PromoteEarliest)
            .unwrap_err();

        assert_eq!(
            err,
            TreeError::SponsorlessWithRecruits {
                user_id: test_uuid(3),
                surviving_sponsored: 1,
            }
        );
    }

    #[test]
    fn promote_earliest_leaf_removal_promotes_recruits_to_the_grandsponsor() {
        let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 0).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), 1).unwrap();
        // Placed under the root, sponsored by 2.
        tree.add_node_at(test_uuid(3), test_uuid(2), test_uuid(1), 1, 2)
            .unwrap();

        assert!(
            tree.get_node(test_uuid(2)).unwrap().children.is_empty(),
            "this test needs node 2 to be a leaf so detach_and_tombstone runs"
        );
        let before = tree.get_sponsor(test_uuid(3)).unwrap().unwrap();
        assert_eq!(before.user_id, test_uuid(2));

        tree.remove_node(test_uuid(2), PruningMode::PromoteEarliest)
            .unwrap();

        assert_eq!(tree.validate_restored(), Ok(()));
        let sponsor = tree.get_sponsor(test_uuid(3)).unwrap().unwrap();
        assert_eq!(sponsor.user_id, test_uuid(1));
    }

    #[test]
    fn promote_earliest_with_children_promotes_recruits_to_the_grandsponsor() {
        let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 0).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), 1).unwrap();
        // Inside node 2's subtree.
        tree.add_node(test_uuid(3), test_uuid(2), 2).unwrap();
        // Sponsored by 2, placed under the root, so it survives the removal.
        tree.add_node_at(test_uuid(4), test_uuid(2), test_uuid(1), 1, 3)
            .unwrap();

        assert!(
            !tree.get_node(test_uuid(2)).unwrap().children.is_empty(),
            "this test needs node 2 to have a child so the promote branch runs"
        );
        let before = tree.get_sponsor(test_uuid(4)).unwrap().unwrap();
        assert_eq!(before.user_id, test_uuid(2));

        tree.remove_node(test_uuid(2), PruningMode::PromoteEarliest)
            .unwrap();

        assert_eq!(tree.validate_restored(), Ok(()));
        let sponsor = tree.get_sponsor(test_uuid(4)).unwrap().unwrap();
        assert_eq!(sponsor.user_id, test_uuid(1));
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
    fn add_node_refuses_a_nil_user_id() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();

        assert_eq!(
            tree.add_node(Uuid::nil(), test_uuid(1), 2000),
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

    /// The tree's serialized form, for comparing before and after a call that
    /// must change nothing.
    fn serialized(tree: &MatrixTree) -> serde_json::Value {
        serde_json::to_value(tree).unwrap()
    }

    /// Node 3 back under the root with no sponsor, recruiting node 4 below it.
    fn sponsorless_recruiter() -> MatrixTree {
        let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 0).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), 1).unwrap();
        tree.add_node(test_uuid(3), test_uuid(2), 2).unwrap();
        tree.remove_node(test_uuid(3), PruningMode::HoldingTank)
            .unwrap();
        tree.remove_node(test_uuid(2), PruningMode::PromoteEarliest)
            .unwrap();
        tree.place_from_tank(test_uuid(3), test_uuid(1), 1).unwrap();
        tree.add_node(test_uuid(4), test_uuid(3), 4).unwrap();
        tree
    }

    #[test]
    fn check_remove_node_refuses_the_root_and_changes_nothing() {
        let (tree, _) = matrix_pair();
        let before = serialized(&tree);

        for mode in [PruningMode::PromoteEarliest, PruningMode::HoldingTank] {
            assert_eq!(
                tree.check_remove_node(test_uuid(1), mode),
                Err(TreeError::CannotRemoveRoot)
            );
        }
        assert_eq!(serialized(&tree), before);
    }

    #[test]
    fn check_remove_node_refuses_an_unknown_user_and_changes_nothing() {
        let (tree, _) = matrix_pair();
        let before = serialized(&tree);

        for mode in [PruningMode::PromoteEarliest, PruningMode::HoldingTank] {
            assert_eq!(
                tree.check_remove_node(test_uuid(99), mode),
                Err(TreeError::UserNotFound(test_uuid(99)))
            );
        }
        assert_eq!(serialized(&tree), before);
    }

    #[test]
    fn check_remove_node_refuses_a_sponsorless_recruiter_and_changes_nothing() {
        let tree = sponsorless_recruiter();
        let before = serialized(&tree);

        assert_eq!(
            tree.check_remove_node(test_uuid(3), PruningMode::PromoteEarliest),
            Err(TreeError::SponsorlessWithRecruits {
                user_id: test_uuid(3),
                surviving_sponsored: 1,
            })
        );
        assert_eq!(serialized(&tree), before);
    }

    #[test]
    fn check_remove_node_passes_a_sponsorless_recruiter_whose_recruits_leave_with_it() {
        let tree = sponsorless_recruiter();
        let before = serialized(&tree);

        assert_eq!(
            tree.check_remove_node(test_uuid(3), PruningMode::HoldingTank),
            Ok(())
        );
        assert_eq!(serialized(&tree), before);
    }

    #[test]
    fn check_remove_node_refuses_a_sponsor_cycle_and_changes_nothing() {
        let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 0).unwrap();
        tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 0, 1)
            .unwrap();
        tree.add_node_at(test_uuid(3), test_uuid(1), test_uuid(1), 1, 2)
            .unwrap();
        let root = tree.arena.resolve(test_uuid(1)).unwrap();
        let a = tree.arena.resolve(test_uuid(2)).unwrap();
        let b = tree.arena.resolve(test_uuid(3)).unwrap();
        // Two siblings sponsoring each other.
        tree.arena.nodes[a.0].sponsor = Some(b);
        tree.arena.nodes[b.0].sponsor = Some(a);
        tree.arena.nodes[a.0].sponsored = vec![b];
        tree.arena.nodes[b.0].sponsored = vec![a];
        tree.arena.nodes[root.0].sponsored.clear();
        let before = serialized(&tree);

        assert_eq!(
            tree.check_remove_node(test_uuid(2), PruningMode::PromoteEarliest),
            Err(TreeError::SponsorCycle {
                user_id: test_uuid(2),
                bound: 3,
            })
        );
        assert_eq!(serialized(&tree), before);
    }

    #[test]
    fn a_passing_check_remove_node_changes_nothing() {
        let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 0).unwrap();
        tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 0, 1)
            .unwrap();
        tree.add_node_at(test_uuid(3), test_uuid(2), test_uuid(2), 0, 2)
            .unwrap();
        let before = serialized(&tree);

        for mode in [PruningMode::PromoteEarliest, PruningMode::HoldingTank] {
            assert_eq!(tree.check_remove_node(test_uuid(2), mode), Ok(()));
        }
        assert_eq!(serialized(&tree), before);
    }

    /// root(1) -> X(2); X -> A(3), B(4); A -> C(5), D(6). A's slots are full.
    fn spillover_promotion_tree() -> MatrixTree {
        let mut tree = MatrixTree::new(2, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 0, 2000)
            .unwrap();
        tree.add_node_at(test_uuid(3), test_uuid(2), test_uuid(2), 0, 3000)
            .unwrap();
        tree.add_node_at(test_uuid(4), test_uuid(2), test_uuid(2), 1, 4000)
            .unwrap();
        tree.add_node_at(test_uuid(5), test_uuid(3), test_uuid(3), 0, 5000)
            .unwrap();
        tree.add_node_at(test_uuid(6), test_uuid(3), test_uuid(3), 1, 6000)
            .unwrap();
        tree
    }

    fn relocation(user: u8, parent: u8, position: u8, depth: u32) -> Relocation {
        Relocation {
            user_id: test_uuid(user),
            parent_id: test_uuid(parent),
            position,
            depth,
        }
    }

    /// Each live node's parent, slot and depth, keyed by user.
    fn placements(tree: &MatrixTree) -> HashMap<Uuid, (Option<Uuid>, usize, u32)> {
        let root = tree.arena.node(tree.arena.root.unwrap()).user_id;
        std::iter::once(root)
            .chain(
                tree.get_downline(root, 0)
                    .unwrap()
                    .iter()
                    .map(|n| n.user_id),
            )
            .map(|u| {
                let p = tree.get_position(u).unwrap();
                (u, (p.parent_user_id, p.position, p.depth))
            })
            .collect()
    }

    /// The survivors whose placement differs between two whole-tree walks,
    /// sorted by user.
    fn walk_diff(
        before: &HashMap<Uuid, (Option<Uuid>, usize, u32)>,
        after: &HashMap<Uuid, (Option<Uuid>, usize, u32)>,
    ) -> Vec<Relocation> {
        let mut moved: Vec<Relocation> = after
            .iter()
            .filter(|(user, now)| before.get(*user) != Some(*now))
            .map(|(user, (parent, position, depth))| Relocation {
                user_id: *user,
                parent_id: parent.expect("only the root has no parent"),
                position: *position as u8,
                depth: *depth,
            })
            .collect();
        moved.sort_by_key(|r| r.user_id);
        moved
    }

    #[test]
    fn promote_earliest_reports_every_moved_survivor_in_breadth_first_order() {
        let mut tree = spillover_promotion_tree();

        let result = tree
            .remove_node(test_uuid(2), PruningMode::PromoteEarliest)
            .unwrap();

        // A takes X's slot. B spills under C. C and D move up a level.
        assert_eq!(
            result.relocated,
            vec![
                relocation(3, 1, 0, 1),
                relocation(5, 3, 0, 2),
                relocation(6, 3, 1, 2),
                relocation(4, 5, 0, 3),
            ]
        );
    }

    #[test]
    fn promote_earliest_relocations_match_a_whole_tree_walk() {
        let mut tree = spillover_promotion_tree();
        let before = placements(&tree);

        let result = tree
            .remove_node(test_uuid(2), PruningMode::PromoteEarliest)
            .unwrap();

        let mut reported = result.relocated.clone();
        reported.sort_by_key(|r| r.user_id);
        assert_eq!(reported, walk_diff(&before, &placements(&tree)));
    }

    #[test]
    fn promote_earliest_leaves_out_a_survivor_whose_placement_did_not_change() {
        // root(1) -> R(2); R -> P(3), S(4); S -> T(5). S lands under P at the
        // depth it had, so T keeps its parent, slot and depth.
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node_at(test_uuid(2), test_uuid(1), test_uuid(1), 0, 2000)
            .unwrap();
        tree.add_node_at(test_uuid(3), test_uuid(2), test_uuid(2), 0, 3000)
            .unwrap();
        tree.add_node_at(test_uuid(4), test_uuid(2), test_uuid(2), 1, 4000)
            .unwrap();
        tree.add_node_at(test_uuid(5), test_uuid(4), test_uuid(4), 0, 5000)
            .unwrap();

        let result = tree
            .remove_node(test_uuid(2), PruningMode::PromoteEarliest)
            .unwrap();

        assert_eq!(
            result.relocated,
            vec![relocation(3, 1, 0, 1), relocation(4, 3, 0, 2)]
        );
    }

    #[test]
    fn a_promote_earliest_leaf_removal_reports_no_relocations() {
        let (mut tree, _) = matrix_pair();

        let result = tree
            .remove_node(test_uuid(2), PruningMode::PromoteEarliest)
            .unwrap();

        assert!(result.relocated.is_empty());
    }

    #[test]
    fn a_holding_tank_removal_reports_no_relocations() {
        let mut tree = spillover_promotion_tree();

        let result = tree
            .remove_node(test_uuid(2), PruningMode::HoldingTank)
            .unwrap();

        assert!(result.relocated.is_empty());
    }

    #[test]
    fn user_ids_leaves_out_a_holding_tank_entry() {
        let mut tree = MatrixTree::new(3, SpilloverDirection::BreadthFirst).unwrap();
        tree.add_root(test_uuid(1), 1000).unwrap();
        tree.add_node(test_uuid(2), test_uuid(1), 2000).unwrap();
        tree.remove_node(test_uuid(2), PruningMode::HoldingTank)
            .unwrap();
        assert_eq!(tree.get_holding_tank(None).len(), 1);

        assert_eq!(tree.user_ids(), vec![test_uuid(1)]);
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
    fn change_tree_check_new_user_refuses_a_tanked_user() {
        let tree = tree_with_tanked_user();
        assert_eq!(
            tree.check_new_user(test_uuid(2)),
            Err(TreeError::UserInHoldingTank(test_uuid(2)))
        );
        assert_eq!(tree.check_new_user(test_uuid(3)), Ok(()));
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
