//! The board change-set ops: check_board_change, apply_board_change.

use network_engine::board_plan::change::refusal::BoardChangeError;
use network_engine::board_plan::change::{self, BoardStep};
use network_engine::serde_helpers::null_as_empty;
use serde::Deserialize;

use super::board_plan::{get_board_set_mut, named_board_set};
use super::change_set::{ChangeCall, ChangeSetError, refuse_blank_event_id, run_change_set};
use super::common::parse_params_as;
use crate::protocol::{Request, Response};
use crate::state::WorkerState;

#[derive(Deserialize)]
struct CheckParams {
    structure: String,
    #[serde(deserialize_with = "null_as_empty")]
    steps: Vec<BoardStep>,
    changed_at: i64,
}

#[derive(Deserialize)]
struct ApplyParams {
    structure: String,
    #[serde(deserialize_with = "null_as_empty")]
    steps: Vec<BoardStep>,
    changed_at: i64,
    event_id: String,
}

/// Handle `check_board_change`: run a change set's checks and leave the boards as they were.
pub(crate) fn handle_check_board_change(state: &mut WorkerState, request: &Request) -> Response {
    if let Err(resp) = named_board_set(state, request) {
        return resp;
    }
    let p: CheckParams = match parse_params_as(&request.params) {
        Ok(p) => p,
        Err(msg) => return Response::error(request.id.clone(), "INVALID_PARAMS", msg),
    };
    run_change(state, request, &p.structure, &p.steps, p.changed_at, None)
}

/// Handle `apply_board_change`: apply a change set whole, or leave the boards as they were.
pub(crate) fn handle_apply_board_change(state: &mut WorkerState, request: &Request) -> Response {
    if let Err(resp) = named_board_set(state, request) {
        return resp;
    }
    let p: ApplyParams = match parse_params_as(&request.params) {
        Ok(p) => p,
        Err(msg) => return Response::error(request.id.clone(), "INVALID_PARAMS", msg),
    };
    if let Err(resp) = refuse_blank_event_id(&request.id, "apply_board_change", &p.event_id) {
        return resp;
    }
    let event_id = Some(p.event_id);
    run_change(
        state,
        request,
        &p.structure,
        &p.steps,
        p.changed_at,
        event_id,
    )
}

fn run_change(
    state: &mut WorkerState,
    request: &Request,
    structure: &str,
    steps: &[BoardStep],
    changed_at: i64,
    event_id: Option<String>,
) -> Response {
    let apply = event_id.is_some();
    let (op, done) = if apply {
        ("apply_board_change", "applied")
    } else {
        ("check_board_change", "checked")
    };
    let call = ChangeCall {
        request_id: &request.id,
        op,
        structure,
        event_id,
    };
    let outcome = run_change_set(
        state,
        call,
        |state, structure| get_board_set_mut(state, structure, &request.id),
        |set| {
            if apply {
                set.apply_board_change(steps, changed_at)
            } else {
                set.check_board_change(steps, changed_at)
            }
        },
    );
    match outcome {
        Ok(()) => Response::success(request.id.clone(), serde_json::json!({ done: true })),
        Err(resp) => resp,
    }
}

impl ChangeSetError for BoardChangeError {
    type Phase = change::Phase;

    const RESTORE: Self::Phase = change::Phase::Restore;

    fn phase_in_progress() -> Option<Self::Phase> {
        change::phase_in_progress()
    }

    fn undo_failed(&self) -> bool {
        matches!(self, BoardChangeError::RestoreFailed { .. })
    }

    fn refusal(self, request_id: &str) -> Response {
        refusal_response(request_id, self)
    }
}

/// Maps a `BoardChangeError` to a `Response` with its wire code.
fn refusal_response(request_id: &str, e: BoardChangeError) -> Response {
    let (code, message) = match &e {
        BoardChangeError::StepRefused {
            index,
            kind,
            reason,
        } => (
            "CHANGE_STEP_REFUSED",
            format!(
                "step {index} ({kind}) refused: {}: {reason}",
                reason.rule_code()
            ),
        ),
        BoardChangeError::RestoreFailed { .. } => ("TREE_UNUSABLE", e.to_string()),
    };
    Response::error(request_id.to_string(), code, message)
}

#[cfg(test)]
mod tests {
    use network_engine::board_plan::change::refusal::BoardStepRefusal;
    use uuid::Uuid;

    use crate::handlers::common::every_variant;

    #[test]
    fn the_shared_rule_list_matches_every_board_step_refusal() {
        let (board_id, user_id) = (Uuid::from_u128(1), Uuid::from_u128(2));
        let refusals = every_variant! {
            BoardStepRefusal::NilUserId => BoardStepRefusal::NilUserId,
            BoardStepRefusal::NilBoardId => BoardStepRefusal::NilBoardId,
            BoardStepRefusal::BoardNotFound(_) => BoardStepRefusal::BoardNotFound(board_id),
            BoardStepRefusal::BoardFull { .. } => BoardStepRefusal::BoardFull { board_id, seats: 3 },
            BoardStepRefusal::BoardNotFull { .. } => BoardStepRefusal::BoardNotFull {
                board_id,
                filled: 1,
                seats: 3,
            },
            BoardStepRefusal::PositionNotNext { .. } => BoardStepRefusal::PositionNotNext {
                board_id,
                position: 2,
                next: 1,
            },
            BoardStepRefusal::UserAlreadyOnBoard { .. } => {
                BoardStepRefusal::UserAlreadyOnBoard { user_id, board_id }
            },
            BoardStepRefusal::UserNotOnBoard { .. } => {
                BoardStepRefusal::UserNotOnBoard { user_id, board_id }
            },
            BoardStepRefusal::NewBoardCount { .. } => {
                BoardStepRefusal::NewBoardCount { found: 1, width: 2 }
            },
            BoardStepRefusal::BoardIdInUse(_) => BoardStepRefusal::BoardIdInUse(board_id),
            BoardStepRefusal::BoardSeqNotNext { .. } => BoardStepRefusal::BoardSeqNotNext {
                board_id,
                seq: 4,
                next: 3,
            },
            BoardStepRefusal::BoardSeqsExhausted { .. } => {
                BoardStepRefusal::BoardSeqsExhausted { needed: 2, left: 1 }
            },
            BoardStepRefusal::NewBoardEmpty(_) => BoardStepRefusal::NewBoardEmpty(board_id),
            BoardStepRefusal::NewBoardTooLarge { .. } => BoardStepRefusal::NewBoardTooLarge {
                board_id,
                listed: 4,
                seats: 3,
            },
            BoardStepRefusal::CycledUserListed(_) => BoardStepRefusal::CycledUserListed(user_id),
            BoardStepRefusal::UserListedTwice(_) => BoardStepRefusal::UserListedTwice(user_id),
            BoardStepRefusal::UserNotListed { .. } => {
                BoardStepRefusal::UserNotListed { user_id, board_id }
            },
            BoardStepRefusal::UserIdsMismatch { .. } => BoardStepRefusal::UserIdsMismatch {
                board_id,
                position: 0,
                listed: Some(user_id),
                seated: None,
            },
        };
        let mut raised: Vec<&str> = refusals.iter().map(|r| r.rule_code()).collect();
        raised.sort_unstable();

        let listed: Vec<String> = serde_json::from_str(include_str!(
            "../../../testdata/contracts/lists/board_step_rules.json"
        ))
        .unwrap();

        assert_eq!(listed, raised);
    }
}
