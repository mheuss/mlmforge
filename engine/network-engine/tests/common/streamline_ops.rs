//! Random operations over trees and streamlines, shared by property tests.

use network_engine::streamline::StreamlineEngine;
use network_engine::streamline::change::StreamStep;
use proptest::prelude::*;
use uuid::Uuid;

use super::uuid_from_index;

/// One random operation: a kind and three numbers to plan it with.
pub type Op = (u8, usize, usize, usize);

/// A random sequence of tree operations.
pub fn ops() -> impl Strategy<Value = Vec<Op>> {
    prop::collection::vec((0u8..8, 0usize..64, 0usize..64, 0usize..8), 1..80)
}

/// A member id this sequence has not used yet.
pub fn fresh_id(next: &mut usize) -> Uuid {
    *next += 1;
    uuid_from_index(*next)
}

/// How many people a streamline sequence draws from.
const PEOPLE: usize = 16;

/// A random sequence of picks.
pub fn picks() -> impl Strategy<Value = Vec<Op>> {
    prop::collection::vec((0u8..14, 0usize..1024, 0usize..1024, 0usize..1024), 1..60)
}

/// Builds an engine with `member_count` members in one line, all sponsored by the first.
pub fn build_engine(member_count: usize) -> StreamlineEngine {
    let first = uuid_from_index(1);
    let mut steps = vec![open(1, 1, first, 1000)];
    steps.extend((2..=member_count).map(|i| StreamStep::Join {
        user_id: uuid_from_index(i),
        stream_id: 1,
        sponsor_id: Some(first),
        enrolled_at: 1000,
    }));
    let mut engine = StreamlineEngine::without_settings();
    engine
        .apply_stream_change(&steps)
        .expect("fixture construction should succeed");
    engine
}

fn person(n: usize) -> Uuid {
    Uuid::from_u128(n as u128 + 1)
}

/// The kinds of pick that `plan` always turns into a valid change set.
pub const ALWAYS_APPLY: std::ops::RangeInclusive<u8> = 4..=9;

/// Plans one change set, valid or not.
pub fn plan(engine: &StreamlineEngine, (kind, a, b, c): Op, at: i64) -> Vec<StreamStep> {
    let state = engine.state();
    let next = state.next_stream_id;
    let mut members: Vec<Uuid> = engine.member_ids().collect();
    members.sort_unstable();
    let someone = person(a % PEOPLE);
    if members.is_empty() && kind < 12 {
        return vec![open(next, 1 + (c % 2) as u32, someone, at)];
    }
    let member = members.get(a % members.len().max(1)).copied();
    let member = member.unwrap_or(someone);
    match kind {
        0..=3 => {
            let stream = &state.streams[b % state.streams.len()];
            let sponsor = stream.people[c % stream.people.len()].user_id;
            vec![StreamStep::Join {
                user_id: someone,
                stream_id: stream.id,
                sponsor_id: (c % 5 != 0).then_some(sponsor),
                enrolled_at: at,
            }]
        }
        4 | 5 => removal(engine, member),
        6 => vec![open(next, 1 + (c % 3) as u32, member, at)],
        7 | 8 => {
            let owned = |frozen: bool| -> Vec<u32> {
                state
                    .streams
                    .iter()
                    .filter(|s| s.owner_id == Some(member) && s.frozen == frozen)
                    .map(|s| s.id)
                    .collect()
            };
            let (mut active, frozen) = (owned(false), owned(true));
            if c % 2 == 0 && !active.is_empty() {
                let keep = b % active.len();
                return vec![StreamStep::Freeze {
                    stream_ids: active.split_off(keep),
                }];
            }
            let mut steps = Vec::new();
            if !frozen.is_empty() {
                steps.push(StreamStep::Unfreeze { stream_ids: frozen });
            }
            steps.push(open(next, 1, member, at));
            steps
        }
        9 => {
            let unowned: Vec<_> = state
                .streams
                .iter()
                .filter(|s| s.owner_id.is_none())
                .collect();
            let Some(stream) = unowned.get(b % unowned.len().max(1)) else {
                return removal(engine, member);
            };
            let top = stream.people[0].user_id;
            vec![StreamStep::SetOwner {
                stream_ids: unowned
                    .iter()
                    .filter(|s| s.people[0].user_id == top)
                    .map(|s| s.id)
                    .collect(),
                owner_id: Some(top),
            }]
        }
        10 => {
            let mut steps = removal(engine, member);
            if steps.len() == 1 {
                let stream = &state.streams[b % state.streams.len()];
                return vec![StreamStep::Freeze {
                    stream_ids: vec![stream.id],
                }];
            }
            steps.remove(c % steps.len());
            steps
        }
        11 => vec![StreamStep::SetSponsor {
            user_ids: vec![member],
            sponsor_id: Some(members[b % members.len()]),
        }],
        _ => (0..1 + b % 3)
            .map(|i| raw_step(a + 23 * i, b + i / 2, c + 3 * i, next, at))
            .collect(),
    }
}

fn open(first_stream_id: u32, count: u32, owner_id: Uuid, created_at: i64) -> StreamStep {
    StreamStep::OpenStreams {
        first_stream_id,
        count,
        owner_id,
        created_at,
    }
}

/// The steps that remove one person and settle every stream they sat in.
fn removal(engine: &StreamlineEngine, user_id: Uuid) -> Vec<StreamStep> {
    let view = engine.view(&[user_id], true);
    let Some(leaver) = view.people.first() else {
        return vec![StreamStep::Leave { user_id }];
    };
    let ids = |keep: &dyn Fn(bool, bool, bool) -> bool| -> Vec<u32> {
        leaver
            .streams
            .iter()
            .filter(|s| keep(s.member_count == 1, s.owned, s.frozen))
            .map(|s| s.id)
            .collect()
    };
    let mut steps = Vec::new();
    let recruits = leaver.recruits.clone().unwrap_or_default();
    if !recruits.is_empty() {
        steps.push(StreamStep::SetSponsor {
            user_ids: recruits,
            sponsor_id: leaver.sponsor_id,
        });
    }
    steps.push(StreamStep::Leave { user_id });
    let alone = ids(&|alone, _, _| alone);
    if !alone.is_empty() {
        steps.push(StreamStep::CloseStreams { stream_ids: alone });
    }
    let handed_on = ids(&|alone, owned, _| !alone && owned);
    if !handed_on.is_empty() {
        steps.push(StreamStep::SetOwner {
            stream_ids: handed_on,
            owner_id: None,
        });
    }
    let thawed = ids(&|alone, owned, frozen| !alone && owned && frozen);
    if !thawed.is_empty() {
        steps.push(StreamStep::Unfreeze { stream_ids: thawed });
    }
    steps
}

/// One step with little regard for the structure it lands on.
fn raw_step(a: usize, b: usize, c: usize, next: u32, at: i64) -> StreamStep {
    let user_id = if c % 13 == 0 {
        Uuid::nil()
    } else {
        person(a % PEOPLE)
    };
    let other = (c % 3 != 0).then_some(person(b % PEOPLE));
    let stream_id = if c % 4 == 1 { next } else { 1 + (b % 8) as u32 };
    let stream_ids = match c % 7 {
        0 => vec![],
        1 => vec![stream_id, stream_id],
        _ => vec![stream_id],
    };
    match a / PEOPLE % 8 {
        0 => open(next + (c % 4 == 0) as u32, (c % 3) as u32, user_id, at),
        1 => StreamStep::Join {
            user_id,
            stream_id,
            sponsor_id: other,
            enrolled_at: at,
        },
        2 => StreamStep::Leave { user_id },
        3 => StreamStep::SetSponsor {
            user_ids: match c % 7 {
                0 => vec![],
                1 => vec![user_id, user_id],
                _ => vec![user_id],
            },
            sponsor_id: other,
        },
        4 => StreamStep::SetOwner {
            stream_ids,
            owner_id: other,
        },
        5 => StreamStep::Freeze { stream_ids },
        6 => StreamStep::Unfreeze { stream_ids },
        _ => StreamStep::CloseStreams { stream_ids },
    }
}
