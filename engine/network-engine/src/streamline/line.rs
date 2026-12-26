//! The people of one stream, from the top down.

use serde::{Deserialize, Deserializer, Serialize, Serializer};
use uuid::Uuid;

use super::reads::SeatState;
use crate::snapshot::SnapshotConsistencyError;
use crate::tree::arena::Arena;
use crate::tree::change::ChangeTree;
use crate::tree::change::journal::Journal;
use crate::tree::error::TreeError;
use crate::tree::node::{Node, NodeIndex};
use crate::tree::unilevel::UnilevelTree;

/// One stream's people, each linked to the person above and the person below.
#[derive(Debug)]
pub struct Line {
    /// The depths in here go out of date when a person leaves. Returning this
    /// tree or one of its nodes would let a caller read them.
    tree: UnilevelTree,
    /// Set when this line was read with a depth that was not counted from the top.
    read_fault: Option<SnapshotConsistencyError>,
}

/// The prior values of one line.
pub(super) struct LineJournal(Journal);

/// The people on either side of someone who left.
pub(super) struct Neighbors {
    pub(super) above: Option<Uuid>,
    pub(super) below: Option<Uuid>,
}

impl Line {
    /// Creates a line with nobody in it.
    pub(super) fn new() -> Self {
        Line {
            tree: UnilevelTree::new(),
            read_fault: None,
        }
    }

    /// Returns a copy of the tree with every depth counted from the top.
    pub fn numbered(&self) -> UnilevelTree {
        let mut tree = self.tree.clone();
        number(tree.arena_mut());
        tree
    }

    /// Returns a numbered copy of the tree, or the first fault in it.
    pub(super) fn checked(&self) -> Result<UnilevelTree, SnapshotConsistencyError> {
        if let Some(fault) = &self.read_fault {
            return Err(fault.clone());
        }
        let tree = self.numbered();
        tree.validate_restored()?;
        Ok(tree)
    }

    /// Returns true if the person is in the line.
    pub fn contains(&self, user_id: Uuid) -> bool {
        self.tree.contains(user_id)
    }

    /// Returns everyone in the line, in no set order.
    pub fn user_ids(&self) -> Vec<Uuid> {
        self.tree.user_ids()
    }

    /// Returns how many people are in the line.
    pub(super) fn member_count(&self) -> usize {
        self.tree.arena().index.len()
    }

    /// Returns everyone in the line, from the top down.
    pub(super) fn seats(&self) -> impl Iterator<Item = SeatState> + '_ {
        self.seats_from(self.tree.arena().root)
    }

    /// Returns the person in `slot` and everyone below them, nearest first.
    fn seats_from(&self, slot: Option<NodeIndex>) -> impl Iterator<Item = SeatState> + '_ {
        let nodes = &self.tree.arena().nodes;
        std::iter::successors(slot, |slot| nodes[slot.0].children.first().copied())
            .map(|slot| seat(&nodes[slot.0]))
    }

    /// Returns how many people are above this person.
    pub(super) fn position(&self, user_id: Uuid) -> Result<usize, TreeError> {
        Ok(self.tree.get_upline(user_id, 0)?.len())
    }

    /// Returns the person directly above this one.
    pub(crate) fn get_parent(&self, user_id: Uuid) -> Result<Option<SeatState>, TreeError> {
        Ok(self.tree.get_parent(user_id)?.map(seat))
    }

    /// Returns this person's sponsor inside the line.
    pub(crate) fn get_sponsor(&self, user_id: Uuid) -> Result<Option<SeatState>, TreeError> {
        Ok(self.tree.get_sponsor(user_id)?.map(seat))
    }

    /// Returns everyone below this person, nearest first.
    pub(super) fn below(&self, user_id: Uuid) -> Result<Vec<SeatState>, TreeError> {
        let arena = self.tree.arena();
        let slot = arena.resolve(user_id)?;
        let next = arena.node(slot).children.first().copied();
        Ok(self.seats_from(next).collect())
    }

    /// Seats the first person.
    pub(super) fn add_root(&mut self, user_id: Uuid, enrolled_at: i64) -> Result<(), TreeError> {
        self.tree.add_root(user_id, enrolled_at).map(drop)
    }

    /// Seats a person directly below `parent_id`.
    pub(super) fn add_node(
        &mut self,
        user_id: Uuid,
        parent_id: Uuid,
        sponsor_id: Uuid,
        enrolled_at: i64,
    ) -> Result<(), TreeError> {
        self.tree
            .add_node(user_id, parent_id, sponsor_id, enrolled_at)
            .map(drop)
    }

    /// Removes the last person, unless they are also the first.
    pub(super) fn remove_node(&mut self, user_id: Uuid) -> Result<(), TreeError> {
        self.tree.remove_node(user_id).map(drop)
    }

    /// Removes the last person.
    pub(super) fn remove_node_allowing_root(&mut self, user_id: Uuid) -> Result<(), TreeError> {
        self.tree.remove_node_allowing_root(user_id).map(drop)
    }

    /// Starts a journal for one change set.
    pub(super) fn start_journal(&self) -> LineJournal {
        LineJournal(Journal::start(self.tree.arena()))
    }

    /// Puts back everything `journal` recorded.
    pub(super) fn restore(&mut self, journal: LineJournal) {
        journal.0.restore(&mut self.tree);
    }

    /// Seats a person below `last`, who is the last person in the line.
    pub(super) fn append(
        &mut self,
        journal: &mut LineJournal,
        last: Option<Uuid>,
        user_id: Uuid,
        enrolled_at: i64,
    ) {
        let j = &mut journal.0;
        let arena = self.tree.arena_mut();
        let above = last.map(|user| arena.index[&user]);
        let seat = j.alloc(
            arena,
            Node {
                user_id,
                parent: above,
                children: Vec::new(),
                sponsor: above,
                sponsored: Vec::new(),
                depth: 0,
                enrolled_at,
            },
        );
        match above {
            Some(slot) => {
                let node = j.node_mut(arena, slot);
                node.children.push(seat);
                node.sponsored.push(seat);
            }
            None => j.set_root(arena, Some(seat)),
        }
        j.set_index(arena, user_id, Some(seat));
    }

    /// Takes a person out of the line and joins the people on either side.
    pub(super) fn close_gap(&mut self, journal: &mut LineJournal, user_id: Uuid) -> Neighbors {
        let j = &mut journal.0;
        let arena = self.tree.arena_mut();
        let seat = arena.index[&user_id];
        let above = arena.node(seat).parent;
        let below = arena.node(seat).children.first().copied();

        match above {
            Some(slot) => {
                let node = j.node_mut(arena, slot);
                node.children = below.into_iter().collect();
                node.sponsored = below.into_iter().collect();
            }
            None => j.set_root(arena, below),
        }
        if let Some(slot) = below {
            let node = j.node_mut(arena, slot);
            node.parent = above;
            node.sponsor = above;
        }
        let neighbors = Neighbors {
            above: above.map(|slot| arena.node(slot).user_id),
            below: below.map(|slot| arena.node(slot).user_id),
        };
        j.set_index(arena, user_id, None);
        j.tombstone(arena, seat);
        neighbors
    }

    /// Damages the line for a test.
    #[cfg(test)]
    pub(super) fn damage(&mut self, edit: impl FnOnce(&mut Arena)) {
        edit(self.tree.arena_mut());
    }
}

impl Serialize for Line {
    fn serialize<S: Serializer>(&self, serializer: S) -> Result<S::Ok, S::Error> {
        self.numbered().serialize(serializer)
    }
}

impl<'de> Deserialize<'de> for Line {
    fn deserialize<D: Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
        let tree = UnilevelTree::deserialize(deserializer)?;
        let mut line = Line {
            tree,
            read_fault: None,
        };
        let depths = |tree: &UnilevelTree| -> Vec<u32> {
            tree.arena().nodes.iter().map(|node| node.depth).collect()
        };
        // Checked before anything can change the tree or number it again.
        if depths(&line.tree) != depths(&line.numbered()) {
            line.read_fault = line.tree.validate_restored().err();
        }
        Ok(line)
    }
}

fn seat(node: &Node) -> SeatState {
    SeatState {
        user_id: node.user_id,
        enrolled_at: node.enrolled_at,
    }
}

/// Sets every depth to the number of people above.
fn number(arena: &mut Arena) {
    for node in &mut arena.nodes {
        node.depth = 0;
    }
    let mut seen = vec![false; arena.nodes.len()];
    let mut climbed = Vec::new();
    for start in 0..arena.nodes.len() {
        let mut next = Some(start);
        // A damaged tree can hold a loop, or a parent that does not exist.
        while let Some(slot) = next.filter(|&slot| seen.get(slot) == Some(&false)) {
            seen[slot] = true;
            climbed.push(slot);
            next = arena.nodes[slot].parent.map(|parent| parent.0);
        }
        let above = next.and_then(|slot| arena.nodes.get(slot));
        let first = above.map_or(0, |node| node.depth + 1);
        for (depth, slot) in (first..).zip(climbed.drain(..).rev()) {
            arena.nodes[slot].depth = depth;
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn u(n: u128) -> Uuid {
        Uuid::from_u128(n)
    }

    /// People 1 to `people`, from the top down.
    fn line_of(people: u128) -> Line {
        let mut line = Line::new();
        let mut journal = line.start_journal();
        for n in 1..=people {
            let last = (n > 1).then(|| u(n - 1));
            line.append(&mut journal, last, u(n), n as i64);
        }
        line
    }

    /// People 2, 4 and 5, after 1, 3 and 6 have left.
    fn after_three_leave() -> Line {
        let mut line = line_of(6);
        let mut journal = line.start_journal();
        for n in [1, 3, 6] {
            line.close_gap(&mut journal, u(n));
        }
        line
    }

    #[test]
    fn every_depth_a_line_gives_out_counts_from_the_top() {
        let mut line = after_three_leave();
        for (slot, node) in line.tree.arena_mut().nodes.iter_mut().enumerate() {
            node.depth = 40 - slot as u32;
        }
        let saved: UnilevelTree =
            serde_json::from_value(serde_json::to_value(&line).unwrap()).unwrap();

        for (position, person) in [2, 4, 5].into_iter().enumerate() {
            let person = u(person);
            assert_eq!(line.position(person), Ok(position));
            assert_eq!(line.below(person).unwrap().len(), 2 - position);
            for tree in [&line.numbered(), &line.checked().unwrap(), &saved] {
                let depth = tree.get_position(person).unwrap().depth;
                assert_eq!(depth as usize, position, "{person}");
            }
        }
    }

    #[test]
    fn a_line_read_with_a_missing_parent_or_a_loop_is_refused() {
        for (name, parents, depth) in [
            ("a parent past the last slot", [0, 99], 1),
            ("two people above each other", [2, 1], 1),
            ("a loop at the deepest depth", [2, 1], u32::MAX),
        ] {
            let mut json = serde_json::to_value(line_of(3)).unwrap();
            for (slot, parent) in [1, 2].into_iter().zip(parents) {
                json["arena"]["nodes"][slot]["parent"] = serde_json::json!(parent);
                json["arena"]["nodes"][slot]["depth"] = serde_json::json!(depth);
            }

            let line: Line = serde_json::from_value(json).unwrap();

            assert!(line.checked().is_err(), "{name}");
        }
    }

    #[test]
    fn a_line_read_with_a_wrong_depth_is_refused_even_after_a_change() {
        let mut json = serde_json::to_value(after_three_leave()).unwrap();
        // Slot 4 holds person 5.
        json["arena"]["nodes"][4]["depth"] = serde_json::json!(1);
        let mut line: Line = serde_json::from_value(json).unwrap();
        let refused = Err(SnapshotConsistencyError::NodeDepthMismatch {
            slot: 4,
            user_id: u(5),
            depth: 1,
            parent_slot: 3,
            parent_depth: 1,
        });
        assert_eq!(line.checked().map(drop), refused);

        let mut journal = line.start_journal();
        line.close_gap(&mut journal, u(5));

        assert_eq!(line.checked().map(drop), refused);
    }

    #[test]
    fn a_leave_records_only_the_leaver_and_the_people_next_to_them() {
        let mut line = line_of(50);
        for (leaver, slots) in [(1, vec![0, 1]), (25, vec![23, 24, 25]), (50, vec![48, 49])] {
            let mut journal = line.start_journal();

            line.close_gap(&mut journal, u(leaver));

            let mut recorded: Vec<usize> = journal.0.recorded_nodes().map(|slot| slot.0).collect();
            recorded.sort_unstable();
            assert_eq!(recorded, slots, "person {leaver}");
            line.restore(journal);
        }
    }
}
