//! The change-set ops: get_subtree, check_change, apply_change.

use std::panic::{self, AssertUnwindSafe};

use network_engine::serde_helpers::null_as_empty;
use network_engine::tree::change::{self, ChangeError, ChangeSets, Step};
use serde::Deserialize;
use uuid::Uuid;

use super::common::{
    change_error_to_response, get_tree, parse_params, parse_params_as, tree_error_to_response,
    unusable_response,
};
use crate::protocol::{Request, Response};
use crate::state::{TreeInstance, UnusableTree, WorkerState};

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
    if p.event_id.trim().is_empty() {
        return Response::error(
            request.id.clone(),
            "INVALID_PARAMS",
            format!(
                "apply_change got event_id {:?}; it must be non-empty",
                p.event_id
            ),
        );
    }
    run_change(state, request, &p.structure, &p.steps, Some(p.event_id))
}

/// Answers a missing, unusable or unknown structure the way `get_subtree` does.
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
    let Some(tree) = state.trees.get_mut(structure) else {
        return Response::error(
            request.id.clone(),
            "STRUCTURE_NOT_FOUND",
            format!("structure '{structure}' not found"),
        );
    };
    let apply = event_id.is_some();
    let op = if apply {
        "apply_change"
    } else {
        "check_change"
    };
    // A panic leaves the tree half-changed. The tree is marked unusable, not restored.
    let outcome = panic::catch_unwind(AssertUnwindSafe(|| match tree {
        TreeInstance::Unilevel(t) => Some(invoke(t, steps, apply)),
        TreeInstance::Binary(t) => Some(invoke(t, steps, apply)),
        TreeInstance::Matrix(t) => Some(invoke(t, steps, apply)),
        _ => None,
    }));
    let unusable = |cause: String, phase: Option<String>| UnusableTree {
        phase,
        event_id: event_id.clone(),
        cause,
    };
    match outcome {
        Err(payload) => {
            let text = panic_text(payload.as_ref());
            let phase = change::phase_in_progress().map(|ph| ph.to_string());
            let u = unusable(format!("{op} panicked: {text}"), phase);
            let resp = unusable_response(&request.id, structure, &u);
            state.unusable.insert(structure.to_string(), u);
            resp
        }
        Ok(None) => Response::error(
            request.id.clone(),
            "UNSUPPORTED_OP",
            format!("{op} needs a unilevel, binary or matrix tree"),
        ),
        Ok(Some(Err(e @ ChangeError::RestoreFailed { .. }))) => {
            let u = unusable(
                format!("{op} failed: {e}"),
                Some(change::Phase::Restore.to_string()),
            );
            let resp = unusable_response(&request.id, structure, &u);
            state.unusable.insert(structure.to_string(), u);
            resp
        }
        Ok(Some(Err(e))) => change_error_to_response(&request.id, e),
        Ok(Some(Ok(result))) if apply => Response::success(request.id.clone(), &result),
        Ok(Some(Ok(_))) => {
            Response::success(request.id.clone(), serde_json::json!({"checked": true}))
        }
    }
}

/// The text a panic carried, when it carried text.
fn panic_text(payload: &(dyn std::any::Any + Send)) -> String {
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
