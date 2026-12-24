//! The streamline change-set ops: check_stream_change, apply_stream_change.

use std::panic::{self, AssertUnwindSafe};

use network_engine::serde_helpers::null_as_empty;
use network_engine::streamline::change::refusal::StreamChangeError;
use network_engine::streamline::change::{self, StreamStep};
use serde::Deserialize;

use super::change::panic_text;
use super::common::{parse_params_as, unusable_response};
use super::streamline::{get_streamline_mut, named_streamline};
use crate::protocol::{Request, Response};
use crate::state::{UnusableTree, WorkerState};

#[derive(Deserialize)]
struct CheckParams {
    structure: String,
    #[serde(deserialize_with = "null_as_empty")]
    steps: Vec<StreamStep>,
}

#[derive(Deserialize)]
struct ApplyParams {
    structure: String,
    #[serde(deserialize_with = "null_as_empty")]
    steps: Vec<StreamStep>,
    event_id: String,
}

/// Handle `check_stream_change`: run a change set's checks and leave the streamline as it was.
pub(crate) fn handle_check_stream_change(state: &mut WorkerState, request: &Request) -> Response {
    if let Err(resp) = named_streamline(state, request) {
        return resp;
    }
    let p: CheckParams = match parse_params_as(&request.params) {
        Ok(p) => p,
        Err(msg) => return Response::error(request.id.clone(), "INVALID_PARAMS", msg),
    };
    run_change(state, request, &p.structure, &p.steps, None)
}

/// Handle `apply_stream_change`: apply a change set whole, or leave the streamline as it was.
pub(crate) fn handle_apply_stream_change(state: &mut WorkerState, request: &Request) -> Response {
    if let Err(resp) = named_streamline(state, request) {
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
                "apply_stream_change got event_id {:?}; it must be non-empty",
                p.event_id
            ),
        );
    }
    run_change(state, request, &p.structure, &p.steps, Some(p.event_id))
}

fn run_change(
    state: &mut WorkerState,
    request: &Request,
    structure: &str,
    steps: &[StreamStep],
    event_id: Option<String>,
) -> Response {
    let engine = match get_streamline_mut(state, structure, &request.id) {
        Ok(engine) => engine,
        Err(resp) => return resp,
    };
    let apply = event_id.is_some();
    let (op, done) = if apply {
        ("apply_stream_change", "applied")
    } else {
        ("check_stream_change", "checked")
    };
    // A panic can leave the streamline changed. It is marked unusable, not restored.
    let outcome = panic::catch_unwind(AssertUnwindSafe(|| {
        if apply {
            engine.apply_stream_change(steps)
        } else {
            engine.check_stream_change(steps)
        }
    }));
    let (cause, phase) = match outcome {
        Ok(Ok(())) => {
            return Response::success(request.id.clone(), serde_json::json!({ done: true }));
        }
        Ok(Err(e @ StreamChangeError::RestoreFailed { .. })) => {
            (format!("{op} failed: {e}"), Some(change::Phase::Restore))
        }
        Ok(Err(e)) => return refusal_response(&request.id, e),
        Err(payload) => (
            format!("{op} panicked: {}", panic_text(payload.as_ref())),
            change::phase_in_progress(),
        ),
    };
    let unusable = UnusableTree {
        phase: phase.map(|phase| phase.to_string()),
        event_id,
        cause,
    };
    let resp = unusable_response(&request.id, structure, &unusable);
    state.unusable.insert(structure.to_string(), unusable);
    resp
}

/// Maps a `StreamChangeError` to a `Response` with its wire code.
fn refusal_response(request_id: &str, e: StreamChangeError) -> Response {
    let (code, message) = match &e {
        StreamChangeError::HoldsSettings => ("UNSUPPORTED_OP", e.to_string()),
        StreamChangeError::StepRefused {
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
        StreamChangeError::FinalStateRefused(_) => ("CHANGE_FINAL_STATE_REFUSED", e.to_string()),
        StreamChangeError::RestoreFailed { .. } => ("TREE_UNUSABLE", e.to_string()),
    };
    Response::error(request_id.to_string(), code, message)
}

#[cfg(test)]
mod tests {
    use network_engine::streamline::change::MAX_STREAMS_OPENED_PER_CHANGE;
    use network_engine::streamline::change::refusal::StreamStepRefusal;
    use uuid::Uuid;

    use crate::handlers::common::every_variant;

    #[test]
    fn the_shared_rule_list_matches_every_stream_step_refusal() {
        let (u, s) = (Uuid::from_u128(1), Uuid::from_u128(2));
        let refusals = every_variant! {
            StreamStepRefusal::NilUserId => StreamStepRefusal::NilUserId,
            StreamStepRefusal::UserAlreadyExists(_) => StreamStepRefusal::UserAlreadyExists(u),
            StreamStepRefusal::UserNotFound(_) => StreamStepRefusal::UserNotFound(u),
            StreamStepRefusal::SponsorNotFound(_) => StreamStepRefusal::SponsorNotFound(s),
            StreamStepRefusal::SponsorIsSelf(_) => StreamStepRefusal::SponsorIsSelf(u),
            StreamStepRefusal::SponsorCycle { .. } => StreamStepRefusal::SponsorCycle {
                user_id: u,
                sponsor_id: s,
            },
            StreamStepRefusal::StreamNotFound(_) => StreamStepRefusal::StreamNotFound(7),
            StreamStepRefusal::StreamIdNotNext { .. } => StreamStepRefusal::StreamIdNotNext {
                first: 5,
                next: 4,
            },
            StreamStepRefusal::StreamCountZero => StreamStepRefusal::StreamCountZero,
            StreamStepRefusal::TooManyStreamsOpened { .. } => {
                StreamStepRefusal::TooManyStreamsOpened { opened: 3, limit: 2 }
            },
            StreamStepRefusal::StreamIdsExhausted { .. } => {
                StreamStepRefusal::StreamIdsExhausted { needed: 3, left: 2 }
            },
            StreamStepRefusal::StreamAlreadyFrozen(_) => StreamStepRefusal::StreamAlreadyFrozen(1),
            StreamStepRefusal::StreamNotFrozen(_) => StreamStepRefusal::StreamNotFrozen(1),
            StreamStepRefusal::StreamNotEmpty { .. } => StreamStepRefusal::StreamNotEmpty {
                stream_id: 1,
                member_count: 2,
            },
            StreamStepRefusal::EmptyList(_) => StreamStepRefusal::EmptyList("stream_ids"),
            StreamStepRefusal::RepeatedEntry { .. } => StreamStepRefusal::RepeatedEntry {
                field: "stream_ids",
                entry: "1".into(),
            },
        };
        let mut raised: Vec<&str> = refusals.iter().map(|r| r.rule_code()).collect();
        raised.sort_unstable();

        let listed: Vec<String> = serde_json::from_str(include_str!(
            "../../../testdata/contracts/lists/stream_step_rules.json"
        ))
        .unwrap();

        assert_eq!(listed, raised);
    }

    #[test]
    fn the_shared_limit_is_the_most_streams_one_change_opens() {
        let limits: serde_json::Value = serde_json::from_str(include_str!(
            "../../../testdata/contracts/lists/stream_change_limits.json"
        ))
        .unwrap();

        assert_eq!(
            limits,
            serde_json::json!({ "max_streams_opened_per_change": MAX_STREAMS_OPENED_PER_CHANGE })
        );
    }
}
