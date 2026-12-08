//! Test hooks that make a change set panic or fail its restore.

use std::cell::Cell;

thread_local! {
    static PANIC_AT_STEP: Cell<Option<usize>> = const { Cell::new(None) };
    static FAIL_RESTORE: Cell<bool> = const { Cell::new(false) };
}

/// Makes every change set on this thread panic before step `k`, until reset with `None`.
#[cfg(any(test, feature = "fault-injection"))]
pub fn panic_at_step(k: Option<usize>) {
    PANIC_AT_STEP.with(|c| c.set(k));
}

/// Makes every restore on this thread report a failure.
#[cfg(any(test, feature = "fault-injection"))]
pub fn fail_restore(on: bool) {
    FAIL_RESTORE.with(|c| c.set(on));
}

pub(crate) fn before_step(i: usize) {
    if PANIC_AT_STEP.with(|c| c.get()) == Some(i) {
        panic!("injected panic before step {i}");
    }
}

pub(crate) fn restore_fails() -> bool {
    FAIL_RESTORE.with(|c| c.get())
}
