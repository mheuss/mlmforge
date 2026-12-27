use serde::{Deserialize, Serialize};
use uuid::Uuid;

use super::error::BoardPlanError;

/// A single board in the board plan.
///
/// Positions are stored as a flat BFS-ordered array. Index 0 is the
/// top (root) position. Children of position `i` in a board with
/// width `w` are at indices `w*i + 1` through `w*i + w`.
///
/// Each slot is `Option<Uuid>`: `Some` means the position is filled
/// by a member, `None` means the position is open.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct Board {
    /// Unique identifier for this board.
    pub id: Uuid,

    /// Flat BFS-ordered position array. Index 0 is the top position.
    pub positions: Vec<Option<Uuid>>,

    /// Unix timestamp (seconds) when this board was created.
    pub created_at: i64,

    /// Engine-assigned creation order. Breaks ties between boards created at
    /// the same timestamp.
    pub seq: u64,

    /// Unix timestamp (seconds) of the most recent activity on this board.
    pub last_activity_at: i64,

    /// The board this one was split from, if any.
    pub parent_board_id: Option<Uuid>,
}

impl Board {
    /// Creates a new empty board with the given ID.
    pub(super) fn with_id(
        id: Uuid,
        total_positions: usize,
        timestamp: i64,
        parent_board_id: Option<Uuid>,
        seq: u64,
    ) -> Self {
        Self {
            id,
            positions: vec![None; total_positions],
            created_at: timestamp,
            seq,
            last_activity_at: timestamp,
            parent_board_id,
        }
    }

    /// Returns the number of occupied positions.
    pub fn filled_count(&self) -> usize {
        self.positions.iter().filter(|p| p.is_some()).count()
    }

    /// Returns the index of the first open (None) position, or None
    /// if the board is full.
    pub fn first_open_position(&self) -> Option<usize> {
        self.positions.iter().position(|p| p.is_none())
    }

    /// Returns a Vec of all member UUIDs currently on this board,
    /// in BFS order (skipping empty slots).
    pub fn members(&self) -> Vec<Uuid> {
        self.positions.iter().filter_map(|p| *p).collect()
    }
}

/// Refuses a width outside 2-5 or a height outside 1-4.
pub(super) fn check_dimensions(width: u8, height: u8) -> Result<(), BoardPlanError> {
    let refuse = |reason: String| {
        Err(BoardPlanError::InvalidDimensions {
            width,
            height,
            reason,
        })
    };
    if !(2..=5).contains(&width) {
        return refuse(format!("width must be 2-5 (got {width})"));
    }
    if !(1..=4).contains(&height) {
        return refuse(format!("height must be 1-4 (got {height})"));
    }
    Ok(())
}

/// Computes the total number of positions in a complete tree with
/// the given width and height.
///
/// Formula: sum of w^k for k = 0..=h.
pub fn total_positions(width: u8, height: u8) -> usize {
    let w = width as usize;
    let mut total = 0usize;
    let mut level_size = 1usize;
    for _ in 0..=height {
        total += level_size;
        level_size *= w;
    }
    total
}

#[cfg(test)]
mod tests {
    use super::*;

    // --- total_positions tests ---

    #[test]
    fn total_positions_width2_height2() {
        // 1 + 2 + 4 = 7
        assert_eq!(total_positions(2, 2), 7);
    }

    #[test]
    fn total_positions_width3_height2() {
        // 1 + 3 + 9 = 13
        assert_eq!(total_positions(3, 2), 13);
    }

    #[test]
    fn total_positions_width2_height3() {
        // 1 + 2 + 4 + 8 = 15
        assert_eq!(total_positions(2, 3), 15);
    }

    #[test]
    fn total_positions_width3_height3() {
        // 1 + 3 + 9 + 27 = 40
        assert_eq!(total_positions(3, 3), 40);
    }

    #[test]
    fn total_positions_width1_height0() {
        // Just the root.
        assert_eq!(total_positions(1, 0), 1);
    }

    #[test]
    fn total_positions_width2_height0() {
        // Just the root.
        assert_eq!(total_positions(2, 0), 1);
    }

    // --- Board struct tests ---

    #[test]
    fn new_board_is_empty() {
        let board = Board::with_id(Uuid::from_u128(1), 7, 1000, None, 0);
        assert_eq!(board.positions.len(), 7);
        assert!(board.positions.iter().all(|p| p.is_none()));
        assert_eq!(board.filled_count(), 0);
        assert_eq!(board.first_open_position(), Some(0));
        assert!(board.members().is_empty());
        assert_eq!(board.created_at, 1000);
        assert_eq!(board.last_activity_at, 1000);
        assert!(board.parent_board_id.is_none());
    }

    #[test]
    fn board_fill_detection() {
        let mut board = Board::with_id(Uuid::from_u128(1), 3, 1000, None, 0);

        let a = Uuid::from_u128(11);
        let b = Uuid::from_u128(12);
        let c = Uuid::from_u128(13);

        board.positions[0] = Some(a);
        assert_eq!(board.filled_count(), 1);
        assert_eq!(board.first_open_position(), Some(1));

        board.positions[1] = Some(b);
        assert_eq!(board.filled_count(), 2);
        assert_eq!(board.first_open_position(), Some(2));

        board.positions[2] = Some(c);
        assert_eq!(board.filled_count(), 3);
        assert_eq!(board.first_open_position(), None);
    }

    #[test]
    fn board_members_returns_filled_in_order() {
        let mut board = Board::with_id(Uuid::from_u128(1), 5, 1000, None, 0);

        let a = Uuid::from_u128(11);
        let b = Uuid::from_u128(12);

        board.positions[0] = Some(a);
        board.positions[2] = Some(b);
        // Positions 1, 3, 4 are empty.

        let members = board.members();
        assert_eq!(members, vec![a, b]);
    }

    #[test]
    fn board_parent_board_id_set() {
        let parent_id = Uuid::from_u128(2);
        let board = Board::with_id(Uuid::from_u128(1), 7, 2000, Some(parent_id), 0);
        assert_eq!(board.parent_board_id, Some(parent_id));
    }
}
