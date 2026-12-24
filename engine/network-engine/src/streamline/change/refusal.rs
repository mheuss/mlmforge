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
    #[error("the change set opens {opened} streams by this step; the limit is {limit}")]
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

/// Why the state after the last step was refused.
#[derive(Debug, Clone, PartialEq, thiserror::Error)]
pub enum FinalRefusal {
    #[error("empty stream check: stream {0} holds nobody")]
    EmptyStream(u32),
    #[error(
        "owner on top check: stream {stream_id} is owned by {owner_id}; its top person is {top}"
    )]
    OwnerNotOnTop {
        stream_id: u32,
        owner_id: Uuid,
        top: Uuid,
    },
    #[error("frozen owner check: stream {0} is frozen and has no owner")]
    FrozenWithoutOwner(u32),
    #[error("departed sponsor check: {user_id} holds no seat and is the sponsor of {recruit_id}")]
    LeaverStillSponsors { user_id: Uuid, recruit_id: Uuid },
    #[error(
        "single join check: {user_id} sits below the top of streams {stream_id} and {other_stream_id}"
    )]
    BelowTopTwice {
        user_id: Uuid,
        stream_id: u32,
        other_stream_id: u32,
    },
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
    #[error("the final state fails the {0}")]
    FinalStateRefused(FinalRefusal),
    #[error(
        "the streamline fails validation after restoring{}: {detail}{}",
        failed_step.map(|(i, k)| format!(" from step {i} ({k})")).unwrap_or_default(),
        refusal.as_ref().map(|r| format!(" while undoing: {r}")).unwrap_or_default()
    )]
    RestoreFailed {
        failed_step: Option<(usize, StreamStepKind)>,
        refusal: Option<String>,
        detail: String,
    },
}
