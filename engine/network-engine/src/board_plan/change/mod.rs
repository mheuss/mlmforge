//! Ordered board changes applied whole or not at all.

#[cfg(any(test, feature = "fault-injection"))]
pub mod fault;
#[cfg(not(any(test, feature = "fault-injection")))]
mod fault;
#[cfg(test)]
mod fixtures;
mod journal;
pub mod refusal;
mod steps;

use std::cell::Cell;

use serde::{Deserialize, Serialize};
use uuid::Uuid;

use super::set::BoardSet;
use fault::Fault;
use journal::BoardJournal;
use refusal::BoardChangeError;

/// One decision in a board change set.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(tag = "kind", rename_all = "snake_case")]
pub enum BoardStep {
    Seat {
        board_id: Uuid,
        user_id: Uuid,
        position: u32,
    },
    Unseat {
        board_id: Uuid,
        user_id: Uuid,
    },
    Split {
        board_id: Uuid,
        cycled_user_id: Uuid,
        new_boards: Vec<NewBoard>,
    },
    Dissolve {
        board_id: Uuid,
        user_ids: Vec<Uuid>,
    },
}

/// One board a split makes, with its people in seat order.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct NewBoard {
    pub board_id: Uuid,
    pub seq: u64,
    pub user_ids: Vec<Uuid>,
}

/// The kind of a board step.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum BoardStepKind {
    Seat,
    Unseat,
    Split,
    Dissolve,
}

impl std::fmt::Display for BoardStepKind {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str(match self {
            BoardStepKind::Seat => "seat",
            BoardStepKind::Unseat => "unseat",
            BoardStepKind::Split => "split",
            BoardStepKind::Dissolve => "dissolve",
        })
    }
}

impl BoardStep {
    /// The step's kind.
    pub fn kind(&self) -> BoardStepKind {
        match self {
            BoardStep::Seat { .. } => BoardStepKind::Seat,
            BoardStep::Unseat { .. } => BoardStepKind::Unseat,
            BoardStep::Split { .. } => BoardStepKind::Split,
            BoardStep::Dissolve { .. } => BoardStepKind::Dissolve,
        }
    }
}

/// Where a board change set was when it stopped.
#[derive(Debug, Clone, Copy, PartialEq)]
pub enum Phase {
    Step(usize, BoardStepKind),
    Restore,
}

impl std::fmt::Display for Phase {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        match self {
            Phase::Step(i, kind) => write!(f, "step {i} ({kind})"),
            Phase::Restore => f.write_str("restore"),
        }
    }
}

thread_local! {
    static IN_PROGRESS: Cell<Option<Phase>> = const { Cell::new(None) };
}

/// The phase the last board change set on this thread was in, if it did not return.
pub fn phase_in_progress() -> Option<Phase> {
    IN_PROGRESS.with(|c| c.get())
}

fn enter(phase: Option<Phase>) {
    IN_PROGRESS.with(|c| c.set(phase));
}

#[derive(Clone, Copy, PartialEq)]
enum Effect {
    Apply,
    Check,
}

impl BoardSet {
    /// Applies `steps` whole, or refuses and leaves the boards as they were.
    pub fn apply_board_change(
        &mut self,
        steps: &[BoardStep],
        changed_at: i64,
    ) -> Result<(), BoardChangeError> {
        run(self, steps, changed_at, Effect::Apply)
    }

    /// On sound boards, answers as `apply_board_change` would. Leaves the boards as they were.
    pub fn check_board_change(
        &mut self,
        steps: &[BoardStep],
        changed_at: i64,
    ) -> Result<(), BoardChangeError> {
        run(self, steps, changed_at, Effect::Check)
    }
}

fn run(
    set: &mut BoardSet,
    steps: &[BoardStep],
    changed_at: i64,
    effect: Effect,
) -> Result<(), BoardChangeError> {
    let result = run_phases(set, steps, changed_at, effect);
    // A panic skips this line, so the phase stays set.
    enter(None);
    result
}

fn run_phases(
    set: &mut BoardSet,
    steps: &[BoardStep],
    changed_at: i64,
    effect: Effect,
) -> Result<(), BoardChangeError> {
    enter(None);
    let mut j = BoardJournal::start(set);
    let mut outcome = Ok(());
    for (index, step) in steps.iter().enumerate() {
        let kind = step.kind();
        enter(Some(Phase::Step(index, kind)));
        fault::panic_if_armed(Fault::PanicAtStep(index));
        if let Err(reason) = steps::run_step(set, &mut j, step, changed_at) {
            outcome = Err(BoardChangeError::StepRefused {
                index,
                kind,
                reason,
            });
            break;
        }
    }
    if outcome.is_ok() && effect == Effect::Apply {
        return Ok(());
    }

    enter(Some(Phase::Restore));
    fault::panic_if_armed(Fault::PanicInRestore);
    let touched = j.touched_boards();
    j.restore(set);
    match unsound_after_undo(set, &touched) {
        Some(detail) => Err(BoardChangeError::RestoreFailed {
            refusal: outcome.err().map(|e| e.to_string()),
            detail,
        }),
        None => outcome,
    }
}

/// The first fault in a board the undo wrote to.
fn unsound_after_undo(set: &BoardSet, touched: &[Uuid]) -> Option<String> {
    if fault::is_armed(Fault::FailRestore) {
        return Some("injected restore failure".into());
    }
    touched
        .iter()
        .filter_map(|id| Some((*id, set.boards.get(id)?)))
        .find_map(|(id, board)| set.board_fault(id, board))
        .map(|fault| fault.to_string())
}

#[cfg(test)]
mod tests {
    use super::fixtures::*;
    use super::*;
    use serde_json::json;
    use std::panic::{AssertUnwindSafe, catch_unwind};

    fn every_kind() -> Vec<(serde_json::Value, BoardStep)> {
        vec![
            (
                json!({"kind": "seat", "board_id": u(101), "user_id": u(1), "position": u32::MAX}),
                seat(101, 1, u32::MAX),
            ),
            (
                json!({"kind": "unseat", "board_id": u(101), "user_id": u(1)}),
                unseat(101, 1),
            ),
            (
                json!({"kind": "split", "board_id": u(101), "cycled_user_id": u(1), "new_boards": [
                    {"board_id": u(102), "seq": u64::MAX, "user_ids": [u(2)]},
                ]}),
                split(101, 1, &[(102, u64::MAX, &[2])]),
            ),
            (
                json!({"kind": "dissolve", "board_id": u(101), "user_ids": []}),
                dissolve(101, &[]),
            ),
        ]
    }

    #[test]
    fn every_kind_reads_and_writes_its_wire_shape() {
        for (wire, step) in every_kind() {
            let read: BoardStep = serde_json::from_str(&wire.to_string()).unwrap();
            assert_eq!(read, step, "{wire}");
            assert_eq!(serde_json::to_value(&step).unwrap(), wire);
            assert_eq!(wire["kind"], step.kind().to_string());
        }
    }

    #[test]
    fn every_field_is_required() {
        for (wire, _) in every_kind() {
            let new_board = wire.pointer("/new_boards/0").map(|_| "/new_boards/0");
            for at in std::iter::once("").chain(new_board) {
                for field in wire.pointer(at).unwrap().as_object().unwrap().keys() {
                    let mut short = wire.clone();
                    let object = short.pointer_mut(at).unwrap().as_object_mut().unwrap();
                    object.remove(field);

                    let read = serde_json::from_str::<BoardStep>(&short.to_string());

                    let text = read.expect_err(&short.to_string()).to_string();
                    assert!(
                        text.contains(&format!("missing field `{field}`")),
                        "{short}: {text}"
                    );
                }
            }
        }
    }

    #[test]
    fn a_panic_leaves_the_phase_it_happened_in() {
        let steps = [seat(102, 5, 1), unseat(102, 4)];
        for (fault, phase) in [
            (Fault::PanicAtStep(1), Phase::Step(1, BoardStepKind::Unseat)),
            (Fault::PanicInRestore, Phase::Restore),
        ] {
            let mut set = two_boards();
            assert_eq!(phase_in_progress(), None, "before {fault:?}");

            fault::arm(Some(fault));
            let outcome = catch_unwind(AssertUnwindSafe(|| set.check_board_change(&steps, 30)));
            fault::arm(None);

            assert!(outcome.is_err(), "{fault:?} answered {outcome:?}");
            assert_eq!(phase_in_progress(), Some(phase), "{fault:?}");

            assert_eq!(two_boards().check_board_change(&steps, 30), Ok(()));
            assert_eq!(phase_in_progress(), None, "after {fault:?}");
        }
    }

    #[test]
    fn a_failed_restore_names_the_refusal_it_was_undoing() {
        let mut set = two_boards();
        fault::arm(Some(Fault::FailRestore));
        let after_a_pass = set.check_board_change(&[seat(102, 5, 1)], 30);
        let after_a_refusal = set.apply_board_change(&[unseat(102, 9)], 30);
        fault::arm(None);

        assert_eq!(
            after_a_pass,
            Err(BoardChangeError::RestoreFailed {
                refusal: None,
                detail: "injected restore failure".into(),
            })
        );
        assert_eq!(
            after_a_refusal.unwrap_err().to_string(),
            format!(
                "the boards fail validation after an undo: injected restore failure while undoing: step 0 (unseat) refused: user {} does not sit on board {}",
                u(9),
                u(102)
            )
        );
    }

    #[test]
    fn a_touched_board_that_is_unsound_after_an_undo_is_reported() {
        // Damage written by hand before the change set, so it is still there after the undo.
        let mut set = two_boards();
        set.member_boards.remove(&u(4));

        match set.check_board_change(&[seat(102, 5, 1)], 30) {
            Err(BoardChangeError::RestoreFailed { detail, .. }) => {
                assert!(
                    detail.contains("member_boards does not put them"),
                    "{detail}"
                );
            }
            other => panic!("answered {other:?}"),
        }
    }
}
