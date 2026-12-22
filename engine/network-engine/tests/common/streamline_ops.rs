//! Random operations over a streamline engine, shared by property tests.

use network_engine::config::streamline::{FreezeOnDemotion, StreamAssignmentMode};
use network_engine::streamline::StreamlineError;
use network_engine::streamline::engine::{StreamlineConfig, StreamlineEngine};
use proptest::prelude::*;
use uuid::Uuid;

use super::uuid_from_index;

/// One random operation: a kind and three random picks.
pub type Op = (u8, usize, usize, usize);

/// A random sequence of streamline operations.
pub fn ops() -> impl Strategy<Value = Vec<Op>> {
    prop::collection::vec((0u8..8, 0usize..64, 0usize..64, 0usize..8), 1..80)
}

/// A member id this sequence has not used yet.
pub fn fresh_id(next: &mut usize) -> Uuid {
    *next += 1;
    uuid_from_index(*next)
}

/// The member a removal op takes out, preferring the owner of a frozen stream with recruits.
pub fn removal_target(engine: &StreamlineEngine, live: &[Uuid], a: usize, b: usize) -> Uuid {
    if b % 2 == 0 {
        let mut frozen: Vec<_> = engine
            .list_streams()
            .into_iter()
            .filter(|s| s.frozen && s.member_count > 1 && live.contains(&s.owner_id))
            .collect();
        frozen.sort_by_key(|s| s.id);
        if !frozen.is_empty() {
            return frozen[a % frozen.len()].owner_id;
        }
    }
    live[a % live.len()]
}

/// Applies one operation to the engine and to its list of live members.
pub fn streamline_step(
    engine: &mut StreamlineEngine,
    live: &mut Vec<Uuid>,
    next: &mut usize,
    op: Op,
) {
    let (kind, a, b, c) = op;
    let timestamp = 1000 + *next as i64;
    if live.is_empty() || kind <= 5 {
        let id = fresh_id(next);
        let mut streams = engine.list_streams();
        streams.sort_by_key(|stream| (stream.created_at, stream.id));
        let owners: Vec<Uuid> = streams
            .iter()
            .map(|stream| stream.owner_id)
            .filter(|owner| live.contains(owner))
            .collect();
        let sponsor = if live.is_empty() {
            uuid_from_index(0)
        } else if b % 2 == 0 && !owners.is_empty() {
            owners[b / 2 % owners.len()]
        } else {
            live[b % live.len()]
        };
        let stream_override = if c % 3 == 0 {
            Some((c / 3) as u32 + 1)
        } else {
            None
        };
        match engine.add_member(id, sponsor, timestamp, stream_override) {
            Ok(_) => live.push(id),
            Err(
                StreamlineError::StreamChoiceNotAllowed
                | StreamlineError::StreamNotFound(_)
                | StreamlineError::StreamFrozen(_)
                | StreamlineError::SponsorNotInStream(_, _)
                | StreamlineError::NoStreamsAvailable,
            ) => {}
            Err(e) => panic!(
                "adding {id} sponsored by {sponsor} with stream override {stream_override:?} returned an error: {e}"
            ),
        }
        return;
    }
    let target = live[a % live.len()];
    match kind {
        6 => {
            let target = removal_target(engine, live, a, b);
            if let Err(e) = engine.remove_member(target, timestamp) {
                panic!("removing {target} returned an error: {e}");
            }
        }
        _ if c % 2 == 0 => {
            let total = (c / 2) as u32 + 1;
            if let Err(e) = engine.expand_streams(target, total, timestamp) {
                panic!("expanding {target} to {total} streams returned an error: {e}");
            }
        }
        _ => {
            // Aim at an owner so a demotion can freeze something.
            let target = if c % 4 == 1 {
                let mut owners: Vec<Uuid> = engine
                    .list_streams()
                    .iter()
                    .map(|stream| stream.owner_id)
                    .filter(|owner| live.contains(owner))
                    .collect();
                owners.sort_unstable();
                owners.dedup();
                owners
                    .get(a % owners.len().max(1))
                    .copied()
                    .unwrap_or(target)
            } else {
                target
            };
            let total = (b % 5) as u32;
            let owns_a_stream = engine
                .list_streams()
                .iter()
                .any(|stream| stream.owner_id == target);
            match engine.update_stream_allowance(target, total, timestamp) {
                Ok(_) => {}
                Err(StreamlineError::NoOwnedStreams(owner))
                    if owner == target && !owns_a_stream => {}
                Err(e) => {
                    panic!("setting {target}'s stream allowance to {total} returned an error: {e}")
                }
            }
        }
    }
    live.retain(|u| engine.contains_member(*u));
}

/// A streamline config from the three generated settings.
pub fn streamline_config(
    round_robin: bool,
    choice: bool,
    freeze: FreezeOnDemotion,
) -> StreamlineConfig {
    StreamlineConfig {
        assignment_mode: if round_robin {
            StreamAssignmentMode::RoundRobin
        } else {
            StreamAssignmentMode::SponsorStream
        },
        enrollment_stream_choice: choice,
        freeze_on_demotion: freeze,
    }
}
