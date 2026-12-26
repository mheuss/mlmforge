//! Streamline structure: several streams, each one line of people.
//!
//! The engine applies the steps it is given. It does not choose a stream for
//! anyone or decide what a rank change does.

pub mod change;
pub mod engine;
pub mod line;
pub mod reads;
pub mod types;

pub use engine::StreamlineEngine;
