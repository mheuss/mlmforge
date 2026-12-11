mod handlers;
mod protocol;
mod signals;
mod state;

use std::io::{self, BufRead, Write};
use std::panic;

use tracing_subscriber::layer::SubscriberExt;
use tracing_subscriber::util::SubscriberInitExt;

use protocol::{Request, Response};
use state::WorkerState;

fn dispatch(state: &mut WorkerState, request: &Request) -> Response {
    match request.op.as_str() {
        "ping" => Response::success(
            request.id.clone(),
            serde_json::json!({ "protocol_version": protocol::PROTOCOL_VERSION }),
        ),
        "load_plan" => handlers::common::handle_load_plan(state, request),
        // Tree lifecycle
        "create_tree" => handlers::tree::handle_create_tree(state, request),
        "drop_structure" => handlers::tree::handle_drop_structure(state, request),
        // Tree mutations
        "add_root" => handlers::tree::handle_add_root(state, request),
        "add_node" => handlers::tree::handle_add_node(state, request),
        "add_node_at" => handlers::tree::handle_add_node_at(state, request),
        "remove_node" => handlers::tree::handle_remove_node(state, request),
        "place_from_tank" => handlers::tree::handle_place_from_tank(state, request),
        "get_holding_tank" => handlers::tree::handle_get_holding_tank(state, request),
        // Tree mutation checks
        "check_mutation" => handlers::tree::handle_check_mutation(state, request),
        // Tree queries
        "get_parent" => handlers::tree::handle_get_parent(state, request),
        "get_children" => handlers::tree::handle_get_children(state, request),
        "get_upline" => handlers::tree::handle_get_upline(state, request),
        "get_downline" => handlers::tree::handle_get_downline(state, request),
        "get_position" => handlers::tree::handle_get_position(state, request),
        "is_descendant_of" => handlers::tree::handle_is_descendant_of(state, request),
        // Sponsor queries
        "get_sponsor" => handlers::tree::handle_get_sponsor(state, request),
        "get_sponsor_upline" => handlers::tree::handle_get_sponsor_upline(state, request),
        "get_sponsored" => handlers::tree::handle_get_sponsored(state, request),
        "get_subtree" => handlers::change::handle_get_subtree(state, request),
        "check_change" => handlers::change::handle_check_change(state, request),
        "apply_change" => handlers::change::handle_apply_change(state, request),
        // Commission calculations
        "calculate_unilevel" => handlers::commission::handle_calculate_unilevel(state, request),
        "calculate_binary_pairing" => {
            handlers::commission::handle_calculate_binary_pairing(state, request)
        }
        "calculate_generation" => handlers::commission::handle_calculate_generation(state, request),
        "calculate_matrix" => handlers::commission::handle_calculate_matrix(state, request),
        "calculate_stairstep" => handlers::commission::handle_calculate_stairstep(state, request),
        // Board plan operations
        "create_board_plan" => handlers::board_plan::handle_create_board_plan(state, request),
        "board_add_member" => handlers::board_plan::handle_board_add_member(state, request),
        "board_remove_member" => handlers::board_plan::handle_board_remove_member(state, request),
        "board_compress_inactive" => {
            handlers::board_plan::handle_board_compress_inactive(state, request)
        }
        "board_detect_stalled" => handlers::board_plan::handle_board_detect_stalled(state, request),
        "board_dissolve" => handlers::board_plan::handle_board_dissolve(state, request),
        "board_get_state" => handlers::board_plan::handle_board_get_state(state, request),
        "board_get_member" => handlers::board_plan::handle_board_get_member(state, request),
        "board_list" => handlers::board_plan::handle_board_list(state, request),
        "board_calculate_commissions" => {
            handlers::board_plan::handle_board_calculate_commissions(state, request)
        }
        // Streamline operations
        "create_streamline" => handlers::streamline::handle_create_streamline(state, request),
        "streamline_add_member" => {
            handlers::streamline::handle_streamline_add_member(state, request)
        }
        "streamline_remove_member" => {
            handlers::streamline::handle_streamline_remove_member(state, request)
        }
        "streamline_expand_streams" => {
            handlers::streamline::handle_streamline_expand_streams(state, request)
        }
        "streamline_update_allowance" => {
            handlers::streamline::handle_streamline_update_allowance(state, request)
        }
        "streamline_list_streams" => {
            handlers::streamline::handle_streamline_list_streams(state, request)
        }
        "streamline_get_member" => {
            handlers::streamline::handle_streamline_get_member(state, request)
        }
        "streamline_get_stream" => {
            handlers::streamline::handle_streamline_get_stream(state, request)
        }
        "calculate_streamline" => handlers::streamline::handle_calculate_streamline(state, request),
        // Snapshot operations
        "take_snapshot" => handlers::snapshot::handle_take_snapshot(state, request),
        "restore_snapshot" => handlers::snapshot::handle_restore_snapshot(state, request),
        // Rank evaluation
        "evaluate_ranks" => handlers::rank::handle_evaluate_ranks(state, request),
        _ => Response::error(
            request.id.clone(),
            "UNKNOWN_OP",
            format!("unknown operation: {}", request.op),
        ),
    }
}

fn main() {
    // The worker emits engine warnings as NDJSON `signal` messages on stdout,
    // interleaved with protocol responses. Go demuxes by the "type":"signal"
    // discriminator. stdout is a LineWriter behind a reentrant lock, so a signal
    // written during dispatch flushes ahead of the response on the same thread.
    // This assumes a single-threaded worker: `main` holds the stdout lock for the
    // whole loop, so a background thread emitting an event would block. Revisit
    // if concurrency is ever added. See design-rationale 019.
    tracing_subscriber::registry()
        .with(signals::SignalLayer::new(std::io::stdout))
        .init();
    // Belt-and-suspenders: `.init()` already installs the log->tracing bridge via
    // tracing-subscriber's default `tracing-log` feature. This keeps dependency
    // `log` records routing even if that feature is turned off. No-op when the
    // bridge is already installed.
    let _ = tracing_log::LogTracer::init();

    let mut state = WorkerState::default();
    let stdin = io::stdin().lock();
    let mut stdout = io::stdout().lock();

    for line in stdin.lines() {
        let line = match line {
            Ok(l) => l,
            Err(e) => {
                eprintln!("stdin read error: {e}");
                break;
            }
        };

        let response = match serde_json::from_str::<Request>(&line) {
            Ok(request) => {
                // Set the trace context so signals emitted during dispatch carry
                // the caller's trace_id/span_id. Cleared after catch_unwind, not
                // inside it, so the clear runs even when a handler panics. That
                // keeps a stale context from leaking into the next request on this
                // long-lived thread.
                signals::set_trace_context(request.trace_id.clone(), request.span_id.clone());
                // Catch panics so a bug in one handler doesn't crash the
                // long-lived worker process and break the Go subprocess connection.
                let resp = match panic::catch_unwind(panic::AssertUnwindSafe(|| {
                    dispatch(&mut state, &request)
                })) {
                    Ok(resp) => resp,
                    Err(_) => Response::error(
                        request.id.clone(),
                        "INTERNAL_ERROR",
                        "handler panicked unexpectedly",
                    ),
                };
                signals::clear_trace_context();
                resp
            }
            Err(e) => Response::error(
                String::new(),
                "INVALID_REQUEST",
                format!("failed to parse request: {}", e),
            ),
        };

        let json = serde_json::to_string(&response).expect("response serialization is infallible");
        if writeln!(stdout, "{}", json).is_err() || stdout.flush().is_err() {
            break;
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::state::UnusableTree;

    const ROOT: &str = "00000000-0000-0000-0000-0000000000ff";

    fn req(op: &str, params: serde_json::Value) -> Request {
        serde_json::from_str(
            &serde_json::json!({"id": "t", "op": op, "params": params}).to_string(),
        )
        .unwrap()
    }

    fn wire(resp: &Response) -> serde_json::Value {
        serde_json::to_value(resp).unwrap()
    }

    fn code(resp: &Response) -> String {
        wire(resp)["error"]["code"]
            .as_str()
            .unwrap_or("")
            .to_string()
    }

    fn message(resp: &Response) -> String {
        wire(resp)["error"]["message"]
            .as_str()
            .unwrap_or("")
            .to_string()
    }

    fn unusable() -> UnusableTree {
        UnusableTree {
            phase: Some("step 2 (move)".into()),
            event_id: Some("e-1".into()),
            cause: "apply_change panicked".into(),
        }
    }

    fn assert_ok(resp: &Response) {
        assert_eq!(wire(resp)["ok"], true, "{}", message(resp));
    }

    fn unusable_tree(state: &mut WorkerState, name: &str, create: serde_json::Value) {
        assert_ok(&dispatch(state, &req("create_tree", create)));
        assert_ok(&dispatch(
            state,
            &req(
                "apply_change",
                serde_json::json!({"structure": name, "event_id": "e-0", "steps": [
                    {"kind": "place_root", "user_id": ROOT, "enrolled_at": 1},
                ]}),
            ),
        ));
        state.unusable.insert(name.into(), unusable());
    }

    fn tree_params(name: &str) -> serde_json::Value {
        serde_json::json!({
            "structure": name, "user_id": ROOT, "parent_id": ROOT, "sponsor_id": ROOT,
            "ancestor_id": ROOT, "descendant_id": ROOT, "position": 0, "enrolled_at": 2,
            "steps": [], "event_id": "e-2", "mutation": "add_root",
        })
    }

    #[test]
    fn every_tree_op_on_an_unusable_tree_answers_tree_unusable() {
        let mut state = WorkerState::default();
        unusable_tree(
            &mut state,
            "t",
            serde_json::json!({"structure": "t", "tree_type": "unilevel"}),
        );

        let p = tree_params("t");
        for op in [
            "add_root",
            "add_node",
            "add_node_at",
            "remove_node",
            "check_mutation",
            "get_parent",
            "get_children",
            "get_upline",
            "get_downline",
            "get_position",
            "is_descendant_of",
            "get_sponsor",
            "get_sponsor_upline",
            "get_sponsored",
            "take_snapshot",
            "get_subtree",
            "check_change",
            "apply_change",
        ] {
            let resp = dispatch(&mut state, &req(op, p.clone()));
            assert_eq!(code(&resp), "TREE_UNUSABLE", "op {op}: {}", message(&resp));
            assert_eq!(
                message(&resp),
                "structure 't' is unusable: apply_change panicked at step 2 (move), event e-1",
                "op {op}"
            );
        }

        let dropped = dispatch(
            &mut state,
            &req("drop_structure", serde_json::json!({"structure": "t"})),
        );
        assert_eq!(wire(&dropped)["result"]["dropped"], true);
        assert!(!state.unusable.contains_key("t"));
        let again = dispatch(
            &mut state,
            &req("drop_structure", serde_json::json!({"structure": "t"})),
        );
        assert_eq!(wire(&again)["result"]["dropped"], false);
    }

    #[test]
    fn dropping_a_name_only_the_unusable_map_holds_answers_dropped() {
        let mut state = WorkerState::default();
        state.unusable.insert("t".into(), unusable());

        let dropped = dispatch(
            &mut state,
            &req("drop_structure", serde_json::json!({"structure": "t"})),
        );

        assert_eq!(wire(&dropped)["result"]["dropped"], true);
        assert!(state.unusable.is_empty());
    }

    #[test]
    fn a_name_only_the_unusable_map_holds_still_answers_tree_exists() {
        let mut state = WorkerState::default();
        state.unusable.insert("t".into(), unusable());

        let create = serde_json::json!({"structure": "t", "tree_type": "unilevel"});
        let restore =
            serde_json::json!({"structure": "t", "tree_type": "unilevel", "format": 2, "data": {}});
        for (op, params) in [("create_tree", create), ("restore_snapshot", restore)] {
            let resp = dispatch(&mut state, &req(op, params));
            assert_eq!(code(&resp), "TREE_EXISTS", "op {op}: {}", message(&resp));
            assert_eq!(
                message(&resp),
                "structure 't' is held by an unusable tree; drop it with drop_structure to clear it",
                "op {op}"
            );
        }
        assert!(!state.trees.contains_key("t"));
    }

    #[test]
    fn matrix_only_ops_on_an_unusable_matrix_answer_tree_unusable() {
        let mut state = WorkerState::default();
        unusable_tree(
            &mut state,
            "m",
            serde_json::json!({"structure": "m", "tree_type": "matrix", "width": 2, "spillover": "breadth_first"}),
        );

        let p = tree_params("m");
        for op in ["get_holding_tank", "place_from_tank"] {
            let resp = dispatch(&mut state, &req(op, p.clone()));
            assert_eq!(code(&resp), "TREE_UNUSABLE", "op {op}: {}", message(&resp));
            assert_eq!(
                message(&resp),
                "structure 'm' is unusable: apply_change panicked at step 2 (move), event e-1",
                "op {op}"
            );
        }
    }

    #[test]
    fn commission_ops_on_an_unusable_tree_answer_tree_unusable() {
        let fixture: serde_json::Value = serde_json::from_str(include_str!(
            "../../testdata/contracts/evaluate_ranks_base_rank.json"
        ))
        .unwrap();
        let load_plan = fixture["setup_raw"][0].as_str().unwrap();
        let mut state = WorkerState::default();
        assert_ok(&dispatch(
            &mut state,
            &serde_json::from_str(load_plan).unwrap(),
        ));
        for (name, create) in [
            (
                "u",
                serde_json::json!({"structure": "u", "tree_type": "unilevel"}),
            ),
            (
                "b",
                serde_json::json!({"structure": "b", "tree_type": "binary"}),
            ),
            (
                "m",
                serde_json::json!({"structure": "m", "tree_type": "matrix", "width": 2, "spillover": "breadth_first"}),
            ),
        ] {
            unusable_tree(&mut state, name, create);
        }

        for (op, name) in [
            ("calculate_unilevel", "u"),
            ("calculate_generation", "u"),
            ("calculate_stairstep", "u"),
            ("calculate_binary_pairing", "b"),
            ("calculate_matrix", "m"),
        ] {
            let params = serde_json::json!({"structure": name, "snapshots": null, "volume": null});
            let resp = dispatch(&mut state, &req(op, params));
            assert_eq!(code(&resp), "TREE_UNUSABLE", "op {op}: {}", message(&resp));
            assert_eq!(
                message(&resp),
                format!(
                    "structure '{name}' is unusable: apply_change panicked at step 2 (move), event e-1"
                ),
                "op {op}"
            );
        }
    }

    #[test]
    fn board_plan_and_streamline_ops_on_an_unusable_tree_answer_tree_unusable() {
        let fixture: serde_json::Value = serde_json::from_str(include_str!(
            "../../testdata/contracts/evaluate_ranks_base_rank.json"
        ))
        .unwrap();
        let load_plan = fixture["setup_raw"][0].as_str().unwrap();
        let mut state = WorkerState::default();
        assert_ok(&dispatch(
            &mut state,
            &serde_json::from_str(load_plan).unwrap(),
        ));
        unusable_tree(
            &mut state,
            "u",
            serde_json::json!({"structure": "u", "tree_type": "unilevel"}),
        );
        let params = serde_json::json!({
            "structure": "u",
            "user_id": ROOT,
            "sponsor_id": ROOT,
            "board_id": ROOT,
            "member_ids": [ROOT],
            "timestamp": 1,
            "cutoff_timestamp": 1,
            "total_allowed": 1,
            "stream_id": 1,
            "snapshots": null,
            "volume": null,
            "cycle_events": [],
        });

        for op in [
            "board_calculate_commissions",
            "board_add_member",
            "board_remove_member",
            "board_compress_inactive",
            "board_detect_stalled",
            "board_dissolve",
            "board_get_state",
            "board_get_member",
            "board_list",
            "streamline_add_member",
            "streamline_remove_member",
            "streamline_expand_streams",
            "streamline_update_allowance",
            "streamline_list_streams",
            "streamline_get_member",
            "streamline_get_stream",
            "calculate_streamline",
        ] {
            let resp = dispatch(&mut state, &req(op, params.clone()));
            assert_eq!(code(&resp), "TREE_UNUSABLE", "op {op}: {}", message(&resp));
            assert_eq!(
                message(&resp),
                "structure 'u' is unusable: apply_change panicked at step 2 (move), event e-1",
                "op {op}"
            );
        }
    }

    #[test]
    fn evaluate_ranks_on_an_unusable_structure_answers_tree_unusable() {
        let fixture: serde_json::Value = serde_json::from_str(include_str!(
            "../../testdata/contracts/evaluate_ranks_base_rank.json"
        ))
        .unwrap();
        let mut state = WorkerState::default();
        for line in fixture["setup_raw"].as_array().unwrap() {
            let setup: Request = serde_json::from_str(line.as_str().unwrap()).unwrap();
            assert_ok(&dispatch(&mut state, &setup));
        }
        state.unusable.insert("Test".into(), unusable());

        let request: Request = serde_json::from_value(fixture["request"].clone()).unwrap();
        let resp = dispatch(&mut state, &request);

        assert_eq!(code(&resp), "TREE_UNUSABLE", "{}", message(&resp));
        assert!(message(&resp).contains("'Test'"), "{}", message(&resp));
    }

    #[test]
    fn an_unusable_name_still_answers_tree_exists_and_says_why() {
        let mut state = WorkerState::default();
        let create = serde_json::json!({"structure": "t", "tree_type": "unilevel"});
        unusable_tree(&mut state, "t", create.clone());

        let restore =
            serde_json::json!({"structure": "t", "tree_type": "unilevel", "format": 2, "data": {}});
        for (op, params) in [
            ("create_tree", create.clone()),
            ("restore_snapshot", restore),
        ] {
            let resp = dispatch(&mut state, &req(op, params));
            assert_eq!(code(&resp), "TREE_EXISTS", "op {op}");
            assert_eq!(
                message(&resp),
                "structure 't' is held by an unusable tree; drop it with drop_structure to clear it",
                "op {op}"
            );
        }

        assert_ok(&dispatch(
            &mut state,
            &req("drop_structure", serde_json::json!({"structure": "t"})),
        ));
        let created = dispatch(&mut state, &req("create_tree", create));
        assert_eq!(wire(&created)["ok"], true, "{}", message(&created));
    }

    const A: &str = "00000000-0000-0000-0000-0000000000a1";
    const B: &str = "00000000-0000-0000-0000-0000000000b2";
    const C: &str = "00000000-0000-0000-0000-0000000000c3";
    const MISSING: &str = "00000000-0000-0000-0000-0000000000d4";

    fn place(user: &str, parent: &str, at: i64) -> serde_json::Value {
        serde_json::json!({"kind": "place", "user_id": user, "parent_id": parent, "sponsor_id": parent, "enrolled_at": at})
    }

    fn two_node_tree(state: &mut WorkerState) {
        assert_ok(&dispatch(
            state,
            &req(
                "create_tree",
                serde_json::json!({"structure": "t", "tree_type": "unilevel"}),
            ),
        ));
        assert_ok(&dispatch(
            state,
            &req(
                "apply_change",
                serde_json::json!({"structure": "t", "event_id": "e-0", "steps": [
                    {"kind": "place_root", "user_id": ROOT, "enrolled_at": 1},
                    place(A, ROOT, 2),
                ]}),
            ),
        ));
    }

    fn subtree(state: &mut WorkerState) -> serde_json::Value {
        let resp = dispatch(
            state,
            &req(
                "get_subtree",
                serde_json::json!({"structure": "t", "user_id": ROOT}),
            ),
        );
        assert_ok(&resp);
        wire(&resp)["result"].clone()
    }

    fn valid_three_steps() -> serde_json::Value {
        serde_json::json!([
            place(B, ROOT, 3),
            place(C, A, 4),
            {"kind": "move", "user_id": B, "parent_id": A},
        ])
    }

    fn assert_unusable_until_dropped(state: &mut WorkerState) {
        let read = dispatch(
            state,
            &req(
                "get_downline",
                serde_json::json!({"structure": "t", "user_id": ROOT}),
            ),
        );
        assert_eq!(code(&read), "TREE_UNUSABLE", "{}", message(&read));
        let write = dispatch(
            state,
            &req(
                "apply_change",
                serde_json::json!({"structure": "t", "event_id": "e-9", "steps": [place(MISSING, ROOT, 9)]}),
            ),
        );
        assert_eq!(code(&write), "TREE_UNUSABLE", "{}", message(&write));
        let dropped = dispatch(
            state,
            &req("drop_structure", serde_json::json!({"structure": "t"})),
        );
        assert_eq!(wire(&dropped)["result"]["dropped"], true);
        assert_ok(&dispatch(
            state,
            &req(
                "create_tree",
                serde_json::json!({"structure": "t", "tree_type": "unilevel"}),
            ),
        ));
    }

    #[test]
    fn apply_change_applies_and_answers_the_result() {
        let mut state = WorkerState::default();
        assert_ok(&dispatch(
            &mut state,
            &req(
                "create_tree",
                serde_json::json!({"structure": "t", "tree_type": "unilevel"}),
            ),
        ));

        let resp = dispatch(
            &mut state,
            &req(
                "apply_change",
                serde_json::json!({"structure": "t", "event_id": "e-1", "steps": [
                    {"kind": "place_root", "user_id": ROOT, "enrolled_at": 1},
                    place(A, ROOT, 2),
                ]}),
            ),
        );

        assert_ok(&resp);
        assert_eq!(subtree(&mut state).as_array().unwrap().len(), 2);
    }

    #[test]
    fn check_change_answers_checked_and_changes_nothing() {
        let mut state = WorkerState::default();
        two_node_tree(&mut state);
        let before = subtree(&mut state);

        let resp = dispatch(
            &mut state,
            &req(
                "check_change",
                serde_json::json!({"structure": "t", "steps": valid_three_steps()}),
            ),
        );

        assert_eq!(
            wire(&resp)["result"],
            serde_json::json!({"checked": true}),
            "{}",
            message(&resp)
        );
        assert_eq!(subtree(&mut state), before);
    }

    #[test]
    fn a_refused_apply_answers_change_step_refused() {
        let mut state = WorkerState::default();
        two_node_tree(&mut state);
        let before = subtree(&mut state);

        let resp = dispatch(
            &mut state,
            &req(
                "apply_change",
                serde_json::json!({"structure": "t", "event_id": "e-3", "steps": [place(B, MISSING, 3)]}),
            ),
        );

        assert_eq!(code(&resp), "CHANGE_STEP_REFUSED", "{}", message(&resp));
        assert_eq!(subtree(&mut state), before);
    }

    #[test]
    fn a_panic_marks_the_tree_unusable_without_restoring() {
        for k in 0..3 {
            let mut state = WorkerState::default();
            two_node_tree(&mut state);

            network_engine::tree::change::fault::panic_at_step(Some(k));
            let resp = dispatch(
                &mut state,
                &req(
                    "apply_change",
                    serde_json::json!({"structure": "t", "event_id": "e-9", "steps": valid_three_steps()}),
                ),
            );
            network_engine::tree::change::fault::panic_at_step(None);

            assert_eq!(code(&resp), "TREE_UNUSABLE", "k {k}: {}", message(&resp));
            assert!(
                message(&resp).contains(&format!("step {k}")),
                "k {k}: {}",
                message(&resp)
            );
            assert!(message(&resp).contains("e-9"), "k {k}: {}", message(&resp));
            assert!(
                message(&resp).contains(&format!("injected panic before step {k}")),
                "k {k}: {}",
                message(&resp)
            );
            assert_unusable_until_dropped(&mut state);
        }
    }

    #[test]
    fn a_panic_in_check_change_marks_the_tree_unusable() {
        let mut state = WorkerState::default();
        two_node_tree(&mut state);

        network_engine::tree::change::fault::panic_at_step(Some(1));
        let resp = dispatch(
            &mut state,
            &req(
                "check_change",
                serde_json::json!({"structure": "t", "steps": valid_three_steps()}),
            ),
        );
        network_engine::tree::change::fault::panic_at_step(None);

        assert_eq!(code(&resp), "TREE_UNUSABLE", "{}", message(&resp));
        assert!(
            message(&resp)
                .contains("check_change panicked: injected panic before step 1 at step 1 ("),
            "{}",
            message(&resp)
        );
        assert!(!message(&resp).contains("event"), "{}", message(&resp));
        assert_unusable_until_dropped(&mut state);
    }

    #[test]
    fn a_failed_restore_marks_the_tree_unusable() {
        use network_engine::tree::change::{ChangeError, StepKind, StepRefusal};
        use network_engine::tree::error::TreeError;

        let mut state = WorkerState::default();
        two_node_tree(&mut state);

        network_engine::tree::change::fault::fail_restore(true);
        let resp = dispatch(
            &mut state,
            &req(
                "apply_change",
                serde_json::json!({"structure": "t", "event_id": "e-7", "steps": [place(B, ROOT, 3), place(C, MISSING, 4)]}),
            ),
        );
        network_engine::tree::change::fault::fail_restore(false);

        let refusal = ChangeError::StepRefused {
            index: 1,
            kind: StepKind::Place,
            reason: StepRefusal::Tree(TreeError::UserNotFound(MISSING.parse().unwrap())),
        }
        .to_string();
        assert_eq!(code(&resp), "TREE_UNUSABLE", "{}", message(&resp));
        assert!(
            message(&resp).contains("restoring from step 1 (place)"),
            "{}",
            message(&resp)
        );
        assert!(
            message(&resp).contains(&refusal),
            "missing {refusal:?} in {}",
            message(&resp)
        );
        assert_unusable_until_dropped(&mut state);
    }

    #[test]
    fn apply_change_refuses_a_missing_or_empty_event_id() {
        let mut state = WorkerState::default();
        two_node_tree(&mut state);
        let before = subtree(&mut state);

        let steps = serde_json::json!([place(B, ROOT, 3)]);
        for params in [
            serde_json::json!({"structure": "t", "steps": steps}),
            serde_json::json!({"structure": "t", "steps": steps, "event_id": ""}),
            serde_json::json!({"structure": "t", "steps": steps, "event_id": "  "}),
        ] {
            let resp = dispatch(&mut state, &req("apply_change", params.clone()));
            assert_eq!(
                code(&resp),
                "INVALID_PARAMS",
                "{params}: {}",
                message(&resp)
            );
            assert_eq!(subtree(&mut state), before, "{params}");
        }
    }

    #[test]
    fn check_change_takes_no_event_id() {
        let mut state = WorkerState::default();
        two_node_tree(&mut state);

        let resp = dispatch(
            &mut state,
            &req(
                "check_change",
                serde_json::json!({"structure": "t", "steps": [place(B, ROOT, 3)]}),
            ),
        );

        assert_eq!(
            wire(&resp)["result"],
            serde_json::json!({"checked": true}),
            "{}",
            message(&resp)
        );
    }

    #[test]
    fn steps_is_required_and_null_reads_as_empty() {
        let mut state = WorkerState::default();
        two_node_tree(&mut state);
        let before = subtree(&mut state);

        for op in ["check_change", "apply_change"] {
            let absent = dispatch(
                &mut state,
                &req(op, serde_json::json!({"structure": "t", "event_id": "e-5"})),
            );
            assert_eq!(
                code(&absent),
                "INVALID_PARAMS",
                "op {op}: {}",
                message(&absent)
            );

            let null = dispatch(
                &mut state,
                &req(
                    op,
                    serde_json::json!({"structure": "t", "event_id": "e-5", "steps": null}),
                ),
            );
            assert_ok(&null);
            assert_eq!(subtree(&mut state), before, "op {op}");
        }
    }

    #[test]
    fn change_ops_refuse_board_plans() {
        let mut state = WorkerState::default();
        assert_ok(&dispatch(
            &mut state,
            &req(
                "create_board_plan",
                serde_json::json!({
                    "structure": "t", "width": 2, "height": 2,
                    "config": {
                        "cycle_commission": 500.0, "re_entry_enabled": true,
                        "re_entry_position": "bottom", "max_cycles_per_period": 4,
                        "max_cascade_depth": 10, "stall_threshold_periods": 3,
                        "inactive_compression": false
                    },
                    "timestamp": 0
                }),
            ),
        ));

        let p =
            serde_json::json!({"structure": "t", "user_id": ROOT, "steps": [], "event_id": "e-6"});
        for op in ["get_subtree", "check_change", "apply_change"] {
            let resp = dispatch(&mut state, &req(op, p.clone()));
            assert_eq!(code(&resp), "UNSUPPORTED_OP", "op {op}: {}", message(&resp));
        }
    }

    #[test]
    fn apply_change_refuses_malformed_steps() {
        let mut state = WorkerState::default();
        two_node_tree(&mut state);

        let resp = dispatch(
            &mut state,
            &req(
                "apply_change",
                serde_json::json!({"structure": "t", "event_id": "e-8", "steps": [{"kind": "teleport", "user_id": A}]}),
            ),
        );

        assert_eq!(code(&resp), "INVALID_PARAMS", "{}", message(&resp));
    }

    #[test]
    fn a_failed_restore_after_a_passing_check_marks_the_tree_unusable() {
        let mut state = WorkerState::default();
        two_node_tree(&mut state);

        network_engine::tree::change::fault::fail_restore(true);
        let resp = dispatch(
            &mut state,
            &req(
                "check_change",
                serde_json::json!({"structure": "t", "steps": [place(B, ROOT, 3)]}),
            ),
        );
        network_engine::tree::change::fault::fail_restore(false);

        assert_eq!(code(&resp), "TREE_UNUSABLE", "{}", message(&resp));
        assert_eq!(
            message(&resp),
            "structure 't' is unusable: check_change failed: the tree fails validation after restoring: injected restore failure at restore"
        );
        assert_unusable_until_dropped(&mut state);
    }

    #[test]
    fn check_change_answers_a_refusal_and_changes_nothing() {
        let mut state = WorkerState::default();
        two_node_tree(&mut state);
        let before = subtree(&mut state);

        let resp = dispatch(
            &mut state,
            &req(
                "check_change",
                serde_json::json!({"structure": "t", "steps": [place(B, MISSING, 3)]}),
            ),
        );

        assert_eq!(code(&resp), "CHANGE_STEP_REFUSED", "{}", message(&resp));
        assert_eq!(subtree(&mut state), before);
    }

    #[test]
    fn final_state_and_sponsorless_refusals_leave_the_tree_usable() {
        let mut state = WorkerState::default();
        two_node_tree(&mut state);
        assert_ok(&dispatch(
            &mut state,
            &req(
                "apply_change",
                serde_json::json!({"structure": "t", "event_id": "e-1", "steps": [place(B, A, 3)]}),
            ),
        ));
        let before = subtree(&mut state);

        for (steps, expected, named) in [
            (
                serde_json::json!([{"kind": "detach_node", "user_id": A}]),
                "CHANGE_FINAL_STATE_REFUSED",
                vec!["orphan", B],
            ),
            (
                serde_json::json!([
                    {"kind": "detach_leaf", "user_id": B},
                    {"kind": "place", "user_id": C, "parent_id": ROOT, "sponsor_id": A, "enrolled_at": 5},
                    {"kind": "detach_leaf", "user_id": A},
                ]),
                "SPONSORLESS_NON_ROOT",
                vec![C, "after step 2"],
            ),
        ] {
            let resp = dispatch(
                &mut state,
                &req(
                    "apply_change",
                    serde_json::json!({"structure": "t", "event_id": "e-2", "steps": steps}),
                ),
            );
            assert_eq!(code(&resp), expected, "{}", message(&resp));
            for word in named {
                assert!(
                    message(&resp).contains(word),
                    "{expected} lacks {word}: {}",
                    message(&resp)
                );
            }
            assert_eq!(subtree(&mut state), before, "{expected}");
        }
    }

    #[test]
    fn get_subtree_refuses_an_unknown_or_missing_user() {
        let mut state = WorkerState::default();
        two_node_tree(&mut state);

        let unknown = dispatch(
            &mut state,
            &req(
                "get_subtree",
                serde_json::json!({"structure": "t", "user_id": MISSING}),
            ),
        );
        assert_eq!(code(&unknown), "USER_NOT_FOUND", "{}", message(&unknown));

        let missing = dispatch(
            &mut state,
            &req("get_subtree", serde_json::json!({"structure": "t"})),
        );
        assert_eq!(code(&missing), "INVALID_PARAMS", "{}", message(&missing));
    }

    #[test]
    fn change_ops_refuse_the_structure_before_parsing_the_rest() {
        let mut state = WorkerState::default();
        unusable_tree(
            &mut state,
            "t",
            serde_json::json!({"structure": "t", "tree_type": "unilevel"}),
        );

        for op in ["get_subtree", "check_change", "apply_change"] {
            let missing = dispatch(
                &mut state,
                &req(
                    op,
                    serde_json::json!({"steps": [], "event_id": "e-1", "user_id": ROOT}),
                ),
            );
            assert_eq!(
                code(&missing),
                "MISSING_PARAM",
                "op {op}: {}",
                message(&missing)
            );

            let malformed = dispatch(
                &mut state,
                &req(op, serde_json::json!({"structure": "t", "steps": "x"})),
            );
            assert_eq!(
                code(&malformed),
                "TREE_UNUSABLE",
                "op {op}: {}",
                message(&malformed)
            );

            let unknown = dispatch(
                &mut state,
                &req(op, serde_json::json!({"structure": "nope", "steps": "x"})),
            );
            assert_eq!(
                code(&unknown),
                "STRUCTURE_NOT_FOUND",
                "op {op}: {}",
                message(&unknown)
            );
        }
    }
}
