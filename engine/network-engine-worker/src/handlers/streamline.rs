use std::collections::HashMap;

use network_engine::commission::{DistributorSnapshot, VolumeSource, calculate_streamline};
use network_engine::config::{
    CompensationPlan, PlanStructureId, StreamlineStructureConfig, StructureConfig,
};
use network_engine::serde_helpers::{null_as_empty, null_as_empty_unique_uuid_keys};
use network_engine::streamline::StreamlineEngine;
use serde::de::IgnoredAny;
use uuid::Uuid;

use super::common::{
    extract_structure_name, parse_params, parse_params_as, parse_u32_param, parse_uuid,
    plan_structure_not_found, refuse_unusable, require_plan, require_plan_identity,
    tree_exists_message,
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

// --- Streamline handlers ---

/// Handle `create_streamline`: add a streamline with no streams.
pub(crate) fn handle_create_streamline(state: &mut WorkerState, request: &Request) -> Response {
    #[derive(serde::Deserialize)]
    struct Params {
        structure: String,
        assignment_mode: Option<IgnoredAny>,
        enrollment_stream_choice: Option<IgnoredAny>,
        freeze_on_demotion: Option<IgnoredAny>,
        timestamp: Option<IgnoredAny>,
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

    let sent: Vec<&str> = [
        ("assignment_mode", params.assignment_mode),
        ("enrollment_stream_choice", params.enrollment_stream_choice),
        ("freeze_on_demotion", params.freeze_on_demotion),
        ("timestamp", params.timestamp),
    ]
    .into_iter()
    .filter_map(|(name, value)| value.map(|_| name))
    .collect();
    if !sent.is_empty() {
        return Response::error(
            request.id.clone(),
            "INVALID_PARAMS",
            format!(
                "create_streamline takes no settings; sent: {}",
                sent.join(", ")
            ),
        );
    }

    state.trees.insert(
        params.structure,
        TreeInstance::Streamline(StreamlineEngine::empty()),
    );
    Response::success(request.id.clone(), serde_json::json!({"created": true}))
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
        Some(info) => Response::success(request.id.clone(), &info),
        None => Response::error(
            request.id.clone(),
            "MEMBER_NOT_FOUND",
            format!("member not found: {user_id}"),
        ),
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

/// Finds a streamline structure in a plan by its ID.
fn find_streamline_structure(
    plan: &CompensationPlan,
    id: PlanStructureId,
) -> Option<&StreamlineStructureConfig> {
    plan.structures.iter().find_map(|s| match s {
        StructureConfig::Streamline(c) if c.id == id => Some(c),
        _ => None,
    })
}

pub(crate) fn handle_calculate_streamline(state: &WorkerState, request: &Request) -> Response {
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
        structure: String,
        plan_structure_id: PlanStructureId,
        #[serde(deserialize_with = "null_as_empty_unique_uuid_keys")]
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

    let engine = match get_streamline_ref(state, &params.structure, &request.id) {
        Ok(e) => e,
        Err(resp) => return resp,
    };

    let id = params.plan_structure_id;
    let structure = match find_streamline_structure(plan, id) {
        Some(s) => s,
        None => return plan_structure_not_found(plan, id, "streamline", &request.id),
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
