//! Runs one step of a stream change set.

use std::collections::HashSet;
use std::fmt::Display;
use std::hash::Hash;

use uuid::Uuid;

use super::journal::StreamJournal;
use super::refusal::StreamStepRefusal;
use super::{MAX_STREAMS_OPENED_PER_CHANGE, StreamStep};
use crate::streamline::engine::{Stream, StreamlineEngine};
use crate::tree::change::ChangeTree;
use crate::tree::change::journal::Journal;
use crate::tree::node::Node;

/// Runs one step, or refuses it.
pub(super) fn run_step(
    engine: &mut StreamlineEngine,
    j: &mut StreamJournal,
    step: &StreamStep,
) -> Result<(), StreamStepRefusal> {
    match step {
        StreamStep::OpenStreams {
            first_stream_id,
            count,
            owner_id,
            created_at,
        } => open_streams(engine, j, *first_stream_id, *count, *owner_id, *created_at),
        StreamStep::Join {
            user_id,
            stream_id,
            sponsor_id,
            enrolled_at,
        } => join(engine, j, *user_id, *stream_id, *sponsor_id, *enrolled_at),
        StreamStep::Leave { user_id } => leave(engine, j, *user_id),
        StreamStep::SetSponsor {
            user_ids,
            sponsor_id,
        } => set_sponsor(engine, j, user_ids, *sponsor_id),
        StreamStep::SetOwner {
            stream_ids,
            owner_id,
        } => set_owner(engine, j, stream_ids, *owner_id),
        StreamStep::Freeze { stream_ids } => set_frozen(engine, j, stream_ids, true),
        StreamStep::Unfreeze { stream_ids } => set_frozen(engine, j, stream_ids, false),
        StreamStep::CloseStreams { stream_ids } => close_streams(engine, j, stream_ids),
    }
}

fn open_streams(
    engine: &mut StreamlineEngine,
    j: &mut StreamJournal,
    first: u32,
    count: u32,
    owner_id: Uuid,
    created_at: i64,
) -> Result<(), StreamStepRefusal> {
    if owner_id.is_nil() {
        return Err(StreamStepRefusal::NilUserId);
    }
    if count == 0 {
        return Err(StreamStepRefusal::StreamCountZero);
    }
    let next = engine.next_stream_id;
    if first != next {
        return Err(StreamStepRefusal::StreamIdNotNext { first, next });
    }
    let limit = MAX_STREAMS_OPENED_PER_CHANGE;
    let opened = u64::from(j.opened()) + u64::from(count);
    if opened > u64::from(limit) {
        return Err(StreamStepRefusal::TooManyStreamsOpened { opened, limit });
    }
    // Keeps the next ID below u32::MAX.
    let left = (u32::MAX - 1).saturating_sub(next);
    if count > left {
        return Err(StreamStepRefusal::StreamIdsExhausted {
            needed: count,
            left,
        });
    }

    j.record_user_streams(engine, owner_id);
    j.record_stream_owners(engine, owner_id);
    for _ in 0..count {
        let stream_id = engine.create_stream(owner_id, created_at);
        j.record_opened(stream_id);
    }
    Ok(())
}

fn join(
    engine: &mut StreamlineEngine,
    j: &mut StreamJournal,
    user_id: Uuid,
    stream_id: u32,
    sponsor_id: Option<Uuid>,
    enrolled_at: i64,
) -> Result<(), StreamStepRefusal> {
    if user_id.is_nil() {
        return Err(StreamStepRefusal::NilUserId);
    }
    if engine.user_streams.contains_key(&user_id) {
        return Err(StreamStepRefusal::UserAlreadyExists(user_id));
    }
    require_streams(engine, &[stream_id])?;
    if let Some(sponsor_id) = sponsor_id {
        check_sponsor(engine, &HashSet::from([user_id]), sponsor_id)?;
    }

    j.edit_stream(engine, stream_id, |stream, tree| {
        append(stream, tree, user_id, enrolled_at);
    });
    j.record_user_streams(engine, user_id);
    engine.user_streams.insert(user_id, vec![stream_id]);
    j.set_true_sponsor(engine, user_id, sponsor_id);
    Ok(())
}

fn leave(
    engine: &mut StreamlineEngine,
    j: &mut StreamJournal,
    user_id: Uuid,
) -> Result<(), StreamStepRefusal> {
    let Some(stream_ids) = engine.user_streams.get(&user_id).cloned() else {
        return Err(StreamStepRefusal::UserNotFound(user_id));
    };
    for stream_id in stream_ids {
        j.edit_stream(engine, stream_id, |stream, tree| {
            close_gap(stream, tree, user_id);
        });
    }
    j.record_user_streams(engine, user_id);
    engine.user_streams.remove(&user_id);
    j.set_true_sponsor(engine, user_id, None);
    Ok(())
}

fn set_sponsor(
    engine: &mut StreamlineEngine,
    j: &mut StreamJournal,
    user_ids: &[Uuid],
    sponsor_id: Option<Uuid>,
) -> Result<(), StreamStepRefusal> {
    let recruits = distinct("user_ids", user_ids)?;
    for user_id in user_ids {
        if !engine.user_streams.contains_key(user_id) {
            return Err(StreamStepRefusal::UserNotFound(*user_id));
        }
    }
    if let Some(sponsor_id) = sponsor_id {
        check_sponsor(engine, &recruits, sponsor_id)?;
    }
    for &user_id in user_ids {
        j.set_true_sponsor(engine, user_id, sponsor_id);
    }
    Ok(())
}

fn set_owner(
    engine: &mut StreamlineEngine,
    j: &mut StreamJournal,
    stream_ids: &[u32],
    owner_id: Option<Uuid>,
) -> Result<(), StreamStepRefusal> {
    let named = distinct("stream_ids", stream_ids)?;
    require_streams(engine, stream_ids)?;
    if owner_id.is_some_and(|owner| owner.is_nil()) {
        return Err(StreamStepRefusal::NilUserId);
    }

    disown(engine, j, &named);
    for &stream_id in stream_ids {
        j.edit_stream(engine, stream_id, |stream, _| {
            stream.owner_id = owner_id.unwrap_or(Uuid::nil());
        });
    }
    if let Some(owner_id) = owner_id {
        j.record_stream_owners(engine, owner_id);
        let owned = engine.stream_owners.entry(owner_id).or_default();
        owned.extend(stream_ids);
        owned.sort_unstable();
    }
    Ok(())
}

fn set_frozen(
    engine: &mut StreamlineEngine,
    j: &mut StreamJournal,
    stream_ids: &[u32],
    frozen: bool,
) -> Result<(), StreamStepRefusal> {
    distinct("stream_ids", stream_ids)?;
    require_streams(engine, stream_ids)?;
    for &stream_id in stream_ids {
        if engine.streams[&stream_id].frozen == frozen {
            return Err(if frozen {
                StreamStepRefusal::StreamAlreadyFrozen(stream_id)
            } else {
                StreamStepRefusal::StreamNotFrozen(stream_id)
            });
        }
    }
    for &stream_id in stream_ids {
        j.edit_stream(engine, stream_id, |stream, _| stream.frozen = frozen);
    }
    Ok(())
}

fn close_streams(
    engine: &mut StreamlineEngine,
    j: &mut StreamJournal,
    stream_ids: &[u32],
) -> Result<(), StreamStepRefusal> {
    let named = distinct("stream_ids", stream_ids)?;
    require_streams(engine, stream_ids)?;
    for &stream_id in stream_ids {
        let member_count = engine.streams[&stream_id].member_count();
        if member_count > 0 {
            return Err(StreamStepRefusal::StreamNotEmpty {
                stream_id,
                member_count,
            });
        }
    }
    disown(engine, j, &named);
    for &stream_id in stream_ids {
        j.close_stream(engine, stream_id);
    }
    Ok(())
}

/// The entries of a step's list as a set, refusing an empty list and a repeated entry.
fn distinct<T: Copy + Eq + Hash + Display>(
    field: &'static str,
    entries: &[T],
) -> Result<HashSet<T>, StreamStepRefusal> {
    if entries.is_empty() {
        return Err(StreamStepRefusal::EmptyList(field));
    }
    let mut seen = HashSet::with_capacity(entries.len());
    for entry in entries {
        if !seen.insert(*entry) {
            return Err(StreamStepRefusal::RepeatedEntry {
                field,
                entry: entry.to_string(),
            });
        }
    }
    Ok(seen)
}

fn require_streams(engine: &StreamlineEngine, stream_ids: &[u32]) -> Result<(), StreamStepRefusal> {
    match stream_ids
        .iter()
        .find(|id| !engine.streams.contains_key(id))
    {
        Some(&stream_id) => Err(StreamStepRefusal::StreamNotFound(stream_id)),
        None => Ok(()),
    }
}

/// Refuses a sponsor that `recruits` cannot all take.
fn check_sponsor(
    engine: &StreamlineEngine,
    recruits: &HashSet<Uuid>,
    sponsor_id: Uuid,
) -> Result<(), StreamStepRefusal> {
    if recruits.contains(&sponsor_id) {
        return Err(StreamStepRefusal::SponsorIsSelf(sponsor_id));
    }
    if !engine.user_streams.contains_key(&sponsor_id) {
        return Err(StreamStepRefusal::SponsorNotFound(sponsor_id));
    }
    // Only a recruit who sponsors someone can be above the sponsor.
    if !recruits
        .iter()
        .any(|user_id| engine.recruits.contains_key(user_id))
    {
        return Ok(());
    }
    let mut above = engine.true_sponsor(sponsor_id);
    // Bounded by the record, so a damaged one cannot spin here.
    for _ in 0..engine.true_sponsors.len() {
        let Some(user_id) = above else {
            break;
        };
        if recruits.contains(&user_id) {
            return Err(StreamStepRefusal::SponsorCycle {
                user_id,
                sponsor_id,
            });
        }
        above = engine.true_sponsor(user_id);
    }
    Ok(())
}

/// Takes the named streams out of their owners' lists.
fn disown(engine: &mut StreamlineEngine, j: &mut StreamJournal, named: &HashSet<u32>) {
    let owners: HashSet<Uuid> = named
        .iter()
        .map(|stream_id| engine.streams[stream_id].owner_id)
        .filter(|owner_id| !owner_id.is_nil())
        .collect();
    for owner_id in owners {
        j.record_stream_owners(engine, owner_id);
        if let Some(owned) = engine.stream_owners.get_mut(&owner_id) {
            owned.retain(|stream_id| !named.contains(stream_id));
            if owned.is_empty() {
                engine.stream_owners.remove(&owner_id);
            }
        }
    }
}

/// Seats a person at the end of the line.
fn append(stream: &mut Stream, j: &mut Journal, user_id: Uuid, enrolled_at: i64) {
    let arena = stream.tree.arena_mut();
    let above = stream.bottom.map(|bottom| arena.index[&bottom]);
    let depth = above.map_or(0, |slot| arena.node(slot).depth + 1);
    let seat = j.alloc(
        arena,
        Node {
            user_id,
            parent: above,
            children: Vec::new(),
            sponsor: above,
            sponsored: Vec::new(),
            depth,
            enrolled_at,
        },
    );
    match above {
        Some(slot) => {
            let node = j.node_mut(arena, slot);
            node.children.push(seat);
            node.sponsored.push(seat);
        }
        None => j.set_root(arena, Some(seat)),
    }
    j.set_index(arena, user_id, Some(seat));
    stream.bottom = Some(user_id);
}

/// Takes a person out of the line and joins the people on either side.
fn close_gap(stream: &mut Stream, j: &mut Journal, user_id: Uuid) {
    let arena = stream.tree.arena_mut();
    let seat = arena.index[&user_id];
    let above = arena.node(seat).parent;
    let below = arena.node(seat).children.first().copied();

    match above {
        Some(slot) => {
            let node = j.node_mut(arena, slot);
            node.children = below.into_iter().collect();
            node.sponsored = below.into_iter().collect();
        }
        None => j.set_root(arena, below),
    }
    match below {
        Some(slot) => {
            let node = j.node_mut(arena, slot);
            node.parent = above;
            node.sponsor = above;
        }
        None => stream.bottom = above.map(|slot| arena.node(slot).user_id),
    }
    let mut next = below;
    while let Some(slot) = next {
        let node = j.node_mut(arena, slot);
        node.depth -= 1;
        next = node.children.first().copied();
    }
    j.set_index(arena, user_id, None);
    j.tombstone(arena, seat);
}

#[cfg(test)]
mod tests {
    use super::super::fixtures::*;
    use super::super::refusal::StreamChangeError;
    use super::super::{MAX_STREAMS_OPENED_PER_CHANGE, StreamStep};
    use super::{StreamJournal, run_step};
    use crate::streamline::engine::StreamlineEngine;
    use serde_json::json;
    use std::collections::HashMap;
    use uuid::Uuid;

    #[test]
    fn steps_build_streams_seats_owners_and_sponsors() {
        let engine = three_streams();

        assert_eq!(
            lines(&engine),
            vec![
                (1, Some(1), false, vec![1, 2, 3]),
                (2, Some(1), true, vec![1]),
                (3, Some(2), false, vec![2]),
            ]
        );
        assert_eq!(sponsors(&engine), vec![(2, 1), (3, 2)]);
        assert_eq!(engine.state().next_stream_id, 4);
        assert_eq!(engine.state().streams[0].created_at, 11);
        assert_eq!(engine.state().streams[0].people[1].enrolled_at, 102);
        assert_sound(&engine);
    }

    #[test]
    fn a_leaver_leaves_every_stream_and_each_line_closes_up() {
        for (leaver, first_line, last_line) in [
            (1, vec![2, 3, 4], vec![2]),
            (3, vec![1, 2, 4], vec![2]),
            (4, vec![1, 2, 3], vec![2]),
        ] {
            let mut engine = three_streams();
            engine
                .apply_stream_change(&[join(4, 1, Some(1)), set_sponsor(&[2, 3, 4], None)])
                .unwrap();
            let mut steps = vec![leave(leaver)];
            if leaver == 1 {
                steps.extend([close(&[2]), set_owner(&[1], None)]);
            }

            engine.apply_stream_change(&steps).unwrap();

            let lines = lines(&engine);
            assert_eq!(lines[0].3, first_line, "leaver {leaver}");
            assert_eq!(lines.last().unwrap().3, last_line, "leaver {leaver}");
            assert!(!engine.contains_member(u(leaver)), "leaver {leaver}");
            assert_sound(&engine);
        }
    }

    #[test]
    fn a_stream_keeps_its_saved_form_after_people_leave() {
        let mut engine = three_streams();
        for steps in [
            vec![
                join(4, 1, Some(1)),
                join(5, 1, None),
                join(6, 1, None),
                set_sponsor(&[3], None),
            ],
            vec![leave(2), close(&[3])],
            vec![leave(5), join(7, 1, None)],
        ] {
            engine.apply_stream_change(&steps).unwrap();
        }

        let index: HashMap<Uuid, usize> =
            HashMap::from([(u(1), 0), (u(3), 2), (u(4), 3), (u(6), 5), (u(7), 4)]);
        let left = Uuid::nil();
        assert_eq!(
            snapshot(&engine)["streams"]["1"],
            json!({
                "id": 1,
                "owner_id": u(1),
                "frozen": false,
                "created_at": 11,
                "bottom": u(7),
                "tree": {"arena": {
                    "root": 0,
                    "free_list": [1],
                    "index": index,
                    "nodes": [
                        {"user_id": u(1), "parent": null, "children": [2], "sponsor": null, "sponsored": [2], "depth": 0, "enrolled_at": 11},
                        {"user_id": left, "parent": null, "children": [], "sponsor": null, "sponsored": [], "depth": 0, "enrolled_at": 0},
                        {"user_id": u(3), "parent": 0, "children": [3], "sponsor": 0, "sponsored": [3], "depth": 1, "enrolled_at": 103},
                        {"user_id": u(4), "parent": 2, "children": [5], "sponsor": 2, "sponsored": [5], "depth": 2, "enrolled_at": 104},
                        {"user_id": u(7), "parent": 5, "children": [], "sponsor": 5, "sponsored": [], "depth": 4, "enrolled_at": 107},
                        {"user_id": u(6), "parent": 3, "children": [4], "sponsor": 3, "sponsored": [4], "depth": 3, "enrolled_at": 106}
                    ]
                }}
            })
        );
    }

    #[test]
    fn the_last_person_can_leave_and_the_next_id_stays() {
        let mut engine = StreamlineEngine::without_settings();
        engine.apply_stream_change(&[open(1, 2, 1)]).unwrap();

        engine
            .apply_stream_change(&[leave(1), close(&[1, 2])])
            .unwrap();

        assert_eq!(lines(&engine), vec![]);
        assert_eq!(engine.state().next_stream_id, 3);
        assert_sound(&engine);
    }

    #[test]
    fn a_join_after_a_leave_takes_the_end_of_the_line() {
        let mut engine = three_streams();
        engine
            .apply_stream_change(&[leave(3), join(4, 1, Some(2))])
            .unwrap();

        assert_eq!(lines(&engine)[0].3, vec![1, 2, 4]);
        assert_sound(&engine);
    }

    #[test]
    fn set_owner_moves_a_stream_between_owners_and_keeps_each_list_in_order() {
        let mut engine = three_streams();
        engine
            .apply_stream_change(&[
                set_sponsor(&[2], None),
                leave(1),
                close(&[2]),
                set_owner(&[1], Some(2)),
            ])
            .unwrap();

        assert_eq!(engine.stream_owners[&u(2)], vec![1, 3]);
        assert!(!engine.stream_owners.contains_key(&u(1)));
        assert_sound(&engine);
    }

    #[test]
    fn a_passing_check_changes_nothing() {
        let mut engine = three_streams();
        let before = snapshot(&engine);

        let checked = engine.check_stream_change(&[
            set_sponsor(&[2], None),
            leave(1),
            close(&[2]),
            set_owner(&[1], None),
            open(4, 2, 3),
            join(5, 5, Some(3)),
            freeze(&[5]),
        ]);

        assert_eq!(checked, Ok(()));
        assert_eq!(snapshot(&engine), before);
        assert_sound(&engine);
    }

    #[test]
    fn checking_one_step_alone_puts_back_everything_it_wrote() {
        let mut gap = three_streams();
        gap.apply_stream_change(&[leave(3)]).unwrap();
        for (mut engine, step) in [
            (three_streams(), open(4, 2, 1)),
            (three_streams(), open(4, 1, 9)),
            (three_streams(), join(9, 1, Some(3))),
            (gap, join(9, 1, None)),
            (three_streams(), leave(3)),
            (three_streams(), set_sponsor(&[3], Some(1))),
            (three_streams(), set_sponsor(&[3], None)),
            (three_streams(), set_owner(&[1], None)),
            (three_streams(), freeze(&[1])),
            (three_streams(), unfreeze(&[2])),
        ] {
            let before = snapshot(&engine);

            let checked = engine.check_stream_change(std::slice::from_ref(&step));

            assert_eq!(checked, Ok(()), "{step:?}");
            assert_eq!(snapshot(&engine), before, "{step:?}");
            assert_sound(&engine);
        }
    }

    #[test]
    fn undoing_a_close_alone_puts_the_empty_stream_back() {
        let mut engine = three_streams();
        let mut setup = StreamJournal::start(&engine);
        for step in [open(4, 1, 9), leave(9)] {
            run_step(&mut engine, &mut setup, &step).unwrap();
        }
        let before = snapshot(&engine);

        let mut j = StreamJournal::start(&engine);
        run_step(&mut engine, &mut j, &close(&[4])).unwrap();
        assert_ne!(snapshot(&engine), before);
        j.restore(&mut engine);

        assert_eq!(snapshot(&engine), before);
    }

    #[test]
    fn an_empty_change_set_passes_and_changes_nothing() {
        let mut engine = three_streams();
        let before = snapshot(&engine);

        assert_eq!(engine.check_stream_change(&[]), Ok(()));
        assert_eq!(engine.apply_stream_change(&[]), Ok(()));
        assert_eq!(snapshot(&engine), before);
    }

    #[test]
    fn a_join_seats_the_person_in_the_stream_it_names() {
        let mut engine = three_streams();
        engine.apply_stream_change(&[join(4, 3, Some(1))]).unwrap();

        let people: Vec<_> = lines(&engine).into_iter().map(|line| line.3).collect();
        assert_eq!(people, vec![vec![1, 2, 3], vec![1], vec![2, 4]]);
        assert_eq!(sponsors(&engine), vec![(2, 1), (3, 2), (4, 1)]);
    }

    #[test]
    fn set_sponsor_records_the_sponsor_it_names() {
        let mut engine = three_streams();
        engine
            .apply_stream_change(&[set_sponsor(&[3], Some(1))])
            .unwrap();

        assert_eq!(sponsors(&engine), vec![(2, 1), (3, 1)]);
    }

    #[test]
    fn a_refused_set_puts_back_both_owners_of_a_stream() {
        let mut engine = three_streams();
        let before = snapshot(&engine);

        let refused = engine.apply_stream_change(&[set_owner(&[1], Some(2)), leave(9)]);

        assert!(refused.is_err());
        assert_eq!(snapshot(&engine), before);
    }

    #[test]
    fn one_change_set_can_open_the_limit_and_no_more() {
        let limit = MAX_STREAMS_OPENED_PER_CHANGE;
        let mut engine = StreamlineEngine::without_settings();

        engine.apply_stream_change(&[open(1, limit, 1)]).unwrap();

        assert_eq!(engine.stream_count(), limit as usize);
        assert_eq!(engine.state().next_stream_id, limit + 1);
        assert_eq!(
            engine
                .apply_stream_change(&[
                    open(limit + 1, 2, 1),
                    open(limit + 3, limit, 1),
                    open(0, 1, 1),
                ])
                .unwrap_err()
                .to_string(),
            "step 1 (open_streams) refused: the change set opens 65538 streams by this step; the limit is 65536"
        );
    }

    #[test]
    fn every_rule_refuses_and_leaves_the_structure_as_it_was() {
        let limit = MAX_STREAMS_OPENED_PER_CHANGE;
        let rows: Vec<(&str, Vec<StreamStep>)> = vec![
            ("NIL_USER_ID", vec![open(4, 1, 0)]),
            ("NIL_USER_ID", vec![join(0, 1, None)]),
            ("NIL_USER_ID", vec![set_owner(&[1], Some(0))]),
            ("USER_ALREADY_EXISTS", vec![join(2, 3, None)]),
            ("USER_NOT_FOUND", vec![leave(9)]),
            ("USER_NOT_FOUND", vec![set_sponsor(&[3, 9], None)]),
            ("SPONSOR_NOT_FOUND", vec![join(9, 1, Some(8))]),
            ("SPONSOR_NOT_FOUND", vec![set_sponsor(&[3], Some(8))]),
            ("SPONSOR_IS_SELF", vec![join(9, 1, Some(9))]),
            ("SPONSOR_IS_SELF", vec![set_sponsor(&[2, 3], Some(3))]),
            ("SPONSOR_CYCLE_WOULD_FORM", vec![set_sponsor(&[1], Some(3))]),
            (
                "SPONSOR_CYCLE_WOULD_FORM",
                vec![leave(1), join(1, 3, Some(2))],
            ),
            ("STREAM_NOT_FOUND", vec![join(9, 7, None)]),
            ("STREAM_NOT_FOUND", vec![set_owner(&[1, 7], None)]),
            ("STREAM_NOT_FOUND", vec![freeze(&[1, 7])]),
            ("STREAM_NOT_FOUND", vec![unfreeze(&[2, 7])]),
            ("STREAM_NOT_FOUND", vec![close(&[7])]),
            ("STREAM_ID_NOT_NEXT", vec![open(3, 1, 1)]),
            ("STREAM_ID_NOT_NEXT", vec![open(5, 1, 1)]),
            ("STREAM_COUNT_ZERO", vec![open(4, 0, 1)]),
            ("TOO_MANY_STREAMS_OPENED", vec![open(4, limit + 1, 1)]),
            (
                "TOO_MANY_STREAMS_OPENED",
                vec![open(4, 1, 1), open(5, limit, 1)],
            ),
            ("STREAM_ALREADY_FROZEN", vec![freeze(&[1, 2])]),
            ("STREAM_NOT_FROZEN", vec![unfreeze(&[2, 1])]),
            ("STREAM_NOT_EMPTY", vec![close(&[3])]),
            ("EMPTY_LIST", vec![set_sponsor(&[], None)]),
            ("EMPTY_LIST", vec![set_owner(&[], None)]),
            ("EMPTY_LIST", vec![freeze(&[])]),
            ("EMPTY_LIST", vec![unfreeze(&[])]),
            ("EMPTY_LIST", vec![close(&[])]),
            ("REPEATED_ENTRY", vec![set_sponsor(&[3, 3], None)]),
            ("REPEATED_ENTRY", vec![set_owner(&[1, 1], None)]),
            ("REPEATED_ENTRY", vec![freeze(&[1, 1])]),
            ("REPEATED_ENTRY", vec![unfreeze(&[2, 2])]),
            ("REPEATED_ENTRY", vec![close(&[2, 2])]),
        ];
        // The second prefix gives the undo something to put back.
        for prefix in [
            vec![],
            vec![join(50, 3, Some(2)), open(4, 1, 50), leave(50)],
        ] {
            for (rule, steps) in &rows {
                if !prefix.is_empty()
                    && steps
                        .iter()
                        .any(|s| matches!(s, StreamStep::OpenStreams { .. }))
                {
                    continue;
                }
                let steps: Vec<StreamStep> = prefix.iter().chain(steps).cloned().collect();
                let last = steps.len() - 1;
                let mut engine = three_streams();
                let before = snapshot(&engine);
                for run in [
                    StreamlineEngine::check_stream_change,
                    StreamlineEngine::apply_stream_change,
                ] {
                    match run(&mut engine, &steps) {
                        Err(StreamChangeError::StepRefused {
                            index,
                            kind,
                            reason,
                        }) => {
                            assert_eq!(reason.rule_code(), *rule, "{steps:?}: {reason}");
                            assert_eq!((index, kind), (last, steps[last].kind()), "{steps:?}");
                        }
                        other => panic!("{rule}: {steps:?} answered {other:?}"),
                    }
                    assert_eq!(snapshot(&engine), before, "{rule}: {steps:?}");
                    assert_sound(&engine);
                }
            }
        }
    }

    #[test]
    fn opening_streams_past_the_last_id_is_refused() {
        let mut engine = three_streams();
        engine.next_stream_id = u32::MAX - 3;
        let before = snapshot(&engine);

        let refused = engine.apply_stream_change(&[open(u32::MAX - 3, 3, 1)]);

        match refused {
            Err(StreamChangeError::StepRefused { reason, .. }) => {
                assert_eq!(reason.rule_code(), "STREAM_IDS_EXHAUSTED");
                assert_eq!(
                    reason.to_string(),
                    "the step needs 3 new stream ids; 2 are left"
                );
            }
            other => panic!("answered {other:?}"),
        }
        assert_eq!(snapshot(&engine), before);

        engine
            .apply_stream_change(&[open(u32::MAX - 3, 2, 1)])
            .unwrap();
        assert_sound(&engine);
    }

    #[test]
    fn a_structure_with_settings_takes_no_change_set() {
        let mut engine = with_settings();
        let before = snapshot(&engine);

        assert_eq!(
            engine.apply_stream_change(&[open(2, 1, 1)]),
            Err(StreamChangeError::HoldsSettings)
        );
        assert_eq!(
            engine.check_stream_change(&[]),
            Err(StreamChangeError::HoldsSettings)
        );
        assert_eq!(snapshot(&engine), before);
    }
}
