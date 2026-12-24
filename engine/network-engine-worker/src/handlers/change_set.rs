//! Run, panic and failed-undo handling for change sets.

use std::fmt::Display;
use std::panic::{self, AssertUnwindSafe};

use super::common::unusable_response;
use crate::protocol::Response;
use crate::state::{UnusableTree, WorkerState};

/// What one kind of change set can stop with.
pub(super) trait ChangeSetError: Display {
    type Phase: Display;

    /// The phase that puts back what the steps changed.
    const RESTORE: Self::Phase;

    /// The phase a change set on this thread was in when it panicked.
    fn phase_in_progress() -> Option<Self::Phase>;

    /// Whether the undo failed.
    fn undo_failed(&self) -> bool;

    /// The answer for a refusal that left the structure as it was.
    fn refusal(self, request_id: &str) -> Response;
}

/// One check or apply call.
pub(super) struct ChangeCall<'a> {
    pub request_id: &'a str,
    pub op: &'a str,
    pub structure: &'a str,
    pub event_id: Option<String>,
}

/// Runs a change set, and marks its structure unusable after a panic or a failed undo.
pub(super) fn run_change_set<S, T, E: ChangeSetError>(
    state: &mut WorkerState,
    call: ChangeCall<'_>,
    find: impl for<'a> FnOnce(&'a mut WorkerState, &str) -> Result<&'a mut S, Response>,
    change: impl FnOnce(&mut S) -> Result<T, E>,
) -> Result<T, Response> {
    let ChangeCall {
        request_id,
        op,
        structure,
        event_id,
    } = call;
    let target = find(state, structure)?;
    // A panic can leave the structure changed. It is marked unusable, not restored.
    let (cause, phase) = match panic::catch_unwind(AssertUnwindSafe(|| change(target))) {
        Ok(Ok(result)) => return Ok(result),
        Ok(Err(e)) if e.undo_failed() => (format!("{op} failed: {e}"), Some(E::RESTORE)),
        Ok(Err(e)) => return Err(e.refusal(request_id)),
        Err(payload) => (
            format!("{op} panicked: {}", panic_text(payload.as_ref())),
            E::phase_in_progress(),
        ),
    };
    let unusable = UnusableTree {
        phase: phase.map(|phase| phase.to_string()),
        event_id,
        cause,
    };
    let resp = unusable_response(request_id, structure, &unusable);
    state.unusable.insert(structure.to_string(), unusable);
    Err(resp)
}

/// The text a panic carried, when it carried text.
fn panic_text(payload: &(dyn std::any::Any + Send)) -> String {
    payload
        .downcast_ref::<&str>()
        .map(|s| s.to_string())
        .or_else(|| payload.downcast_ref::<String>().cloned())
        .unwrap_or_else(|| "non-string panic payload".to_string())
}

/// Refuses an event ID that is empty or only whitespace.
pub(super) fn refuse_blank_event_id(
    request_id: &str,
    op: &str,
    event_id: &str,
) -> Result<(), Response> {
    if event_id.trim().is_empty() {
        return Err(Response::error(
            request_id.to_string(),
            "INVALID_PARAMS",
            format!("{op} got event_id {event_id:?}; it must be non-empty"),
        ));
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::panic_text;

    #[test]
    fn panic_text_reads_a_literal_a_string_and_neither() {
        let literal: Box<dyn std::any::Any + Send> = Box::new("literal text");
        let owned: Box<dyn std::any::Any + Send> = Box::new(String::from("owned text"));
        let number: Box<dyn std::any::Any + Send> = Box::new(7_i32);

        assert_eq!(panic_text(literal.as_ref()), "literal text");
        assert_eq!(panic_text(owned.as_ref()), "owned text");
        assert_eq!(panic_text(number.as_ref()), "non-string panic payload");
    }
}
