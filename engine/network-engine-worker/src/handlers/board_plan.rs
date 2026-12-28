use std::collections::HashMap;

use network_engine::board_plan::{BoardPlanError, BoardSet, CycleEvent, CycledMemberOutcome};
use network_engine::commission::{CalculationError, calculate_board_commissions};
use network_engine::config::{
    BoardPlanStructureConfig, CompensationPlan, PlanStructureId, StructureConfig,
};
use network_engine::rank::DistributorPrimitives;
use network_engine::serde_helpers::{null_as_empty, null_as_empty_unique_uuid_keys};
use serde::de::IgnoredAny;
use uuid::Uuid;

use super::common::{
    extract_structure_name, parse_params, parse_params_as, plan_structure_not_found,
    refuse_unusable, require_plan, tree_exists_message,
};
use crate::protocol::{Request, Response};
use crate::state::{TreeInstance, WorkerState};

// --- Board plan helpers ---

/// Reads the "structure" param and looks up the board plan that it names.
pub(super) fn named_board_set<'a>(
    state: &'a WorkerState,
    request: &Request,
) -> Result<&'a BoardSet, Response> {
    let params = parse_params(request)?;
    let structure = extract_structure_name(&params, &request.id)?;
    refuse_unusable(state, &structure, &request.id)?;
    match state.trees.get(&structure) {
        Some(TreeInstance::BoardSet(set)) => Ok(set),
        other => Err(not_a_board_plan(other, &structure, &request.id)),
    }
}

/// Looks up a board plan by structure name (mutable).
pub(super) fn get_board_set_mut<'a>(
    state: &'a mut WorkerState,
    structure: &str,
    request_id: &str,
) -> Result<&'a mut BoardSet, Response> {
    refuse_unusable(state, structure, request_id)?;
    match state.trees.get_mut(structure) {
        Some(TreeInstance::BoardSet(set)) => Ok(set),
        other => Err(not_a_board_plan(other.as_deref(), structure, request_id)),
    }
}

fn not_a_board_plan(found: Option<&TreeInstance>, structure: &str, request_id: &str) -> Response {
    let (code, state) = match found {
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

// --- Board plan handlers ---

/// Creates a board plan with one empty board.
pub(crate) fn handle_create_board_plan(state: &mut WorkerState, request: &Request) -> Response {
    #[derive(serde::Deserialize)]
    struct Params {
        structure: String,
        width: u8,
        height: u8,
        // Params sent as a JSON array are read in field order, so this key keeps its place.
        config: Option<IgnoredAny>,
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

    if params.config.is_some() {
        return Response::error(
            request.id.clone(),
            "INVALID_PARAMS",
            "create_board_plan takes no settings; sent: config",
        );
    }
    let refuse_absent = |name: &str| {
        Response::error(
            request.id.clone(),
            "INVALID_PARAMS",
            format!("create_board_plan got no {name}"),
        )
    };
    let Some(first_board_id) = params.first_board_id else {
        return refuse_absent("first_board_id");
    };
    let Some(timestamp) = params.timestamp else {
        return refuse_absent("timestamp");
    };

    match BoardSet::new(params.width, params.height, first_board_id, timestamp) {
        Ok(set) => {
            state
                .trees
                .insert(params.structure, TreeInstance::BoardSet(set));
            Response::success(request.id.clone(), serde_json::json!({"created": true}))
        }
        Err(e) => {
            let code = match &e {
                BoardPlanError::NilBoardId => "INVALID_PARAMS",
                BoardPlanError::InvalidDimensions { .. } => "INVALID_DIMENSIONS",
            };
            Response::error(request.id.clone(), code, e.to_string())
        }
    }
}

/// Handle `get_board_plan`: every board, with its people in seat order.
pub(crate) fn handle_get_board_plan(state: &WorkerState, request: &Request) -> Response {
    match named_board_set(state, request) {
        Ok(set) => Response::success(request.id.clone(), set.state()),
        Err(resp) => resp,
    }
}

/// Calculates board cycle commissions for a set of cycle events.
/// `distributors` needs an entry for every cycled member.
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
        // counts", which is every first period. Two keys for one UUID are
        // refused (MLM-1365).
        #[serde(default, deserialize_with = "null_as_empty_unique_uuid_keys")]
        period_cycle_counts: HashMap<Uuid, u32>,
        // Required and null-tolerant. Two keys for one UUID, repeated or
        // respelled, are refused (MLM-1271).
        #[serde(deserialize_with = "null_as_empty_unique_uuid_keys")]
        distributors: HashMap<Uuid, DistributorPrimitives>,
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

    match calculate_board_commissions(
        &events,
        &params.period_cycle_counts,
        &params.distributors,
        &structure.board_cycling,
        &plan.eligibility,
        minor_units,
    ) {
        Ok(result) => Response::success(request.id.clone(), &result),
        Err(e) => Response::error(request.id.clone(), "CALCULATION_ERROR", e.to_string()),
    }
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
            r#"{"id":"bp-1","op":"board_calculate_commissions","params":{"structure":"BoardTest","plan_structure_id":"5a000000-0000-4000-8000-000000000002","cycle_events":[],"period_cycle_counts":{},"distributors":{}}}"#,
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
            r#"{"id":"bp-2","op":"board_calculate_commissions","params":{"structure":"BoardTest","plan_structure_id":"5a000000-0000-4000-8000-000000000002","cycle_events":[{"structure_id":"BoardTest","board_id":"00000000-0000-0000-0000-000000000010","cycled_member":"00000000-0000-0000-0000-000000000001","new_boards":[],"re_entry_board":null}],"period_cycle_counts":{},"distributors":{}}}"#,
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
                "cycle_events": cycles,
                "distributors": {}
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

    #[test]
    fn calculate_refuses_the_waiting_outcome() {
        let good = pay_request(
            "5a000000-0000-4000-8000-000000000002",
            &["BoardTest".into()],
        );
        let mut params: serde_json::Value = serde_json::from_str(good.params.get()).unwrap();
        params["cycle_events"][0]["cycled_member_outcome"] = serde_json::json!("waiting");
        let request = serde_json::json!({
            "id": "bp-6", "op": "board_calculate_commissions", "params": params
        });
        let request: Request = serde_json::from_str(&request.to_string()).unwrap();

        let (code, message) = refused(&state_with_base_currency("USD"), &request);

        assert_eq!(code, "INVALID_PARAMS");
        assert!(
            message.contains(
                "cycle_events[0].cycled_member_outcome: unknown variant `waiting`, expected `reentered` or `finished`"
            ),
            "{message}"
        );
    }

    /// The request without its null `structure_id`.
    fn null_removed(request: &Request) -> String {
        let params = request.params.get();
        let without = params.replace(r#""structure_id":null"#, r#""unused":null"#);
        assert_ne!(params, without);
        format!(r#"{{"id":"bp-4","op":"board_calculate_commissions","params":{without}}}"#)
    }

    const MEMBER_1: &str = "00000000-0000-0000-0000-000000000001";
    const MEMBER_2: &str = "00000000-0000-0000-0000-000000000002";
    const MEMBER_3: &str = "00000000-0000-0000-0000-000000000003";

    /// Reads a request from its JSON.
    fn request_from(value: serde_json::Value) -> Request {
        serde_json::from_str(&value.to_string()).unwrap()
    }

    /// A "BoardTest" pay request with these cycled members and this `distributors` value.
    fn paying(members: &[&str], distributors: serde_json::Value) -> Request {
        request_from(paying_json(members, distributors))
    }

    /// The JSON of `paying`, for a test that edits it first.
    fn paying_json(members: &[&str], distributors: serde_json::Value) -> serde_json::Value {
        let cycles: Vec<serde_json::Value> = members
            .iter()
            .map(|member| {
                serde_json::json!({
                    "structure_id": "BoardTest",
                    "board_id": "00000000-0000-0000-0000-000000000010",
                    "cycled_member": member, "new_boards": [], "re_entry_board": null,
                    "cycled_member_outcome": "finished"
                })
            })
            .collect();
        serde_json::json!({
            "id": "bp-6", "op": "board_calculate_commissions",
            "params": {
                "structure": "BoardTest",
                "plan_structure_id": "5a000000-0000-4000-8000-000000000002",
                "cycle_events": cycles, "distributors": distributors
            }
        })
    }

    /// One `distributors` entry.
    fn facts(personal_volume: i64, has_order_in_period: bool) -> serde_json::Value {
        serde_json::json!({
            "personal_volume": personal_volume, "retail_volume": 0, "status": "active",
            "has_order_in_period": has_order_in_period, "active_products": []
        })
    }

    /// The code and message of a refused request.
    fn refused(state: &WorkerState, request: &Request) -> (String, String) {
        let resp = handle_board_calculate_commissions(state, request);
        assert!(resp.result.is_none());
        let err = resp.error.expect("expected an error response");
        (err.code, err.message)
    }

    #[test]
    fn a_cycled_member_with_no_entry_refuses_the_request_naming_the_lowest() {
        let state = state_with_base_currency("USD");
        let request = paying(
            &[MEMBER_3, MEMBER_2],
            serde_json::json!({ MEMBER_1: facts(100, true) }),
        );
        assert_eq!(
            refused(&state, &request),
            (
                "CALCULATION_ERROR".to_string(),
                format!("cycled member {MEMBER_2} has no entry in distributors")
            )
        );
    }

    #[test]
    fn a_null_distributors_reads_as_empty() {
        let state = state_with_base_currency("USD");
        assert_eq!(
            refused(&state, &paying(&[MEMBER_1], serde_json::Value::Null)),
            (
                "CALCULATION_ERROR".to_string(),
                format!("cycled member {MEMBER_1} has no entry in distributors")
            )
        );
        let resp =
            handle_board_calculate_commissions(&state, &paying(&[], serde_json::Value::Null));
        assert!(resp.ok);
    }

    #[test]
    fn an_absent_distributors_is_refused() {
        let state = state_with_base_currency("USD");
        let mut request = paying_json(&[], serde_json::json!({}));
        request["params"]
            .as_object_mut()
            .unwrap()
            .remove("distributors");
        let (code, message) = refused(&state, &request_from(request));
        assert_eq!(code, "INVALID_PARAMS");
        assert!(
            message.contains("missing field `distributors`"),
            "{message}"
        );
    }

    #[test]
    fn a_negative_volume_is_refused_even_for_a_member_who_did_not_cycle() {
        let state = state_with_base_currency("USD");
        let request = paying(
            &[MEMBER_1],
            serde_json::json!({
                MEMBER_1: facts(100, true), MEMBER_3: facts(-2, true), MEMBER_2: facts(-1, true)
            }),
        );
        assert_eq!(
            refused(&state, &request),
            (
                "CALCULATION_ERROR".to_string(),
                format!(
                    "distributors entry for {MEMBER_2} has personal_volume -1; it must not be negative"
                )
            )
        );
    }

    #[test]
    fn the_last_three_refusals_keep_their_order() {
        let both = paying(
            &[MEMBER_1],
            serde_json::json!({ MEMBER_2: facts(-1, true) }),
        );
        let (code, message) = refused(&state_with_base_currency("ZZZ"), &both);
        assert_eq!(code, "CALCULATION_ERROR");
        assert_eq!(
            message,
            r#"plan base_currency "ZZZ" is not in the minor-unit table"#
        );
        let (_, message) = refused(&state_with_base_currency("USD"), &both);
        assert_eq!(
            message,
            format!(
                "distributors entry for {MEMBER_2} has personal_volume -1; it must not be negative"
            )
        );
    }

    #[test]
    fn one_member_named_by_two_keys_is_refused_in_either_order() {
        let state = state_with_base_currency("USD");
        let lower = "aaaaaaaa-0000-4000-8000-00000000000a";
        let upper = "AAAAAAAA-0000-4000-8000-00000000000A";
        let (paid, unpaid) = (facts(100, true), facts(100, false));
        // Two spellings, then one key repeated.
        for (first, second) in [
            (
                format!(r#""{lower}":{paid}"#),
                format!(r#""{upper}":{unpaid}"#),
            ),
            (
                format!(r#""{upper}":{unpaid}"#),
                format!(r#""{lower}":{paid}"#),
            ),
            (
                format!(r#""{lower}":{paid}"#),
                format!(r#""{lower}":{unpaid}"#),
            ),
            (
                format!(r#""{lower}":{unpaid}"#),
                format!(r#""{lower}":{paid}"#),
            ),
        ] {
            let text = format!(
                r#"{{"id":"bp-7","op":"board_calculate_commissions","params":{{"structure":"BoardTest","plan_structure_id":"5a000000-0000-4000-8000-000000000002","cycle_events":[],"distributors":{{{first},{second}}}}}}}"#
            );
            let request: Request = serde_json::from_str(&text).unwrap();
            let (code, message) = refused(&state, &request);
            assert_eq!(code, "INVALID_PARAMS");
            assert!(
                message.contains(&format!("{lower} is named by two keys")),
                "{message}"
            );
        }
    }

    #[test]
    fn the_handler_pays_by_the_loaded_plan_eligibility() {
        let mut state = state_with_base_currency("USD");
        state
            .plan
            .as_mut()
            .unwrap()
            .eligibility
            .require_order_in_period = true;
        let request = paying(
            &[MEMBER_1],
            serde_json::json!({ MEMBER_1: facts(100, false) }),
        );
        let resp = handle_board_calculate_commissions(&state, &request);
        let raw = resp.result.expect("expected a result");
        let result: serde_json::Value = serde_json::from_str(raw.get()).unwrap();
        assert_eq!(result["earnings"][0]["dollar_amount"], 0);
        assert_eq!(
            result["earnings"][0]["failed_eligibility_rules"],
            serde_json::json!(["require_order_in_period"])
        );
    }
}
