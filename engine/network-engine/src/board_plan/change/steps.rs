//! Runs one step of a board change set.

use std::collections::HashSet;

use uuid::Uuid;

use super::journal::BoardJournal;
use super::refusal::BoardStepRefusal;
use super::{BoardStep, NewBoard};
use crate::board_plan::board::Board;
use crate::board_plan::set::BoardSet;
use crate::snapshot::MAX_RESTORED_BOARD_SEQ;

/// Runs one step, or refuses it.
pub(super) fn run_step(
    set: &mut BoardSet,
    j: &mut BoardJournal,
    step: &BoardStep,
    changed_at: i64,
) -> Result<(), BoardStepRefusal> {
    match step {
        BoardStep::Seat {
            board_id,
            user_id,
            position,
        } => seat(set, j, *board_id, *user_id, *position, changed_at),
        BoardStep::Unseat { board_id, user_id } => unseat(set, j, *board_id, *user_id, changed_at),
        BoardStep::Split {
            board_id,
            cycled_user_id,
            new_boards,
        } => split(set, j, *board_id, *cycled_user_id, new_boards, changed_at),
        BoardStep::Dissolve { board_id, user_ids } => dissolve(set, j, *board_id, user_ids),
    }
}

fn seat(
    set: &mut BoardSet,
    j: &mut BoardJournal,
    board_id: Uuid,
    user_id: Uuid,
    position: u32,
    changed_at: i64,
) -> Result<(), BoardStepRefusal> {
    if user_id.is_nil() {
        return Err(BoardStepRefusal::NilUserId);
    }
    let board = require_board(set, board_id)?;
    let Some(next) = board.first_open_position() else {
        return Err(BoardStepRefusal::BoardFull {
            board_id,
            seats: board.positions.len(),
        });
    };
    if usize::try_from(position) != Ok(next) {
        return Err(BoardStepRefusal::PositionNotNext {
            board_id,
            position,
            next,
        });
    }
    if set.sits_on(user_id, board_id) {
        return Err(BoardStepRefusal::UserAlreadyOnBoard { user_id, board_id });
    }

    j.edit_board(set, board_id, |board| {
        board.positions[next] = Some(user_id);
        board.last_activity_at = changed_at;
    });
    j.edit_boards_of(set, user_id, |boards| {
        boards.insert(board_id);
    });
    Ok(())
}

fn unseat(
    set: &mut BoardSet,
    j: &mut BoardJournal,
    board_id: Uuid,
    user_id: Uuid,
    changed_at: i64,
) -> Result<(), BoardStepRefusal> {
    let board = require_board(set, board_id)?;
    let Some(position) = board.positions.iter().position(|p| *p == Some(user_id)) else {
        return Err(BoardStepRefusal::UserNotOnBoard { user_id, board_id });
    };

    j.edit_board(set, board_id, |board| {
        board.positions.remove(position);
        board.positions.push(None);
        board.last_activity_at = changed_at;
    });
    j.edit_boards_of(set, user_id, |boards| {
        boards.remove(&board_id);
    });
    Ok(())
}

fn split(
    set: &mut BoardSet,
    j: &mut BoardJournal,
    board_id: Uuid,
    cycled_user_id: Uuid,
    new_boards: &[NewBoard],
    changed_at: i64,
) -> Result<(), BoardStepRefusal> {
    let board = require_board(set, board_id)?;
    let seats = board.positions.len();
    let filled = board.filled_count();
    if filled < seats {
        return Err(BoardStepRefusal::BoardNotFull {
            board_id,
            filled,
            seats,
        });
    }
    check_new_boards(set, new_boards)?;
    check_split_people(board, cycled_user_id, new_boards)?;

    j.remove_board(set, board_id);
    j.edit_boards_of(set, cycled_user_id, |boards| {
        boards.remove(&board_id);
    });
    for new in new_boards {
        let mut board = Board::with_id(new.board_id, seats, changed_at, Some(board_id), new.seq);
        for (position, &user_id) in board.positions.iter_mut().zip(&new.user_ids) {
            *position = Some(user_id);
        }
        j.add_board(set, board);
        for &user_id in &new.user_ids {
            j.edit_boards_of(set, user_id, |boards| {
                boards.remove(&board_id);
                boards.insert(new.board_id);
            });
        }
        set.next_board_seq += 1;
    }
    Ok(())
}

fn dissolve(
    set: &mut BoardSet,
    j: &mut BoardJournal,
    board_id: Uuid,
    user_ids: &[Uuid],
) -> Result<(), BoardStepRefusal> {
    let people = require_board(set, board_id)?.members();
    for position in 0..people.len().max(user_ids.len()) {
        let listed = user_ids.get(position).copied();
        let seated = people.get(position).copied();
        if listed != seated {
            return Err(BoardStepRefusal::UserIdsMismatch {
                board_id,
                position,
                listed,
                seated,
            });
        }
    }

    j.remove_board(set, board_id);
    for user_id in people {
        j.edit_boards_of(set, user_id, |boards| {
            boards.remove(&board_id);
        });
    }
    Ok(())
}

fn require_board(set: &BoardSet, board_id: Uuid) -> Result<&Board, BoardStepRefusal> {
    set.boards
        .get(&board_id)
        .ok_or(BoardStepRefusal::BoardNotFound(board_id))
}

/// Refuses a split whose new boards have the wrong count, IDs, numbers or sizes.
fn check_new_boards(set: &BoardSet, new_boards: &[NewBoard]) -> Result<(), BoardStepRefusal> {
    let width = usize::from(set.width);
    if new_boards.len() != width {
        return Err(BoardStepRefusal::NewBoardCount {
            found: new_boards.len(),
            width,
        });
    }
    let needed = u64::from(set.width);
    let left = MAX_RESTORED_BOARD_SEQ.saturating_sub(set.next_board_seq);
    if needed > left {
        return Err(BoardStepRefusal::BoardSeqsExhausted { needed, left });
    }
    let seats = set.seats_per_board();
    let mut ids = HashSet::with_capacity(width);
    for (next, new) in (set.next_board_seq..).zip(new_boards) {
        let board_id = new.board_id;
        if board_id.is_nil() {
            return Err(BoardStepRefusal::NilBoardId);
        }
        if set.boards.contains_key(&board_id) || !ids.insert(board_id) {
            return Err(BoardStepRefusal::BoardIdInUse(board_id));
        }
        if new.seq != next {
            return Err(BoardStepRefusal::BoardSeqNotNext {
                board_id,
                seq: new.seq,
                next,
            });
        }
        if new.user_ids.is_empty() {
            return Err(BoardStepRefusal::NewBoardEmpty(board_id));
        }
        if new.user_ids.len() > seats {
            return Err(BoardStepRefusal::NewBoardTooLarge {
                board_id,
                listed: new.user_ids.len(),
                seats,
            });
        }
    }
    Ok(())
}

/// Refuses a split unless the cycled user is left out and everyone else is listed once.
fn check_split_people(
    board: &Board,
    cycled_user_id: Uuid,
    new_boards: &[NewBoard],
) -> Result<(), BoardStepRefusal> {
    let board_id = board.id;
    let people = board.members();
    let on_board: HashSet<Uuid> = people.iter().copied().collect();
    let require_on_board = |user_id: Uuid| {
        if on_board.contains(&user_id) {
            Ok(())
        } else {
            Err(BoardStepRefusal::UserNotOnBoard { user_id, board_id })
        }
    };
    require_on_board(cycled_user_id)?;
    let mut listed = HashSet::with_capacity(on_board.len());
    for &user_id in new_boards.iter().flat_map(|new| &new.user_ids) {
        if user_id == cycled_user_id {
            return Err(BoardStepRefusal::CycledUserListed(user_id));
        }
        require_on_board(user_id)?;
        if !listed.insert(user_id) {
            return Err(BoardStepRefusal::UserListedTwice(user_id));
        }
    }
    match people
        .into_iter()
        .find(|user_id| *user_id != cycled_user_id && !listed.contains(user_id))
    {
        Some(user_id) => Err(BoardStepRefusal::UserNotListed { user_id, board_id }),
        None => Ok(()),
    }
}

#[cfg(test)]
mod tests {
    use super::super::fixtures::*;
    use super::super::refusal::BoardChangeError;
    use super::{BoardJournal, BoardSet, BoardStep, MAX_RESTORED_BOARD_SEQ, run_step};

    #[test]
    fn seat_fills_the_next_position_and_stamps_the_change_time() {
        let mut set = BoardSet::new(2, 1, u(101), 10).unwrap();

        set.apply_board_change(&[seat(101, 1, 0), seat(101, 2, 1)], 15)
            .unwrap();

        assert_eq!(lines(&set), vec![(101, 0, vec![1, 2])]);
        let board = &set.state().boards[0];
        assert_eq!((board.created_at, board.last_activity_at), (10, 15));
        assert!(set.sits_on(u(2), u(101)));
        assert_eq!(set.validate_restored(), Ok(()));
    }

    #[test]
    fn unseat_moves_everyone_behind_up_one() {
        for (leaver, left) in [(1, vec![2, 3]), (2, vec![1, 3]), (3, vec![1, 2])] {
            let mut set = full_board();

            set.apply_board_change(&[unseat(101, leaver)], 15).unwrap();

            assert_eq!(lines(&set), vec![(101, 0, left)], "leaver {leaver}");
            assert!(!set.member_boards.contains_key(&u(leaver)));
            assert_eq!(set.state().boards[0].last_activity_at, 15);
            assert_eq!(set.validate_restored(), Ok(()));
        }
    }

    #[test]
    fn split_replaces_a_full_board_and_leaves_the_cycled_person_unseated() {
        let mut set = full_board();

        set.apply_board_change(&[split(101, 1, &[(103, 1, &[2]), (102, 2, &[3])])], 20)
            .unwrap();

        assert_eq!(lines(&set), vec![(103, 1, vec![2]), (102, 2, vec![3])]);
        let state = set.state();
        assert_eq!(state.next_board_seq, 3);
        for board in &state.boards {
            assert_eq!(board.parent_board_id, Some(u(101)));
            assert_eq!((board.created_at, board.last_activity_at), (20, 20));
        }
        assert!(!set.member_boards.contains_key(&u(1)));
        assert_eq!(set.validate_restored(), Ok(()));
    }

    #[test]
    fn split_cycles_the_person_named_and_not_the_one_on_top() {
        let mut set = full_board();

        set.apply_board_change(&[split(101, 3, &[(102, 1, &[1]), (103, 2, &[2])])], 20)
            .unwrap();

        assert_eq!(lines(&set), vec![(102, 1, vec![1]), (103, 2, vec![2])]);
    }

    #[test]
    fn dissolve_takes_the_board_and_its_seats_away() {
        let mut set = two_boards();

        set.apply_board_change(&[dissolve(102, &[4])], 30).unwrap();

        assert_eq!(lines(&set), vec![(103, 2, vec![3])]);
        assert!(!set.member_boards.contains_key(&u(4)));
        assert_eq!(set.state().next_board_seq, 3);
        assert_eq!(set.validate_restored(), Ok(()));
    }

    #[test]
    fn dissolve_takes_an_empty_board_a_full_board_and_the_last_board() {
        let mut empty = BoardSet::new(2, 1, u(101), 10).unwrap();
        let mut full = full_board();

        empty.apply_board_change(&[dissolve(101, &[])], 15).unwrap();
        full.apply_board_change(&[dissolve(101, &[1, 2, 3])], 15)
            .unwrap();

        for set in [empty, full] {
            assert_eq!(lines(&set), vec![]);
            assert_eq!(set.validate_restored(), Ok(()));
        }
    }

    #[test]
    fn a_step_sees_what_the_steps_before_it_left() {
        let mut set = two_boards();

        set.apply_board_change(
            &[
                seat(102, 5, 1),
                seat(102, 6, 2),
                split(102, 4, &[(104, 3, &[5]), (105, 4, &[6])]),
                seat(104, 4, 1),
                unseat(104, 5),
                dissolve(103, &[3]),
                seat(104, 3, 1),
            ],
            30,
        )
        .unwrap();

        assert_eq!(lines(&set), vec![(104, 3, vec![4, 3]), (105, 4, vec![6])]);
        assert_eq!(set.state().next_board_seq, 5);
        assert_eq!(set.validate_restored(), Ok(()));
    }

    #[test]
    fn one_person_can_sit_on_two_boards_and_leave_or_split_one() {
        let mut set = two_boards();
        set.apply_board_change(&[seat(103, 4, 1)], 30).unwrap();
        assert_eq!(lines(&set), vec![(102, 1, vec![4]), (103, 2, vec![3, 4])]);
        assert_eq!(set.member_boards[&u(4)].len(), 2);
        let restored: BoardSet = serde_json::from_value(snapshot(&set)).unwrap();
        assert_eq!(restored.validate_restored(), Ok(()));
        assert_eq!(restored.state(), set.state());

        let mut left = set.clone();
        left.apply_board_change(&[unseat(102, 4)], 40).unwrap();
        assert_eq!(lines(&left), vec![(102, 1, vec![]), (103, 2, vec![3, 4])]);
        assert_eq!(left.validate_restored(), Ok(()));

        let mut dissolved = set.clone();
        dissolved
            .apply_board_change(&[dissolve(103, &[3, 4])], 40)
            .unwrap();
        assert_eq!(lines(&dissolved), vec![(102, 1, vec![4])]);
        assert_eq!(dissolved.validate_restored(), Ok(()));

        let mut cycled = set.clone();
        cycled
            .apply_board_change(
                &[
                    seat(103, 5, 2),
                    split(103, 4, &[(104, 3, &[3]), (105, 4, &[5])]),
                ],
                40,
            )
            .unwrap();
        assert_eq!(
            lines(&cycled),
            vec![(102, 1, vec![4]), (104, 3, vec![3]), (105, 4, vec![5])]
        );
        assert_eq!(cycled.validate_restored(), Ok(()));

        set.apply_board_change(
            &[
                seat(103, 5, 2),
                split(103, 3, &[(104, 3, &[4]), (105, 4, &[5])]),
            ],
            40,
        )
        .unwrap();
        assert!(set.sits_on(u(4), u(102)) && set.sits_on(u(4), u(104)));
        assert_eq!(set.member_boards[&u(4)].len(), 2);
        assert_eq!(set.validate_restored(), Ok(()));
    }

    #[test]
    fn a_passing_check_changes_nothing() {
        for steps in [
            vec![],
            vec![seat(102, 5, 1)],
            vec![unseat(102, 4)],
            vec![dissolve(103, &[3])],
            vec![
                seat(102, 5, 1),
                seat(102, 6, 2),
                split(102, 4, &[(104, 3, &[5]), (105, 4, &[6])]),
                dissolve(104, &[5]),
                seat(103, 4, 1),
            ],
        ] {
            let mut set = two_boards();
            let before = snapshot(&set);

            assert_eq!(set.check_board_change(&steps, 30), Ok(()), "{steps:?}");

            assert_eq!(snapshot(&set), before, "{steps:?}");
        }
    }

    #[test]
    fn undo_puts_back_a_board_whose_id_a_later_step_used_again() {
        let mut set = full_board();
        let before = snapshot(&set);

        let checked = set.check_board_change(
            &[
                split(101, 1, &[(102, 1, &[2]), (103, 2, &[3])]),
                seat(102, 5, 1),
                seat(102, 6, 2),
                split(102, 2, &[(101, 3, &[5]), (104, 4, &[6])]),
            ],
            20,
        );

        assert_eq!(checked, Ok(()));
        assert_eq!(snapshot(&set), before);
    }

    #[test]
    fn the_journal_keeps_one_copy_of_a_board_and_only_the_id_of_a_new_one() {
        let mut set = full_board();
        let mut j = BoardJournal::start(&set);
        for step in [
            unseat(101, 3),
            seat(101, 4, 2),
            split(101, 1, &[(102, 1, &[2]), (103, 2, &[4])]),
            seat(102, 5, 1),
        ] {
            run_step(&mut set, &mut j, &step, 20).unwrap();
        }

        assert_eq!(j.touched_boards(), vec![u(101), u(102), u(103)]);
        assert_eq!(j.kept_boards(), vec![(u(101), vec![u(1), u(2), u(3)])]);
    }

    #[test]
    fn every_rule_refuses_and_leaves_the_structure_as_it_was() {
        type Row = (&'static str, fn() -> BoardSet, BoardStep);
        let rows: Vec<Row> = vec![
            ("NIL_USER_ID", two_boards, seat(102, 0, 1)),
            ("BOARD_NOT_FOUND", two_boards, seat(109, 5, 0)),
            ("BOARD_NOT_FOUND", two_boards, seat(0, 5, 0)),
            ("BOARD_FULL", full_board, seat(101, 5, 3)),
            ("POSITION_NOT_NEXT", two_boards, seat(102, 5, 0)),
            ("POSITION_NOT_NEXT", two_boards, seat(102, 5, 2)),
            ("USER_ALREADY_ON_BOARD", two_boards, seat(102, 4, 1)),
            ("BOARD_NOT_FOUND", two_boards, unseat(109, 4)),
            ("USER_NOT_ON_BOARD", two_boards, unseat(102, 3)),
            ("BOARD_NOT_FOUND", two_boards, unseat(0, 4)),
            ("USER_NOT_ON_BOARD", two_boards, unseat(102, 0)),
            ("BOARD_NOT_FOUND", full_board, split(109, 1, GOOD)),
            ("BOARD_NOT_FOUND", full_board, split(0, 1, GOOD)),
            ("BOARD_NOT_FULL", two_boards, split(102, 4, GOOD)),
            ("BOARD_SEQS_EXHAUSTED", out_of_numbers, split(101, 1, GOOD)),
            ("NEW_BOARD_COUNT", full_board, split(101, 1, &[])),
            (
                "NEW_BOARD_COUNT",
                full_board,
                split(101, 1, &[(102, 1, &[2, 3])]),
            ),
            (
                "NEW_BOARD_COUNT",
                full_board,
                split(101, 1, &[(102, 1, &[2]), (103, 2, &[3]), (104, 3, &[4])]),
            ),
            (
                "NIL_BOARD_ID",
                full_board,
                split(101, 1, &[(102, 1, &[2]), (0, 2, &[3])]),
            ),
            (
                "BOARD_ID_IN_USE",
                full_board,
                split(101, 1, &[(101, 1, &[2]), (103, 2, &[3])]),
            ),
            (
                "BOARD_ID_IN_USE",
                full_board,
                split(101, 1, &[(102, 1, &[2]), (102, 2, &[3])]),
            ),
            (
                "BOARD_SEQ_NOT_NEXT",
                full_board,
                split(101, 1, &[(102, 0, &[2]), (103, 1, &[3])]),
            ),
            (
                "BOARD_SEQ_NOT_NEXT",
                full_board,
                split(101, 1, &[(102, 1, &[2]), (103, 3, &[3])]),
            ),
            (
                "NEW_BOARD_EMPTY",
                full_board,
                split(101, 1, &[(102, 1, &[2, 3]), (103, 2, &[])]),
            ),
            (
                "NEW_BOARD_TOO_LARGE",
                full_board,
                split(101, 1, &[(102, 1, &[2, 2, 2, 2]), (103, 2, &[3])]),
            ),
            ("USER_NOT_ON_BOARD", full_board, split(101, 9, GOOD)),
            ("USER_NOT_ON_BOARD", full_board, split(101, 0, GOOD)),
            (
                "CYCLED_USER_LISTED",
                full_board,
                split(101, 1, &[(102, 1, &[2, 1]), (103, 2, &[3])]),
            ),
            (
                "USER_NOT_ON_BOARD",
                full_board,
                split(101, 1, &[(102, 1, &[2, 9]), (103, 2, &[3])]),
            ),
            (
                "USER_NOT_ON_BOARD",
                full_board,
                split(101, 1, &[(102, 1, &[2, 0]), (103, 2, &[3])]),
            ),
            (
                "USER_LISTED_TWICE",
                full_board,
                split(101, 1, &[(102, 1, &[2]), (103, 2, &[3, 2])]),
            ),
            (
                "USER_NOT_LISTED",
                tall_board,
                split(101, 1, &[(102, 1, &[2, 3, 4]), (103, 2, &[5, 6])]),
            ),
            ("BOARD_NOT_FOUND", two_boards, dissolve(109, &[])),
            ("BOARD_NOT_FOUND", two_boards, dissolve(0, &[])),
            ("USER_IDS_MISMATCH", full_board, dissolve(101, &[1, 0, 3])),
            ("USER_IDS_MISMATCH", full_board, dissolve(101, &[])),
            ("USER_IDS_MISMATCH", full_board, dissolve(101, &[1, 2])),
            ("USER_IDS_MISMATCH", full_board, dissolve(101, &[1, 3, 2])),
            (
                "USER_IDS_MISMATCH",
                full_board,
                dissolve(101, &[1, 2, 3, 4]),
            ),
        ];
        for (code, start, step) in rows {
            let mut set = start();
            let before = snapshot(&set);
            for refused in [
                set.clone()
                    .check_board_change(std::slice::from_ref(&step), 30),
                set.apply_board_change(std::slice::from_ref(&step), 30),
            ] {
                match refused {
                    Err(BoardChangeError::StepRefused {
                        index: 0, reason, ..
                    }) => {
                        assert_eq!(reason.rule_code(), code, "{step:?}: {reason}");
                    }
                    other => panic!("{step:?} answered {other:?}"),
                }
            }
            assert_eq!(snapshot(&set), before, "{step:?}");
        }
    }

    const GOOD: &[(u128, u64, &[u128])] = &[(102, 1, &[2]), (103, 2, &[3])];

    fn out_of_numbers() -> BoardSet {
        let mut set = full_board();
        set.next_board_seq = MAX_RESTORED_BOARD_SEQ;
        set
    }

    /// One full 2x2 board. Board 101 holds 1 to 7.
    fn tall_board() -> BoardSet {
        let mut set = BoardSet::new(2, 2, u(101), 10).unwrap();
        let steps: Vec<_> = (0..7u32).map(|i| seat(101, u128::from(i) + 1, i)).collect();
        set.apply_board_change(&steps, 10).unwrap();
        set
    }

    #[test]
    fn a_refusal_after_other_steps_puts_everything_back() {
        let mut set = two_boards();
        let before = snapshot(&set);

        let refused = set.apply_board_change(
            &[
                seat(102, 5, 1),
                seat(102, 6, 2),
                split(102, 4, &[(104, 3, &[5]), (105, 4, &[6])]),
                dissolve(103, &[3]),
                seat(103, 4, 1),
            ],
            30,
        );

        assert_eq!(
            refused.unwrap_err().to_string(),
            format!(
                "step 4 (seat) refused: the structure holds no board {}",
                u(103)
            )
        );
        assert_eq!(snapshot(&set), before);
    }

    #[test]
    fn a_split_stops_at_the_last_number_a_restore_accepts() {
        let mut set = full_board();
        let at = |next: u64| split(101, 1, &[(102, next, &[2]), (103, next + 1, &[3])]);

        set.next_board_seq = MAX_RESTORED_BOARD_SEQ - 1;
        let before = snapshot(&set);
        assert_eq!(
            set.apply_board_change(&[at(set.next_board_seq)], 20)
                .unwrap_err()
                .to_string(),
            "step 0 (split) refused: the step needs 2 new board seqs; 1 are left"
        );
        assert_eq!(snapshot(&set), before);

        set.next_board_seq = MAX_RESTORED_BOARD_SEQ - 2;
        set.apply_board_change(&[at(set.next_board_seq)], 20)
            .unwrap();
        assert_eq!(set.next_board_seq, MAX_RESTORED_BOARD_SEQ);
        assert_eq!(set.validate_restored(), Ok(()));
    }

    #[test]
    fn dissolve_names_the_first_place_the_lists_differ() {
        for (users, part) in [
            (&[1, 3][..], "at position 1: user_ids has "),
            (&[1, 2][..], "at position 2: user_ids has nobody, "),
            (&[1, 2, 3, 4][..], ", the board has nobody"),
        ] {
            let text = full_board()
                .apply_board_change(&[dissolve(101, users)], 20)
                .unwrap_err()
                .to_string();
            assert!(text.contains(part), "{text}");
        }
    }
}
