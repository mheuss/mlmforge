//! The change-set ops: get_subtree, check_change, apply_change.

use network_engine::serde_helpers::null_as_empty;
use network_engine::tree::change::{self, ChangeError, ChangeSets, Step};
use serde::Deserialize;
use uuid::Uuid;

use super::change_set::{ChangeCall, ChangeSetError, refuse_blank_event_id, run_change_set};
use super::common::{
    change_error_to_response, get_tree, parse_params, parse_params_as, tree_error_to_response,
};
use crate::protocol::{Request, Response};
use crate::state::{TreeInstance, WorkerState};

#[derive(Deserialize)]
struct CheckParams {
    structure: String,
    #[serde(deserialize_with = "null_as_empty")]
    steps: Vec<Step>,
}

#[derive(Deserialize)]
struct ApplyParams {
    structure: String,
    #[serde(deserialize_with = "null_as_empty")]
    steps: Vec<Step>,
    event_id: String,
}

#[derive(Deserialize)]
struct SubtreeParams {
    user_id: Uuid,
}

/// Handle `get_subtree`: every node under a user, breadth-first.
pub(crate) fn handle_get_subtree(state: &WorkerState, request: &Request) -> Response {
    let params = match parse_params(request) {
        Ok(p) => p,
        Err(resp) => return resp,
    };
    let tree = match get_tree(state, &params, &request.id) {
        Ok(t) => t,
        Err(resp) => return resp,
    };
    let p: SubtreeParams = match parse_params_as(&request.params) {
        Ok(p) => p,
        Err(msg) => return Response::error(request.id.clone(), "INVALID_PARAMS", msg),
    };
    let result = match tree {
        TreeInstance::Unilevel(t) => t.get_subtree(p.user_id),
        TreeInstance::Binary(t) => t.get_subtree(p.user_id),
        TreeInstance::Matrix(t) => t.get_subtree(p.user_id),
        _ => {
            return Response::error(
                request.id.clone(),
                "UNSUPPORTED_OP",
                "get_subtree needs a unilevel, binary or matrix tree",
            );
        }
    };
    match result {
        Ok(nodes) => Response::success(request.id.clone(), &nodes),
        Err(e) => tree_error_to_response(&request.id, e),
    }
}

/// Handle `check_change`: run a change set's checks and leave the tree as it was.
pub(crate) fn handle_check_change(state: &mut WorkerState, request: &Request) -> Response {
    if let Err(resp) = refuse_before_parsing(state, request) {
        return resp;
    }
    let p: CheckParams = match parse_params_as(&request.params) {
        Ok(p) => p,
        Err(msg) => return Response::error(request.id.clone(), "INVALID_PARAMS", msg),
    };
    run_change(state, request, &p.structure, &p.steps, None)
}

/// Handle `apply_change`: apply a change set whole, or leave the tree as it was.
pub(crate) fn handle_apply_change(state: &mut WorkerState, request: &Request) -> Response {
    if let Err(resp) = refuse_before_parsing(state, request) {
        return resp;
    }
    let p: ApplyParams = match parse_params_as(&request.params) {
        Ok(p) => p,
        Err(msg) => return Response::error(request.id.clone(), "INVALID_PARAMS", msg),
    };
    if let Err(resp) = refuse_blank_event_id(&request.id, "apply_change", &p.event_id) {
        return resp;
    }
    run_change(state, request, &p.structure, &p.steps, Some(p.event_id))
}

/// Refuses a missing, unusable or unknown structure.
fn refuse_before_parsing(state: &WorkerState, request: &Request) -> Result<(), Response> {
    let params = parse_params(request)?;
    get_tree(state, &params, &request.id).map(|_| ())
}

fn run_change(
    state: &mut WorkerState,
    request: &Request,
    structure: &str,
    steps: &[Step],
    event_id: Option<String>,
) -> Response {
    let apply = event_id.is_some();
    let op = if apply {
        "apply_change"
    } else {
        "check_change"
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
        |state, structure| {
            state.trees.get_mut(structure).ok_or_else(|| {
                Response::error(
                    request.id.clone(),
                    "STRUCTURE_NOT_FOUND",
                    format!("structure '{structure}' not found"),
                )
            })
        },
        |tree| match tree {
            TreeInstance::Unilevel(t) => invoke(t, steps, apply).map(Some),
            TreeInstance::Binary(t) => invoke(t, steps, apply).map(Some),
            TreeInstance::Matrix(t) => invoke(t, steps, apply).map(Some),
            _ => Ok(None),
        },
    );
    match outcome {
        Err(resp) => resp,
        Ok(None) => Response::error(
            request.id.clone(),
            "UNSUPPORTED_OP",
            format!("{op} needs a unilevel, binary or matrix tree"),
        ),
        Ok(Some(result)) if apply => Response::success(request.id.clone(), &result),
        Ok(Some(_)) => Response::success(request.id.clone(), serde_json::json!({"checked": true})),
    }
}

impl ChangeSetError for ChangeError {
    type Phase = change::Phase;

    const RESTORE: Self::Phase = change::Phase::Restore;

    fn phase_in_progress() -> Option<Self::Phase> {
        change::phase_in_progress()
    }

    fn undo_failed(&self) -> bool {
        matches!(self, ChangeError::RestoreFailed { .. })
    }

    fn refusal(self, request_id: &str) -> Response {
        change_error_to_response(request_id, self)
    }
}

/// The text a panic carried, when it carried text.
pub(super) fn panic_text(payload: &(dyn std::any::Any + Send)) -> String {
    payload
        .downcast_ref::<&str>()
        .map(|s| s.to_string())
        .or_else(|| payload.downcast_ref::<String>().cloned())
        .unwrap_or_else(|| "non-string panic payload".to_string())
}

fn invoke<T: ChangeSets>(
    tree: &mut T,
    steps: &[Step],
    apply: bool,
) -> Result<change::ApplyResult, ChangeError> {
    if apply {
        tree.apply_change(steps)
    } else {
        tree.check_change(steps)
            .map(|()| change::ApplyResult::default())
    }
}

#[cfg(test)]
mod tests {
    use super::panic_text;

    #[test]
    fn panic_text_reads_a_literal_a_string_and_neither() {
        let literal: Box<dyn std::any::Any + Send> = Box::new("literal text");
        let owned: Box<dyn std::any::Any + Send> = Box::new(String::from("owned text"));
        let number: Box<dyn std::any::Any + Send> = Box::new(7_i32);

        assert_eq!(panic_text(literal.as_ref()), "literal text");
        assert_eq!(panic_text(owned.as_ref()), "owned text");
        assert_eq!(panic_text(number.as_ref()), "non-string panic payload");
    }
}
