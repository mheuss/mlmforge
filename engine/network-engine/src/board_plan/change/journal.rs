//! Records each part of a board plan before its first change in a change set.

use std::collections::{BTreeSet, HashMap};

use uuid::Uuid;

use crate::board_plan::board::Board;
use crate::board_plan::set::BoardSet;

/// Prior values of everything a board change set touched.
pub(super) struct BoardJournal {
    next_board_seq: u64,
    /// None for a board ID that was not in use.
    boards: HashMap<Uuid, Option<Board>>,
    /// None for a person who was on no board.
    member_boards: HashMap<Uuid, Option<BTreeSet<Uuid>>>,
}

impl BoardJournal {
    /// Starts a journal for one change set.
    pub(super) fn start(set: &BoardSet) -> Self {
        BoardJournal {
            next_board_seq: set.next_board_seq,
            boards: HashMap::new(),
            member_boards: HashMap::new(),
        }
    }

    /// Every board ID this change set wrote to, in ID order.
    pub(super) fn touched_boards(&self) -> Vec<Uuid> {
        let mut ids: Vec<Uuid> = self.boards.keys().copied().collect();
        ids.sort_unstable();
        ids
    }

    /// Each board this journal keeps a copy of, with its people.
    #[cfg(test)]
    pub(super) fn kept_boards(&self) -> Vec<(Uuid, Vec<Uuid>)> {
        self.boards
            .iter()
            .filter_map(|(id, prior)| Some((*id, prior.as_ref()?.members())))
            .collect()
    }

    /// Records a board, then hands it to `edit`.
    pub(super) fn edit_board(
        &mut self,
        set: &mut BoardSet,
        board_id: Uuid,
        edit: impl FnOnce(&mut Board),
    ) {
        let board = set
            .boards
            .get_mut(&board_id)
            .unwrap_or_else(|| panic!("the boards map holds no board {board_id}"));
        self.boards
            .entry(board_id)
            .or_insert_with(|| Some(board.clone()));
        edit(board);
    }

    /// Takes a board out of the structure, and records it unless it has a record.
    pub(super) fn remove_board(&mut self, set: &mut BoardSet, board_id: Uuid) {
        let board = set
            .boards
            .remove(&board_id)
            .unwrap_or_else(|| panic!("the boards map holds no board {board_id}"));
        self.boards.entry(board_id).or_insert(Some(board));
    }

    /// Puts a new board into the structure.
    pub(super) fn add_board(&mut self, set: &mut BoardSet, board: Board) {
        self.boards.entry(board.id).or_insert(None);
        set.boards.insert(board.id, board);
    }

    /// Records a person's boards, then hands them to `edit`.
    pub(super) fn edit_boards_of(
        &mut self,
        set: &mut BoardSet,
        user_id: Uuid,
        edit: impl FnOnce(&mut BTreeSet<Uuid>),
    ) {
        self.member_boards
            .entry(user_id)
            .or_insert_with(|| set.member_boards.get(&user_id).cloned());
        let boards = set.member_boards.entry(user_id).or_default();
        edit(boards);
        if boards.is_empty() {
            set.member_boards.remove(&user_id);
        }
    }

    /// Puts every recorded value back.
    pub(super) fn restore(self, set: &mut BoardSet) {
        for (board_id, prior) in self.boards {
            put(&mut set.boards, board_id, prior);
        }
        for (user_id, prior) in self.member_boards {
            put(&mut set.member_boards, user_id, prior);
        }
        set.next_board_seq = self.next_board_seq;
    }
}

fn put<T>(map: &mut HashMap<Uuid, T>, key: Uuid, value: Option<T>) {
    match value {
        Some(value) => {
            map.insert(key, value);
        }
        None => {
            map.remove(&key);
        }
    }
}
