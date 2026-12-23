//! Random change sets over a streamline that holds no settings.

use std::collections::BTreeMap;

use network_engine::streamline::StreamlineEngine;
use network_engine::streamline::change::StreamStep;
use network_engine::streamline::change::refusal::{FinalRefusal, StreamChangeError};
use network_engine::streamline::reads::{SeatState, SponsorRecord, StreamState, StreamlineState};
use proptest::prelude::*;
use proptest::strategy::ValueTree;
use proptest::test_runner::{TestCaseError, TestRunner};
use uuid::Uuid;

/// What to plan, and three numbers to plan it with.
type Pick = (u8, usize, usize, usize);

const PEOPLE: usize = 16;

/// The kinds of pick whose change set always applies.
const VALID: std::ops::RangeInclusive<u8> = 4..=9;

fn picks() -> impl Strategy<Value = Vec<Pick>> {
    prop::collection::vec((0u8..14, 0usize..1024, 0usize..1024, 0usize..1024), 1..60)
}

fn person(n: usize) -> Uuid {
    Uuid::from_u128(n as u128 + 1)
}

/// Plans one change set, valid or not.
fn plan(engine: &StreamlineEngine, (kind, a, b, c): Pick, at: i64) -> Vec<StreamStep> {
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

/// Whether `steps`, planned from `kind`, are known to be valid on `state`.
fn must_apply(state: &StreamlineState, kind: u8, steps: &[StreamStep]) -> bool {
    let sponsor_of = |user: Uuid| {
        let record = state.sponsors.iter().find(|r| r.user_id == user);
        record.map(|r| r.sponsor_id)
    };
    match (kind, steps) {
        (0..=3, [StreamStep::Join { user_id, .. }]) => {
            let mut seats = state.streams.iter().flat_map(|s| &s.people);
            !seats.any(|seat| seat.user_id == *user_id)
        }
        (
            11,
            [
                StreamStep::SetSponsor {
                    user_ids,
                    sponsor_id,
                },
            ],
        ) => {
            let mut chain = std::iter::successors(*sponsor_id, |user| sponsor_of(*user));
            !chain.any(|user| user_ids.contains(&user))
        }
        _ => VALID.contains(&kind),
    }
}

/// Carries out one accepted step on `state`.
fn expect(state: &mut StreamlineState, step: &StreamStep) {
    let mut sponsors: BTreeMap<Uuid, Uuid> = state
        .sponsors
        .iter()
        .map(|r| (r.user_id, r.sponsor_id))
        .collect();
    let mut set_sponsor = |user_id: Uuid, sponsor_id: Option<Uuid>| match sponsor_id {
        Some(sponsor_id) => sponsors.insert(user_id, sponsor_id),
        None => sponsors.remove(&user_id),
    };
    let named = |s: &StreamState, ids: &[u32]| ids.contains(&s.id);
    let streams = &mut state.streams;
    match step {
        StreamStep::OpenStreams {
            first_stream_id,
            count,
            owner_id,
            created_at,
        } => {
            assert_eq!(*first_stream_id, state.next_stream_id);
            for _ in 0..*count {
                streams.push(StreamState {
                    id: state.next_stream_id,
                    owner_id: Some(*owner_id),
                    frozen: false,
                    created_at: *created_at,
                    people: vec![SeatState {
                        user_id: *owner_id,
                        enrolled_at: *created_at,
                    }],
                });
                state.next_stream_id += 1;
            }
        }
        StreamStep::Join {
            user_id,
            stream_id,
            sponsor_id,
            enrolled_at,
        } => {
            for stream in streams.iter_mut().filter(|s| s.id == *stream_id) {
                stream.people.push(SeatState {
                    user_id: *user_id,
                    enrolled_at: *enrolled_at,
                });
            }
            set_sponsor(*user_id, *sponsor_id);
        }
        StreamStep::Leave { user_id } => {
            for stream in streams.iter_mut() {
                stream.people.retain(|seat| seat.user_id != *user_id);
            }
            set_sponsor(*user_id, None);
        }
        StreamStep::SetSponsor {
            user_ids,
            sponsor_id,
        } => {
            for user_id in user_ids {
                set_sponsor(*user_id, *sponsor_id);
            }
        }
        StreamStep::SetOwner {
            stream_ids,
            owner_id,
        } => {
            for stream in streams.iter_mut().filter(|s| named(s, stream_ids)) {
                stream.owner_id = *owner_id;
            }
        }
        StreamStep::Freeze { stream_ids } => {
            for stream in streams.iter_mut().filter(|s| named(s, stream_ids)) {
                stream.frozen = true;
            }
        }
        StreamStep::Unfreeze { stream_ids } => {
            for stream in streams.iter_mut().filter(|s| named(s, stream_ids)) {
                stream.frozen = false;
            }
        }
        StreamStep::CloseStreams { stream_ids } => streams.retain(|s| !named(s, stream_ids)),
    }
    state.sponsors = sponsors
        .into_iter()
        .map(|(user_id, sponsor_id)| SponsorRecord {
            user_id,
            sponsor_id,
        })
        .collect();
}

fn snapshot(engine: &StreamlineEngine) -> serde_json::Value {
    serde_json::to_value(engine).unwrap()
}

/// Restores the structure and compares it with the original.
fn assert_restores(engine: &StreamlineEngine) -> Result<(), TestCaseError> {
    let text = serde_json::to_string(engine).unwrap();
    let restored: StreamlineEngine = serde_json::from_str(&text).unwrap();
    prop_assert_eq!(restored.validate_restored(), Ok(()), "{}", text);
    prop_assert_eq!(snapshot(&restored), snapshot(engine));
    prop_assert_eq!(restored.state(), engine.state());

    let mut members: Vec<Uuid> = engine.member_ids().collect();
    members.sort_unstable();
    let view = engine.view(&members, true);
    prop_assert_eq!(&restored.view(&members, true), &view);
    for person in &view.people {
        let ids: Vec<u32> = person.streams.iter().map(|s| s.id).collect();
        prop_assert!(ids.windows(2).all(|pair| pair[0] < pair[1]), "{:?}", ids);
    }
    Ok(())
}

proptest! {
    #[test]
    fn a_change_set_does_what_its_steps_say_or_nothing(picks in picks()) {
        let mut engine = StreamlineEngine::without_settings();
        for (at, pick) in (1i64..).zip(picks) {
            let steps = plan(&engine, pick, at);
            let before = snapshot(&engine);
            let mut expected = engine.state();

            let checked = engine.check_stream_change(&steps);
            prop_assert_eq!(&snapshot(&engine), &before, "after checking {:?}", steps);

            let applied = engine.apply_stream_change(&steps);
            prop_assert_eq!(&applied, &checked, "{:?}", steps);
            if must_apply(&expected, pick.0, &steps) {
                prop_assert_eq!(&applied, &Ok(()), "{:?}", steps);
            }
            if applied.is_err() {
                prop_assert_eq!(&snapshot(&engine), &before, "after refusing {:?}", steps);
                continue;
            }
            steps.iter().for_each(|step| expect(&mut expected, step));
            prop_assert_eq!(engine.state(), expected, "{:?}", steps);
            assert_restores(&engine)?;
        }
    }
}

/// Names what an applied change set reached.
fn applied_names(before: &StreamlineState, steps: &[StreamStep]) -> Vec<String> {
    let mut names = Vec::new();
    if let Some(StreamStep::Join { stream_id, .. }) = steps.first() {
        for stream in before.streams.iter().filter(|s| s.id == *stream_id) {
            if stream.frozen {
                names.push("applied join to a frozen stream".into());
            }
            if stream.owner_id.is_none() {
                names.push("applied join to an unowned stream".into());
            }
        }
    }
    for (i, step) in steps.iter().enumerate() {
        names.push(format!("applied {}", step.kind()));
        match step {
            StreamStep::SetOwner {
                owner_id: Some(_), ..
            } => names.push("applied set_owner to a person".into()),
            StreamStep::Freeze { stream_ids } if stream_ids.len() > 1 => {
                names.push("applied freeze of several".into());
            }
            StreamStep::OpenStreams { .. }
                if i > 0 && matches!(steps[i - 1], StreamStep::Unfreeze { .. }) =>
            {
                names.push("applied unfreeze then open".into());
            }
            _ => {}
        }
    }
    names
}

/// Fails when the generator rarely reaches a case in the list below.
#[test]
fn the_generator_reaches_each_listed_case() {
    let mut runner = TestRunner::deterministic();
    let mut reached: BTreeMap<String, usize> = BTreeMap::new();
    for _ in 0..2048 {
        let sequence = picks().new_tree(&mut runner).unwrap().current();
        let mut engine = StreamlineEngine::without_settings();
        for (at, pick) in (1i64..).zip(sequence) {
            let steps = plan(&engine, pick, at);
            let before = engine.state();
            let names: Vec<String> = match engine.apply_stream_change(&steps) {
                Ok(()) => applied_names(&before, &steps),
                Err(StreamChangeError::StepRefused { index, reason, .. }) => {
                    let mut names = vec![format!("refused {}", reason.rule_code())];
                    if index > 0 {
                        names.push("refused after another step".into());
                    }
                    names
                }
                Err(StreamChangeError::FinalStateRefused(refusal)) => {
                    vec![format!(
                        "final {}",
                        match refusal {
                            FinalRefusal::EmptyStream(_) => "empty stream",
                            FinalRefusal::OwnerNotOnTop { .. } => "owner not on top",
                            FinalRefusal::FrozenWithoutOwner(_) => "frozen without owner",
                            FinalRefusal::LeaverStillSponsors { .. } => "leaver still sponsors",
                            FinalRefusal::BelowTopTwice { .. } => "below top twice",
                        }
                    )]
                }
                Err(e) => panic!("{steps:?} answered {e}"),
            };
            for name in names {
                *reached.entry(name).or_default() += 1;
            }
        }
    }
    eprintln!("reached: {reached:#?}");
    for name in [
        "applied open_streams",
        "applied join",
        "applied leave",
        "applied set_sponsor",
        "applied set_owner",
        "applied freeze",
        "applied unfreeze",
        "applied close_streams",
        "applied join to a frozen stream",
        "applied join to an unowned stream",
        "applied set_owner to a person",
        "applied freeze of several",
        "applied unfreeze then open",
        "refused after another step",
        "refused NIL_USER_ID",
        "refused USER_ALREADY_EXISTS",
        "refused USER_NOT_FOUND",
        "refused SPONSOR_NOT_FOUND",
        "refused SPONSOR_IS_SELF",
        "refused SPONSOR_CYCLE_WOULD_FORM",
        "refused STREAM_NOT_FOUND",
        "refused STREAM_ID_NOT_NEXT",
        "refused STREAM_COUNT_ZERO",
        "refused STREAM_ALREADY_FROZEN",
        "refused STREAM_NOT_FROZEN",
        "refused STREAM_NOT_EMPTY",
        "refused EMPTY_LIST",
        "refused REPEATED_ENTRY",
        "final empty stream",
        "final owner not on top",
        "final frozen without owner",
        "final leaver still sponsors",
    ] {
        let count = reached.get(name).copied().unwrap_or(0);
        assert!(count >= 20, "reached {count} times: {name}");
    }
}
