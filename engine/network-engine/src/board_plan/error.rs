use uuid::Uuid;

/// Why an `upline` entry was refused.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum UplineFault {
    Nil,
    JoiningMember,
    Sponsor,
    Repeat { first_index: usize },
}

impl std::fmt::Display for UplineFault {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        match self {
            UplineFault::Nil => write!(f, "the nil UUID"),
            UplineFault::JoiningMember => write!(f, "the joining member"),
            UplineFault::Sponsor => write!(f, "the sponsor_id"),
            UplineFault::Repeat { first_index } => {
                write!(f, "which also appears at entry {first_index}")
            }
        }
    }
}

/// Errors returned by board plan operations.
///
/// Every fallible operation returns `Result<T, BoardPlanError>`.
/// Input errors (missing member, duplicate, invalid dimensions)
/// are always reported through this enum, never through panics.
#[derive(Debug, Clone, PartialEq, thiserror::Error)]
pub enum BoardPlanError {
    #[error("member already exists: {0}")]
    MemberAlreadyExists(Uuid),

    #[error("member is awaiting reassignment: {0}")]
    MemberAwaitingReassignment(Uuid),

    #[error("board not found: {0}")]
    BoardNotFound(Uuid),

    #[error("member not found: {0}")]
    MemberNotFound(Uuid),

    #[error("no boards have open positions")]
    NoBoardsAvailable,

    #[error("member {0} names the nil UUID as sponsor_id")]
    NilSponsor(Uuid),

    #[error(
        "member {user_id} names themselves as sponsor_id but sends an upline of length {entries}"
    )]
    UplineWithoutSponsor { user_id: Uuid, entries: usize },

    #[error("upline entry {index} for member {user_id} is {entry}, {fault}")]
    InvalidUpline {
        user_id: Uuid,
        index: usize,
        entry: Uuid,
        fault: UplineFault,
    },

    #[error("board {board_id} has {filled} of {total} positions filled")]
    BoardFull {
        board_id: Uuid,
        filled: usize,
        total: usize,
    },

    #[error("the first board id is the nil UUID")]
    NilBoardId,

    #[error("invalid dimensions {width}x{height}: {reason}")]
    InvalidDimensions {
        width: u8,
        height: u8,
        reason: String,
    },
}
