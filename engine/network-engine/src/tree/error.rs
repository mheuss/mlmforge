use uuid::Uuid;

/// Errors returned by tree operations.
///
/// Every fallible operation returns `Result<T, TreeError>`.
/// Input errors (missing user, duplicate, out-of-range position)
/// are always reported through this enum, never through panics.
///
/// Internal corruption (e.g. a node missing from its parent's
/// children list) triggers a panic via `expect`. This is deliberate:
/// corruption means every subsequent operation is suspect, so
/// fail-fast is the safest response.
#[derive(Debug, PartialEq, thiserror::Error)]
pub enum TreeError {
    #[error("user {0} not found in tree")]
    UserNotFound(Uuid),

    #[error("user {0} already exists in tree")]
    UserAlreadyExists(Uuid),

    #[error("position {position} out of range for user {user_id} (has {child_count} children)")]
    PositionOutOfRange {
        user_id: Uuid,
        position: usize,
        child_count: usize,
    },

    #[error("position {position} out of range for user {user_id} (width {width})")]
    PositionBeyondWidth {
        user_id: Uuid,
        position: usize,
        width: usize,
    },

    #[error("cannot remove user {0}: has {1} children (must remove children first)")]
    HasChildren(Uuid, usize),

    #[error("tree already has a root node")]
    RootAlreadyExists,

    #[error("position {position} already occupied for user {user_id}")]
    PositionOccupied { user_id: Uuid, position: usize },

    #[error("invalid matrix width {0}: must be at least 2")]
    InvalidWidth(u8),

    #[error("tree has no root node")]
    TreeEmpty,

    #[error("cannot remove root node")]
    CannotRemoveRoot,

    #[error("sponsor {0} not found in tree")]
    SponsorNotFound(Uuid),

    #[error("user {0} not in holding tank")]
    UserNotInHoldingTank(Uuid),

    #[error("user {0} is in the holding tank")]
    UserInHoldingTank(Uuid),

    #[error("cannot place user {user_id}: its sponsor {sponsor_id} is in the holding tank")]
    SponsorInHoldingTank { user_id: Uuid, sponsor_id: Uuid },

    #[error("spillover direction not supported")]
    UnsupportedSpillover,

    #[error("no open position in subtree under sponsor {0}")]
    SubtreeFull(Uuid),

    #[error(
        "cannot remove user {user_id}: no node in its sponsor chain survives this removal. Recruits that outlive it: {surviving_sponsored}"
    )]
    SponsorlessWithRecruits {
        user_id: Uuid,
        surviving_sponsored: usize,
    },

    #[error("sponsor chain from user {user_id} did not reach an end within {bound} steps")]
    SponsorCycle { user_id: Uuid, bound: usize },

    #[error("user id is the nil UUID")]
    NilUserId,
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn position_errors_name_the_limit_they_compared_against() {
        let user_id = Uuid::from_u128(1);
        assert_eq!(
            TreeError::PositionBeyondWidth {
                user_id,
                position: 3,
                width: 3
            }
            .to_string(),
            format!("position 3 out of range for user {user_id} (width 3)")
        );
        assert_eq!(
            TreeError::PositionOutOfRange {
                user_id,
                position: 2,
                child_count: 1
            }
            .to_string(),
            format!("position 2 out of range for user {user_id} (has 1 children)")
        );
    }
}
