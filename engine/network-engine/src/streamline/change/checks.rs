//! Checks the state a stream change set leaves.

use uuid::Uuid;

use super::journal::StreamJournal;
use super::refusal::FinalRefusal;
use crate::streamline::engine::{Stream, StreamlineEngine};

/// Refuses a final state that breaks a shape rule in a stream or person `j` touched.
pub(super) fn final_checks(
    engine: &StreamlineEngine,
    j: &StreamJournal,
) -> Result<(), FinalRefusal> {
    let streams: Vec<&Stream> = j
        .touched_streams()
        .iter()
        .filter_map(|id| engine.streams.get(id))
        .collect();
    let people = j.touched_people();

    let refusal = first(&streams, empty_stream)
        .or_else(|| first(&streams, owner_not_on_top))
        .or_else(|| first(&streams, frozen_without_owner))
        .or_else(|| first(&people, |user| leaver_still_sponsors(engine, *user)))
        .or_else(|| first(&people, |user| below_top_twice(engine, *user)));
    match refusal {
        Some(refusal) => Err(refusal),
        None => Ok(()),
    }
}

fn first<T>(items: &[T], check: impl Fn(&T) -> Option<FinalRefusal>) -> Option<FinalRefusal> {
    items.iter().find_map(check)
}

fn empty_stream(stream: &&Stream) -> Option<FinalRefusal> {
    (stream.member_count() == 0).then_some(FinalRefusal::EmptyStream(stream.id))
}

fn owner_not_on_top(stream: &&Stream) -> Option<FinalRefusal> {
    let top = stream.top()?;
    (!stream.owner_id.is_nil() && stream.owner_id != top).then_some(FinalRefusal::OwnerNotOnTop {
        stream_id: stream.id,
        owner_id: stream.owner_id,
        top,
    })
}

fn frozen_without_owner(stream: &&Stream) -> Option<FinalRefusal> {
    (stream.frozen && stream.owner_id.is_nil())
        .then_some(FinalRefusal::FrozenWithoutOwner(stream.id))
}

fn leaver_still_sponsors(engine: &StreamlineEngine, user_id: Uuid) -> Option<FinalRefusal> {
    if engine.user_streams.contains_key(&user_id) {
        return None;
    }
    let recruit_id = *engine.recruits.get(&user_id)?.first()?;
    Some(FinalRefusal::LeaverStillSponsors {
        user_id,
        recruit_id,
    })
}

fn below_top_twice(engine: &StreamlineEngine, user_id: Uuid) -> Option<FinalRefusal> {
    let below: Vec<u32> = engine
        .user_streams
        .get(&user_id)?
        .iter()
        .filter_map(|id| engine.streams.get(id))
        .filter(|stream| stream.top() != Some(user_id))
        .map(|stream| stream.id)
        .take(2)
        .collect();
    let [stream_id, other_stream_id] = below[..] else {
        return None;
    };
    Some(FinalRefusal::BelowTopTwice {
        user_id,
        stream_id,
        other_stream_id,
    })
}

#[cfg(test)]
mod tests {
    use super::super::fixtures::*;
    use super::super::refusal::{FinalRefusal, StreamChangeError};
    use crate::streamline::engine::StreamlineEngine;

    #[test]
    fn every_final_check_refuses_and_leaves_the_structure_as_it_was() {
        let rows = vec![
            (
                "a stream is left empty",
                vec![set_sponsor(&[2], None), leave(1), set_owner(&[1, 2], None)],
                FinalRefusal::EmptyStream(2),
            ),
            (
                "the owner has left",
                vec![set_sponsor(&[2], None), leave(1), close(&[2])],
                FinalRefusal::OwnerNotOnTop {
                    stream_id: 1,
                    owner_id: u(1),
                    top: u(2),
                },
            ),
            (
                "the owner sits below the top",
                vec![set_owner(&[1], Some(2))],
                FinalRefusal::OwnerNotOnTop {
                    stream_id: 1,
                    owner_id: u(2),
                    top: u(1),
                },
            ),
            (
                "a frozen stream loses its owner",
                vec![set_owner(&[2], None)],
                FinalRefusal::FrozenWithoutOwner(2),
            ),
            (
                "someone who left is still a sponsor",
                vec![leave(1), close(&[2]), set_owner(&[1], None)],
                FinalRefusal::LeaverStillSponsors {
                    user_id: u(1),
                    recruit_id: u(2),
                },
            ),
        ];
        for (name, steps, refusal) in rows {
            let mut engine = three_streams();
            let before = snapshot(&engine);
            for run in [
                StreamlineEngine::check_stream_change,
                StreamlineEngine::apply_stream_change,
            ] {
                assert_eq!(
                    run(&mut engine, &steps),
                    Err(StreamChangeError::FinalStateRefused(refusal.clone())),
                    "{name}"
                );
                assert_eq!(snapshot(&engine), before, "{name}");
                assert_sound(&engine);
            }
        }
    }

    #[test]
    fn the_first_failing_check_names_its_lowest_offender() {
        let no_owner = |id| set_owner(&[id], None);
        let owner_not_on_top = |owner, top| FinalRefusal::OwnerNotOnTop {
            stream_id: 1,
            owner_id: u(owner),
            top: u(top),
        };
        let leaver_sponsors = |recruit| FinalRefusal::LeaverStillSponsors {
            user_id: u(1),
            recruit_id: u(recruit),
        };
        let join_4 = || join(4, 1, Some(1));
        for (steps, refusal) in [
            (vec![leave(1)], FinalRefusal::EmptyStream(2)),
            (vec![leave(1), close(&[2])], owner_not_on_top(1, 2)),
            (
                vec![set_owner(&[1], Some(2)), no_owner(2)],
                owner_not_on_top(2, 1),
            ),
            (
                vec![set_owner(&[1], Some(2)), set_owner(&[3], Some(1))],
                owner_not_on_top(2, 1),
            ),
            (
                vec![freeze(&[1]), no_owner(1), set_owner(&[3], Some(1))],
                FinalRefusal::OwnerNotOnTop {
                    stream_id: 3,
                    owner_id: u(1),
                    top: u(2),
                },
            ),
            (
                vec![freeze(&[1]), leave(1), close(&[2]), no_owner(1)],
                FinalRefusal::FrozenWithoutOwner(1),
            ),
            (
                vec![join_4(), leave(1), close(&[2]), no_owner(1)],
                leaver_sponsors(2),
            ),
            (
                vec![join_4(), leave(1), leave(2), close(&[2, 3]), no_owner(1)],
                leaver_sponsors(4),
            ),
        ] {
            assert_eq!(
                three_streams().check_stream_change(&steps),
                Err(StreamChangeError::FinalStateRefused(refusal)),
                "{steps:?}"
            );
        }
    }

    /// `three_streams` with person 3 also seated below the top of stream 3.
    fn below_the_top_twice() -> StreamlineEngine {
        let mut engine = three_streams();
        let stream = engine.streams.get_mut(&3).unwrap();
        let mut journal = stream.tree.start_journal();
        stream.tree.append(&mut journal, Some(u(2)), u(3), 1);
        stream.bottom = Some(u(3));
        engine.user_streams.get_mut(&u(3)).unwrap().push(3);
        engine
    }

    #[test]
    fn a_departed_sponsor_is_reported_before_a_second_seat() {
        let lower_leaver = vec![open(4, 1, 3), leave(1), close(&[2]), set_owner(&[1], None)];
        let higher_leaver = vec![
            join(4, 1, None),
            join(5, 1, Some(4)),
            leave(4),
            open(4, 1, 3),
        ];
        for (steps, leaver, recruit) in [(lower_leaver, 1, 2), (higher_leaver, 4, 5)] {
            assert_eq!(
                below_the_top_twice().check_stream_change(&steps),
                Err(StreamChangeError::FinalStateRefused(
                    FinalRefusal::LeaverStillSponsors {
                        user_id: u(leaver),
                        recruit_id: u(recruit),
                    }
                )),
                "{steps:?}"
            );
        }
    }

    #[test]
    fn a_stream_or_person_the_change_set_did_not_touch_is_not_checked() {
        let mut engine = below_the_top_twice();
        engine.streams.get_mut(&2).unwrap().owner_id = uuid::Uuid::nil();

        assert_eq!(engine.apply_stream_change(&[open(4, 1, 9)]), Ok(()));
        assert_eq!(
            engine.check_stream_change(&[unfreeze(&[2]), freeze(&[2])]),
            Err(StreamChangeError::FinalStateRefused(
                FinalRefusal::FrozenWithoutOwner(2)
            ))
        );
    }

    #[test]
    fn a_person_below_the_top_twice_is_refused() {
        let mut engine = below_the_top_twice();
        let before = snapshot(&engine);

        assert_eq!(
            engine.apply_stream_change(&[open(4, 1, 3)]),
            Err(StreamChangeError::FinalStateRefused(
                FinalRefusal::BelowTopTwice {
                    user_id: u(3),
                    stream_id: 1,
                    other_stream_id: 3,
                }
            ))
        );
        assert_eq!(snapshot(&engine), before);
    }

    #[test]
    fn a_leaver_who_rejoins_may_stay_a_sponsor() {
        let mut engine = three_streams();
        engine
            .apply_stream_change(&[leave(2), close(&[3]), join(2, 1, Some(1))])
            .unwrap();

        assert_eq!(lines(&engine)[0].3, vec![1, 3, 2]);
        assert_eq!(sponsors(&engine), vec![(2, 1), (3, 2)]);
        assert_sound(&engine);
    }

    #[test]
    fn a_closed_id_is_refused_before_and_after_a_restore() {
        let mut engine = three_streams();
        engine
            .apply_stream_change(&[set_sponsor(&[3], None), leave(2), close(&[3])])
            .unwrap();
        let mut restored: StreamlineEngine = serde_json::from_value(snapshot(&engine)).unwrap();
        assert_eq!(restored.validate_restored(), Ok(()));

        for engine in [&mut engine, &mut restored] {
            assert_eq!(
                engine
                    .apply_stream_change(&[open(3, 1, 1)])
                    .unwrap_err()
                    .to_string(),
                "step 0 (open_streams) refused: first_stream_id is 3; the next stream id is 4"
            );
            engine.apply_stream_change(&[open(4, 1, 1)]).unwrap();
        }
    }

    #[test]
    fn an_emptied_structure_keeps_its_next_id_through_a_restore() {
        let mut engine = StreamlineEngine::empty();
        engine.apply_stream_change(&[open(1, 2, 1)]).unwrap();
        engine
            .apply_stream_change(&[leave(1), close(&[1, 2])])
            .unwrap();
        let mut restored: StreamlineEngine = serde_json::from_value(snapshot(&engine)).unwrap();
        assert_eq!(restored.validate_restored(), Ok(()));

        for engine in [&mut engine, &mut restored] {
            assert_eq!(
                engine
                    .apply_stream_change(&[open(1, 1, 1)])
                    .unwrap_err()
                    .to_string(),
                "step 0 (open_streams) refused: first_stream_id is 1; the next stream id is 3"
            );
            engine.apply_stream_change(&[open(3, 1, 1)]).unwrap();
        }
    }

    #[test]
    fn a_persons_streams_come_back_in_seated_order() {
        let mut engine = three_streams();
        engine
            .apply_stream_change(&[open(4, 2, 3), open(6, 1, 1)])
            .unwrap();
        let restored: StreamlineEngine = serde_json::from_value(snapshot(&engine)).unwrap();

        for engine in [&engine, &restored] {
            let view = engine.view(&[u(1), u(2), u(3)], false);
            let ids: Vec<Vec<u32>> = view
                .people
                .iter()
                .map(|p| p.streams.iter().map(|s| s.id).collect())
                .collect();
            assert_eq!(ids, vec![vec![1, 2, 6], vec![1, 3], vec![1, 4, 5]]);
        }
    }
}
