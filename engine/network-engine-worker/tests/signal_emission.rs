//! Integration test for the signal subscriber installed in the worker main loop.
//!
//! Proves the end-to-end Rust path: a warning raised while the worker handles a
//! request surfaces as an NDJSON `signal` line on stdout, carrying the trace
//! context set from the request. See design-rationale 019 and Task 6.
//!
//! The warning comes from `debug_emit_warning`, an operation only a debug
//! worker has. `load_plan` refuses every plan that once made the engine warn,
//! so no loadable plan can raise one (MLM-1343).

mod common;

#[cfg(debug_assertions)]
const TRACE_ID: &str = "0af7651916cd43dd8448eb211c80319c";
#[cfg(debug_assertions)]
const SPAN_ID: &str = "b7ad6b7169203331";

#[cfg(debug_assertions)]
#[test]
fn worker_warning_surfaces_as_signal_with_trace_context() {
    let mut child = common::spawn_worker();

    let request = format!(
        r#"{{"id":"warn","op":"debug_emit_warning","trace_id":"{}","span_id":"{}","params":null}}"#,
        TRACE_ID, SPAN_ID
    );
    let lines = common::send_collect(&mut child, &request);

    // Partition the collected output into the signal and the response.
    let mut signal = None;
    let mut response = None;
    for line in &lines {
        let value: serde_json::Value = serde_json::from_str(line).expect("line is valid JSON");
        match value.get("type").and_then(|t| t.as_str()) {
            Some("signal") => signal = Some(value),
            _ => response = Some(value),
        }
    }

    let signal = signal.expect("a signal line was emitted for the warning");
    assert_eq!(signal["level"], "warn");
    assert_eq!(
        signal["trace_id"], TRACE_ID,
        "signal carries the request trace_id"
    );
    assert_eq!(
        signal["span_id"], SPAN_ID,
        "signal carries the request span_id"
    );
    // 019: target is the emitting module path. The warn is a native
    // tracing::warn!, so the target comes straight from the event metadata.
    // The log-bridged records that still occur for dependency `log` calls
    // normalize to the same shape, covered by the bridge unit test in
    // signals.rs.
    assert_eq!(signal["target"], "network_engine_worker::handlers::debug");
    // 019: fields carry call-site key-values only. This warn has none, so fields
    // is empty.
    assert_eq!(
        signal["fields"].as_object().map(|o| o.len()),
        Some(0),
        "fields should be empty, got: {}",
        signal["fields"]
    );
    // The message text is captured intact.
    assert_eq!(signal["message"], "debug_emit_warning: test warning");

    let response = response.expect("the response line was emitted");
    assert_eq!(response["id"], "warn");
    assert_eq!(response["ok"], true);
    assert_eq!(response["result"], serde_json::json!({"emitted": true}));

    drop(child.stdin.take());
    child.wait().unwrap();
}

/// A release worker has no `debug_emit_warning`. CI tests the worker only in a
/// debug build, so this runs only under `cargo test --release`.
#[cfg(not(debug_assertions))]
#[test]
fn release_worker_answers_debug_emit_warning_as_unknown() {
    let mut child = common::spawn_worker();

    let resp = common::send_receive(
        &mut child,
        r#"{"id":"warn","op":"debug_emit_warning","params":null}"#,
    );
    let response: serde_json::Value = serde_json::from_str(&resp).expect("response is valid JSON");
    assert_eq!(response["ok"], false, "response: {resp}");
    assert_eq!(response["error"]["code"], "UNKNOWN_OP", "response: {resp}");

    drop(child.stdin.take());
    child.wait().unwrap();
}
