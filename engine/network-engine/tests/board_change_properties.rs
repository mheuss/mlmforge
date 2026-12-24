//! Random change sets over a board plan that holds no settings.

use std::collections::{BTreeMap, BTreeSet};

use network_engine::board_plan::BoardSet;
use network_engine::board_plan::change::refusal::BoardChangeError;
use network_engine::board_plan::change::{BoardStep, NewBoard};
use network_engine::board_plan::set::{BoardSetState, BoardState};
use proptest::prelude::*;
use proptest::strategy::ValueTree;
use proptest::test_runner::{TestCaseError, TestRunner};
use uuid::Uuid;

/// What to plan, and three numbers to plan it with.
type Pick = (u8, usize, usize, usize);

const PEOPLE: usize = 24;

/// Whether every change set planned for a kind of pick has to apply.
fn is_valid(kind: u8) -> bool {
    matches!(kind, 0..=9 | 16 | 17)
}

/// Whether every change set planned for a kind of pick has to be refused.
fn is_broken(kind: u8) -> bool {
    matches!(kind, 10 | 11 | 14 | 18)
}

fn shapes() -> impl Strategy<Value = (u8, u8)> {
    prop_oneof![Just((2u8, 1u8)), Just((3, 1)), Just((2, 2))]
}

fn picks() -> impl Strategy<Value = Vec<Pick>> {
    prop::collection::vec((0u8..19, 0usize..1024, 0usize..1024, 0usize..1024), 1..50)
}

fn person(n: usize) -> Uuid {
    Uuid::from_u128(n as u128 + 1)
}

fn board_id(seq: u64) -> Uuid {
    Uuid::from_u128(1000 + u128::from(seq))
}

fn new_set((width, height): (u8, u8)) -> BoardSet {
    BoardSet::new(width, height, board_id(0), 0).unwrap()
}

fn seats(state: &BoardSetState) -> usize {
    network_engine::board_plan::board::total_positions(state.width, state.height)
}

fn seat(board: &BoardState, user_id: Uuid, position: usize) -> BoardStep {
    BoardStep::Seat {
        board_id: board.board_id,
        user_id,
        position: position as u32,
    }
}

/// Steps that fill a board and split it, and may seat the cycled person on a new board.
fn cycle(state: &BoardSetState, board: &BoardState, b: usize, c: usize) -> Vec<BoardStep> {
    let mut people = board.user_ids.clone();
    let mut steps = Vec::new();
    for n in 0..PEOPLE {
        let user_id = person((b + n) % PEOPLE);
        if people.len() < seats(state) && !people.contains(&user_id) {
            steps.push(seat(board, user_id, people.len()));
            people.push(user_id);
        }
    }
    let cycled_user_id = people.remove(c % people.len());
    let width = usize::from(state.width);
    let new_boards: Vec<NewBoard> = (0..width)
        .map(|i| NewBoard {
            board_id: board_id(state.next_board_seq + i as u64),
            seq: state.next_board_seq + i as u64,
            user_ids: people.iter().copied().skip(i).step_by(width).collect(),
        })
        .collect();
    let back_on = &new_boards[b % width];
    let reseat = BoardStep::Seat {
        board_id: back_on.board_id,
        user_id: cycled_user_id,
        position: back_on.user_ids.len() as u32,
    };
    steps.push(BoardStep::Split {
        board_id: board.board_id,
        cycled_user_id,
        new_boards,
    });
    if c % 3 != 0 {
        steps.push(reseat);
    }
    steps
}

fn dissolve(board: &BoardState) -> BoardStep {
    BoardStep::Dissolve {
        board_id: board.board_id,
        user_ids: board.user_ids.clone(),
    }
}

/// A copy of `state` with accepted steps carried out on it.
fn after(state: &BoardSetState, steps: &[BoardStep]) -> BoardSetState {
    let mut state = state.clone();
    steps.iter().for_each(|step| expect(&mut state, step, 0));
    state
}

/// Plans one change set, valid or not.
fn plan(state: &BoardSetState, (kind, a, b, c): Pick) -> Vec<BoardStep> {
    let board = &state.boards[a % state.boards.len()];
    let someone = person(b % PEOPLE);
    match kind {
        0..=3 => {
            let room = (0..PEOPLE)
                .map(|n| person((b + n) % PEOPLE))
                .find(|user_id| !board.user_ids.contains(user_id));
            match room {
                Some(user_id) if board.user_ids.len() < seats(state) => {
                    vec![seat(board, user_id, board.user_ids.len())]
                }
                _ => cycle(state, board, b, c),
            }
        }
        4 | 5 if !board.user_ids.is_empty() => vec![BoardStep::Unseat {
            board_id: board.board_id,
            user_id: board.user_ids[b % board.user_ids.len()],
        }],
        6 if state.boards.len() > 1 || c % 16 == 0 => vec![dissolve(board)],
        4..=9 => cycle(state, board, b, c),
        10 | 11 => {
            let mut steps = cycle(state, board, b, c);
            let split = steps.iter_mut().find(|step| is_split(step));
            break_split(split.unwrap(), a, c);
            steps
        }
        12 => {
            let mut user_ids = board.user_ids.clone();
            match c % 3 {
                0 => user_ids.push(someone),
                1 => user_ids.reverse(),
                _ => user_ids.truncate(b % seats(state)),
            }
            vec![BoardStep::Dissolve {
                board_id: board.board_id,
                user_ids,
            }]
        }
        13 => (0..1 + c % 3)
            .map(|i| raw(state, a + i, b + i, c))
            .collect(),
        14 => {
            let mut steps = cycle(state, board, b, c);
            let split = steps.iter().position(is_split);
            steps.truncate(split.unwrap());
            steps.push(seat(board, someone, seats(state)));
            steps
        }
        16 => {
            let mut steps = cycle(state, board, b, c);
            let split_once = after(state, &steps);
            let new_board = &split_once.boards[split_once.boards.len() - 1];
            steps.extend(cycle(&split_once, new_board, c, b));
            steps
        }
        17 => {
            let mut steps = cycle(state, board, b, c);
            let mut left = after(state, &steps);
            let gone = left.boards[left.boards.len() - 1].clone();
            steps.push(dissolve(&gone));
            expect(&mut left, &dissolve(&gone), 0);
            for user_id in gone.user_ids {
                let open = left.boards.iter().find(|board| {
                    board.user_ids.len() < seats(state) && !board.user_ids.contains(&user_id)
                });
                if let Some(board) = open {
                    let reseat = seat(board, user_id, board.user_ids.len());
                    expect(&mut left, &reseat, 0);
                    steps.push(reseat);
                }
            }
            steps
        }
        18 => {
            let mut steps = cycle(state, board, b, c);
            steps.push(seat(board, someone, 0));
            steps
        }
        _ => {
            let user_id = board.user_ids.first().copied().unwrap_or(someone);
            vec![seat(board, user_id, board.user_ids.len())]
        }
    }
}

/// Damages one part of a valid split.
fn break_split(step: &mut BoardStep, a: usize, c: usize) {
    let BoardStep::Split {
        board_id,
        cycled_user_id,
        new_boards,
    } = step
    else {
        panic!("{step:?} is not a split");
    };
    let i = a % new_boards.len();
    match c % 11 {
        0 => new_boards[i].board_id = Uuid::nil(),
        1 => new_boards[i].board_id = *board_id,
        2 => new_boards[1].board_id = new_boards[0].board_id,
        3 => new_boards[i].seq += 1,
        4 => new_boards[i].user_ids.clear(),
        5 => {
            let first = new_boards[i].user_ids[0];
            new_boards[i].user_ids.extend([first; 16]);
        }
        6 => new_boards[i].user_ids.push(*cycled_user_id),
        7 => {
            let first = new_boards[0].user_ids[0];
            new_boards[1].user_ids[0] = first;
        }
        8 => new_boards[i].user_ids[0] = person(PEOPLE),
        9 => {
            new_boards.pop();
        }
        _ => {
            new_boards[i].user_ids.pop();
        }
    }
}

/// One step with little regard for the boards it lands on.
fn raw(state: &BoardSetState, a: usize, b: usize, c: usize) -> BoardStep {
    let board_id = if c % 7 == 0 {
        Uuid::nil()
    } else {
        state.boards[a % state.boards.len()].board_id
    };
    let user_id = if c % 5 == 0 {
        Uuid::nil()
    } else {
        person(b % PEOPLE)
    };
    match b / PEOPLE % 3 {
        0 => BoardStep::Unseat { board_id, user_id },
        1 => BoardStep::Split {
            board_id,
            cycled_user_id: user_id,
            new_boards: vec![],
        },
        _ => BoardStep::Seat {
            board_id,
            user_id,
            position: (c % 4) as u32,
        },
    }
}

/// Carries out one accepted step on `state`.
fn expect(state: &mut BoardSetState, step: &BoardStep, at: i64) {
    let place = |state: &BoardSetState, id: Uuid| {
        let found = state.boards.iter().position(|b| b.board_id == id);
        found.unwrap_or_else(|| panic!("no board {id}"))
    };
    match step {
        BoardStep::Seat {
            board_id,
            user_id,
            position,
        } => {
            let i = place(state, *board_id);
            assert_eq!(*position as usize, state.boards[i].user_ids.len());
            state.boards[i].user_ids.push(*user_id);
            state.boards[i].last_activity_at = at;
        }
        BoardStep::Unseat { board_id, user_id } => {
            let i = place(state, *board_id);
            state.boards[i].user_ids.retain(|id| id != user_id);
            state.boards[i].last_activity_at = at;
        }
        BoardStep::Split {
            board_id,
            new_boards,
            ..
        } => {
            state.boards.remove(place(state, *board_id));
            for new in new_boards {
                assert_eq!(new.seq, state.next_board_seq);
                state.boards.push(BoardState {
                    board_id: new.board_id,
                    seq: new.seq,
                    parent_board_id: Some(*board_id),
                    created_at: at,
                    last_activity_at: at,
                    user_ids: new.user_ids.clone(),
                });
                state.next_board_seq += 1;
            }
        }
        BoardStep::Dissolve { board_id, user_ids } => {
            let board = state.boards.remove(place(state, *board_id));
            assert_eq!(*user_ids, board.user_ids);
        }
    }
}

fn snapshot(set: &BoardSet) -> serde_json::Value {
    serde_json::to_value(set).unwrap()
}

/// Restores the structure and compares it with the original.
fn assert_restores(set: &BoardSet) -> Result<(), TestCaseError> {
    let text = serde_json::to_string(set).unwrap();
    let restored: BoardSet = serde_json::from_str(&text).unwrap();
    prop_assert_eq!(restored.validate_restored(), Ok(()), "{}", text);
    prop_assert_eq!(snapshot(&restored), snapshot(set));
    prop_assert_eq!(restored.state(), set.state());
    Ok(())
}

proptest! {
    #[test]
    fn a_change_set_does_what_its_steps_say_or_nothing(shape in shapes(), picks in picks()) {
        let mut set = new_set(shape);
        for (at, pick) in (1i64..).zip(picks) {
            let mut expected = set.state();
            if expected.boards.is_empty() {
                break;
            }
            let steps = plan(&expected, pick);
            let before = snapshot(&set);

            let checked = set.check_board_change(&steps, at);
            prop_assert_eq!(&snapshot(&set), &before, "after checking {:?}", steps);

            let applied = set.apply_board_change(&steps, at);
            prop_assert_eq!(&applied, &checked, "{:?}", steps);
            if is_valid(pick.0) {
                prop_assert_eq!(&applied, &Ok(()), "{:?}", steps);
            }
            prop_assert!(applied.is_err() || !is_broken(pick.0), "{:?}", steps);
            if applied.is_err() {
                prop_assert_eq!(&snapshot(&set), &before, "after refusing {:?}", steps);
                continue;
            }
            steps.iter().for_each(|step| expect(&mut expected, step, at));
            prop_assert_eq!(set.state(), expected, "{:?}", steps);
            assert_restores(&set)?;
        }
    }
}

fn is_split(step: &BoardStep) -> bool {
    matches!(step, BoardStep::Split { .. })
}

/// Names what an applied change set reached.
fn applied_names(after: &BoardSetState, steps: &[BoardStep]) -> Vec<String> {
    let mut names: Vec<String> = steps
        .iter()
        .map(|step| format!("applied {}", step.kind()))
        .collect();
    let mut seen = BTreeSet::new();
    let mut seated = after.boards.iter().flat_map(|board| &board.user_ids);
    if seated.any(|user_id| !seen.insert(user_id)) {
        names.push("one person on two boards".into());
    }
    if after.boards.is_empty() {
        names.push("applied dissolve of the last board".into());
    }
    if steps.iter().filter(|step| is_split(step)).count() > 1 {
        names.push("applied two splits in one set".into());
    }
    let dissolves = |step| matches!(step, &BoardStep::Dissolve { .. });
    if steps.len() > 1 && steps.iter().any(dissolves) {
        names.push("applied dissolve with other steps".into());
    }
    names
}

/// Fails when the generator rarely reaches a case in the list below.
#[test]
fn the_generator_reaches_each_listed_case() {
    let mut runner = TestRunner::deterministic();
    let mut reached: BTreeMap<String, usize> = BTreeMap::new();
    for _ in 0..512 {
        let (shape, sequence) = (shapes(), picks()).new_tree(&mut runner).unwrap().current();
        let mut set = new_set(shape);
        for (at, pick) in (1i64..).zip(sequence) {
            let before = set.state();
            if before.boards.is_empty() {
                break;
            }
            let steps = plan(&before, pick);
            let names = match set.apply_board_change(&steps, at) {
                Ok(()) => applied_names(&set.state(), &steps),
                Err(BoardChangeError::StepRefused { index, reason, .. }) => {
                    let mut names = vec![format!("refused {}", reason.rule_code())];
                    if index > 0 {
                        names.push("refused after another step".into());
                    }
                    if steps[..index].iter().any(is_split) {
                        names.push("refused after a split".into());
                    }
                    names
                }
                Err(e) => panic!("{steps:?} answered {e}"),
            };
            for name in names {
                *reached.entry(name).or_default() += 1;
            }
        }
    }
    eprintln!("reached: {reached:#?}");
    for name in [
        "applied seat",
        "applied unseat",
        "applied split",
        "applied dissolve",
        "applied dissolve of the last board",
        "applied two splits in one set",
        "applied dissolve with other steps",
        "one person on two boards",
        "refused after another step",
        "refused after a split",
        "refused NIL_USER_ID",
        "refused NIL_BOARD_ID",
        "refused BOARD_NOT_FOUND",
        "refused BOARD_FULL",
        "refused BOARD_NOT_FULL",
        "refused POSITION_NOT_NEXT",
        "refused USER_ALREADY_ON_BOARD",
        "refused USER_NOT_ON_BOARD",
        "refused NEW_BOARD_COUNT",
        "refused BOARD_ID_IN_USE",
        "refused BOARD_SEQ_NOT_NEXT",
        "refused NEW_BOARD_EMPTY",
        "refused NEW_BOARD_TOO_LARGE",
        "refused CYCLED_USER_LISTED",
        "refused USER_LISTED_TWICE",
        "refused USER_NOT_LISTED",
        "refused USER_IDS_MISMATCH",
    ] {
        let count = reached.get(name).copied().unwrap_or(0);
        assert!(count >= 20, "reached {count} times: {name}");
    }
}
