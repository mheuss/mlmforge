//! Shorthand for board steps and board sets in tests.

use uuid::Uuid;

use super::{BoardStep, NewBoard};
use crate::board_plan::set::BoardSet;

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

/// Two 2x1 boards split from board 101 at time 20. Board 102 holds 4. Board 103 holds 3.
pub(super) fn two_boards() -> BoardSet {
    let mut set = full_board();
    set.apply_board_change(
        &[
            split(101, 1, &[(102, 1, &[2]), (103, 2, &[3])]),
            unseat(102, 2),
            seat(102, 4, 0),
        ],
        20,
    )
    .unwrap();
    set
}

/// One 2x1 board made at time 10. Board 101 holds 1, 2 and 3.
pub(super) fn full_board() -> BoardSet {
    let mut set = BoardSet::new(2, 1, u(101), 10).unwrap();
    set.apply_board_change(&[seat(101, 1, 0), seat(101, 2, 1), seat(101, 3, 2)], 10)
        .unwrap();
    set
}

/// Each board as its ID, number and people in seat order.
pub(super) fn lines(set: &BoardSet) -> Vec<(u128, u64, Vec<u128>)> {
    set.state()
        .boards
        .iter()
        .map(|b| {
            let people = b.user_ids.iter().map(|id| id.as_u128()).collect();
            (b.board_id.as_u128(), b.seq, people)
        })
        .collect()
}

pub(super) fn snapshot(set: &BoardSet) -> serde_json::Value {
    serde_json::to_value(set).unwrap()
}
