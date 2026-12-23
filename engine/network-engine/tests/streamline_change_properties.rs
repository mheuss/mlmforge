//! Random change sets over a streamline that holds no settings.

use std::collections::BTreeMap;

use network_engine::streamline::StreamlineEngine;
use network_engine::streamline::change::StreamStep;
use network_engine::streamline::change::refusal::{FinalRefusal, StreamChangeError};
use proptest::prelude::*;
use proptest::strategy::ValueTree;
use proptest::test_runner::{TestCaseError, TestRunner};
use uuid::Uuid;

/// What to plan, and three numbers to plan it with.
type Pick = (u8, usize, usize, usize);

const PEOPLE: usize = 16;

fn picks() -> impl Strategy<Value = Vec<Pick>> {
    prop::collection::vec((0u8..11, 0usize..1024, 0usize..1024, 0usize..1024), 1..60)
}

fn person(n: usize) -> Uuid {
    Uuid::from_u128(n as u128 + 1)
}

/// Plans one change set. Most are ones a caller would plan. The rest break a rule on purpose.
fn plan(engine: &StreamlineEngine, (kind, a, b, c): Pick, at: i64) -> Vec<StreamStep> {
    let state = engine.state();
    let next = state.next_stream_id;
    let mut members: Vec<Uuid> = engine.member_ids().collect();
    members.sort_unstable();
    let someone = person(a % PEOPLE);
    if members.is_empty() && kind != 10 {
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
        7 => {
            let owned: Vec<_> = state
                .streams
                .iter()
                .filter(|s| s.owner_id.is_some())
                .collect();
            let Some(stream) = owned.get(b % owned.len().max(1)) else {
                return removal(engine, member);
            };
            let stream_ids = vec![stream.id];
            if stream.frozen {
                vec![StreamStep::Unfreeze { stream_ids }]
            } else {
                vec![StreamStep::Freeze { stream_ids }]
            }
        }
        8 => {
            let mut steps = removal(engine, member);
            steps.remove(c % steps.len());
            steps
        }
        9 => vec![StreamStep::SetSponsor {
            user_ids: vec![member],
            sponsor_id: Some(members[b % members.len()]),
        }],
        _ => (0..1 + b % 3)
            .map(|i| raw_step(a + 23 * i, b + i, c + 3 * i, next, at))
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
    let stream_id = 1 + (b % 8) as u32;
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
    fn a_check_or_refusal_changes_nothing_and_what_applies_restores(picks in picks()) {
        let mut engine = StreamlineEngine::without_settings();
        for (at, pick) in (1i64..).zip(picks) {
            let steps = plan(&engine, pick, at);
            let before = snapshot(&engine);
            let next_before = engine.state().next_stream_id;

            let checked = engine.check_stream_change(&steps);
            prop_assert_eq!(&snapshot(&engine), &before, "after checking {:?}", steps);

            let applied = engine.apply_stream_change(&steps);
            prop_assert_eq!(&applied, &checked, "{:?}", steps);
            if applied.is_err() {
                prop_assert_eq!(&snapshot(&engine), &before, "after refusing {:?}", steps);
                continue;
            }
            prop_assert!(engine.state().next_stream_id >= next_before);
            assert_restores(&engine)?;
        }
    }
}

/// Fails when the generator stops reaching a case in the list below.
#[test]
fn the_generator_reaches_each_listed_case() {
    let mut runner = TestRunner::deterministic();
    let mut reached: BTreeMap<String, usize> = BTreeMap::new();
    for _ in 0..2048 {
        let sequence = picks().new_tree(&mut runner).unwrap().current();
        let mut engine = StreamlineEngine::without_settings();
        for (at, pick) in (1i64..).zip(sequence) {
            let steps = plan(&engine, pick, at);
            let names: Vec<String> = match engine.apply_stream_change(&steps) {
                Ok(()) => steps
                    .iter()
                    .map(|step| format!("applied {}", step.kind()))
                    .collect(),
                Err(StreamChangeError::StepRefused { reason, .. }) => {
                    vec![format!("refused {}", reason.rule_code())]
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
        assert!(reached.contains_key(name), "never reached: {name}");
    }
}
