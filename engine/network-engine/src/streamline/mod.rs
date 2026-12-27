//! Streamline structure: several streams, each one line of people.
//!
//! The engine applies the steps it is given.

pub mod change;
pub mod engine;
pub mod line;
pub mod reads;
pub mod types;

pub use engine::StreamlineEngine;
