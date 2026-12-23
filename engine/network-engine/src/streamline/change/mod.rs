//! Ordered streamline changes applied whole or not at all.

mod checks;
#[cfg(test)]
mod fixtures;
mod journal;
pub mod refusal;
mod steps;

use super::engine::StreamlineEngine;
use journal::StreamJournal;
use refusal::StreamChangeError;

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
    if engine.config.is_some() {
        return Err(StreamChangeError::HoldsSettings);
    }
    let mut j = StreamJournal::start(engine);
    let mut outcome = Ok(());
    for (index, step) in steps.iter().enumerate() {
        if let Err(reason) = steps::run_step(engine, &mut j, step) {
            outcome = Err(StreamChangeError::StepRefused {
                index,
                kind: step.kind(),
                reason,
            });
            break;
        }
    }
    let outcome = outcome.and_then(|()| {
        checks::final_checks(engine, &j).map_err(StreamChangeError::FinalStateRefused)
    });
    if outcome.is_err() || effect == Effect::Check {
        j.restore(engine);
    }
    outcome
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
}
