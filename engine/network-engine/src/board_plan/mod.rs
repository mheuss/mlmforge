//! Board plan engine — cycling matrix variant.
//!
//! Manages multiple small boards (flat BFS-ordered position arrays).

pub mod board;
pub mod change;
pub mod engine;
pub mod error;
pub mod set;
pub mod types;

pub use board::Board;
pub use engine::BoardPlanEngine;
pub use error::{BoardPlanError, UplineFault};
pub use set::BoardSet;
pub use types::*;
