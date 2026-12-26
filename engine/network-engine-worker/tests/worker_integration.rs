mod common;

use network_engine::config::StructureConfig;
use network_engine::decimal::Dec;

/// The text of a JSON number.
fn number_text(value: &serde_json::Value) -> &str {
    value.as_number().expect("a JSON number").as_str()
}

const ROOT: &str = "00000000-0000-0000-0000-000000000001";
const CHILD: &str = "00000000-0000-0000-0000-000000000002";
const GRANDCHILD: &str = "00000000-0000-0000-0000-000000000003";

/// The default tree name used across integration tests.
const TREE_NAME: &str = "Test";

/// Creates a named unilevel tree on the worker.
fn create_tree(child: &mut std::process::Child, name: &str) {
    let resp = common::send_receive(
        child,
        &format!(
            r#"{{"id":"setup-tree","op":"create_tree","params":{{"structure":"{}","tree_type":"unilevel"}}}}"#,
            name
        ),
    );
    assert!(
        resp.contains(r#""ok":true"#),
        "create_tree failed: {}",
        resp
    );
}

fn root_step(user: &str, enrolled_at: i64) -> serde_json::Value {
    serde_json::json!({"kind": "place_root", "user_id": user, "enrolled_at": enrolled_at})
}

fn child_step(user: &str, parent: &str, sponsor: &str, enrolled_at: i64) -> serde_json::Value {
    serde_json::json!({"kind": "place", "user_id": user, "parent_id": parent,
        "sponsor_id": sponsor, "enrolled_at": enrolled_at})
}

fn slot_step(
    user: &str,
    parent: &str,
    sponsor: &str,
    position: u8,
    enrolled_at: i64,
) -> serde_json::Value {
    let mut step = child_step(user, parent, sponsor, enrolled_at);
    step["position"] = serde_json::json!(position);
    step
}

fn leaf_step(user: &str) -> serde_json::Value {
    serde_json::json!({"kind": "detach_leaf", "user_id": user})
}

/// Applies a change set the test needs to pass.
#[track_caller]
fn seed(child: &mut std::process::Child, structure: &str, steps: &[serde_json::Value]) {
    let request = serde_json::json!({
        "id": "seed", "op": "apply_change",
        "params": {"structure": structure, "event_id": "seed", "steps": steps},
    });
    let resp = common::send_receive(child, &request.to_string());
    assert!(resp.contains(r#""ok":true"#), "setup failed: {resp}");
}

/// Builds a 3-node chain: root -> child -> grandchild.
/// Creates the tree first, then adds nodes with sponsor_id.
fn build_three_node_chain(child: &mut std::process::Child) {
    create_tree(child, TREE_NAME);
    seed(
        child,
        TREE_NAME,
        &[
            root_step(ROOT, 100),
            child_step(CHILD, ROOT, ROOT, 200),
            child_step(GRANDCHILD, CHILD, CHILD, 300),
        ],
    );
}

/// A snapshot map giving each of `ids` the same active snapshot at `rank`.
fn snapshots_json(rank: &str, ids: &[&str]) -> String {
    let entries: Vec<String> = ids
        .iter()
        .map(|id| {
            format!(
                r#""{}":{{"rank":"{}","personal_volume":100.0,"status":"active","has_order_in_period":true}}"#,
                id, rank
            )
        })
        .collect();
    format!("{{{}}}", entries.join(","))
}

/// Asserts `resp` is the calculation refusal for `user_id` having no snapshot.
fn assert_refuses_missing_snapshot(resp: &str, user_id: &str) {
    let expected = format!("distributor {} has no snapshot", user_id);
    assert!(
        resp.contains(r#""ok":false"#)
            && resp.contains("CALCULATION_ERROR")
            && resp.contains(&expected),
        "expected CALCULATION_ERROR containing {:?}, got: {}",
        expected,
        resp
    );
}

#[test]
fn ping_returns_protocol_version() {
    let mut child = common::spawn_worker();
    let response = common::send_receive(&mut child, r#"{"id":"1","op":"ping"}"#);
    assert!(response.contains(r#""ok":true"#));

    let parsed: serde_json::Value = serde_json::from_str(&response).unwrap();
    assert_eq!(parsed["id"], "1");
    assert_eq!(parsed["result"]["protocol_version"], 33);

    drop(child.stdin.take());
    child.wait().unwrap();
}

#[test]
fn unknown_op_returns_error() {
    let mut child = common::spawn_worker();
    let response = common::send_receive(&mut child, r#"{"id":"2","op":"bogus"}"#);
    assert!(response.contains(r#""ok":false"#));
    assert!(response.contains("UNKNOWN_OP"));

    let parsed: serde_json::Value = serde_json::from_str(&response).unwrap();
    assert_eq!(parsed["id"], "2");

    drop(child.stdin.take());
    child.wait().unwrap();
}

#[test]
fn load_plan_with_invalid_params_returns_error() {
    let mut child = common::spawn_worker();
    let response = common::send_receive(
        &mut child,
        r#"{"id":"3","op":"load_plan","params":{"not":"a plan"}}"#,
    );
    assert!(response.contains(r#""ok":false"#));
    assert!(response.contains("INVALID_PLAN"));
    drop(child.stdin.take());
    child.wait().unwrap();
}

#[test]
fn invalid_json_returns_error() {
    let mut child = common::spawn_worker();
    let response = common::send_receive(&mut child, "not json at all");
    assert!(response.contains(r#""ok":false"#));
    assert!(response.contains("INVALID_REQUEST"));
    drop(child.stdin.take());
    child.wait().unwrap();
}

// --- Tree query handler integration tests ---
//
// All query tests share the same 3-node chain: root(001) -> child(002) -> grandchild(003).
// Each test spawns a fresh worker to avoid shared state.

#[test]
fn get_parent_of_grandchild_returns_child() {
    let mut worker = common::spawn_worker();
    build_three_node_chain(&mut worker);

    let resp = common::send_receive(
        &mut worker,
        &format!(
            r#"{{"id":"q1","op":"get_parent","params":{{"structure":"{}","user_id":"{}"}}}}"#,
            TREE_NAME, GRANDCHILD
        ),
    );
    assert!(resp.contains(r#""ok":true"#));
    assert!(resp.contains(CHILD));
    assert!(resp.contains(r#""depth":1"#));

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn get_parent_of_root_returns_null() {
    let mut worker = common::spawn_worker();
    build_three_node_chain(&mut worker);

    let resp = common::send_receive(
        &mut worker,
        &format!(
            r#"{{"id":"q2","op":"get_parent","params":{{"structure":"{}","user_id":"{}"}}}}"#,
            TREE_NAME, ROOT
        ),
    );
    assert!(resp.contains(r#""ok":true"#));
    assert!(resp.contains(r#""result":null"#));

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn get_children_of_root_returns_child() {
    let mut worker = common::spawn_worker();
    build_three_node_chain(&mut worker);

    let resp = common::send_receive(
        &mut worker,
        &format!(
            r#"{{"id":"q3","op":"get_children","params":{{"structure":"{}","user_id":"{}"}}}}"#,
            TREE_NAME, ROOT
        ),
    );
    assert!(resp.contains(r#""ok":true"#));
    assert!(resp.contains(CHILD));
    // Root's children should not include grandchild (that's child's child)
    assert!(!resp.contains(GRANDCHILD));

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn get_upline_of_grandchild_returns_chain_to_root() {
    let mut worker = common::spawn_worker();
    build_three_node_chain(&mut worker);

    let resp = common::send_receive(
        &mut worker,
        &format!(
            r#"{{"id":"q4","op":"get_upline","params":{{"structure":"{}","user_id":"{}","depth":0}}}}"#,
            TREE_NAME, GRANDCHILD
        ),
    );
    assert!(resp.contains(r#""ok":true"#));
    // Upline order: [child, root] -- immediate parent first
    assert!(resp.contains(CHILD));
    assert!(resp.contains(ROOT));

    // Verify the response is a JSON array with 2 elements by parsing
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    let result = parsed["result"].as_array().unwrap();
    assert_eq!(result.len(), 2);
    assert_eq!(result[0]["user_id"].as_str().unwrap(), CHILD);
    assert_eq!(result[1]["user_id"].as_str().unwrap(), ROOT);

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn get_downline_of_root_with_depth_1_returns_child_only() {
    let mut worker = common::spawn_worker();
    build_three_node_chain(&mut worker);

    let resp = common::send_receive(
        &mut worker,
        &format!(
            r#"{{"id":"q5","op":"get_downline","params":{{"structure":"{}","user_id":"{}","depth":1}}}}"#,
            TREE_NAME, ROOT
        ),
    );
    assert!(resp.contains(r#""ok":true"#));

    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    let result = parsed["result"].as_array().unwrap();
    assert_eq!(result.len(), 1);
    assert_eq!(result[0]["user_id"].as_str().unwrap(), CHILD);

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn get_position_of_child_returns_correct_metadata() {
    let mut worker = common::spawn_worker();
    build_three_node_chain(&mut worker);

    let resp = common::send_receive(
        &mut worker,
        &format!(
            r#"{{"id":"q6","op":"get_position","params":{{"structure":"{}","user_id":"{}"}}}}"#,
            TREE_NAME, CHILD
        ),
    );
    assert!(resp.contains(r#""ok":true"#));

    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    let result = &parsed["result"];
    assert_eq!(result["user_id"].as_str().unwrap(), CHILD);
    assert_eq!(result["parent_user_id"].as_str().unwrap(), ROOT);
    assert_eq!(result["sponsor_user_id"].as_str().unwrap(), ROOT);
    assert_eq!(result["position"].as_u64().unwrap(), 0); // first child of root
    assert_eq!(result["depth"].as_u64().unwrap(), 1);
    assert_eq!(result["child_count"].as_u64().unwrap(), 1); // grandchild
    assert_eq!(result["enrolled_at"].as_i64().unwrap(), 200);

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn is_descendant_of_grandchild_under_root_returns_true() {
    let mut worker = common::spawn_worker();
    build_three_node_chain(&mut worker);

    let resp = common::send_receive(
        &mut worker,
        &format!(
            r#"{{"id":"q7","op":"is_descendant_of","params":{{"structure":"{}","user_id":"{}","ancestor_id":"{}"}}}}"#,
            TREE_NAME, GRANDCHILD, ROOT
        ),
    );
    assert!(resp.contains(r#""ok":true"#));
    assert!(resp.contains(r#""is_descendant":true"#));

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn is_descendant_of_root_under_grandchild_returns_false() {
    let mut worker = common::spawn_worker();
    build_three_node_chain(&mut worker);

    let resp = common::send_receive(
        &mut worker,
        &format!(
            r#"{{"id":"q8","op":"is_descendant_of","params":{{"structure":"{}","user_id":"{}","ancestor_id":"{}"}}}}"#,
            TREE_NAME, ROOT, GRANDCHILD
        ),
    );
    assert!(resp.contains(r#""ok":true"#));
    assert!(resp.contains(r#""is_descendant":false"#));

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn query_without_tree_returns_structure_not_found() {
    let mut worker = common::spawn_worker();

    // Try all query ops without creating a tree. All should return STRUCTURE_NOT_FOUND.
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
    ] {
        let params = if op == "is_descendant_of" {
            format!(
                r#"{{"structure":"{}","user_id":"{}","ancestor_id":"{}"}}"#,
                TREE_NAME, ROOT, CHILD
            )
        } else {
            format!(r#"{{"structure":"{}","user_id":"{}"}}"#, TREE_NAME, ROOT)
        };
        let resp = common::send_receive(
            &mut worker,
            &format!(r#"{{"id":"err-{}","op":"{}","params":{}}}"#, op, op, params),
        );
        assert!(
            resp.contains("STRUCTURE_NOT_FOUND"),
            "{} should return STRUCTURE_NOT_FOUND without created tree, got: {}",
            op,
            resp
        );
    }

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

// --- Commission calculation integration tests ---
//
// These tests exercise the full pipeline: load a plan, build a tree,
// send volume, verify commission earnings.

/// A minimal compensation plan JSON with a single "Test" unilevel structure.
///
/// - One rank: "member" with rate 0.05 at levels 1-3
/// - Eligibility: min PV 0, everyone eligible
/// - No compression
///
/// Modeled after `build_test_plan` in `unilevel_commission_properties.rs`.
const TEST_PLAN_JSON: &str = r#"{
    "name": "Integration Test Plan",
    "version": 2,
    "structures": [
        {
            "type": "unilevel",
            "config": {
                "id": "5a000000-0000-4000-8000-000000000001",
                "name": "Test",
                "level_commission": {
                    "broad_commission_percent": 0.40,
                    "volume_to_dollar_multiplier": null,
                    "commissionable_depth": 3,
                    "rate_table": {
                        "member": { "1": 0.05, "2": 0.05, "3": 0.05 }
                    }
                },
                "compression": null
            }
        }
    ],
    "period": {
        "length": "month",
        "start_date": "2026-03-01",
        "payout_lag_days": 14
    },
    "volume": {
        "inhibit_signup_volume": false,
        "base_currency": "USD",
        "volume_to_dollar_multiplier": 1.0,
        "deduct_qualifying_volume": false
    },
    "ranks": [
        {
            "name": "member",
            "ordinal": 1,
            "qualification": {
                "structures": [],
                "required_products": []
            },
            "qualified_structures": ["Test"],
            "demotion_policy": "promotion_only"
        }
    ],
    "rank_tracking": { "track_achieved_rank": false },
    "rank_features": { "constraints_enabled": false, "overrides_enabled": false },
    "commission_eligibility": {
        "min_personal_volume": 0.0,
        "require_order_in_period": false,
        "eligible_statuses": [],
        "active_leg_tiers": []
    },
    "bonuses": {
        "matching": null,
        "sponsor": null,
        "fast_start": null,
        "rank_advancement": null,
        "leadership_development": null,
        "infinity": null,
        "lifestyle": null,
        "pool": null,
        "matrix_completion": null,
        "position": null,
        "board_cycling": null
    },
    "payout": {
        "base_currency": "USD",
        "minimum_amount": 50.0,
        "split_payouts_enabled": true,
        "methods": [
            { "type": "bank_transfer", "fee": 2.50 }
        ]
    },
    "caps": {
        "per_distributor_per_period": null,
        "company_payout_cap_percent": 0.42,
        "cap_enforcement": "pro_rata",
        "clawback_on_refund": false
    },
    "placement": {
        "donated_placement": null,
        "holding_tank": null,
        "binary_placement": null
    }
}"#;

/// Loads the test plan into the worker. Asserts success.
fn load_test_plan(worker: &mut std::process::Child) {
    // The wire protocol sends one JSON object per line. We need the plan JSON
    // on a single line inside the "params" field. Remove all newlines and
    // excess whitespace by minifying.
    let minified: String = TEST_PLAN_JSON
        .lines()
        .map(|l| l.trim())
        .collect::<Vec<_>>()
        .join("");
    let request = format!(
        r#"{{"id":"load-plan","op":"load_plan","params":{}}}"#,
        minified
    );
    let resp = common::send_receive(worker, &request);
    assert!(resp.contains(r#""ok":true"#), "load_plan failed: {}", resp);
}

/// Minifies a plan JSON body and sends it via `load_plan`, returning the raw
/// response. Unlike `load_test_plan`, it does not assert success — the
/// validation-gate tests need to inspect the rejection.
fn send_load_plan(worker: &mut std::process::Child, plan_json: &str) -> String {
    let minified: String = plan_json
        .lines()
        .map(|l| l.trim())
        .collect::<Vec<_>>()
        .join("");
    let request = format!(
        r#"{{"id":"load-plan","op":"load_plan","params":{}}}"#,
        minified
    );
    common::send_receive(worker, &request)
}

/// The bytes `load_plan` hashes are the ones it received, not a re-serialized
/// form. `send_load_plan` minifies before sending, so the request's `params`
/// and this expectation are byte-identical by construction.
fn expected_plan_hash(plan_json: &str) -> String {
    let minified: String = plan_json
        .lines()
        .map(|l| l.trim())
        .collect::<Vec<_>>()
        .join("");
    // sha2 0.11 returns a `hybrid_array::Array`, which does not implement
    // LowerHex. The `{:x}` idiom that works on 0.10's `generic-array` does not
    // compile here.
    let digest = <sha2::Sha256 as sha2::Digest>::digest(minified.as_bytes());
    let mut hex = String::with_capacity(64);
    for byte in digest {
        use std::fmt::Write;
        write!(hex, "{byte:02x}").expect("writing to a String cannot fail");
    }
    format!("sha256:{hex}")
}

/// Asserts `resp` is a refusal with `code` whose message starts with `prefix`,
/// then `path`, then text holding `inner`.
fn assert_refused_at_path(resp: &str, code: &str, prefix: &str, path: &str, inner: &str) {
    let parsed: serde_json::Value = serde_json::from_str(resp).unwrap();
    assert_eq!(parsed["ok"], false, "response: {resp}");
    assert_eq!(parsed["error"]["code"], code, "response: {resp}");
    let message = parsed["error"]["message"].as_str().unwrap();
    let rest = message
        .strip_prefix(&format!("{prefix}{path}: "))
        .unwrap_or_else(|| panic!("message: {message}"));
    assert!(rest.contains(inner), "message: {message}");
}

#[test]
fn load_plan_refuses_an_authored_value_of_ten_to_the_fifteenth_and_names_its_path() {
    let mut worker = common::spawn_worker();
    let plan = TEST_PLAN_JSON.replace(
        r#""volume_to_dollar_multiplier": 1.0,"#,
        r#""volume_to_dollar_multiplier": 1e15,"#,
    );
    assert_ne!(
        plan, TEST_PLAN_JSON,
        "the multiplier replacement did not match"
    );
    let resp = send_load_plan(&mut worker, &plan);
    assert_refused_at_path(
        &resp,
        "INVALID_PLAN",
        "failed to deserialize plan: ",
        "volume.volume_to_dollar_multiplier",
        "below 10^15",
    );
    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn load_plan_refuses_a_quoted_number_and_names_its_path() {
    let mut worker = common::spawn_worker();
    let plan = TEST_PLAN_JSON.replace(
        r#""volume_to_dollar_multiplier": 1.0,"#,
        r#""volume_to_dollar_multiplier": "1","#,
    );
    assert_ne!(
        plan, TEST_PLAN_JSON,
        "the multiplier replacement did not match"
    );
    let resp = send_load_plan(&mut worker, &plan);
    assert_refused_at_path(
        &resp,
        "INVALID_PLAN",
        "failed to deserialize plan: ",
        "volume.volume_to_dollar_multiplier",
        "invalid type: string",
    );
    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn load_plan_refuses_eleven_decimal_places_and_names_its_path() {
    let mut worker = common::spawn_worker();
    let plan = TEST_PLAN_JSON.replacen(
        r#""structures": [],"#,
        r#""structures": [{"structure": "Test", "personal_volume": 0.00000000001, "group_volume": 0.0, "max_group_volume_per_leg": 0.0, "min_retail_volume": 0.0, "distributor_count": null}],"#,
        1,
    );
    assert_ne!(
        plan, TEST_PLAN_JSON,
        "the structures replacement did not match"
    );
    let resp = send_load_plan(&mut worker, &plan);
    assert_refused_at_path(
        &resp,
        "INVALID_PLAN",
        "failed to deserialize plan: ",
        "ranks[0].qualification.structures[0].personal_volume",
        "at most 10 decimal places",
    );
    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn load_plan_refuses_a_quoted_nan_rank_threshold_and_names_its_path() {
    let mut worker = common::spawn_worker();
    let plan = TEST_PLAN_JSON.replacen(
        r#""structures": [],"#,
        r#""structures": [{"structure": "Test", "personal_volume": 0.0, "group_volume": "NaN", "max_group_volume_per_leg": 0.0, "min_retail_volume": 0.0, "distributor_count": null}],"#,
        1,
    );
    assert_ne!(
        plan, TEST_PLAN_JSON,
        "the structures replacement did not match"
    );
    let resp = send_load_plan(&mut worker, &plan);
    assert_refused_at_path(
        &resp,
        "INVALID_PLAN",
        "failed to deserialize plan: ",
        "ranks[0].qualification.structures[0].group_volume",
        "invalid type: string",
    );
    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// Sends `calculate_unilevel` with one volume entry whose `cv_amount` is `cv`.
fn calculate_unilevel_with_cv(cv: &str) -> String {
    let mut worker = common::spawn_worker();
    load_test_plan(&mut worker);
    let request = format!(
        r#"{{"id":"u-path","op":"calculate_unilevel","params":{{"structure":"Test","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{{}},"volume":[{{"source_id":"{GRANDCHILD}","cv_amount":{cv}}}]}}}}"#
    );
    let resp = common::send_receive(&mut worker, &request);
    drop(worker.stdin.take());
    worker.wait().unwrap();
    resp
}

#[test]
fn calculate_unilevel_refuses_a_quoted_cv_amount_and_names_its_path() {
    let resp = calculate_unilevel_with_cv(r#""100""#);
    assert_refused_at_path(
        &resp,
        "INVALID_PARAMS",
        "",
        "volume[0].cv_amount",
        "invalid type: string",
    );
}

#[test]
fn calculate_unilevel_refuses_an_out_of_envelope_cv_amount_and_names_its_path() {
    let resp = calculate_unilevel_with_cv("1e15");
    assert_refused_at_path(
        &resp,
        "INVALID_PARAMS",
        "",
        "volume[0].cv_amount",
        "below 10^15",
    );
}

#[test]
fn calculate_unilevel_refuses_eleven_decimal_places_and_names_its_path() {
    let resp = calculate_unilevel_with_cv("0.00000000001");
    assert_refused_at_path(
        &resp,
        "INVALID_PARAMS",
        "",
        "volume[0].cv_amount",
        "at most 10 decimal places",
    );
}

#[test]
fn load_plan_records_a_plan_hash_over_the_bytes_it_received() {
    let mut worker = common::spawn_worker();
    let resp = send_load_plan(&mut worker, STREAMLINE_TEST_PLAN_JSON);
    assert!(resp.contains(r#""ok":true"#), "load_plan failed: {resp}");

    let parsed: serde_json::Value = serde_json::from_str(&resp).expect("parse response");
    let hash = parsed["result"]["plan"]["hash"]
        .as_str()
        .unwrap_or_else(|| panic!("load_plan must report a plan hash: {resp}"));

    assert_eq!(
        hash,
        expected_plan_hash(STREAMLINE_TEST_PLAN_JSON),
        "the worker hashed different bytes than it was sent"
    );
}

#[test]
fn a_plan_hash_is_sha256_prefixed_64_lowercase_hex() {
    // The format is pinned by internal/networkengine/plan_hash.go and by a
    // CHECK on the commission_runs table, so a wrong hex idiom must fail here
    // rather than produce a plausible-looking string that only differs from
    // Go's.
    let mut worker = common::spawn_worker();
    let resp = send_load_plan(&mut worker, STREAMLINE_TEST_PLAN_JSON);
    let parsed: serde_json::Value = serde_json::from_str(&resp).expect("parse response");
    let hash = parsed["result"]["plan"]["hash"]
        .as_str()
        .unwrap_or_else(|| panic!("load_plan must report a plan hash: {resp}"));

    let hex = hash
        .strip_prefix("sha256:")
        .unwrap_or_else(|| panic!("hash must carry the sha256: prefix: {hash}"));
    assert_eq!(hex.len(), 64, "expected 64 hex characters: {hash}");
    assert!(
        hex.chars().all(|c| matches!(c, '0'..='9' | 'a'..='f')),
        "hash must be lowercase hex: {hash}"
    );
}

#[test]
fn a_rejected_plan_leaves_the_previous_identity_in_place() {
    // Identity is stored only after deserialization and validation. A plan
    // that fails the gate must not overwrite the identity of the plan the
    // worker is still holding, or a later calculation would report a hash for
    // a plan it never loaded.
    let mut worker = common::spawn_worker();
    let good = send_load_plan(&mut worker, STREAMLINE_TEST_PLAN_JSON);
    assert!(good.contains(r#""ok":true"#), "setup load failed: {good}");
    let first: serde_json::Value = serde_json::from_str(&good).expect("parse");
    let first_hash = first["result"]["plan"]["hash"]
        .as_str()
        .expect("hash")
        .to_string();

    let bad = STREAMLINE_TEST_PLAN_JSON.replace("\"percent\": 0.10", "\"percent\": 5.0");
    assert!(
        bad != STREAMLINE_TEST_PLAN_JSON,
        "the replacement did not match"
    );
    let rejected = send_load_plan(&mut worker, &bad);
    assert!(
        rejected.contains(r#""ok":false"#),
        "the invalid plan should have been rejected: {rejected}"
    );

    // Read the identity the worker is still holding, without reloading
    // anything. Reloading the good plan here would rewrite the identity with
    // the same bytes, so the assertion would hold whether or not the rejected
    // plan had clobbered it in between. That version of this test passed with
    // the identity write moved above both gates, which is the exact violation
    // this test's name claims to catch.
    //
    // A calculate_* response reports the stored identity, so it observes the
    // post-rejection state directly.
    // The structure has to exist for the op to resolve, but nothing is added
    // to it. An empty volume short-circuits every stream body, so the response
    // carries no earnings and no walks and still carries the identity, which
    // is the only field this test reads.
    create_streamline(&mut worker);
    let probe = common::send_receive(
        &mut worker,
        &format!(
            r#"{{"id":"identity-probe","op":"calculate_streamline","params":{{"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{{}},"volume":[]}}}}"#,
            SL_STRUCTURE
        ),
    );
    let held: serde_json::Value = serde_json::from_str(&probe).expect("parse");
    assert_eq!(
        held["result"]["plan"]["hash"].as_str(),
        Some(first_hash.as_str()),
        "the rejected plan overwrote the identity of the plan still loaded: {probe}"
    );
}

#[test]
fn load_plan_accepts_valid_baseline_plan() {
    // Guards against the HEU-517 validator over-rejecting the known-good plan.
    let mut worker = common::spawn_worker();
    let resp = send_load_plan(&mut worker, TEST_PLAN_JSON);
    assert!(
        resp.contains(r#""ok":true"#),
        "baseline plan should load: {}",
        resp
    );
    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn load_plan_rejects_unsupported_version() {
    let mut worker = common::spawn_worker();
    // A valid future-version plan is not malformed, so it gets its own code.
    let plan = TEST_PLAN_JSON.replace(r#""version": 2"#, r#""version": 3"#);
    let resp = send_load_plan(&mut worker, &plan);
    assert!(
        resp.contains(r#""ok":false"#) && resp.contains("UNSUPPORTED_PLAN_VERSION"),
        "expected UNSUPPORTED_PLAN_VERSION, got: {}",
        resp
    );
    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// `TEST_PLAN_JSON` with the structure's `id` entry replaced by `entry`.
fn plan_with_id_entry(entry: &str) -> String {
    let plan = TEST_PLAN_JSON.replace(r#""id": "5a000000-0000-4000-8000-000000000001","#, entry);
    assert_ne!(
        plan, TEST_PLAN_JSON,
        "replacing the id entry left the plan unchanged"
    );
    plan
}

/// Loads `plan` in a new worker and returns the refusal's code and message.
fn load_plan_refusal(plan: &str) -> (String, String) {
    let mut worker = common::spawn_worker();
    let resp = send_load_plan(&mut worker, plan);
    drop(worker.stdin.take());
    worker.wait().unwrap();
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert_eq!(parsed["ok"], false, "response: {resp}");
    let text = |key: &str| parsed["error"][key].as_str().unwrap().to_string();
    (text("code"), text("message"))
}

#[test]
fn load_plan_names_the_structure_that_has_no_id() {
    for entry in ["", r#""id": null,"#] {
        let (code, message) = load_plan_refusal(&plan_with_id_entry(entry));
        assert_eq!(code, "INVALID_PLAN");
        assert_eq!(
            message,
            "plan failed validation: structure \"Test\" has no `id`. If an earlier version of \
             this plan has this structure, copy its `id`. If the structure is new, give it a new \
             UUID."
        );
    }
}

#[test]
fn load_plan_gives_the_position_of_a_structure_with_no_id_and_no_name() {
    let mut plan: serde_json::Value = serde_json::from_str(STREAMLINE_TEST_PLAN_JSON).unwrap();
    let config = plan["structures"][1]["config"].as_object_mut().unwrap();
    config.remove("id");
    config.remove("name");
    let (code, message) = load_plan_refusal(&plan.to_string());
    assert_eq!(code, "INVALID_PLAN");
    assert!(
        message.starts_with("plan failed validation: structures[1] has no `id`. "),
        "message: {message}"
    );
}

#[test]
fn load_plan_quotes_an_id_that_is_not_a_canonical_uuid() {
    for id in [
        r#""5A000000-0000-4000-8000-00000000000B""#,
        r#""5a00000000004000800000000000000b""#,
        r#""{5a000000-0000-4000-8000-00000000000b}""#,
        r#""urn:uuid:5a000000-0000-4000-8000-00000000000b""#,
        r#""00000000-0000-0000-0000-000000000000""#,
        r#""""#,
        "7",
    ] {
        let (code, message) = load_plan_refusal(&plan_with_id_entry(&format!(r#""id": {id},"#)));
        assert_eq!(code, "INVALID_PLAN");
        assert_eq!(
            message,
            format!(
                "plan failed validation: structure \"Test\" has `id` {id}; it takes a lowercase \
                 hyphenated UUID that is not all zeros"
            )
        );
    }
}

#[test]
fn load_plan_shows_an_invisible_character_in_an_id() {
    let (code, message) = load_plan_refusal(&plan_with_id_entry(
        "\"id\": \"5a000000-0000-4000-8000-000000000001\u{200b}\",",
    ));
    assert_eq!(code, "INVALID_PLAN");
    assert!(
        message.contains(r#"has `id` "5a000000-0000-4000-8000-000000000001\u{200b}"; it takes"#),
        "message: {message}"
    );
}

/// `STREAMLINE_TEST_PLAN_JSON` as a value, with the `id` of each structure
/// removed.
fn two_structures_without_ids() -> serde_json::Value {
    let mut plan: serde_json::Value = serde_json::from_str(STREAMLINE_TEST_PLAN_JSON).unwrap();
    for structure in plan["structures"].as_array_mut().unwrap() {
        structure["config"].as_object_mut().unwrap().remove("id");
    }
    plan
}

#[test]
fn load_plan_names_the_first_of_two_structures_with_no_id() {
    let (_, message) = load_plan_refusal(&two_structures_without_ids().to_string());
    assert!(
        message.starts_with("plan failed validation: structure \"TestStreamline\" has no `id`. "),
        "message: {message}"
    );
}

#[test]
fn load_plan_gives_the_position_of_a_structure_whose_name_is_empty() {
    let mut plan = two_structures_without_ids();
    plan["structures"][0]["config"]["name"] = "".into();
    let (_, message) = load_plan_refusal(&plan.to_string());
    assert!(
        message.starts_with("plan failed validation: structures[0] has no `id`. "),
        "message: {message}"
    );
}

#[test]
fn load_plan_names_a_structure_with_no_id_before_another_fault() {
    let mut plan = two_structures_without_ids();
    assert!(plan.as_object_mut().unwrap().remove("period").is_some());
    let (_, message) = load_plan_refusal(&plan.to_string());
    assert!(
        message.contains("structure \"TestStreamline\" has no `id`"),
        "message: {message}"
    );
}

#[test]
fn load_plan_still_refuses_a_missing_id_beside_a_structure_it_cannot_read() {
    let mut plan = two_structures_without_ids();
    plan["structures"][1]
        .as_object_mut()
        .unwrap()
        .remove("config");
    let (code, message) = load_plan_refusal(&plan.to_string());
    assert_eq!(code, "INVALID_PLAN");
    assert!(
        message.contains("structures[0]") && message.contains("missing field `id`"),
        "message: {message}"
    );
}

#[test]
fn load_plan_says_it_takes_a_plan_when_given_something_else() {
    for params in ["null", "[]"] {
        let (code, message) = load_plan_refusal(params);
        assert_eq!(code, "INVALID_PLAN");
        assert!(
            message.contains("expected a compensation plan"),
            "message: {message}"
        );
    }
}

#[test]
fn load_plan_refuses_a_structure_that_holds_the_id_key_twice() {
    let (code, message) = load_plan_refusal(&plan_with_id_entry(
        r#""id": "5a000000-0000-4000-8000-000000000001", "id": "5a000000-0000-4000-8000-000000000002","#,
    ));
    assert_eq!(code, "INVALID_PLAN");
    assert!(
        message.contains("duplicate field `id`"),
        "message: {message}"
    );
}

#[test]
fn load_plan_refuses_two_structures_with_one_id() {
    let plan = STREAMLINE_TEST_PLAN_JSON.replace(
        "5a000000-0000-4000-8000-000000000002",
        "5a000000-0000-4000-8000-000000000001",
    );
    let (code, message) = load_plan_refusal(&plan);
    assert_eq!(code, "INVALID_PLAN");
    assert_eq!(
        message,
        "plan failed validation: structures: 'TestStreamline' and 'TestUnilevel' have the same \
         id, 5a000000-0000-4000-8000-000000000001"
    );
}

#[test]
fn load_plan_reports_the_version_of_a_later_plan_that_has_no_id() {
    let plan = plan_with_id_entry("").replace(r#""version": 2"#, r#""version": 3"#);
    let (code, message) = load_plan_refusal(&plan);
    assert_eq!(code, "UNSUPPORTED_PLAN_VERSION");
    assert!(message.contains("version 3"), "message: {message}");
}

#[test]
fn load_plan_reports_an_unreadable_version_before_a_missing_id() {
    for (version, problem) in [
        ("", "missing field `version`"),
        (r#""version": "3","#, "version: invalid type: string \"3\""),
        (
            r#""version": 3.0,"#,
            "version: invalid type: floating point `3.0`",
        ),
    ] {
        let without_id = plan_with_id_entry("");
        let plan = without_id.replace(r#""version": 2,"#, version);
        assert_ne!(
            plan, without_id,
            "replacing the version entry left the plan unchanged"
        );
        let (code, message) = load_plan_refusal(&plan);
        assert_eq!(code, "INVALID_PLAN");
        assert!(
            message.starts_with(&format!("failed to deserialize plan: {problem}")),
            "message: {message}"
        );
    }
}

#[test]
fn load_plan_refuses_a_currency_missing_from_the_minor_unit_table() {
    let mut worker = common::spawn_worker();
    let plan = TEST_PLAN_JSON.replace(r#""base_currency": "USD""#, r#""base_currency": "ZZZ""#);
    let resp = send_load_plan(&mut worker, &plan);
    assert!(
        resp.contains(r#""ok":false"#) && resp.contains("INVALID_PLAN") && resp.contains("ZZZ"),
        "expected INVALID_PLAN naming ZZZ, got: {}",
        resp
    );
    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn load_plan_refuses_a_minimum_payout_with_a_half_cent_and_names_the_field() {
    let mut worker = common::spawn_worker();
    let plan = TEST_PLAN_JSON.replace(r#""minimum_amount": 50.0"#, r#""minimum_amount": 50.005"#);
    let resp = send_load_plan(&mut worker, &plan);
    assert!(
        resp.contains("INVALID_PLAN") && resp.contains("payout: minimum_amount 50.005"),
        "expected INVALID_PLAN naming payout: minimum_amount, got: {}",
        resp
    );
    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn load_plan_accepts_a_percentage_sponsor_and_position_amount_of_one_and_a_half_percent() {
    let mut worker = common::spawn_worker();
    let with_sponsor = TEST_PLAN_JSON.replace(
        r#""sponsor": null"#,
        r#""sponsor": {"amount": 0.015, "amount_type": "percentage", "qualifying_products": []}"#,
    );
    assert_ne!(
        with_sponsor, TEST_PLAN_JSON,
        "the sponsor replacement did not match"
    );
    let plan = with_sponsor.replace(
        r#""position": null"#,
        r#""position": {"amount": 0.015, "amount_type": "percentage", "sponsored_only": false}"#,
    );
    assert_ne!(plan, with_sponsor, "the position replacement did not match");
    let resp = send_load_plan(&mut worker, &plan);
    assert!(
        resp.contains(r#""ok":true"#),
        "expected the plan to load, got: {}",
        resp
    );
    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn load_plan_rejects_out_of_range_percent() {
    let mut worker = common::spawn_worker();
    // broad_commission_percent must be a fraction in [0, 1]; 1.5 is out of range.
    let plan = TEST_PLAN_JSON.replace(
        r#""broad_commission_percent": 0.40"#,
        r#""broad_commission_percent": 1.5"#,
    );
    let resp = send_load_plan(&mut worker, &plan);
    assert!(
        resp.contains(r#""ok":false"#) && resp.contains("INVALID_PLAN"),
        "expected INVALID_PLAN, got: {}",
        resp
    );
    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn a_calculate_response_carries_earnings_walks_and_plan() {
    // Task 11's shape check. Nothing else proves `walks` and `plan` reach the
    // wire at all: the other worker tests only reach through `result.earnings`,
    // so a handler that dropped the other two keys would pass every one of
    // them.
    let mut worker = common::spawn_worker();
    load_test_plan(&mut worker);
    build_three_node_chain(&mut worker);

    let snap =
        r#"{"rank":"member","personal_volume":100.0,"status":"active","has_order_in_period":true}"#;
    let params = format!(
        r#"{{"structure":"Test","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{{"{root}":{snap},"{child}":{snap},"{gc}":{snap}}},"volume":[{{"source_id":"{gc}","cv_amount":100.0}}]}}"#,
        root = ROOT,
        child = CHILD,
        gc = GRANDCHILD,
        snap = snap,
    );
    let request = format!(
        r#"{{"id":"shape-1","op":"calculate_unilevel","params":{}}}"#,
        params
    );
    let resp = common::send_receive(&mut worker, &request);
    let parsed: serde_json::Value = serde_json::from_str(&resp).expect(&resp);
    assert!(parsed["ok"].as_bool().unwrap(), "calculate failed: {resp}");

    let result = parsed["result"]
        .as_object()
        .unwrap_or_else(|| panic!("result must be an object, got: {resp}"));
    let mut keys: Vec<&str> = result.keys().map(String::as_str).collect();
    keys.sort_unstable();
    assert_eq!(
        keys,
        vec!["earnings", "plan", "walks"],
        "the v2 result is exactly these three keys: {resp}"
    );

    let walks = result["walks"].as_array().expect("walks is an array");
    assert_eq!(walks.len(), 1, "one volume source is one walk: {resp}");
    assert_eq!(walks[0]["kind"], "level");
    assert_eq!(walks[0]["stop"], "root_reached");
    assert!(
        walks[0].get("stopped_at").is_none(),
        "root_reached names no node: {resp}"
    );

    // Every earning points at a walk that is actually present.
    let indexes: Vec<u64> = walks.iter().map(|w| w["index"].as_u64().unwrap()).collect();
    for e in result["earnings"].as_array().unwrap() {
        let w = e["walk"]
            .as_u64()
            .expect("a level earning references a walk");
        assert!(indexes.contains(&w), "earning references walk {w}: {resp}");
    }

    let hash = result["plan"]["hash"]
        .as_str()
        .expect("plan carries a hash");
    let hex = hash.strip_prefix("sha256:").expect("sha256: prefix");
    assert_eq!(hex.len(), 64, "64 hex characters: {hash}");
    assert!(hex.chars().all(|c| matches!(c, '0'..='9' | 'a'..='f')));

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn calculate_unilevel_three_node_chain() {
    let mut worker = common::spawn_worker();

    // 1. Load plan
    load_test_plan(&mut worker);

    // 2. Build tree: root(001) -> mid(002) -> leaf(003)
    build_three_node_chain(&mut worker);

    // 3. Calculate commissions
    //    Volume source: leaf(003) generates 100 CV
    //    Expected walk: mid(002) at level 1, root(001) at level 2
    //    Rate: 0.05 at all levels, broad_pct: 0.40, multiplier: 1.0
    //    Dollar amount: 100 * 0.40 * 1.0 * 0.05 = 2.0 for each
    let snap =
        r#"{"rank":"member","personal_volume":100.0,"status":"active","has_order_in_period":true}"#;
    let params = format!(
        r#"{{"structure":"Test","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{{"{root}":{snap},"{child}":{snap},"{gc}":{snap}}},"volume":[{{"source_id":"{gc}","cv_amount":100.0}}]}}"#,
        root = ROOT,
        child = CHILD,
        gc = GRANDCHILD,
        snap = snap,
    );
    let request = format!(
        r#"{{"id":"calc-1","op":"calculate_unilevel","params":{}}}"#,
        params
    );
    let resp = common::send_receive(&mut worker, &request);

    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert!(
        parsed["ok"].as_bool().unwrap(),
        "calculate_unilevel failed: {}",
        resp
    );
    assert_eq!(parsed["id"], "calc-1");

    let earnings = parsed["result"]["earnings"].as_array().unwrap();
    assert_eq!(earnings.len(), 2, "expected 2 earnings, got: {}", resp);

    // Find mid(002) earning at level 1
    let mid_earning = earnings
        .iter()
        .find(|e| e["earner_id"].as_str().unwrap() == CHILD)
        .expect("mid should have earned");
    assert_eq!(mid_earning["level"].as_u64().unwrap(), 1);
    assert_eq!(mid_earning["source_id"].as_str().unwrap(), GRANDCHILD);
    let mid_dollar = number_text(&mid_earning["dollar_amount"]);
    assert_eq!(mid_dollar, "2", "mid dollar_amount");

    // Find root(001) earning at level 2
    let root_earning = earnings
        .iter()
        .find(|e| e["earner_id"].as_str().unwrap() == ROOT)
        .expect("root should have earned");
    assert_eq!(root_earning["level"].as_u64().unwrap(), 2);
    assert_eq!(root_earning["source_id"].as_str().unwrap(), GRANDCHILD);
    let root_dollar = number_text(&root_earning["dollar_amount"]);
    assert_eq!(root_dollar, "2", "root dollar_amount");

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn calculate_unilevel_rounds_a_half_cent_earning_up_to_a_cent() {
    let mut worker = common::spawn_worker();
    load_test_plan(&mut worker);
    build_three_node_chain(&mut worker);
    let snap =
        r#"{"rank":"member","personal_volume":100.0,"status":"active","has_order_in_period":true}"#;
    let params = format!(
        r#"{{"structure":"Test","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{{"{root}":{snap},"{child}":{snap},"{gc}":{snap}}},"volume":[{{"source_id":"{gc}","cv_amount":0.25}}]}}"#,
        root = ROOT,
        child = CHILD,
        gc = GRANDCHILD,
        snap = snap,
    );
    let request = format!(
        r#"{{"id":"round-1","op":"calculate_unilevel","params":{}}}"#,
        params
    );
    let resp = common::send_receive(&mut worker, &request);
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert!(
        parsed["ok"].as_bool().unwrap(),
        "calculate_unilevel failed: {}",
        resp
    );
    let earnings = parsed["result"]["earnings"].as_array().unwrap();
    assert_eq!(earnings.len(), 2, "{resp}");
    for earning in earnings {
        assert_eq!(number_text(&earning["dollar_amount"]), "0.01", "{resp}");
        assert_eq!(number_text(&earning["cv_amount"]), "0.25", "{resp}");
    }
    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn calculate_unilevel_without_plan_returns_no_plan() {
    let mut worker = common::spawn_worker();

    // Build a tree but don't load a plan
    build_three_node_chain(&mut worker);

    let params = r#"{"structure":"Test","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{},"volume":[]}"#;
    let request = format!(
        r#"{{"id":"calc-err","op":"calculate_unilevel","params":{}}}"#,
        params
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(resp.contains(r#""ok":false"#));
    assert!(resp.contains("NO_PLAN"), "expected NO_PLAN, got: {}", resp);

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn calculate_unilevel_without_tree_returns_structure_not_found() {
    let mut worker = common::spawn_worker();

    // Load a plan but don't build a tree
    load_test_plan(&mut worker);

    let params = r#"{"structure":"Test","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{},"volume":[]}"#;
    let request = format!(
        r#"{{"id":"calc-err","op":"calculate_unilevel","params":{}}}"#,
        params
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(resp.contains(r#""ok":false"#));
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert_eq!(parsed["error"]["code"], "STRUCTURE_NOT_FOUND", "{resp}");

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn calculate_unilevel_with_only_another_tree_held_returns_structure_not_found() {
    let mut worker = common::spawn_worker();

    load_test_plan(&mut worker);
    build_three_node_chain(&mut worker);

    let params = r#"{"structure":"Nonexistent","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{},"volume":[]}"#;
    let request = format!(
        r#"{{"id":"calc-err","op":"calculate_unilevel","params":{}}}"#,
        params
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(resp.contains(r#""ok":false"#));
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert_eq!(parsed["error"]["code"], "STRUCTURE_NOT_FOUND", "{resp}");

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn calculate_unilevel_invalid_params_returns_error() {
    let mut worker = common::spawn_worker();

    load_test_plan(&mut worker);
    build_three_node_chain(&mut worker);

    let request = r#"{"id":"calc-err","op":"calculate_unilevel","params":{"bad":"data"}}"#;
    let resp = common::send_receive(&mut worker, request);
    assert!(resp.contains(r#""ok":false"#));
    assert!(
        resp.contains("INVALID_PARAMS"),
        "expected INVALID_PARAMS, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// Verifies the worker process survives malformed JSON and continues
/// processing subsequent valid requests.
#[test]
fn malformed_json_does_not_crash_worker() {
    let mut child = common::spawn_worker();
    let resp = common::send_receive(&mut child, "not json at all");
    assert!(resp.contains(r#""ok":false"#));
    assert!(resp.contains("INVALID_REQUEST"));
    // Worker should still be alive -- send a follow-up ping
    let resp2 = common::send_receive(&mut child, r#"{"id":"2","op":"ping"}"#);
    assert!(resp2.contains(r#""ok":true"#));
    assert!(resp2.contains(r#""protocol_version""#));
    drop(child.stdin.take());
    child.wait().unwrap();
}

#[test]
fn calculate_unilevel_empty_volume_returns_empty_earnings() {
    let mut worker = common::spawn_worker();

    load_test_plan(&mut worker);
    build_three_node_chain(&mut worker);

    let params = format!(
        r#"{{"structure":"Test","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{},"volume":[]}}"#,
        snapshots_json("member", &[ROOT, CHILD, GRANDCHILD])
    );
    let request = format!(
        r#"{{"id":"calc-empty","op":"calculate_unilevel","params":{}}}"#,
        params
    );
    let resp = common::send_receive(&mut worker, &request);

    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert!(parsed["ok"].as_bool().unwrap());
    let earnings = parsed["result"]["earnings"].as_array().unwrap();
    assert!(
        earnings.is_empty(),
        "expected empty earnings, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// A nil Go collection marshals to `null`, not `{}` or `[]`, and a null
/// `volume` must read as empty rather than being rejected.
///
/// The Go twin is `TestEngineClient_CalculateUnilevel_NilCollections`.
#[test]
fn calculate_unilevel_accepts_a_null_volume() {
    let mut worker = common::spawn_worker();
    load_test_plan(&mut worker);
    build_three_node_chain(&mut worker);

    let request = format!(
        r#"{{"id":"u-null","op":"calculate_unilevel","params":{{"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{},"volume":null}}}}"#,
        TREE_NAME,
        snapshots_json("member", &[ROOT, CHILD, GRANDCHILD])
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(
        resp.contains(r#""ok":true"#),
        "a null volume must read as empty, got: {}",
        resp
    );
    assert!(
        resp.contains(r#""earnings":[]"#),
        "no volume means no earnings, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// Omitting `snapshots` stays an error. A null map reads as empty. An absent
/// field does not.
#[test]
fn calculate_unilevel_still_requires_snapshots() {
    let mut worker = common::spawn_worker();
    load_test_plan(&mut worker);
    build_three_node_chain(&mut worker);

    let request = format!(
        r#"{{"id":"u-nosnap","op":"calculate_unilevel","params":{{"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000001","volume":[]}}}}"#,
        TREE_NAME
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(
        resp.contains(r#""ok":false"#) && resp.contains("INVALID_PARAMS"),
        "a missing snapshots must still fail, got: {}",
        resp
    );
    assert!(
        resp.contains("missing field") && resp.contains("snapshots"),
        "the error should be a missing-field error naming snapshots, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// A null snapshot map reads as empty, and a populated tree then refuses it.
#[test]
fn calculate_unilevel_refuses_null_snapshots_for_a_populated_tree() {
    let mut worker = common::spawn_worker();
    load_test_plan(&mut worker);
    build_three_node_chain(&mut worker);

    let request = format!(
        r#"{{"id":"u-null-snap","op":"calculate_unilevel","params":{{"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":null,"volume":[]}}}}"#,
        TREE_NAME
    );
    let resp = common::send_receive(&mut worker, &request);
    assert_refuses_missing_snapshot(&resp, ROOT);

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// Omitting `volume` stays an error. The mirror of
/// `calculate_unilevel_still_requires_snapshots` — one guard per required
/// field, so adding `default` to either one fails loudly.
#[test]
fn calculate_unilevel_still_requires_volume() {
    let mut worker = common::spawn_worker();
    load_test_plan(&mut worker);
    build_three_node_chain(&mut worker);

    let request = format!(
        r#"{{"id":"u-novol","op":"calculate_unilevel","params":{{"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{{}}}}}}"#,
        TREE_NAME
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(
        resp.contains(r#""ok":false"#) && resp.contains("INVALID_PARAMS"),
        "a missing volume must still fail, got: {}",
        resp
    );
    assert!(
        resp.contains("missing field") && resp.contains("volume"),
        "the error should be a missing-field error naming volume, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

// --- Generation integration tests ---
//
// `calculate_generation` had no integration coverage before HEU-626. It
// appeared only as a name in the dispatch-completeness gate.

/// Pulled in with `include_str!` rather than pasted as a second copy of a large
/// plan literal. HEU-604 tracks the near-identical plan copies already spread
/// across Go, Rust, and fixtures — don't add another.
///
/// **This file is generated.** `internal/config/genfixtures_test.go` writes it
/// from `internal/config/testdata/valid/generation-plan.yaml` through the real
/// Go pipeline. Edit the YAML, not the JSON.
///
/// The fixture belongs to the integer-width contract (UC-NET-011), where
/// deserializability is the requirement, not validity. It happens to load clean
/// through `load_plan`, and that is a property of this file rather than of the
/// directory, so don't reach for a sibling without checking it loads.
const GENERATION_TEST_PLAN_JSON: &str =
    include_str!("../../testdata/config_contract/fixtures/generation.json");

const GEN_STRUCTURE: &str = "GenTree";

/// Loads `GENERATION_TEST_PLAN_JSON` and asserts it took.
fn load_generation_test_plan(worker: &mut std::process::Child) {
    let resp = send_load_plan(worker, GENERATION_TEST_PLAN_JSON);
    assert!(
        resp.contains(r#""ok":true"#),
        "generation plan should load, got: {}",
        resp
    );
}

/// A generation structure with level commissions on and no level config is
/// refused at load.
#[test]
fn load_plan_refuses_level_commissions_enabled_with_no_level_commission() {
    let mut worker = common::spawn_worker();
    let mut plan: serde_json::Value = serde_json::from_str(GENERATION_TEST_PLAN_JSON)
        .expect("generation fixture should be valid JSON");
    let structure = plan["structures"]
        .as_array_mut()
        .expect("fixture should carry a structures array")
        .iter_mut()
        .find(|s| s["type"] == "generation")
        .expect("fixture should carry a generation structure");
    structure["config"]["level_commissions_enabled"] = serde_json::json!(true);
    structure["config"]["level_commission"] = serde_json::Value::Null;

    let resp = send_load_plan(&mut worker, &plan.to_string());
    assert!(
        resp.contains(r#""ok":false"#)
            && resp.contains("INVALID_PLAN")
            && resp.contains(
                "level_commissions_enabled is true and level_commission is null or absent"
            ),
        "expected INVALID_PLAN naming the generation level config, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// A nil Go collection marshals to `null`, not `{}` or `[]`, and a null
/// `volume` must read as empty rather than being rejected.
///
/// The Go twin is `TestEngineClient_CalculateGeneration_NilCollections`.
#[test]
fn calculate_generation_accepts_a_null_volume() {
    let mut worker = common::spawn_worker();
    load_generation_test_plan(&mut worker);
    create_tree(&mut worker, GEN_STRUCTURE);
    // Populate the tree so the empty result is caused by the null volume
    // rather than by there being nobody to pay.
    seed(&mut worker, GEN_STRUCTURE, &[root_step(ROOT, 100)]);

    let request = format!(
        r#"{{"id":"g-null","op":"calculate_generation","params":{{"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{},"volume":null}}}}"#,
        GEN_STRUCTURE,
        snapshots_json("Associate", &[ROOT])
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(
        resp.contains(r#""ok":true"#),
        "a null volume must read as empty, got: {}",
        resp
    );
    assert!(
        resp.contains(r#""earnings":[]"#),
        "no volume means no earnings, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// Empty snapshots plus real volume is a caller bug, and it must be loud. The
/// worker reports it as `CALCULATION_ERROR` naming the source.
#[test]
fn calculate_generation_rejects_volume_with_no_snapshot() {
    let mut worker = common::spawn_worker();
    load_generation_test_plan(&mut worker);
    create_tree(&mut worker, GEN_STRUCTURE);

    // The source must be in the tree, or SourceNotInTree fires first and this
    // would pass without exercising the snapshot guard at all.
    seed(&mut worker, GEN_STRUCTURE, &[root_step(ROOT, 100)]);

    let request = format!(
        r#"{{"id":"g-nosnap-vol","op":"calculate_generation","params":{{"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{{}},"volume":[{{"source_id":"{}","cv_amount":100.0}}]}}}}"#,
        GEN_STRUCTURE, ROOT
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(
        resp.contains(r#""ok":false"#) && resp.contains("CALCULATION_ERROR"),
        "volume naming a source with no snapshot must fail, got: {}",
        resp
    );
    assert!(
        resp.contains(ROOT),
        "the error should name the source that is missing, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// Omitting `snapshots` stays an error. A null map reads as empty. An absent
/// field does not.
#[test]
fn calculate_generation_still_requires_snapshots() {
    let mut worker = common::spawn_worker();
    load_generation_test_plan(&mut worker);
    create_tree(&mut worker, GEN_STRUCTURE);

    let request = format!(
        r#"{{"id":"g-nosnap","op":"calculate_generation","params":{{"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000001","volume":[]}}}}"#,
        GEN_STRUCTURE
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(
        resp.contains(r#""ok":false"#) && resp.contains("INVALID_PARAMS"),
        "a missing snapshots must still fail, got: {}",
        resp
    );
    assert!(
        resp.contains("missing field") && resp.contains("snapshots"),
        "the error should be a missing-field error naming snapshots, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// A null snapshot map reads as empty, and a populated tree then refuses it.
#[test]
fn calculate_generation_refuses_null_snapshots_for_a_populated_tree() {
    let mut worker = common::spawn_worker();
    load_generation_test_plan(&mut worker);
    create_tree(&mut worker, GEN_STRUCTURE);
    seed(&mut worker, GEN_STRUCTURE, &[root_step(ROOT, 100)]);

    let request = format!(
        r#"{{"id":"g-null-snap","op":"calculate_generation","params":{{"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":null,"volume":[]}}}}"#,
        GEN_STRUCTURE
    );
    let resp = common::send_receive(&mut worker, &request);
    assert_refuses_missing_snapshot(&resp, ROOT);

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// Omitting `volume` stays an error. The mirror of
/// `calculate_generation_still_requires_snapshots` — one guard per required
/// field, so adding `default` to either one fails loudly.
#[test]
fn calculate_generation_still_requires_volume() {
    let mut worker = common::spawn_worker();
    load_generation_test_plan(&mut worker);
    create_tree(&mut worker, GEN_STRUCTURE);

    let request = format!(
        r#"{{"id":"g-novol","op":"calculate_generation","params":{{"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{{}}}}}}"#,
        GEN_STRUCTURE
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(
        resp.contains(r#""ok":false"#) && resp.contains("INVALID_PARAMS"),
        "a missing volume must still fail, got: {}",
        resp
    );
    assert!(
        resp.contains("missing field") && resp.contains("volume"),
        "the error should be a missing-field error naming volume, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

// --- Binary tree integration tests ---
//
// These tests exercise binary tree operations through the NDJSON protocol
// to verify the worker dispatches correctly to BinaryTree.

const BINARY_TREE: &str = "BinaryTest";
const NODE_A: &str = "00000000-0000-0000-0000-00000000000a";
const NODE_B: &str = "00000000-0000-0000-0000-00000000000b";
const NODE_C: &str = "00000000-0000-0000-0000-00000000000c";

/// Creates a named binary tree on the worker.
fn create_binary_tree(child: &mut std::process::Child, name: &str) {
    let resp = common::send_receive(
        child,
        &format!(
            r#"{{"id":"setup-bin","op":"create_tree","params":{{"structure":"{}","tree_type":"binary"}}}}"#,
            name
        ),
    );
    assert!(
        resp.contains(r#""ok":true"#),
        "create_tree (binary) failed: {}",
        resp
    );
}

#[test]
fn binary_get_position_returns_slot_positions() {
    let mut worker = common::spawn_worker();
    create_binary_tree(&mut worker, BINARY_TREE);

    // Build: root(A) -> left(B) at 0, right(C) at 1
    seed(
        &mut worker,
        BINARY_TREE,
        &[
            root_step(NODE_A, 100),
            slot_step(NODE_B, NODE_A, NODE_A, 0, 200),
            slot_step(NODE_C, NODE_A, NODE_A, 1, 300),
        ],
    );

    // Check left child position
    let resp = common::send_receive(
        &mut worker,
        &format!(
            r#"{{"id":"b-pos-left","op":"get_position","params":{{"structure":"{}","user_id":"{}"}}}}"#,
            BINARY_TREE, NODE_B
        ),
    );
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert!(
        parsed["ok"].as_bool().unwrap(),
        "get_position failed: {}",
        resp
    );
    assert_eq!(parsed["result"]["position"].as_u64().unwrap(), 0);
    assert_eq!(parsed["result"]["parent_user_id"].as_str().unwrap(), NODE_A);

    // Check right child position
    let resp = common::send_receive(
        &mut worker,
        &format!(
            r#"{{"id":"b-pos-right","op":"get_position","params":{{"structure":"{}","user_id":"{}"}}}}"#,
            BINARY_TREE, NODE_C
        ),
    );
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert!(
        parsed["ok"].as_bool().unwrap(),
        "get_position failed: {}",
        resp
    );
    assert_eq!(parsed["result"]["position"].as_u64().unwrap(), 1);
    assert_eq!(parsed["result"]["parent_user_id"].as_str().unwrap(), NODE_A);

    // Check root's downline_counts includes both slots
    let resp = common::send_receive(
        &mut worker,
        &format!(
            r#"{{"id":"b-pos-root","op":"get_position","params":{{"structure":"{}","user_id":"{}"}}}}"#,
            BINARY_TREE, NODE_A
        ),
    );
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert!(parsed["ok"].as_bool().unwrap());
    let dc = &parsed["result"]["downline_counts"];
    assert_eq!(
        dc["0"].as_u64().unwrap(),
        0,
        "left child has no subtree descendants"
    );
    assert_eq!(
        dc["1"].as_u64().unwrap(),
        0,
        "right child has no subtree descendants"
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

// --- Sponsor query integration tests ---
//
// These tests verify sponsor queries through the NDJSON protocol.
// A 3-node unilevel tree is built where the grandchild's sponsor differs
// from its parent to distinguish sponsor from placement lineage.

const SPONSOR_TREE: &str = "SponsorTest";
const S_ROOT: &str = "00000000-0000-0000-0000-000000000001";
const S_CHILD: &str = "00000000-0000-0000-0000-000000000002";
const S_GRANDCHILD: &str = "00000000-0000-0000-0000-000000000003";

/// Builds a 3-node chain where the grandchild's sponsor is root (not child).
/// Placement: root -> child -> grandchild
/// Sponsorship: root sponsors child, root sponsors grandchild
fn build_sponsor_test_tree(worker: &mut std::process::Child) {
    create_tree(worker, SPONSOR_TREE);
    seed(
        worker,
        SPONSOR_TREE,
        &[
            root_step(S_ROOT, 100),
            child_step(S_CHILD, S_ROOT, S_ROOT, 200),
            child_step(S_GRANDCHILD, S_CHILD, S_ROOT, 300),
        ],
    );
}

#[test]
fn get_sponsor_returns_sponsor_node() {
    let mut worker = common::spawn_worker();
    build_sponsor_test_tree(&mut worker);

    // Grandchild's sponsor is root, not child (parent).
    let resp = common::send_receive(
        &mut worker,
        &format!(
            r#"{{"id":"sp1","op":"get_sponsor","params":{{"structure":"{}","user_id":"{}"}}}}"#,
            SPONSOR_TREE, S_GRANDCHILD
        ),
    );
    assert!(
        resp.contains(r#""ok":true"#),
        "get_sponsor failed: {}",
        resp
    );

    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert_eq!(
        parsed["result"]["user_id"].as_str().unwrap(),
        S_ROOT,
        "sponsor of grandchild should be root, not child"
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn get_sponsor_upline_returns_chain() {
    let mut worker = common::spawn_worker();
    build_sponsor_test_tree(&mut worker);

    // Grandchild's sponsor upline: root only (root sponsors grandchild directly).
    let resp = common::send_receive(
        &mut worker,
        &format!(
            r#"{{"id":"sp2","op":"get_sponsor_upline","params":{{"structure":"{}","user_id":"{}","depth":0}}}}"#,
            SPONSOR_TREE, S_GRANDCHILD
        ),
    );
    assert!(
        resp.contains(r#""ok":true"#),
        "get_sponsor_upline failed: {}",
        resp
    );

    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    let result = parsed["result"].as_array().unwrap();
    // Sponsor chain: grandchild -> root (root is grandchild's sponsor).
    // Root has no sponsor, so chain length is 1.
    assert_eq!(result.len(), 1, "sponsor upline should have 1 node");
    assert_eq!(result[0]["user_id"].as_str().unwrap(), S_ROOT);

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn get_sponsored_returns_recruits() {
    let mut worker = common::spawn_worker();
    build_sponsor_test_tree(&mut worker);

    // Root sponsored both child and grandchild.
    let resp = common::send_receive(
        &mut worker,
        &format!(
            r#"{{"id":"sp3","op":"get_sponsored","params":{{"structure":"{}","user_id":"{}"}}}}"#,
            SPONSOR_TREE, S_ROOT
        ),
    );
    assert!(
        resp.contains(r#""ok":true"#),
        "get_sponsored failed: {}",
        resp
    );

    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    let result = parsed["result"].as_array().unwrap();
    assert_eq!(result.len(), 2, "root should have sponsored 2 people");

    // Verify both child and grandchild are in the results.
    let ids: Vec<&str> = result
        .iter()
        .map(|n| n["user_id"].as_str().unwrap())
        .collect();
    assert!(ids.contains(&S_CHILD), "child should be in sponsored list");
    assert!(
        ids.contains(&S_GRANDCHILD),
        "grandchild should be in sponsored list"
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

// --- create_tree overwrite guard test ---

#[test]
fn create_tree_duplicate_returns_error() {
    let mut worker = common::spawn_worker();

    // First create succeeds.
    create_tree(&mut worker, "DupTest");

    // Second create with the same name should fail.
    let resp = common::send_receive(
        &mut worker,
        r#"{"id":"dup","op":"create_tree","params":{"structure":"DupTest","tree_type":"unilevel"}}"#,
    );
    assert!(resp.contains(r#""ok":false"#));
    assert!(
        resp.contains("TREE_EXISTS"),
        "expected TREE_EXISTS, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn create_tree_matrix_spillover_refusals_name_the_condition() {
    let mut worker = common::spawn_worker();
    let cases = [
        (
            3,
            "depth_first",
            "UNSUPPORTED_SPILLOVER",
            "spillover direction not supported",
        ),
        (3, "foo", "INVALID_PARAMS", "unsupported spillover: foo"),
        (
            1,
            "depth_first",
            "INVALID_WIDTH",
            "invalid matrix width 1: must be at least 2",
        ),
    ];
    for (i, (width, spillover, code, message)) in cases.iter().enumerate() {
        let resp = common::send_receive(
            &mut worker,
            &format!(
                r#"{{"id":"sp-{i}","op":"create_tree","params":{{"structure":"sp-{i}","tree_type":"matrix","width":{width},"spillover":"{spillover}"}}}}"#
            ),
        );
        let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
        assert_eq!(
            parsed["error"]["code"], *code,
            "width {width}, spillover {spillover}: {resp}"
        );
        assert_eq!(
            parsed["error"]["message"], *message,
            "width {width}, spillover {spillover}: {resp}"
        );
    }

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

// --- Binary pairing commission integration tests ---

/// A minimal compensation plan JSON with a single binary structure.
///
/// - One rank: "associate" with min PV 0, everyone eligible
/// - Pairing config: 10%, WeakerLeg, FullFlush
/// - No carry-forward cap
const BINARY_PLAN_JSON: &str = r#"{
    "name": "Binary Test Plan",
    "version": 2,
    "structures": [
        {
            "type": "binary",
            "config": {
                "id": "5a000000-0000-4000-8000-000000000001",
                "name": "BinaryCalc",
                "binary_commission": {
                    "volume_to_dollar_multiplier": null,
                    "mode": {
                        "pairing": {
                            "percent": 0.10,
                            "calculation": "weaker_leg",
                            "cap_per_period": null,
                            "volume_after_payout": "full_flush",
                            "carry_forward_cap": null
                        }
                    }
                }
            }
        }
    ],
    "period": {
        "length": "month",
        "start_date": "2026-03-01",
        "payout_lag_days": 14
    },
    "volume": {
        "inhibit_signup_volume": false,
        "base_currency": "USD",
        "volume_to_dollar_multiplier": 1.0,
        "deduct_qualifying_volume": false
    },
    "ranks": [
        {
            "name": "associate",
            "ordinal": 1,
            "qualification": {
                "structures": [],
                "required_products": []
            },
            "qualified_structures": ["BinaryCalc"],
            "demotion_policy": "promotion_only"
        }
    ],
    "rank_tracking": { "track_achieved_rank": false },
    "rank_features": { "constraints_enabled": false, "overrides_enabled": false },
    "commission_eligibility": {
        "min_personal_volume": 0.0,
        "require_order_in_period": false,
        "eligible_statuses": [],
        "active_leg_tiers": []
    },
    "bonuses": {
        "matching": null,
        "sponsor": null,
        "fast_start": null,
        "rank_advancement": null,
        "leadership_development": null,
        "infinity": null,
        "lifestyle": null,
        "pool": null,
        "matrix_completion": null,
        "position": null,
        "board_cycling": null
    },
    "payout": {
        "base_currency": "USD",
        "minimum_amount": 50.0,
        "split_payouts_enabled": true,
        "methods": [
            { "type": "bank_transfer", "fee": 2.50 }
        ]
    },
    "caps": {
        "per_distributor_per_period": null,
        "company_payout_cap_percent": 0.42,
        "cap_enforcement": "pro_rata",
        "clawback_on_refund": false
    },
    "placement": {
        "donated_placement": null,
        "holding_tank": null,
        "binary_placement": null
    }
}"#;

/// Loads the binary test plan into the worker. Asserts success.
fn load_binary_test_plan(worker: &mut std::process::Child) {
    let minified: String = BINARY_PLAN_JSON
        .lines()
        .map(|l| l.trim())
        .collect::<Vec<_>>()
        .join("");
    let request = format!(
        r#"{{"id":"load-bin-plan","op":"load_plan","params":{}}}"#,
        minified
    );
    let resp = common::send_receive(worker, &request);
    assert!(
        resp.contains(r#""ok":true"#),
        "load_plan (binary) failed: {}",
        resp
    );
}

/// Builds a 3-node binary tree for commission tests:
/// root(A) -> left(B) at position 0, right(C) at position 1.
fn build_binary_calc_tree(worker: &mut std::process::Child) {
    let tree_name = "BinaryCalc";
    create_binary_tree(worker, tree_name);

    seed(
        worker,
        tree_name,
        &[
            root_step(NODE_A, 100),
            slot_step(NODE_B, NODE_A, NODE_A, 0, 200),
            slot_step(NODE_C, NODE_A, NODE_A, 1, 300),
        ],
    );
}

/// Sends `calculate_binary_pairing` on the BinaryCalc tree with `volume` and
/// `carry_forward` spliced into the params as JSON text.
fn binary_pairing_with(
    worker: &mut std::process::Child,
    volume: &str,
    carry_forward: &str,
) -> String {
    let snap = r#"{"rank":"associate","personal_volume":150.0,"status":"active","has_order_in_period":true}"#;
    let request = format!(
        r#"{{"id":"bp-n8","op":"calculate_binary_pairing","params":{{"structure":"BinaryCalc","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{{"{a}":{snap},"{b}":{snap},"{c}":{snap}}},"volume":{volume},"carry_forward":{carry_forward}}}}}"#,
        a = NODE_A,
        b = NODE_B,
        c = NODE_C,
    );
    common::send_receive(worker, &request)
}

#[test]
fn an_overflowing_sum_is_a_calculation_error_naming_the_operation() {
    let mut worker = common::spawn_worker();
    load_binary_test_plan(&mut worker);
    build_binary_calc_tree(&mut worker);
    let resp = binary_pairing_with(
        &mut worker,
        &format!(r#"[{{"source_id":"{NODE_B}","cv_amount":1}}]"#),
        &format!(r#"{{"{NODE_A}":{{"left":79228162514264337593543950335,"right":0}}}}"#),
    );
    assert!(resp.contains("CALCULATION_ERROR"), "{resp}");
    assert!(resp.contains(r#""message":"cannot add"#), "{resp}");
    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn an_inexact_product_is_a_precision_error_through_the_worker() {
    let mut worker = common::spawn_worker();
    load_binary_test_plan(&mut worker);
    build_binary_calc_tree(&mut worker);
    let resp = binary_pairing_with(
        &mut worker,
        &format!(r#"[{{"source_id":"{NODE_C}","cv_amount":1}}]"#),
        &format!(r#"{{"{NODE_A}":{{"left":0.0000000000000000000000000001,"right":0}}}}"#),
    );
    assert!(resp.contains("CALCULATION_ERROR"), "{resp}");
    assert!(resp.contains(r#""message":"cannot multiply"#), "{resp}");
    assert!(resp.contains("more than 28 decimal places"), "{resp}");
    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn carry_forward_round_trips_exactly_into_the_next_period() {
    let mut worker = common::spawn_worker();
    let plan = BINARY_PLAN_JSON.replace(
        r#""volume_after_payout": "full_flush","#,
        r#""volume_after_payout": "carry_forward","#,
    );
    assert_ne!(
        plan, BINARY_PLAN_JSON,
        "the volume_after_payout replacement did not match"
    );
    let resp = send_load_plan(&mut worker, &plan);
    assert!(resp.contains(r#""ok":true"#), "load_plan failed: {resp}");
    build_binary_calc_tree(&mut worker);

    let first = binary_pairing_with(
        &mut worker,
        "[]",
        &format!(r#"{{"{NODE_A}":{{"left":12345.678901234567890123,"right":0}}}}"#),
    );
    let parsed: serde_json::Value = serde_json::from_str(&first).unwrap();
    assert_eq!(parsed["ok"], true, "first period failed: {first}");
    let carry_text = parsed["result"]["carry_forward"].to_string();
    assert!(
        carry_text.contains(&format!(r#""{NODE_A}":{{"left":12345.678901234567890123,"#)),
        "{carry_text}"
    );

    let second = binary_pairing_with(
        &mut worker,
        &format!(r#"[{{"source_id":"{NODE_C}","cv_amount":1}}]"#),
        &carry_text,
    );
    assert!(
        second.contains(r#""left_volume":12345.678901234567890123,"#),
        "{second}"
    );
    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn an_over_precise_carry_forward_value_is_refused() {
    let mut worker = common::spawn_worker();
    load_binary_test_plan(&mut worker);
    build_binary_calc_tree(&mut worker);
    let resp = binary_pairing_with(
        &mut worker,
        "[]",
        &format!(r#"{{"{NODE_A}":{{"left":0.00000000000000000000000000001,"right":0}}}}"#),
    );
    assert!(resp.contains("INVALID_PARAMS"), "{resp}");
    assert!(resp.contains("carry_forward"), "{resp}");
    assert!(resp.contains("more than 28 decimal places"), "{resp}");
    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn calculate_binary_pairing_writes_the_same_bytes_in_every_worker() {
    let snap = r#"{"rank":"associate","personal_volume":150.0,"status":"active","has_order_in_period":true}"#;
    let request = format!(
        r#"{{"id":"bp-1","op":"calculate_binary_pairing","params":{{"structure":"BinaryCalc","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{{"{a}":{snap},"{b}":{snap},"{c}":{snap}}},"volume":[{{"source_id":"{b}","cv_amount":500.0}},{{"source_id":"{c}","cv_amount":300.0}}]}}}}"#,
        a = NODE_A,
        b = NODE_B,
        c = NODE_C,
        snap = snap,
    );
    let mut seen = std::collections::BTreeSet::new();
    // A fresh process per pass, so each pass gets fresh hash seeds.
    for _ in 0..8 {
        let mut worker = common::spawn_worker();
        load_binary_test_plan(&mut worker);
        build_binary_calc_tree(&mut worker);
        let resp = common::send_receive(&mut worker, &request);
        assert!(resp.contains(r#""ok":true"#), "calculate failed: {}", resp);
        seen.insert(resp);
        drop(worker.stdin.take());
        worker.wait().unwrap();
    }
    assert_eq!(seen.len(), 1, "distinct responses across workers: {seen:?}");
}

#[test]
fn calculate_binary_pairing_balanced_legs() {
    let mut worker = common::spawn_worker();

    // 1. Load plan
    load_binary_test_plan(&mut worker);

    // 2. Build tree: root(A) -> left(B), right(C)
    build_binary_calc_tree(&mut worker);

    // 3. Calculate commissions
    //    Left(B) generates 500 CV, Right(C) generates 500 CV.
    //    Root sees left=500, right=500. Matched=500.
    //    Earning: 500 * 0.10 * 1.0 * 1.0 = 50.0
    let snap = r#"{"rank":"associate","personal_volume":150.0,"status":"active","has_order_in_period":true}"#;
    let params = format!(
        r#"{{"structure":"BinaryCalc","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{{"{a}":{snap},"{b}":{snap},"{c}":{snap}}},"volume":[{{"source_id":"{b}","cv_amount":500.0}},{{"source_id":"{c}","cv_amount":500.0}}]}}"#,
        a = NODE_A,
        b = NODE_B,
        c = NODE_C,
        snap = snap,
    );
    let request = format!(
        r#"{{"id":"bp-1","op":"calculate_binary_pairing","params":{}}}"#,
        params
    );
    let resp = common::send_receive(&mut worker, &request);

    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert!(
        parsed["ok"].as_bool().unwrap(),
        "calculate_binary_pairing failed: {}",
        resp
    );
    assert_eq!(parsed["id"], "bp-1");

    let earnings = parsed["result"]["earnings"].as_array().unwrap();
    assert_eq!(earnings.len(), 1, "expected 1 earning, got: {}", resp);

    let earning = &earnings[0];
    assert_eq!(earning["earner_id"].as_str().unwrap(), NODE_A);
    assert_eq!(number_text(&earning["left_volume"]), "500");
    assert_eq!(number_text(&earning["right_volume"]), "500");
    assert_eq!(number_text(&earning["matched_volume"]), "500");
    assert_eq!(number_text(&earning["ratio"]), "1");
    assert_eq!(number_text(&earning["percent"]), "0.1");

    let dollar = number_text(&earning["dollar_amount"]);
    assert_eq!(dollar, "50", "dollar_amount");
    assert!(!earning["capped"].as_bool().unwrap());

    // Verify carry_forward is present.
    let cf = parsed["result"]["carry_forward"].as_object().unwrap();
    assert!(!cf.is_empty(), "carry_forward should have entries");

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn calculate_binary_pairing_without_plan_returns_no_plan() {
    let mut worker = common::spawn_worker();

    // Build a tree but don't load a plan.
    build_binary_calc_tree(&mut worker);

    let params = r#"{"structure":"BinaryCalc","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{},"volume":[]}"#;
    let request = format!(
        r#"{{"id":"bp-err","op":"calculate_binary_pairing","params":{}}}"#,
        params
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(resp.contains(r#""ok":false"#));
    assert!(resp.contains("NO_PLAN"), "expected NO_PLAN, got: {}", resp);

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn calculate_binary_pairing_wrong_tree_type_returns_error() {
    let mut worker = common::spawn_worker();

    load_binary_test_plan(&mut worker);

    create_tree(&mut worker, "BinaryCalc");

    let params = r#"{"structure":"BinaryCalc","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{},"volume":[]}"#;
    let request = format!(
        r#"{{"id":"bp-type","op":"calculate_binary_pairing","params":{}}}"#,
        params
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(resp.contains(r#""ok":false"#));
    assert!(
        resp.contains("INVALID_PARAMS"),
        "expected INVALID_PARAMS for wrong tree type, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// A nil Go collection marshals to `null`, not `{}` or `[]`, and a null
/// `volume` must read as empty rather than being rejected.
///
/// Binary's success shape differs from its siblings: it returns
/// `{"earnings":[...],"carry_forward":{...}}`, not a bare array. And
/// `carry_forward` is **not** empty here — `accumulate_leg_volumes` creates an
/// entry per live node and the post-payout phase emits all of them, zero-valued
/// rows included. So `build_binary_calc_tree`'s three nodes produce three zero
/// entries even with no volume. That is existing, correct behavior; do
/// not "fix" the calculator to drop them.
///
/// Asserted structurally rather than by string match, because `HashMap` key
/// order is nondeterministic.
///
/// The Go twin is `TestEngineClient_CalculateBinaryPairing_NilCollections`.
#[test]
fn calculate_binary_pairing_accepts_a_null_volume() {
    let mut worker = common::spawn_worker();
    load_binary_test_plan(&mut worker);
    build_binary_calc_tree(&mut worker);

    let request = format!(
        r#"{{"id":"bp-null","op":"calculate_binary_pairing","params":{{"structure":"BinaryCalc","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{},"volume":null}}}}"#,
        snapshots_json("associate", &[NODE_A, NODE_B, NODE_C])
    );
    let resp = common::send_receive(&mut worker, &request);

    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert!(
        parsed["ok"].as_bool().unwrap_or(false),
        "a null volume must read as empty, got: {}",
        resp
    );

    let earnings = parsed["result"]["earnings"].as_array().unwrap();
    assert!(
        earnings.is_empty(),
        "no volume means no earnings, got: {}",
        resp
    );

    let carry = parsed["result"]["carry_forward"].as_object().unwrap();
    assert_eq!(carry.len(), 3, "one carry row per live node, got: {}", resp);
    for node in [NODE_A, NODE_B, NODE_C] {
        let legs = carry
            .get(node)
            .unwrap_or_else(|| panic!("carry_forward should name {}, got: {}", node, resp));
        assert_eq!(number_text(&legs["left"]), "0", "got: {}", resp);
        assert_eq!(number_text(&legs["right"]), "0", "got: {}", resp);
    }

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// Omitting `snapshots` stays an error. A null map reads as empty. An absent
/// field does not.
#[test]
fn calculate_binary_pairing_still_requires_snapshots() {
    let mut worker = common::spawn_worker();
    load_binary_test_plan(&mut worker);
    build_binary_calc_tree(&mut worker);

    let request = r#"{"id":"bp-nosnap","op":"calculate_binary_pairing","params":{"structure":"BinaryCalc","plan_structure_id":"5a000000-0000-4000-8000-000000000001","volume":[]}}"#;
    let resp = common::send_receive(&mut worker, request);
    assert!(
        resp.contains(r#""ok":false"#) && resp.contains("INVALID_PARAMS"),
        "a missing snapshots must still fail, got: {}",
        resp
    );
    assert!(
        resp.contains("missing field") && resp.contains("snapshots"),
        "the error should be a missing-field error naming snapshots, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// A null snapshot map reads as empty, and a populated tree then refuses it.
#[test]
fn calculate_binary_pairing_refuses_null_snapshots_for_a_populated_tree() {
    let mut worker = common::spawn_worker();
    load_binary_test_plan(&mut worker);
    build_binary_calc_tree(&mut worker);

    let request = r#"{"id":"bp-null-snap","op":"calculate_binary_pairing","params":{"structure":"BinaryCalc","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":null,"volume":[]}}"#;
    let resp = common::send_receive(&mut worker, request);
    assert_refuses_missing_snapshot(&resp, NODE_A);

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// Omitting `volume` stays an error. The mirror of
/// `calculate_binary_pairing_still_requires_snapshots` — one guard per required
/// field, so adding `default` to either one fails loudly.
#[test]
fn calculate_binary_pairing_still_requires_volume() {
    let mut worker = common::spawn_worker();
    load_binary_test_plan(&mut worker);
    build_binary_calc_tree(&mut worker);

    let request = r#"{"id":"bp-novol","op":"calculate_binary_pairing","params":{"structure":"BinaryCalc","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{}}}"#;
    let resp = common::send_receive(&mut worker, request);
    assert!(
        resp.contains(r#""ok":false"#) && resp.contains("INVALID_PARAMS"),
        "a missing volume must still fail, got: {}",
        resp
    );
    assert!(
        resp.contains("missing field") && resp.contains("volume"),
        "the error should be a missing-field error naming volume, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// `carry_forward` is optional, so absent and null both mean "no carry".
/// Absent is covered by `serde(default)` and null by `null_as_empty`, so
/// neither depends on the Go DTO's `omitempty` (`wire_types.go:92`) — that
/// binds one client, and the guarantee holds for every caller.
///
/// Unlike `snapshots` and `volume`, this field keeps its `serde(default)` —
/// absent is legitimate here, because it is every first period.
#[test]
fn calculate_binary_pairing_accepts_null_carry_forward() {
    let mut worker = common::spawn_worker();
    load_binary_test_plan(&mut worker);
    build_binary_calc_tree(&mut worker);

    let request = format!(
        r#"{{"id":"bp-nullcarry","op":"calculate_binary_pairing","params":{{"structure":"BinaryCalc","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{},"volume":[],"carry_forward":null}}}}"#,
        snapshots_json("associate", &[NODE_A, NODE_B, NODE_C])
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(
        resp.contains(r#""ok":true"#),
        "a null carry_forward must read as no carry, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// A *populated* `carry_forward` still reaches the calculator and still pays.
///
/// The null and absent cases both collapse to an empty map, so on their own they
/// would pass just as well if the field stopped being read at all. This is the
/// money path: prior carry, no volume this period, and the carry alone must
/// produce the earning.
///
/// `accumulate_leg_volumes` adds the prior legs to each node's **own** leg
/// volumes, after the subtree totals are computed from volume alone
/// (`binary.rs:134-136`). Carry therefore does not propagate up the tree —
/// carry on B would credit B's legs, not A's left leg — which is why the carry
/// goes on the root here. 500/500 on the root with zero volume matches 500 and
/// pays `500 * 0.10 = 50.0`, the same arithmetic
/// `calculate_binary_pairing_balanced_legs` reaches through volume instead.
///
/// The plan is `full_flush`, so the matched volume is consumed: the returned
/// `carry_forward` for the root comes back `0/0` rather than re-carrying.
#[test]
fn calculate_binary_pairing_applies_populated_carry_forward() {
    let mut worker = common::spawn_worker();
    load_binary_test_plan(&mut worker);
    build_binary_calc_tree(&mut worker);

    let snap = r#"{"rank":"associate","personal_volume":150.0,"status":"active","has_order_in_period":true}"#;
    let params = format!(
        r#"{{"structure":"BinaryCalc","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{{"{a}":{snap},"{b}":{snap},"{c}":{snap}}},"volume":[],"carry_forward":{{"{a}":{{"left":500.0,"right":500.0}}}}}}"#,
        a = NODE_A,
        b = NODE_B,
        c = NODE_C,
        snap = snap,
    );
    let request = format!(
        r#"{{"id":"bp-carry","op":"calculate_binary_pairing","params":{}}}"#,
        params
    );
    let resp = common::send_receive(&mut worker, &request);

    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert!(
        parsed["ok"].as_bool().unwrap_or(false),
        "populated carry_forward should calculate, got: {}",
        resp
    );

    let earnings = parsed["result"]["earnings"].as_array().unwrap();
    assert_eq!(
        earnings.len(),
        1,
        "carry alone should pay the root, got: {}",
        resp
    );

    let earning = &earnings[0];
    assert_eq!(earning["earner_id"].as_str().unwrap(), NODE_A);
    assert_eq!(number_text(&earning["left_volume"]), "500");
    assert_eq!(number_text(&earning["right_volume"]), "500");
    assert_eq!(number_text(&earning["matched_volume"]), "500");
    let dollar = number_text(&earning["dollar_amount"]);
    assert_eq!(
        dollar, "50",
        "dollar_amount for a carry of 500/500 at 10% in: {}",
        resp
    );

    // full_flush consumes the matched volume, so the carry is retired rather
    // than paid again next period.
    let carry = parsed["result"]["carry_forward"].as_object().unwrap();
    let root_carry = carry
        .get(NODE_A)
        .unwrap_or_else(|| panic!("carry_forward should name the root, got: {}", resp));
    assert_eq!(number_text(&root_carry["left"]), "0", "got: {}", resp);
    assert_eq!(number_text(&root_carry["right"]), "0", "got: {}", resp);

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

// --- Multi-position binary commission integration test ---

/// UUIDs for multi-position test nodes.
const MP_ROOT: &str = "00000000-0000-0000-0000-000000000050";
const MP_POS1: &str = "00000000-0000-0000-0000-000000000051";
const MP_POS2: &str = "00000000-0000-0000-0000-000000000052";
const MP_POS3: &str = "00000000-0000-0000-0000-000000000053";
const MP_LEFT1: &str = "00000000-0000-0000-0000-000000000054";
const MP_RIGHT1: &str = "00000000-0000-0000-0000-000000000055";
const MP_LEFT2: &str = "00000000-0000-0000-0000-000000000056";
// 0057 unused: pos3 occupies the right slot under pos2 instead of a leaf node.
const MP_LEFT3: &str = "00000000-0000-0000-0000-000000000058";
const MP_RIGHT3: &str = "00000000-0000-0000-0000-000000000059";
/// Owner UUIDs (not in the tree).
const OWNER_A: &str = "00000000-0000-0000-0000-0000000000a0";
const OWNER_B: &str = "00000000-0000-0000-0000-0000000000b0";

/// Multi-position binary test plan: 10%, WeakerLeg, FullFlush, aggregate cap 500.
const MP_BINARY_PLAN_JSON: &str = r#"{
    "name": "Multi-Position Binary Plan",
    "version": 2,
    "structures": [
        {
            "type": "binary",
            "config": {
                "id": "5a000000-0000-4000-8000-000000000001",
                "name": "MPBinary",
                "binary_commission": {
                    "volume_to_dollar_multiplier": null,
                    "mode": {
                        "pairing": {
                            "percent": 0.10,
                            "calculation": "weaker_leg",
                            "cap_per_period": 500.0,
                            "volume_after_payout": "full_flush",
                            "carry_forward_cap": null,
                            "multi_position_cap_mode": "aggregate"
                        }
                    }
                }
            }
        }
    ],
    "period": {
        "length": "month",
        "start_date": "2026-03-01",
        "payout_lag_days": 14
    },
    "volume": {
        "inhibit_signup_volume": false,
        "base_currency": "USD",
        "volume_to_dollar_multiplier": 1.0,
        "deduct_qualifying_volume": false
    },
    "ranks": [
        {
            "name": "associate",
            "ordinal": 1,
            "qualification": {
                "structures": [],
                "required_products": []
            },
            "qualified_structures": ["MPBinary"],
            "demotion_policy": "promotion_only"
        }
    ],
    "rank_tracking": { "track_achieved_rank": false },
    "rank_features": { "constraints_enabled": false, "overrides_enabled": false },
    "commission_eligibility": {
        "min_personal_volume": 0.0,
        "require_order_in_period": false,
        "eligible_statuses": [],
        "active_leg_tiers": []
    },
    "bonuses": {
        "matching": null,
        "sponsor": null,
        "fast_start": null,
        "rank_advancement": null,
        "leadership_development": null,
        "infinity": null,
        "lifestyle": null,
        "pool": null,
        "matrix_completion": null,
        "position": null,
        "board_cycling": null
    },
    "payout": {
        "base_currency": "USD",
        "minimum_amount": 50.0,
        "split_payouts_enabled": true,
        "methods": [
            { "type": "bank_transfer", "fee": 2.50 }
        ]
    },
    "caps": {
        "per_distributor_per_period": null,
        "company_payout_cap_percent": 0.42,
        "cap_enforcement": "pro_rata",
        "clawback_on_refund": false
    },
    "placement": {
        "donated_placement": null,
        "holding_tank": null,
        "binary_placement": null
    }
}"#;

/// Builds the multi-position tree:
///
/// ```text
///              root (MP_ROOT)
///             /              \
///       pos1 (MP_POS1)      pos2 (MP_POS2)
///       /    \               /    \
///    left1  right1        left2   pos3 (MP_POS3)
///                                 /    \
///                              left3  right3
/// ```
fn build_multi_position_tree(worker: &mut std::process::Child) {
    let tree = "MPBinary";
    create_binary_tree(worker, tree);

    seed(
        worker,
        tree,
        &[
            root_step(MP_ROOT, 100),
            slot_step(MP_POS1, MP_ROOT, MP_ROOT, 0, 200),
            slot_step(MP_POS2, MP_ROOT, MP_ROOT, 1, 200),
            slot_step(MP_LEFT1, MP_POS1, MP_POS1, 0, 300),
            slot_step(MP_RIGHT1, MP_POS1, MP_POS1, 1, 300),
            slot_step(MP_LEFT2, MP_POS2, MP_POS2, 0, 300),
            slot_step(MP_POS3, MP_POS2, MP_POS2, 1, 300),
            slot_step(MP_LEFT3, MP_POS3, MP_POS3, 0, 400),
            slot_step(MP_RIGHT3, MP_POS3, MP_POS3, 1, 400),
        ],
    );
}

#[test]
fn calculate_binary_pairing_multi_position_ownership() {
    let mut worker = common::spawn_worker();

    // 1. Load plan with aggregate cap mode
    let minified: String = MP_BINARY_PLAN_JSON
        .lines()
        .map(|l| l.trim())
        .collect::<Vec<_>>()
        .join("");
    let request = format!(
        r#"{{"id":"load-mp","op":"load_plan","params":{}}}"#,
        minified
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(
        resp.contains(r#""ok":true"#),
        "load_plan (multi-position) failed: {}",
        resp
    );

    // 2. Build multi-position tree
    build_multi_position_tree(&mut worker);

    // 3. Calculate with ownership map:
    //    pos1 -> owner_A, pos2 -> owner_A, pos3 -> owner_B
    let snap = r#"{"rank":"associate","personal_volume":150.0,"status":"active","has_order_in_period":true}"#;

    // Volume: 3000 CV from each leaf. pos1 balanced (3000/3000),
    // pos2 unbalanced (left2=3000 vs pos3 subtree=6000), pos3 balanced (3000/3000).
    let params = format!(
        concat!(
            r#"{{"structure":"MPBinary","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{{"{owner_a}":{snap},"{owner_b}":{snap},"#,
            r#""{root}":{snap},"{left1}":{snap},"{right1}":{snap},"{left2}":{snap},"#,
            r#""{left3}":{snap},"{right3}":{snap}}},"#,
            r#""volume":[{{"source_id":"{left1}","cv_amount":3000.0}},"#,
            r#"{{"source_id":"{right1}","cv_amount":3000.0}},"#,
            r#"{{"source_id":"{left2}","cv_amount":3000.0}},"#,
            r#"{{"source_id":"{left3}","cv_amount":3000.0}},"#,
            r#"{{"source_id":"{right3}","cv_amount":3000.0}}],"#,
            r#""ownership":{{"{pos1}":"{owner_a}","{pos2}":"{owner_a}","{pos3}":"{owner_b}"}}}}"#
        ),
        owner_a = OWNER_A,
        owner_b = OWNER_B,
        root = MP_ROOT,
        pos1 = MP_POS1,
        pos2 = MP_POS2,
        pos3 = MP_POS3,
        left1 = MP_LEFT1,
        right1 = MP_RIGHT1,
        left2 = MP_LEFT2,
        left3 = MP_LEFT3,
        right3 = MP_RIGHT3,
        snap = snap,
    );
    let request = format!(
        r#"{{"id":"mp-calc","op":"calculate_binary_pairing","params":{}}}"#,
        params
    );
    let resp = common::send_receive(&mut worker, &request);

    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert!(
        parsed["ok"].as_bool().unwrap(),
        "calculate_binary_pairing failed: {}",
        resp
    );

    let earnings = parsed["result"]["earnings"].as_array().unwrap();

    // Owner A's earnings (pos1 and pos2).
    let owner_a_earnings: Vec<_> = earnings
        .iter()
        .filter(|e| e["earner_id"].as_str().unwrap() == OWNER_A)
        .collect();

    // Owner A should have earnings from positions they own.
    assert!(
        !owner_a_earnings.is_empty(),
        "owner_a should have earnings, got: {}",
        resp
    );

    // Verify position_id is present and differs from earner_id.
    for e in &owner_a_earnings {
        assert_eq!(e["earner_id"].as_str().unwrap(), OWNER_A);
        let pos_id = e["position_id"].as_str().unwrap();
        assert!(
            pos_id == MP_POS1 || pos_id == MP_POS2,
            "position_id should be pos1 or pos2, got: {}",
            pos_id
        );
    }

    // Owner A aggregate cap: total should not exceed 500.0.
    let owner_a_total = Dec::sum(
        owner_a_earnings
            .iter()
            .map(|e| number_text(&e["dollar_amount"]).parse::<Dec>().unwrap()),
    )
    .unwrap();
    assert_eq!(
        owner_a_total,
        "500".parse::<Dec>().unwrap(),
        "owner_a aggregate after the pro-rata cap"
    );

    // Owner B's earnings (pos3).
    let owner_b_earnings: Vec<_> = earnings
        .iter()
        .filter(|e| e["earner_id"].as_str().unwrap() == OWNER_B)
        .collect();
    assert_eq!(
        owner_b_earnings.len(),
        1,
        "owner_b should have 1 earning from pos3"
    );
    assert_eq!(
        owner_b_earnings[0]["position_id"].as_str().unwrap(),
        MP_POS3
    );

    // Carry-forward should be keyed by position_id, not owner_id.
    let cf = parsed["result"]["carry_forward"].as_object().unwrap();
    assert!(
        cf.contains_key(MP_POS1),
        "carry_forward should contain pos1"
    );
    assert!(
        cf.contains_key(MP_POS2),
        "carry_forward should contain pos2"
    );
    assert!(
        cf.contains_key(MP_POS3),
        "carry_forward should contain pos3"
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

// --- Pass-up (Australian X-Up) commission integration test ---
//
// Verifies end-to-end: a JSON config with pass_up on the unilevel structure
// deserializes correctly and produces the expected earnings with pass-up skip
// behavior.

/// UUIDs for the pass-up test tree.
const PU_S: &str = "00000000-0000-0000-0000-000000000010";
const PU_A: &str = "00000000-0000-0000-0000-000000000020";
const PU_R1: &str = "00000000-0000-0000-0000-000000000031";
const PU_R2: &str = "00000000-0000-0000-0000-000000000032";
const PU_R3: &str = "00000000-0000-0000-0000-000000000033";

/// Pass-up tree name used across the test.
const PU_TREE: &str = "PassUpTest";

/// A compensation plan with pass_up configured on the unilevel structure.
///
/// - count: 2, includes_commissions: false
/// - One rank: "member" with rate 0.05 at levels 1-3
/// - commissionable_depth: 3
/// - No compression
const PASS_UP_PLAN_JSON: &str = r#"{
    "name": "Pass-Up Test Plan",
    "version": 2,
    "structures": [
        {
            "type": "unilevel",
            "config": {
                "id": "5a000000-0000-4000-8000-000000000001",
                "name": "PassUpTest",
                "level_commission": {
                    "broad_commission_percent": 0.40,
                    "volume_to_dollar_multiplier": null,
                    "commissionable_depth": 3,
                    "rate_table": {
                        "member": { "1": 0.05, "2": 0.05, "3": 0.05 }
                    }
                },
                "compression": null,
                "pass_up": {
                    "count": 2,
                    "includes_commissions": false
                }
            }
        }
    ],
    "period": {
        "length": "month",
        "start_date": "2026-03-01",
        "payout_lag_days": 14
    },
    "volume": {
        "inhibit_signup_volume": false,
        "base_currency": "USD",
        "volume_to_dollar_multiplier": 1.0,
        "deduct_qualifying_volume": false
    },
    "ranks": [
        {
            "name": "member",
            "ordinal": 1,
            "qualification": {
                "structures": [],
                "required_products": []
            },
            "qualified_structures": ["PassUpTest"],
            "demotion_policy": "promotion_only"
        }
    ],
    "rank_tracking": { "track_achieved_rank": false },
    "rank_features": { "constraints_enabled": false, "overrides_enabled": false },
    "commission_eligibility": {
        "min_personal_volume": 0.0,
        "require_order_in_period": false,
        "eligible_statuses": [],
        "active_leg_tiers": []
    },
    "bonuses": {
        "matching": null,
        "sponsor": null,
        "fast_start": null,
        "rank_advancement": null,
        "leadership_development": null,
        "infinity": null,
        "lifestyle": null,
        "pool": null,
        "matrix_completion": null,
        "position": null,
        "board_cycling": null
    },
    "payout": {
        "base_currency": "USD",
        "minimum_amount": 50.0,
        "split_payouts_enabled": true,
        "methods": [
            { "type": "bank_transfer", "fee": 2.50 }
        ]
    },
    "caps": {
        "per_distributor_per_period": null,
        "company_payout_cap_percent": 0.42,
        "cap_enforcement": "pro_rata",
        "clawback_on_refund": false
    },
    "placement": {
        "donated_placement": null,
        "holding_tank": null,
        "binary_placement": null
    }
}"#;

/// Loads the pass-up test plan into the worker. Asserts success.
fn load_pass_up_plan(worker: &mut std::process::Child) {
    let minified: String = PASS_UP_PLAN_JSON
        .lines()
        .map(|l| l.trim())
        .collect::<Vec<_>>()
        .join("");
    let request = format!(
        r#"{{"id":"load-pu-plan","op":"load_plan","params":{}}}"#,
        minified
    );
    let resp = common::send_receive(worker, &request);
    assert!(
        resp.contains(r#""ok":true"#),
        "load_plan (pass-up) failed: {}",
        resp
    );
}

/// Builds the pass-up test tree:
///
///   S(010) -> A(020) -> R1(031, t=100), R2(032, t=200), R3(033, t=300)
///
/// A sponsors R1, R2, R3. With pass_up count=2, A's skip set = {R1, R2}.
fn build_pass_up_tree(worker: &mut std::process::Child) {
    create_tree(worker, PU_TREE);

    seed(
        worker,
        PU_TREE,
        &[
            root_step(PU_S, 50),
            child_step(PU_A, PU_S, PU_S, 60),
            child_step(PU_R1, PU_A, PU_A, 100),
            child_step(PU_R2, PU_A, PU_A, 200),
            child_step(PU_R3, PU_A, PU_A, 300),
        ],
    );
}

#[test]
fn calculate_unilevel_pass_up_skips_first_recruits() {
    let mut worker = common::spawn_worker();

    // 1. Load pass-up plan (count=2, includes_commissions=false)
    load_pass_up_plan(&mut worker);

    // 2. Build tree: S -> A -> [R1(t=100), R2(t=200), R3(t=300)]
    build_pass_up_tree(&mut worker);

    // 3. Calculate commissions with volume from R1 and R3.
    //
    //    R1 volume (100 CV):
    //      Walking upline from R1: A is next but R1 is in A's skip set
    //      (pass-up count=2, R1 is the 1st recruit). A is skipped without
    //      consuming a level. S earns at level 1.
    //      Dollar: 100 * 0.40 * 1.0 * 0.05 = 2.0
    //
    //    R3 volume (100 CV):
    //      Walking upline from R3: A is next. R3 is NOT in A's skip set
    //      (only R1 and R2 are). A earns at level 1.
    //      S earns at level 2.
    //      Dollar: 100 * 0.40 * 1.0 * 0.05 = 2.0 each
    let snap =
        r#"{"rank":"member","personal_volume":100.0,"status":"active","has_order_in_period":true}"#;
    let params = format!(
        r#"{{"structure":"{tree}","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{{"{s}":{snap},"{a}":{snap},"{r1}":{snap},"{r2}":{snap},"{r3}":{snap}}},"volume":[{{"source_id":"{r1}","cv_amount":100.0}},{{"source_id":"{r3}","cv_amount":100.0}}]}}"#,
        tree = PU_TREE,
        s = PU_S,
        a = PU_A,
        r1 = PU_R1,
        r2 = PU_R2,
        r3 = PU_R3,
        snap = snap,
    );
    let request = format!(
        r#"{{"id":"pu-calc","op":"calculate_unilevel","params":{}}}"#,
        params
    );
    let resp = common::send_receive(&mut worker, &request);

    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert!(
        parsed["ok"].as_bool().unwrap(),
        "calculate_unilevel (pass-up) failed: {}",
        resp
    );

    let earnings = parsed["result"]["earnings"].as_array().unwrap();

    // Expected earnings:
    //   From R1: S at level 1 (2.0)          -- A was skipped
    //   From R3: A at level 1 (2.0), S at level 2 (2.0) -- A earned normally
    // Total: 3 earnings
    assert_eq!(
        earnings.len(),
        3,
        "expected 3 earnings (S from R1, A from R3, S from R3), got: {}",
        resp
    );

    // --- Verify R1 volume: only S earns (A is skipped) ---
    let r1_earnings: Vec<&serde_json::Value> = earnings
        .iter()
        .filter(|e| e["source_id"].as_str().unwrap() == PU_R1)
        .collect();
    assert_eq!(
        r1_earnings.len(),
        1,
        "R1 volume should produce exactly 1 earning (A skipped), got: {:?}",
        r1_earnings
    );
    assert_eq!(
        r1_earnings[0]["earner_id"].as_str().unwrap(),
        PU_S,
        "S should earn from R1 volume"
    );
    assert_eq!(
        r1_earnings[0]["level"].as_u64().unwrap(),
        1,
        "S should earn at level 1 (A skipped without consuming a level)"
    );
    let s_r1_dollar = number_text(&r1_earnings[0]["dollar_amount"]);
    assert_eq!(s_r1_dollar, "2", "S dollar_amount from R1");

    // --- Verify R3 volume: A earns at level 1, S earns at level 2 ---
    let r3_earnings: Vec<&serde_json::Value> = earnings
        .iter()
        .filter(|e| e["source_id"].as_str().unwrap() == PU_R3)
        .collect();
    assert_eq!(
        r3_earnings.len(),
        2,
        "R3 volume should produce 2 earnings (A and S), got: {:?}",
        r3_earnings
    );

    let a_from_r3 = r3_earnings
        .iter()
        .find(|e| e["earner_id"].as_str().unwrap() == PU_A)
        .expect("A should earn from R3 volume");
    assert_eq!(a_from_r3["level"].as_u64().unwrap(), 1);
    let a_r3_dollar = number_text(&a_from_r3["dollar_amount"]);
    assert_eq!(a_r3_dollar, "2", "A dollar_amount from R3");

    let s_from_r3 = r3_earnings
        .iter()
        .find(|e| e["earner_id"].as_str().unwrap() == PU_S)
        .expect("S should earn from R3 volume");
    assert_eq!(s_from_r3["level"].as_u64().unwrap(), 2);
    let s_r3_dollar = number_text(&s_from_r3["dollar_amount"]);
    assert_eq!(s_r3_dollar, "2", "S dollar_amount from R3");

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

// --- Streamline integration tests ---

const SL_USER1: &str = "00000000-0000-0000-0000-000000000011";
const SL_USER2: &str = "00000000-0000-0000-0000-000000000012";
const SL_USER3: &str = "00000000-0000-0000-0000-000000000013";
const SL_STRUCTURE: &str = "TestStreamline";

/// Minimal plan carrying a streamline structure named `TestStreamline` and a
/// companion unilevel.
///
/// The unilevel is required, not decoration. Go's `validateStreamlineCompanion`
/// (`internal/config/rules.go:839`) requires every streamline structure to have
/// a companion unilevel, and Rust's `CompensationPlan::validate` does not
/// enforce that rule. Without it this constant encodes a plan production Go
/// rejects, which is what it did between HEU-583 and HEU-603.
///
/// It is the *second* structure on purpose. `load_plan_rejects_duplicate_structure_names`
/// pushes a third onto this list and asserts the exact resulting name order.
const STREAMLINE_TEST_PLAN_JSON: &str = r#"{
    "name": "Integration Test Plan",
    "version": 2,
    "structures": [
        {
            "type": "streamline",
            "config": {
                "id": "5a000000-0000-4000-8000-000000000001",
                "name": "TestStreamline",
                "streamline_commission": {
                    "volume_to_dollar_multiplier": 1.0,
                    "commissionable_depth": 5,
                    "dynamic_compression": [
                        { "level": 1, "min_rank": "member", "percent": 0.10 }
                    ],
                    "streams": null
                }
            }
        },
        {
            "type": "unilevel",
            "config": {
                "id": "5a000000-0000-4000-8000-000000000002",
                "name": "TestUnilevel",
                "level_commission": {
                    "broad_commission_percent": 0.40,
                    "volume_to_dollar_multiplier": null,
                    "commissionable_depth": 3,
                    "rate_table": { "member": { "1": 0.05, "2": 0.05, "3": 0.05 } }
                },
                "compression": null
            }
        }
    ],
    "period": { "length": "month", "start_date": "2026-03-01", "payout_lag_days": 14 },
    "volume": { "inhibit_signup_volume": false, "base_currency": "USD", "volume_to_dollar_multiplier": 1.0, "deduct_qualifying_volume": false },
    "ranks": [
        { "name": "member", "ordinal": 1, "qualification": { "structures": [], "required_products": [] }, "qualified_structures": ["TestStreamline", "TestUnilevel"], "demotion_policy": "promotion_only" }
    ],
    "rank_tracking": { "track_achieved_rank": false },
    "rank_features": { "constraints_enabled": false, "overrides_enabled": false },
    "commission_eligibility": { "min_personal_volume": 0.0, "require_order_in_period": false, "eligible_statuses": [], "active_leg_tiers": [] },
    "bonuses": { "matching": null, "sponsor": null, "fast_start": null, "rank_advancement": null, "leadership_development": null, "infinity": null, "lifestyle": null, "pool": null, "matrix_completion": null, "position": null, "board_cycling": null },
    "payout": { "base_currency": "USD", "minimum_amount": 50.0, "split_payouts_enabled": true, "methods": [ { "type": "bank_transfer", "fee": 2.50 } ] },
    "caps": { "per_distributor_per_period": null, "company_payout_cap_percent": 0.42, "cap_enforcement": "pro_rata", "clawback_on_refund": false },
    "placement": { "donated_placement": null, "holding_tank": null, "binary_placement": null }
}"#;

/// Creates a streamline under the given name.
fn create_streamline_named(worker: &mut std::process::Child, name: &str) {
    let resp = common::send_receive(
        worker,
        &format!(
            r#"{{"id":"sl-create","op":"create_streamline","params":{{"structure":"{}","assignment_mode":"sponsor_stream","enrollment_stream_choice":false,"freeze_on_demotion":"freeze_owner","timestamp":1000}}}}"#,
            name
        ),
    );
    assert!(
        resp.contains(r#""ok":true"#),
        "create_streamline failed: {}",
        resp
    );
}

fn create_streamline_freezing(worker: &mut std::process::Child, value: &str) {
    let resp = common::send_receive(
        worker,
        &format!(
            r#"{{"id":"sl-create","op":"create_streamline","params":{{"structure":"{}","assignment_mode":"sponsor_stream","enrollment_stream_choice":true,"freeze_on_demotion":"{}","timestamp":1000}}}}"#,
            SL_STRUCTURE, value
        ),
    );
    assert!(
        resp.contains(r#""ok":true"#),
        "create_streamline failed: {resp}"
    );
}

/// A demotion and then a promotion restore placement and pay, under each value.
#[test]
fn a_promotion_through_expand_streams_restores_placement_and_pay() {
    for value in ["freeze_owner", "no_effect"] {
        let mut worker = common::spawn_worker();
        load_streamline_test_plan(&mut worker);
        create_streamline_freezing(&mut worker, value);
        sl_add_member(&mut worker, "sl-m1", SL_USER1, ROOT, 1001);
        let expand = |worker: &mut std::process::Child, total: u32, ts: i64| {
            let resp = common::send_receive(
                worker,
                &format!(
                    r#"{{"id":"sl-exp","op":"streamline_expand_streams","params":{{"structure":"{}","user_id":"{}","total_allowed":{},"timestamp":{}}}}}"#,
                    SL_STRUCTURE, SL_USER1, total, ts
                ),
            );
            serde_json::from_str::<serde_json::Value>(&resp).expect(&resp)
        };
        let allowance = 2;
        let earned: Vec<u64> = expand(&mut worker, allowance, 1002)["result"]["new_stream_ids"]
            .as_array()
            .unwrap()
            .iter()
            .map(|v| v.as_u64().unwrap())
            .collect();

        let demote = common::send_receive(
            &mut worker,
            &format!(
                r#"{{"id":"sl-dem","op":"streamline_update_allowance","params":{{"structure":"{}","user_id":"{}","total_allowed":1,"timestamp":2000}}}}"#,
                SL_STRUCTURE, SL_USER1
            ),
        );
        let demoted: serde_json::Value = serde_json::from_str(&demote).unwrap();
        let mut frozen: Vec<u64> = demoted["result"]["frozen"]
            .as_array()
            .unwrap()
            .iter()
            .map(|v| v.as_u64().unwrap())
            .collect();
        frozen.sort_unstable();
        assert_eq!(frozen.is_empty(), value == "no_effect", "{value}: {demote}");

        let promoted = expand(&mut worker, allowance, 2001);
        let unfrozen: Vec<u64> = promoted["result"]["unfrozen"]
            .as_array()
            .expect("unfrozen is always present")
            .iter()
            .map(|v| v.as_u64().unwrap())
            .collect();
        assert_eq!(unfrozen, frozen, "{value}: {promoted}");
        assert_eq!(
            promoted["result"]["new_stream_ids"],
            serde_json::json!([]),
            "{value}"
        );

        let target = frozen.first().copied().unwrap_or_else(|| earned[0]);
        let placed = common::send_receive(
            &mut worker,
            &format!(
                r#"{{"id":"sl-m2","op":"streamline_add_member","params":{{"structure":"{}","user_id":"{}","sponsor_id":"{}","timestamp":2002,"stream_id_override":{}}}}}"#,
                SL_STRUCTURE, SL_USER2, SL_USER1, target
            ),
        );
        assert!(placed.contains(r#""ok":true"#), "{value}: {placed}");

        let paid: serde_json::Value =
            serde_json::from_str(&calculate_streamline_for(&mut worker, SL_USER2, 100.0)).unwrap();
        assert_eq!(
            paid["result"]["earnings"][0]["earner_id"], SL_USER1,
            "{value}: {paid}"
        );

        drop(worker.stdin.take());
        worker.wait().unwrap();
    }
}

fn create_streamline(worker: &mut std::process::Child) {
    create_streamline_named(worker, SL_STRUCTURE);
}

/// Loads `STREAMLINE_TEST_PLAN_JSON` and asserts it took. `calculate_streamline`
/// resolves its structure config from this plan (HEU-583), so a test that skips
/// this gets `NO_PLAN` rather than earnings.
fn load_streamline_test_plan(worker: &mut std::process::Child) {
    let resp = send_load_plan(worker, STREAMLINE_TEST_PLAN_JSON);
    assert!(
        resp.contains(r#""ok":true"#),
        "load_plan (streamline) failed: {}",
        resp
    );
}

fn sl_add_member(worker: &mut std::process::Child, id: &str, user: &str, sponsor: &str, ts: i64) {
    let resp = common::send_receive(
        worker,
        &format!(
            r#"{{"id":"{}","op":"streamline_add_member","params":{{"structure":"{}","user_id":"{}","sponsor_id":"{}","timestamp":{}}}}}"#,
            id, SL_STRUCTURE, user, sponsor, ts
        ),
    );
    assert!(
        resp.contains(r#""ok":true"#),
        "streamline_add_member failed: {}",
        resp
    );
}

/// Freezes every stream `owner` owns.
///
/// Fails rather than quietly doing nothing when `owner` owns no streams.
fn freeze_streams_owned_by(worker: &mut std::process::Child, owner: &str) {
    let request = format!(
        r#"{{"id":"sl-freeze","op":"streamline_update_allowance","params":{{"structure":"{}","user_id":"{}","total_allowed":0,"timestamp":2000}}}}"#,
        SL_STRUCTURE, owner
    );
    let resp = common::send_receive(worker, &request);
    let v: serde_json::Value = serde_json::from_str(&resp).expect(&resp);
    assert_eq!(
        v["ok"],
        serde_json::json!(true),
        "expected ok:true from the freeze, got: {}",
        resp
    );
    assert!(
        !v["result"]["frozen"].as_array().expect(&resp).is_empty(),
        "expected at least one frozen stream, got: {}",
        resp
    );
}

/// Snapshots for `SL_USER1` and `SL_USER2`.
fn streamline_snapshots_json() -> String {
    let entry = |id: &str| {
        format!(
            r#""{}":{{"rank":"member","personal_volume":100.0,"status":"active","has_order_in_period":true}}"#,
            id
        )
    };
    format!("{{{},{}}}", entry(SL_USER1), entry(SL_USER2))
}

fn calculate_streamline_for(worker: &mut std::process::Child, source: &str, cv: f64) -> String {
    let request = format!(
        r#"{{"id":"sl-calc","op":"calculate_streamline","params":{{"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{},"volume":[{{"source_id":"{}","cv_amount":{}}}]}}}}"#,
        SL_STRUCTURE,
        streamline_snapshots_json(),
        source,
        cv
    );
    common::send_receive(worker, &request)
}

/// In a frozen stream, a member below the owner is paid and the owner is
/// forfeited, including at a level the plan pays.
#[test]
fn calculate_streamline_pays_non_owners_in_a_frozen_stream() {
    let mut worker = common::spawn_worker();
    load_streamline_test_plan(&mut worker);
    create_streamline(&mut worker);
    sl_add_member(&mut worker, "sl-m1", SL_USER1, ROOT, 1001);
    sl_add_member(&mut worker, "sl-m2", SL_USER2, SL_USER1, 1002);
    sl_add_member(&mut worker, "sl-m3", SL_USER3, SL_USER2, 1003);
    freeze_streams_owned_by(&mut worker, SL_USER1);

    let snapshot =
        r#"{"rank":"member","personal_volume":100.0,"status":"active","has_order_in_period":true}"#;
    let request = format!(
        r#"{{"id":"sl-calc","op":"calculate_streamline","params":{{"structure":"{s}","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{{"{a}":{snap},"{b}":{snap},"{c}":{snap}}},"volume":[{{"source_id":"{c}","cv_amount":100.0}},{{"source_id":"{b}","cv_amount":100.0}}]}}}}"#,
        s = SL_STRUCTURE,
        a = SL_USER1,
        b = SL_USER2,
        c = SL_USER3,
        snap = snapshot,
    );
    let resp = common::send_receive(&mut worker, &request);
    let v: serde_json::Value = serde_json::from_str(&resp).expect(&resp);

    let earnings = v["result"]["earnings"].as_array().expect(&resp);
    assert_eq!(earnings.len(), 1, "{resp}");
    assert_eq!(earnings[0]["earner_id"], SL_USER2, "{resp}");
    let steps = v["result"]["walks"][0]["steps"].as_array().expect(&resp);
    assert_eq!(steps.last().unwrap()["node_id"], SL_USER1, "{resp}");
    assert_eq!(steps.last().unwrap()["outcome"], "forfeited", "{resp}");
    let owner_walk = v["result"]["walks"]
        .as_array()
        .expect(&resp)
        .iter()
        .find(|w| w["source_id"] == SL_USER2)
        .expect(&resp);
    let owner_steps: Vec<(&str, &str)> = owner_walk["steps"]
        .as_array()
        .expect(&resp)
        .iter()
        .map(|s| {
            (
                s["node_id"].as_str().expect(&resp),
                s["outcome"].as_str().expect(&resp),
            )
        })
        .collect();
    assert_eq!(owner_steps, vec![(SL_USER1, "forfeited")], "{resp}");

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// The result carries earnings, walks and plan, and no skip list.
#[test]
fn calculate_streamline_carries_no_skip_list() {
    let mut worker = common::spawn_worker();
    load_streamline_test_plan(&mut worker);
    create_streamline(&mut worker);
    sl_add_member(&mut worker, "sl-m1", SL_USER1, ROOT, 1001);
    freeze_streams_owned_by(&mut worker, SL_USER1);

    let resp = calculate_streamline_for(&mut worker, SL_USER1, 100.0);
    let v: serde_json::Value = serde_json::from_str(&resp).expect(&resp);
    let mut keys: Vec<&str> = v["result"]
        .as_object()
        .expect(&resp)
        .keys()
        .map(String::as_str)
        .collect();
    keys.sort_unstable();
    assert_eq!(keys, vec!["earnings", "plan", "walks"], "{resp}");

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// Volume naming a source no stream holds fails on the wire as `CALCULATION_ERROR`.
#[test]
fn calculate_streamline_rejects_volume_with_no_stream() {
    let mut worker = common::spawn_worker();
    load_streamline_test_plan(&mut worker);
    create_streamline(&mut worker);
    sl_add_member(&mut worker, "sl-m1", SL_USER1, ROOT, 1001);

    // SL_USER3 is never added, so no stream holds it.
    let request = format!(
        r#"{{"id":"sl-nostream","op":"calculate_streamline","params":{{"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{},"volume":[{{"source_id":"{}","cv_amount":100.0}}]}}}}"#,
        SL_STRUCTURE,
        streamline_snapshots_json(),
        SL_USER3
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(
        resp.contains(r#""ok":false"#) && resp.contains("CALCULATION_ERROR"),
        "volume naming a source no stream holds must fail, got: {}",
        resp
    );
    assert!(
        resp.contains(SL_USER3),
        "the error should name the source, got: {}",
        resp
    );
    // SL_USER3 has no snapshot either, so without this the snapshot guard
    // could fire and the test would still pass.
    assert!(
        resp.contains("not found in tree"),
        "expected the tree guard, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// Two streams, stream 1 unfrozen and stream 2 frozen. `SL_USER2` sits under
/// `SL_USER1` in stream 1 and at the top of stream 2, which `SL_USER2` owns.
const SL_MIXED_SNAPSHOT: &str = r#"{"config":{"assignment_mode":"sponsor_stream","enrollment_stream_choice":false,"freeze_on_demotion":"freeze_owner"},"next_stream_id":3,"stream_owners":{"00000000-0000-0000-0000-000000000011":[1],"00000000-0000-0000-0000-000000000012":[2]},"streams":{"1":{"bottom":"00000000-0000-0000-0000-000000000012","created_at":1000,"frozen":false,"id":1,"owner_id":"00000000-0000-0000-0000-000000000011","tree":{"arena":{"free_list":[],"index":{"00000000-0000-0000-0000-000000000011":0,"00000000-0000-0000-0000-000000000012":1},"nodes":[{"children":[1],"depth":0,"enrolled_at":1001,"parent":null,"sponsor":null,"sponsored":[1],"user_id":"00000000-0000-0000-0000-000000000011"},{"children":[],"depth":1,"enrolled_at":1003,"parent":0,"sponsor":0,"sponsored":[],"user_id":"00000000-0000-0000-0000-000000000012"}],"root":0}}},"2":{"bottom":"00000000-0000-0000-0000-000000000012","created_at":1002,"frozen":true,"id":2,"owner_id":"00000000-0000-0000-0000-000000000012","tree":{"arena":{"free_list":[],"index":{"00000000-0000-0000-0000-000000000012":0},"nodes":[{"children":[],"depth":0,"enrolled_at":1002,"parent":null,"sponsor":null,"sponsored":[],"user_id":"00000000-0000-0000-0000-000000000012"}],"root":0}}}},"true_sponsors":{"00000000-0000-0000-0000-000000000012":"00000000-0000-0000-0000-000000000011"},"user_streams":{"00000000-0000-0000-0000-000000000011":[1],"00000000-0000-0000-0000-000000000012":[1,2]}}"#;

// --- Board plan commission integration tests ---

const BP_STRUCTURE: &str = "BoardTest";

/// Board plan test plan.
///
/// `board_calculate_commissions` resolves its `board_cycling` config from this
/// plan (HEU-603), so a test that skips `load_board_test_plan` gets NO_PLAN
/// instead of earnings. `board_calculate_without_plan_returns_no_plan` below
/// pins that.
///
/// The unilevel structure is not decoration. Go's `validateBoardPlanCompanion`
/// (`internal/config/rules.go:812`) requires every board plan to have a
/// companion unilevel, and Rust's `CompensationPlan::validate` does not enforce
/// that rule. Without it this constant would encode a plan production Go
/// rejects. `STREAMLINE_TEST_PLAN_JSON` above has the same treatment for the
/// twin rule `validateStreamlineCompanion`.
///
/// `cycle_commission: 500.0` and `max_cycles_per_period: 3` are the values the
/// contract fixture expects, and the paragraph below is why they must match.
///
/// `engine/testdata/contracts/board_calculate_commissions.json` embeds a
/// hand-maintained copy of this plan in its `setup_raw`. Nothing keeps the two
/// in sync. Two copies now, not three: the fixture's request carried its own
/// inline `config` until that field left the wire. A wrong value in the
/// embedded plan changes what the fixture pays, with nothing masking it.
/// Change one, change both. HEU-604 tracks consolidating the copies.
const BOARD_TEST_PLAN_JSON: &str = r#"{
    "name": "Integration Test Plan",
    "version": 2,
    "structures": [
        {
            "type": "unilevel",
            "config": {
                "id": "5a000000-0000-4000-8000-000000000001",
                "name": "TestUnilevel",
                "level_commission": {
                    "broad_commission_percent": 0.40,
                    "volume_to_dollar_multiplier": null,
                    "commissionable_depth": 3,
                    "rate_table": { "member": { "1": 0.05, "2": 0.05, "3": 0.05 } }
                },
                "compression": null
            }
        },
        {
            "type": "board_plan",
            "config": {
                "id": "5a000000-0000-4000-8000-000000000002",
                "name": "BoardTest",
                "width": 2,
                "height": 2,
                "board_cycling": {
                    "cycle_commission": 500.0,
                    "re_entry_enabled": true,
                    "re_entry_position": "bottom",
                    "max_cycles_per_period": 3,
                    "max_cascade_depth": 10,
                    "stall_threshold_periods": 3,
                    "inactive_compression": false
                }
            }
        }
    ],
    "period": { "length": "month", "start_date": "2026-03-01", "payout_lag_days": 14 },
    "volume": { "inhibit_signup_volume": false, "base_currency": "USD", "volume_to_dollar_multiplier": 1.0, "deduct_qualifying_volume": false },
    "ranks": [
        { "name": "member", "ordinal": 1, "qualification": { "structures": [], "required_products": [] }, "qualified_structures": ["TestUnilevel", "BoardTest"], "demotion_policy": "promotion_only" }
    ],
    "rank_tracking": { "track_achieved_rank": false },
    "rank_features": { "constraints_enabled": false, "overrides_enabled": false },
    "commission_eligibility": { "min_personal_volume": 0.0, "require_order_in_period": false, "eligible_statuses": [], "active_leg_tiers": [] },
    "bonuses": { "matching": null, "sponsor": null, "fast_start": null, "rank_advancement": null, "leadership_development": null, "infinity": null, "lifestyle": null, "pool": null, "matrix_completion": null, "position": null, "board_cycling": null },
    "payout": { "base_currency": "USD", "minimum_amount": 50.0, "split_payouts_enabled": true, "methods": [ { "type": "bank_transfer", "fee": 2.50 } ] },
    "caps": { "per_distributor_per_period": null, "company_payout_cap_percent": 0.42, "cap_enforcement": "pro_rata", "clawback_on_refund": false },
    "placement": { "donated_placement": null, "holding_tank": null, "binary_placement": null }
}"#;

/// Loads `BOARD_TEST_PLAN_JSON` and asserts it took.
fn load_board_test_plan(worker: &mut std::process::Child) {
    let resp = send_load_plan(worker, BOARD_TEST_PLAN_JSON);
    assert!(
        resp.contains(r#""ok":true"#),
        "load_plan (board) failed: {}",
        resp
    );
}

/// Proves `BOARD_TEST_PLAN_JSON` is a valid plan, so that when the negative
/// `cycle_commission` gate test arrives it can attribute its rejection to the
/// mutated value rather than to drift in the constant. Mirrors
/// `load_plan_accepts_valid_streamline_plan`, which does the same job for the
/// streamline constant.
#[test]
fn load_plan_accepts_valid_board_plan() {
    let mut worker = common::spawn_worker();
    load_board_test_plan(&mut worker);
    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// The plan gate. Without a loaded plan there is no config to rate with.
///
/// `require_plan` runs before the params are parsed, so the payload shape does
/// not affect this path. `board_calculate_ignores_request_scoped_config` owns
/// the legacy-shape behavior.
#[test]
fn board_calculate_without_plan_returns_no_plan() {
    let mut worker = common::spawn_worker();

    let request = format!(
        r#"{{"id":"bp-noplan","op":"board_calculate_commissions","params":{{"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000002","cycle_events":[],"period_cycle_counts":{{}}}}}}"#,
        BP_STRUCTURE
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(
        resp.contains(r#""ok":false"#) && resp.contains("NO_PLAN"),
        "expected NO_PLAN, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// A nil Go collection marshals to `null`, not `[]` or `{}`, and both request
/// collections must read that as empty rather than rejecting it.
///
/// This is the shape of a first-period call: no prior cycle counts, and if
/// nothing cycled, no events either. `#[serde(default)]` does not cover it —
/// that handles an *absent* key, while Go sends the key with a null value.
///
/// The Go twin is `TestEngineClient_CalculateBoardCommissions_NilCollections`.
/// Go also omits `period_cycle_counts` when nil, so both sides are covered:
/// Go stops sending the bad shape, and the worker stops rejecting it whoever
/// sends it.
#[test]
fn board_calculate_accepts_null_collections() {
    let mut worker = common::spawn_worker();
    load_board_test_plan(&mut worker);

    let request = format!(
        r#"{{"id":"bp-nullevents","op":"board_calculate_commissions","params":{{"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000002","cycle_events":null,"period_cycle_counts":null}}}}"#,
        BP_STRUCTURE
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(
        resp.contains(r#""ok":true"#),
        "null collections must read as empty, got: {}",
        resp
    );
    assert!(
        resp.contains(r#""earnings":[]"#),
        "no cycle events means no earnings, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// Omitting `period_cycle_counts` is legitimate and must succeed. It is the
/// optional half of the pair, so it carries `serde(default)` where
/// `cycle_events` deliberately does not.
///
/// This is the shape Go actually sends most often: `wire_types.go` puts
/// `omitempty` on the field, which drops the key whenever the map is nil, and
/// a nil map is every first period. Without this test, stripping `default`
/// from the annotation leaves the whole suite green while breaking the most
/// common production call.
#[test]
fn board_calculate_accepts_absent_period_cycle_counts() {
    let mut worker = common::spawn_worker();
    load_board_test_plan(&mut worker);

    let request = format!(
        r#"{{"id":"bp-nocounts","op":"board_calculate_commissions","params":{{"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000002","cycle_events":[]}}}}"#,
        BP_STRUCTURE
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(
        resp.contains(r#""ok":true"#),
        "an absent period_cycle_counts must default to empty, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn board_calculate_pays_from_the_plan_when_the_held_board_has_no_settings() {
    let mut worker = common::spawn_worker();
    load_board_test_plan(&mut worker);
    let create = serde_json::json!({
        "id": "bs", "op": "create_board_plan",
        "params": {
            "structure": "held", "width": 2, "height": 2,
            "first_board_id": "aaaaaaaa-0000-0000-0000-000000000001",
            "timestamp": 0
        }
    });
    let resp = common::send_receive(&mut worker, &create.to_string());
    assert!(resp.contains(r#""ok":true"#), "create failed: {resp}");

    let request = serde_json::json!({
        "id": "pay", "op": "board_calculate_commissions",
        "params": {
            "structure": "held",
            "plan_structure_id": "5a000000-0000-4000-8000-000000000002",
            "cycle_events": [{
                "structure_id": "held",
                "board_id": "aaaaaaaa-0000-0000-0000-000000000001",
                "cycled_member": ROOT, "new_boards": [],
                "re_entry_board": null, "cycled_member_outcome": "finished"
            }],
            "period_cycle_counts": {}
        }
    });
    let resp = common::send_receive(&mut worker, &request.to_string());
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    let earnings = parsed["result"]["earnings"].as_array().expect(&resp);
    assert_eq!(earnings.len(), 1, "{resp}");
    assert_eq!(earnings[0]["dollar_amount"].as_f64(), Some(500.0), "{resp}");

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn board_calculate_pays_nothing_when_one_cycle_is_from_another_structure() {
    let mut worker = common::spawn_worker();
    load_board_test_plan(&mut worker);
    let mut pay = |structure_ids: &[&str]| {
        let events: Vec<serde_json::Value> = structure_ids
            .iter()
            .map(|id| {
                serde_json::json!({
                    "structure_id": id,
                    "board_id": "aaaaaaaa-0000-0000-0000-000000000001",
                    "cycled_member": ROOT, "new_boards": [],
                    "re_entry_board": null, "cycled_member_outcome": "finished"
                })
            })
            .collect();
        let request = serde_json::json!({
            "id": "pay", "op": "board_calculate_commissions",
            "params": {
                "structure": BP_STRUCTURE,
                "plan_structure_id": "5a000000-0000-4000-8000-000000000002",
                "cycle_events": events
            }
        });
        let resp = common::send_receive(&mut worker, &request.to_string());
        serde_json::from_str::<serde_json::Value>(&resp).unwrap()
    };

    let mixed = pay(&[BP_STRUCTURE, "another", BP_STRUCTURE]);
    let own = pay(&[BP_STRUCTURE, BP_STRUCTURE]);

    assert_eq!(mixed["ok"], false, "{mixed}");
    assert_eq!(
        mixed["error"]["code"], "CYCLE_STRUCTURE_MISMATCH",
        "{mixed}"
    );
    assert!(mixed.get("result").is_none(), "{mixed}");
    let earnings = own["result"]["earnings"].as_array().expect("earnings");
    assert_eq!(earnings.len(), 2, "{own}");
    assert!(
        earnings.iter().all(|e| e["dollar_amount"] == 500.0),
        "{own}"
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn board_calculate_writes_the_same_bytes_in_every_worker() {
    let events = (1..=4)
        .map(|i| {
            format!(
                r#"{{"structure_id":"{BP_STRUCTURE}","board_id":"00000000-0000-0000-0000-000000000010","cycled_member":"00000000-0000-0000-0000-00000000000{i}","new_boards":[],"re_entry_board":null,"cycled_member_outcome":"finished"}}"#
            )
        })
        .collect::<Vec<_>>()
        .join(",");
    let request = format!(
        r#"{{"id":"bp-bytes","op":"board_calculate_commissions","params":{{"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000002","cycle_events":[{}],"period_cycle_counts":{{}}}}}}"#,
        BP_STRUCTURE, events
    );
    let mut seen = std::collections::BTreeSet::new();
    // A fresh process per pass, so each pass gets fresh hash seeds.
    for _ in 0..8 {
        let mut worker = common::spawn_worker();
        load_board_test_plan(&mut worker);
        let resp = common::send_receive(&mut worker, &request);
        assert!(resp.contains(r#""ok":true"#), "calculate failed: {}", resp);
        seen.insert(resp);
        drop(worker.stdin.take());
        worker.wait().unwrap();
    }
    assert_eq!(seen.len(), 1, "distinct responses across workers: {seen:?}");
}

/// Omitting `cycle_events` altogether stays an error. This is the other half of
/// `board_calculate_accepts_null_collections`: widening null must not quietly
/// widen absent, or a caller that forgets the field gets a zero payout instead
/// of a complaint.
#[test]
fn board_calculate_still_requires_cycle_events() {
    let mut worker = common::spawn_worker();
    load_board_test_plan(&mut worker);

    let request = format!(
        r#"{{"id":"bp-noevents","op":"board_calculate_commissions","params":{{"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000002","period_cycle_counts":{{}}}}}}"#,
        BP_STRUCTURE
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(
        resp.contains(r#""ok":false"#) && resp.contains("INVALID_PARAMS"),
        "a missing cycle_events must still fail, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// The money path. A negative cycle_commission must be rejected at load_plan,
/// which is the only gate now that the handler sources config from the plan.
/// The request-scoped `config` param has since been deleted from the wire.
///
/// Asserts the rejection *message*, not just the code. `handle_load_plan`
/// returns INVALID_PLAN for a deserialize failure as well as a validation
/// failure (`handlers/common.rs:123-137`), so a code-only check would stay
/// green if the plan constant drifted and `check_non_negative` were never
/// reached. `load_plan_accepts_valid_board_plan` is the companion that proves
/// the unmutated constant loads.
#[test]
fn load_plan_rejects_board_cycle_commission_negative() {
    let mut worker = common::spawn_worker();

    let bad = BOARD_TEST_PLAN_JSON.replace(
        "\"cycle_commission\": 500.0",
        "\"cycle_commission\": -500.0",
    );
    assert!(
        bad.contains("\"cycle_commission\": -500.0"),
        "the cycle_commission replacement did not match; the plan constant changed shape"
    );

    let resp = send_load_plan(&mut worker, &bad);
    assert!(
        resp.contains(r#""ok":false"#) && resp.contains("INVALID_PLAN"),
        "expected INVALID_PLAN, got: {}",
        resp
    );
    assert!(
        resp.contains("cycle_commission") && resp.contains("must be non-negative"),
        "expected the board dollar-law gate to reject it, not a deserialize \
         failure or an unrelated check, got: {}",
        resp
    );

    // The rejected plan stored nothing, so this fresh worker still has no plan.
    // A failed load_plan does NOT clear a previously loaded plan; state.plan is
    // only assigned after validation passes. That is why this assertion is only
    // meaningful on a worker that never loaded a good plan.
    let request = format!(
        r#"{{"id":"bp-after-reject","op":"board_calculate_commissions","params":{{"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000002","cycle_events":[],"period_cycle_counts":{{}}}}}}"#,
        BP_STRUCTURE
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(
        resp.contains(r#""ok":false"#) && resp.contains("NO_PLAN"),
        "a rejected plan must leave nothing to calculate with, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn create_board_plan_rejects_a_zero_cascade_bound() {
    let mut worker = common::spawn_worker();
    let create = serde_json::json!({
        "id": "bp-zero", "op": "create_board_plan",
        "params": {
            "structure": "BPZero", "width": 2, "height": 1,
            "config": {
                "cycle_commission": 500.0, "re_entry_enabled": true,
                "re_entry_position": "bottom", "max_cycles_per_period": 4,
                "max_cascade_depth": 0, "stall_threshold_periods": 3,
                "inactive_compression": false
            },
            "timestamp": 0
        }
    });

    let resp = common::send_receive(&mut worker, &create.to_string());

    assert!(
        resp.contains(r#""ok":false"#)
            && resp.contains("INVALID_PARAMS")
            && resp.contains("expected a nonzero u32"),
        "expected INVALID_PARAMS naming the zero bound, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn load_plan_rejects_a_zero_cascade_bound() {
    let mut worker = common::spawn_worker();
    let bad = BOARD_TEST_PLAN_JSON.replace("\"max_cascade_depth\": 10", "\"max_cascade_depth\": 0");
    assert!(
        bad.contains("\"max_cascade_depth\": 0"),
        "the max_cascade_depth replacement did not match: the plan constant has no \"max_cascade_depth\": 10"
    );

    let resp = send_load_plan(&mut worker, &bad);

    assert!(
        resp.contains(r#""ok":false"#)
            && resp.contains("INVALID_PLAN")
            && resp.contains("expected a nonzero u32"),
        "expected INVALID_PLAN naming the zero bound, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// A request with the old `config` and no `structure` is refused.
#[test]
fn board_calculate_rejects_legacy_shape_without_structure() {
    let mut worker = common::spawn_worker();
    load_board_test_plan(&mut worker);

    let request = r#"{"id":"bp-legacy","op":"board_calculate_commissions","params":{"plan_structure_id":"5a000000-0000-4000-8000-000000000002","cycle_events":[],"period_cycle_counts":{},"config":{"cycle_commission":999999.0,"re_entry_enabled":true,"re_entry_position":"bottom","max_cycles_per_period":99,"max_cascade_depth":10,"stall_threshold_periods":3,"inactive_compression":false}}}"#;
    let resp = common::send_receive(&mut worker, request);
    assert!(
        resp.contains(r#""ok":false"#)
            && resp.contains("INVALID_PARAMS")
            && resp.contains("missing field `structure`"),
        "a request with no structure must be rejected, naming the missing \
         field, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// The hybrid shape: a valid structure alongside a hostile legacy config.
/// Catches the field being re-added **and honoured**.
///
/// Both hostile values differ from the plan's, and both are asserted. The
/// commission proves `cycle_commission` comes from the plan; the cap proves
/// `max_cycles_per_period` does too.
///
/// `config` has since been deleted from `Params`. This test still sends it,
/// and that is the point: nothing sets `deny_unknown_fields`, so the worker
/// ignores the stray field. If anyone adds `deny_unknown_fields`, this flips
/// to INVALID_PARAMS by design rather than as a regression.
#[test]
fn board_calculate_ignores_request_scoped_config() {
    let mut worker = common::spawn_worker();
    load_board_test_plan(&mut worker);

    // Plan says 500.0 and a cap of 3. Hostile config says 999999.0 and 99.
    // Four cycle events for one member: under the plan's cap of 3 the fourth
    // is capped and pays 0. Under the hostile cap of 99 it would pay.
    let hostile = r#""config":{"cycle_commission":999999.0,"re_entry_enabled":true,"re_entry_position":"bottom","max_cycles_per_period":99,"max_cascade_depth":10,"stall_threshold_periods":3,"inactive_compression":false},"#;
    let events = (0..4)
        .map(|_| {
            format!(
                r#"{{"structure_id":"{BP_STRUCTURE}","board_id":"00000000-0000-0000-0000-000000000010","cycled_member":"{}","new_boards":[],"re_entry_board":null,"cycled_member_outcome":"finished"}}"#,
                ROOT
            )
        })
        .collect::<Vec<_>>()
        .join(",");
    let request = format!(
        r#"{{"id":"bp-hybrid","op":"board_calculate_commissions","params":{{{}"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000002","cycle_events":[{}],"period_cycle_counts":{{}}}}}}"#,
        hostile, BP_STRUCTURE, events
    );
    let resp = common::send_receive(&mut worker, &request);
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert!(
        parsed["ok"].as_bool().unwrap_or(false),
        "legacy-shaped config must be ignored, not rejected, got: {}",
        resp
    );
    let earnings = parsed["result"]["earnings"].as_array().expect(&resp);
    assert_eq!(earnings.len(), 4, "expected four earnings, got: {}", resp);

    let first = number_text(&earnings[0]["dollar_amount"]);
    assert_eq!(first, "500", "first cycle dollar_amount in: {}", resp);

    // Pins the cap at exactly 3, not merely somewhere in 1..=3. The
    // fourth-cycle check alone stays green under a drifted cap of 1 or 2.
    let third = number_text(&earnings[2]["dollar_amount"]);
    assert_eq!(third, "500", "third cycle dollar_amount in: {}", resp);
    assert!(
        !earnings[2]["capped"].as_bool().expect(&resp),
        "third cycle capped flag in: {}",
        resp
    );

    let fourth = number_text(&earnings[3]["dollar_amount"]);
    assert_eq!(fourth, "0", "fourth cycle dollar_amount in: {}", resp);
    assert!(
        earnings[3]["capped"].as_bool().expect(&resp),
        "the fourth cycle should be capped under the plan's cap of 3, got: {}",
        resp
    );

    // Records that index is event order rather than leaving it implied.
    assert_eq!(
        earnings[3]["cycle_number"].as_u64().expect(&resp),
        4,
        "earnings must come back in event order, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// Catches the field being re-added **at all**, which is the leading indicator:
/// a field usually reappears unused before anything reads it. The value here is
/// a bare number, so if `Params` ever declares `config` again, at any struct
/// type, this request fails deserialization and this test goes red.
///
/// A scalar on purpose, not an object full of junk keys. `{"bogus":true}` also
/// fails today, but only because `BoardPlanConfig`'s fields lack defaults. Add
/// `#[serde(default)]` at the container level, a routine forward-compat edit,
/// and an object payload starts deserializing into a default config while this
/// guard stays green forever. No ordinary derive attribute makes a struct
/// accept a number.
///
/// Do not "improve" it into a realistic config either. A valid one would
/// deserialize cleanly, the payout would still be $500, and the guard would
/// silently stop working.
///
/// `board_calculate_ignores_request_scoped_config` is the other half, catching
/// re-added *and honoured*. The boundary of the pair runs along two axes. By
/// name: both send the literal key `config`, so an override re-added under
/// another name and honoured passes both. By type: this one needs the field to
/// be struct-typed, so a `config` returning as `serde_json::Value` swallows the
/// number and stays green. The honoured half still catches that.
#[test]
fn board_calculate_ignores_malformed_request_config() {
    let mut worker = common::spawn_worker();
    load_board_test_plan(&mut worker);

    // Deliberately un-deserializable at any struct type. Read the note above
    // before changing this.
    let bogus = r#""config":42,"#;
    let request = format!(
        r#"{{"id":"bp-bogus","op":"board_calculate_commissions","params":{{{}"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000002","cycle_events":[{{"structure_id":"{}","board_id":"00000000-0000-0000-0000-000000000010","cycled_member":"{}","new_boards":[],"re_entry_board":null,"cycled_member_outcome":"finished"}}],"period_cycle_counts":{{}}}}}}"#,
        bogus, BP_STRUCTURE, BP_STRUCTURE, ROOT
    );
    let resp = common::send_receive(&mut worker, &request);
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert!(
        parsed["ok"].as_bool().unwrap_or(false),
        "a malformed config must be ignored, not deserialized, got: {}",
        resp
    );
    let dollar = number_text(&parsed["result"]["earnings"][0]["dollar_amount"]);
    assert_eq!(dollar, "500", "dollar_amount in: {}", resp);

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn streamline_create_and_add_members() {
    let mut worker = common::spawn_worker();
    create_streamline(&mut worker);

    sl_add_member(&mut worker, "sl-add-1", SL_USER1, ROOT, 1001);
    sl_add_member(&mut worker, "sl-add-2", SL_USER2, SL_USER1, 1002);
    sl_add_member(&mut worker, "sl-add-3", SL_USER3, SL_USER1, 1003);

    // Verify list_streams shows 1 stream with 3 members.
    let resp = common::send_receive(
        &mut worker,
        &format!(
            r#"{{"id":"sl-list","op":"streamline_list_streams","params":{{"structure":"{}"}}}}"#,
            SL_STRUCTURE
        ),
    );
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert!(parsed["ok"].as_bool().unwrap());
    let streams = parsed["result"].as_array().unwrap();
    assert_eq!(streams.len(), 1);
    assert_eq!(streams[0]["member_count"].as_u64().unwrap(), 3);

    // Verify get_member shows user2's position.
    let resp = common::send_receive(
        &mut worker,
        &format!(
            r#"{{"id":"sl-member","op":"streamline_get_member","params":{{"structure":"{}","user_id":"{}"}}}}"#,
            SL_STRUCTURE, SL_USER2
        ),
    );
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert!(parsed["ok"].as_bool().unwrap());
    let streams = parsed["result"]["streams"].as_array().unwrap();
    assert_eq!(streams.len(), 1);
    assert_eq!(streams[0]["stream_id"].as_u64().unwrap(), 1);

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn streamline_expand_and_freeze() {
    let mut worker = common::spawn_worker();
    create_streamline(&mut worker);
    sl_add_member(&mut worker, "sl-add-1", SL_USER1, ROOT, 1001);

    // Expand to 3 streams.
    let resp = common::send_receive(
        &mut worker,
        &format!(
            r#"{{"id":"sl-expand","op":"streamline_expand_streams","params":{{"structure":"{}","user_id":"{}","total_allowed":3,"timestamp":1002}}}}"#,
            SL_STRUCTURE, SL_USER1
        ),
    );
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert!(parsed["ok"].as_bool().unwrap());
    let new_ids = parsed["result"]["new_stream_ids"].as_array().unwrap();
    assert_eq!(new_ids.len(), 2);

    // Freeze back to 1.
    let resp = common::send_receive(
        &mut worker,
        &format!(
            r#"{{"id":"sl-freeze","op":"streamline_update_allowance","params":{{"structure":"{}","user_id":"{}","total_allowed":1,"timestamp":2000}}}}"#,
            SL_STRUCTURE, SL_USER1
        ),
    );
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert!(parsed["ok"].as_bool().unwrap());
    let frozen = parsed["result"]["frozen"].as_array().unwrap();
    assert_eq!(frozen.len(), 2);

    // Verify stream 2 is frozen.
    let resp = common::send_receive(
        &mut worker,
        &format!(
            r#"{{"id":"sl-stream2","op":"streamline_get_stream","params":{{"structure":"{}","stream_id":2}}}}"#,
            SL_STRUCTURE
        ),
    );
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert!(parsed["ok"].as_bool().unwrap());
    assert!(parsed["result"]["frozen"].as_bool().unwrap());

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn create_streamline_refuses_a_bool_freeze_on_demotion() {
    let mut worker = common::spawn_worker();
    let resp = common::send_receive(
        &mut worker,
        r#"{"id":"c","op":"create_streamline","params":{"structure":"Bool","freeze_on_demotion":true,"timestamp":1000}}"#,
    );
    assert!(
        resp.contains(r#""ok":false"#) && resp.contains("INVALID_PARAMS"),
        "a bool freeze_on_demotion should be refused, got: {resp}"
    );
    assert!(
        resp.contains(
            r#"freeze_on_demotion is the boolean true; it takes \"freeze_owner\" or \"no_effect\""#
        ),
        "{resp}"
    );
    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn create_streamline_with_no_settings_makes_a_structure_with_no_streams() {
    let mut worker = common::spawn_worker();
    let resp = common::send_receive(
        &mut worker,
        r#"{"id":"c","op":"create_streamline","params":{"structure":"Bare"}}"#,
    );
    assert!(resp.contains(r#""ok":true"#), "create failed: {resp}");

    let data = take_snapshot_data(&mut worker, "Bare");
    assert!(data.get("config").is_none(), "{data}");
    assert_eq!(data["streams"], serde_json::json!({}), "{data}");
    assert_eq!(data["next_stream_id"], 1, "{data}");

    let resp = restore_under(&mut worker, "BareAgain", "streamline", data.clone());
    assert!(resp.contains(r#""ok":true"#), "restore failed: {resp}");
    assert_eq!(take_snapshot_data(&mut worker, "BareAgain"), data);

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn create_streamline_refuses_some_settings_and_names_them() {
    let mut worker = common::spawn_worker();
    let all = [
        ("assignment_mode", serde_json::json!("sponsor_stream")),
        ("enrollment_stream_choice", serde_json::json!(false)),
        ("freeze_on_demotion", serde_json::json!("freeze_owner")),
        ("timestamp", serde_json::json!(1000)),
    ];
    // Every subset except none and all.
    for mask in 1u8..15 {
        let mut params = serde_json::json!({"structure": "Part"});
        let (mut sent, mut missing) = (Vec::new(), Vec::new());
        for (i, (name, value)) in all.iter().enumerate() {
            if mask & (1 << i) != 0 {
                params[*name] = value.clone();
                sent.push(*name);
            } else {
                missing.push(*name);
            }
        }
        let req = serde_json::json!({"id": "c", "op": "create_streamline", "params": params});
        let resp = common::send_receive(&mut worker, &req.to_string());
        let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();

        assert_eq!(parsed["error"]["code"], "INVALID_PARAMS", "{resp}");
        assert_eq!(
            parsed["error"]["message"],
            format!(
                "create_streamline takes all four settings or none; with a value: {}; without a value: {}",
                sent.join(", "),
                missing.join(", ")
            ),
        );
    }
    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn create_streamline_counts_a_null_setting_as_not_sent() {
    let mut worker = common::spawn_worker();
    let resp = common::send_receive(
        &mut worker,
        r#"{"id":"c","op":"create_streamline","params":{"structure":"Nulls","assignment_mode":null,"enrollment_stream_choice":null,"freeze_on_demotion":null,"timestamp":null}}"#,
    );
    assert!(resp.contains(r#""ok":true"#), "create failed: {resp}");
    let data = take_snapshot_data(&mut worker, "Nulls");
    assert!(data.get("config").is_none(), "{data}");

    let resp = common::send_receive(
        &mut worker,
        r#"{"id":"c","op":"create_streamline","params":{"structure":"OneNull","assignment_mode":"sponsor_stream","enrollment_stream_choice":false,"freeze_on_demotion":"freeze_owner","timestamp":null}}"#,
    );
    assert!(resp.contains("INVALID_PARAMS"), "{resp}");
    assert!(resp.contains("; without a value: timestamp\""), "{resp}");

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn create_streamline_stores_each_assignment_mode() {
    let mut worker = common::spawn_worker();
    for mode in ["sponsor_stream", "round_robin"] {
        let req = serde_json::json!({"id": "c", "op": "create_streamline", "params": {
            "structure": mode, "assignment_mode": mode, "enrollment_stream_choice": false,
            "freeze_on_demotion": "freeze_owner", "timestamp": 1000
        }});
        let resp = common::send_receive(&mut worker, &req.to_string());
        assert!(resp.contains(r#""ok":true"#), "create failed: {resp}");

        let data = take_snapshot_data(&mut worker, mode);
        assert_eq!(data["config"]["assignment_mode"], mode, "{data}");
    }
    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn create_streamline_checks_the_name_then_the_group_then_the_mode() {
    let mut worker = common::spawn_worker();
    create_streamline_named(&mut worker, "Held");
    let before = take_snapshot_data(&mut worker, "Held");
    let some = serde_json::json!({"assignment_mode": "zzz"});
    let all = serde_json::json!({
        "assignment_mode": "zzz", "enrollment_stream_choice": false,
        "freeze_on_demotion": "freeze_owner", "timestamp": 1000
    });
    for (name, settings, code, message) in [
        (
            "Held",
            &some,
            "TREE_EXISTS",
            "structure 'Held' already exists",
        ),
        (
            "Free",
            &some,
            "INVALID_PARAMS",
            "create_streamline takes all four settings or none",
        ),
        (
            "Free",
            &all,
            "INVALID_PARAMS",
            "unknown assignment_mode: zzz",
        ),
    ] {
        let mut params = settings.clone();
        params["structure"] = serde_json::json!(name);
        let req = serde_json::json!({"id": "c", "op": "create_streamline", "params": params});
        let resp = common::send_receive(&mut worker, &req.to_string());
        let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();

        assert_eq!(parsed["error"]["code"], code, "{resp}");
        let found = parsed["error"]["message"].as_str().unwrap();
        assert!(found.starts_with(message), "{resp}");
    }
    assert_eq!(take_snapshot_data(&mut worker, "Held"), before);

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn restore_snapshot_refuses_a_bool_freeze_on_demotion() {
    let mut worker = common::spawn_worker();
    create_streamline(&mut worker);
    let mut data = take_snapshot_data(&mut worker, SL_STRUCTURE);
    data["config"]["freeze_on_demotion"] = serde_json::json!(true);
    let request = format!(
        r#"{{"id":"r","op":"restore_snapshot","params":{{"structure":"BoolRestore","format":2,"tree_type":"streamline","data":{data}}}}}"#
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(
        resp.contains(r#""ok":false"#) && resp.contains("INVALID_PARAMS"),
        "a bool in the snapshot config should be refused, got: {resp}"
    );
    assert!(
        resp.contains(
            r#"freeze_on_demotion is the boolean true; it takes \"freeze_owner\" or \"no_effect\""#
        ),
        "{resp}"
    );
    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn streamline_snapshot_round_trip() {
    let mut worker = common::spawn_worker();
    create_streamline(&mut worker);
    sl_add_member(&mut worker, "sl-add-1", SL_USER1, ROOT, 1001);
    sl_add_member(&mut worker, "sl-add-2", SL_USER2, SL_USER1, 1002);

    // Take snapshot.
    let resp = common::send_receive(
        &mut worker,
        &format!(
            r#"{{"id":"sl-snap","op":"take_snapshot","params":{{"structure":"{}"}}}}"#,
            SL_STRUCTURE
        ),
    );
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert!(parsed["ok"].as_bool().unwrap());
    assert_eq!(
        parsed["result"]["tree_type"].as_str().unwrap(),
        "streamline"
    );
    let snapshot_data = &parsed["result"]["data"];

    // Restore under a different name.
    let restore_name = "Restored";
    let restore_req = serde_json::json!({
        "id": "sl-restore",
        "op": "restore_snapshot",
        "params": {
            "structure": restore_name,
            "format": 2,
            "tree_type": "streamline",
            "data": snapshot_data,
        }
    });
    let resp = common::send_receive(&mut worker, &restore_req.to_string());
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert!(parsed["ok"].as_bool().unwrap(), "restore failed: {}", resp);

    // Verify the restored structure has the right member.
    let resp = common::send_receive(
        &mut worker,
        &format!(
            r#"{{"id":"sl-verify","op":"streamline_get_member","params":{{"structure":"{}","user_id":"{}"}}}}"#,
            restore_name, SL_USER2
        ),
    );
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert!(parsed["ok"].as_bool().unwrap());
    let streams = parsed["result"]["streams"].as_array().unwrap();
    assert_eq!(streams.len(), 1);

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// An empty `dynamic_compression` table is rejected at load time (HEU-612).
///
/// Asserts the *message*, not just the code. `handle_load_plan` returns
/// `INVALID_PLAN` for a deserialize failure too, so a code-only check would
/// stay green if the plan constant changed shape and this rule never ran. That
/// is not hypothetical: the contract fixture for this rule asserts only the
/// code, and renaming a plan field makes it pass while asserting nothing.
/// HEU-674 covers that at the harness level; this covers it here.
#[test]
fn load_plan_rejects_empty_compression_table() {
    let mut worker = common::spawn_worker();

    let plan = STREAMLINE_TEST_PLAN_JSON.replace(
        r#"[
                        { "level": 1, "min_rank": "member", "percent": 0.10 }
                    ]"#,
        "[]",
    );
    assert!(
        plan.contains(r#""dynamic_compression": []"#),
        "the level replacement did not match; the plan constant changed shape"
    );

    let resp = send_load_plan(&mut worker, &plan);
    assert!(
        resp.contains(r#""ok":false"#) && resp.contains("INVALID_PLAN"),
        "expected INVALID_PLAN, got: {}",
        resp
    );
    assert!(
        resp.contains("at least one level"),
        "expected the empty-table gate to reject it, not a deserialize failure \
         or an unrelated rule, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// A `commissionable_depth` below the declared level count is rejected at load
/// time (HEU-612). Same message-asserting rationale as its two siblings above.
#[test]
fn load_plan_rejects_depth_below_level_count() {
    let mut worker = common::spawn_worker();

    // Two levels at depth 1. Both mutations are needed: the constant declares
    // one level at depth 5, so dropping depth alone gives 1 >= 1 and passes.
    let plan = STREAMLINE_TEST_PLAN_JSON
        .replace(
            r#""commissionable_depth": 5"#,
            r#""commissionable_depth": 1"#,
        )
        .replace(
            r#"{ "level": 1, "min_rank": "member", "percent": 0.10 }"#,
            r#"{ "level": 1, "min_rank": "member", "percent": 0.10 },
                        { "level": 2, "min_rank": "member", "percent": 0.05 }"#,
        );
    assert!(
        plan.contains(r#""commissionable_depth": 1"#) && plan.contains(r#""level": 2"#),
        "the depth or level replacement did not match; the plan constant changed shape"
    );

    let resp = send_load_plan(&mut worker, &plan);
    assert!(
        resp.contains(r#""ok":false"#) && resp.contains("INVALID_PLAN"),
        "expected INVALID_PLAN, got: {}",
        resp
    );
    assert!(
        resp.contains("must be >= number of levels"),
        "expected the depth gate to reject it, not a deserialize failure or an \
         unrelated rule, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// A gap in `dynamic_compression` is rejected at load time, over the real
/// NDJSON seam (HEU-612). The calculator indexes its threshold vector by
/// declared level and the rate table is keyed the same way, so a gapped table
/// would otherwise pair one level's rate with another level's rank threshold.
///
/// Asserts the rejection *message*, not just the code, for the same reason
/// `load_plan_rejects_streamline_percent_out_of_range` does: `handle_load_plan`
/// returns `INVALID_PLAN` for a deserialize failure too, so a code-only check
/// would stay green if the contiguity gate were never reached.
#[test]
fn load_plan_rejects_gapped_compression_table() {
    let mut worker = common::spawn_worker();

    // Levels 1 and 3 with nothing at 2. The gate must reject this rather than
    // let the calculator pair level 2's rate with level 3's threshold.
    let plan = STREAMLINE_TEST_PLAN_JSON.replace(
        r#"{ "level": 1, "min_rank": "member", "percent": 0.10 }"#,
        r#"{ "level": 1, "min_rank": "member", "percent": 0.10 },
                        { "level": 3, "min_rank": "member", "percent": 0.05 }"#,
    );
    assert!(
        plan != STREAMLINE_TEST_PLAN_JSON,
        "the level replacement did not match; the plan constant changed shape"
    );

    let resp = send_load_plan(&mut worker, &plan);
    assert!(
        resp.contains(r#""ok":false"#) && resp.contains("INVALID_PLAN"),
        "expected INVALID_PLAN, got: {}",
        resp
    );
    assert!(
        resp.contains("contiguous ascending run"),
        "expected the contiguity gate to reject it, not a deserialize failure \
         or an unrelated rule, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn calculate_streamline_at_depth_255() {
    let mut worker = common::spawn_worker();

    // 255 levels at depth 255. The walk must stop at 255 rather than saturate
    // and keep paying every remaining ancestor at level 255 (HEU-612).
    let levels: Vec<String> = (1..=255u16)
        .map(|l| {
            format!(
                r#"{{ "level": {}, "min_rank": "member", "percent": 0.01 }}"#,
                l
            )
        })
        .collect();
    let plan = STREAMLINE_TEST_PLAN_JSON
        .replace(
            r#""commissionable_depth": 5"#,
            r#""commissionable_depth": 255"#,
        )
        .replace(
            r#"{ "level": 1, "min_rank": "member", "percent": 0.10 }"#,
            &levels.join(","),
        );
    assert!(
        plan.contains(r#""commissionable_depth": 255"#) && plan.contains(r#""level": 255"#),
        "the depth or level replacement did not match; the plan constant changed shape"
    );

    let resp = send_load_plan(&mut worker, &plan);
    assert!(
        resp.contains(r#""ok":true"#),
        "depth-255 plan should load: {}",
        resp
    );

    create_streamline(&mut worker);

    // 257 members: the source at position 257 has 256 ancestors, one more than
    // the depth limit. Under the old u8 counter all 256 earned.
    //
    // This has to be an integration test. `make_engine` in the streamline unit
    // tests takes `n_members: u8`, so 256 ancestors is unreachable from there.
    //
    // The bootstrap discards its sponsor argument, so 999 is arbitrary. It is a
    // high number for the same reason make_engine uses test_uuid(99): it reads
    // as "not one of the members".
    let uid = |i: u32| format!("00000000-0000-0000-0000-{:012}", i);
    for i in 1..=257u32 {
        let sponsor = if i == 1 { uid(999) } else { uid(i - 1) };
        sl_add_member(
            &mut worker,
            &format!("m-{i}"),
            &uid(i),
            &sponsor,
            1000 + i as i64,
        );
    }

    let snapshots: Vec<String> = (1..=257u32)
        .map(|i| {
            format!(
                r#""{}":{{"rank":"member","personal_volume":100.0,"status":"active","has_order_in_period":true}}"#,
                uid(i)
            )
        })
        .collect();
    let request = format!(
        r#"{{"id":"sl-255","op":"calculate_streamline","params":{{"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{{{}}},"volume":[{{"source_id":"{}","cv_amount":100.0}}]}}}}"#,
        SL_STRUCTURE,
        snapshots.join(","),
        uid(257)
    );
    let resp = common::send_receive(&mut worker, &request);
    let parsed: serde_json::Value = serde_json::from_str(&resp).expect(&resp);
    assert_eq!(parsed["ok"], serde_json::json!(true), "got: {}", resp);
    let earnings = parsed["result"]["earnings"]
        .as_array()
        .unwrap_or_else(|| panic!("expected an earnings array, got: {resp}"));

    // Assert the whole walk, not just its length. A count of 255 with a max
    // level of 255 also survives an off-by-one in upline collection, or 254
    // earnings at level 1 plus one at level 255.
    assert_eq!(earnings.len(), 255, "walk must stop at level 255");

    let mut levels_paid: Vec<u64> = earnings
        .iter()
        .map(|e| e["level"].as_u64().expect(&resp))
        .collect();
    levels_paid.sort_unstable();
    assert_eq!(
        levels_paid,
        (1..=255u64).collect::<Vec<_>>(),
        "levels must be exactly 1..=255 with no duplicates"
    );

    // Level N pays the ancestor N positions above the source, so level 1 is
    // member 256 and level 255 is member 2. Member 1 owns the stream and sits
    // one past the depth limit, so it earns nothing.
    let earner_at = |lvl: u64| -> String {
        let earning = earnings
            .iter()
            .find(|e| e["level"].as_u64() == Some(lvl))
            .unwrap_or_else(|| panic!("no earning at level {lvl}, got: {resp}"));
        earning["earner_id"]
            .as_str()
            .unwrap_or_else(|| panic!("earning at level {lvl} has no earner_id: {resp}"))
            .to_string()
    };
    assert_eq!(earner_at(1), uid(256));
    assert_eq!(earner_at(255), uid(2));

    let total = Dec::sum(earnings.iter().map(|e| {
        number_text(&e["dollar_amount"])
            .parse::<Dec>()
            .expect(&resp)
    }))
    .unwrap();
    assert_eq!(
        total,
        "255".parse::<Dec>().unwrap(),
        "each of 255 levels pays exactly 1.00"
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// The HEU-517 gate rejects an out-of-range streamline percent at load time.
/// HEU-583 makes `calculate_streamline` resolve its config from the loaded plan
/// rather than from request params, at which point this gate is the only thing
/// standing between a bad percent and a payout. Pinned before that change so the
/// guard is already in place when the handler stops validating.
///
/// Asserts the rejection *message*, not just the code. `handle_load_plan`
/// returns `INVALID_PLAN` for a deserialize failure as well as a validation
/// failure, so a code-only check would stay green if a schema change broke the
/// plan constant and the fraction gate were never reached.
#[test]
fn load_plan_rejects_streamline_percent_out_of_range() {
    let mut worker = common::spawn_worker();

    let bad = STREAMLINE_TEST_PLAN_JSON.replace("\"percent\": 0.10", "\"percent\": 5.0");
    assert!(
        bad.contains("\"percent\": 5.0"),
        "the percent replacement did not match; the plan constant changed shape"
    );

    let resp = send_load_plan(&mut worker, &bad);
    assert!(
        resp.contains(r#""ok":false"#) && resp.contains("INVALID_PLAN"),
        "expected INVALID_PLAN, got: {}",
        resp
    );
    assert!(
        resp.contains("dynamic_compression") && resp.contains("must be a fraction"),
        "expected the streamline fraction gate to reject it, not a deserialize \
         failure or an unrelated fraction check, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// Companion to the rejection test above. Proves `STREAMLINE_TEST_PLAN_JSON` is
/// otherwise valid, so that rejection comes from the mutated percent and not
/// from drift in the constant. Mirrors `load_plan_accepts_valid_baseline_plan`,
/// which does the same job for `TEST_PLAN_JSON`.
#[test]
fn load_plan_accepts_valid_streamline_plan() {
    let mut worker = common::spawn_worker();
    let resp = send_load_plan(&mut worker, STREAMLINE_TEST_PLAN_JSON);
    assert!(
        resp.contains(r#""ok":true"#),
        "streamline plan should load: {}",
        resp
    );
    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// A plan in which two structures share a name is refused as `INVALID_PLAN`,
/// including when the two are of different types.
#[test]
fn load_plan_rejects_duplicate_structure_names() {
    let mut worker = common::spawn_worker();

    // Built by editing the parsed plan rather than by string replacement, which
    // the sibling gate tests use. `"structures": [` also matches the empty
    // `qualification.structures` array on every rank, so a textual insert lands
    // in two places.
    let duplicate_unilevel: serde_json::Value = serde_json::from_str(
        r#"{
            "type": "unilevel",
            "config": {
                "id": "5a000000-0000-4000-8000-000000000003",
                "name": "TestStreamline",
                "level_commission": {
                    "broad_commission_percent": 0.40,
                    "volume_to_dollar_multiplier": null,
                    "commissionable_depth": 3,
                    "rate_table": { "member": { "1": 0.05 } }
                },
                "compression": null
            }
        }"#,
    )
    .unwrap();
    let mut plan: serde_json::Value = serde_json::from_str(STREAMLINE_TEST_PLAN_JSON).unwrap();
    let structures = plan["structures"]
        .as_array_mut()
        .expect("the plan constant changed shape: structures is not an array");
    structures.push(duplicate_unilevel);
    let names: Vec<&str> = structures
        .iter()
        .map(|s| s["config"]["name"].as_str().unwrap())
        .collect();
    assert_eq!(
        names,
        vec!["TestStreamline", "TestUnilevel", "TestStreamline"],
        "the plan should hold three structures, two of them sharing one name"
    );
    let bad = plan.to_string();

    let resp = send_load_plan(&mut worker, &bad);
    assert!(
        resp.contains(r#""ok":false"#) && resp.contains("INVALID_PLAN"),
        "expected INVALID_PLAN, got: {}",
        resp
    );
    assert!(
        resp.contains("duplicate structure name") && resp.contains("TestStreamline"),
        "expected the duplicate-name gate to reject it, not a deserialize failure \
         or an unrelated check, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// T5: no plan loaded at all. `require_plan` is the first thing the handler does.
#[test]
fn calculate_streamline_without_plan_returns_no_plan() {
    let mut worker = common::spawn_worker();
    create_streamline(&mut worker);

    let params = format!(
        r#"{{"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{{}},"volume":[]}}"#,
        SL_STRUCTURE
    );
    let request = format!(
        r#"{{"id":"calc-sl-np","op":"calculate_streamline","params":{}}}"#,
        params
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(
        resp.contains(r#""ok":false"#),
        "expected failure, got: {}",
        resp
    );
    assert!(resp.contains("NO_PLAN"), "expected NO_PLAN, got: {}", resp);

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// T2: a failed load stores nothing, so the following calculate sees no plan.
/// Runs in a fresh worker: `handle_load_plan` writes `state.plan` only on
/// success, so a reused worker with an earlier valid plan would not show
/// `NO_PLAN` here.
#[test]
fn calculate_streamline_after_rejected_plan_returns_no_plan() {
    let mut worker = common::spawn_worker();

    let bad = STREAMLINE_TEST_PLAN_JSON.replace("\"percent\": 0.10", "\"percent\": 5.0");
    let load_resp = send_load_plan(&mut worker, &bad);
    assert!(
        load_resp.contains("INVALID_PLAN"),
        "expected the load to be rejected, got: {}",
        load_resp
    );

    create_streamline(&mut worker);
    let params = format!(
        r#"{{"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{{}},"volume":[]}}"#,
        SL_STRUCTURE
    );
    let request = format!(
        r#"{{"id":"calc-sl-rej","op":"calculate_streamline","params":{}}}"#,
        params
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(
        resp.contains(r#""ok":false"#),
        "expected failure, got: {}",
        resp
    );
    assert!(
        resp.contains("NO_PLAN"),
        "an out-of-range percent must not reach the calculator, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// T3: the happy path. Config comes from the loaded plan, not the request.
#[test]
fn calculate_streamline_uses_the_loaded_plan_structure() {
    let mut worker = common::spawn_worker();
    load_streamline_test_plan(&mut worker);
    create_streamline(&mut worker);
    // ROOT is not a stream member, so SL_USER1 becomes the stream root and
    // SL_USER2 sits one level below it. Same shape the other streamline tests
    // use (streamline_create_and_add_members).
    sl_add_member(&mut worker, "sl-m1", SL_USER1, ROOT, 1001);
    sl_add_member(&mut worker, "sl-m2", SL_USER2, SL_USER1, 1002);

    let params = format!(
        r#"{{"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{{"{}":{{"rank":"member","personal_volume":100.0,"status":"active","has_order_in_period":true}},"{}":{{"rank":"member","personal_volume":100.0,"status":"active","has_order_in_period":true}}}},"volume":[{{"source_id":"{}","cv_amount":100.0}}]}}"#,
        SL_STRUCTURE, SL_USER1, SL_USER2, SL_USER2
    );
    let request = format!(
        r#"{{"id":"calc-sl-ok","op":"calculate_streamline","params":{}}}"#,
        params
    );
    let resp = common::send_receive(&mut worker, &request);
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert!(
        parsed["ok"].as_bool().unwrap_or(false),
        "expected success, got: {}",
        resp
    );
    // Assert the whole earning, not just that some field contains "10.0" —
    // a `contains` check prefix-matches 10.05 and would not notice a spurious
    // second earning alongside the correct one.
    // `.expect(&resp)` rather than `.unwrap()` throughout: a bare unwrap fires
    // before assert_eq! formats its message, so a renamed field would panic
    // with "called Option::unwrap() on a None value" and the response body —
    // the only useful part — would never print.
    let earnings = parsed["result"]["earnings"].as_array().expect(&resp);
    assert_eq!(
        earnings.len(),
        1,
        "expected exactly one earning, got: {}",
        resp
    );
    assert_eq!(earnings[0]["earner_id"].as_str().expect(&resp), SL_USER1);
    assert_eq!(earnings[0]["source_id"].as_str().expect(&resp), SL_USER2);
    assert_eq!(earnings[0]["level"].as_u64().expect(&resp), 1);
    // 100 CV * 1.0 multiplier * 0.10 level-1 percent = 10.0.
    let dollar = number_text(&earnings[0]["dollar_amount"]);
    assert_eq!(dollar, "10", "dollar_amount in: {}", resp);

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// The regression guard for the HEU-583 vulnerability itself.
///
/// Sends the legacy wire shape — the request still carrying `plan` and a
/// `structure_config` whose percent is 500% — and asserts the payout still comes
/// from the loaded plan. That is the shape the Go client sent before HEU-583,
/// and since the worker sets no `deny_unknown_fields`, nothing stops a
/// hand-rolled or third-party client from sending it again. Nothing else in this
/// suite would catch a regression: if someone re-adds `structure_config` to
/// `Params` or flattens it back in, every other streamline test stays green and
/// only this one fails.
///
/// The two halves of the payload catch different regressions, so keep both:
///
/// - `structure_config` is *valid*, so it catches a field re-added **and
///   honoured** — the calculation would pay 500000.0 instead of 10.0.
/// - `plan` is deliberately **bogus** (`{"bogus":true}`), so it catches a field
///   re-added **at all**: deserializing it into `CompensationPlan` fails and the
///   request is rejected outright. That is the leading indicator, since a field
///   usually reappears unused before anything reads it.
///
/// Do not "improve" the bogus plan into a realistic one. A valid plan would
/// deserialize cleanly, the payout would still be $10, and the second half of
/// this guard would silently stop working.
#[test]
fn calculate_streamline_ignores_request_scoped_config() {
    let mut worker = common::spawn_worker();
    load_streamline_test_plan(&mut worker);
    create_streamline(&mut worker);
    sl_add_member(&mut worker, "sl-m1", SL_USER1, ROOT, 1001);
    sl_add_member(&mut worker, "sl-m2", SL_USER2, SL_USER1, 1002);

    // percent 5.0 and a 1000x multiplier: if either were honoured the payout
    // would be wildly larger than the plan's $10.
    let hostile_config = r#""structure_config":{"name":"TestStreamline","streamline_commission":{"volume_to_dollar_multiplier":1000.0,"commissionable_depth":5,"dynamic_compression":[{"level":1,"min_rank":"member","percent":5.0}],"streams":null}},"plan":{"bogus":true},"#;
    let params = format!(
        r#"{{{}"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{{"{}":{{"rank":"member","personal_volume":100.0,"status":"active","has_order_in_period":true}},"{}":{{"rank":"member","personal_volume":100.0,"status":"active","has_order_in_period":true}}}},"volume":[{{"source_id":"{}","cv_amount":100.0}}]}}"#,
        hostile_config, SL_STRUCTURE, SL_USER1, SL_USER2, SL_USER2
    );
    let request = format!(
        r#"{{"id":"calc-sl-legacy","op":"calculate_streamline","params":{}}}"#,
        params
    );
    let resp = common::send_receive(&mut worker, &request);
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert!(
        parsed["ok"].as_bool().unwrap_or(false),
        "legacy-shaped params must be ignored, not rejected, got: {}",
        resp
    );
    let earnings = parsed["result"]["earnings"].as_array().expect(&resp);
    assert_eq!(
        earnings.len(),
        1,
        "expected exactly one earning, got: {}",
        resp
    );
    let dollar = number_text(&earnings[0]["dollar_amount"]);
    assert_eq!(dollar, "10", "dollar_amount in: {}", resp);

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// A nil Go collection marshals to `null`, not `{}` or `[]`, and a null
/// `volume` must read as empty rather than being rejected.
///
/// The stream is populated, so an empty result is caused by the null volume
/// rather than by an empty structure.
///
/// The Go twin is `TestEngineClient_CalculateStreamline_NilCollections`.
#[test]
fn calculate_streamline_accepts_a_null_volume() {
    let mut worker = common::spawn_worker();
    load_streamline_test_plan(&mut worker);
    create_streamline(&mut worker);
    sl_add_member(&mut worker, "sl-m1", SL_USER1, ROOT, 1001);
    sl_add_member(&mut worker, "sl-m2", SL_USER2, SL_USER1, 1002);

    let request = format!(
        r#"{{"id":"sl-null","op":"calculate_streamline","params":{{"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{},"volume":null}}}}"#,
        SL_STRUCTURE,
        streamline_snapshots_json()
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(
        resp.contains(r#""ok":true"#),
        "a null volume must read as empty, got: {}",
        resp
    );
    assert!(
        resp.contains(r#""earnings":[]"#),
        "no volume means no earnings, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// Omitting `snapshots` stays an error. A null map reads as empty. An absent
/// field does not.
#[test]
fn calculate_streamline_still_requires_snapshots() {
    let mut worker = common::spawn_worker();
    load_streamline_test_plan(&mut worker);
    create_streamline(&mut worker);
    sl_add_member(&mut worker, "sl-m1", SL_USER1, ROOT, 1001);

    let request = format!(
        r#"{{"id":"sl-nosnap","op":"calculate_streamline","params":{{"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000001","volume":[]}}}}"#,
        SL_STRUCTURE
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(
        resp.contains(r#""ok":false"#) && resp.contains("INVALID_PARAMS"),
        "a missing snapshots must still fail, got: {}",
        resp
    );
    assert!(
        resp.contains("missing field") && resp.contains("snapshots"),
        "the error should be a missing-field error naming snapshots, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// A null snapshot map reads as empty, and a populated engine then refuses it.
#[test]
fn calculate_streamline_refuses_null_snapshots_for_a_populated_engine() {
    let mut worker = common::spawn_worker();
    load_streamline_test_plan(&mut worker);
    create_streamline(&mut worker);
    sl_add_member(&mut worker, "sl-m1", SL_USER1, ROOT, 1001);
    sl_add_member(&mut worker, "sl-m2", SL_USER2, SL_USER1, 1002);

    let request = format!(
        r#"{{"id":"sl-null-snap","op":"calculate_streamline","params":{{"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":null,"volume":[]}}}}"#,
        SL_STRUCTURE
    );
    let resp = common::send_receive(&mut worker, &request);
    assert_refuses_missing_snapshot(&resp, SL_USER1);

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// Omitting `volume` stays an error. The mirror of
/// `calculate_streamline_still_requires_snapshots` — one guard per required
/// field, so adding `default` to either one fails loudly.
#[test]
fn calculate_streamline_still_requires_volume() {
    let mut worker = common::spawn_worker();
    load_streamline_test_plan(&mut worker);
    create_streamline(&mut worker);
    sl_add_member(&mut worker, "sl-m1", SL_USER1, ROOT, 1001);

    let request = format!(
        r#"{{"id":"sl-novol","op":"calculate_streamline","params":{{"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{{}}}}}}"#,
        SL_STRUCTURE
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(
        resp.contains(r#""ok":false"#) && resp.contains("INVALID_PARAMS"),
        "a missing volume must still fail, got: {}",
        resp
    );
    assert!(
        resp.contains("missing field") && resp.contains("volume"),
        "the error should be a missing-field error naming volume, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// A plan structure whose streamline the worker does not hold is refused as
/// `STRUCTURE_NOT_FOUND`.
#[test]
fn calculate_streamline_without_engine_returns_not_found() {
    let mut worker = common::spawn_worker();
    load_streamline_test_plan(&mut worker);
    // Deliberately no create_streamline.

    let params = format!(
        r#"{{"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{{}},"volume":[]}}"#,
        SL_STRUCTURE
    );
    let request = format!(
        r#"{{"id":"calc-sl-noengine","op":"calculate_streamline","params":{}}}"#,
        params
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(
        resp.contains(r#""ok":false"#),
        "expected failure, got: {}",
        resp
    );
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert_eq!(parsed["error"]["code"], "STRUCTURE_NOT_FOUND", "{resp}");
    assert!(
        resp.contains(&format!("structure '{}' not found", SL_STRUCTURE)),
        "expected the get_streamline_ref miss message, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// When the worker does not hold the structure and the plan does not have the
/// ID, the refusal is about the structure.
#[test]
fn calculate_streamline_both_lookups_miss_reports_the_engine() {
    let mut worker = common::spawn_worker();
    load_streamline_test_plan(&mut worker);
    let params = r#"{"structure":"Nowhere","plan_structure_id":"5a000000-0000-4000-8000-0000000000ff","snapshots":{},"volume":[]}"#;
    let request = format!(
        r#"{{"id":"calc-sl-both","op":"calculate_streamline","params":{}}}"#,
        params
    );
    let resp = common::send_receive(&mut worker, &request);
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert_eq!(parsed["error"]["code"], "STRUCTURE_NOT_FOUND", "{resp}");
    assert_eq!(
        parsed["error"]["message"], "structure 'Nowhere' not found",
        "{resp}"
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// Minimal plan for `evaluate_ranks` integration tests. The base rank
/// "associate" requires nothing. "silver" requires PV=50 inside structure
/// "Test".
const RANK_TEST_PLAN_JSON: &str = r#"{
    "name": "RankTest",
    "version": 2,
    "structures": [
        {"type": "unilevel", "config": {
            "id": "5a000000-0000-4000-8000-000000000001",
            "name": "Test",
            "level_commission": {
                "broad_commission_percent": 0.4,
                "volume_to_dollar_multiplier": null,
                "commissionable_depth": 3,
                "rate_table": {"associate": {"1": 0.05}}
            },
            "compression": null
        }}
    ],
    "period": {"length": "month", "start_date": "2026-03-01", "payout_lag_days": 14},
    "volume": {"inhibit_signup_volume": false, "base_currency": "USD", "volume_to_dollar_multiplier": 1.0, "deduct_qualifying_volume": false},
    "ranks": [
        {"name": "associate", "ordinal": 1,
         "qualification": {"structures": [{"structure": "Test", "personal_volume": 0.0, "group_volume": 0.0, "max_group_volume_per_leg": 1e12, "min_retail_volume": 0.0, "distributor_count": null}], "required_products": []},
         "qualified_structures": ["Test"],
         "demotion_policy": "promotion_only"},
        {"name": "silver", "ordinal": 2,
         "qualification": {"structures": [{"structure": "Test", "personal_volume": 50.0, "group_volume": 0.0, "max_group_volume_per_leg": 1e12, "min_retail_volume": 0.0, "distributor_count": null}], "required_products": []},
         "qualified_structures": ["Test"],
         "demotion_policy": "promotion_only"}
    ],
    "rank_tracking": {"track_achieved_rank": false},
    "rank_features": {"constraints_enabled": false, "overrides_enabled": false},
    "commission_eligibility": {"min_personal_volume": 0.0, "require_order_in_period": false, "eligible_statuses": [], "active_leg_tiers": []},
    "bonuses": {"matching": null, "sponsor": null, "fast_start": null, "rank_advancement": null, "leadership_development": null, "infinity": null, "lifestyle": null, "pool": null, "matrix_completion": null, "position": null, "board_cycling": null},
    "payout": {"base_currency": "USD", "minimum_amount": 50.0, "split_payouts_enabled": true, "methods": [{"type": "bank_transfer", "fee": 0.0}]},
    "caps": {"per_distributor_per_period": null, "company_payout_cap_percent": 0.42, "cap_enforcement": "pro_rata", "clawback_on_refund": false},
    "placement": {"donated_placement": null, "holding_tank": null, "binary_placement": null}
}"#;

#[test]
fn evaluate_ranks_returns_the_base_rank_for_a_zero_pv_distributor() {
    let mut child = common::spawn_worker();

    // The wire protocol sends one JSON object per line. Minify the plan JSON
    // so embedded newlines don't fragment the request.
    let minified_plan: String = RANK_TEST_PLAN_JSON
        .lines()
        .map(|l| l.trim())
        .collect::<Vec<_>>()
        .join("");
    let resp = common::send_receive(
        &mut child,
        &format!(
            r#"{{"id":"1","op":"load_plan","params":{}}}"#,
            minified_plan
        ),
    );
    assert!(resp.contains(r#""ok":true"#), "load_plan failed: {}", resp);

    create_tree(&mut child, "Test");
    seed(&mut child, "Test", &[root_step(ROOT, 100)]);

    let req = format!(
        r#"{{"id":"3","op":"evaluate_ranks","params":{{"structures":{{"5a000000-0000-4000-8000-000000000001":"Test"}},"distributors":{{"{}":{{"personal_volume":0.0,"retail_volume":0.0,"status":"active","has_order_in_period":false,"active_products":[]}}}},"volume_sources":[]}}}}"#,
        ROOT
    );
    let resp = common::send_receive(&mut child, &req);
    // Parse structurally so future fields with "kind" in their name can't
    // false-positive a substring match.
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert_eq!(
        parsed["ok"].as_bool(),
        Some(true),
        "evaluate_ranks failed: {}",
        resp
    );
    assert_eq!(
        parsed["result"]["ranks"][ROOT],
        serde_json::json!({"kind": "qualified", "rank": "associate", "ordinal": 1}),
        "expected the base rank for ROOT, got: {}",
        resp
    );

    drop(child.stdin.take());
    child.wait().unwrap();
}

#[test]
fn evaluate_ranks_returns_structure_not_found_when_tree_missing() {
    let mut child = common::spawn_worker();

    let minified_plan: String = RANK_TEST_PLAN_JSON
        .lines()
        .map(|l| l.trim())
        .collect::<Vec<_>>()
        .join("");
    let resp = common::send_receive(
        &mut child,
        &format!(
            r#"{{"id":"1","op":"load_plan","params":{}}}"#,
            minified_plan
        ),
    );
    assert!(resp.contains(r#""ok":true"#), "load_plan failed: {}", resp);

    create_tree(&mut child, "Test");
    seed(&mut child, "Test", &[root_step(ROOT, 100)]);

    let req = format!(
        r#"{{"id":"2","op":"evaluate_ranks","params":{{"structures":{{"5a000000-0000-4000-8000-000000000001":"absent"}},"distributors":{{"{}":{{"personal_volume":0.0,"retail_volume":0.0,"status":"active","has_order_in_period":false,"active_products":[]}}}},"volume_sources":[]}}}}"#,
        ROOT
    );
    let resp = common::send_receive(&mut child, &req);
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert_eq!(
        parsed["ok"].as_bool(),
        Some(false),
        "expected ok=false, got: {}",
        resp
    );
    assert_eq!(
        parsed["error"]["code"], "STRUCTURE_NOT_FOUND",
        "expected STRUCTURE_NOT_FOUND error code, got: {}",
        resp
    );
    assert_eq!(
        parsed["error"]["message"], "structure 'absent' not found, for plan structure 'Test'",
        "got: {}",
        resp
    );

    drop(child.stdin.take());
    child.wait().unwrap();
}

/// Returns the `evaluate_ranks` reply after loading the rank test plan and
/// sending `create`. The request maps the plan's structure to "held".
fn evaluate_ranks_with_held_structure(create: serde_json::Value) -> serde_json::Value {
    let mut child = common::spawn_worker();
    let resp = send_load_plan(&mut child, RANK_TEST_PLAN_JSON);
    assert!(resp.contains(r#""ok":true"#), "load_plan failed: {}", resp);
    let resp = common::send_receive(&mut child, &create.to_string());
    assert!(resp.contains(r#""ok":true"#), "create failed: {}", resp);

    let req = format!(
        r#"{{"id":"ev","op":"evaluate_ranks","params":{{"structures":{{"5a000000-0000-4000-8000-000000000001":"held"}},"distributors":{{"{}":{{"personal_volume":0.0,"retail_volume":0.0,"status":"active","has_order_in_period":false,"active_products":[]}}}},"volume_sources":[]}}}}"#,
        ROOT
    );
    let resp = common::send_receive(&mut child, &req);
    drop(child.stdin.take());
    child.wait().unwrap();
    serde_json::from_str(&resp).unwrap()
}

#[test]
fn evaluate_ranks_refuses_a_held_board_plan_as_unsupported() {
    let parsed = evaluate_ranks_with_held_structure(serde_json::json!({
        "id": "bp", "op": "create_board_plan",
        "params": {
            "structure": "held", "width": 2, "height": 2,
            "config": {
                "cycle_commission": 500.0, "re_entry_enabled": true,
                "re_entry_position": "bottom", "max_cycles_per_period": 4,
                "max_cascade_depth": 10, "stall_threshold_periods": 3,
                "inactive_compression": false
            },
            "timestamp": 0
        }
    }));
    assert_eq!(parsed["ok"], false, "got: {}", parsed);
    assert_eq!(parsed["error"]["code"], "UNSUPPORTED_OP", "got: {}", parsed);
    assert_eq!(
        parsed["error"]["message"],
        "rank ladder references structure 'Test', held as 'held', a board plan structure, which rank evaluation does not support",
        "got: {}",
        parsed
    );
}

#[test]
fn evaluate_ranks_refuses_a_held_board_with_no_settings_as_unsupported() {
    let parsed = evaluate_ranks_with_held_structure(serde_json::json!({
        "id": "bs", "op": "create_board_plan",
        "params": {
            "structure": "held", "width": 2, "height": 2,
            "first_board_id": "aaaaaaaa-0000-0000-0000-000000000001",
            "timestamp": 0
        }
    }));
    assert_eq!(parsed["ok"], false, "got: {}", parsed);
    assert_eq!(parsed["error"]["code"], "UNSUPPORTED_OP", "got: {}", parsed);
    assert_eq!(
        parsed["error"]["message"],
        "rank ladder references structure 'Test', held as 'held', a board plan structure, which rank evaluation does not support",
        "got: {}",
        parsed
    );
}

#[test]
fn evaluate_ranks_refuses_a_held_streamline_as_unsupported() {
    let parsed = evaluate_ranks_with_held_structure(serde_json::json!({
        "id": "sl", "op": "create_streamline",
        "params": {
            "structure": "held", "assignment_mode": "sponsor_stream",
            "enrollment_stream_choice": false,
            "freeze_on_demotion": "no_effect", "timestamp": 1000
        }
    }));
    assert_eq!(parsed["ok"], false, "got: {}", parsed);
    assert_eq!(parsed["error"]["code"], "UNSUPPORTED_OP", "got: {}", parsed);
    assert_eq!(
        parsed["error"]["message"],
        "rank ladder references structure 'Test', held as 'held', a streamline structure, which rank evaluation does not support",
        "got: {}",
        parsed
    );
}

/// Sends `create`, then asserts every navigation op on structure "Held"
/// answers UNSUPPORTED_OP with `expected`.
fn assert_navigation_refused(create: serde_json::Value, expected: &str) {
    let mut child = common::spawn_worker();
    let resp = common::send_receive(&mut child, &create.to_string());
    assert!(resp.contains(r#""ok":true"#), "create failed: {}", resp);

    let ops = [
        ("get_parent", serde_json::json!({})),
        ("get_children", serde_json::json!({})),
        ("get_upline", serde_json::json!({"depth": 1})),
        ("get_downline", serde_json::json!({"depth": 1})),
        ("get_position", serde_json::json!({})),
        ("is_descendant_of", serde_json::json!({"ancestor_id": ROOT})),
        ("get_sponsor", serde_json::json!({})),
        ("get_sponsor_upline", serde_json::json!({"depth": 1})),
        ("get_sponsored", serde_json::json!({})),
    ];
    for (op, extra) in ops {
        let mut params = serde_json::json!({"structure": "Held", "user_id": ROOT});
        for (k, v) in extra.as_object().unwrap() {
            params[k] = v.clone();
        }
        let req = serde_json::json!({"id": op, "op": op, "params": params});
        let resp = common::send_receive(&mut child, &req.to_string());
        let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
        assert_eq!(
            parsed["error"]["code"], "UNSUPPORTED_OP",
            "{}: {}",
            op, resp
        );
        assert_eq!(parsed["error"]["message"], expected, "{}: {}", op, resp);
    }

    drop(child.stdin.take());
    child.wait().unwrap();
}

#[test]
fn navigation_on_a_board_plan_names_its_type() {
    assert_navigation_refused(
        serde_json::json!({
            "id": "bp", "op": "create_board_plan",
            "params": {
                "structure": "Held", "width": 2, "height": 2,
                "config": {
                    "cycle_commission": 500.0, "re_entry_enabled": true,
                    "re_entry_position": "bottom", "max_cycles_per_period": 4,
                    "max_cascade_depth": 10, "stall_threshold_periods": 3,
                    "inactive_compression": false
                },
                "timestamp": 0
            }
        }),
        "operation not supported for board plan structures",
    );
}

#[test]
fn navigation_on_a_streamline_names_its_type() {
    assert_navigation_refused(
        serde_json::json!({
            "id": "sl", "op": "create_streamline",
            "params": {
                "structure": "Held", "assignment_mode": "sponsor_stream",
                "enrollment_stream_choice": false,
                "freeze_on_demotion": "no_effect", "timestamp": 1000
            }
        }),
        "operation not supported for streamline structures",
    );
}

#[test]
fn load_plan_refuses_a_base_rank_with_a_requirement() {
    let mut child = common::spawn_worker();
    let plan =
        RANK_TEST_PLAN_JSON.replacen(r#""personal_volume": 0.0"#, r#""personal_volume": 50.0"#, 1);

    let resp = send_load_plan(&mut child, &plan);

    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert_eq!(
        parsed["ok"].as_bool(),
        Some(false),
        "expected ok=false, got: {}",
        resp
    );
    assert_eq!(parsed["error"]["code"], "INVALID_PLAN", "got: {}", resp);
    let message = parsed["error"]["message"].as_str().unwrap_or_default();
    assert!(
        message.contains("base rank 'associate' sets personal_volume 50 on structure 'Test'"),
        "unexpected message: {}",
        message
    );

    drop(child.stdin.take());
    child.wait().unwrap();
}

/// `RANK_TEST_PLAN_JSON` with a second unilevel structure "Other" that only
/// the base rank's qualification names.
fn base_only_structure_plan() -> String {
    let mut plan: serde_json::Value = serde_json::from_str(RANK_TEST_PLAN_JSON).unwrap();
    let mut other = plan["structures"][0].clone();
    other["config"]["id"] = serde_json::json!("5a000000-0000-4000-8000-000000000002");
    other["config"]["name"] = serde_json::json!("Other");
    plan["structures"].as_array_mut().unwrap().push(other);
    plan["ranks"][0]["qualification"]["structures"][0]["structure"] = serde_json::json!("Other");
    plan.to_string()
}

/// Loads `base_only_structure_plan`, creates `trees`, adds each `(tree, user)`
/// root, and evaluates ROOT and CHILD at PV 0.
fn evaluate_with_base_only_structure(trees: &[&str], roots: &[(&str, &str)]) -> serde_json::Value {
    let mut child = common::spawn_worker();
    let resp = send_load_plan(&mut child, &base_only_structure_plan());
    assert!(resp.contains(r#""ok":true"#), "load_plan failed: {}", resp);
    for tree in trees {
        create_tree(&mut child, tree);
    }
    for (tree, user) in roots {
        seed(&mut child, tree, &[root_step(user, 100)]);
    }
    let primitives = r#"{"personal_volume":0.0,"retail_volume":0.0,"status":"active","has_order_in_period":false,"active_products":[]}"#;
    let resp = common::send_receive(
        &mut child,
        &format!(
            r#"{{"id":"ev","op":"evaluate_ranks","params":{{"structures":{{"5a000000-0000-4000-8000-000000000001":"Test"}},"distributors":{{"{}":{},"{}":{}}},"volume_sources":[]}}}}"#,
            ROOT, primitives, CHILD, primitives
        ),
    );
    drop(child.stdin.take());
    child.wait().unwrap();
    serde_json::from_str(&resp).unwrap()
}

#[test]
fn evaluate_ranks_ignores_a_structure_only_the_base_rank_names() {
    let parsed = evaluate_with_base_only_structure(&["Test"], &[("Test", ROOT)]);

    assert_eq!(parsed["ok"].as_bool(), Some(true), "got: {}", parsed);
    let base = serde_json::json!({"kind": "qualified", "rank": "associate", "ordinal": 1});
    assert_eq!(parsed["result"]["ranks"][ROOT], base, "got: {}", parsed);
    assert_eq!(parsed["result"]["ranks"][CHILD], base, "got: {}", parsed);
}

#[test]
fn evaluate_ranks_gives_the_base_rank_to_a_distributor_only_in_a_base_only_structure() {
    let parsed =
        evaluate_with_base_only_structure(&["Test", "Other"], &[("Test", ROOT), ("Other", CHILD)]);

    assert_eq!(parsed["ok"].as_bool(), Some(true), "got: {}", parsed);
    let base = serde_json::json!({"kind": "qualified", "rank": "associate", "ordinal": 1});
    assert_eq!(parsed["result"]["ranks"][ROOT], base, "got: {}", parsed);
    assert_eq!(parsed["result"]["ranks"][CHILD], base, "got: {}", parsed);
}

/// Evaluates ROOT against `plan`, with `structures` as raw text at the start of the params.
fn evaluate_with_structures(plan: &str, structures: &str) -> serde_json::Value {
    let mut child = common::spawn_worker();
    let resp = send_load_plan(&mut child, plan);
    assert!(resp.contains(r#""ok":true"#), "load_plan failed: {resp}");
    create_tree(&mut child, "held");
    seed(&mut child, "held", &[root_step(ROOT, 100)]);
    let resp = common::send_receive(
        &mut child,
        &format!(
            r#"{{"id":"ev","op":"evaluate_ranks","params":{{{structures}"distributors":{{"{ROOT}":{{"personal_volume":0.0,"retail_volume":0.0,"status":"active","has_order_in_period":false,"active_products":[]}}}},"volume_sources":[]}}}}"#
        ),
    );
    drop(child.stdin.take());
    child.wait().unwrap();
    serde_json::from_str(&resp).unwrap()
}

#[test]
fn evaluate_ranks_refuses_a_structures_map_it_cannot_use() {
    let no_entry = "rank ladder references structure 'Test', and `structures` has no entry for \
                    its id, 5a000000-0000-4000-8000-000000000001";
    for (structures, code, message) in [
        ("", "INVALID_PARAMS", "missing field `structures`"),
        (r#""structures":null,"#, "INVALID_PARAMS", no_entry),
        (
            r#""structures":{"5a000000-0000-4000-8000-000000000002":"held"},"#,
            "INVALID_PARAMS",
            no_entry,
        ),
        (
            r#""structures":{"Test":"held"},"#,
            "INVALID_PARAMS",
            r#""Test" is not a plan structure id"#,
        ),
        (
            r#""structures":{"5a000000-0000-4000-8000-000000000001":"held","5a000000-0000-4000-8000-000000000001":"held"},"#,
            "INVALID_PARAMS",
            "plan structure 5a000000-0000-4000-8000-000000000001 is in the map twice",
        ),
        (
            r#""structures":{"5a000000-0000-4000-8000-000000000001":"held","5a000000-0000-4000-8000-0000000000ff":"held"},"#,
            "PLAN_STRUCTURE_NOT_FOUND",
            "`structures` has plan structure 5a000000-0000-4000-8000-0000000000ff, and the loaded plan does not",
        ),
        (
            r#""structures":{"5a000000-0000-4000-8000-000000000001":"absent","5a000000-0000-4000-8000-0000000000ff":"held"},"#,
            "PLAN_STRUCTURE_NOT_FOUND",
            "`structures` has plan structure 5a000000-0000-4000-8000-0000000000ff, and the loaded plan does not",
        ),
    ] {
        let parsed = evaluate_with_structures(&base_only_structure_plan(), structures);
        assert_eq!(parsed["error"]["code"], code, "{structures}: {parsed}");
        let got = parsed["error"]["message"].as_str().unwrap();
        assert!(got.contains(message), "{structures}: {got}");
    }
}

#[test]
fn evaluate_ranks_ignores_an_entry_the_ladder_does_not_need() {
    let parsed = evaluate_with_structures(
        &base_only_structure_plan(),
        r#""structures":{"5a000000-0000-4000-8000-000000000001":"held","5a000000-0000-4000-8000-000000000002":"absent"},"#,
    );

    assert_eq!(
        parsed["result"]["ranks"][ROOT]["rank"], "associate",
        "got: {parsed}"
    );
}

#[test]
fn evaluate_ranks_refuses_a_ladder_that_names_a_structure_the_plan_does_not_have() {
    let mut plan: serde_json::Value = serde_json::from_str(RANK_TEST_PLAN_JSON).unwrap();
    plan["ranks"][1]["qualification"]["structures"][0]["structure"] = "Gone".into();

    let parsed = evaluate_with_structures(
        &plan.to_string(),
        r#""structures":{"5a000000-0000-4000-8000-000000000001":"held"},"#,
    );

    assert_eq!(
        parsed["error"]["code"], "PLAN_STRUCTURE_NOT_FOUND",
        "got: {parsed}"
    );
    assert_eq!(
        parsed["error"]["message"],
        "rank ladder references structure 'Gone', which the loaded plan does not have",
        "got: {parsed}"
    );
}

#[test]
fn load_plan_refuses_a_rank_ladder_out_of_order() {
    let mut plan: serde_json::Value = serde_json::from_str(&base_only_structure_plan()).unwrap();
    plan["ranks"].as_array_mut().unwrap().reverse();
    let mut child = common::spawn_worker();
    let resp = send_load_plan(&mut child, &plan.to_string());
    drop(child.stdin.take());
    child.wait().unwrap();

    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert_eq!(parsed["ok"].as_bool(), Some(false), "got: {}", parsed);
    assert_eq!(parsed["error"]["code"], "INVALID_PLAN", "got: {}", parsed);
    assert_eq!(
        parsed["error"]["message"],
        "plan failed validation: ranks: rank 'associate' ordinal 1 is not ascending (previous was 2)",
        "got: {}",
        parsed
    );
}

#[test]
fn load_plan_accepts_a_rank_with_no_per_leg_cap() {
    let mut child = common::spawn_worker();
    let plan = RANK_TEST_PLAN_JSON.replace(r#""max_group_volume_per_leg": 1e12, "#, "");
    assert!(
        !plan.contains("max_group_volume_per_leg"),
        "the plan still names the cap"
    );

    let resp = send_load_plan(&mut child, &plan);
    assert!(resp.contains(r#""ok":true"#), "load_plan failed: {}", resp);
    create_tree(&mut child, "Test");
    seed(
        &mut child,
        "Test",
        &[root_step(ROOT, 100), child_step(CHILD, ROOT, ROOT, 200)],
    );
    let resp = common::send_receive(
        &mut child,
        &format!(
            r#"{{"id":"ev","op":"evaluate_ranks","params":{{"structures":{{"5a000000-0000-4000-8000-000000000001":"Test"}},"distributors":{{"{}":{{"personal_volume":60.0,"retail_volume":0.0,"status":"active","has_order_in_period":false,"active_products":[]}},"{}":{{"personal_volume":0.0,"retail_volume":0.0,"status":"active","has_order_in_period":false,"active_products":[]}}}},"volume_sources":[{{"source_id":"{}","cv_amount":100.0}}]}}}}"#,
            ROOT, CHILD, CHILD
        ),
    );
    drop(child.stdin.take());
    child.wait().unwrap();

    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert_eq!(
        parsed["result"]["ranks"][ROOT],
        serde_json::json!({"kind": "qualified", "rank": "silver", "ordinal": 2}),
        "got: {}",
        parsed
    );
}

/// CHILD is placed under ROOT and only ROOT has inputs. The request is refused
/// with EVALUATION_ERROR naming CHILD.
#[test]
fn evaluate_ranks_refuses_a_tree_member_with_no_inputs() {
    let mut child = common::spawn_worker();
    load_rank_plan_with_root(&mut child);
    seed(&mut child, "Test", &[child_step(CHILD, ROOT, ROOT, 200)]);

    let resp = common::send_receive(
        &mut child,
        &format!(
            r#"{{"id":"ev","op":"evaluate_ranks","params":{{"structures":{{"5a000000-0000-4000-8000-000000000001":"Test"}},"distributors":{{"{}":{{"personal_volume":60.0,"retail_volume":0.0,"status":"active","has_order_in_period":false,"active_products":[]}}}},"volume_sources":[]}}}}"#,
            ROOT
        ),
    );
    drop(child.stdin.take());
    child.wait().unwrap();

    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert_eq!(parsed["ok"].as_bool(), Some(false), "got: {}", parsed);
    assert_eq!(
        parsed["error"]["code"], "EVALUATION_ERROR",
        "got: {}",
        parsed
    );
    assert_eq!(
        parsed["error"]["message"],
        format!("distributor {} has no rank inputs", CHILD),
        "got: {}",
        parsed
    );
}

/// Minimal plan for windowed-gate tests. Two ranks on structure "Test":
/// - `associate` (ordinal 1): PV >= 0 — serves as `threshold_rank` for the window.
/// - `silver` (ordinal 2): PV >= 0 + window gate (2-of-3 periods at >= associate).
///
/// Both ranks list structure "Test" so they are evaluated; the window gate is
/// the only differentiator. Key ordering is authored with `type` before
/// `config`, which is the cheaper path: `StructureConfig` is an adjacent-tagged
/// enum, and a type-first payload lets serde decode `config` directly instead
/// of buffering it. Content-first used to fail outright, because the buffer
/// stripped the string->u8 coercion the `rate_table` needs. HEU-648 fixed that
/// with `deserialize_with` helpers, so either order parses now. See
/// docs/development/network-engine.md and UC-NET-007.
const WINDOWED_RANK_TEST_PLAN_JSON: &str = r#"{
    "name": "WindowedRankTest",
    "version": 2,
    "structures": [
        {"type": "unilevel", "config": {
            "id": "5a000000-0000-4000-8000-000000000001",
            "name": "Test",
            "level_commission": {
                "broad_commission_percent": 0.4,
                "volume_to_dollar_multiplier": null,
                "commissionable_depth": 3,
                "rate_table": {"associate": {"1": 0.05}}
            },
            "compression": null
        }}
    ],
    "period": {"length": "month", "start_date": "2026-03-01", "payout_lag_days": 14},
    "volume": {"inhibit_signup_volume": false, "base_currency": "USD", "volume_to_dollar_multiplier": 1.0, "deduct_qualifying_volume": false},
    "ranks": [
        {"name": "associate", "ordinal": 1,
         "qualification": {"structures": [{"structure": "Test", "personal_volume": 0.0, "group_volume": 0.0, "max_group_volume_per_leg": 1e12, "min_retail_volume": 0.0, "distributor_count": null}], "required_products": []},
         "qualified_structures": ["Test"],
         "demotion_policy": "promotion_only"},
        {"name": "silver", "ordinal": 2,
         "qualification": {"structures": [{"structure": "Test", "personal_volume": 0.0, "group_volume": 0.0, "max_group_volume_per_leg": 1e12, "min_retail_volume": 0.0, "distributor_count": null}], "required_products": [], "window": {"threshold_rank": "associate", "qualifying_periods": 2, "window_periods": 3}},
         "qualified_structures": ["Test"],
         "demotion_policy": "promotion_only"}
    ],
    "rank_tracking": {"track_achieved_rank": false},
    "rank_features": {"constraints_enabled": false, "overrides_enabled": false},
    "commission_eligibility": {"min_personal_volume": 0.0, "require_order_in_period": false, "eligible_statuses": [], "active_leg_tiers": []},
    "bonuses": {"matching": null, "sponsor": null, "fast_start": null, "rank_advancement": null, "leadership_development": null, "infinity": null, "lifestyle": null, "pool": null, "matrix_completion": null, "position": null, "board_cycling": null},
    "payout": {"base_currency": "USD", "minimum_amount": 50.0, "split_payouts_enabled": true, "methods": [{"type": "bank_transfer", "fee": 0.0}]},
    "caps": {"per_distributor_per_period": null, "company_payout_cap_percent": 0.42, "cap_enforcement": "pro_rata", "clawback_on_refund": false},
    "placement": {"donated_placement": null, "holding_tank": null, "binary_placement": null}
}"#;

#[test]
fn evaluate_ranks_honors_window_history() {
    // ROOT has ordinal 1 (associate) in all three history periods, which
    // satisfies the silver rank's 2-of-3 window gate. The test proves that
    // history fields carried in the evaluate_ranks request flow through the
    // worker handler unchanged.
    let mut child = common::spawn_worker();

    let minified_plan: String = WINDOWED_RANK_TEST_PLAN_JSON
        .lines()
        .map(|l| l.trim())
        .collect::<Vec<_>>()
        .join("");
    let resp = common::send_receive(
        &mut child,
        &format!(
            r#"{{"id":"1","op":"load_plan","params":{}}}"#,
            minified_plan
        ),
    );
    assert!(resp.contains(r#""ok":true"#), "load_plan failed: {}", resp);

    create_tree(&mut child, "Test");
    seed(&mut child, "Test", &[root_step(ROOT, 100)]);

    // history: ROOT achieved ordinal 1 (associate) in every axis period →
    // 3/3 periods pass the threshold, satisfying the 2-of-3 window gate.
    let req = format!(
        r#"{{"id":"3","op":"evaluate_ranks","params":{{"structures":{{"5a000000-0000-4000-8000-000000000001":"Test"}},"distributors":{{"{}":{{"personal_volume":0.0,"retail_volume":0.0,"status":"active","has_order_in_period":false,"active_products":[]}}}},"volume_sources":[],"history_window":["2026-05","2026-04","2026-03"],"history":{{"{}":{{"2026-05":1,"2026-04":1,"2026-03":1}}}}}}}}"#,
        ROOT, ROOT
    );
    let resp = common::send_receive(&mut child, &req);
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert_eq!(
        parsed["ok"].as_bool(),
        Some(true),
        "evaluate_ranks failed: {}",
        resp
    );
    assert_eq!(
        parsed["result"]["ranks"][ROOT]["kind"], "qualified",
        "expected qualified result for ROOT, got: {}",
        resp
    );
    assert_eq!(
        parsed["result"]["ranks"][ROOT]["rank"], "silver",
        "expected rank=silver for ROOT, got: {}",
        resp
    );
    assert_eq!(
        parsed["result"]["ranks"][ROOT]["ordinal"], 2,
        "expected ordinal=2 for ROOT, got: {}",
        resp
    );

    drop(child.stdin.take());
    child.wait().unwrap();
}

// --- evaluate_ranks null tolerance (HEU-626) ---
//
// The library tests in `rank/types.rs` prove `EvaluationInputs` deserializes.
// These prove the op dispatches, reads an explicit null as empty, and returns
// the INVALID_PARAMS protocol shape for a missing key. A library test cannot
// observe that.

/// Loads `RANK_TEST_PLAN_JSON`, creates the "Test" tree, and adds ROOT as its
/// root — the setup every `evaluate_ranks` test needs before it can reach the
/// handler's parse step.
fn load_rank_plan_with_root(child: &mut std::process::Child) {
    let resp = send_load_plan(child, RANK_TEST_PLAN_JSON);
    assert!(resp.contains(r#""ok":true"#), "load_plan failed: {}", resp);

    create_tree(child, "Test");
    seed(child, "Test", &[root_step(ROOT, 100)]);
}

/// Explicit null `distributors` and `volume_sources` against a populated tree
/// are refused with EVALUATION_ERROR naming ROOT, not INVALID_PARAMS.
#[test]
fn evaluate_ranks_accepts_null_collections() {
    let mut child = common::spawn_worker();
    load_rank_plan_with_root(&mut child);

    let req = r#"{"id":"r-null","op":"evaluate_ranks","params":{"structures":{"5a000000-0000-4000-8000-000000000001":"Test"},"distributors":null,"volume_sources":null}}"#;
    let resp = common::send_receive(&mut child, req);
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert_eq!(
        parsed["error"]["code"], "EVALUATION_ERROR",
        "expected EVALUATION_ERROR for null collections against a populated tree, got: {}",
        resp
    );
    // Pins the "as empty" half: the refusal names ROOT.
    assert_eq!(
        parsed["error"]["message"],
        format!("distributor {} has no rank inputs", ROOT),
        "got: {}",
        resp
    );

    drop(child.stdin.take());
    child.wait().unwrap();
}

/// The nested field plus both optional ones, in a single request.
///
/// `active_products` can only be reached through a *populated* `distributors`
/// map — a null outer map leaves no distributor to carry it.
///
/// The Go twin is `TestEngineClient_EvaluateRanks_NilActiveProducts`.
#[test]
fn evaluate_ranks_accepts_null_nested_and_history() {
    let mut child = common::spawn_worker();
    load_rank_plan_with_root(&mut child);

    let req = format!(
        r#"{{"id":"r-nested","op":"evaluate_ranks","params":{{"structures":{{"5a000000-0000-4000-8000-000000000001":"Test"}},"distributors":{{"{}":{{"personal_volume":0.0,"retail_volume":0.0,"status":"active","has_order_in_period":false,"active_products":null}}}},"volume_sources":[],"history_window":null,"history":null}}}}"#,
        ROOT
    );
    let resp = common::send_receive(&mut child, &req);
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert_eq!(
        parsed["ok"].as_bool(),
        Some(true),
        "a null active_products, history_window and history must all read as empty, got: {}",
        resp
    );
    assert_eq!(
        parsed["result"]["ranks"][ROOT],
        serde_json::json!({"kind": "qualified", "rank": "associate", "ordinal": 1}),
        "a zero-PV distributor should still hold the base rank, got: {}",
        resp
    );

    drop(child.stdin.take());
    child.wait().unwrap();
}

/// Omitting `distributors` stays an error at the protocol seam.
#[test]
fn evaluate_ranks_still_requires_distributors() {
    let mut child = common::spawn_worker();
    load_rank_plan_with_root(&mut child);

    let req = r#"{"id":"r-nodist","op":"evaluate_ranks","params":{"structures":{"5a000000-0000-4000-8000-000000000001":"Test"},"volume_sources":[]}}"#;
    let resp = common::send_receive(&mut child, req);
    assert!(
        resp.contains(r#""ok":false"#) && resp.contains("INVALID_PARAMS"),
        "a missing distributors must still fail, got: {}",
        resp
    );
    assert!(
        resp.contains("missing field") && resp.contains("distributors"),
        "the error should be a missing-field error naming distributors, got: {}",
        resp
    );

    drop(child.stdin.take());
    child.wait().unwrap();
}

/// Omitting `volume_sources` stays an error at the protocol seam.
#[test]
fn evaluate_ranks_still_requires_volume_sources() {
    let mut child = common::spawn_worker();
    load_rank_plan_with_root(&mut child);

    let req = r#"{"id":"r-novol","op":"evaluate_ranks","params":{"structures":{"5a000000-0000-4000-8000-000000000001":"Test"},"distributors":{}}}"#;
    let resp = common::send_receive(&mut child, req);
    assert!(
        resp.contains(r#""ok":false"#) && resp.contains("INVALID_PARAMS"),
        "a missing volume_sources must still fail, got: {}",
        resp
    );
    assert!(
        resp.contains("missing field") && resp.contains("volume_sources"),
        "the error should be a missing-field error naming volume_sources, got: {}",
        resp
    );

    drop(child.stdin.take());
    child.wait().unwrap();
}

/// Omitting the nested `active_products` stays an error too. BR2 asks for an
/// absence guard per required field, and this one is required — it just lives a
/// level down, so it needs a populated `distributors` map to be reachable.
#[test]
fn evaluate_ranks_still_requires_active_products() {
    let mut child = common::spawn_worker();
    load_rank_plan_with_root(&mut child);

    let req = format!(
        r#"{{"id":"r-noprod","op":"evaluate_ranks","params":{{"structures":{{"5a000000-0000-4000-8000-000000000001":"Test"}},"distributors":{{"{}":{{"personal_volume":0.0,"retail_volume":0.0,"status":"active","has_order_in_period":false}}}},"volume_sources":[]}}}}"#,
        ROOT
    );
    let resp = common::send_receive(&mut child, &req);
    assert!(
        resp.contains(r#""ok":false"#) && resp.contains("INVALID_PARAMS"),
        "a missing active_products must still fail, got: {}",
        resp
    );
    assert!(
        resp.contains("missing field") && resp.contains("active_products"),
        "the error should be a missing-field error naming active_products, got: {}",
        resp
    );

    drop(child.stdin.take());
    child.wait().unwrap();
}

#[test]
fn calculate_unilevel_wrong_tree_type_reports_expected_vs_actual() {
    let mut worker = common::spawn_worker();
    load_test_plan(&mut worker);
    // Create a binary tree under the name the unilevel op will target.
    create_binary_tree(&mut worker, TREE_NAME);

    let params = r#"{"structure":"Test","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{},"volume":[]}"#;
    let request = format!(
        r#"{{"id":"calc-wrong","op":"calculate_unilevel","params":{}}}"#,
        params
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(resp.contains(r#""ok":false"#));
    assert!(
        resp.contains("INVALID_PARAMS"),
        "expected INVALID_PARAMS, got: {}",
        resp
    );
    assert!(
        resp.contains("is a binary tree, not a unilevel tree"),
        "expected expected-vs-actual message, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// Matrix test plan. Same envelope as TEST_PLAN_JSON, but structures[0] is a
/// matrix structure. level_commission is identical to the unilevel fixture, so
/// it pays the same way; matrix_params drives width/height.
const MATRIX_TEST_PLAN_JSON: &str = r#"{
    "name": "Integration Test Plan",
    "version": 2,
    "structures": [
        {
            "type": "matrix",
            "config": {
                "id": "5a000000-0000-4000-8000-000000000001",
                "name": "Test",
                "matrix_params": { "width": 3, "height": 3, "spillover_direction": "breadth_first" },
                "level_commission": {
                    "broad_commission_percent": 0.40,
                    "volume_to_dollar_multiplier": null,
                    "commissionable_depth": 3,
                    "rate_table": { "member": { "1": 0.05, "2": 0.05, "3": 0.05 } }
                },
                "compression": null,
                "pruning": null
            }
        }
    ],
    "period": { "length": "month", "start_date": "2026-03-01", "payout_lag_days": 14 },
    "volume": { "inhibit_signup_volume": false, "base_currency": "USD", "volume_to_dollar_multiplier": 1.0, "deduct_qualifying_volume": false },
    "ranks": [
        { "name": "member", "ordinal": 1, "qualification": { "structures": [], "required_products": [] }, "qualified_structures": ["Test"], "demotion_policy": "promotion_only" }
    ],
    "rank_tracking": { "track_achieved_rank": false },
    "rank_features": { "constraints_enabled": false, "overrides_enabled": false },
    "commission_eligibility": { "min_personal_volume": 0.0, "require_order_in_period": false, "eligible_statuses": [], "active_leg_tiers": [] },
    "bonuses": { "matching": null, "sponsor": null, "fast_start": null, "rank_advancement": null, "leadership_development": null, "infinity": null, "lifestyle": null, "pool": null, "matrix_completion": null, "position": null, "board_cycling": null },
    "payout": { "base_currency": "USD", "minimum_amount": 50.0, "split_payouts_enabled": true, "methods": [ { "type": "bank_transfer", "fee": 2.50 } ] },
    "caps": { "per_distributor_per_period": null, "company_payout_cap_percent": 0.42, "cap_enforcement": "pro_rata", "clawback_on_refund": false },
    "placement": { "donated_placement": null, "holding_tank": null, "binary_placement": null }
}"#;

fn load_matrix_test_plan(worker: &mut std::process::Child) {
    let minified: String = MATRIX_TEST_PLAN_JSON
        .lines()
        .map(|l| l.trim())
        .collect::<Vec<_>>()
        .join("");
    let request = format!(
        r#"{{"id":"load-plan","op":"load_plan","params":{}}}"#,
        minified
    );
    let resp = common::send_receive(worker, &request);
    assert!(
        resp.contains(r#""ok":true"#),
        "load_plan (matrix) failed: {}",
        resp
    );
}

/// Creates a matrix tree. Matrix create_tree needs width (>= 2) and spillover.
fn create_matrix_tree(child: &mut std::process::Child, name: &str) {
    let resp = common::send_receive(
        child,
        &format!(
            r#"{{"id":"setup-mat","op":"create_tree","params":{{"structure":"{}","tree_type":"matrix","width":3,"spillover":"breadth_first"}}}}"#,
            name
        ),
    );
    assert!(
        resp.contains(r#""ok":true"#),
        "create_tree (matrix) failed: {}",
        resp
    );
}

/// Creates a matrix tree with an explicit width, to exercise topology mismatch.
fn create_matrix_tree_with_width(child: &mut std::process::Child, name: &str, width: u8) {
    let resp = common::send_receive(
        child,
        &format!(
            r#"{{"id":"setup-mat-w","op":"create_tree","params":{{"structure":"{}","tree_type":"matrix","width":{},"spillover":"breadth_first"}}}}"#,
            name, width
        ),
    );
    assert!(
        resp.contains(r#""ok":true"#),
        "create_tree (matrix width {}) failed: {}",
        width,
        resp
    );
}

#[test]
fn calculate_matrix_pays_upline() {
    let mut worker = common::spawn_worker();
    load_matrix_test_plan(&mut worker);
    create_matrix_tree(&mut worker, TREE_NAME);

    seed(
        &mut worker,
        TREE_NAME,
        &[root_step(ROOT, 100), slot_step(CHILD, ROOT, ROOT, 0, 200)],
    );

    // Volume at child -> root earns at level 1.
    let snap =
        r#"{"rank":"member","personal_volume":100.0,"status":"active","has_order_in_period":true}"#;
    let params = format!(
        r#"{{"structure":"Test","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{{"{root}":{snap},"{child}":{snap}}},"volume":[{{"source_id":"{child}","cv_amount":100.0}}]}}"#,
        root = ROOT,
        child = CHILD,
        snap = snap,
    );
    let request = format!(
        r#"{{"id":"calc-m","op":"calculate_matrix","params":{}}}"#,
        params
    );
    let resp = common::send_receive(&mut worker, &request);

    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert!(
        parsed["ok"].as_bool().unwrap(),
        "calculate_matrix failed: {}",
        resp
    );
    assert_eq!(parsed["id"], "calc-m");
    let earnings = parsed["result"]["earnings"].as_array().unwrap();
    // Volume at child (100 CV) pays only its upline, root, at level 1:
    // 100 * 0.40 (broad_pct) * 1.0 (multiplier) * 0.05 (rate) = 2.0.
    assert_eq!(
        earnings.len(),
        1,
        "expected exactly 1 matrix earning, got: {}",
        resp
    );
    let root_earning = earnings
        .iter()
        .find(|e| e["earner_id"].as_str().unwrap() == ROOT)
        .expect("root should have earned");
    assert_eq!(root_earning["level"].as_u64().unwrap(), 1);
    assert_eq!(root_earning["source_id"].as_str().unwrap(), CHILD);
    let root_dollar = number_text(&root_earning["dollar_amount"]);
    assert_eq!(root_dollar, "2", "root dollar_amount");

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn calculate_matrix_wrong_tree_type_returns_invalid_params() {
    let mut worker = common::spawn_worker();
    load_matrix_test_plan(&mut worker);
    create_tree(&mut worker, TREE_NAME);

    let params = r#"{"structure":"Test","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{},"volume":[]}"#;
    let request = format!(
        r#"{{"id":"calc-m-wrong","op":"calculate_matrix","params":{}}}"#,
        params
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(resp.contains(r#""ok":false"#));
    assert!(
        resp.contains("INVALID_PARAMS"),
        "expected INVALID_PARAMS, got: {}",
        resp
    );
    assert!(
        resp.contains("is a unilevel tree, not a matrix tree"),
        "expected expected-vs-actual message, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn calculate_matrix_topology_mismatch_returns_calculation_error() {
    let mut worker = common::spawn_worker();
    load_matrix_test_plan(&mut worker);
    // Plan's "Test" matrix is width 3; build the tree 2-wide to force a mismatch.
    create_matrix_tree_with_width(&mut worker, TREE_NAME, 2);

    let params = r#"{"structure":"Test","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{},"volume":[]}"#;
    let request = format!(
        r#"{{"id":"calc-m-mismatch","op":"calculate_matrix","params":{}}}"#,
        params
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(
        resp.contains(r#""ok":false"#),
        "expected ok:false, got: {}",
        resp
    );
    assert!(
        resp.contains("CALCULATION_ERROR"),
        "expected CALCULATION_ERROR, got: {}",
        resp
    );
    assert!(
        resp.contains("does not match config"),
        "expected topology-mismatch message, got: {}",
        resp
    );
    assert!(
        resp.contains("width 2 vs expected 3"),
        "expected the expected-vs-actual width in the message (BR3), got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn calculate_matrix_without_plan_returns_no_plan() {
    let mut worker = common::spawn_worker();
    let params = r#"{"structure":"Test","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{},"volume":[]}"#;
    let request = format!(
        r#"{{"id":"calc-m-np","op":"calculate_matrix","params":{}}}"#,
        params
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(resp.contains(r#""ok":false"#));
    assert!(resp.contains("NO_PLAN"), "expected NO_PLAN, got: {}", resp);

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn calculate_matrix_structure_not_found_when_no_tree() {
    let mut worker = common::spawn_worker();
    load_matrix_test_plan(&mut worker);
    // Plan loaded, but no tree created under "Test" -> require_matrix_tree misses.
    let params = r#"{"structure":"Test","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{},"volume":[]}"#;
    let request = format!(
        r#"{{"id":"calc-m-nf","op":"calculate_matrix","params":{}}}"#,
        params
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(resp.contains(r#""ok":false"#));
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert_eq!(parsed["error"]["code"], "STRUCTURE_NOT_FOUND", "{resp}");

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// A nil Go collection marshals to `null`, not `{}` or `[]`, and a null
/// `volume` must read as empty rather than being rejected.
///
/// The Go twin is `TestEngineClient_CalculateMatrix_NilCollections`.
#[test]
fn calculate_matrix_accepts_a_null_volume() {
    let mut worker = common::spawn_worker();
    load_matrix_test_plan(&mut worker);
    create_matrix_tree(&mut worker, TREE_NAME);
    // Populate the tree so the empty result is caused by the null volume
    // rather than by there being nobody to pay.
    seed(&mut worker, TREE_NAME, &[root_step(ROOT, 100)]);

    let request = format!(
        r#"{{"id":"m-null","op":"calculate_matrix","params":{{"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{},"volume":null}}}}"#,
        TREE_NAME,
        snapshots_json("member", &[ROOT])
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(
        resp.contains(r#""ok":true"#),
        "a null volume must read as empty, got: {}",
        resp
    );
    assert!(
        resp.contains(r#""earnings":[]"#),
        "no volume means no earnings, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// Omitting `snapshots` stays an error. A null map reads as empty. An absent
/// field does not.
#[test]
fn calculate_matrix_still_requires_snapshots() {
    let mut worker = common::spawn_worker();
    load_matrix_test_plan(&mut worker);
    create_matrix_tree(&mut worker, TREE_NAME);

    let request = format!(
        r#"{{"id":"m-nosnap","op":"calculate_matrix","params":{{"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000001","volume":[]}}}}"#,
        TREE_NAME
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(
        resp.contains(r#""ok":false"#) && resp.contains("INVALID_PARAMS"),
        "a missing snapshots must still fail, got: {}",
        resp
    );
    assert!(
        resp.contains("missing field") && resp.contains("snapshots"),
        "the error should be a missing-field error naming snapshots, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// A null snapshot map reads as empty, and a populated tree then refuses it.
#[test]
fn calculate_matrix_refuses_null_snapshots_for_a_populated_tree() {
    let mut worker = common::spawn_worker();
    load_matrix_test_plan(&mut worker);
    create_matrix_tree(&mut worker, TREE_NAME);
    seed(&mut worker, TREE_NAME, &[root_step(ROOT, 100)]);

    let request = format!(
        r#"{{"id":"m-null-snap","op":"calculate_matrix","params":{{"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":null,"volume":[]}}}}"#,
        TREE_NAME
    );
    let resp = common::send_receive(&mut worker, &request);
    assert_refuses_missing_snapshot(&resp, ROOT);

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// Omitting `volume` stays an error. The mirror of
/// `calculate_matrix_still_requires_snapshots` — one guard per required field,
/// so adding `default` to either one fails loudly.
#[test]
fn calculate_matrix_still_requires_volume() {
    let mut worker = common::spawn_worker();
    load_matrix_test_plan(&mut worker);
    create_matrix_tree(&mut worker, TREE_NAME);

    let request = format!(
        r#"{{"id":"m-novol","op":"calculate_matrix","params":{{"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{{}}}}}}"#,
        TREE_NAME
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(
        resp.contains(r#""ok":false"#) && resp.contains("INVALID_PARAMS"),
        "a missing volume must still fail, got: {}",
        resp
    );
    assert!(
        resp.contains("missing field") && resp.contains("volume"),
        "the error should be a missing-field error naming volume, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// Stairstep test plan. structures[0] is a stairstep structure with the same
/// level_commission block as the unilevel fixture. Walk 1 (level commissions)
/// pays regardless of breakaway, so breakaway: null still pays.
const STAIRSTEP_TEST_PLAN_JSON: &str = r#"{
    "name": "Integration Test Plan",
    "version": 2,
    "structures": [
        {
            "type": "stairstep",
            "config": {
                "id": "5a000000-0000-4000-8000-000000000001",
                "name": "Test",
                "level_commission": {
                    "broad_commission_percent": 0.40,
                    "volume_to_dollar_multiplier": null,
                    "commissionable_depth": 3,
                    "rate_table": { "member": { "1": 0.05, "2": 0.05, "3": 0.05 } }
                },
                "compression": null,
                "breakaway": null
            }
        }
    ],
    "period": { "length": "month", "start_date": "2026-03-01", "payout_lag_days": 14 },
    "volume": { "inhibit_signup_volume": false, "base_currency": "USD", "volume_to_dollar_multiplier": 1.0, "deduct_qualifying_volume": false },
    "ranks": [
        { "name": "member", "ordinal": 1, "qualification": { "structures": [], "required_products": [] }, "qualified_structures": ["Test"], "demotion_policy": "promotion_only" }
    ],
    "rank_tracking": { "track_achieved_rank": false },
    "rank_features": { "constraints_enabled": false, "overrides_enabled": false },
    "commission_eligibility": { "min_personal_volume": 0.0, "require_order_in_period": false, "eligible_statuses": [], "active_leg_tiers": [] },
    "bonuses": { "matching": null, "sponsor": null, "fast_start": null, "rank_advancement": null, "leadership_development": null, "infinity": null, "lifestyle": null, "pool": null, "matrix_completion": null, "position": null, "board_cycling": null },
    "payout": { "base_currency": "USD", "minimum_amount": 50.0, "split_payouts_enabled": true, "methods": [ { "type": "bank_transfer", "fee": 2.50 } ] },
    "caps": { "per_distributor_per_period": null, "company_payout_cap_percent": 0.42, "cap_enforcement": "pro_rata", "clawback_on_refund": false },
    "placement": { "donated_placement": null, "holding_tank": null, "binary_placement": null }
}"#;

fn load_stairstep_test_plan(worker: &mut std::process::Child) {
    let minified: String = STAIRSTEP_TEST_PLAN_JSON
        .lines()
        .map(|l| l.trim())
        .collect::<Vec<_>>()
        .join("");
    let request = format!(
        r#"{{"id":"load-plan","op":"load_plan","params":{}}}"#,
        minified
    );
    let resp = common::send_receive(worker, &request);
    assert!(
        resp.contains(r#""ok":true"#),
        "load_plan (stairstep) failed: {}",
        resp
    );
}

#[test]
fn calculate_stairstep_pays_upline() {
    let mut worker = common::spawn_worker();
    load_stairstep_test_plan(&mut worker);
    // Stairstep operates on a unilevel tree. build_three_node_chain creates a
    // unilevel tree named "Test" (root -> child -> grandchild).
    build_three_node_chain(&mut worker);

    // Volume at grandchild -> child (L1) and root (L2) earn.
    let snap =
        r#"{"rank":"member","personal_volume":100.0,"status":"active","has_order_in_period":true}"#;
    let params = format!(
        r#"{{"structure":"Test","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{{"{root}":{snap},"{child}":{snap},"{gc}":{snap}}},"volume":[{{"source_id":"{gc}","cv_amount":100.0}}]}}"#,
        root = ROOT,
        child = CHILD,
        gc = GRANDCHILD,
        snap = snap,
    );
    let request = format!(
        r#"{{"id":"calc-s","op":"calculate_stairstep","params":{}}}"#,
        params
    );
    let resp = common::send_receive(&mut worker, &request);

    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert!(
        parsed["ok"].as_bool().unwrap(),
        "calculate_stairstep failed: {}",
        resp
    );
    assert_eq!(parsed["id"], "calc-s");
    let earnings = parsed["result"]["earnings"].as_array().unwrap();
    // Volume at grandchild (100 CV) pays up the chain: child at level 1 and
    // root at level 2, each 100 * 0.40 * 1.0 * 0.05 = 2.0.
    assert_eq!(
        earnings.len(),
        2,
        "expected exactly 2 stairstep earnings, got: {}",
        resp
    );
    let child_earning = earnings
        .iter()
        .find(|e| e["earner_id"].as_str().unwrap() == CHILD)
        .expect("child should have earned");
    assert_eq!(child_earning["level"].as_u64().unwrap(), 1);
    assert_eq!(child_earning["source_id"].as_str().unwrap(), GRANDCHILD);
    let child_dollar = number_text(&child_earning["dollar_amount"]);
    assert_eq!(child_dollar, "2", "child dollar_amount");
    let root_earning = earnings
        .iter()
        .find(|e| e["earner_id"].as_str().unwrap() == ROOT)
        .expect("root should have earned");
    assert_eq!(root_earning["level"].as_u64().unwrap(), 2);
    assert_eq!(root_earning["source_id"].as_str().unwrap(), GRANDCHILD);
    let root_dollar = number_text(&root_earning["dollar_amount"]);
    assert_eq!(root_dollar, "2", "root dollar_amount");

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn calculate_stairstep_wrong_tree_type_returns_invalid_params() {
    let mut worker = common::spawn_worker();
    load_stairstep_test_plan(&mut worker);
    create_binary_tree(&mut worker, TREE_NAME);

    let params = r#"{"structure":"Test","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{},"volume":[]}"#;
    let request = format!(
        r#"{{"id":"calc-s-wrong","op":"calculate_stairstep","params":{}}}"#,
        params
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(resp.contains(r#""ok":false"#));
    assert!(
        resp.contains("INVALID_PARAMS"),
        "expected INVALID_PARAMS, got: {}",
        resp
    );
    assert!(
        resp.contains("is a binary tree, not a unilevel tree"),
        "expected expected-vs-actual message, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn calculate_stairstep_without_plan_returns_no_plan() {
    let mut worker = common::spawn_worker();
    let params = r#"{"structure":"Test","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{},"volume":[]}"#;
    let request = format!(
        r#"{{"id":"calc-s-np","op":"calculate_stairstep","params":{}}}"#,
        params
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(resp.contains(r#""ok":false"#));
    assert!(resp.contains("NO_PLAN"), "expected NO_PLAN, got: {}", resp);

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn calculate_stairstep_structure_not_found_when_no_tree() {
    let mut worker = common::spawn_worker();
    load_stairstep_test_plan(&mut worker);
    // Plan loaded, but no tree created under "Test" -> require_unilevel_tree misses.
    let params = r#"{"structure":"Test","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{},"volume":[]}"#;
    let request = format!(
        r#"{{"id":"calc-s-nf","op":"calculate_stairstep","params":{}}}"#,
        params
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(resp.contains(r#""ok":false"#));
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert_eq!(parsed["error"]["code"], "STRUCTURE_NOT_FOUND", "{resp}");

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// A nil Go collection marshals to `null`, not `{}` or `[]`, and a null
/// `volume` must read as empty rather than being rejected.
///
/// The Go twin is `TestEngineClient_CalculateStairstep_NilCollections`.
#[test]
fn calculate_stairstep_accepts_a_null_volume() {
    let mut worker = common::spawn_worker();
    load_stairstep_test_plan(&mut worker);
    build_three_node_chain(&mut worker);

    let request = format!(
        r#"{{"id":"s-null","op":"calculate_stairstep","params":{{"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{},"volume":null}}}}"#,
        TREE_NAME,
        snapshots_json("member", &[ROOT, CHILD, GRANDCHILD])
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(
        resp.contains(r#""ok":true"#),
        "a null volume must read as empty, got: {}",
        resp
    );
    assert!(
        resp.contains(r#""earnings":[]"#),
        "no volume means no earnings, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// Omitting `snapshots` stays an error. A null map reads as empty. An absent
/// field does not.
#[test]
fn calculate_stairstep_still_requires_snapshots() {
    let mut worker = common::spawn_worker();
    load_stairstep_test_plan(&mut worker);
    build_three_node_chain(&mut worker);

    let request = format!(
        r#"{{"id":"s-nosnap","op":"calculate_stairstep","params":{{"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000001","volume":[]}}}}"#,
        TREE_NAME
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(
        resp.contains(r#""ok":false"#) && resp.contains("INVALID_PARAMS"),
        "a missing snapshots must still fail, got: {}",
        resp
    );
    assert!(
        resp.contains("missing field") && resp.contains("snapshots"),
        "the error should be a missing-field error naming snapshots, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// A null snapshot map reads as empty, and a populated tree then refuses it.
#[test]
fn calculate_stairstep_refuses_null_snapshots_for_a_populated_tree() {
    let mut worker = common::spawn_worker();
    load_stairstep_test_plan(&mut worker);
    build_three_node_chain(&mut worker);

    let request = format!(
        r#"{{"id":"s-null-snap","op":"calculate_stairstep","params":{{"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":null,"volume":[]}}}}"#,
        TREE_NAME
    );
    let resp = common::send_receive(&mut worker, &request);
    assert_refuses_missing_snapshot(&resp, ROOT);

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// Omitting `volume` stays an error. The mirror of
/// `calculate_stairstep_still_requires_snapshots` — one guard per required
/// field, so adding `default` to either one fails loudly.
#[test]
fn calculate_stairstep_still_requires_volume() {
    let mut worker = common::spawn_worker();
    load_stairstep_test_plan(&mut worker);
    build_three_node_chain(&mut worker);

    let request = format!(
        r#"{{"id":"s-novol","op":"calculate_stairstep","params":{{"structure":"{}","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{{}}}}}}"#,
        TREE_NAME
    );
    let resp = common::send_receive(&mut worker, &request);
    assert!(
        resp.contains(r#""ok":false"#) && resp.contains("INVALID_PARAMS"),
        "a missing volume must still fail, got: {}",
        resp
    );
    assert!(
        resp.contains("missing field") && resp.contains("volume"),
        "the error should be a missing-field error naming volume, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

// --- Plan structure IDs in calculation requests ---

/// Each calculation, the structure it names, the type it pays, and a structure it does not pay.
const CALCULATIONS: [(&str, &str, &str, &str); 7] = [
    ("calculate_unilevel", "unilevel", "unilevel", BOARD),
    ("calculate_generation", "unilevel", "generation", UNILEVEL),
    ("calculate_stairstep", "unilevel", "stairstep", UNILEVEL),
    ("calculate_binary_pairing", "binary", "binary", UNILEVEL),
    ("calculate_matrix", "matrix", "matrix", UNILEVEL),
    ("calculate_streamline", "streamline", "streamline", UNILEVEL),
    (
        "board_calculate_commissions",
        "board",
        "board plan",
        UNILEVEL,
    ),
];

const UNILEVEL: &str = "5a000000-0000-4000-8000-000000000001";
const BOARD: &str = "5a000000-0000-4000-8000-000000000002";
const UNKNOWN: &str = "5a000000-0000-4000-8000-0000000000ff";

/// A worker with a plan loaded, and a unilevel, binary, matrix and streamline structure held.
fn worker_for_calculations() -> std::process::Child {
    let mut worker = common::spawn_worker();
    load_board_test_plan(&mut worker);
    create_tree(&mut worker, "unilevel");
    create_binary_tree(&mut worker, "binary");
    create_matrix_tree(&mut worker, "matrix");
    create_streamline_named(&mut worker, "streamline");
    worker
}

/// The refusal of `op`, sent with empty inputs and `plan_structure_id`.
fn calculation_refusal(
    worker: &mut std::process::Child,
    op: &str,
    structure: &str,
    plan_structure_id: Option<&str>,
) -> (String, String) {
    let mut params = serde_json::json!({
        "structure": structure, "snapshots": {}, "volume": [], "cycle_events": [],
    });
    if let Some(id) = plan_structure_id {
        params["plan_structure_id"] = id.into();
    }
    let request = serde_json::json!({"id": "calc", "op": op, "params": params});
    let resp = common::send_receive(worker, &request.to_string());
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert_eq!(parsed["ok"], false, "{op}: {resp}");
    let text = |key: &str| parsed["error"][key].as_str().unwrap().to_string();
    (text("code"), text("message"))
}

#[test]
fn calculations_refuse_a_plan_structure_they_do_not_pay() {
    let mut worker = worker_for_calculations();
    for (op, structure, pays, other) in CALCULATIONS {
        let (code, message) = calculation_refusal(&mut worker, op, structure, Some(UNKNOWN));
        assert_eq!(code, "PLAN_STRUCTURE_NOT_FOUND", "{op}");
        assert_eq!(
            message,
            format!("the loaded plan has no structure with id {UNKNOWN}"),
            "{op}"
        );

        let (code, message) = calculation_refusal(&mut worker, op, structure, Some(other));
        let found = if other == BOARD {
            "('BoardTest') is a board plan structure"
        } else {
            "('TestUnilevel') is a unilevel structure"
        };
        assert_eq!(code, "PLAN_STRUCTURE_NOT_FOUND", "{op}");
        assert_eq!(
            message,
            format!("plan structure {other} {found}, not a {pays} structure"),
            "{op}"
        );
    }

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn calculations_refuse_an_unknown_id_when_the_plan_has_a_structure_of_their_type() {
    let mut worker = worker_for_calculations();
    type LoadPlan = fn(&mut std::process::Child);
    let plans: [(&str, &str, LoadPlan); 7] = [
        ("calculate_unilevel", "unilevel", load_test_plan),
        (
            "calculate_generation",
            "unilevel",
            load_generation_test_plan,
        ),
        ("calculate_stairstep", "unilevel", load_stairstep_test_plan),
        ("calculate_binary_pairing", "binary", load_binary_test_plan),
        ("calculate_matrix", "matrix", load_matrix_test_plan),
        (
            "calculate_streamline",
            "streamline",
            load_streamline_test_plan,
        ),
        ("board_calculate_commissions", "board", load_board_test_plan),
    ];
    for (op, structure, load) in plans {
        load(&mut worker);
        let (code, message) = calculation_refusal(&mut worker, op, structure, Some(UNKNOWN));
        assert_eq!(code, "PLAN_STRUCTURE_NOT_FOUND", "{op}");
        assert_eq!(
            message,
            format!("the loaded plan has no structure with id {UNKNOWN}"),
            "{op}"
        );
    }

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn calculate_ops_report_a_structure_not_held_before_an_unknown_plan_structure() {
    let mut worker = worker_for_calculations();
    let ops = CALCULATIONS.map(|(op, _, _, _)| op);
    for op in ops.into_iter().filter(|op| op.starts_with("calculate_")) {
        let (code, message) = calculation_refusal(&mut worker, op, "absent", Some(UNKNOWN));
        assert_eq!(code, "STRUCTURE_NOT_FOUND", "{op}");
        assert_eq!(message, "structure 'absent' not found", "{op}");
    }

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn calculations_refuse_a_request_with_no_plan_structure_id() {
    let mut worker = worker_for_calculations();
    for (op, structure, _, _) in CALCULATIONS {
        let (code, message) = calculation_refusal(&mut worker, op, structure, None);
        assert_eq!(code, "INVALID_PARAMS", "{op}");
        assert!(
            message.contains("missing field `plan_structure_id`"),
            "{op}: {message}"
        );
    }

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn one_tree_is_paid_under_two_plan_structures() {
    let mut plan: serde_json::Value = serde_json::from_str(TEST_PLAN_JSON).unwrap();
    let mut second = plan["structures"][0].clone();
    second["config"]["id"] = BOARD.into();
    second["config"]["name"] = "Second".into();
    second["config"]["level_commission"]["broad_commission_percent"] = serde_json::json!(0.2);
    plan["structures"].as_array_mut().unwrap().push(second);
    let mut worker = common::spawn_worker();
    let resp = send_load_plan(&mut worker, &plan.to_string());
    assert!(resp.contains(r#""ok":true"#), "load_plan failed: {resp}");
    build_three_node_chain(&mut worker);

    for (id, amount) in [(UNILEVEL, 2.0), (BOARD, 1.0)] {
        let request = format!(
            r#"{{"id":"two","op":"calculate_unilevel","params":{{"structure":"{TREE_NAME}","plan_structure_id":"{id}","snapshots":{},"volume":[{{"source_id":"{GRANDCHILD}","cv_amount":100.0}}]}}}}"#,
            snapshots_json("member", &[ROOT, CHILD, GRANDCHILD])
        );
        let resp = common::send_receive(&mut worker, &request);
        let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
        let earnings = parsed["result"]["earnings"].as_array().expect(&resp);
        assert_eq!(earnings.len(), 2, "{resp}");
        for earning in earnings {
            assert_eq!(earning["dollar_amount"].as_f64(), Some(amount), "{resp}");
        }
    }

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// Compile-time completeness gate. Every StructureConfig variant must map to a
/// commission op here. Adding a variant without an arm fails to compile the
/// test crate (this fn is test-only), which forces the new op to be named (and
/// therefore wired). This holds only while StructureConfig stays exhaustive: if
/// it ever becomes `#[non_exhaustive]`, Rust would require a `_` arm here and
/// quietly defeat the gate. `allow(dead_code)`: the function exists for its
/// exhaustive match, not to be called.
#[allow(dead_code)]
fn commission_op(structure: &StructureConfig) -> &'static str {
    match structure {
        StructureConfig::Unilevel(_) => "calculate_unilevel",
        StructureConfig::Binary(_) => "calculate_binary_pairing",
        StructureConfig::Matrix(_) => "calculate_matrix",
        StructureConfig::Stairstep(_) => "calculate_stairstep",
        StructureConfig::Generation(_) => "calculate_generation",
        StructureConfig::Streamline(_) => "calculate_streamline",
        StructureConfig::BoardPlan(_) => "board_calculate_commissions",
    }
}

#[test]
fn every_structure_type_has_a_dispatchable_commission_op() {
    // Runtime gate: each op below dispatches to a handler. A dispatched op
    // returns a typed error (NO_PLAN, etc.) on empty params, never UNKNOWN_OP.
    //
    // Primary gate is commission_op above: its exhaustive match is compile-time,
    // so adding a StructureConfig variant without an arm fails to compile the
    // test crate and forces you to name the op. This list is the runtime half:
    // it confirms the named ops actually dispatch. The two are not auto-synced.
    // When commission_op stops compiling on a new variant, name the op there,
    // then add the same string here and bump EXPECTED_OPS. The count assert only
    // flags a mismatch between EXPECTED_OPS and this list; it cannot see an op
    // named in commission_op but never added here. The backstop for that gap is
    // the per-op integration test every real calculator gets, where an unwired
    // op returns UNKNOWN_OP. Fully single-sourcing the list would need enum
    // reflection over StructureConfig, which is not worth it for this gate.
    const EXPECTED_OPS: usize = 7;
    let ops = [
        "calculate_unilevel",
        "calculate_binary_pairing",
        "calculate_matrix",
        "calculate_stairstep",
        "calculate_generation",
        "calculate_streamline",
        "board_calculate_commissions",
    ];
    assert_eq!(
        ops.len(),
        EXPECTED_OPS,
        "ops list is out of sync with commission_op's StructureConfig arms"
    );

    let mut worker = common::spawn_worker();
    for op in ops {
        let resp = common::send_receive(
            &mut worker,
            &format!(r#"{{"id":"gate","op":"{}","params":{{}}}}"#, op),
        );
        assert!(
            !resp.contains("UNKNOWN_OP"),
            "op '{}' is not dispatched (orphaned calculator?): {}",
            op,
            resp
        );
    }
    drop(worker.stdin.take());
    worker.wait().unwrap();
}

// ---- HEU-706: inconsistent restores ----------------------------------------
//
// Each test takes a snapshot from a live engine, mutates exactly one field in
// the returned JSON, and restores it under a new name. Mutating a real snapshot
// keeps the shape right by construction, so a failure means the invariant broke
// rather than that the hand-written JSON was wrong.

/// Takes a snapshot of `structure` and returns its `data` payload.
fn take_snapshot_data(worker: &mut std::process::Child, structure: &str) -> serde_json::Value {
    let resp = common::send_receive(
        worker,
        &format!(
            r#"{{"id":"snap","op":"take_snapshot","params":{{"structure":"{}"}}}}"#,
            structure
        ),
    );
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert!(
        parsed["ok"].as_bool().unwrap_or(false),
        "take_snapshot failed: {}",
        resp
    );
    parsed["result"]["data"].clone()
}

/// Restores `data` under `name` and returns the raw response.
fn restore_under(
    worker: &mut std::process::Child,
    name: &str,
    tree_type: &str,
    data: serde_json::Value,
) -> String {
    let req = serde_json::json!({
        "id": "restore-bad",
        "op": "restore_snapshot",
        "params": { "structure": name, "format": 2, "tree_type": tree_type, "data": data }
    });
    common::send_receive(worker, &req.to_string())
}

/// Asserts the code and every fragment the message must carry.
fn assert_inconsistent(resp: &str, observations: &[&str]) {
    assert!(
        resp.contains(r#""ok":false"#) && resp.contains("INCONSISTENT_SNAPSHOT"),
        "expected INCONSISTENT_SNAPSHOT, got: {}",
        resp
    );
    for observation in observations {
        assert!(
            resp.contains(observation),
            "expected the message to report {:?}, got: {}",
            observation,
            resp
        );
    }
}

#[test]
fn restore_rejects_a_unilevel_index_past_the_end() {
    let mut worker = common::spawn_worker();
    build_three_node_chain(&mut worker);

    let mut data = take_snapshot_data(&mut worker, TREE_NAME);
    data["arena"]["index"]
        .as_object_mut()
        .expect("unilevel snapshot should carry arena.index")
        .insert(
            "11111111-1111-1111-1111-111111111111".to_string(),
            serde_json::json!(99),
        );

    let resp = restore_under(&mut worker, "R1", "unilevel", data);
    assert_inconsistent(&resp, &["the index maps", "the arena holds"]);

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn restore_rejects_a_unilevel_index_on_a_tombstone() {
    // A removal frees a slot. Pointing an index entry at it is in range and
    // dead, which a bounds-only check would accept.
    let mut worker = common::spawn_worker();
    build_three_node_chain(&mut worker);
    seed(&mut worker, TREE_NAME, &[leaf_step(GRANDCHILD)]);

    let mut data = take_snapshot_data(&mut worker, TREE_NAME);
    let freed = data["arena"]["free_list"][0].clone();
    assert!(!freed.is_null(), "arena.free_list[0] is null in: {}", data);
    data["arena"]["index"]
        .as_object_mut()
        .expect("unilevel snapshot should carry arena.index")
        .insert("22222222-2222-2222-2222-222222222222".to_string(), freed);

    let resp = restore_under(&mut worker, "R2", "unilevel", data);
    assert_inconsistent(&resp, &["the index maps", "that slot is a tombstone"]);

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn restore_rejects_a_unilevel_sponsor_cycle() {
    let mut worker = common::spawn_worker();
    build_three_node_chain(&mut worker);

    let mut data = take_snapshot_data(&mut worker, TREE_NAME);
    data["arena"]["nodes"][0]["sponsored"] = serde_json::json!([]);
    data["arena"]["nodes"][1]["sponsor"] = serde_json::json!(2);
    data["arena"]["nodes"][2]["sponsored"] = serde_json::json!([1]);

    let resp = restore_under(&mut worker, "Cycle", "unilevel", data);
    assert_inconsistent(
        &resp,
        &["the sponsor chain from node slot 1 reaches node slot 1 twice"],
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn restore_rejects_a_binary_child_slot_past_the_end() {
    let mut worker = common::spawn_worker();
    create_binary_tree(&mut worker, "BinTree");
    seed(
        &mut worker,
        "BinTree",
        &[root_step("aaaaaaaa-0000-0000-0000-000000000001", 100)],
    );

    let mut data = take_snapshot_data(&mut worker, "BinTree");
    let slots = data["slots"].as_object_mut().expect("binary carries slots");
    let key = slots.keys().next().cloned().expect("one slots entry");
    slots.insert(key, serde_json::json!([99, null]));

    let resp = restore_under(&mut worker, "R3", "binary", data);
    assert_inconsistent(
        &resp,
        &["the child slot map names node slot", "the arena holds"],
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn restore_rejects_a_binary_child_its_parent_does_not_list() {
    let mut worker = common::spawn_worker();
    create_binary_tree(&mut worker, "BinEdge");
    let root = "aaaaaaaa-0000-0000-0000-000000000001";
    seed(
        &mut worker,
        "BinEdge",
        &[
            root_step(root, 100),
            slot_step("aaaaaaaa-0000-0000-0000-000000000002", root, root, 0, 200),
        ],
    );

    let mut data = take_snapshot_data(&mut worker, "BinEdge");
    data["arena"]["nodes"][0]["children"] = serde_json::json!([]);

    let resp = restore_under(&mut worker, "BinEdge2", "binary", data);
    assert_inconsistent(
        &resp,
        &[
            "parent on node slot 1 names node slot 0",
            "children on node slot 0 does not name node slot 1",
        ],
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// Returns a snapshot of a tree whose arena holds exactly one tombstone.
fn snapshot_with_one_tombstone(
    worker: &mut std::process::Child,
    name: &str,
    tree_type: &str,
) -> serde_json::Value {
    let root = "cccccccc-0000-0000-0000-000000000001";
    let mut create = serde_json::json!({ "structure": name, "tree_type": tree_type });
    if tree_type == "matrix" {
        create["width"] = serde_json::json!(3);
        create["spillover"] = serde_json::json!("breadth_first");
    }
    let request = serde_json::json!({ "id": "t0", "op": "create_tree", "params": create });
    let resp = common::send_receive(worker, &request.to_string());
    assert!(resp.contains(r#""ok":true"#), "setup failed: {}", resp);
    let mut steps = vec![root_step(root, 100)];
    for (position, child) in [
        "cccccccc-0000-0000-0000-000000000002",
        "cccccccc-0000-0000-0000-000000000003",
    ]
    .into_iter()
    .enumerate()
    {
        steps.push(if tree_type == "unilevel" {
            child_step(child, root, root, 200)
        } else {
            slot_step(child, root, root, position as u8, 200)
        });
    }
    seed(worker, name, &steps);
    seed(
        worker,
        name,
        &[leaf_step("cccccccc-0000-0000-0000-000000000002")],
    );

    let data = take_snapshot_data(worker, name);
    assert_eq!(
        data["arena"]["free_list"],
        serde_json::json!([1]),
        "expected slot 1 as the only free slot in: {}",
        data
    );
    data
}

#[test]
fn restore_rejects_a_tombstone_the_free_list_leaves_out() {
    for tree_type in ["unilevel", "binary", "matrix"] {
        let mut worker = common::spawn_worker();
        let mut data = snapshot_with_one_tombstone(&mut worker, "Freed", tree_type);

        let resp = restore_under(&mut worker, "FreedCopy", tree_type, data.clone());
        assert!(
            resp.contains(r#""ok":true"#),
            "{}: the unedited snapshot should restore, got: {}",
            tree_type,
            resp
        );

        data["arena"]["free_list"] = serde_json::json!([]);
        let resp = restore_under(&mut worker, "FreedBad", tree_type, data);
        assert_inconsistent(
            &resp,
            &["node slot 1 is a tombstone; the free list does not name it"],
        );

        drop(worker.stdin.take());
        worker.wait().unwrap();
    }
}

#[test]
fn restore_rejects_a_streamline_stream_whose_free_list_leaves_out_a_tombstone() {
    let mut worker = common::spawn_worker();
    let mut data: serde_json::Value = serde_json::from_str(SL_MIXED_SNAPSHOT).unwrap();
    data["streams"]["1"]["tree"]["arena"]["nodes"]
        .as_array_mut()
        .expect("stream 1 should carry arena.nodes")
        .push(serde_json::json!({
            "user_id": "00000000-0000-0000-0000-000000000000",
            "parent": null,
            "children": [],
            "sponsor": null,
            "sponsored": [],
            "depth": 0,
            "enrolled_at": 0
        }));

    let mut freed = data.clone();
    freed["streams"]["1"]["tree"]["arena"]["free_list"] = serde_json::json!([2]);
    let resp = restore_under(&mut worker, "SlFreed", "streamline", freed);
    assert!(
        resp.contains(r#""ok":true"#),
        "the same snapshot with slot 2 on the free list should restore, got: {}",
        resp
    );

    let resp = restore_under(&mut worker, SL_STRUCTURE, "streamline", data);
    assert_inconsistent(
        &resp,
        &["stream 1 is inconsistent: node slot 2 is a tombstone; the free list does not name it"],
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn restore_rejects_a_matrix_slot_vector_of_the_wrong_width() {
    let mut worker = common::spawn_worker();
    create_matrix_tree(&mut worker, "MatTree");
    seed(
        &mut worker,
        "MatTree",
        &[root_step("bbbbbbbb-0000-0000-0000-000000000001", 100)],
    );

    let mut data = take_snapshot_data(&mut worker, "MatTree");
    let slots = data["slots"].as_object_mut().expect("matrix carries slots");
    let key = slots.keys().next().cloned().expect("one slots entry");
    let vector = slots[&key]
        .as_array()
        .expect("matrix slots entry should be an array");
    let (_, shortened) = vector
        .split_last()
        .expect("slot vector should not be empty");
    let shortened = shortened.to_vec();
    slots.insert(key, serde_json::Value::Array(shortened));

    let resp = restore_under(&mut worker, "R4", "matrix", data);
    assert_inconsistent(&resp, &["child slots; the tree width is"]);

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// Board ids in `BP_PENDING_SNAPSHOT`.
const BP_FULL: &str = "aaaaaaaa-0000-0000-0000-000000000001";
const BP_OPEN: &str = "aaaaaaaa-0000-0000-0000-000000000002";

/// A 2x1 SponsorBoard engine at cascade bound 1. Board `BP_FULL` is full. Its
/// root is sponsored by the root of board `BP_OPEN`, which has one opening.
const BP_PENDING_SNAPSHOT: &str = r#"{
    "width": 2, "height": 1, "total_positions": 3,
    "boards": {
        "aaaaaaaa-0000-0000-0000-000000000001": {
            "id": "aaaaaaaa-0000-0000-0000-000000000001",
            "positions": [
                "cccccccc-0000-0000-0000-000000000001",
                "cccccccc-0000-0000-0000-000000000002",
                "cccccccc-0000-0000-0000-000000000003"
            ],
            "created_at": 1, "seq": 1, "last_activity_at": 1, "parent_board_id": null
        },
        "aaaaaaaa-0000-0000-0000-000000000002": {
            "id": "aaaaaaaa-0000-0000-0000-000000000002",
            "positions": [
                "cccccccc-0000-0000-0000-000000000004",
                "cccccccc-0000-0000-0000-000000000005",
                null
            ],
            "created_at": 2, "seq": 2, "last_activity_at": 2, "parent_board_id": null
        }
    },
    "member_boards": {
        "cccccccc-0000-0000-0000-000000000001": "aaaaaaaa-0000-0000-0000-000000000001",
        "cccccccc-0000-0000-0000-000000000002": "aaaaaaaa-0000-0000-0000-000000000001",
        "cccccccc-0000-0000-0000-000000000003": "aaaaaaaa-0000-0000-0000-000000000001",
        "cccccccc-0000-0000-0000-000000000004": "aaaaaaaa-0000-0000-0000-000000000002",
        "cccccccc-0000-0000-0000-000000000005": "aaaaaaaa-0000-0000-0000-000000000002"
    },
    "sponsor_map": {
        "cccccccc-0000-0000-0000-000000000001": "cccccccc-0000-0000-0000-000000000004",
        "cccccccc-0000-0000-0000-000000000002": "cccccccc-0000-0000-0000-000000000001",
        "cccccccc-0000-0000-0000-000000000003": "cccccccc-0000-0000-0000-000000000001",
        "cccccccc-0000-0000-0000-000000000004": "cccccccc-0000-0000-0000-000000000004",
        "cccccccc-0000-0000-0000-000000000005": "cccccccc-0000-0000-0000-000000000004"
    },
    "displaced_members": [],
    "next_board_seq": 3,
    "config": {
        "cycle_commission": 500.0, "re_entry_enabled": true,
        "re_entry_position": "sponsor_board", "max_cycles_per_period": 4,
        "max_cascade_depth": 1, "stall_threshold_periods": 3,
        "inactive_compression": false
    }
}"#;

#[test]
fn restore_keeps_a_full_board_full() {
    let mut worker = common::spawn_worker();
    let data: serde_json::Value = serde_json::from_str(BP_PENDING_SNAPSHOT).unwrap();
    restore_expecting_success(&mut worker, "BpPending", "board_plan", data);

    let board = query(
        &mut worker,
        &format!(
            r#"{{"id":"bs","op":"board_get_state","params":{{"structure":"BpPending","board_id":"{}"}}}}"#,
            BP_FULL
        ),
    );

    assert_eq!(
        board["positions"],
        serde_json::json!([
            "cccccccc-0000-0000-0000-000000000001",
            "cccccccc-0000-0000-0000-000000000002",
            "cccccccc-0000-0000-0000-000000000003"
        ]),
        "restore should not cycle a full board: {}",
        board
    );
    assert_eq!(
        board["seq"], 1,
        "board_get_state should report seq: {}",
        board
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn restore_rejects_a_repeated_board_seq() {
    let mut worker = common::spawn_worker();
    let mut data: serde_json::Value = serde_json::from_str(BP_PENDING_SNAPSHOT).unwrap();
    data["boards"][BP_OPEN]["seq"] = serde_json::json!(1);

    let resp = restore_under(&mut worker, "BpSeq", "board_plan", data);

    assert_inconsistent(&resp, &["both carry seq 1"]);

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn board_dissolve_refuses_a_full_board() {
    let mut worker = common::spawn_worker();
    let data: serde_json::Value = serde_json::from_str(BP_PENDING_SNAPSHOT).unwrap();
    restore_expecting_success(&mut worker, "BpFull", "board_plan", data);
    let before = take_snapshot_data(&mut worker, "BpFull");

    let resp = common::send_receive(
        &mut worker,
        &format!(
            r#"{{"id":"bd","op":"board_dissolve","params":{{"structure":"BpFull","board_id":"{}","timestamp":10}}}}"#,
            BP_FULL
        ),
    );

    assert!(
        resp.contains(r#""ok":false"#)
            && resp.contains("BOARD_FULL")
            && resp.contains("has 3 of 3 positions filled"),
        "expected BOARD_FULL with the counts it read, got: {}",
        resp
    );
    assert_eq!(
        take_snapshot_data(&mut worker, "BpFull"),
        before,
        "take_snapshot differs after a refused dissolve"
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn board_dissolve_reports_the_drain_that_followed() {
    let mut worker = common::spawn_worker();
    let data: serde_json::Value = serde_json::from_str(BP_PENDING_SNAPSHOT).unwrap();
    restore_expecting_success(&mut worker, "BpDrain", "board_plan", data);

    let result = query(
        &mut worker,
        &format!(
            r#"{{"id":"bd","op":"board_dissolve","params":{{"structure":"BpDrain","board_id":"{}","timestamp":10}}}}"#,
            BP_OPEN
        ),
    );

    assert_eq!(result["dissolved_board_id"], BP_OPEN);
    assert_eq!(
        result["displaced_members"],
        serde_json::json!([
            "cccccccc-0000-0000-0000-000000000004",
            "cccccccc-0000-0000-0000-000000000005"
        ])
    );
    let events = result["cycle_events"].as_array().unwrap_or_else(|| {
        panic!(
            "board_dissolve result has no cycle_events array: {}",
            result
        )
    });
    assert_eq!(
        events.len(),
        1,
        "expected 1 cycle event, got {}: {}",
        events.len(),
        result
    );
    assert_eq!(events[0]["board_id"], BP_FULL);
    assert_eq!(
        events[0]["cycled_member"],
        "cccccccc-0000-0000-0000-000000000001"
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn restore_rejects_a_board_member_on_an_absent_board() {
    let mut worker = common::spawn_worker();
    let create = serde_json::json!({
        "id": "bp-create",
        "op": "create_board_plan",
        "params": {
            "structure": "BpSnap", "width": 2, "height": 2,
            "config": {
                "cycle_commission": 500.0, "re_entry_enabled": true,
                "re_entry_position": "bottom", "max_cycles_per_period": 4,
                "max_cascade_depth": 10, "stall_threshold_periods": 3,
                "inactive_compression": false
            },
            "timestamp": 0
        }
    });
    let resp = common::send_receive(&mut worker, &create.to_string());
    assert!(
        resp.contains(r#""ok":true"#),
        "create_board_plan failed: {}",
        resp
    );
    let add = serde_json::json!({
        "id": "bp-add", "op": "board_add_member",
        "params": {
            "structure": "BpSnap",
            "user_id": "cccccccc-0000-0000-0000-000000000001",
            "sponsor_id": "cccccccc-0000-0000-0000-000000000001",
            "timestamp": 1
        }
    });
    let resp = common::send_receive(&mut worker, &add.to_string());
    assert!(
        resp.contains(r#""ok":true"#),
        "board_add_member failed: {}",
        resp
    );

    let mut data = take_snapshot_data(&mut worker, "BpSnap");
    let members = data["member_boards"]
        .as_object_mut()
        .expect("board plan carries member_boards");
    let key = members.keys().next().cloned().expect("one member");
    members.insert(
        key,
        serde_json::json!("dddddddd-0000-0000-0000-000000000009"),
    );

    let resp = restore_under(&mut worker, "R5", "board_plan", data);
    assert_inconsistent(&resp, &["the engine holds no such board"]);

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn restore_rejects_a_board_occupant_above_an_open_position() {
    let mut worker = common::spawn_worker();
    let create = serde_json::json!({
        "id": "bp-create",
        "op": "create_board_plan",
        "params": {
            "structure": "BpGap", "width": 2, "height": 2,
            "config": {
                "cycle_commission": 500.0, "re_entry_enabled": true,
                "re_entry_position": "bottom", "max_cycles_per_period": 4,
                "max_cascade_depth": 10, "stall_threshold_periods": 3,
                "inactive_compression": false
            },
            "timestamp": 0
        }
    });
    let resp = common::send_receive(&mut worker, &create.to_string());
    assert!(
        resp.contains(r#""ok":true"#),
        "create_board_plan failed: {}",
        resp
    );
    let member = "cccccccc-0000-0000-0000-000000000001";
    let add = serde_json::json!({
        "id": "bp-add", "op": "board_add_member",
        "params": { "structure": "BpGap", "user_id": member, "sponsor_id": member, "timestamp": 1 }
    });
    let resp = common::send_receive(&mut worker, &add.to_string());
    assert!(
        resp.contains(r#""ok":true"#),
        "board_add_member failed: {}",
        resp
    );

    let mut data = take_snapshot_data(&mut worker, "BpGap");
    let board = data["boards"]
        .as_object_mut()
        .expect("board plan carries boards")
        .values_mut()
        .next()
        .expect("one board");
    board["positions"] = serde_json::json!([null, member, null, null, null, null, null]);

    let resp = restore_under(&mut worker, "BpGap2", "board_plan", data);
    assert_inconsistent(&resp, &["has position 0 open and position 1 occupied"]);

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn restore_rejects_a_zero_cascade_bound() {
    let mut worker = common::spawn_worker();
    let create = serde_json::json!({
        "id": "bp-create", "op": "create_board_plan",
        "params": {
            "structure": "BpZeroSnap", "width": 2, "height": 1,
            "config": {
                "cycle_commission": 500.0, "re_entry_enabled": true,
                "re_entry_position": "bottom", "max_cycles_per_period": 4,
                "max_cascade_depth": 10, "stall_threshold_periods": 3,
                "inactive_compression": false
            },
            "timestamp": 0
        }
    });
    let resp = common::send_receive(&mut worker, &create.to_string());
    assert!(
        resp.contains(r#""ok":true"#),
        "create_board_plan failed: {}",
        resp
    );
    let mut data = take_snapshot_data(&mut worker, "BpZeroSnap");
    data["config"]["max_cascade_depth"] = serde_json::json!(0);

    let resp = restore_under(&mut worker, "BpZeroSnap2", "board_plan", data);

    assert!(
        resp.contains(r#""ok":false"#)
            && resp.contains("INVALID_PARAMS")
            && resp.contains("expected a nonzero u32"),
        "expected INVALID_PARAMS naming the zero bound, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn restore_rejects_a_streamline_user_not_in_the_stream_tree() {
    // The state HEU-706 was filed for: user_streams names a stream whose tree
    // does not hold the user.
    let mut worker = common::spawn_worker();
    create_streamline(&mut worker);
    sl_add_member(&mut worker, "sl-a", SL_USER1, ROOT, 1001);

    let mut data = take_snapshot_data(&mut worker, SL_STRUCTURE);
    data["user_streams"]
        .as_object_mut()
        .expect("streamline carries user_streams")
        .insert(
            "eeeeeeee-0000-0000-0000-000000000001".to_string(),
            serde_json::json!([1]),
        );

    let resp = restore_under(&mut worker, "R6", "streamline", data);
    assert_inconsistent(
        &resp,
        &[
            "user_streams lists stream",
            "that stream's tree does not hold them",
        ],
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn restore_rejects_a_streamline_nested_arena_fault() {
    // The fault is inside one Stream's tree, so the Stream wrapper is what
    // names which stream failed.
    let mut worker = common::spawn_worker();
    create_streamline(&mut worker);
    sl_add_member(&mut worker, "sl-a", SL_USER1, ROOT, 1001);

    let mut data = take_snapshot_data(&mut worker, SL_STRUCTURE);
    let streams = data["streams"].as_object_mut().expect("streams map");
    let key = streams.keys().next().cloned().expect("one stream");
    streams[&key]["tree"]["arena"]["index"]
        .as_object_mut()
        .expect("nested arena index")
        .insert(
            "ffffffff-0000-0000-0000-000000000001".to_string(),
            serde_json::json!(99),
        );

    let resp = restore_under(&mut worker, "R7", "streamline", data);
    assert_inconsistent(&resp, &["stream 1 is inconsistent", "the arena holds"]);

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn restore_rejects_undeserializable_data_with_invalid_params() {
    // The two codes must be told apart. Without this the suite proves
    // INCONSISTENT_SNAPSHOT is returned but never that it is returned for a
    // different reason than INVALID_PARAMS.
    let mut worker = common::spawn_worker();

    let resp = restore_under(
        &mut worker,
        "R8",
        "unilevel",
        serde_json::json!({"not_an_arena": true}),
    );
    assert!(
        resp.contains(r#""ok":false"#) && resp.contains("INVALID_PARAMS"),
        "expected INVALID_PARAMS, got: {}",
        resp
    );
    assert!(
        !resp.contains("INCONSISTENT_SNAPSHOT"),
        "a shape that will not deserialize must not report INCONSISTENT_SNAPSHOT, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn restore_refuses_a_streamline_snapshot_without_true_sponsors() {
    let mut worker = common::spawn_worker();
    let mut data: serde_json::Value = serde_json::from_str(SL_MIXED_SNAPSHOT).unwrap();
    data.as_object_mut()
        .expect("a streamline snapshot is an object")
        .remove("true_sponsors")
        .expect("the fixture carries true_sponsors");

    let resp = restore_under(&mut worker, "NoTrue", "streamline", data);

    assert!(
        resp.contains(r#""ok":false"#)
            && resp.contains("INVALID_PARAMS")
            && resp.contains("missing field `true_sponsors`"),
        "expected INVALID_PARAMS naming true_sponsors, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

// ---- HEU-854: restoring over an existing structure --------------------------

#[test]
fn restore_over_an_existing_structure_is_refused_and_leaves_it_unchanged() {
    let mut worker = common::spawn_worker();
    build_three_node_chain(&mut worker);
    let snapshot_request = format!(
        r#"{{"id":"snap","op":"take_snapshot","params":{{"structure":"{}"}}}}"#,
        TREE_NAME
    );
    let before = query(&mut worker, &snapshot_request);

    create_tree(&mut worker, "Empty");
    let payload = take_snapshot_data(&mut worker, "Empty");
    assert_ne!(
        payload, before["data"],
        "the restore payload equals the existing structure's snapshot data"
    );

    let resp = restore_under(&mut worker, TREE_NAME, "unilevel", payload);
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert_eq!(parsed["ok"], false, "response: {}", resp);
    assert_eq!(parsed["error"]["code"], "TREE_EXISTS", "response: {}", resp);
    assert_eq!(
        parsed["error"]["message"],
        format!(
            "structure '{}' already exists; drop it with drop_structure before restoring",
            TREE_NAME
        ),
        "response: {}",
        resp
    );

    let after = query(&mut worker, &snapshot_request);
    assert_eq!(
        after, before,
        "take_snapshot of '{}' differs after the refused restore",
        TREE_NAME
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

// ---- HEU-706: snapshots the engine produced still restore -------------------
//
// A validator that rejects a snapshot the engine itself produced is worse than
// the gap it closes, and only a positive test catches that. Each case builds a
// state a strict validator is most likely to reject, round-trips it, and
// compares a named query on both copies.
//
// A failure here means a validator is too strict, not that the test is wrong.

/// Restores `data` under `name` and asserts the restore was accepted.
fn restore_expecting_success(
    worker: &mut std::process::Child,
    name: &str,
    tree_type: &str,
    data: serde_json::Value,
) {
    let resp = restore_under(worker, name, tree_type, data);
    assert!(
        resp.contains(r#""ok":true"#),
        "a snapshot the engine produced was rejected on restore: {}",
        resp
    );
}

fn query(worker: &mut std::process::Child, request: &str) -> serde_json::Value {
    let resp = common::send_receive(worker, request);
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert!(
        parsed["ok"].as_bool().unwrap_or(false),
        "query failed: {}",
        resp
    );
    parsed["result"].clone()
}

#[test]
fn unilevel_snapshot_round_trip_survives_a_tombstone() {
    // A removal leaves a tombstoned slot and a non-empty free list, which is
    // the arena state the liveness checks are most likely to over-reject.
    let mut worker = common::spawn_worker();
    build_three_node_chain(&mut worker);
    seed(&mut worker, TREE_NAME, &[leaf_step(GRANDCHILD)]);

    let data = take_snapshot_data(&mut worker, TREE_NAME);
    assert!(
        !data["arena"]["free_list"].as_array().unwrap().is_empty(),
        "the fixture should carry a free slot: {}",
        data
    );
    restore_expecting_success(&mut worker, "URT", "unilevel", data);

    let before = query(
        &mut worker,
        &format!(
            r#"{{"id":"q1","op":"get_downline","params":{{"structure":"{}","user_id":"{}","depth":10}}}}"#,
            TREE_NAME, ROOT
        ),
    );
    let after = query(
        &mut worker,
        &format!(
            r#"{{"id":"q2","op":"get_downline","params":{{"structure":"URT","user_id":"{}","depth":10}}}}"#,
            ROOT
        ),
    );
    assert_eq!(
        before, after,
        "the restored downline differs from the original"
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn binary_snapshot_round_trip_survives_a_vacated_slot() {
    let mut worker = common::spawn_worker();
    create_binary_tree(&mut worker, "BRT");
    let root = "aaaaaaaa-0000-0000-0000-000000000001";
    let left = "aaaaaaaa-0000-0000-0000-000000000002";
    let right = "aaaaaaaa-0000-0000-0000-000000000003";
    seed(
        &mut worker,
        "BRT",
        &[
            root_step(root, 100),
            slot_step(left, root, root, 0, 200),
            slot_step(right, root, root, 1, 300),
        ],
    );
    seed(&mut worker, "BRT", &[leaf_step(left)]);

    let data = take_snapshot_data(&mut worker, "BRT");
    assert!(
        !data["arena"]["free_list"]
            .as_array()
            .expect("binary snapshot should carry arena.free_list")
            .is_empty(),
        "the fixture should have vacated a slot: {}",
        data
    );
    restore_expecting_success(&mut worker, "BRT2", "binary", data);

    let before = query(
        &mut worker,
        &format!(
            r#"{{"id":"c1","op":"get_children","params":{{"structure":"BRT","user_id":"{}"}}}}"#,
            root
        ),
    );
    let after = query(
        &mut worker,
        &format!(
            r#"{{"id":"c2","op":"get_children","params":{{"structure":"BRT2","user_id":"{}"}}}}"#,
            root
        ),
    );
    assert_eq!(
        before, after,
        "the restored children differ from the original"
    );

    // get_children carries user_id, depth and enrolled_at but not the slot, so
    // a restore that moved the survivor into the vacated slot would compare
    // equal. get_position is what exposes the slot index.
    let pos_before = query(
        &mut worker,
        &format!(
            r#"{{"id":"bp1","op":"get_position","params":{{"structure":"BRT","user_id":"{}"}}}}"#,
            right
        ),
    );
    let pos_after = query(
        &mut worker,
        &format!(
            r#"{{"id":"bp2","op":"get_position","params":{{"structure":"BRT2","user_id":"{}"}}}}"#,
            right
        ),
    );
    assert_eq!(pos_before, pos_after, "the restored slot position differs");

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn matrix_snapshot_round_trip_keeps_positions() {
    let mut worker = common::spawn_worker();
    create_matrix_tree_with_width(&mut worker, "MRT", 2);
    let user = |n: u8| format!("bbbbbbbb-0000-0000-0000-00000000000{n}");
    let root = user(1);
    seed(
        &mut worker,
        "MRT",
        &[
            root_step(&root, 100),
            slot_step(&user(2), &root, &root, 0, 102),
            slot_step(&user(3), &root, &root, 1, 103),
            slot_step(&user(4), &user(2), &root, 0, 104),
            slot_step(&user(5), &user(2), &root, 1, 105),
        ],
    );
    seed(
        &mut worker,
        "MRT",
        &[serde_json::json!({"kind": "detach_subtree", "user_id": user(4), "to_tank": true})],
    );

    let data = take_snapshot_data(&mut worker, "MRT");
    assert!(
        !data["arena"]["free_list"]
            .as_array()
            .expect("matrix snapshot should carry arena.free_list")
            .is_empty(),
        "the snapshot carries no free slot: {}",
        data
    );
    let mut keys: Vec<&String> = data.as_object().expect("an object").keys().collect();
    keys.sort();
    assert_eq!(keys, ["arena", "slots", "width"]);
    restore_expecting_success(&mut worker, "MRT2", "matrix", data);

    // Not the root: the root's slot is trivially fixed, and the slots map is
    // what the assertions below read.
    let deep = user(5);
    let pos_before = query(
        &mut worker,
        &format!(
            r#"{{"id":"p1","op":"get_position","params":{{"structure":"MRT","user_id":"{}"}}}}"#,
            deep
        ),
    );
    assert!(
        pos_before["depth"].as_u64().unwrap_or(0) >= 2,
        "the fixture should have placed this user two levels down: {}",
        pos_before
    );
    let pos_after = query(
        &mut worker,
        &format!(
            r#"{{"id":"p2","op":"get_position","params":{{"structure":"MRT2","user_id":"{}"}}}}"#,
            deep
        ),
    );
    assert_eq!(pos_before, pos_after, "the restored position differs");

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn board_plan_snapshot_round_trip_survives_a_cycled_board() {
    // A 2x1 board holds three positions, so a fourth member cycles it and
    // leaves the displaced/re-entry state a strict validator might reject.
    let mut worker = common::spawn_worker();
    let create = serde_json::json!({
        "id": "bp-create", "op": "create_board_plan",
        "params": {
            "structure": "BPRT", "width": 2, "height": 1,
            "config": {
                "cycle_commission": 500.0, "re_entry_enabled": true,
                "re_entry_position": "bottom", "max_cycles_per_period": 4,
                "max_cascade_depth": 10, "stall_threshold_periods": 3,
                "inactive_compression": false
            },
            "timestamp": 0
        }
    });
    let resp = common::send_receive(&mut worker, &create.to_string());
    assert!(
        resp.contains(r#""ok":true"#),
        "create_board_plan failed: {}",
        resp
    );

    let first = "cccccccc-0000-0000-0000-000000000001";
    for n in 1..=4u8 {
        let user = format!("cccccccc-0000-0000-0000-00000000000{}", n);
        let add = serde_json::json!({
            "id": format!("bp-add-{}", n), "op": "board_add_member",
            "params": { "structure": "BPRT", "user_id": user, "sponsor_id": first, "timestamp": n as i64 }
        });
        let resp = common::send_receive(&mut worker, &add.to_string());
        assert!(
            resp.contains(r#""ok":true"#),
            "board_add_member {} failed: {}",
            n,
            resp
        );
    }

    // A dissolve is what leaves a member displaced. The cycling above does
    // not, which the assertion after the snapshot pins.
    let boards = query(
        &mut worker,
        r#"{"id":"bl0","op":"board_list","params":{"structure":"BPRT"}}"#,
    );
    // More than the one board it started with, so a cycle split it.
    assert!(
        boards
            .as_array()
            .expect("board_list returns an array")
            .len()
            > 1,
        "the fixture should have cycled and split: {}",
        boards
    );
    let doomed = boards.as_array().expect("board_list returns an array")[0]["id"]
        .as_str()
        .expect("a board id")
        .to_string();
    let resp = common::send_receive(
        &mut worker,
        &format!(
            r#"{{"id":"bd","op":"board_dissolve","params":{{"structure":"BPRT","board_id":"{}","timestamp":9}}}}"#,
            doomed
        ),
    );
    assert!(
        resp.contains(r#""ok":true"#),
        "board_dissolve failed: {}",
        resp
    );
    // Read the displacement off the dissolve's own result, so it is the
    // dissolve that is shown to cause it.
    let dissolved: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert!(
        !dissolved["result"]["displaced_members"]
            .as_array()
            .expect("a dissolve reports displaced_members")
            .is_empty(),
        "the dissolve should have displaced someone: {}",
        resp
    );

    let data = take_snapshot_data(&mut worker, "BPRT");
    assert!(
        !data["displaced_members"]
            .as_array()
            .expect("board plan snapshot should carry displaced_members")
            .is_empty(),
        "the fixture should have displaced a member: {}",
        data
    );
    restore_expecting_success(&mut worker, "BPRT2", "board_plan", data);

    // Compared in order.
    let before = query(
        &mut worker,
        r#"{"id":"bl1","op":"board_list","params":{"structure":"BPRT"}}"#,
    );
    let after = query(
        &mut worker,
        r#"{"id":"bl2","op":"board_list","params":{"structure":"BPRT2"}}"#,
    );
    assert_eq!(
        before, after,
        "the restored board list differs from the original"
    );
    assert!(
        before.as_array().is_some_and(|boards| !boards.is_empty()),
        "the restored engine should still hold boards"
    );

    // The listing above carries counts, not occupants, so a restore that
    // scrambled positions while preserving those counts would compare equal.
    // This is the query that shows who sits where.
    let survivor = before[0]["id"].as_str().expect("a board id").to_string();
    let state_before = query(
        &mut worker,
        &format!(
            r#"{{"id":"bs1","op":"board_get_state","params":{{"structure":"BPRT","board_id":"{}"}}}}"#,
            survivor
        ),
    );
    let state_after = query(
        &mut worker,
        &format!(
            r#"{{"id":"bs2","op":"board_get_state","params":{{"structure":"BPRT2","board_id":"{}"}}}}"#,
            survivor
        ),
    );
    assert_eq!(
        state_before, state_after,
        "the restored board occupants differ from the original"
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn streamline_snapshot_round_trip_survives_a_frozen_stream() {
    let mut worker = common::spawn_worker();
    create_streamline(&mut worker);
    sl_add_member(&mut worker, "sl-1", SL_USER1, ROOT, 1001);
    sl_add_member(&mut worker, "sl-2", SL_USER2, SL_USER1, 1002);
    let resp = common::send_receive(
        &mut worker,
        &format!(
            r#"{{"id":"sl-exp","op":"streamline_expand_streams","params":{{"structure":"{}","user_id":"{}","total_allowed":2,"timestamp":2000}}}}"#,
            SL_STRUCTURE, SL_USER1
        ),
    );
    assert!(resp.contains(r#""ok":true"#), "expand failed: {}", resp);
    let resp = common::send_receive(
        &mut worker,
        &format!(
            r#"{{"id":"sl-fr","op":"streamline_update_allowance","params":{{"structure":"{}","user_id":"{}","total_allowed":1,"timestamp":2001}}}}"#,
            SL_STRUCTURE, SL_USER1
        ),
    );
    assert!(resp.contains(r#""ok":true"#), "freeze failed: {}", resp);

    let data = take_snapshot_data(&mut worker, SL_STRUCTURE);
    restore_expecting_success(&mut worker, "SLRT", "streamline", data);

    let before = query(
        &mut worker,
        &format!(
            r#"{{"id":"l1","op":"streamline_list_streams","params":{{"structure":"{}"}}}}"#,
            SL_STRUCTURE
        ),
    );
    // Guard against a vacuous fixture: without a frozen stream this test
    // round-trips the same shape the simple case already covers.
    assert!(
        before.to_string().contains(r#""frozen":true"#),
        "the fixture should have frozen a stream: {}",
        before
    );
    let after = query(
        &mut worker,
        r#"{"id":"l2","op":"streamline_list_streams","params":{"structure":"SLRT"}}"#,
    );
    assert_eq!(
        before, after,
        "the restored stream list differs from the original"
    );

    let m_before = query(
        &mut worker,
        &format!(
            r#"{{"id":"m1","op":"streamline_get_member","params":{{"structure":"{}","user_id":"{}"}}}}"#,
            SL_STRUCTURE, SL_USER2
        ),
    );
    let m_after = query(
        &mut worker,
        &format!(
            r#"{{"id":"m2","op":"streamline_get_member","params":{{"structure":"SLRT","user_id":"{}"}}}}"#,
            SL_USER2
        ),
    );
    assert_eq!(m_before, m_after, "the restored member differs");

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn an_owners_exit_unfreezes_their_stream_across_a_restore() {
    let mut worker = common::spawn_worker();
    create_streamline(&mut worker);
    sl_add_member(&mut worker, "sl-1", SL_USER1, ROOT, 1001);
    sl_add_member(&mut worker, "sl-2", SL_USER2, SL_USER1, 1002);
    freeze_streams_owned_by(&mut worker, SL_USER1);
    let resp = common::send_receive(
        &mut worker,
        &format!(
            r#"{{"id":"rm","op":"streamline_remove_member","params":{{"structure":"{}","user_id":"{}","timestamp":3000}}}}"#,
            SL_STRUCTURE, SL_USER1
        ),
    );
    assert!(resp.contains(r#""ok":true"#), "remove failed: {resp}");

    let data = take_snapshot_data(&mut worker, SL_STRUCTURE);
    restore_expecting_success(&mut worker, "SLEXIT", "streamline", data);
    for structure in [SL_STRUCTURE, "SLEXIT"] {
        let listed = query(
            &mut worker,
            &format!(
                r#"{{"id":"l","op":"streamline_list_streams","params":{{"structure":"{structure}"}}}}"#
            ),
        );
        assert_eq!(listed[0]["frozen"], false, "{structure}: {listed}");
        assert_eq!(
            listed[0]["owner_id"], "00000000-0000-0000-0000-000000000000",
            "{structure}: {listed}"
        );
    }

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// A duplicate struct field in a snapshot payload is rejected.
#[test]
fn restore_snapshot_rejects_a_duplicate_struct_field() {
    let mut worker = common::spawn_worker();
    build_three_node_chain(&mut worker);

    let data = take_snapshot_data(&mut worker, TREE_NAME).to_string();
    let fields = data
        .strip_prefix('{')
        .and_then(|d| d.strip_suffix('}'))
        .expect("snapshot data is a JSON object");
    let duplicated = format!("{{{fields},{fields}}}");

    let resp = common::send_receive(
        &mut worker,
        &format!(
            r#"{{"id":"dup","op":"restore_snapshot","params":{{"structure":"Restored","format":2,"tree_type":"unilevel","data":{duplicated}}}}}"#
        ),
    );

    assert!(
        resp.contains(r#""ok":false"#) && resp.contains("INVALID_PARAMS"),
        "expected INVALID_PARAMS, got: {resp}"
    );
    assert!(
        resp.contains("duplicate field"),
        "expected the message to name the duplicate field, got: {resp}"
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// Nesting deeper than serde_json's recursion limit, under a field the tree
/// type ignores, restores.
#[test]
fn restore_snapshot_accepts_deep_nesting_under_an_ignored_field() {
    let mut worker = common::spawn_worker();
    build_three_node_chain(&mut worker);

    let data = take_snapshot_data(&mut worker, TREE_NAME).to_string();
    let fields = data
        .strip_prefix('{')
        .and_then(|d| d.strip_suffix('}'))
        .expect("snapshot data is a JSON object");
    // Deep enough to exceed the parser's nesting limit.
    let junk = format!("{}{}", "[".repeat(300), "]".repeat(300));
    let padded = format!(r#"{{{fields},"junk":{junk}}}"#);

    let resp = common::send_receive(
        &mut worker,
        &format!(
            r#"{{"id":"deep","op":"restore_snapshot","params":{{"structure":"Restored","format":2,"tree_type":"unilevel","data":{padded}}}}}"#
        ),
    );

    assert!(
        resp.contains(r#""ok":true"#),
        "expected the restore to succeed, got: {resp}"
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

// ---- snapshot format ---------------------------------------------------------

#[test]
fn restore_snapshot_refuses_any_format_but_2() {
    let mut worker = common::spawn_worker();
    build_three_node_chain(&mut worker);
    let taken = snapshot_response(&mut worker, TREE_NAME)["result"].clone();
    assert_eq!(taken["format"], 2, "take_snapshot returned: {taken}");

    for (format, message) in [
        (
            Some(1),
            "snapshot format is 1; this worker restores format 2",
        ),
        (
            Some(3),
            "snapshot format is 3; this worker restores format 2",
        ),
        (None, "missing field `format`"),
    ] {
        let mut params = serde_json::json!({
            "structure": "Restored", "tree_type": "unilevel", "data": []
        });
        if let Some(format) = format {
            params["format"] = serde_json::json!(format);
        }
        let req = serde_json::json!({"id": "fmt", "op": "restore_snapshot", "params": params});
        let resp = common::send_receive(&mut worker, &req.to_string());
        assert!(
            resp.contains("INVALID_PARAMS") && resp.contains(message),
            "format {format:?}: expected INVALID_PARAMS containing {message:?}, got: {resp}"
        );
        assert_not_restored(&mut worker, "Restored");
    }

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

// ---- restore_snapshot under another tree type --------------------------------

/// Builds a width-2 matrix with CHILD in slot 0, and returns its snapshot data.
fn two_node_matrix_snapshot(worker: &mut std::process::Child) -> serde_json::Value {
    create_matrix_tree_with_width(worker, TREE_NAME, 2);
    seed(
        worker,
        TREE_NAME,
        &[root_step(ROOT, 100), slot_step(CHILD, ROOT, ROOT, 0, 200)],
    );
    take_snapshot_data(worker, TREE_NAME)
}

/// Builds a binary tree named `name` with CHILD in the right slot under ROOT,
/// and returns its snapshot data.
fn right_slot_binary_snapshot(worker: &mut std::process::Child, name: &str) -> serde_json::Value {
    create_binary_tree(worker, name);
    seed(
        worker,
        name,
        &[root_step(ROOT, 100), slot_step(CHILD, ROOT, ROOT, 1, 200)],
    );
    take_snapshot_data(worker, name)
}

/// Asserts `resp` is an INVALID_PARAMS refusal whose message is exactly `message`.
fn assert_invalid_params_message(resp: &str, message: &str) {
    let parsed: serde_json::Value = serde_json::from_str(resp).unwrap();
    assert_eq!(parsed["ok"], false, "expected a refusal, got: {resp}");
    assert_eq!(parsed["error"]["code"], "INVALID_PARAMS", "got: {resp}");
    assert_eq!(parsed["error"]["message"], message, "got: {resp}");
}

/// Asserts the worker holds no structure named `name`.
fn assert_not_restored(worker: &mut std::process::Child, name: &str) {
    let resp = snapshot_response(worker, name);
    assert_eq!(
        resp["error"]["code"], "STRUCTURE_NOT_FOUND",
        "take_snapshot of {name} after the refused restore returned: {resp}"
    );
}

#[test]
fn restore_snapshot_refuses_a_matrix_snapshot_sent_as_unilevel() {
    let mut worker = common::spawn_worker();
    let data = two_node_matrix_snapshot(&mut worker);

    let resp = restore_under(&mut worker, "Restored", "unilevel", data);

    assert_invalid_params_message(
        &resp,
        "snapshot data carries fields a unilevel snapshot does not have: slots, width",
    );
    assert_not_restored(&mut worker, "Restored");

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn restore_snapshot_refuses_a_matrix_snapshot_sent_as_binary() {
    let mut worker = common::spawn_worker();
    let data = two_node_matrix_snapshot(&mut worker);

    let resp = restore_under(&mut worker, "Restored", "binary", data);

    assert_invalid_params_message(
        &resp,
        "snapshot data carries fields a binary snapshot does not have: width",
    );
    assert_not_restored(&mut worker, "Restored");

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn restore_snapshot_refuses_a_binary_snapshot_sent_as_unilevel() {
    let mut worker = common::spawn_worker();
    let data = right_slot_binary_snapshot(&mut worker, TREE_NAME);

    let resp = restore_under(&mut worker, "Restored", "unilevel", data);

    assert_invalid_params_message(
        &resp,
        "snapshot data carries fields a unilevel snapshot does not have: slots",
    );
    assert_not_restored(&mut worker, "Restored");

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn restore_snapshot_refuses_a_wide_matrix_snapshot_sent_as_binary() {
    let mut worker = common::spawn_worker();
    create_matrix_tree(&mut worker, TREE_NAME);
    seed(&mut worker, TREE_NAME, &[root_step(ROOT, 100)]);
    let data = take_snapshot_data(&mut worker, TREE_NAME);

    let resp = restore_under(&mut worker, "Restored", "binary", data);

    assert_invalid_params_message(
        &resp,
        "snapshot data carries fields a binary snapshot does not have: width",
    );
    assert_not_restored(&mut worker, "Restored");

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn restore_snapshot_keeps_missing_field_messages_for_a_poorer_snapshot() {
    let mut worker = common::spawn_worker();
    build_three_node_chain(&mut worker);
    let unilevel = take_snapshot_data(&mut worker, TREE_NAME);
    let binary = right_slot_binary_snapshot(&mut worker, "Bin");

    for (data, tree_type, expected) in [
        (
            &unilevel,
            "matrix",
            "failed to deserialize matrix snapshot: missing field `width`",
        ),
        (
            &unilevel,
            "binary",
            "failed to deserialize binary snapshot: missing field `slots`",
        ),
        (
            &binary,
            "matrix",
            "failed to deserialize matrix snapshot: missing field `width`",
        ),
    ] {
        let resp = restore_under(&mut worker, "Restored", tree_type, data.clone());
        assert!(
            resp.contains(r#""ok":false"#)
                && resp.contains("INVALID_PARAMS")
                && resp.contains(expected),
            "sent as {tree_type}: expected INVALID_PARAMS containing {expected:?}, got: {resp}"
        );
    }
    assert_not_restored(&mut worker, "Restored");

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn restore_snapshot_answers_tree_exists_before_a_field_mismatch() {
    let mut worker = common::spawn_worker();
    let data = two_node_matrix_snapshot(&mut worker);

    let resp = restore_under(&mut worker, TREE_NAME, "unilevel", data);

    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert_eq!(parsed["error"]["code"], "TREE_EXISTS", "got: {resp}");

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn restore_snapshot_refuses_an_escaped_foreign_key() {
    let mut worker = common::spawn_worker();
    build_three_node_chain(&mut worker);
    let data = take_snapshot_data(&mut worker, TREE_NAME).to_string();
    let fields = data
        .strip_prefix('{')
        .and_then(|d| d.strip_suffix('}'))
        .expect("snapshot data is a JSON object");
    let escaped_key = format!("w\\u{:04x}dth", 'i' as u32);

    let resp = common::send_receive(
        &mut worker,
        &format!(
            r#"{{"id":"esc","op":"restore_snapshot","params":{{"structure":"Restored","format":2,"tree_type":"unilevel","data":{{{fields},"{escaped_key}":2}}}}}}"#
        ),
    );

    assert_invalid_params_message(
        &resp,
        "snapshot data carries fields a unilevel snapshot does not have: width",
    );
    assert_not_restored(&mut worker, "Restored");

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn restore_snapshot_leaves_an_unowned_key_out_of_the_named_fields() {
    let mut worker = common::spawn_worker();
    build_three_node_chain(&mut worker);
    let mut data = take_snapshot_data(&mut worker, TREE_NAME);
    let object = data
        .as_object_mut()
        .expect("snapshot data is a JSON object");
    object.insert("junk".to_string(), serde_json::json!(1));
    object.insert("width".to_string(), serde_json::json!(2));

    let resp = restore_under(&mut worker, "Restored", "unilevel", data);

    assert_invalid_params_message(
        &resp,
        "snapshot data carries fields a unilevel snapshot does not have: width",
    );
    assert_not_restored(&mut worker, "Restored");

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

// ---- drop_structure ----------------------------------------------------------

/// Sends `drop_structure` for `name` and returns the parsed response.
fn drop_structure(worker: &mut std::process::Child, name: &str) -> serde_json::Value {
    let resp = common::send_receive(
        worker,
        &format!(
            r#"{{"id":"drop","op":"drop_structure","params":{{"structure":"{}"}}}}"#,
            name
        ),
    );
    serde_json::from_str(&resp).unwrap()
}

/// Sends `take_snapshot` for `name` and returns the parsed response.
fn snapshot_response(worker: &mut std::process::Child, name: &str) -> serde_json::Value {
    let resp = common::send_receive(
        worker,
        &format!(
            r#"{{"id":"snap","op":"take_snapshot","params":{{"structure":"{}"}}}}"#,
            name
        ),
    );
    serde_json::from_str(&resp).unwrap()
}

#[test]
fn drop_structure_removes_a_board_plan() {
    let mut worker = common::spawn_worker();
    let create = serde_json::json!({
        "id": "bp-create",
        "op": "create_board_plan",
        "params": {
            "structure": "BpDrop", "width": 2, "height": 2,
            "config": {
                "cycle_commission": 500.0, "re_entry_enabled": true,
                "re_entry_position": "bottom", "max_cycles_per_period": 4,
                "max_cascade_depth": 10, "stall_threshold_periods": 3,
                "inactive_compression": false
            },
            "timestamp": 0
        }
    });
    let resp = common::send_receive(&mut worker, &create.to_string());
    assert!(
        resp.contains(r#""ok":true"#),
        "create_board_plan failed: {}",
        resp
    );

    let dropped = drop_structure(&mut worker, "BpDrop");
    assert_eq!(dropped["ok"], true, "response: {}", dropped);
    assert_eq!(dropped["result"]["dropped"], true, "response: {}", dropped);

    let snap = snapshot_response(&mut worker, "BpDrop");
    assert_eq!(snap["ok"], false, "response: {}", snap);
    assert_eq!(
        snap["error"]["code"], "STRUCTURE_NOT_FOUND",
        "response: {}",
        snap
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn drop_structure_of_an_unknown_name_reports_false_and_keeps_others() {
    let mut worker = common::spawn_worker();
    create_tree(&mut worker, TREE_NAME);

    let dropped = drop_structure(&mut worker, "Missing");
    assert_eq!(dropped["ok"], true, "response: {}", dropped);
    assert_eq!(dropped["result"]["dropped"], false, "response: {}", dropped);

    take_snapshot_data(&mut worker, TREE_NAME);

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn drop_structure_without_a_name_is_refused_and_changes_nothing() {
    let mut worker = common::spawn_worker();
    create_tree(&mut worker, TREE_NAME);

    let resp = common::send_receive(
        &mut worker,
        r#"{"id":"drop","op":"drop_structure","params":{}}"#,
    );
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert_eq!(parsed["ok"], false, "response: {}", resp);
    assert_eq!(
        parsed["error"]["code"], "MISSING_PARAM",
        "response: {}",
        resp
    );

    take_snapshot_data(&mut worker, TREE_NAME);

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn drop_structure_then_restore_under_the_same_name_succeeds() {
    let mut worker = common::spawn_worker();
    build_three_node_chain(&mut worker);
    let data = take_snapshot_data(&mut worker, TREE_NAME);

    let first: serde_json::Value = serde_json::from_str(&restore_under(
        &mut worker,
        "Copy",
        "unilevel",
        data.clone(),
    ))
    .unwrap();
    assert_eq!(first["ok"], true, "first restore: {}", first);

    let dropped = drop_structure(&mut worker, "Copy");
    assert_eq!(dropped["result"]["dropped"], true, "response: {}", dropped);

    let second: serde_json::Value =
        serde_json::from_str(&restore_under(&mut worker, "Copy", "unilevel", data)).unwrap();
    assert_eq!(second["ok"], true, "second restore: {}", second);

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn drop_structure_leaves_the_loaded_plan_in_place() {
    let mut worker = common::spawn_worker();
    load_test_plan(&mut worker);
    build_three_node_chain(&mut worker);

    let dropped = drop_structure(&mut worker, TREE_NAME);
    assert_eq!(dropped["result"]["dropped"], true, "response: {}", dropped);
    build_three_node_chain(&mut worker);

    let snap =
        r#"{"rank":"member","personal_volume":100.0,"status":"active","has_order_in_period":true}"#;
    let params = format!(
        r#"{{"structure":"{tree}","plan_structure_id":"5a000000-0000-4000-8000-000000000001","snapshots":{{"{root}":{snap},"{child}":{snap},"{gc}":{snap}}},"volume":[{{"source_id":"{gc}","cv_amount":100.0}}]}}"#,
        tree = TREE_NAME,
        root = ROOT,
        child = CHILD,
        gc = GRANDCHILD,
        snap = snap,
    );
    let resp = common::send_receive(
        &mut worker,
        &format!(
            r#"{{"id":"calc","op":"calculate_unilevel","params":{}}}"#,
            params
        ),
    );
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert_eq!(parsed["ok"], true, "calculate failed: {}", resp);
    let plan_json: serde_json::Value = serde_json::from_str(TEST_PLAN_JSON).unwrap();
    assert_eq!(
        parsed["result"]["plan"],
        serde_json::json!({
            "name": plan_json["name"],
            "version": plan_json["version"],
            "hash": expected_plan_hash(TEST_PLAN_JSON),
        }),
        "the plan identity changed across the drop: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn streamline_enrols_again_after_its_last_member_left() {
    let mut worker = common::spawn_worker();
    for (id, req) in [
        (
            "c",
            r#"{"id":"c","op":"create_streamline","params":{"structure":"Gone","assignment_mode":"sponsor_stream","enrollment_stream_choice":false,"freeze_on_demotion":"no_effect","timestamp":1000}}"#,
        ),
        (
            "a1",
            r#"{"id":"a1","op":"streamline_add_member","params":{"structure":"Gone","user_id":"00000000-0000-0000-0000-000000000011","sponsor_id":"00000000-0000-0000-0000-000000000099","timestamp":1001}}"#,
        ),
        (
            "u",
            r#"{"id":"u","op":"streamline_update_allowance","params":{"structure":"Gone","user_id":"00000000-0000-0000-0000-000000000011","total_allowed":0,"timestamp":1002}}"#,
        ),
        (
            "r",
            r#"{"id":"r","op":"streamline_remove_member","params":{"structure":"Gone","user_id":"00000000-0000-0000-0000-000000000011","timestamp":1003}}"#,
        ),
    ] {
        let resp = common::send_receive(&mut worker, req);
        assert!(resp.contains(r#""ok":true"#), "{} failed: {}", id, resp);
        if id == "u" {
            let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
            assert_eq!(
                parsed["result"],
                serde_json::json!({ "frozen": [], "unfrozen": [], "created": [] }),
                "{resp}"
            );
        }
    }

    let resp = common::send_receive(
        &mut worker,
        r#"{"id":"a2","op":"streamline_add_member","params":{"structure":"Gone","user_id":"00000000-0000-0000-0000-000000000012","sponsor_id":"00000000-0000-0000-0000-000000000011","timestamp":1004}}"#,
    );
    assert!(
        resp.contains(r#""ok":true"#) && resp.contains(r#""stream_id":2"#),
        "expected the member seated in a new stream 2, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn streamline_refuses_an_allowance_above_the_limit() {
    let mut worker = common::spawn_worker();
    create_streamline(&mut worker);
    sl_add_member(&mut worker, "sl-add-1", SL_USER1, ROOT, 1001);
    let before = take_snapshot_data(&mut worker, SL_STRUCTURE);

    let four_hundred_digits = "9".repeat(400);
    for op in ["streamline_expand_streams", "streamline_update_allowance"] {
        for sent in [
            "65537",
            "4294967295",
            "4294967296",
            "18446744073709551616",
            four_hundred_digits.as_str(),
        ] {
            let resp = common::send_receive(
                &mut worker,
                &format!(
                    r#"{{"id":"over","op":"{op}","params":{{"structure":"{SL_STRUCTURE}","user_id":"{SL_USER1}","total_allowed":{sent},"timestamp":1002}}}}"#
                ),
            );
            let parsed: serde_json::Value = serde_json::from_str(&resp).expect(&resp);
            assert_eq!(parsed["error"]["code"], "INVALID_PARAMS", "{op}: {resp}");
            assert_eq!(
                parsed["error"]["message"],
                format!("total_allowed is {sent}; the limit is 65536"),
                "{op}"
            );
        }
    }

    assert_eq!(take_snapshot_data(&mut worker, SL_STRUCTURE), before);
    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn a_restored_streamline_out_of_stream_ids_refuses_a_raise() {
    let mut worker = common::spawn_worker();
    create_streamline(&mut worker);
    sl_add_member(&mut worker, "sl-add-1", SL_USER1, ROOT, 1001);
    let mut data = take_snapshot_data(&mut worker, SL_STRUCTURE);
    data["next_stream_id"] = serde_json::json!(u32::MAX - 1);
    let resp = common::send_receive(
        &mut worker,
        &format!(
            r#"{{"id":"r","op":"restore_snapshot","params":{{"structure":"NearEnd","format":2,"tree_type":"streamline","data":{data}}}}}"#
        ),
    );
    assert!(resp.contains(r#""ok":true"#), "restore failed: {resp}");

    for op in ["streamline_expand_streams", "streamline_update_allowance"] {
        let resp = common::send_receive(
            &mut worker,
            &format!(
                r#"{{"id":"end","op":"{op}","params":{{"structure":"NearEnd","user_id":"{SL_USER1}","total_allowed":2,"timestamp":1002}}}}"#
            ),
        );
        let parsed: serde_json::Value = serde_json::from_str(&resp).expect(&resp);
        assert_eq!(
            parsed["error"]["code"], "STREAM_IDS_EXHAUSTED",
            "{op}: {resp}"
        );
        assert_eq!(
            parsed["error"]["message"], "the request needs 1 new stream ids; 0 are left",
            "{op}"
        );
    }

    assert_eq!(take_snapshot_data(&mut worker, "NearEnd"), data);
    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn streamline_refuses_a_named_stream_the_sponsor_does_not_sit_in() {
    let mut worker = common::spawn_worker();
    for req in [
        r#"{"id":"c","op":"create_streamline","params":{"structure":"Named","assignment_mode":"sponsor_stream","freeze_on_demotion":"freeze_owner","enrollment_stream_choice":true,"timestamp":1000}}"#,
        r#"{"id":"a1","op":"streamline_add_member","params":{"structure":"Named","user_id":"00000000-0000-0000-0000-000000000011","sponsor_id":"00000000-0000-0000-0000-000000000099","timestamp":1001}}"#,
        r#"{"id":"a2","op":"streamline_add_member","params":{"structure":"Named","user_id":"00000000-0000-0000-0000-000000000012","sponsor_id":"00000000-0000-0000-0000-000000000011","timestamp":1002}}"#,
        r#"{"id":"e","op":"streamline_expand_streams","params":{"structure":"Named","user_id":"00000000-0000-0000-0000-000000000011","total_allowed":2,"timestamp":1003}}"#,
    ] {
        let resp = common::send_receive(&mut worker, req);
        assert!(resp.contains(r#""ok":true"#), "setup failed: {}", resp);
    }

    let resp = common::send_receive(
        &mut worker,
        r#"{"id":"a3","op":"streamline_add_member","params":{"structure":"Named","user_id":"00000000-0000-0000-0000-000000000013","sponsor_id":"00000000-0000-0000-0000-000000000012","timestamp":1004,"stream_id_override":2}}"#,
    );

    assert!(
        resp.contains(r#""ok":false"#) && resp.contains("SPONSOR_NOT_IN_STREAM"),
        "expected SPONSOR_NOT_IN_STREAM, got: {}",
        resp
    );
    let resp = common::send_receive(
        &mut worker,
        r#"{"id":"g","op":"streamline_get_member","params":{"structure":"Named","user_id":"00000000-0000-0000-0000-000000000013"}}"#,
    );
    assert!(
        resp.contains("MEMBER_NOT_FOUND"),
        "expected the refused member to be absent, got: {}",
        resp
    );

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn check_change_then_get_subtree_shows_no_change() {
    let three = "00000000-0000-0000-0000-000000000003";
    for (create, slots) in [
        (r#"{"structure":"t","tree_type":"unilevel"}"#, false),
        (r#"{"structure":"t","tree_type":"binary"}"#, true),
        (
            r#"{"structure":"t","tree_type":"matrix","width":2,"spillover":"breadth_first"}"#,
            true,
        ),
    ] {
        let mut child = common::spawn_worker();
        let send = |child: &mut std::process::Child, op: &str, params: String| {
            common::send_receive(
                child,
                &format!(r#"{{"id":"x","op":"{op}","params":{params}}}"#),
            )
        };
        let pos = |p: u8| {
            if slots {
                format!(r#","position":{p}"#)
            } else {
                String::new()
            }
        };
        let resp = send(&mut child, "create_tree", create.to_string());
        assert!(
            resp.contains(r#""ok":true"#),
            "{create} create_tree: {resp}"
        );
        seed(&mut child, "t", &[root_step(ROOT, 100)]);
        let subtree = |child: &mut std::process::Child| {
            let resp = send(
                child,
                "get_subtree",
                format!(r#"{{"structure":"t","user_id":"{ROOT}"}}"#),
            );
            assert!(
                resp.contains(r#""ok":true"#),
                "{create} get_subtree: {resp}"
            );
            serde_json::from_str::<serde_json::Value>(&resp).unwrap()["result"].clone()
        };
        let before = subtree(&mut child);

        let steps = format!(
            r#"[{{"kind":"place","user_id":"{CHILD}","parent_id":"{ROOT}","sponsor_id":"{ROOT}","enrolled_at":200{}}},{{"kind":"place","user_id":"{three}","parent_id":"{CHILD}","sponsor_id":"{CHILD}","enrolled_at":300{}}},{{"kind":"move","user_id":"{three}","parent_id":"{ROOT}"{}}}]"#,
            pos(0),
            pos(0),
            pos(1)
        );
        let checked = send(
            &mut child,
            "check_change",
            format!(r#"{{"structure":"t","steps":{steps}}}"#),
        );
        assert!(
            checked.contains(r#""checked":true"#),
            "{create} check_change: {checked}"
        );

        assert_eq!(subtree(&mut child), before, "{create}");
        drop(child.stdin.take());
        child.wait().unwrap();
    }
}

#[test]
fn no_profile_in_the_workspace_sets_panic_abort() {
    let dir = std::path::Path::new(env!("CARGO_MANIFEST_DIR"));
    let has_abort = |text: &str| {
        let squeezed: String = text
            .chars()
            .filter(|c| !c.is_whitespace())
            .map(|c| if c == '\'' { '"' } else { c })
            .collect();
        squeezed.contains(r#"panic="abort""#) || squeezed.contains("panic=abort")
    };

    for manifest in [
        "../Cargo.toml",
        "Cargo.toml",
        "../network-engine/Cargo.toml",
    ] {
        let path = dir.join(manifest);
        assert!(path.exists(), "{} does not exist", path.display());
        let text = std::fs::read_to_string(&path).unwrap();
        assert!(
            !has_abort(&text),
            "{} reads panic=abort once whitespace is dropped and single quotes read as double",
            path.display()
        );
    }
    for config in [
        "../.cargo/config.toml",
        "../.cargo/config",
        "../../.cargo/config.toml",
        "../../.cargo/config",
    ] {
        let path = dir.join(config);
        if let Ok(text) = std::fs::read_to_string(&path) {
            assert!(
                !has_abort(&text),
                "{} reads panic=abort once whitespace is dropped and single quotes read as double",
                path.display()
            );
        }
    }
}

#[test]
fn board_add_member_treats_absent_null_and_empty_upline_alike() {
    let mut worker = common::spawn_worker();
    let config = serde_json::json!({
        "cycle_commission": 500.0, "re_entry_enabled": true,
        "re_entry_position": "sponsor_board", "max_cycles_per_period": 4,
        "max_cascade_depth": 10, "stall_threshold_periods": 3,
        "inactive_compression": false
    });
    let root = "cccccccc-0000-0000-0000-000000000001";
    let member = "cccccccc-0000-0000-0000-000000000002";
    let mut positions = Vec::new();
    for (name, upline) in [
        ("UpAbsent", None),
        ("UpNull", Some(serde_json::Value::Null)),
        ("UpEmpty", Some(serde_json::json!([]))),
    ] {
        let create = serde_json::json!({
            "id": "c", "op": "create_board_plan",
            "params": { "structure": name, "width": 2, "height": 1, "config": config, "timestamp": 0 }
        });
        assert!(common::send_receive(&mut worker, &create.to_string()).contains(r#""ok":true"#));
        let first = serde_json::json!({
            "id": "a1", "op": "board_add_member",
            "params": { "structure": name, "user_id": root, "sponsor_id": root, "timestamp": 1 }
        });
        assert!(common::send_receive(&mut worker, &first.to_string()).contains(r#""ok":true"#));
        let mut params = serde_json::json!({
            "structure": name, "user_id": member, "sponsor_id": root, "timestamp": 2
        });
        if let Some(value) = upline {
            params["upline"] = value;
        }
        let add = serde_json::json!({ "id": "a2", "op": "board_add_member", "params": params });
        let resp: serde_json::Value =
            serde_json::from_str(&common::send_receive(&mut worker, &add.to_string())).unwrap();
        assert_eq!(resp["ok"], true, "{name}: {resp}");
        positions.push(resp["result"]["position"].clone());
    }
    assert_eq!(positions, vec![serde_json::json!(1); 3]);

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

#[test]
fn board_add_member_refuses_a_malformed_upline() {
    let mut worker = common::spawn_worker();
    let create = serde_json::json!({
        "id": "c", "op": "create_board_plan",
        "params": {
            "structure": "UpBad", "width": 2, "height": 1, "timestamp": 0,
            "config": {
                "cycle_commission": 500.0, "re_entry_enabled": true,
                "re_entry_position": "bottom", "max_cycles_per_period": 4,
                "max_cascade_depth": 10, "stall_threshold_periods": 3,
                "inactive_compression": false
            }
        }
    });
    assert!(common::send_receive(&mut worker, &create.to_string()).contains(r#""ok":true"#));
    let member = "cccccccc-0000-0000-0000-000000000002";
    let sponsor = "cccccccc-0000-0000-0000-000000000001";
    let other = "cccccccc-0000-0000-0000-000000000003";
    let nil = "00000000-0000-0000-0000-000000000000";
    for (label, sponsor_id, upline, expected) in [
        (
            "not an array",
            sponsor,
            serde_json::json!("x"),
            "upline must be an array",
        ),
        (
            "not a uuid",
            sponsor,
            serde_json::json!(["x"]),
            "upline entry 0",
        ),
        (
            "nil entry",
            sponsor,
            serde_json::json!([nil]),
            "the nil UUID",
        ),
        (
            "joining member",
            sponsor,
            serde_json::json!([member]),
            "the joining member",
        ),
        (
            "sponsor in upline",
            sponsor,
            serde_json::json!([sponsor]),
            "the sponsor_id",
        ),
        (
            "repeat",
            sponsor,
            serde_json::json!([other, other]),
            "which also appears at entry 0",
        ),
        (
            "nil sponsor",
            nil,
            serde_json::json!([]),
            "names the nil UUID as sponsor_id",
        ),
        (
            "self with upline",
            member,
            serde_json::json!([other]),
            "names themselves as sponsor_id",
        ),
    ] {
        let add = serde_json::json!({
            "id": "a", "op": "board_add_member",
            "params": { "structure": "UpBad", "user_id": member, "sponsor_id": sponsor_id, "upline": upline, "timestamp": 1 }
        });
        let resp: serde_json::Value =
            serde_json::from_str(&common::send_receive(&mut worker, &add.to_string())).unwrap();
        assert_eq!(resp["error"]["code"], "INVALID_PARAMS", "{label}: {resp}");
        assert!(
            resp["error"]["message"]
                .as_str()
                .unwrap()
                .contains(expected),
            "{label}: {resp}"
        );
    }

    drop(worker.stdin.take());
    worker.wait().unwrap();
}

/// Returns the rank test plan with a second ranked structure, "Other", that
/// needs `group_volume`.
fn plan_with_two_ranked_structures(group_volume: f64) -> serde_json::Value {
    let mut plan: serde_json::Value = serde_json::from_str(RANK_TEST_PLAN_JSON).unwrap();
    let mut other = plan["structures"][0].clone();
    other["config"]["id"] = "5a000000-0000-4000-8000-000000000002".into();
    other["config"]["name"] = "Other".into();
    plan["structures"].as_array_mut().unwrap().push(other);
    let ranked = plan["ranks"][1]["qualification"]["structures"]
        .as_array_mut()
        .unwrap();
    let mut on_other = ranked[0].clone();
    on_other["structure"] = "Other".into();
    on_other["group_volume"] = group_volume.into();
    ranked.push(on_other);
    plan
}

/// A distributor count requirement at `min_rank`.
fn count_of(min_rank: &str) -> serde_json::Value {
    serde_json::json!({
        "count": 1, "min_rank": min_rank, "search_mode": "any_level",
        "search_depth": null, "total_count": 0, "min_leg_group_volume": 0.0
    })
}

/// Leg requirements for a leg holding `min_rank`.
fn legs_with(min_rank: &str) -> serde_json::Value {
    serde_json::json!([
        {"count": 1, "predicate": {"type": "contains_rank", "min_rank": min_rank}}
    ])
}

#[test]
fn load_plan_refuses_an_unknown_min_rank_in_either_entry_order() {
    for swapped in [false, true] {
        for (field, value, path) in [
            ("distributor_count", count_of("ghost"), "distributor_count"),
            (
                "leg_quality",
                legs_with("ghost"),
                "leg_quality[0].predicate",
            ),
        ] {
            let mut plan = plan_with_two_ranked_structures(0.0);
            let entries = &mut plan["ranks"][1]["qualification"]["structures"];
            entries[1][field] = value;
            if swapped {
                entries.as_array_mut().unwrap().swap(0, 1);
            }
            assert_eq!(
                load_plan_refusal(&plan.to_string()),
                (
                    "INVALID_PLAN".to_string(),
                    format!(
                        "plan failed validation: ranks: rank 'silver' structure 'Other' \
                         {path}.min_rank references undefined rank 'ghost'"
                    )
                ),
                "{field}, swapped: {swapped}"
            );
        }
    }
}

#[test]
fn load_plan_refuses_an_unknown_threshold_rank() {
    for (gate, value) in [
        (
            "window",
            serde_json::json!({"threshold_rank": "ghost", "qualifying_periods": 2, "window_periods": 3}),
        ),
        (
            "tenure",
            serde_json::json!({"threshold_rank": "ghost", "periods": 2}),
        ),
    ] {
        let mut plan = plan_with_two_ranked_structures(0.0);
        plan["ranks"][1]["qualification"][gate] = value;
        assert_eq!(
            load_plan_refusal(&plan.to_string()),
            (
                "INVALID_PLAN".to_string(),
                format!(
                    "plan failed validation: ranks: rank 'silver' {gate}.threshold_rank \
                     references undefined rank 'ghost'"
                )
            )
        );
    }
}

#[test]
fn load_plan_refuses_a_min_rank_that_is_not_lower() {
    for (name, ordinal) in [("silver", 2), ("gold", 3)] {
        for (field, value, path) in [
            ("distributor_count", count_of(name), "distributor_count"),
            ("leg_quality", legs_with(name), "leg_quality[0].predicate"),
        ] {
            let mut plan = plan_with_two_ranked_structures(0.0);
            let mut gold = plan["ranks"][1].clone();
            gold["name"] = "gold".into();
            gold["ordinal"] = 3.into();
            plan["ranks"].as_array_mut().unwrap().push(gold);
            plan["ranks"][1]["qualification"]["structures"][1][field] = value;
            assert_eq!(
                load_plan_refusal(&plan.to_string()),
                (
                    "INVALID_PLAN".to_string(),
                    format!(
                        "plan failed validation: ranks: rank 'silver' structure 'Other' \
                         {path}.min_rank '{name}' has ordinal {ordinal}; it must be lower than \
                         the rank's own, 2"
                    )
                )
            );
        }
    }
}

#[test]
fn load_plan_refuses_an_unknown_rank_in_a_commission_setting() {
    let compression =
        serde_json::json!({"enabled": true, "mode": "skip_below_rank", "rank_threshold": "ghost"});
    let breakaway = |threshold: &str, boundary: &str| {
        serde_json::json!({
            "threshold_rank": threshold,
            "group_volume_excludes_breakaway": false,
            "overrides": {
                "type": "single_walk",
                "override_calculation": "fixed_override",
                "differential": null,
                "fixed_override": {"rank_rates": {}},
                "generation": {
                    "max_generations": 1, "generation_rates": {"1": 0.05}, "boundary_rank": boundary
                }
            }
        })
    };
    for (plan, pointer, value, expected) in [
        (
            TEST_PLAN_JSON,
            "/structures/0/config/compression",
            compression,
            "structure 'Test': compression.rank_threshold",
        ),
        (
            STAIRSTEP_TEST_PLAN_JSON,
            "/structures/0/config/breakaway",
            breakaway("ghost", "member"),
            "structure 'Test': breakaway.threshold_rank",
        ),
        (
            STAIRSTEP_TEST_PLAN_JSON,
            "/structures/0/config/breakaway",
            breakaway("member", "ghost"),
            "structure 'Test': breakaway.overrides.generation.boundary_rank",
        ),
        (
            GENERATION_TEST_PLAN_JSON,
            "/structures/0/config/generation_commission/boundary_rank",
            "ghost".into(),
            "structure 'GenTree': generation_commission.boundary_rank",
        ),
        (
            STREAMLINE_TEST_PLAN_JSON,
            "/structures/0/config/streamline_commission/dynamic_compression/0/min_rank",
            "ghost".into(),
            "structure 'TestStreamline': dynamic_compression level 1 min_rank",
        ),
    ] {
        let mut plan: serde_json::Value = serde_json::from_str(plan).unwrap();
        *plan.pointer_mut(pointer).unwrap() = value;
        assert_eq!(
            load_plan_refusal(&plan.to_string()),
            (
                "INVALID_PLAN".to_string(),
                format!("plan failed validation: {expected} references undefined rank 'ghost'")
            )
        );
    }
}

#[test]
fn load_plan_refuses_skip_below_rank_with_no_rank() {
    for enabled in [true, false] {
        let mut plan: serde_json::Value = serde_json::from_str(TEST_PLAN_JSON).unwrap();
        *plan
            .pointer_mut("/structures/0/config/compression")
            .unwrap() = serde_json::json!(
            {"enabled": enabled, "mode": "skip_below_rank", "rank_threshold": null}
        );
        assert_eq!(
            load_plan_refusal(&plan.to_string()),
            (
                "INVALID_PLAN".to_string(),
                "plan failed validation: structure 'Test': compression.rank_threshold \
                 is required when mode is skip_below_rank"
                    .to_string()
            ),
            "enabled: {enabled}"
        );
    }
}

#[test]
fn load_plan_accepts_skip_inactive_with_no_rank() {
    let mut child = common::spawn_worker();
    let mut plan: serde_json::Value = serde_json::from_str(TEST_PLAN_JSON).unwrap();
    *plan
        .pointer_mut("/structures/0/config/compression")
        .unwrap() =
        serde_json::json!({"enabled": true, "mode": "skip_inactive", "rank_threshold": null});
    let resp = send_load_plan(&mut child, &plan.to_string());
    assert!(resp.contains(r#""ok":true"#), "load_plan failed: {resp}");

    drop(child.stdin.take());
    child.wait().unwrap();
}

#[test]
fn evaluate_ranks_reads_one_tree_for_two_ranked_structures() {
    for (on_test, on_other, rank) in [
        (160.0, 160.0, "silver"),
        (161.0, 160.0, "associate"),
        (160.0, 161.0, "associate"),
    ] {
        let mut child = common::spawn_worker();
        let mut plan = plan_with_two_ranked_structures(on_other);
        plan["ranks"][1]["qualification"]["structures"][0]["group_volume"] = on_test.into();
        let resp = send_load_plan(&mut child, &plan.to_string());
        assert!(resp.contains(r#""ok":true"#), "load_plan failed: {resp}");
        create_tree(&mut child, "held");
        seed(
            &mut child,
            "held",
            &[root_step(ROOT, 100), child_step(CHILD, ROOT, ROOT, 200)],
        );

        let person = |volume: f64| {
            serde_json::json!({
                "personal_volume": volume, "retail_volume": 0.0, "status": "active",
                "has_order_in_period": false, "active_products": []
            })
        };
        let request = serde_json::json!({
            "id": "ev", "op": "evaluate_ranks",
            "params": {
                "structures": {
                    "5a000000-0000-4000-8000-000000000001": "held",
                    "5a000000-0000-4000-8000-000000000002": "held"
                },
                "distributors": {ROOT: person(60.0), CHILD: person(0.0)},
                "volume_sources": [{"source_id": CHILD, "cv_amount": 100.0}]
            }
        });
        let resp = common::send_receive(&mut child, &request.to_string());
        let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
        assert_eq!(
            parsed["result"]["ranks"][ROOT]["rank"], rank,
            "group volume {on_test} on Test, {on_other} on Other: {resp}"
        );

        drop(child.stdin.take());
        child.wait().unwrap();
    }
}

#[test]
fn evaluate_ranks_ranks_everyone_when_one_person_is_missing_from_a_ranked_tree() {
    for (child_in_other, child_rank) in [(false, "associate"), (true, "silver")] {
        let mut child = common::spawn_worker();
        let resp = send_load_plan(
            &mut child,
            &plan_with_two_ranked_structures(0.0).to_string(),
        );
        assert!(resp.contains(r#""ok":true"#), "load_plan failed: {resp}");
        for (tree, holds_child) in [("held-test", true), ("held-other", child_in_other)] {
            create_tree(&mut child, tree);
            let mut steps = vec![root_step(ROOT, 100)];
            if holds_child {
                steps.push(child_step(CHILD, ROOT, ROOT, 200));
            }
            seed(&mut child, tree, &steps);
        }

        let person = serde_json::json!({
            "personal_volume": 60.0, "retail_volume": 0.0, "status": "active",
            "has_order_in_period": false, "active_products": []
        });
        let request = serde_json::json!({
            "id": "ev", "op": "evaluate_ranks",
            "params": {
                "structures": {
                    "5a000000-0000-4000-8000-000000000001": "held-test",
                    "5a000000-0000-4000-8000-000000000002": "held-other"
                },
                "distributors": {ROOT: person, CHILD: person},
                "volume_sources": []
            }
        });
        let resp = common::send_receive(&mut child, &request.to_string());
        let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
        let ranks = &parsed["result"]["ranks"];
        assert_eq!(
            (&ranks[ROOT]["rank"], &ranks[CHILD]["rank"]),
            (&"silver".into(), &child_rank.into()),
            "CHILD in Other: {child_in_other}, got: {resp}"
        );

        drop(child.stdin.take());
        child.wait().unwrap();
    }
}

#[test]
fn evaluate_ranks_reads_each_ranked_structure_from_its_own_tree() {
    let plan = plan_with_two_ranked_structures(100.0);

    let mut child = common::spawn_worker();
    let resp = send_load_plan(&mut child, &plan.to_string());
    assert!(resp.contains(r#""ok":true"#), "load_plan failed: {resp}");

    // Each tree is held under the other plan structure's name. CHILD is below
    // ROOT only in the tree that serves "Other".
    create_tree(&mut child, "Other");
    seed(
        &mut child,
        "Other",
        &[root_step(CHILD, 100), child_step(ROOT, CHILD, CHILD, 200)],
    );
    create_tree(&mut child, "Test");
    seed(
        &mut child,
        "Test",
        &[root_step(ROOT, 100), child_step(CHILD, ROOT, ROOT, 200)],
    );

    let person = |volume: f64| {
        serde_json::json!({
            "personal_volume": volume, "retail_volume": 0.0, "status": "active",
            "has_order_in_period": false, "active_products": []
        })
    };
    let request = serde_json::json!({
        "id": "ev", "op": "evaluate_ranks",
        "params": {
            "structures": {
                "5a000000-0000-4000-8000-000000000001": "Other",
                "5a000000-0000-4000-8000-000000000002": "Test"
            },
            "distributors": {ROOT: person(60.0), CHILD: person(0.0)},
            "volume_sources": [{"source_id": CHILD, "cv_amount": 100.0}]
        }
    });
    let resp = common::send_receive(&mut child, &request.to_string());
    let parsed: serde_json::Value = serde_json::from_str(&resp).unwrap();
    assert_eq!(
        parsed["result"]["ranks"][ROOT]["rank"], "silver",
        "got: {resp}"
    );

    drop(child.stdin.take());
    child.wait().unwrap();
}
