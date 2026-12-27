use std::collections::HashMap;

use network_engine::board_plan::{BoardPlanEngine, BoardSet, CycleEvent, CycledMemberOutcome};
use network_engine::commission::{CalculationError, calculate_board_commissions};
use network_engine::config::board_plan::BoardPlanConfig;
use network_engine::config::{
    BoardPlanStructureConfig, CompensationPlan, PlanStructureId, StructureConfig,
};
use network_engine::serde_helpers::null_as_empty;
use uuid::Uuid;

use super::common::{
    extract_structure_name, parse_params, parse_params_as, parse_uuid, plan_structure_not_found,
    refuse_unusable, require_plan, tree_exists_message,
};
use crate::protocol::{Request, Response};
use crate::state::{TreeInstance, WorkerState};

// --- Board plan helpers ---

/// Looks up a board plan engine by structure name (mutable).
fn get_board_plan_mut<'a>(
    state: &'a mut WorkerState,
    structure: &str,
    request_id: &str,
) -> Result<&'a mut BoardPlanEngine, Response> {
    refuse_unusable(state, structure, request_id)?;
    match state.trees.get_mut(structure) {
        Some(TreeInstance::BoardPlan(engine)) => Ok(engine),
        Some(TreeInstance::BoardSet(_)) => Err(holds_no_settings(structure, request_id)),
        Some(_) => Err(Response::error(
            request_id.to_string(),
            "INVALID_PARAMS",
            format!("structure '{}' is not a board plan", structure),
        )),
        None => Err(Response::error(
            request_id.to_string(),
            "STRUCTURE_NOT_FOUND",
            format!("structure '{}' not found", structure),
        )),
    }
}

/// Looks up a board plan engine by structure name (immutable).
fn get_board_plan<'a>(
    state: &'a WorkerState,
    structure: &str,
    request_id: &str,
) -> Result<&'a BoardPlanEngine, Response> {
    refuse_unusable(state, structure, request_id)?;
    match state.trees.get(structure) {
        Some(TreeInstance::BoardPlan(engine)) => Ok(engine),
        Some(TreeInstance::BoardSet(_)) => Err(holds_no_settings(structure, request_id)),
        Some(_) => Err(Response::error(
            request_id.to_string(),
            "INVALID_PARAMS",
            format!("structure '{}' is not a board plan", structure),
        )),
        None => Err(Response::error(
            request_id.to_string(),
            "STRUCTURE_NOT_FOUND",
            format!("structure '{}' not found", structure),
        )),
    }
}

fn holds_no_settings(structure: &str, request_id: &str) -> Response {
    Response::error(
        request_id.to_string(),
        "UNSUPPORTED_OP",
        format!("structure '{structure}' is a board plan with no settings"),
    )
}

/// Reads the "structure" param and looks up the board plan with no settings that it names.
pub(super) fn named_board_set<'a>(
    state: &'a WorkerState,
    request: &Request,
) -> Result<&'a BoardSet, Response> {
    let params = parse_params(request)?;
    let structure = extract_structure_name(&params, &request.id)?;
    refuse_unusable(state, &structure, &request.id)?;
    match state.trees.get(&structure) {
        Some(TreeInstance::BoardSet(set)) => Ok(set),
        other => Err(not_a_board_set(other, &structure, &request.id)),
    }
}

/// Looks up a board plan with no settings by structure name (mutable).
pub(super) fn get_board_set_mut<'a>(
    state: &'a mut WorkerState,
    structure: &str,
    request_id: &str,
) -> Result<&'a mut BoardSet, Response> {
    refuse_unusable(state, structure, request_id)?;
    match state.trees.get_mut(structure) {
        Some(TreeInstance::BoardSet(set)) => Ok(set),
        other => Err(not_a_board_set(other.as_deref(), structure, request_id)),
    }
}

fn not_a_board_set(found: Option<&TreeInstance>, structure: &str, request_id: &str) -> Response {
    let (code, state) = match found {
        Some(TreeInstance::BoardPlan(_)) => ("UNSUPPORTED_OP", "is a board plan with settings"),
        Some(_) => ("INVALID_PARAMS", "is not a board plan"),
        None => ("STRUCTURE_NOT_FOUND", "not found"),
    };
    Response::error(
        request_id.to_string(),
        code,
        format!("structure '{structure}' {state}"),
    )
}

/// Finds a board plan structure in a plan by its ID.
fn find_board_plan_structure(
    plan: &CompensationPlan,
    id: PlanStructureId,
) -> Option<&BoardPlanStructureConfig> {
    plan.structures.iter().find_map(|s| match s {
        StructureConfig::BoardPlan(c) if c.id == id => Some(c),
        _ => None,
    })
}

/// Reads the optional `upline` param as a list of UUIDs.
fn parse_upline(params: &serde_json::Value, request_id: &str) -> Result<Vec<Uuid>, Response> {
    let refuse =
        |message: String| Response::error(request_id.to_string(), "INVALID_PARAMS", message);
    match params.get("upline") {
        None | Some(serde_json::Value::Null) => Ok(Vec::new()),
        Some(serde_json::Value::Array(entries)) => entries
            .iter()
            .enumerate()
            .map(|(index, entry)| {
                entry
                    .as_str()
                    .and_then(|s| Uuid::parse_str(s).ok())
                    .ok_or_else(|| {
                        refuse(format!(
                            "upline entry {index} is not a UUID string: {entry}"
                        ))
                    })
            })
            .collect(),
        Some(other) => Err(refuse(format!(
            "upline must be an array of UUID strings, got {other}"
        ))),
    }
}

/// Maps a `BoardPlanError` to a `Response` with an appropriate error code.
fn board_plan_error_to_response(
    request_id: &str,
    e: network_engine::board_plan::BoardPlanError,
) -> Response {
    let code = match &e {
        network_engine::board_plan::BoardPlanError::MemberAlreadyExists(_) => {
            "MEMBER_ALREADY_EXISTS"
        }
        network_engine::board_plan::BoardPlanError::MemberAwaitingReassignment(_) => {
            "MEMBER_AWAITING_REASSIGNMENT"
        }
        network_engine::board_plan::BoardPlanError::BoardNotFound(_) => "BOARD_NOT_FOUND",
        network_engine::board_plan::BoardPlanError::MemberNotFound(_) => "MEMBER_NOT_FOUND",
        network_engine::board_plan::BoardPlanError::NilBoardId
        | network_engine::board_plan::BoardPlanError::NilSponsor(_)
        | network_engine::board_plan::BoardPlanError::UplineWithoutSponsor { .. }
        | network_engine::board_plan::BoardPlanError::InvalidUpline { .. } => "INVALID_PARAMS",
        network_engine::board_plan::BoardPlanError::NoBoardsAvailable => "NO_BOARDS_AVAILABLE",
        network_engine::board_plan::BoardPlanError::BoardFull { .. } => "BOARD_FULL",
        network_engine::board_plan::BoardPlanError::InvalidDimensions { .. } => {
            "INVALID_DIMENSIONS"
        }
    };
    Response::error(request_id.to_string(), code, e.to_string())
}

// --- Board plan handlers ---

/// Creates a board plan, with settings or for change sets.
///
/// Params: structure, width, height, timestamp, and either config or first_board_id.
pub(crate) fn handle_create_board_plan(state: &mut WorkerState, request: &Request) -> Response {
    #[derive(serde::Deserialize)]
    struct Params {
        structure: String,
        width: u8,
        height: u8,
        config: Option<BoardPlanConfig>,
        // Params sent as a JSON array are read in field order, so a new field goes last.
        #[serde(default)]
        timestamp: Option<i64>,
        #[serde(default)]
        first_board_id: Option<Uuid>,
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

    let (width, height) = (params.width, params.height);
    let created = match (params.config, params.first_board_id, params.timestamp) {
        (Some(config), None, timestamp) => {
            BoardPlanEngine::new(width, height, config, timestamp.unwrap_or(0))
                .map(TreeInstance::BoardPlan)
        }
        (None, Some(first_board_id), Some(timestamp)) => {
            BoardSet::new(width, height, first_board_id, timestamp).map(TreeInstance::BoardSet)
        }
        (config, first_board_id, _) => {
            let found = match (config, first_board_id) {
                (None, None) => "neither config nor first_board_id",
                (None, Some(_)) => "first_board_id without timestamp",
                (Some(_), _) => "both config and first_board_id",
            };
            return Response::error(
                request.id.clone(),
                "INVALID_PARAMS",
                format!("create_board_plan got {found}"),
            );
        }
    };
    match created {
        Ok(instance) => {
            state.trees.insert(params.structure, instance);
            Response::success(request.id.clone(), serde_json::json!({"created": true}))
        }
        Err(e) => board_plan_error_to_response(&request.id, e),
    }
}

/// Handle `get_board_plan`: every board, with its people in seat order.
pub(crate) fn handle_get_board_plan(state: &WorkerState, request: &Request) -> Response {
    match named_board_set(state, request) {
        Ok(set) => Response::success(request.id.clone(), set.state()),
        Err(resp) => resp,
    }
}

/// Adds a member to a board plan structure.
///
/// Params: structure, user_id, sponsor_id, optional upline, timestamp.
pub(crate) fn handle_board_add_member(state: &mut WorkerState, request: &Request) -> Response {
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
    let upline = match parse_upline(&params, &request.id) {
        Ok(u) => u,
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

    let engine = match get_board_plan_mut(state, &structure, &request.id) {
        Ok(e) => e,
        Err(resp) => return resp,
    };

    match engine.add_member(user_id, sponsor_id, &upline, timestamp) {
        Ok(result) => Response::success(request.id.clone(), &result),
        Err(e) => board_plan_error_to_response(&request.id, e),
    }
}

/// Removes a member from a board plan structure.
///
/// Params: structure, user_id, timestamp.
pub(crate) fn handle_board_remove_member(state: &mut WorkerState, request: &Request) -> Response {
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

    let engine = match get_board_plan_mut(state, &structure, &request.id) {
        Ok(e) => e,
        Err(resp) => return resp,
    };

    match engine.remove_member(user_id, timestamp) {
        Ok(result) => Response::success(request.id.clone(), &result),
        Err(e) => board_plan_error_to_response(&request.id, e),
    }
}

/// Compresses inactive members out of their boards.
///
/// Params: structure, member_ids (array of UUID strings), timestamp.
pub(crate) fn handle_board_compress_inactive(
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
    let member_ids: Vec<Uuid> = match params.get("member_ids").and_then(|v| v.as_array()) {
        Some(arr) => {
            let mut ids = Vec::with_capacity(arr.len());
            for val in arr {
                match val.as_str().and_then(|s| Uuid::parse_str(s).ok()) {
                    Some(id) => ids.push(id),
                    None => {
                        return Response::error(
                            request.id.clone(),
                            "INVALID_UUID",
                            "member_ids must be an array of valid UUID strings",
                        );
                    }
                }
            }
            ids
        }
        None => {
            return Response::error(
                request.id.clone(),
                "MISSING_PARAM",
                "missing member_ids (must be array of UUID strings)",
            );
        }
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

    let engine = match get_board_plan_mut(state, &structure, &request.id) {
        Ok(e) => e,
        Err(resp) => return resp,
    };

    match engine.compress_inactive(member_ids, timestamp) {
        Ok(result) => Response::success(request.id.clone(), &result),
        Err(e) => board_plan_error_to_response(&request.id, e),
    }
}

/// Detects boards that have stalled (no activity since cutoff).
///
/// Params: structure, cutoff_timestamp.
pub(crate) fn handle_board_detect_stalled(state: &WorkerState, request: &Request) -> Response {
    let params = match parse_params(request) {
        Ok(p) => p,
        Err(resp) => return resp,
    };
    let structure = match params.get("structure").and_then(|v| v.as_str()) {
        Some(s) => s,
        None => {
            return Response::error(
                request.id.clone(),
                "MISSING_PARAM",
                "missing structure name",
            );
        }
    };
    let cutoff_timestamp = match params.get("cutoff_timestamp").and_then(|v| v.as_i64()) {
        Some(ts) => ts,
        None => {
            return Response::error(
                request.id.clone(),
                "MISSING_PARAM",
                "missing or invalid cutoff_timestamp (must be integer)",
            );
        }
    };

    let engine = match get_board_plan(state, structure, &request.id) {
        Ok(e) => e,
        Err(resp) => return resp,
    };

    let stalled = engine.detect_stalled_boards(cutoff_timestamp);
    Response::success(request.id.clone(), &stalled)
}

/// Dissolves a board, moving its members to the displaced pool, and reports
/// the boards the drain then cycled. Refuses a full board with `BOARD_FULL`.
///
/// Params: structure, board_id, timestamp.
pub(crate) fn handle_board_dissolve(state: &mut WorkerState, request: &Request) -> Response {
    let params = match parse_params(request) {
        Ok(p) => p,
        Err(resp) => return resp,
    };
    let structure = match extract_structure_name(&params, &request.id) {
        Ok(s) => s,
        Err(resp) => return resp,
    };
    let board_id = match parse_uuid(&params, "board_id", &request.id) {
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

    let engine = match get_board_plan_mut(state, &structure, &request.id) {
        Ok(e) => e,
        Err(resp) => return resp,
    };

    match engine.dissolve_board(board_id, timestamp) {
        Ok(result) => Response::success(request.id.clone(), &result),
        Err(e) => board_plan_error_to_response(&request.id, e),
    }
}

/// Returns a board's state by board_id.
///
/// Params: structure, board_id.
pub(crate) fn handle_board_get_state(state: &WorkerState, request: &Request) -> Response {
    let params = match parse_params(request) {
        Ok(p) => p,
        Err(resp) => return resp,
    };
    let structure = match params.get("structure").and_then(|v| v.as_str()) {
        Some(s) => s,
        None => {
            return Response::error(
                request.id.clone(),
                "MISSING_PARAM",
                "missing structure name",
            );
        }
    };
    let board_id = match parse_uuid(&params, "board_id", &request.id) {
        Ok(id) => id,
        Err(resp) => return resp,
    };

    let engine = match get_board_plan(state, structure, &request.id) {
        Ok(e) => e,
        Err(resp) => return resp,
    };

    match engine.get_board(board_id) {
        Some(board) => Response::success(request.id.clone(), board),
        None => Response::error(
            request.id.clone(),
            "BOARD_NOT_FOUND",
            format!("board '{}' not found", board_id),
        ),
    }
}

/// Returns which board a member is on.
///
/// Params: structure, user_id.
pub(crate) fn handle_board_get_member(state: &WorkerState, request: &Request) -> Response {
    let params = match parse_params(request) {
        Ok(p) => p,
        Err(resp) => return resp,
    };
    let structure = match params.get("structure").and_then(|v| v.as_str()) {
        Some(s) => s,
        None => {
            return Response::error(
                request.id.clone(),
                "MISSING_PARAM",
                "missing structure name",
            );
        }
    };
    let user_id = match parse_uuid(&params, "user_id", &request.id) {
        Ok(id) => id,
        Err(resp) => return resp,
    };

    let engine = match get_board_plan(state, structure, &request.id) {
        Ok(e) => e,
        Err(resp) => return resp,
    };

    match engine.get_member_board(user_id) {
        Some(board_id) => Response::success(
            request.id.clone(),
            serde_json::json!({"board_id": board_id.to_string()}),
        ),
        None => Response::success(request.id.clone(), serde_json::Value::Null),
    }
}

/// Returns all board summaries for a board plan structure.
///
/// Params: structure.
pub(crate) fn handle_board_list(state: &WorkerState, request: &Request) -> Response {
    let params = match parse_params(request) {
        Ok(p) => p,
        Err(resp) => return resp,
    };
    let structure = match params.get("structure").and_then(|v| v.as_str()) {
        Some(s) => s,
        None => {
            return Response::error(
                request.id.clone(),
                "MISSING_PARAM",
                "missing structure name",
            );
        }
    };

    let engine = match get_board_plan(state, structure, &request.id) {
        Ok(e) => e,
        Err(resp) => return resp,
    };

    let boards = engine.list_boards();
    Response::success(request.id.clone(), &boards)
}

/// Calculates board cycle commissions for a set of cycle events.
pub(crate) fn handle_board_calculate_commissions(
    state: &WorkerState,
    request: &Request,
) -> Response {
    // Config comes from the loaded plan, never from request params (HEU-603).
    //
    // Do not require the held board. A cycle can be paid after its board is gone.
    let plan = match require_plan(state, &request.id) {
        Ok(p) => p,
        Err(resp) => return resp,
    };

    /// One cycle to pay, and the structure that made it.
    #[derive(serde::Deserialize)]
    struct PaidCycle {
        structure_id: String,
        // Keep these fields written out. With serde flatten, a bad value's error loses its field name.
        board_id: Uuid,
        cycled_member: Uuid,
        new_boards: Vec<Uuid>,
        re_entry_board: Option<Uuid>,
        cycled_member_outcome: CycledMemberOutcome,
    }

    #[derive(serde::Deserialize)]
    struct Params {
        structure: String,
        plan_structure_id: PlanStructureId,
        // Required, but tolerant of an explicit null: a nil Go slice marshals
        // to null rather than []. Deliberately not `default` — an absent
        // cycle_events is a caller bug, and on a money path a loud
        // INVALID_PARAMS beats silently paying zero.
        #[serde(deserialize_with = "null_as_empty")]
        cycle_events: Vec<PaidCycle>,
        // Optional *and* null-tolerant: absent and null both mean "no prior
        // counts", which is every first period.
        #[serde(default, deserialize_with = "null_as_empty")]
        period_cycle_counts: HashMap<Uuid, u32>,
    }

    let params: Params = match parse_params_as(&request.params) {
        Ok(p) => p,
        Err(e) => return Response::error(request.id.clone(), "INVALID_PARAMS", e),
    };
    let mut events = Vec::with_capacity(params.cycle_events.len());
    for (i, cycle) in params.cycle_events.into_iter().enumerate() {
        if cycle.structure_id != params.structure {
            return Response::error(
                request.id.clone(),
                "CYCLE_STRUCTURE_MISMATCH",
                format!(
                    "cycle_events[{i}] has structure_id '{}'; the request's structure is '{}'",
                    cycle.structure_id, params.structure
                ),
            );
        }
        events.push(CycleEvent {
            board_id: cycle.board_id,
            cycled_member: cycle.cycled_member,
            new_boards: cycle.new_boards,
            re_entry_board: cycle.re_entry_board,
            cycled_member_outcome: cycle.cycled_member_outcome,
        });
    }
    if let Err(resp) = refuse_unusable(state, &params.structure, &request.id) {
        return resp;
    }

    let id = params.plan_structure_id;
    let structure = match find_board_plan_structure(plan, id) {
        Some(s) => s,
        None => return plan_structure_not_found(plan, id, "board plan", &request.id),
    };

    let Some(minor_units) = network_engine::currency::minor_units(&plan.volume.base_currency)
    else {
        return Response::error(
            request.id.clone(),
            "CALCULATION_ERROR",
            CalculationError::UnknownCurrency(plan.volume.base_currency.clone()).to_string(),
        );
    };

    let result = calculate_board_commissions(
        &events,
        &params.period_cycle_counts,
        &structure.board_cycling,
        minor_units,
    );

    Response::success(request.id.clone(), &result)
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::state::UnusableTree;

    fn state_with_base_currency(code: &str) -> WorkerState {
        let fixture: serde_json::Value = serde_json::from_str(include_str!(
            "../../../testdata/contracts/board_calculate_commissions.json"
        ))
        .unwrap();
        let setup: serde_json::Value =
            serde_json::from_str(fixture["setup_raw"][0].as_str().unwrap()).unwrap();
        let mut plan = setup["params"].clone();
        plan["volume"]["base_currency"] = code.into();
        WorkerState {
            plan: Some(serde_json::from_value(plan).unwrap()),
            ..WorkerState::default()
        }
    }

    fn calculate_request() -> Request {
        serde_json::from_str(
            r#"{"id":"bp-1","op":"board_calculate_commissions","params":{"structure":"BoardTest","plan_structure_id":"5a000000-0000-4000-8000-000000000002","cycle_events":[],"period_cycle_counts":{}}}"#,
        )
        .unwrap()
    }

    #[test]
    fn calculate_refuses_a_base_currency_missing_from_the_table() {
        let resp = handle_board_calculate_commissions(
            &state_with_base_currency("ZZZ"),
            &calculate_request(),
        );
        let err = resp.error.expect("expected an error response");
        assert_eq!(err.code, "CALCULATION_ERROR");
        assert_eq!(
            err.message,
            r#"plan base_currency "ZZZ" is not in the minor-unit table"#
        );
    }

    #[test]
    fn calculate_accepts_a_base_currency_in_the_table() {
        let resp = handle_board_calculate_commissions(
            &state_with_base_currency("USD"),
            &calculate_request(),
        );
        assert!(resp.ok);
    }

    #[test]
    fn calculate_refuses_an_event_without_an_outcome() {
        let request: Request = serde_json::from_str(
            r#"{"id":"bp-2","op":"board_calculate_commissions","params":{"structure":"BoardTest","plan_structure_id":"5a000000-0000-4000-8000-000000000002","cycle_events":[{"structure_id":"BoardTest","board_id":"00000000-0000-0000-0000-000000000010","cycled_member":"00000000-0000-0000-0000-000000000001","new_boards":[],"re_entry_board":null}],"period_cycle_counts":{}}}"#,
        )
        .unwrap();

        let resp = handle_board_calculate_commissions(&state_with_base_currency("USD"), &request);

        let err = resp.error.expect("expected an error response");
        assert_eq!(err.code, "INVALID_PARAMS");
        assert!(
            err.message.contains("cycled_member_outcome"),
            "{}",
            err.message
        );
    }

    /// A pay request for "BoardTest" with one cycle for each structure ID given.
    fn pay_request(plan_structure_id: &str, structure_ids: &[serde_json::Value]) -> Request {
        let cycles: Vec<serde_json::Value> = structure_ids
            .iter()
            .map(|id| {
                serde_json::json!({
                    "structure_id": id,
                    "board_id": "00000000-0000-0000-0000-000000000010",
                    "cycled_member": "00000000-0000-0000-0000-000000000001",
                    "new_boards": [], "re_entry_board": null,
                    "cycled_member_outcome": "finished"
                })
            })
            .collect();
        let request = serde_json::json!({
            "id": "bp-3", "op": "board_calculate_commissions",
            "params": {
                "structure": "BoardTest", "plan_structure_id": plan_structure_id,
                "cycle_events": cycles
            }
        });
        serde_json::from_str(&request.to_string()).unwrap()
    }

    #[test]
    fn a_cycle_from_another_structure_is_refused_before_the_structure_is_looked_up() {
        const UNKNOWN: &str = "5a000000-0000-4000-8000-0000000000ff";
        let mut state = state_with_base_currency("ZZZ");
        state.unusable.insert(
            "BoardTest".to_string(),
            UnusableTree {
                phase: None,
                event_id: None,
                cause: "test".to_string(),
            },
        );
        let refusal = |state: &WorkerState, structure_ids: &[serde_json::Value]| {
            let resp =
                handle_board_calculate_commissions(state, &pay_request(UNKNOWN, structure_ids));
            assert!(resp.result.is_none());
            let err = resp.error.expect("expected an error response");
            (err.code, err.message)
        };
        let ids = ["BoardTest".into(), "Other".into(), "Third".into()];

        let (code, message) = refusal(&state, &ids);

        assert_eq!(code, "CYCLE_STRUCTURE_MISMATCH");
        assert_eq!(
            message,
            "cycle_events[1] has structure_id 'Other'; the request's structure is 'BoardTest'"
        );
        assert_eq!(refusal(&state, &ids[..1]).0, "TREE_UNUSABLE");
        state.unusable.clear();
        assert_eq!(refusal(&state, &ids[..1]).0, "PLAN_STRUCTURE_NOT_FOUND");
        let unreadable = [serde_json::Value::Null];
        assert_eq!(refusal(&state, &unreadable).0, "INVALID_PARAMS");
        assert_eq!(refusal(&WorkerState::default(), &unreadable).0, "NO_PLAN");
    }

    #[test]
    fn calculate_refuses_a_cycle_that_names_no_structure() {
        const BOARD: &str = "5a000000-0000-4000-8000-000000000002";
        let state = state_with_base_currency("USD");
        let null = pay_request(BOARD, &["Other".into(), serde_json::Value::Null]);
        let absent = serde_json::from_str(&null_removed(&null)).unwrap();
        for (request, want) in [
            (null, "invalid type: null, expected a string"),
            (absent, "missing field `structure_id`"),
        ] {
            let err = handle_board_calculate_commissions(&state, &request)
                .error
                .expect("expected an error response");
            assert_eq!(err.code, "INVALID_PARAMS");
            assert!(err.message.contains(want), "{}", err.message);
        }
    }

    #[test]
    fn calculate_names_the_field_of_a_cycle_that_it_cannot_read() {
        let state = state_with_base_currency("USD");
        for (field, bad) in [
            ("board_id", serde_json::json!("nope")),
            ("cycled_member", serde_json::json!("nope")),
            ("new_boards", serde_json::Value::Null),
            ("re_entry_board", serde_json::json!(5)),
            ("cycled_member_outcome", serde_json::json!("lost")),
        ] {
            let good = pay_request(
                "5a000000-0000-4000-8000-000000000002",
                &["BoardTest".into()],
            );
            let mut params: serde_json::Value = serde_json::from_str(good.params.get()).unwrap();
            params["cycle_events"][0][field] = bad;
            let request = serde_json::json!({
                "id": "bp-5", "op": "board_calculate_commissions", "params": params
            });
            let request: Request = serde_json::from_str(&request.to_string()).unwrap();

            let err = handle_board_calculate_commissions(&state, &request)
                .error
                .expect("expected an error response");

            assert_eq!(err.code, "INVALID_PARAMS");
            let path = format!("cycle_events[0].{field}: ");
            assert!(err.message.contains(&path), "{}", err.message);
        }
    }

    /// The request without its null `structure_id`.
    fn null_removed(request: &Request) -> String {
        let params = request.params.get();
        let without = params.replace(r#""structure_id":null"#, r#""unused":null"#);
        assert_ne!(params, without);
        format!(r#"{{"id":"bp-4","op":"board_calculate_commissions","params":{without}}}"#)
    }
}
