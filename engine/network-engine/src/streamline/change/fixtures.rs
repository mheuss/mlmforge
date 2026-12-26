//! Shorthand for building and reading streamlines in tests.

use uuid::Uuid;

use super::StreamStep;
use crate::streamline::engine::{StreamlineEngine, recruits_by_sponsor};

pub(crate) fn u(n: u128) -> Uuid {
    Uuid::from_u128(n)
}

pub(crate) fn open(first_stream_id: u32, count: u32, owner: u128) -> StreamStep {
    StreamStep::OpenStreams {
        first_stream_id,
        count,
        owner_id: u(owner),
        created_at: 10 + i64::from(first_stream_id),
    }
}

pub(crate) fn join(user: u128, stream_id: u32, sponsor: Option<u128>) -> StreamStep {
    StreamStep::Join {
        user_id: u(user),
        stream_id,
        sponsor_id: sponsor.map(u),
        enrolled_at: 100 + user as i64,
    }
}

pub(crate) fn leave(user: u128) -> StreamStep {
    StreamStep::Leave { user_id: u(user) }
}

pub(crate) fn set_sponsor(users: &[u128], sponsor: Option<u128>) -> StreamStep {
    StreamStep::SetSponsor {
        user_ids: users.iter().copied().map(u).collect(),
        sponsor_id: sponsor.map(u),
    }
}

pub(crate) fn set_owner(stream_ids: &[u32], owner: Option<u128>) -> StreamStep {
    StreamStep::SetOwner {
        stream_ids: stream_ids.to_vec(),
        owner_id: owner.map(u),
    }
}

pub(crate) fn freeze(stream_ids: &[u32]) -> StreamStep {
    StreamStep::Freeze {
        stream_ids: stream_ids.to_vec(),
    }
}

pub(crate) fn unfreeze(stream_ids: &[u32]) -> StreamStep {
    StreamStep::Unfreeze {
        stream_ids: stream_ids.to_vec(),
    }
}

pub(crate) fn close(stream_ids: &[u32]) -> StreamStep {
    StreamStep::CloseStreams {
        stream_ids: stream_ids.to_vec(),
    }
}

/// The structure that `steps` make from an empty one.
pub(crate) fn built(steps: &[StreamStep]) -> StreamlineEngine {
    let mut engine = StreamlineEngine::without_settings();
    engine.apply_stream_change(steps).unwrap();
    engine
}

/// Stream 1 holds 1, 2, 3 and is owned by 1. Stream 2 is owned by 1 and frozen. Stream 3 is owned by 2.
pub(crate) fn three_streams() -> StreamlineEngine {
    built(&[
        open(1, 1, 1),
        join(2, 1, Some(1)),
        join(3, 1, Some(2)),
        open(2, 1, 1),
        open(3, 1, 2),
        freeze(&[2]),
    ])
}

/// Each stream as its ID, owner, frozen flag and people from the top down.
pub(crate) fn lines(engine: &StreamlineEngine) -> Vec<(u32, Option<u128>, bool, Vec<u128>)> {
    engine
        .state()
        .streams
        .iter()
        .map(|s| {
            let people = s.people.iter().map(|p| p.user_id.as_u128()).collect();
            (s.id, s.owner_id.map(|o| o.as_u128()), s.frozen, people)
        })
        .collect()
}

/// Each true sponsor as a recruit and sponsor pair.
pub(crate) fn sponsors(engine: &StreamlineEngine) -> Vec<(u128, u128)> {
    engine
        .state()
        .sponsors
        .iter()
        .map(|s| (s.user_id.as_u128(), s.sponsor_id.as_u128()))
        .collect()
}

pub(crate) fn snapshot(engine: &StreamlineEngine) -> serde_json::Value {
    serde_json::to_value(engine).unwrap()
}

/// The structure and its saved form are sound, and its recruit index matches its sponsor record.
pub(crate) fn assert_sound(engine: &StreamlineEngine) {
    assert_eq!(engine.validate_restored(), Ok(()));
    let saved: StreamlineEngine = serde_json::from_value(snapshot(engine)).unwrap();
    assert_eq!(saved.validate_restored(), Ok(()));
    assert_eq!(engine.recruits, recruits_by_sponsor(&engine.true_sponsors));
}

pub(crate) fn with_settings() -> StreamlineEngine {
    use crate::config::streamline::{FreezeOnDemotion, StreamAssignmentMode};
    use crate::streamline::engine::StreamlineConfig;

    let config = StreamlineConfig {
        assignment_mode: StreamAssignmentMode::SponsorStream,
        enrollment_stream_choice: false,
        freeze_on_demotion: FreezeOnDemotion::FreezeOwner,
    };
    StreamlineEngine::new(config, 1000)
}
