//! Streamline public types.
//!
//! Result types returned by StreamlineEngine operations.
//! All types derive Serialize/Deserialize for snapshot persistence.

use serde::{Deserialize, Serialize};
use uuid::Uuid;

/// Summary of a single stream.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct StreamSummary {
    pub id: u32,
    pub owner_id: Uuid,
    pub member_count: usize,
    /// Whether the owner is withheld from earning and recruiting in this stream.
    pub frozen: bool,
    pub created_at: i64,
}

/// A user's position in a specific stream.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct StreamPosition {
    pub stream_id: u32,
    pub position: usize,
    /// Whether the stream's owner is withheld from earning and recruiting in it.
    pub frozen: bool,
}

/// Info about a member's positions across all streams.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct MemberInfo {
    pub streams: Vec<StreamPosition>,
}
