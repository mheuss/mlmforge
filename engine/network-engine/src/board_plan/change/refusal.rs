//! Why a board change set was refused.

use uuid::Uuid;

use super::BoardStepKind;

/// Why one step was refused.
#[derive(Debug, Clone, PartialEq, thiserror::Error)]
pub enum BoardStepRefusal {
    #[error("user_id is the nil UUID")]
    NilUserId,
    #[error("a new board's board_id is the nil UUID")]
    NilBoardId,
    #[error("the structure holds no board {0}")]
    BoardNotFound(Uuid),
    #[error("board {board_id} has all {seats} positions filled")]
    BoardFull { board_id: Uuid, seats: usize },
    #[error("board {board_id} has {filled} of {seats} positions filled")]
    BoardNotFull {
        board_id: Uuid,
        filled: usize,
        seats: usize,
    },
    #[error("position is {position}; the next open position on board {board_id} is {next}")]
    PositionNotNext {
        board_id: Uuid,
        position: u32,
        next: usize,
    },
    #[error("user {user_id} already sits on board {board_id}")]
    UserAlreadyOnBoard { user_id: Uuid, board_id: Uuid },
    #[error("user {user_id} does not sit on board {board_id}")]
    UserNotOnBoard { user_id: Uuid, board_id: Uuid },
    #[error("new_boards lists {found} boards; a split makes {width}")]
    NewBoardCount { found: usize, width: usize },
    #[error("board id {0} is already in use")]
    BoardIdInUse(Uuid),
    #[error("new board {board_id} has seq {seq}; expected {next}")]
    BoardSeqNotNext { board_id: Uuid, seq: u64, next: u64 },
    #[error("the step needs {needed} new board seqs; {left} are left")]
    BoardSeqsExhausted { needed: u64, left: u64 },
    #[error("new board {0} lists nobody")]
    NewBoardEmpty(Uuid),
    #[error("new board {board_id} lists {listed} people; a board has {seats} positions")]
    NewBoardTooLarge {
        board_id: Uuid,
        listed: usize,
        seats: usize,
    },
    #[error("new_boards lists {0}, the cycled user")]
    CycledUserListed(Uuid),
    #[error("new_boards lists user {0} more than once")]
    UserListedTwice(Uuid),
    #[error("user {user_id} sits on board {board_id} and is in no new board")]
    UserNotListed { user_id: Uuid, board_id: Uuid },
    #[error(
        "user_ids differs from the people on board {board_id} at position {position}: user_ids has {}, the board has {}",
        .listed.map_or_else(|| "nobody".to_string(), |u| u.to_string()),
        .seated.map_or_else(|| "nobody".to_string(), |u| u.to_string())
    )]
    UserIdsMismatch {
        board_id: Uuid,
        position: usize,
        listed: Option<Uuid>,
        seated: Option<Uuid>,
    },
}

impl BoardStepRefusal {
    /// The rule's wire code.
    pub fn rule_code(&self) -> &'static str {
        match self {
            BoardStepRefusal::NilUserId => "NIL_USER_ID",
            BoardStepRefusal::NilBoardId => "NIL_BOARD_ID",
            BoardStepRefusal::BoardNotFound(_) => "BOARD_NOT_FOUND",
            BoardStepRefusal::BoardFull { .. } => "BOARD_FULL",
            BoardStepRefusal::BoardNotFull { .. } => "BOARD_NOT_FULL",
            BoardStepRefusal::PositionNotNext { .. } => "POSITION_NOT_NEXT",
            BoardStepRefusal::UserAlreadyOnBoard { .. } => "USER_ALREADY_ON_BOARD",
            BoardStepRefusal::UserNotOnBoard { .. } => "USER_NOT_ON_BOARD",
            BoardStepRefusal::NewBoardCount { .. } => "NEW_BOARD_COUNT",
            BoardStepRefusal::BoardIdInUse(_) => "BOARD_ID_IN_USE",
            BoardStepRefusal::BoardSeqNotNext { .. } => "BOARD_SEQ_NOT_NEXT",
            BoardStepRefusal::BoardSeqsExhausted { .. } => "BOARD_SEQS_EXHAUSTED",
            BoardStepRefusal::NewBoardEmpty(_) => "NEW_BOARD_EMPTY",
            BoardStepRefusal::NewBoardTooLarge { .. } => "NEW_BOARD_TOO_LARGE",
            BoardStepRefusal::CycledUserListed(_) => "CYCLED_USER_LISTED",
            BoardStepRefusal::UserListedTwice(_) => "USER_LISTED_TWICE",
            BoardStepRefusal::UserNotListed { .. } => "USER_NOT_LISTED",
            BoardStepRefusal::UserIdsMismatch { .. } => "USER_IDS_MISMATCH",
        }
    }
}

/// Why a board change set was refused or left the structure unusable.
#[derive(Debug, Clone, PartialEq, thiserror::Error)]
pub enum BoardChangeError {
    #[error("step {index} ({kind}) refused: {reason}")]
    StepRefused {
        index: usize,
        kind: BoardStepKind,
        reason: BoardStepRefusal,
    },
    #[error(
        "the boards fail validation after an undo: {detail}{}",
        refusal.as_ref().map(|r| format!(" while undoing: {r}")).unwrap_or_default()
    )]
    RestoreFailed {
        refusal: Option<String>,
        detail: String,
    },
}
