//! Test hooks that make a stream change set panic or fail its restore.

use std::cell::Cell;

/// One fault a test can arm.
#[derive(Debug, Clone, Copy, PartialEq)]
pub enum Fault {
    PanicAtStep(usize),
    PanicInFinalChecks,
    PanicInRestore,
    FailRestore,
}

thread_local! {
    static ARMED: Cell<Option<Fault>> = const { Cell::new(None) };
}

/// Arms one fault for every stream change set on this thread, until reset with `None`.
#[cfg(any(test, feature = "fault-injection"))]
pub fn arm(fault: Option<Fault>) {
    ARMED.with(|c| c.set(fault));
}

pub(super) fn is_armed(fault: Fault) -> bool {
    ARMED.with(|c| c.get()) == Some(fault)
}

pub(super) fn panic_if_armed(fault: Fault) {
    if is_armed(fault) {
        panic!("injected fault: {fault:?}");
    }
}
