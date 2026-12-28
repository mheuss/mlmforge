//! Result and event types for board plan operations.

use crate::commission::EligibilityRule;
use crate::decimal::Dec;
use serde::{Deserialize, Serialize};
use std::collections::BTreeMap;
use uuid::Uuid;

/// What happened to the member a cycle moved out of the top position.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum CycledMemberOutcome {
    /// Seated on `re_entry_board`.
    Reentered,
    /// Not seated again, and not finished.
    Waiting,
    /// Left the boards. Re-entry is off.
    Finished,
}

/// A single cycle event. Produced when a board cycles and its top
/// position leaves.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct CycleEvent {
    /// The board that cycled.
    pub board_id: Uuid,

    /// The member who cycled out of the top position.
    pub cycled_member: Uuid,

    /// New boards created from the split.
    pub new_boards: Vec<Uuid>,

    /// The board the cycled member re-entered, if any.
    pub re_entry_board: Option<Uuid>,

    /// What happened to `cycled_member`.
    pub cycled_member_outcome: CycledMemberOutcome,
}

/// A single cycle commission earning.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct BoardCycleEarning {
    /// The member who earned the commission.
    pub earner_id: Uuid,

    /// The board that cycled to produce this earning.
    pub board_id: Uuid,

    /// Dollar amount earned.
    pub dollar_amount: Dec,

    /// Which cycle number this is for the member in the current period.
    pub cycle_number: u32,

    /// Whether the earning was capped by max_cycles_per_period.
    pub capped: bool,

    /// The plan's eligibility rules the earner failed, in rule order.
    ///
    /// Empty means eligible.
    pub failed_eligibility_rules: Vec<EligibilityRule>,
}

/// Result of computing board cycle commissions for a period.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct BoardCommissionResult {
    /// All cycle earnings for the period.
    pub earnings: Vec<BoardCycleEarning>,

    /// Updated cycle counts per member. Keyed by user_id.
    pub updated_cycle_counts: BTreeMap<Uuid, u32>,
}
