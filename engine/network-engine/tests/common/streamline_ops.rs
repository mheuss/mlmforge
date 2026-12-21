//! Random operations over a streamline engine, shared by property tests.

use network_engine::config::streamline::{FreezeOnDemotion, StreamAssignmentMode};
use network_engine::streamline::StreamlineError;
use network_engine::streamline::engine::{StreamlineConfig, StreamlineEngine};
use proptest::prelude::*;
use uuid::Uuid;

use super::uuid_from_index;

/// One random operation: a kind and three random picks.
pub type Op = (u8, usize, usize, usize);

pub fn ops() -> impl Strategy<Value = Vec<Op>> {
    prop::collection::vec((0u8..8, 0usize..64, 0usize..64, 0usize..8), 1..80)
}

pub fn fresh_id(next: &mut usize) -> Uuid {
    *next += 1;
    uuid_from_index(*next)
}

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
