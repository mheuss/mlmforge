//! The boards of a board plan: small fixed-size matrices, and who sits on them.

pub mod board;
pub mod change;
pub mod error;
pub mod set;
pub mod types;

pub use board::Board;
pub use error::BoardPlanError;
pub use set::BoardSet;
pub use types::*;
