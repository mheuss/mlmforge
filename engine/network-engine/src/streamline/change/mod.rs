//! Ordered streamline changes applied whole or not at all.

mod checks;
#[cfg(any(test, feature = "fault-injection"))]
pub mod fault;
#[cfg(not(any(test, feature = "fault-injection")))]
mod fault;
#[cfg(test)]
pub(crate) mod fixtures;
mod journal;
pub mod refusal;
mod steps;

use super::engine::StreamlineEngine;
use fault::Fault;
use journal::StreamJournal;
use refusal::StreamChangeError;

use std::cell::Cell;

use serde::{Deserialize, Deserializer, Serialize};
use uuid::Uuid;

/// The most streams one change set can open.
pub const MAX_STREAMS_OPENED_PER_CHANGE: u32 = 65_536;

/// One decision in a stream change set.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(tag = "kind", rename_all = "snake_case")]
pub enum StreamStep {
    OpenStreams {
        first_stream_id: u32,
        count: u32,
        owner_id: Uuid,
        created_at: i64,
    },
    Join {
        user_id: Uuid,
        stream_id: u32,
        #[serde(deserialize_with = "nullable")]
        sponsor_id: Option<Uuid>,
        enrolled_at: i64,
    },
    Leave {
        user_id: Uuid,
    },
    SetSponsor {
        user_ids: Vec<Uuid>,
        #[serde(deserialize_with = "nullable")]
        sponsor_id: Option<Uuid>,
    },
    SetOwner {
        stream_ids: Vec<u32>,
        #[serde(deserialize_with = "nullable")]
        owner_id: Option<Uuid>,
    },
    Freeze {
        stream_ids: Vec<u32>,
    },
    Unfreeze {
        stream_ids: Vec<u32>,
    },
    CloseStreams {
        stream_ids: Vec<u32>,
    },
}

/// Reads a required value that may be null.
fn nullable<'de, D, T>(deserializer: D) -> Result<Option<T>, D::Error>
where
    D: Deserializer<'de>,
    T: Deserialize<'de>,
{
    Option::deserialize(deserializer)
}

/// The kind of a stream step.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum StreamStepKind {
    OpenStreams,
    Join,
    Leave,
    SetSponsor,
    SetOwner,
    Freeze,
    Unfreeze,
    CloseStreams,
}

impl std::fmt::Display for StreamStepKind {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str(match self {
            StreamStepKind::OpenStreams => "open_streams",
            StreamStepKind::Join => "join",
            StreamStepKind::Leave => "leave",
            StreamStepKind::SetSponsor => "set_sponsor",
            StreamStepKind::SetOwner => "set_owner",
            StreamStepKind::Freeze => "freeze",
            StreamStepKind::Unfreeze => "unfreeze",
            StreamStepKind::CloseStreams => "close_streams",
        })
    }
}

impl StreamStep {
    /// The step's kind.
    pub fn kind(&self) -> StreamStepKind {
        match self {
            StreamStep::OpenStreams { .. } => StreamStepKind::OpenStreams,
            StreamStep::Join { .. } => StreamStepKind::Join,
            StreamStep::Leave { .. } => StreamStepKind::Leave,
            StreamStep::SetSponsor { .. } => StreamStepKind::SetSponsor,
            StreamStep::SetOwner { .. } => StreamStepKind::SetOwner,
            StreamStep::Freeze { .. } => StreamStepKind::Freeze,
            StreamStep::Unfreeze { .. } => StreamStepKind::Unfreeze,
            StreamStep::CloseStreams { .. } => StreamStepKind::CloseStreams,
        }
    }
}

/// Where a stream change set was when it stopped.
#[derive(Debug, Clone, Copy, PartialEq)]
pub enum Phase {
    Step(usize, StreamStepKind),
    FinalChecks,
    Restore,
}

impl std::fmt::Display for Phase {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        match self {
            Phase::Step(i, kind) => write!(f, "step {i} ({kind})"),
            Phase::FinalChecks => f.write_str("final checks"),
            Phase::Restore => f.write_str("restore"),
        }
    }
}

thread_local! {
    static IN_PROGRESS: Cell<Option<Phase>> = const { Cell::new(None) };
}

/// The phase the last stream change set on this thread was in, if it did not return.
pub fn phase_in_progress() -> Option<Phase> {
    IN_PROGRESS.with(|c| c.get())
}

fn enter(phase: Option<Phase>) {
    IN_PROGRESS.with(|c| c.set(phase));
}

#[derive(Clone, Copy, PartialEq)]
enum Effect {
    Apply,
    Check,
}

impl StreamlineEngine {
    /// Applies `steps` whole, or refuses and leaves the structure as it was.
    pub fn apply_stream_change(&mut self, steps: &[StreamStep]) -> Result<(), StreamChangeError> {
        run(self, steps, Effect::Apply)
    }

    /// Answers as `apply_stream_change` would, and leaves the structure as it was.
    pub fn check_stream_change(&mut self, steps: &[StreamStep]) -> Result<(), StreamChangeError> {
        run(self, steps, Effect::Check)
    }
}

fn run(
    engine: &mut StreamlineEngine,
    steps: &[StreamStep],
    effect: Effect,
) -> Result<(), StreamChangeError> {
    enter(None);
    let result = run_phases(engine, steps, effect);
    // A panic skips this line, so the phase stays set.
    enter(None);
    result
}

fn run_phases(
    engine: &mut StreamlineEngine,
    steps: &[StreamStep],
    effect: Effect,
) -> Result<(), StreamChangeError> {
    let mut j = StreamJournal::start(engine);
    let mut failed_step = None;
    let mut outcome = Ok(());
    for (index, step) in steps.iter().enumerate() {
        let kind = step.kind();
        enter(Some(Phase::Step(index, kind)));
        fault::panic_if_armed(Fault::PanicAtStep(index));
        if let Err(reason) = steps::run_step(engine, &mut j, step) {
            failed_step = Some((index, kind));
            outcome = Err(StreamChangeError::StepRefused {
                index,
                kind,
                reason,
            });
            break;
        }
    }
    let outcome = outcome.and_then(|()| {
        enter(Some(Phase::FinalChecks));
        fault::panic_if_armed(Fault::PanicInFinalChecks);
        checks::final_checks(engine, &j).map_err(StreamChangeError::FinalStateRefused)
    });
    if outcome.is_ok() && effect == Effect::Apply {
        return Ok(());
    }

    enter(Some(Phase::Restore));
    fault::panic_if_armed(Fault::PanicInRestore);
    let touched = j.touched_streams();
    j.restore(engine);
    match unsound_after_undo(engine, &touched) {
        Some(detail) => Err(StreamChangeError::RestoreFailed {
            failed_step,
            refusal: outcome.err().map(|e| e.to_string()),
            detail,
        }),
        None => outcome,
    }
}

/// The first fault in a stream the undo wrote to.
fn unsound_after_undo(engine: &StreamlineEngine, touched: &[u32]) -> Option<String> {
    if fault::is_armed(Fault::FailRestore) {
        return Some("injected restore failure".into());
    }
    touched
        .iter()
        .filter_map(|id| engine.streams.get(id))
        .find_map(|stream| {
            let shape = stream.shape_fault().or_else(|| stream.sponsor_link_fault());
            shape.map(|fault| fault.to_string()).or_else(|| {
                let fault = stream.tree.order_fault()?;
                Some(format!("stream {}: {fault}", stream.id))
            })
        })
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn u(n: u128) -> Uuid {
        Uuid::from_u128(n)
    }

    fn every_kind() -> Vec<(serde_json::Value, StreamStep)> {
        vec![
            (
                json!({"kind": "open_streams", "first_stream_id": u32::MAX, "count": u32::MAX, "owner_id": u(1), "created_at": i64::MIN}),
                StreamStep::OpenStreams {
                    first_stream_id: u32::MAX,
                    count: u32::MAX,
                    owner_id: u(1),
                    created_at: i64::MIN,
                },
            ),
            (
                json!({"kind": "join", "user_id": u(2), "stream_id": u32::MAX, "sponsor_id": null, "enrolled_at": i64::MAX}),
                StreamStep::Join {
                    user_id: u(2),
                    stream_id: u32::MAX,
                    sponsor_id: None,
                    enrolled_at: i64::MAX,
                },
            ),
            (
                json!({"kind": "leave", "user_id": u(2)}),
                StreamStep::Leave { user_id: u(2) },
            ),
            (
                json!({"kind": "set_sponsor", "user_ids": [u(2)], "sponsor_id": u(1)}),
                StreamStep::SetSponsor {
                    user_ids: vec![u(2)],
                    sponsor_id: Some(u(1)),
                },
            ),
            (
                json!({"kind": "set_owner", "stream_ids": [u32::MAX], "owner_id": null}),
                StreamStep::SetOwner {
                    stream_ids: vec![u32::MAX],
                    owner_id: None,
                },
            ),
            (
                json!({"kind": "freeze", "stream_ids": [1, u32::MAX]}),
                StreamStep::Freeze {
                    stream_ids: vec![1, u32::MAX],
                },
            ),
            (
                json!({"kind": "unfreeze", "stream_ids": [u32::MAX]}),
                StreamStep::Unfreeze {
                    stream_ids: vec![u32::MAX],
                },
            ),
            (
                json!({"kind": "close_streams", "stream_ids": [u32::MAX]}),
                StreamStep::CloseStreams {
                    stream_ids: vec![u32::MAX],
                },
            ),
        ]
    }

    #[test]
    fn every_kind_reads_and_writes_its_wire_shape() {
        for (wire, step) in every_kind() {
            let read: StreamStep = serde_json::from_str(&wire.to_string()).unwrap();
            assert_eq!(read, step, "{wire}");
            assert_eq!(serde_json::to_value(&step).unwrap(), wire);
            assert_eq!(wire["kind"], step.kind().to_string());
        }
    }

    #[test]
    fn every_field_is_required_even_when_it_may_be_null() {
        for (wire, _) in every_kind() {
            let fields: Vec<String> = wire
                .as_object()
                .unwrap()
                .keys()
                .filter(|key| *key != "kind")
                .cloned()
                .collect();
            for field in fields {
                let mut short = wire.clone();
                short.as_object_mut().unwrap().remove(&field);

                let read = serde_json::from_str::<StreamStep>(&short.to_string());

                let text = read.expect_err(&short.to_string()).to_string();
                assert!(
                    text.contains(&format!("missing field `{field}`")),
                    "{short}: {text}"
                );
            }
        }
    }

    #[test]
    fn a_panic_leaves_the_phase_it_happened_in() {
        use super::fault::Fault;
        use super::fixtures::{join, leave, three_streams};
        use std::panic::{AssertUnwindSafe, catch_unwind};

        let steps = [join(50, 3, Some(2)), leave(50)];
        for (fault, phase) in [
            (Fault::PanicAtStep(1), Phase::Step(1, StreamStepKind::Leave)),
            (Fault::PanicInFinalChecks, Phase::FinalChecks),
            (Fault::PanicInRestore, Phase::Restore),
        ] {
            let mut engine = three_streams();
            assert_eq!(phase_in_progress(), None, "before {fault:?}");

            fault::arm(Some(fault));
            let outcome = catch_unwind(AssertUnwindSafe(|| engine.check_stream_change(&steps)));
            fault::arm(None);

            assert!(outcome.is_err(), "{fault:?} answered {outcome:?}");
            assert_eq!(phase_in_progress(), Some(phase), "{fault:?}");

            assert_eq!(three_streams().check_stream_change(&steps), Ok(()));
            assert_eq!(phase_in_progress(), None, "after {fault:?}");
        }
    }

    #[test]
    fn a_failed_restore_names_the_step_and_refusal_it_was_undoing() {
        use super::fault::Fault;
        use super::fixtures::{join, leave, three_streams};
        use super::refusal::StreamChangeError;

        let mut engine = three_streams();
        fault::arm(Some(Fault::FailRestore));
        let after_a_pass = engine.check_stream_change(&[join(50, 3, Some(2))]);
        let after_a_refusal = engine.apply_stream_change(&[leave(9)]);
        fault::arm(None);

        assert_eq!(
            after_a_pass,
            Err(StreamChangeError::RestoreFailed {
                failed_step: None,
                refusal: None,
                detail: "injected restore failure".into(),
            })
        );
        assert_eq!(
            after_a_refusal.unwrap_err().to_string(),
            format!(
                "the streamline fails validation after restoring from step 0 (leave): injected restore failure while undoing: step 0 (leave) refused: user {} holds no seat",
                u(9)
            )
        );
    }

    #[test]
    fn a_touched_stream_that_is_unsound_after_an_undo_is_reported() {
        use super::fixtures::{freeze, three_streams};
        use super::refusal::StreamChangeError;
        use crate::tree::node::NodeIndex;

        // Damage written by hand before the change set, so the undo puts it back.
        let mut no_bottom = three_streams();
        no_bottom.streams.get_mut(&3).unwrap().bottom = None;
        let mut wrong_sponsor = three_streams();
        let stream = wrong_sponsor.streams.get_mut(&1).unwrap();
        // The person in slot 2 names the top person, two seats up, as their sponsor.
        stream.tree.damage(|arena| {
            arena.nodes[2].sponsor = Some(NodeIndex(0));
            arena.nodes[0].sponsored.push(NodeIndex(2));
            arena.nodes[1].sponsored.clear();
        });

        for (mut engine, fault) in [(no_bottom, "stream 3"), (wrong_sponsor, "directly below")] {
            match engine.check_stream_change(&[freeze(&[1, 3])]) {
                Err(StreamChangeError::RestoreFailed { detail, .. }) => {
                    assert!(detail.contains(fault), "{detail}");
                }
                other => panic!("answered {other:?}"),
            }
        }
    }

    #[test]
    fn a_line_that_is_out_of_order_or_short_after_an_undo_is_reported() {
        use super::fixtures::{freeze, three_streams};
        use super::refusal::StreamChangeError;
        use crate::tree::arena::Arena;
        use crate::tree::node::NodeIndex;

        let swap_two_and_three = |arena: &mut Arena| {
            for (slot, above, below) in [
                (0, None, Some(2)),
                (2, Some(0), Some(1)),
                (1, Some(2), None),
            ] {
                let node = &mut arena.nodes[slot];
                node.parent = above.map(NodeIndex);
                node.sponsor = node.parent;
                node.children = below.into_iter().map(NodeIndex).collect();
                node.sponsored = node.children.clone();
            }
        };
        type Damage = Box<dyn Fn(&mut Arena)>;
        let rows: Vec<(&str, Damage, &str)> = vec![
            (
                "one link points at the wrong person",
                Box::new(|arena| arena.nodes[0].children = vec![NodeIndex(2)]),
                "children on node slot 0 names",
            ),
            (
                "two people have changed places",
                Box::new(swap_two_and_three),
                "bottom",
            ),
            (
                "a person is missing from the index",
                Box::new(|arena| {
                    arena.index.remove(&u(2));
                }),
                "index",
            ),
            (
                "a person is missing from the links",
                Box::new(|arena| {
                    arena.nodes[0].children = vec![NodeIndex(2)];
                    arena.nodes[0].sponsored = vec![NodeIndex(2)];
                    arena.nodes[2].parent = Some(NodeIndex(0));
                    arena.nodes[2].sponsor = Some(NodeIndex(0));
                }),
                "children on node slot 1 names",
            ),
            (
                "the links loop",
                Box::new(|arena| {
                    arena.nodes[2].children = vec![NodeIndex(0)];
                    arena.nodes[2].sponsored = vec![NodeIndex(0)];
                    arena.nodes[0].parent = Some(NodeIndex(2));
                    arena.nodes[0].sponsor = Some(NodeIndex(2));
                }),
                "depth",
            ),
            (
                "a link points at no slot",
                Box::new(|arena| arena.nodes[2].children = vec![NodeIndex(99)]),
                "children on node slot 2 names",
            ),
            (
                "the free list names a seated person",
                Box::new(|arena| arena.free_list.push(NodeIndex(1))),
                "free",
            ),
        ];
        for (name, damage, fault) in rows {
            let mut engine = three_streams();
            engine.streams.get_mut(&1).unwrap().tree.damage(|arena| {
                let people: Vec<_> = arena.nodes.iter().map(|node| node.user_id).collect();
                assert_eq!(people, [u(1), u(2), u(3)]);
                damage(arena);
            });

            match engine.check_stream_change(&[freeze(&[1])]) {
                Err(StreamChangeError::RestoreFailed { detail, .. }) => {
                    assert!(
                        detail.contains("stream 1") && detail.contains(fault),
                        "{name}: {detail}"
                    );
                }
                other => panic!("{name}: answered {other:?}"),
            }
        }
    }

    #[test]
    fn a_line_with_two_people_swapped_or_one_gone_after_an_undo_is_reported() {
        use super::fixtures::{freeze, join, three_streams};
        use super::refusal::StreamChangeError;
        use crate::tree::arena::Arena;
        use crate::tree::node::NodeIndex;

        fn link(arena: &mut Arena, slots: &[usize]) {
            for (place, &slot) in slots.iter().enumerate() {
                let above = place.checked_sub(1).map(|p| NodeIndex(slots[p]));
                let below: Vec<_> = slots
                    .get(place + 1)
                    .copied()
                    .map(NodeIndex)
                    .into_iter()
                    .collect();
                let node = &mut arena.nodes[slot];
                (node.parent, node.sponsor) = (above, above);
                (node.children, node.sponsored) = (below.clone(), below);
            }
        }
        type Damage = fn(&mut Arena);
        let rows: [(&str, Damage); 2] = [
            ("two people in the middle have changed places", |arena| {
                link(arena, &[0, 2, 1, 3]);
            }),
            ("a person in the middle is gone", |arena| {
                link(arena, &[0, 2, 3]);
                arena.index.remove(&u(2));
                arena.tombstone(NodeIndex(1));
            }),
        ];
        for (name, damage) in rows {
            let mut engine = three_streams();
            engine.apply_stream_change(&[join(4, 1, Some(3))]).unwrap();
            assert_eq!(engine.check_stream_change(&[freeze(&[1])]), Ok(()));
            engine.streams.get_mut(&1).unwrap().tree.damage(|arena| {
                let people: Vec<_> = arena.nodes.iter().map(|node| node.user_id).collect();
                assert_eq!(people, [u(1), u(2), u(3), u(4)]);
                damage(arena);
            });

            match engine.check_stream_change(&[freeze(&[1])]) {
                Err(StreamChangeError::RestoreFailed { detail, .. }) => {
                    assert!(
                        detail.contains("stream 1") && detail.contains("order digest"),
                        "{name}: {detail}"
                    );
                }
                other => panic!("{name}: answered {other:?}"),
            }
        }
    }
}
