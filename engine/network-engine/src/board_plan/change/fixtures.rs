//! Shorthand for board steps in tests.

use uuid::Uuid;

use super::{BoardStep, NewBoard};

pub(super) fn u(n: u128) -> Uuid {
    Uuid::from_u128(n)
}

fn us(ids: &[u128]) -> Vec<Uuid> {
    ids.iter().copied().map(u).collect()
}

pub(super) fn seat(board: u128, user: u128, position: u32) -> BoardStep {
    BoardStep::Seat {
        board_id: u(board),
        user_id: u(user),
        position,
    }
}

pub(super) fn unseat(board: u128, user: u128) -> BoardStep {
    BoardStep::Unseat {
        board_id: u(board),
        user_id: u(user),
    }
}

/// A split. Each new board is its ID, its number and its people.
pub(super) fn split(board: u128, cycled: u128, new: &[(u128, u64, &[u128])]) -> BoardStep {
    BoardStep::Split {
        board_id: u(board),
        cycled_user_id: u(cycled),
        new_boards: new
            .iter()
            .map(|&(id, seq, users)| NewBoard {
                board_id: u(id),
                seq,
                user_ids: us(users),
            })
            .collect(),
    }
}

pub(super) fn dissolve(board: u128, users: &[u128]) -> BoardStep {
    BoardStep::Dissolve {
        board_id: u(board),
        user_ids: us(users),
    }
}
