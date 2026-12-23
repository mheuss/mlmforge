//! Why a stream change set was refused.

use uuid::Uuid;

use super::StreamStepKind;

/// Why one step was refused.
#[derive(Debug, Clone, PartialEq, thiserror::Error)]
pub enum StreamStepRefusal {
    #[error("a user id is the nil UUID")]
    NilUserId,
    #[error("user {0} already holds a seat")]
    UserAlreadyExists(Uuid),
    #[error("user {0} holds no seat")]
    UserNotFound(Uuid),
    #[error("sponsor {0} holds no seat")]
    SponsorNotFound(Uuid),
    #[error("user {0} cannot sponsor itself")]
    SponsorIsSelf(Uuid),
    #[error("sponsoring {user_id} by {sponsor_id} would make a sponsor cycle")]
    SponsorCycle { user_id: Uuid, sponsor_id: Uuid },
    #[error("stream {0} does not exist")]
    StreamNotFound(u32),
    #[error("first_stream_id is {first}; the next stream id is {next}")]
    StreamIdNotNext { first: u32, next: u32 },
    #[error("count is 0")]
    StreamCountZero,
    #[error("the change set opens {opened} streams; the limit is {limit}")]
    TooManyStreamsOpened { opened: u64, limit: u32 },
    #[error("the step needs {needed} new stream ids; {left} are left")]
    StreamIdsExhausted { needed: u32, left: u32 },
    #[error("stream {0} is already frozen")]
    StreamAlreadyFrozen(u32),
    #[error("stream {0} is not frozen")]
    StreamNotFrozen(u32),
    #[error("stream {stream_id} holds {member_count} people")]
    StreamNotEmpty { stream_id: u32, member_count: usize },
    #[error("{0} is empty")]
    EmptyList(&'static str),
    #[error("{field} lists {entry} more than once")]
    RepeatedEntry { field: &'static str, entry: String },
}

impl StreamStepRefusal {
    /// The rule's wire code.
    pub fn rule_code(&self) -> &'static str {
        match self {
            StreamStepRefusal::NilUserId => "NIL_USER_ID",
            StreamStepRefusal::UserAlreadyExists(_) => "USER_ALREADY_EXISTS",
            StreamStepRefusal::UserNotFound(_) => "USER_NOT_FOUND",
            StreamStepRefusal::SponsorNotFound(_) => "SPONSOR_NOT_FOUND",
            StreamStepRefusal::SponsorIsSelf(_) => "SPONSOR_IS_SELF",
            StreamStepRefusal::SponsorCycle { .. } => "SPONSOR_CYCLE_WOULD_FORM",
            StreamStepRefusal::StreamNotFound(_) => "STREAM_NOT_FOUND",
            StreamStepRefusal::StreamIdNotNext { .. } => "STREAM_ID_NOT_NEXT",
            StreamStepRefusal::StreamCountZero => "STREAM_COUNT_ZERO",
            StreamStepRefusal::TooManyStreamsOpened { .. } => "TOO_MANY_STREAMS_OPENED",
            StreamStepRefusal::StreamIdsExhausted { .. } => "STREAM_IDS_EXHAUSTED",
            StreamStepRefusal::StreamAlreadyFrozen(_) => "STREAM_ALREADY_FROZEN",
            StreamStepRefusal::StreamNotFrozen(_) => "STREAM_NOT_FROZEN",
            StreamStepRefusal::StreamNotEmpty { .. } => "STREAM_NOT_EMPTY",
            StreamStepRefusal::EmptyList(_) => "EMPTY_LIST",
            StreamStepRefusal::RepeatedEntry { .. } => "REPEATED_ENTRY",
        }
    }
}

/// Why a stream change set was refused or left the structure unusable.
#[derive(Debug, Clone, PartialEq, thiserror::Error)]
pub enum StreamChangeError {
    #[error("this streamline holds settings; it takes no stream change sets")]
    HoldsSettings,
    #[error("step {index} ({kind}) refused: {reason}")]
    StepRefused {
        index: usize,
        kind: StreamStepKind,
        reason: StreamStepRefusal,
    },
}
