use std::collections::HashMap;

use network_engine::commission::{DistributorSnapshot, VolumeSource, calculate_streamline};
use network_engine::config::streamline::{FreezeOnDemotion, StreamAssignmentMode};
use network_engine::config::{CompensationPlan, StreamlineStructureConfig, StructureConfig};
use network_engine::serde_helpers::null_as_empty;
use network_engine::streamline::StreamlineEngine;
use network_engine::streamline::engine::{MAX_STREAM_ALLOWANCE, StreamlineConfig};
use uuid::Uuid;

use super::common::{
    extract_structure_name, parse_params, parse_params_as, parse_u32_param, parse_uuid,
    refuse_unusable, require_plan, require_plan_identity, tree_exists_message,
};
use crate::protocol::{Request, Response};
use crate::state::{TreeInstance, WorkerState};

// --- Streamline helpers ---

pub(super) fn get_streamline_mut<'a>(
    state: &'a mut WorkerState,
    structure: &str,
    request_id: &str,
) -> Result<&'a mut StreamlineEngine, Response> {
    refuse_unusable(state, structure, request_id)?;
    match state.trees.get_mut(structure) {
        Some(TreeInstance::Streamline(engine)) => Ok(engine),
        Some(_) => Err(Response::error(
            request_id.to_string(),
            "INVALID_PARAMS",
            format!("structure '{}' is not a streamline", structure),
        )),
        None => Err(Response::error(
            request_id.to_string(),
            "STRUCTURE_NOT_FOUND",
            format!("structure '{}' not found", structure),
        )),
    }
}

fn get_streamline_ref<'a>(
    state: &'a WorkerState,
    structure: &str,
    request_id: &str,
) -> Result<&'a StreamlineEngine, Response> {
    refuse_unusable(state, structure, request_id)?;
    match state.trees.get(structure) {
        Some(TreeInstance::Streamline(engine)) => Ok(engine),
        Some(_) => Err(Response::error(
            request_id.to_string(),
            "INVALID_PARAMS",
            format!("structure '{}' is not a streamline", structure),
        )),
        None => Err(Response::error(
            request_id.to_string(),
            "STRUCTURE_NOT_FOUND",
            format!("structure '{}' not found", structure),
        )),
    }
}

/// Reads the "structure" param and looks up the named streamline.
pub(super) fn named_streamline<'a>(
    state: &'a WorkerState,
    request: &Request,
) -> Result<&'a StreamlineEngine, Response> {
    let params = parse_params(request)?;
    let structure = extract_structure_name(&params, &request.id)?;
    get_streamline_ref(state, &structure, &request.id)
}

fn streamline_error_to_response(
    request_id: &str,
    e: network_engine::streamline::StreamlineError,
) -> Response {
    use network_engine::streamline::StreamlineError;
    let code = match &e {
        StreamlineError::MemberAlreadyExists(_) => "MEMBER_ALREADY_EXISTS",
        StreamlineError::MemberNotFound(_) => "MEMBER_NOT_FOUND",
        StreamlineError::SponsorNotFound(_) => "SPONSOR_NOT_FOUND",
        StreamlineError::StreamNotFound(_) => "STREAM_NOT_FOUND",
        StreamlineError::StreamFrozen(_) => "STREAM_FROZEN",
        StreamlineError::SponsorNotInStream(_, _) => "SPONSOR_NOT_IN_STREAM",
        StreamlineError::NoStreamsAvailable => "NO_STREAMS_AVAILABLE",
        StreamlineError::NoOwnedStreams(_) => "NO_OWNED_STREAMS",
        StreamlineError::StreamChoiceNotAllowed => "STREAM_CHOICE_NOT_ALLOWED",
        StreamlineError::TreeError(_) => "TREE_ERROR",
        StreamlineError::NilUserId => "NIL_USER_ID",
        StreamlineError::AllowanceAboveLimit { .. } => "INVALID_PARAMS",
        StreamlineError::StreamIdsExhausted { .. } => "STREAM_IDS_EXHAUSTED",
        StreamlineError::NoSettings => "UNSUPPORTED_OP",
    };
    Response::error(request_id.to_string(), code, e.to_string())
}

/// Reads the required `total_allowed` param.
fn parse_total_allowed(params: &serde_json::Value, request_id: &str) -> Result<u32, Response> {
    // Digits that do not fit a u32 are a number above the limit.
    if let Some(serde_json::Value::Number(sent)) = params.get("total_allowed") {
        let digits = sent.to_string();
        if digits.bytes().all(|b| b.is_ascii_digit()) && digits.parse::<u32>().is_err() {
            return Err(Response::error(
                request_id.to_string(),
                "INVALID_PARAMS",
                format!("total_allowed is {digits}; the limit is {MAX_STREAM_ALLOWANCE}"),
            ));
        }
    }
    parse_u32_param(params, "total_allowed", request_id)?.ok_or_else(|| {
        Response::error(
            request_id.to_string(),
            "MISSING_PARAM",
            "missing total_allowed",
        )
    })
}

// --- Streamline handlers ---

pub(crate) fn handle_create_streamline(state: &mut WorkerState, request: &Request) -> Response {
    #[derive(serde::Deserialize)]
    struct Params {
        structure: String,
        assignment_mode: Option<String>,
        enrollment_stream_choice: Option<bool>,
        freeze_on_demotion: Option<FreezeOnDemotion>,
        timestamp: Option<i64>,
    }

    let params: Params = match parse_params_as(&request.params) {
        Ok(p) => p,
        Err(e) => {
            return Response::error(request.id.clone(), "INVALID_PARAMS", e);
        }
    };

    if state.trees.contains_key(&params.structure) || state.unusable.contains_key(&params.structure)
    {
        let message = tree_exists_message(
            state,
            &params.structure,
            format!("structure '{}' already exists", params.structure),
        );
        return Response::error(request.id.clone(), "TREE_EXISTS", message);
    }

    let settings = [
        ("assignment_mode", params.assignment_mode.is_some()),
        (
            "enrollment_stream_choice",
            params.enrollment_stream_choice.is_some(),
        ),
        ("freeze_on_demotion", params.freeze_on_demotion.is_some()),
        ("timestamp", params.timestamp.is_some()),
    ];
    let engine = match (
        params.assignment_mode,
        params.enrollment_stream_choice,
        params.freeze_on_demotion,
        params.timestamp,
    ) {
        (None, None, None, None) => StreamlineEngine::without_settings(),
        (Some(mode), Some(enrollment_stream_choice), Some(freeze_on_demotion), Some(timestamp)) => {
            let assignment_mode = match mode.as_str() {
                "sponsor_stream" => StreamAssignmentMode::SponsorStream,
                "round_robin" => StreamAssignmentMode::RoundRobin,
                other => {
                    return Response::error(
                        request.id.clone(),
                        "INVALID_PARAMS",
                        format!("unknown assignment_mode: {}", other),
                    );
                }
            };
            let config = StreamlineConfig {
                assignment_mode,
                enrollment_stream_choice,
                freeze_on_demotion,
            };
            StreamlineEngine::new(config, timestamp)
        }
        _ => {
            let named = |sent: bool| {
                settings
                    .iter()
                    .filter(|(_, was_sent)| *was_sent == sent)
                    .map(|(name, _)| *name)
                    .collect::<Vec<_>>()
                    .join(", ")
            };
            return Response::error(
                request.id.clone(),
                "INVALID_PARAMS",
                format!(
                    "create_streamline takes all four settings or none; with a value: {}; without a value: {}",
                    named(true),
                    named(false)
                ),
            );
        }
    };

    state
        .trees
        .insert(params.structure, TreeInstance::Streamline(engine));
    Response::success(request.id.clone(), serde_json::json!({"created": true}))
}

pub(crate) fn handle_streamline_add_member(state: &mut WorkerState, request: &Request) -> Response {
    let params = match parse_params(request) {
        Ok(p) => p,
        Err(resp) => return resp,
    };
    let structure = match extract_structure_name(&params, &request.id) {
        Ok(s) => s,
        Err(resp) => return resp,
    };
    let user_id = match parse_uuid(&params, "user_id", &request.id) {
        Ok(id) => id,
        Err(resp) => return resp,
    };
    let sponsor_id = match parse_uuid(&params, "sponsor_id", &request.id) {
        Ok(id) => id,
        Err(resp) => return resp,
    };
    let timestamp = match params.get("timestamp").and_then(|v| v.as_i64()) {
        Some(ts) => ts,
        None => {
            return Response::error(
                request.id.clone(),
                "MISSING_PARAM",
                "missing or invalid timestamp (must be integer)",
            );
        }
    };
    let stream_id_override = match parse_u32_param(&params, "stream_id_override", &request.id) {
        Ok(v) => v,
        Err(resp) => return resp,
    };

    let engine = match get_streamline_mut(state, &structure, &request.id) {
        Ok(e) => e,
        Err(resp) => return resp,
    };

    match engine.add_member(user_id, sponsor_id, timestamp, stream_id_override) {
        Ok(result) => Response::success(request.id.clone(), &result),
        Err(e) => streamline_error_to_response(&request.id, e),
    }
}

pub(crate) fn handle_streamline_remove_member(
    state: &mut WorkerState,
    request: &Request,
) -> Response {
    let params = match parse_params(request) {
        Ok(p) => p,
        Err(resp) => return resp,
    };
    let structure = match extract_structure_name(&params, &request.id) {
        Ok(s) => s,
        Err(resp) => return resp,
    };
    let user_id = match parse_uuid(&params, "user_id", &request.id) {
        Ok(id) => id,
        Err(resp) => return resp,
    };
    let timestamp = match params.get("timestamp").and_then(|v| v.as_i64()) {
        Some(ts) => ts,
        None => {
            return Response::error(
                request.id.clone(),
                "MISSING_PARAM",
                "missing or invalid timestamp (must be integer)",
            );
        }
    };

    let engine = match get_streamline_mut(state, &structure, &request.id) {
        Ok(e) => e,
        Err(resp) => return resp,
    };

    match engine.remove_member(user_id, timestamp) {
        Ok(result) => Response::success(request.id.clone(), &result),
        Err(e) => streamline_error_to_response(&request.id, e),
    }
}

pub(crate) fn handle_streamline_expand_streams(
    state: &mut WorkerState,
    request: &Request,
) -> Response {
    let params = match parse_params(request) {
        Ok(p) => p,
        Err(resp) => return resp,
    };
    let structure = match extract_structure_name(&params, &request.id) {
        Ok(s) => s,
        Err(resp) => return resp,
    };
    let user_id = match parse_uuid(&params, "user_id", &request.id) {
        Ok(id) => id,
        Err(resp) => return resp,
    };
    let total_allowed = match parse_total_allowed(&params, &request.id) {
        Ok(v) => v,
        Err(resp) => return resp,
    };
    let timestamp = match params.get("timestamp").and_then(|v| v.as_i64()) {
        Some(ts) => ts,
        None => {
            return Response::error(
                request.id.clone(),
                "MISSING_PARAM",
                "missing or invalid timestamp (must be integer)",
            );
        }
    };

    let engine = match get_streamline_mut(state, &structure, &request.id) {
        Ok(e) => e,
        Err(resp) => return resp,
    };

    match engine.expand_streams(user_id, total_allowed, timestamp) {
        Ok(result) => Response::success(request.id.clone(), &result),
        Err(e) => streamline_error_to_response(&request.id, e),
    }
}

pub(crate) fn handle_streamline_update_allowance(
    state: &mut WorkerState,
    request: &Request,
) -> Response {
    let params = match parse_params(request) {
        Ok(p) => p,
        Err(resp) => return resp,
    };
    let structure = match extract_structure_name(&params, &request.id) {
        Ok(s) => s,
        Err(resp) => return resp,
    };
    let user_id = match parse_uuid(&params, "user_id", &request.id) {
        Ok(id) => id,
        Err(resp) => return resp,
    };
    let total_allowed = match parse_total_allowed(&params, &request.id) {
        Ok(v) => v,
        Err(resp) => return resp,
    };
    let timestamp = match params.get("timestamp").and_then(|v| v.as_i64()) {
        Some(ts) => ts,
        None => {
            return Response::error(
                request.id.clone(),
                "MISSING_PARAM",
                "missing or invalid timestamp (must be integer)",
            );
        }
    };

    let engine = match get_streamline_mut(state, &structure, &request.id) {
        Ok(e) => e,
        Err(resp) => return resp,
    };

    match engine.update_stream_allowance(user_id, total_allowed, timestamp) {
        Ok(result) => Response::success(request.id.clone(), &result),
        Err(e) => streamline_error_to_response(&request.id, e),
    }
}

pub(crate) fn handle_streamline_list_streams(state: &WorkerState, request: &Request) -> Response {
    let params = match parse_params(request) {
        Ok(p) => p,
        Err(resp) => return resp,
    };
    let structure = match extract_structure_name(&params, &request.id) {
        Ok(s) => s,
        Err(resp) => return resp,
    };

    let engine = match get_streamline_ref(state, &structure, &request.id) {
        Ok(e) => e,
        Err(resp) => return resp,
    };

    let summaries = engine.list_streams();
    Response::success(request.id.clone(), &summaries)
}

pub(crate) fn handle_streamline_get_member(state: &WorkerState, request: &Request) -> Response {
    let params = match parse_params(request) {
        Ok(p) => p,
        Err(resp) => return resp,
    };
    let structure = match extract_structure_name(&params, &request.id) {
        Ok(s) => s,
        Err(resp) => return resp,
    };
    let user_id = match parse_uuid(&params, "user_id", &request.id) {
        Ok(id) => id,
        Err(resp) => return resp,
    };

    let engine = match get_streamline_ref(state, &structure, &request.id) {
        Ok(e) => e,
        Err(resp) => return resp,
    };

    match engine.get_member_info(user_id) {
        Ok(info) => Response::success(request.id.clone(), &info),
        Err(e) => streamline_error_to_response(&request.id, e),
    }
}

pub(crate) fn handle_streamline_get_stream(state: &WorkerState, request: &Request) -> Response {
    let params = match parse_params(request) {
        Ok(p) => p,
        Err(resp) => return resp,
    };
    let structure = match extract_structure_name(&params, &request.id) {
        Ok(s) => s,
        Err(resp) => return resp,
    };
    let stream_id = match parse_u32_param(&params, "stream_id", &request.id) {
        Ok(Some(v)) => v,
        Ok(None) => {
            return Response::error(request.id.clone(), "MISSING_PARAM", "missing stream_id");
        }
        Err(resp) => return resp,
    };

    let engine = match get_streamline_ref(state, &structure, &request.id) {
        Ok(e) => e,
        Err(resp) => return resp,
    };

    match engine.get_stream(stream_id) {
        Some(stream) => {
            let summary = serde_json::json!({
                "id": stream.id,
                "owner_id": stream.owner_id.to_string(),
                "member_count": stream.tree.user_ids().len(),
                "frozen": stream.frozen,
                "created_at": stream.created_at,
            });
            Response::success(request.id.clone(), summary)
        }
        None => Response::error(
            request.id.clone(),
            "STREAMLINE_ERROR",
            format!("stream {} not found", stream_id),
        ),
    }
}

#[derive(serde::Deserialize)]
struct ViewParams {
    #[serde(deserialize_with = "null_as_empty")]
    user_ids: Vec<Uuid>,
    include_recruits: bool,
}

/// Handle `get_streamline_view`: the people asked for, their streams and the next stream ID.
pub(crate) fn handle_get_streamline_view(state: &WorkerState, request: &Request) -> Response {
    let engine = match named_streamline(state, request) {
        Ok(e) => e,
        Err(resp) => return resp,
    };
    let p: ViewParams = match parse_params_as(&request.params) {
        Ok(p) => p,
        Err(msg) => return Response::error(request.id.clone(), "INVALID_PARAMS", msg),
    };
    Response::success(
        request.id.clone(),
        engine.view(&p.user_ids, p.include_recruits),
    )
}

/// Handle `get_streamline`: every stream, person and true sponsor.
pub(crate) fn handle_get_streamline(state: &WorkerState, request: &Request) -> Response {
    match named_streamline(state, request) {
        Ok(engine) => Response::success(request.id.clone(), engine.state()),
        Err(resp) => resp,
    }
}

/// Resolves a streamline structure by name from a validated plan.
///
/// Co-located with its only caller, next to the other streamline lookups
/// (`get_streamline_ref`, `get_streamline_mut`), rather than in `commission.rs`
/// where its five siblings live private to that module.
fn find_streamline_structure<'a>(
    plan: &'a CompensationPlan,
    name: &str,
) -> Option<&'a StreamlineStructureConfig> {
    plan.structures.iter().find_map(|s| match s {
        StructureConfig::Streamline(c) if c.name == name => Some(c),
        _ => None,
    })
}

pub(crate) fn handle_calculate_streamline(state: &WorkerState, request: &Request) -> Response {
    // The *commission* config comes from the plan validated by handle_load_plan,
    // never from request params (HEU-583, design rationale 028). "Validated"
    // means whatever StreamlineCommissionConfig::validate checks. HEU-612 closed
    // the two holes that used to sit here: the depth limit is now enforced by
    // the walk itself, which counts levels in u16 so the break fires even at
    // commissionable_depth 255, and validate rejects a dynamic_compression
    // table that is empty, out of order, gapped, or duplicated.
    // HEU-583 is what made that validator the sole point of trust; HEU-612 is
    // what made it worth trusting.
    //
    // Two adjacent gaps are deliberately not closed here:
    //
    // - The engine's *stream* config (assignment_mode, freeze_on_demotion) still
    //   comes from create_streamline's request params and is never cross-checked
    //   against the plan's `streams` block. No divergence is reachable today
    //   because `streams` is dead config, read nowhere outside tests (HEU-558
    //   decides its semantics, which would make it live). The door itself is
    //   HEU-598, open question 1.
    // - require_plan returns whatever plan was loaded last, so a load_plan that
    //   replaces the plan while streams already exist re-rates them. Tracked by
    //   HEU-598.
    let plan = match require_plan(state, &request.id) {
        Ok(p) => p,
        Err(resp) => return resp,
    };
    let identity = match require_plan_identity(state, &request.id) {
        Ok(i) => i,
        Err(resp) => return resp,
    };

    #[derive(serde::Deserialize)]
    struct Params {
        #[serde(rename = "structure")]
        structure_name: String,
        #[serde(deserialize_with = "null_as_empty")]
        snapshots: HashMap<Uuid, DistributorSnapshot>,
        #[serde(deserialize_with = "null_as_empty")]
        volume: Vec<VolumeSource>,
    }

    let params: Params = match parse_params_as(&request.params) {
        Ok(p) => p,
        Err(e) => {
            return Response::error(request.id.clone(), "INVALID_PARAMS", e);
        }
    };

    let engine = match get_streamline_ref(state, &params.structure_name, &request.id) {
        Ok(e) => e,
        Err(resp) => return resp,
    };

    let structure = match find_streamline_structure(plan, &params.structure_name) {
        Some(s) => s,
        None => {
            return Response::error(
                request.id.clone(),
                "STRUCTURE_NOT_FOUND",
                format!("no streamline structure named '{}'", params.structure_name),
            );
        }
    };

    match calculate_streamline(
        engine,
        plan,
        structure,
        &params.snapshots,
        &params.volume,
        identity,
    ) {
        Ok(result) => Response::success(request.id.clone(), &result),
        Err(e) => Response::error(
            request.id.clone(),
            "CALCULATION_ERROR",
            format!("streamline calculation error: {}", e),
        ),
    }
}
