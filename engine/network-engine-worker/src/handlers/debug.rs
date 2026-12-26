//! Operations that exist only in a debug build of the worker.
//!
//! The module is compiled under `cfg(debug_assertions)`, so a release worker
//! answers these operations as unknown.
//! That attribute follows the compiler's debug-assertions setting, not the profile name.

use crate::protocol::{Request, Response};

/// Emit one real warning and answer ok.
///
/// Tests use it to prove that a warning reaches the caller as a signal.
/// `load_plan` refuses every plan that once made the engine warn, so no
/// loadable plan can raise one (MLM-1343). It reads no params and touches no
/// state.
pub(crate) fn handle_debug_emit_warning(request: &Request) -> Response {
    tracing::warn!("debug_emit_warning: test warning");
    Response::success(request.id.clone(), serde_json::json!({ "emitted": true }))
}
