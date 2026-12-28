//! The boards of one structure.

use std::collections::{BTreeSet, HashMap, HashSet};

use serde::{Deserialize, Serialize};
use uuid::Uuid;

use super::board::{self, Board};
use super::error::BoardPlanError;
use crate::snapshot::{MAX_RESTORED_BOARD_SEQ, SnapshotConsistencyError};

/// Boards, and who sits on them.
#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct BoardSet {
    pub(super) width: u8,
    pub(super) height: u8,
    pub(super) boards: HashMap<Uuid, Board>,
    /// Every board each seated person is on.
    pub(super) member_boards: HashMap<Uuid, BTreeSet<Uuid>>,
    /// The `seq` the next new board receives.
    pub(super) next_board_seq: u64,
}

/// A whole board plan.
#[derive(Debug, Clone, PartialEq, Serialize)]
pub struct BoardSetState {
    pub width: u8,
    pub height: u8,
    pub next_board_seq: u64,
    pub boards: Vec<BoardState>,
}

/// One board, with its people in seat order.
#[derive(Debug, Clone, PartialEq, Serialize)]
pub struct BoardState {
    pub board_id: Uuid,
    pub seq: u64,
    pub parent_board_id: Option<Uuid>,
    pub created_at: i64,
    pub last_activity_at: i64,
    pub user_ids: Vec<Uuid>,
}

impl BoardSet {
    /// Creates a structure with one empty board.
    pub fn new(
        width: u8,
        height: u8,
        first_board_id: Uuid,
        created_at: i64,
    ) -> Result<Self, BoardPlanError> {
        board::check_dimensions(width, height)?;
        if first_board_id.is_nil() {
            return Err(BoardPlanError::NilBoardId);
        }
        let seats = board::total_positions(width, height);
        let first = Board::with_id(first_board_id, seats, created_at, None, 0);
        Ok(Self {
            width,
            height,
            boards: HashMap::from([(first_board_id, first)]),
            member_boards: HashMap::new(),
            next_board_seq: 1,
        })
    }

    /// Describes the whole structure, with boards ordered by `created_at`, then `seq`.
    pub fn state(&self) -> BoardSetState {
        let mut boards: Vec<BoardState> = self
            .boards
            .values()
            .map(|board| BoardState {
                board_id: board.id,
                seq: board.seq,
                parent_board_id: board.parent_board_id,
                created_at: board.created_at,
                last_activity_at: board.last_activity_at,
                user_ids: board.members(),
            })
            .collect();
        boards.sort_unstable_by_key(|board| (board.created_at, board.seq));
        BoardSetState {
            width: self.width,
            height: self.height,
            next_board_seq: self.next_board_seq,
            boards,
        }
    }

    /// How many positions each board has.
    pub(super) fn seats_per_board(&self) -> usize {
        board::total_positions(self.width, self.height)
    }

    /// Whether `member_boards` puts a person on a board.
    pub(super) fn sits_on(&self, user_id: Uuid, board_id: Uuid) -> bool {
        self.member_boards
            .get(&user_id)
            .is_some_and(|boards| boards.contains(&board_id))
    }

    /// Prove a restored structure is internally consistent.
    pub fn validate_restored(&self) -> Result<(), SnapshotConsistencyError> {
        if board::check_dimensions(self.width, self.height).is_err() {
            return Err(SnapshotConsistencyError::BoardDimensionsOutOfRange {
                width: self.width,
                height: self.height,
            });
        }
        // Maps iterate in hash order, so the lowest ID is named to keep the answer the same.
        lowest(
            self.boards
                .iter()
                .filter_map(|(&key, board)| Some((key, self.board_fault(key, board)?))),
        )?;
        let seated: HashSet<(Uuid, Uuid)> = self
            .boards
            .values()
            .flat_map(|board| board.members().into_iter().map(|user| (user, board.id)))
            .collect();
        lowest(self.member_boards.iter().filter_map(|(&user_id, boards)| {
            Some((user_id, self.index_fault(user_id, boards, &seated)?))
        }))?;
        self.check_board_seqs()
    }

    /// The first way a board breaks its own shape or disagrees with `member_boards`.
    pub(super) fn board_fault(&self, key: Uuid, board: &Board) -> Option<SnapshotConsistencyError> {
        let board_id = board.id;
        if key != board_id {
            return Some(SnapshotConsistencyError::BoardIdMismatch { key, board_id });
        }
        if board_id.is_nil() {
            return Some(SnapshotConsistencyError::BoardIdNil);
        }
        if let Some(parent_board_id) = board.parent_board_id {
            if parent_board_id.is_nil() || parent_board_id == board_id {
                return Some(SnapshotConsistencyError::BoardParentInvalid {
                    board_id,
                    parent_board_id,
                });
            }
        }
        let (found, expected) = (board.positions.len(), self.seats_per_board());
        if found != expected {
            return Some(SnapshotConsistencyError::BoardPositionCountMismatch {
                board_id,
                found,
                expected,
            });
        }
        if let Some(open_position) = board.first_open_position() {
            let above = &board.positions[open_position..];
            if let Some(offset) = above.iter().position(Option::is_some) {
                return Some(SnapshotConsistencyError::BoardOccupantAboveOpening {
                    board_id,
                    open_position,
                    occupied_position: open_position + offset,
                });
            }
        }
        let mut seen = HashSet::new();
        board.members().into_iter().find_map(|user_id| {
            if user_id.is_nil() {
                Some(SnapshotConsistencyError::BoardOccupantNil { board_id })
            } else if !seen.insert(user_id) {
                Some(SnapshotConsistencyError::MemberSeatedTwiceOnBoard { user_id, board_id })
            } else if !self.sits_on(user_id, board_id) {
                Some(SnapshotConsistencyError::OccupantNotIndexed { user_id, board_id })
            } else {
                None
            }
        })
    }

    /// The first way one person's `member_boards` entry disagrees with the boards.
    fn index_fault(
        &self,
        user_id: Uuid,
        boards: &BTreeSet<Uuid>,
        seated: &HashSet<(Uuid, Uuid)>,
    ) -> Option<SnapshotConsistencyError> {
        if boards.is_empty() {
            return Some(SnapshotConsistencyError::MemberBoardsEntryEmpty { user_id });
        }
        boards.iter().find_map(|&board_id| {
            if !self.boards.contains_key(&board_id) {
                Some(SnapshotConsistencyError::BoardAbsent { user_id, board_id })
            } else if !seated.contains(&(user_id, board_id)) {
                Some(SnapshotConsistencyError::MemberNotOnBoard { user_id, board_id })
            } else {
                None
            }
        })
    }

    /// Refuses a counter out of range, a `seq` at or above it, and a repeated `seq`.
    fn check_board_seqs(&self) -> Result<(), SnapshotConsistencyError> {
        let next_board_seq = self.next_board_seq;
        if next_board_seq > MAX_RESTORED_BOARD_SEQ {
            return Err(SnapshotConsistencyError::BoardSeqCounterExhausted { next_board_seq });
        }
        let mut numbered: Vec<(u64, Uuid)> = self.boards.values().map(|b| (b.seq, b.id)).collect();
        numbered.sort_unstable();
        if let Some(&(seq, board_id)) = numbered.iter().find(|(seq, _)| *seq >= next_board_seq) {
            return Err(SnapshotConsistencyError::BoardSeqNotBelowCounter {
                board_id,
                seq,
                next_board_seq,
            });
        }
        match numbered.windows(2).find(|pair| pair[0].0 == pair[1].0) {
            Some(pair) => Err(SnapshotConsistencyError::BoardSeqRepeated {
                seq: pair[0].0,
                first_board: pair[0].1,
                second_board: pair[1].1,
            }),
            None => Ok(()),
        }
    }
}

/// The fault under the lowest ID, if there is one.
fn lowest(
    faults: impl Iterator<Item = (Uuid, SnapshotConsistencyError)>,
) -> Result<(), SnapshotConsistencyError> {
    match faults.min_by_key(|(id, _)| *id) {
        Some((_, fault)) => Err(fault),
        None => Ok(()),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn u(n: u128) -> Uuid {
        Uuid::from_u128(n)
    }

    /// Two 2x1 boards. Board 101 holds 1, 2 and 3. Board 102 holds 1.
    fn person_1_on_two_boards() -> BoardSet {
        let mut set = BoardSet::new(2, 1, u(101), 10).unwrap();
        set.boards
            .insert(u(102), Board::with_id(u(102), 3, 20, Some(u(101)), 1));
        set.next_board_seq = 2;
        for (user, board, position) in [(1, 101, 0), (2, 101, 1), (3, 101, 2), (1, 102, 0)] {
            set.boards.get_mut(&u(board)).unwrap().positions[position] = Some(u(user));
            set.member_boards
                .entry(u(user))
                .or_default()
                .insert(u(board));
        }
        set
    }

    #[test]
    fn a_new_structure_holds_one_empty_board_with_the_given_id() {
        let set = BoardSet::new(2, 1, u(101), 10).unwrap();

        assert_eq!(
            set.state(),
            BoardSetState {
                width: 2,
                height: 1,
                next_board_seq: 1,
                boards: vec![BoardState {
                    board_id: u(101),
                    seq: 0,
                    parent_board_id: None,
                    created_at: 10,
                    last_activity_at: 10,
                    user_ids: vec![],
                }],
            }
        );
        assert_eq!(set.seats_per_board(), 3);
    }

    #[test]
    fn new_accepts_the_smallest_and_largest_dimensions() {
        for (width, height, seats) in [(2, 1, 3), (5, 4, 781)] {
            let set = BoardSet::new(width, height, u(101), 0).unwrap();
            assert_eq!(set.seats_per_board(), seats);
            assert_eq!(set.validate_restored(), Ok(()));
        }
    }

    #[test]
    fn new_refuses_bad_dimensions_and_a_nil_board_id() {
        for (width, height, part) in [
            (1, 1, "width must be 2-5 (got 1)"),
            (6, 1, "width must be 2-5 (got 6)"),
            (2, 0, "height must be 1-4 (got 0)"),
            (2, 5, "height must be 1-4 (got 5)"),
        ] {
            let err = BoardSet::new(width, height, u(101), 0).unwrap_err();
            assert!(err.to_string().contains(part), "{err}");
        }
        assert_eq!(
            BoardSet::new(2, 1, Uuid::nil(), 0).unwrap_err(),
            BoardPlanError::NilBoardId
        );
    }

    #[test]
    fn state_orders_boards_by_created_at_and_then_seq() {
        // A new structure each time, so each has its own hash order.
        for _ in 0..64 {
            let mut set = BoardSet::new(2, 1, u(109), 10).unwrap();
            for (id, created_at, seq) in [(103, 5, 3), (102, 10, 2), (101, 5, 4)] {
                set.boards
                    .insert(u(id), Board::with_id(u(id), 3, created_at, None, seq));
            }

            let order: Vec<u128> = set
                .state()
                .boards
                .iter()
                .map(|b| b.board_id.as_u128())
                .collect();

            assert_eq!(order, vec![103, 101, 109, 102]);
        }
    }

    #[test]
    fn a_snapshot_stores_its_fields_and_a_list_of_boards_per_person() {
        let set = person_1_on_two_boards();
        let value = serde_json::to_value(&set).unwrap();

        let keys: Vec<&String> = value.as_object().unwrap().keys().collect();
        assert_eq!(
            keys,
            [
                "boards",
                "height",
                "member_boards",
                "next_board_seq",
                "width"
            ]
        );
        assert_eq!(
            value["member_boards"][u(1).to_string()],
            serde_json::json!([u(101), u(102)])
        );
    }

    #[test]
    fn a_snapshot_field_the_set_does_not_hold_is_refused() {
        for field in [
            "config",
            "sponsor_map",
            "displaced_members",
            "total_positions",
        ] {
            let mut value = serde_json::to_value(person_1_on_two_boards()).unwrap();
            value[field] = serde_json::json!({});

            let err = serde_json::from_value::<BoardSet>(value).unwrap_err();

            assert!(
                err.to_string()
                    .contains(&format!("unknown field `{field}`")),
                "{err}"
            );
        }
    }

    #[test]
    fn restore_accepts_one_person_on_two_boards_and_a_full_board() {
        let set = person_1_on_two_boards();
        let text = serde_json::to_string(&set).unwrap();

        let restored: BoardSet = serde_json::from_str(&text).unwrap();

        assert_eq!(restored.validate_restored(), Ok(()));
        assert_eq!(restored.state(), set.state());
        assert_eq!(restored.boards[&u(101)].first_open_position(), None);
    }

    /// Damage to a sound structure, and the fault it must be refused with.
    type Row = (fn(&mut BoardSet), SnapshotConsistencyError);

    fn rows() -> Vec<Row> {
        use SnapshotConsistencyError as Fault;
        vec![
            (
                |s| s.width = 9,
                Fault::BoardDimensionsOutOfRange {
                    width: 9,
                    height: 1,
                },
            ),
            (
                |s| {
                    let board = s.boards.remove(&u(102)).unwrap();
                    s.boards.insert(u(107), board);
                },
                Fault::BoardIdMismatch {
                    key: u(107),
                    board_id: u(102),
                },
            ),
            (
                |s| {
                    s.boards
                        .insert(Uuid::nil(), Board::with_id(Uuid::nil(), 3, 1, None, 0));
                },
                Fault::BoardIdNil,
            ),
            (
                |s| s.boards.get_mut(&u(102)).unwrap().parent_board_id = Some(Uuid::nil()),
                Fault::BoardParentInvalid {
                    board_id: u(102),
                    parent_board_id: Uuid::nil(),
                },
            ),
            (
                |s| s.boards.get_mut(&u(102)).unwrap().parent_board_id = Some(u(102)),
                Fault::BoardParentInvalid {
                    board_id: u(102),
                    parent_board_id: u(102),
                },
            ),
            (
                |s| s.boards.get_mut(&u(102)).unwrap().positions.truncate(2),
                Fault::BoardPositionCountMismatch {
                    board_id: u(102),
                    found: 2,
                    expected: 3,
                },
            ),
            (
                |s| s.boards.get_mut(&u(102)).unwrap().positions = vec![None, None, Some(u(1))],
                Fault::BoardOccupantAboveOpening {
                    board_id: u(102),
                    open_position: 0,
                    occupied_position: 2,
                },
            ),
            (
                |s| s.boards.get_mut(&u(102)).unwrap().positions[1] = Some(Uuid::nil()),
                Fault::BoardOccupantNil { board_id: u(102) },
            ),
            (
                |s| s.boards.get_mut(&u(102)).unwrap().positions[1] = Some(u(1)),
                Fault::MemberSeatedTwiceOnBoard {
                    user_id: u(1),
                    board_id: u(102),
                },
            ),
            (
                |s| {
                    s.member_boards.get_mut(&u(1)).unwrap().remove(&u(102));
                },
                Fault::OccupantNotIndexed {
                    user_id: u(1),
                    board_id: u(102),
                },
            ),
            (
                |s| {
                    s.member_boards.insert(u(9), BTreeSet::new());
                },
                Fault::MemberBoardsEntryEmpty { user_id: u(9) },
            ),
            (
                |s| {
                    s.member_boards.get_mut(&u(2)).unwrap().insert(u(107));
                },
                Fault::BoardAbsent {
                    user_id: u(2),
                    board_id: u(107),
                },
            ),
            (
                |s| {
                    s.member_boards.get_mut(&u(2)).unwrap().insert(u(102));
                },
                Fault::MemberNotOnBoard {
                    user_id: u(2),
                    board_id: u(102),
                },
            ),
            (
                |s| s.next_board_seq = MAX_RESTORED_BOARD_SEQ + 1,
                Fault::BoardSeqCounterExhausted {
                    next_board_seq: MAX_RESTORED_BOARD_SEQ + 1,
                },
            ),
            (
                |s| s.boards.get_mut(&u(102)).unwrap().seq = 2,
                Fault::BoardSeqNotBelowCounter {
                    board_id: u(102),
                    seq: 2,
                    next_board_seq: 2,
                },
            ),
            (
                |s| s.boards.get_mut(&u(102)).unwrap().seq = 3,
                Fault::BoardSeqNotBelowCounter {
                    board_id: u(102),
                    seq: 3,
                    next_board_seq: 2,
                },
            ),
            (
                |s| s.boards.get_mut(&u(102)).unwrap().seq = 0,
                Fault::BoardSeqRepeated {
                    seq: 0,
                    first_board: u(101),
                    second_board: u(102),
                },
            ),
        ]
    }

    #[test]
    fn restore_refuses_each_kind_of_damage() {
        assert_eq!(person_1_on_two_boards().validate_restored(), Ok(()));
        for (damage, fault) in rows() {
            let mut set = person_1_on_two_boards();
            damage(&mut set);
            assert_eq!(set.validate_restored(), Err(fault));
        }
    }

    #[test]
    fn a_refused_board_number_is_named_in_the_message() {
        let mut above = person_1_on_two_boards();
        above.boards.get_mut(&u(102)).unwrap().seq = 3;
        assert_eq!(
            above.validate_restored().unwrap_err().to_string(),
            "board 00000000-0000-0000-0000-000000000066 carries seq 3; the next board seq is 2"
        );

        let mut exhausted = person_1_on_two_boards();
        exhausted.next_board_seq = MAX_RESTORED_BOARD_SEQ + 1;
        assert_eq!(
            exhausted.validate_restored().unwrap_err().to_string(),
            "the next board seq is 9223372036854775808; \
             a restored counter above 9223372036854775807 is refused"
        );
    }

    #[test]
    fn restore_accepts_the_highest_counter() {
        let mut set = person_1_on_two_boards();
        set.next_board_seq = MAX_RESTORED_BOARD_SEQ;

        assert_eq!(set.validate_restored(), Ok(()));
    }

    #[test]
    fn restore_names_the_lowest_faulty_board_and_person_every_run() {
        // A new structure each time, so each has its own hash order.
        for _ in 0..64 {
            let mut boards = person_1_on_two_boards();
            boards
                .boards
                .values_mut()
                .for_each(|b| b.positions.truncate(1));
            assert_eq!(
                boards.validate_restored(),
                Err(SnapshotConsistencyError::BoardPositionCountMismatch {
                    board_id: u(101),
                    found: 1,
                    expected: 3,
                })
            );

            let mut people = person_1_on_two_boards();
            for user in [7, 8, 9] {
                people.member_boards.insert(u(user), BTreeSet::new());
            }
            assert_eq!(
                people.validate_restored(),
                Err(SnapshotConsistencyError::MemberBoardsEntryEmpty { user_id: u(7) })
            );
        }
    }

    /// Four empty boards numbered by `seqs`, with IDs counting down from 104.
    fn boards_numbered(seqs: [u64; 4], next_board_seq: u64) -> BoardSet {
        let mut set = BoardSet::new(2, 1, u(104), 10).unwrap();
        set.boards.clear();
        for (id, seq) in [104, 103, 102, 101].into_iter().zip(seqs) {
            set.boards
                .insert(u(id), Board::with_id(u(id), 3, 10, None, seq));
        }
        set.next_board_seq = next_board_seq;
        set
    }

    #[test]
    fn restore_names_the_lowest_faulty_board_number_every_run() {
        // A new structure each time, so each has its own hash order.
        for _ in 0..64 {
            assert_eq!(
                boards_numbered([1, 5, 6, 7], 5).validate_restored(),
                Err(SnapshotConsistencyError::BoardSeqNotBelowCounter {
                    board_id: u(103),
                    seq: 5,
                    next_board_seq: 5,
                })
            );
            assert_eq!(
                boards_numbered([1, 3, 1, 3], 5).validate_restored(),
                Err(SnapshotConsistencyError::BoardSeqRepeated {
                    seq: 1,
                    first_board: u(102),
                    second_board: u(104),
                })
            );
        }
    }
}
