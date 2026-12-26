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
        "check_board_change" => handlers::board_change::handle_check_board_change(state, request),
        "apply_board_change" => handlers::board_change::handle_apply_board_change(state, request),
        "get_board_plan" => handlers::board_plan::handle_get_board_plan(state, request),
        // Streamline operations
        "create_streamline" => handlers::streamline::handle_create_streamline(state, request),
        "check_stream_change" => {
            handlers::stream_change::handle_check_stream_change(state, request)
        }
        "apply_stream_change" => {
            handlers::stream_change::handle_apply_stream_change(state, request)
        }
        "get_streamline_view" => handlers::streamline::handle_get_streamline_view(state, request),
        "get_streamline" => handlers::streamline::handle_get_streamline(state, request),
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
        // Debug builds only: a test hook that emits one warning signal.
        #[cfg(debug_assertions)]
        "debug_emit_warning" => handlers::debug::handle_debug_emit_warning(request),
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
            "steps": [], "event_id": "e-2",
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
    fn the_op_table_has_no_old_mutation_op() {
        let mut state = WorkerState::default();
        unusable_tree(
            &mut state,
            "t",
            serde_json::json!({"structure": "t", "tree_type": "unilevel"}),
        );
        for op in [
            "add_root",
            "add_node",
            "add_node_at",
            "remove_node",
            "place_from_tank",
            "get_holding_tank",
            "check_mutation",
        ] {
            for params in [serde_json::json!({}), tree_params("t")] {
                let resp = dispatch(&mut state, &req(op, params.clone()));
                assert_eq!(code(&resp), "UNKNOWN_OP", "op {op}, params {params}");
                assert_eq!(message(&resp), format!("unknown operation: {op}"));
            }
        }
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
        let streamline = serde_json::json!({"structure": "t"});
        let board_plan = serde_json::json!({
            "structure": "t", "width": 2, "height": 1, "first_board_id": ROOT, "timestamp": 1,
        });
        for (op, params) in [
            ("create_tree", create),
            ("restore_snapshot", restore),
            ("create_streamline", streamline),
            ("create_board_plan", board_plan),
        ] {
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
            let params = serde_json::json!({
                "structure": name, "plan_structure_id": "5a000000-0000-4000-8000-000000000001",
                "snapshots": null, "volume": null,
            });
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
            "plan_structure_id": "5a000000-0000-4000-8000-000000000001",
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
            "steps": [],
            "event_id": "e-2",
            "user_ids": [],
            "include_recruits": false,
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
            "check_board_change",
            "apply_board_change",
            "get_board_plan",
            "streamline_add_member",
            "streamline_remove_member",
            "streamline_expand_streams",
            "streamline_update_allowance",
            "streamline_list_streams",
            "streamline_get_member",
            "streamline_get_stream",
            "calculate_streamline",
            "check_stream_change",
            "apply_stream_change",
            "get_streamline_view",
            "get_streamline",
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
        let held = "7e000000-0000-4000-8000-000000000001";
        state.unusable.insert(held.into(), unusable());

        let request: Request = serde_json::from_value(fixture["request"].clone()).unwrap();
        let resp = dispatch(&mut state, &request);

        assert_eq!(code(&resp), "TREE_UNUSABLE", "{}", message(&resp));
        assert!(message(&resp).contains(held), "{}", message(&resp));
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

    /// Stream 1 of `s` holds ROOT and then A, whose sponsor is ROOT.
    fn two_person_streamline(state: &mut WorkerState) {
        assert_ok(&dispatch(
            state,
            &req("create_streamline", serde_json::json!({"structure": "s"})),
        ));
        assert_ok(&stream_op(
            state,
            "apply_stream_change",
            serde_json::json!([
                {"kind": "open_streams", "first_stream_id": 1, "count": 1, "owner_id": ROOT, "created_at": 1},
                join(A, ROOT),
            ]),
        ));
    }

    fn join(user: &str, sponsor: &str) -> serde_json::Value {
        serde_json::json!({"kind": "join", "user_id": user, "stream_id": 1, "sponsor_id": sponsor, "enrolled_at": 2})
    }

    fn stream_op(state: &mut WorkerState, op: &str, steps: serde_json::Value) -> Response {
        let params = serde_json::json!({"structure": "s", "steps": steps, "event_id": "e-2"});
        dispatch(state, &req(op, params))
    }

    fn streamline_data(state: &mut WorkerState) -> serde_json::Value {
        let resp = dispatch(
            state,
            &req("take_snapshot", serde_json::json!({"structure": "s"})),
        );
        assert_ok(&resp);
        wire(&resp)["result"]["data"].clone()
    }

    #[test]
    fn a_stream_change_is_checked_and_then_applied() {
        let mut state = WorkerState::default();
        two_person_streamline(&mut state);
        let before = streamline_data(&mut state);

        let checked = stream_op(
            &mut state,
            "check_stream_change",
            serde_json::json!([join(B, A)]),
        );
        assert_ok(&checked);
        assert_eq!(
            wire(&checked)["result"],
            serde_json::json!({"checked": true})
        );
        assert_eq!(streamline_data(&mut state), before);

        let applied = stream_op(
            &mut state,
            "apply_stream_change",
            serde_json::json!([join(B, A)]),
        );
        assert_ok(&applied);
        assert_eq!(
            wire(&applied)["result"],
            serde_json::json!({"applied": true})
        );
        assert_eq!(streamline_data(&mut state)["true_sponsors"][B], A);
    }

    #[test]
    fn a_refused_stream_change_names_the_rule_and_changes_nothing() {
        let mut state = WorkerState::default();
        two_person_streamline(&mut state);
        let before = streamline_data(&mut state);

        for op in ["check_stream_change", "apply_stream_change"] {
            let step = stream_op(
                &mut state,
                op,
                serde_json::json!([join(B, A), join(C, MISSING)]),
            );
            assert_eq!(code(&step), "CHANGE_STEP_REFUSED", "{op}");
            assert_eq!(
                message(&step),
                format!(
                    "step 1 (join) refused: SPONSOR_NOT_FOUND: sponsor {MISSING} holds no seat"
                ),
                "{op}"
            );
            assert_eq!(streamline_data(&mut state), before, "{op}");

            let end = stream_op(
                &mut state,
                op,
                serde_json::json!([{"kind": "leave", "user_id": ROOT}]),
            );
            assert_eq!(code(&end), "CHANGE_FINAL_STATE_REFUSED", "{op}");
            assert_eq!(
                message(&end),
                format!(
                    "the final state fails the owner on top check: stream 1 is owned by {ROOT}; its top person is {A}"
                ),
                "{op}"
            );
            assert_eq!(streamline_data(&mut state), before, "{op}");
        }
    }

    #[test]
    fn stream_change_ops_refuse_a_bad_request_before_running_it() {
        let mut state = WorkerState::default();
        two_person_streamline(&mut state);
        two_node_tree(&mut state);
        let legacy = serde_json::json!({
            "structure": "old", "assignment_mode": "sponsor_stream",
            "enrollment_stream_choice": false, "freeze_on_demotion": "freeze_owner", "timestamp": 1,
        });
        assert_ok(&dispatch(&mut state, &req("create_streamline", legacy)));

        for op in ["check_stream_change", "apply_stream_change"] {
            for (params, expected, part) in [
                (
                    serde_json::json!([]),
                    "INVALID_PARAMS",
                    "params must be a JSON object",
                ),
                (
                    serde_json::json!({}),
                    "MISSING_PARAM",
                    "missing structure name",
                ),
                (
                    serde_json::json!({"structure": "gone"}),
                    "STRUCTURE_NOT_FOUND",
                    "structure 'gone' not found",
                ),
                (
                    serde_json::json!({"structure": "t"}),
                    "INVALID_PARAMS",
                    "structure 't' is not a streamline",
                ),
                (
                    serde_json::json!({"structure": "old"}),
                    "INVALID_PARAMS",
                    "missing field `steps`",
                ),
                (
                    serde_json::json!({"structure": "s", "steps": [{"kind": "teleport"}], "event_id": "e"}),
                    "INVALID_PARAMS",
                    "unknown variant `teleport`",
                ),
                (
                    serde_json::json!({"structure": "old", "steps": [], "event_id": "e"}),
                    "UNSUPPORTED_OP",
                    "this streamline holds settings",
                ),
            ] {
                let resp = dispatch(&mut state, &req(op, params.clone()));
                assert_eq!(code(&resp), expected, "{op} {params}: {}", message(&resp));
                assert!(
                    message(&resp).contains(part),
                    "{op} {params}: {}",
                    message(&resp)
                );
            }
        }
        for event_id in ["", "  "] {
            let params = serde_json::json!({"structure": "s", "steps": [], "event_id": event_id});
            let resp = dispatch(&mut state, &req("apply_stream_change", params));
            assert_eq!(code(&resp), "INVALID_PARAMS");
            assert_eq!(
                message(&resp),
                format!("apply_stream_change got event_id {event_id:?}; it must be non-empty")
            );
        }
        let no_event = serde_json::json!({"structure": "s", "steps": []});
        let resp = dispatch(&mut state, &req("apply_stream_change", no_event.clone()));
        assert_eq!(code(&resp), "INVALID_PARAMS");
        assert!(
            message(&resp).contains("missing field `event_id`"),
            "{}",
            message(&resp)
        );
        assert_ok(&dispatch(&mut state, &req("check_stream_change", no_event)));
        for op in ["check_stream_change", "apply_stream_change"] {
            assert_ok(&stream_op(&mut state, op, serde_json::Value::Null));
        }
    }

    #[test]
    fn a_badly_formed_number_or_id_inside_a_stream_step_is_malformed() {
        let mut state = WorkerState::default();
        two_person_streamline(&mut state);
        let before = streamline_data(&mut state);
        let open = serde_json::json!({
            "kind": "open_streams", "first_stream_id": 2, "count": 1, "owner_id": ROOT, "created_at": 1,
        });
        assert_ok(&stream_op(
            &mut state,
            "check_stream_change",
            serde_json::json!([open.clone()]),
        ));

        for (field, value) in [
            ("count", serde_json::json!(-1)),
            ("count", serde_json::json!(4_294_967_296_u64)),
            ("count", serde_json::json!(1.5)),
            ("count", serde_json::json!("1")),
            ("first_stream_id", serde_json::json!(-1)),
            ("first_stream_id", serde_json::json!(4_294_967_296_u64)),
            ("created_at", serde_json::json!(1.5)),
            ("created_at", serde_json::json!("1")),
            ("owner_id", serde_json::json!("x")),
            ("owner_id", serde_json::json!(null)),
        ] {
            let mut step = open.clone();
            step[field] = value.clone();
            for op in ["check_stream_change", "apply_stream_change"] {
                let resp = stream_op(&mut state, op, serde_json::json!([step.clone()]));
                assert_eq!(
                    code(&resp),
                    "INVALID_PARAMS",
                    "{op} {field} {value}: {}",
                    message(&resp)
                );
                assert!(
                    message(&resp).contains("steps[0]"),
                    "{op} {field} {value}: {}",
                    message(&resp)
                );
            }
        }
        assert_eq!(streamline_data(&mut state), before);
    }

    #[test]
    fn old_streamline_ops_refuse_a_change_set_structure_and_change_nothing() {
        let mut state = WorkerState::default();
        two_person_streamline(&mut state);
        let before = streamline_data(&mut state);
        let params = serde_json::json!({
            "structure": "s", "user_id": A, "sponsor_id": ROOT, "timestamp": 3, "total_allowed": 2,
        });

        for op in [
            "streamline_add_member",
            "streamline_remove_member",
            "streamline_expand_streams",
            "streamline_update_allowance",
        ] {
            let resp = dispatch(&mut state, &req(op, params.clone()));
            assert_eq!(code(&resp), "UNSUPPORTED_OP", "{op}: {}", message(&resp));
            assert_eq!(streamline_data(&mut state), before, "{op}");
        }
    }

    #[test]
    fn a_fault_in_each_phase_marks_the_streamline_unusable() {
        use network_engine::streamline::change::fault::{self, Fault};

        let joins = serde_json::json!([join(B, A), join(C, A)]);
        let refused_step = serde_json::json!([{"kind": "leave", "user_id": MISSING}]);
        let refused_end = serde_json::json!([{"kind": "leave", "user_id": ROOT}]);
        let no_seat = format!("step 0 (leave) refused: user {MISSING} holds no seat");
        let wrong_top = format!(
            "the final state fails the owner on top check: stream 1 is owned by {ROOT}; its top person is {A}"
        );
        let failed = "failed: the streamline fails validation after restoring";
        for (armed, steps, detail) in [
            (
                Fault::PanicAtStep(1),
                &joins,
                "panicked: injected fault: PanicAtStep(1) at step 1 (join)".to_string(),
            ),
            (
                Fault::PanicInFinalChecks,
                &joins,
                "panicked: injected fault: PanicInFinalChecks at final checks".to_string(),
            ),
            (
                Fault::PanicInRestore,
                &refused_end,
                "panicked: injected fault: PanicInRestore at restore".to_string(),
            ),
            (
                Fault::FailRestore,
                &refused_step,
                format!(
                    "{failed} from step 0 (leave): injected restore failure while undoing: {no_seat} at restore"
                ),
            ),
            (
                Fault::FailRestore,
                &refused_end,
                format!("{failed}: injected restore failure while undoing: {wrong_top} at restore"),
            ),
        ] {
            for (op, event) in [
                ("check_stream_change", ""),
                ("apply_stream_change", ", event e-2"),
            ] {
                let mut state = WorkerState::default();
                two_person_streamline(&mut state);

                fault::arm(Some(armed));
                let resp = stream_op(&mut state, op, steps.clone());
                fault::arm(None);

                let expected = format!("structure 's' is unusable: {op} {detail}{event}");
                assert_eq!(
                    code(&resp),
                    "TREE_UNUSABLE",
                    "{op} {armed:?}: {}",
                    message(&resp)
                );
                assert_eq!(message(&resp), expected, "{op} {armed:?}");

                for later in [
                    "check_stream_change",
                    "apply_stream_change",
                    "streamline_list_streams",
                ] {
                    let resp = stream_op(&mut state, later, serde_json::json!([]));
                    assert_eq!(code(&resp), "TREE_UNUSABLE", "{op} {armed:?}, then {later}");
                    assert_eq!(message(&resp), expected, "{op} {armed:?}, then {later}");
                }

                let name = serde_json::json!({"structure": "s"});
                assert_ok(&dispatch(&mut state, &req("drop_structure", name.clone())));
                assert_ok(&dispatch(&mut state, &req("create_streamline", name)));
            }
        }
    }

    #[test]
    fn a_passing_check_that_fails_its_restore_marks_the_streamline_unusable() {
        use network_engine::streamline::change::fault::{self, Fault};

        let mut state = WorkerState::default();
        two_person_streamline(&mut state);

        fault::arm(Some(Fault::FailRestore));
        let resp = stream_op(
            &mut state,
            "check_stream_change",
            serde_json::json!([join(B, A)]),
        );
        fault::arm(None);

        assert_eq!(code(&resp), "TREE_UNUSABLE");
        assert_eq!(
            message(&resp),
            "structure 's' is unusable: check_stream_change failed: the streamline fails validation after restoring: injected restore failure at restore"
        );
    }

    /// Each request breaks two rules of `apply_stream_change`. The answer names the earlier one.
    #[test]
    fn stream_change_refusals_keep_their_order() {
        let mut state = WorkerState::default();
        two_person_streamline(&mut state);
        two_node_tree(&mut state);
        let legacy = serde_json::json!({
            "structure": "old", "assignment_mode": "sponsor_stream",
            "enrollment_stream_choice": false, "freeze_on_demotion": "freeze_owner", "timestamp": 1,
        });
        assert_ok(&dispatch(&mut state, &req("create_streamline", legacy)));
        unusable_tree(
            &mut state,
            "u",
            serde_json::json!({"structure": "u", "tree_type": "unilevel"}),
        );
        state.unusable.insert("held".into(), unusable());
        let leave = |user: &str| serde_json::json!({"kind": "leave", "user_id": user});
        let before = streamline_data(&mut state);

        let not_streamline = "structure 't' is not a streamline";
        let settings = "this streamline holds settings";
        for (both, params, expected, part) in [
            (
                "not an object, no structure",
                serde_json::json!([]),
                "INVALID_PARAMS",
                "params must be a JSON object",
            ),
            (
                "no structure, no steps",
                serde_json::json!({"structure": 7}),
                "MISSING_PARAM",
                "missing structure name",
            ),
            (
                "unusable, not found",
                serde_json::json!({"structure": "held"}),
                "TREE_UNUSABLE",
                "structure 'held' is unusable",
            ),
            (
                "unusable, not a streamline",
                serde_json::json!({"structure": "u"}),
                "TREE_UNUSABLE",
                "structure 'u' is unusable",
            ),
            (
                "not found, no steps",
                serde_json::json!({"structure": "gone"}),
                "STRUCTURE_NOT_FOUND",
                "structure 'gone' not found",
            ),
            (
                "not a streamline, no steps",
                serde_json::json!({"structure": "t"}),
                "INVALID_PARAMS",
                not_streamline,
            ),
            (
                "not a streamline, malformed step",
                serde_json::json!({"structure": "t", "steps": [{"kind": "teleport"}], "event_id": "e"}),
                "INVALID_PARAMS",
                not_streamline,
            ),
            (
                "malformed step, blank event",
                serde_json::json!({"structure": "s", "steps": [{"kind": "teleport"}], "event_id": " "}),
                "INVALID_PARAMS",
                "unknown variant `teleport`",
            ),
            (
                "malformed step, settings",
                serde_json::json!({"structure": "old", "steps": [{"kind": "teleport"}], "event_id": "e"}),
                "INVALID_PARAMS",
                "unknown variant `teleport`",
            ),
            (
                "settings, refused step",
                serde_json::json!({"structure": "old", "steps": [leave(MISSING)], "event_id": "e"}),
                "UNSUPPORTED_OP",
                settings,
            ),
            (
                "refused step, refused final state",
                serde_json::json!({"structure": "s", "steps": [leave(ROOT), leave(MISSING)], "event_id": "e"}),
                "CHANGE_STEP_REFUSED",
                "step 1 (leave) refused: USER_NOT_FOUND",
            ),
        ] {
            for op in ["check_stream_change", "apply_stream_change"] {
                let resp = dispatch(&mut state, &req(op, params.clone()));
                assert_eq!(code(&resp), expected, "{op}, {both}: {}", message(&resp));
                assert!(
                    message(&resp).contains(part),
                    "{op}, {both}: {}",
                    message(&resp)
                );
            }
        }

        let blank = serde_json::json!({"structure": "old", "steps": [], "event_id": " "});
        let resp = dispatch(&mut state, &req("apply_stream_change", blank));
        assert_eq!(code(&resp), "INVALID_PARAMS", "blank event, settings");
        assert!(
            message(&resp).contains("must be non-empty"),
            "{}",
            message(&resp)
        );
        assert_eq!(streamline_data(&mut state), before);
    }

    #[test]
    fn a_streamline_with_settings_refuses_a_valid_change_and_stays_the_same() {
        let mut state = WorkerState::default();
        let settings = serde_json::json!({
            "structure": "s", "assignment_mode": "sponsor_stream",
            "enrollment_stream_choice": false, "freeze_on_demotion": "freeze_owner", "timestamp": 1,
        });
        assert_ok(&dispatch(&mut state, &req("create_streamline", settings)));
        let before = streamline_data(&mut state);
        let next = before["next_stream_id"].clone();

        for op in ["check_stream_change", "apply_stream_change"] {
            let steps = serde_json::json!([
                {"kind": "open_streams", "first_stream_id": next, "count": 1, "owner_id": ROOT, "created_at": 1}
            ]);
            let resp = stream_op(&mut state, op, steps);
            assert_eq!(code(&resp), "UNSUPPORTED_OP", "{op}: {}", message(&resp));
            assert_eq!(streamline_data(&mut state), before, "{op}");
        }
    }

    #[test]
    fn a_null_list_inside_a_stream_step_is_malformed_and_an_empty_one_is_refused() {
        let mut state = WorkerState::default();
        two_person_streamline(&mut state);

        for op in ["check_stream_change", "apply_stream_change"] {
            for (kind, list) in [
                ("set_sponsor", "user_ids"),
                ("set_owner", "stream_ids"),
                ("freeze", "stream_ids"),
                ("unfreeze", "stream_ids"),
                ("close_streams", "stream_ids"),
            ] {
                let step = |value: serde_json::Value| {
                    serde_json::json!([
                        {"kind": kind, list: value, "sponsor_id": null, "owner_id": null}
                    ])
                };
                let null = stream_op(&mut state, op, step(serde_json::Value::Null));
                assert_eq!(code(&null), "INVALID_PARAMS", "{op} {kind}");
                assert!(message(&null).contains("null"), "{}", message(&null));

                let empty = stream_op(&mut state, op, step(serde_json::json!([])));
                assert_eq!(code(&empty), "CHANGE_STEP_REFUSED", "{op} {kind}");
                assert!(
                    message(&empty).contains("EMPTY_LIST"),
                    "{}",
                    message(&empty)
                );
            }
        }
    }

    #[test]
    fn get_streamline_view_answers_the_people_it_finds() {
        let mut state = WorkerState::default();
        two_person_streamline(&mut state);
        let stream = |owned: bool| serde_json::json!([{"id": 1, "owned": owned, "frozen": false, "created_at": 1, "member_count": 2}]);

        let mut view = |user_ids: serde_json::Value, include_recruits: bool| {
            let params = serde_json::json!({
                "structure": "s", "user_ids": user_ids, "include_recruits": include_recruits,
            });
            let resp = dispatch(&mut state, &req("get_streamline_view", params));
            assert_ok(&resp);
            wire(&resp)["result"].clone()
        };

        assert_eq!(
            view(serde_json::json!([ROOT, MISSING, A]), true),
            serde_json::json!({"next_stream_id": 2, "member_count": 2, "people": [
                {"user_id": ROOT, "sponsor_id": null, "recruits": [A], "streams": stream(true)},
                {"user_id": A, "sponsor_id": ROOT, "recruits": [], "streams": stream(false)},
            ]})
        );
        assert_eq!(
            view(serde_json::json!([ROOT]), false)["people"][0]["recruits"],
            serde_json::json!(null)
        );
        assert_eq!(
            view(serde_json::json!(null), false),
            serde_json::json!({"next_stream_id": 2, "member_count": 2, "people": []})
        );
    }

    #[test]
    fn get_streamline_answers_the_whole_structure() {
        let mut state = WorkerState::default();
        two_person_streamline(&mut state);

        let resp = dispatch(
            &mut state,
            &req("get_streamline", serde_json::json!({"structure": "s"})),
        );

        assert_ok(&resp);
        assert_eq!(
            wire(&resp)["result"],
            serde_json::json!({
                "next_stream_id": 2,
                "streams": [{"id": 1, "owner_id": ROOT, "frozen": false, "created_at": 1, "people": [
                    {"user_id": ROOT, "enrolled_at": 1},
                    {"user_id": A, "enrolled_at": 2},
                ]}],
                "sponsors": [{"user_id": A, "sponsor_id": ROOT}],
            })
        );
    }

    #[test]
    fn streamline_reads_answer_for_a_structure_with_settings() {
        let mut state = WorkerState::default();
        let settings = serde_json::json!({
            "structure": "s", "assignment_mode": "sponsor_stream",
            "enrollment_stream_choice": false, "freeze_on_demotion": "freeze_owner", "timestamp": 1,
        });
        assert_ok(&dispatch(&mut state, &req("create_streamline", settings)));
        for (user, sponsor) in [(ROOT, MISSING), (A, ROOT)] {
            let params = serde_json::json!({
                "structure": "s", "user_id": user, "sponsor_id": sponsor, "timestamp": 2,
            });
            assert_ok(&dispatch(&mut state, &req("streamline_add_member", params)));
        }

        let params =
            serde_json::json!({"structure": "s", "user_ids": [ROOT], "include_recruits": true});
        let view = dispatch(&mut state, &req("get_streamline_view", params));
        assert_ok(&view);
        assert_eq!(
            wire(&view)["result"],
            serde_json::json!({"next_stream_id": 2, "member_count": 2, "people": [
                {"user_id": ROOT, "sponsor_id": null, "recruits": [A], "streams": [
                    {"id": 1, "owned": true, "frozen": false, "created_at": 1, "member_count": 2},
                ]},
            ]})
        );

        let whole = dispatch(
            &mut state,
            &req("get_streamline", serde_json::json!({"structure": "s"})),
        );
        assert_ok(&whole);
        assert_eq!(
            wire(&whole)["result"],
            serde_json::json!({
                "next_stream_id": 2,
                "streams": [{"id": 1, "owner_id": ROOT, "frozen": false, "created_at": 1, "people": [
                    {"user_id": ROOT, "enrolled_at": 2},
                    {"user_id": A, "enrolled_at": 2},
                ]}],
                "sponsors": [
                    {"user_id": A, "sponsor_id": ROOT},
                ],
            })
        );
    }

    #[test]
    fn streamline_reads_refuse_a_bad_request() {
        let mut state = WorkerState::default();
        two_person_streamline(&mut state);
        two_node_tree(&mut state);

        for op in ["get_streamline_view", "get_streamline"] {
            for (params, expected) in [
                (serde_json::json!({}), "MISSING_PARAM"),
                (
                    serde_json::json!({"structure": "gone"}),
                    "STRUCTURE_NOT_FOUND",
                ),
                (serde_json::json!({"structure": "t"}), "INVALID_PARAMS"),
            ] {
                let resp = dispatch(&mut state, &req(op, params.clone()));
                assert_eq!(code(&resp), expected, "{op} {params}: {}", message(&resp));
            }
        }
        for (params, field) in [
            (
                serde_json::json!({"structure": "s", "include_recruits": true}),
                "missing field `user_ids`",
            ),
            (
                serde_json::json!({"structure": "s", "user_ids": []}),
                "missing field `include_recruits`",
            ),
            (
                serde_json::json!({"structure": "s", "user_ids": [], "include_recruits": null}),
                "include_recruits",
            ),
            (
                serde_json::json!({"structure": "s", "user_ids": ["x"], "include_recruits": true}),
                "user_ids[0]",
            ),
        ] {
            let resp = dispatch(&mut state, &req("get_streamline_view", params.clone()));
            assert_eq!(code(&resp), "INVALID_PARAMS", "{params}");
            assert!(
                message(&resp).contains(field),
                "{params}: {}",
                message(&resp)
            );
        }
    }

    #[test]
    fn a_fault_in_a_tree_change_names_the_op_the_phase_and_the_event() {
        use network_engine::tree::change::fault;

        let steps = serde_json::json!([place(B, ROOT, 3), place(C, MISSING, 4)]);
        let undone = format!(
            "failed: the tree fails validation after restoring from step 1 (place): injected restore failure while undoing: step 1 (place) refused: user {MISSING} not found in tree at restore"
        );
        for (panics, detail) in [
            (
                true,
                "panicked: injected panic before step 1 at step 1 (place)",
            ),
            (false, undone.as_str()),
        ] {
            for (op, event) in [("check_change", ""), ("apply_change", ", event e-2")] {
                let mut state = WorkerState::default();
                two_node_tree(&mut state);
                let params =
                    serde_json::json!({"structure": "t", "event_id": "e-2", "steps": steps});

                fault::panic_at_step(panics.then_some(1));
                fault::fail_restore(!panics);
                let resp = dispatch(&mut state, &req(op, params.clone()));
                fault::panic_at_step(None);
                fault::fail_restore(false);

                let expected = format!("structure 't' is unusable: {op} {detail}{event}");
                assert_eq!(code(&resp), "TREE_UNUSABLE", "{op}");
                assert_eq!(message(&resp), expected, "{op}");
                for later in ["check_change", "apply_change"] {
                    let resp = dispatch(&mut state, &req(later, params.clone()));
                    assert_eq!(code(&resp), "TREE_UNUSABLE", "{op}, then {later}");
                    assert_eq!(message(&resp), expected, "{op}, then {later}");
                }
            }
        }
    }

    const FIRST: &str = "00000000-0000-0000-0000-000000000101";
    const LEFT: &str = "00000000-0000-0000-0000-000000000102";
    const RIGHT: &str = "00000000-0000-0000-0000-000000000103";

    fn legacy_board_config() -> serde_json::Value {
        serde_json::json!({
            "cycle_commission": 500.0, "re_entry_enabled": true,
            "re_entry_position": "bottom", "max_cycles_per_period": 4,
            "max_cascade_depth": 10, "stall_threshold_periods": 3,
            "inactive_compression": false
        })
    }

    fn legacy_board_plan(state: &mut WorkerState) {
        assert_ok(&dispatch(
            state,
            &req(
                "create_board_plan",
                serde_json::json!({
                    "structure": "old", "width": 2, "height": 1, "config": legacy_board_config(), "timestamp": 1,
                }),
            ),
        ));
    }

    /// A structure whose board LEFT holds A and B, and whose board RIGHT holds B.
    fn two_board_data() -> serde_json::Value {
        let board = |id: &str, seq: u64, positions: serde_json::Value| {
            serde_json::json!({
                "id": id, "seq": seq, "positions": positions, "created_at": 20,
                "last_activity_at": 30, "parent_board_id": FIRST,
            })
        };
        serde_json::json!({
            "width": 2, "height": 1, "next_board_seq": 3,
            "boards": {
                LEFT: board(LEFT, 1, serde_json::json!([A, B, null])),
                RIGHT: board(RIGHT, 2, serde_json::json!([B, null, null])),
            },
            "member_boards": {A: [LEFT], B: [LEFT, RIGHT]},
        })
    }

    fn restore_boards(state: &mut WorkerState, name: &str, data: &serde_json::Value) -> Response {
        let params = serde_json::json!({
            "structure": name, "format": 2, "tree_type": "board_plan", "data": data,
        });
        dispatch(state, &req("restore_snapshot", params))
    }

    fn board_data(state: &mut WorkerState, structure: &str) -> serde_json::Value {
        let resp = dispatch(
            state,
            &req("take_snapshot", serde_json::json!({"structure": structure})),
        );
        assert_ok(&resp);
        assert_eq!(wire(&resp)["result"]["tree_type"], "board_plan");
        wire(&resp)["result"]["data"].clone()
    }

    #[test]
    fn create_board_plan_takes_settings_or_a_first_board_id() {
        let mut state = WorkerState::default();
        let nil = uuid::Uuid::nil().to_string();
        for (sent, expected, part) in [
            (
                serde_json::json!({"timestamp": 1}),
                "INVALID_PARAMS",
                "create_board_plan got neither config nor first_board_id",
            ),
            (
                serde_json::json!({"timestamp": 1, "config": null, "first_board_id": null}),
                "INVALID_PARAMS",
                "create_board_plan got neither config nor first_board_id",
            ),
            (
                serde_json::json!({"timestamp": 1, "config": legacy_board_config(), "first_board_id": FIRST}),
                "INVALID_PARAMS",
                "create_board_plan got both config and first_board_id",
            ),
            (
                serde_json::json!({"first_board_id": FIRST}),
                "INVALID_PARAMS",
                "create_board_plan got first_board_id without timestamp",
            ),
            (
                serde_json::json!({"timestamp": 1, "first_board_id": nil}),
                "INVALID_PARAMS",
                "the first board id is the nil UUID",
            ),
            (
                serde_json::json!({"timestamp": 1, "first_board_id": "x"}),
                "INVALID_PARAMS",
                "first_board_id",
            ),
            (
                serde_json::json!({"timestamp": 1, "first_board_id": FIRST, "width": 9}),
                "INVALID_DIMENSIONS",
                "width must be 2-5 (got 9)",
            ),
            (
                serde_json::json!({"timestamp": 1, "width": 9}),
                "INVALID_PARAMS",
                "create_board_plan got neither config nor first_board_id",
            ),
            (
                serde_json::json!({"timestamp": 1, "first_board_id": nil, "width": 9}),
                "INVALID_DIMENSIONS",
                "width must be 2-5 (got 9)",
            ),
        ] {
            let mut params = serde_json::json!({"structure": "b", "width": 2, "height": 1});
            params
                .as_object_mut()
                .unwrap()
                .extend(sent.as_object().unwrap().clone());
            let resp = dispatch(&mut state, &req("create_board_plan", params.clone()));
            assert_eq!(code(&resp), expected, "{params}: {}", message(&resp));
            assert!(
                message(&resp).contains(part),
                "{params}: {}",
                message(&resp)
            );
            assert!(state.trees.is_empty(), "{params}");
        }

        let no_settings = serde_json::json!({
            "structure": "b", "width": 2, "height": 1, "config": null, "first_board_id": FIRST, "timestamp": 1,
        });
        assert_ok(&dispatch(
            &mut state,
            &req("create_board_plan", no_settings.clone()),
        ));
        assert_eq!(
            board_data(&mut state, "b")["boards"][FIRST]["created_at"],
            1
        );
        let no_timestamp = serde_json::json!({
            "structure": "old", "width": 2, "height": 1, "config": legacy_board_config(),
        });
        assert_ok(&dispatch(
            &mut state,
            &req("create_board_plan", no_timestamp),
        ));
        let null_timestamp = serde_json::json!({
            "structure": "null", "width": 2, "height": 1, "config": legacy_board_config(), "timestamp": null,
        });
        assert_ok(&dispatch(
            &mut state,
            &req("create_board_plan", null_timestamp),
        ));
        for name in ["old", "null"] {
            let data = board_data(&mut state, name);
            assert!(data.get("config").is_some(), "{name}");
            let boards = data["boards"].as_object().unwrap();
            assert_eq!(boards.len(), 1, "{name}");
            for board in boards.values() {
                assert_eq!(board["created_at"], 0, "{name}");
            }
        }

        let no_kind = serde_json::json!({"structure": "b", "width": 2, "height": 1});
        for taken in [no_settings, no_kind] {
            let again = dispatch(&mut state, &req("create_board_plan", taken));
            assert_eq!(code(&again), "TREE_EXISTS");
            assert_eq!(message(&again), "structure 'b' already exists");
        }
        let malformed = serde_json::json!({
            "structure": "b", "width": 2, "height": 1, "first_board_id": "x",
        });
        let resp = dispatch(&mut state, &req("create_board_plan", malformed));
        assert_eq!(code(&resp), "INVALID_PARAMS", "{}", message(&resp));
    }

    #[test]
    fn create_board_plan_takes_its_params_as_a_list() {
        let mut state = WorkerState::default();
        for params in [
            serde_json::json!(["dated", 2, 1, legacy_board_config(), 7]),
            serde_json::json!(["undated", 2, 1, legacy_board_config()]),
        ] {
            assert_ok(&dispatch(&mut state, &req("create_board_plan", params)));
        }
        for (name, created_at) in [("dated", 7), ("undated", 0)] {
            let data = board_data(&mut state, name);
            for board in data["boards"].as_object().unwrap().values() {
                assert_eq!(board["created_at"], created_at, "{name}");
            }
        }
    }

    #[test]
    fn old_board_ops_refuse_a_change_set_structure_and_new_ones_refuse_a_legacy_one() {
        let mut state = WorkerState::default();
        assert_ok(&restore_boards(&mut state, "b", &two_board_data()));
        legacy_board_plan(&mut state);
        let params = |structure: &str| {
            serde_json::json!({
                "structure": structure, "user_id": C, "sponsor_id": ROOT, "board_id": FIRST,
                "member_ids": [A], "timestamp": 3, "cutoff_timestamp": 3,
                "steps": [], "changed_at": 3, "event_id": "e-3",
            })
        };
        for (structure, ops, expected) in [
            (
                "b",
                &[
                    "board_add_member",
                    "board_remove_member",
                    "board_compress_inactive",
                    "board_dissolve",
                    "board_detect_stalled",
                    "board_get_state",
                    "board_get_member",
                    "board_list",
                ][..],
                "structure 'b' is a board plan with no settings",
            ),
            (
                "old",
                &["check_board_change", "apply_board_change", "get_board_plan"][..],
                "structure 'old' is a board plan with settings",
            ),
        ] {
            let before = board_data(&mut state, structure);
            for op in ops {
                let resp = dispatch(&mut state, &req(op, params(structure)));
                assert_eq!(code(&resp), "UNSUPPORTED_OP", "{op}: {}", message(&resp));
                assert_eq!(message(&resp), expected, "{op}");
                assert_eq!(board_data(&mut state, structure), before, "{op}");
            }
        }
    }

    #[test]
    fn get_board_plan_answers_every_board_with_its_people_in_order() {
        let mut state = WorkerState::default();
        assert_ok(&restore_boards(&mut state, "b", &two_board_data()));

        let read = dispatch(
            &mut state,
            &req("get_board_plan", serde_json::json!({"structure": "b"})),
        );

        assert_ok(&read);
        let board = |id: &str, seq: u64, user_ids: serde_json::Value| {
            serde_json::json!({
                "board_id": id, "seq": seq, "parent_board_id": FIRST,
                "created_at": 20, "last_activity_at": 30, "user_ids": user_ids,
            })
        };
        assert_eq!(
            wire(&read)["result"],
            serde_json::json!({
                "width": 2, "height": 1, "next_board_seq": 3,
                "boards": [
                    board(LEFT, 1, serde_json::json!([A, B])),
                    board(RIGHT, 2, serde_json::json!([B])),
                ],
            })
        );
    }

    #[test]
    fn get_board_plan_refuses_a_bad_request() {
        let mut state = WorkerState::default();
        two_node_tree(&mut state);
        for (params, expected, part) in [
            (
                serde_json::json!({}),
                "MISSING_PARAM",
                "missing structure name",
            ),
            (
                serde_json::json!({"structure": "gone"}),
                "STRUCTURE_NOT_FOUND",
                "structure 'gone' not found",
            ),
            (
                serde_json::json!({"structure": "t"}),
                "INVALID_PARAMS",
                "structure 't' is not a board plan",
            ),
        ] {
            let resp = dispatch(&mut state, &req("get_board_plan", params));
            assert_eq!(code(&resp), expected, "{}", message(&resp));
            assert_eq!(message(&resp), part);
        }
    }

    #[test]
    fn a_board_snapshot_restores_as_the_kind_that_wrote_it() {
        let mut state = WorkerState::default();
        legacy_board_plan(&mut state);
        let old = board_data(&mut state, "old");
        let changed = two_board_data();

        assert_ok(&restore_boards(&mut state, "b", &changed));
        assert_ok(&restore_boards(&mut state, "old2", &old));
        assert_eq!(board_data(&mut state, "b"), changed);
        assert_eq!(board_data(&mut state, "old2"), old);
        for (op, name) in [("get_board_plan", "b"), ("board_list", "old2")] {
            let read = dispatch(&mut state, &req(op, serde_json::json!({"structure": name})));
            assert_ok(&read);
        }

        let mut twice = changed.clone();
        twice["boards"][LEFT]["positions"][1] = A.into();
        let mut no_settings = old.clone();
        no_settings.as_object_mut().unwrap().remove("config");
        let mut null_settings = changed.clone();
        null_settings["config"] = serde_json::Value::Null;
        for (data, expected, part) in [
            (
                twice,
                "INCONSISTENT_SNAPSHOT",
                format!("board {LEFT} seats {A} in more than one position"),
            ),
            (no_settings, "INVALID_PARAMS", "unknown field".to_string()),
            (null_settings, "INVALID_PARAMS", "null".to_string()),
        ] {
            let resp = restore_boards(&mut state, "bad", &data);
            assert_eq!(code(&resp), expected, "{}", message(&resp));
            assert!(message(&resp).contains(&part), "{}", message(&resp));
            assert!(!state.trees.contains_key("bad"));
        }
    }

    /// Board FIRST of `b` has three seats and holds ROOT, A and B.
    fn full_board_plan(state: &mut WorkerState) {
        assert_ok(&dispatch(
            state,
            &req(
                "create_board_plan",
                serde_json::json!({
                    "structure": "b", "width": 2, "height": 1, "first_board_id": FIRST, "timestamp": 10,
                }),
            ),
        ));
        assert_ok(&board_op(
            state,
            "apply_board_change",
            serde_json::json!([seat(FIRST, ROOT, 0), seat(FIRST, A, 1), seat(FIRST, B, 2)]),
        ));
    }

    fn seat(board: &str, user: &str, position: u32) -> serde_json::Value {
        serde_json::json!({"kind": "seat", "board_id": board, "user_id": user, "position": position})
    }

    /// Splits FIRST. LEFT gets A and RIGHT gets B.
    fn split_first() -> serde_json::Value {
        serde_json::json!({"kind": "split", "board_id": FIRST, "cycled_user_id": ROOT, "new_boards": [
            {"board_id": LEFT, "seq": 1, "user_ids": [A]},
            {"board_id": RIGHT, "seq": 2, "user_ids": [B]},
        ]})
    }

    fn board_op(state: &mut WorkerState, op: &str, steps: serde_json::Value) -> Response {
        let params = serde_json::json!({
            "structure": "b", "steps": steps, "changed_at": 20, "event_id": "e-2",
        });
        dispatch(state, &req(op, params))
    }

    #[test]
    fn a_board_change_is_checked_and_then_applied() {
        let mut state = WorkerState::default();
        full_board_plan(&mut state);
        let before = board_data(&mut state, "b");
        let steps = serde_json::json!([split_first(), seat(LEFT, ROOT, 1)]);

        let checked = board_op(&mut state, "check_board_change", steps.clone());
        assert_ok(&checked);
        assert_eq!(
            wire(&checked)["result"],
            serde_json::json!({"checked": true})
        );
        assert_eq!(board_data(&mut state, "b"), before);

        let applied = board_op(&mut state, "apply_board_change", steps);
        assert_ok(&applied);
        assert_eq!(
            wire(&applied)["result"],
            serde_json::json!({"applied": true})
        );
        let read = dispatch(
            &mut state,
            &req("get_board_plan", serde_json::json!({"structure": "b"})),
        );
        assert_ok(&read);
        assert_eq!(
            wire(&read)["result"],
            serde_json::json!({
                "width": 2, "height": 1, "next_board_seq": 3,
                "boards": [
                    {
                        "board_id": LEFT, "seq": 1, "parent_board_id": FIRST,
                        "created_at": 20, "last_activity_at": 20, "user_ids": [A, ROOT],
                    },
                    {
                        "board_id": RIGHT, "seq": 2, "parent_board_id": FIRST,
                        "created_at": 20, "last_activity_at": 20, "user_ids": [B],
                    },
                ],
            })
        );
    }

    #[test]
    fn a_refused_board_change_names_the_rule_and_changes_nothing() {
        let mut state = WorkerState::default();
        full_board_plan(&mut state);
        let before = board_data(&mut state, "b");

        for op in ["check_board_change", "apply_board_change"] {
            let resp = board_op(
                &mut state,
                op,
                serde_json::json!([split_first(), seat(LEFT, C, 2)]),
            );
            assert_eq!(code(&resp), "CHANGE_STEP_REFUSED", "{op}");
            assert_eq!(
                message(&resp),
                format!(
                    "step 1 (seat) refused: POSITION_NOT_NEXT: position is 2; the next open position on board {LEFT} is 1"
                ),
                "{op}"
            );
            assert_eq!(board_data(&mut state, "b"), before, "{op}");
        }
    }

    #[test]
    fn a_fault_in_each_phase_marks_the_board_plan_unusable() {
        use network_engine::board_plan::change::fault::{self, Fault};

        let refused = serde_json::json!([split_first(), seat(LEFT, C, 2)]);
        let failed = "failed: the boards fail validation after an undo: injected restore failure";
        for (armed, detail) in [
            (
                Fault::PanicAtStep(1),
                "panicked: injected fault: PanicAtStep(1) at step 1 (seat)".to_string(),
            ),
            (
                Fault::PanicInRestore,
                "panicked: injected fault: PanicInRestore at restore".to_string(),
            ),
            (
                Fault::FailRestore,
                format!(
                    "{failed} while undoing: step 1 (seat) refused: position is 2; the next open position on board {LEFT} is 1 at restore"
                ),
            ),
        ] {
            for (op, event) in [
                ("check_board_change", ""),
                ("apply_board_change", ", event e-2"),
            ] {
                let mut state = WorkerState::default();
                full_board_plan(&mut state);

                fault::arm(Some(armed));
                let resp = board_op(&mut state, op, refused.clone());
                fault::arm(None);

                let expected = format!("structure 'b' is unusable: {op} {detail}{event}");
                assert_eq!(code(&resp), "TREE_UNUSABLE", "{op} {armed:?}");
                assert_eq!(message(&resp), expected, "{op} {armed:?}");
                for later in ["check_board_change", "apply_board_change", "get_board_plan"] {
                    let resp = board_op(&mut state, later, serde_json::json!([]));
                    assert_eq!(code(&resp), "TREE_UNUSABLE", "{op} {armed:?}, then {later}");
                    assert_eq!(message(&resp), expected, "{op} {armed:?}, then {later}");
                }

                assert_ok(&dispatch(
                    &mut state,
                    &req("drop_structure", serde_json::json!({"structure": "b"})),
                ));
                full_board_plan(&mut state);
            }
        }
    }

    #[test]
    fn a_passing_check_that_fails_its_restore_marks_the_board_plan_unusable() {
        use network_engine::board_plan::change::fault::{self, Fault};

        let mut state = WorkerState::default();
        full_board_plan(&mut state);

        fault::arm(Some(Fault::FailRestore));
        let resp = board_op(
            &mut state,
            "check_board_change",
            serde_json::json!([split_first()]),
        );
        fault::arm(None);

        assert_eq!(code(&resp), "TREE_UNUSABLE");
        assert_eq!(
            message(&resp),
            "structure 'b' is unusable: check_board_change failed: the boards fail validation after an undo: injected restore failure at restore"
        );
    }

    /// Checks which refusal wins when a request breaks more than one rule.
    #[test]
    fn board_change_refusals_keep_their_order() {
        let mut state = WorkerState::default();
        full_board_plan(&mut state);
        legacy_board_plan(&mut state);
        two_node_tree(&mut state);
        state.unusable.insert("held".into(), unusable());
        let before = board_data(&mut state, "b");
        let bad_step = serde_json::json!([{"kind": "teleport"}]);
        let refused = serde_json::json!([seat(FIRST, C, 0)]);

        for (both, params, expected, part) in [
            (
                "not an object, no structure",
                serde_json::json!([]),
                "INVALID_PARAMS",
                "params must be a JSON object",
            ),
            (
                "no structure, no steps",
                serde_json::json!({"structure": 7}),
                "MISSING_PARAM",
                "missing structure name",
            ),
            (
                "unusable, not found",
                serde_json::json!({"structure": "held"}),
                "TREE_UNUSABLE",
                "structure 'held' is unusable",
            ),
            (
                "not found, no steps",
                serde_json::json!({"structure": "gone"}),
                "STRUCTURE_NOT_FOUND",
                "structure 'gone' not found",
            ),
            (
                "not a board plan, malformed step",
                serde_json::json!({"structure": "t", "steps": bad_step, "changed_at": 1, "event_id": "e"}),
                "INVALID_PARAMS",
                "structure 't' is not a board plan",
            ),
            (
                "settings, malformed step",
                serde_json::json!({"structure": "old", "steps": bad_step, "changed_at": 1, "event_id": "e"}),
                "UNSUPPORTED_OP",
                "structure 'old' is a board plan with settings",
            ),
            (
                "malformed step, blank event",
                serde_json::json!({"structure": "b", "steps": bad_step, "changed_at": 1, "event_id": " "}),
                "INVALID_PARAMS",
                "unknown variant `teleport`",
            ),
            (
                "no steps, blank event",
                serde_json::json!({"structure": "b", "changed_at": 1, "event_id": " "}),
                "INVALID_PARAMS",
                "missing field `steps`",
            ),
            (
                "no changed_at, refused step",
                serde_json::json!({"structure": "b", "steps": refused, "event_id": "e"}),
                "INVALID_PARAMS",
                "missing field `changed_at`",
            ),
            (
                "refused step, then another",
                serde_json::json!({"structure": "b", "steps": [split_first(), split_first(), seat(FIRST, C, 0)], "changed_at": 1, "event_id": "e"}),
                "CHANGE_STEP_REFUSED",
                "step 1 (split) refused: BOARD_NOT_FOUND",
            ),
        ] {
            for op in ["check_board_change", "apply_board_change"] {
                let resp = dispatch(&mut state, &req(op, params.clone()));
                assert_eq!(code(&resp), expected, "{op}, {both}: {}", message(&resp));
                assert!(
                    message(&resp).contains(part),
                    "{op}, {both}: {}",
                    message(&resp)
                );
            }
        }

        let no_event = serde_json::json!({"structure": "b", "steps": refused, "changed_at": 1});
        for (event_id, part) in [
            (None, "missing field `event_id`"),
            (
                Some(""),
                "apply_board_change got event_id \"\"; it must be non-empty",
            ),
            (
                Some("  "),
                "apply_board_change got event_id \"  \"; it must be non-empty",
            ),
        ] {
            let mut params = no_event.clone();
            if let Some(event_id) = event_id {
                params["event_id"] = event_id.into();
            }
            let resp = dispatch(&mut state, &req("apply_board_change", params));
            assert_eq!(code(&resp), "INVALID_PARAMS", "{event_id:?}");
            assert!(
                message(&resp).contains(part),
                "{event_id:?}: {}",
                message(&resp)
            );
        }
        let checked = dispatch(&mut state, &req("check_board_change", no_event));
        assert_eq!(
            code(&checked),
            "CHANGE_STEP_REFUSED",
            "{}",
            message(&checked)
        );
        assert_eq!(board_data(&mut state, "b"), before);
    }

    #[test]
    fn a_null_list_of_board_steps_is_empty_and_one_inside_a_step_is_malformed() {
        let mut state = WorkerState::default();
        full_board_plan(&mut state);
        let before = board_data(&mut state, "b");
        let mut null_people = split_first();
        null_people["new_boards"][0]["user_ids"] = serde_json::Value::Null;

        for op in ["check_board_change", "apply_board_change"] {
            assert_ok(&board_op(&mut state, op, serde_json::Value::Null));
            for step in [
                serde_json::json!({"kind": "dissolve", "board_id": FIRST, "user_ids": null}),
                serde_json::json!({"kind": "split", "board_id": FIRST, "cycled_user_id": ROOT, "new_boards": null}),
                null_people.clone(),
            ] {
                let resp = board_op(&mut state, op, serde_json::json!([step]));
                assert_eq!(code(&resp), "INVALID_PARAMS", "{op}: {}", message(&resp));
                assert!(message(&resp).contains("null"), "{}", message(&resp));
            }
            assert_eq!(board_data(&mut state, "b"), before, "{op}");
        }
    }
}
