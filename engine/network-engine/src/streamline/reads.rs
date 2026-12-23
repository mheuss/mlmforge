//! Answers about a whole streamline, or about some of its people.

use std::collections::HashSet;

use serde::Serialize;
use uuid::Uuid;

use super::engine::{Stream, StreamlineEngine, recruits_by_sponsor};

/// What a `view` answers.
#[derive(Debug, Clone, PartialEq, Serialize)]
pub struct StreamlineView {
    pub next_stream_id: u32,
    pub member_count: usize,
    pub people: Vec<PersonView>,
}

/// One person in a `view`.
#[derive(Debug, Clone, PartialEq, Serialize)]
pub struct PersonView {
    pub user_id: Uuid,
    pub sponsor_id: Option<Uuid>,
    /// None when the caller did not ask for recruits.
    pub recruits: Option<Vec<Uuid>>,
    pub streams: Vec<SeatView>,
}

/// One stream a person sits in.
#[derive(Debug, Clone, PartialEq, Serialize)]
pub struct SeatView {
    pub id: u32,
    pub owned: bool,
    pub frozen: bool,
    pub created_at: i64,
    pub member_count: usize,
}

/// A whole streamline.
#[derive(Debug, Clone, PartialEq, Serialize)]
pub struct StreamlineState {
    pub next_stream_id: u32,
    pub streams: Vec<StreamState>,
    pub sponsors: Vec<SponsorRecord>,
}

/// One stream, with its people from the top down.
#[derive(Debug, Clone, PartialEq, Serialize)]
pub struct StreamState {
    pub id: u32,
    pub owner_id: Option<Uuid>,
    pub frozen: bool,
    pub created_at: i64,
    pub people: Vec<SeatState>,
}

/// One person's seat in a stream.
#[derive(Debug, Clone, PartialEq, Serialize)]
pub struct SeatState {
    pub user_id: Uuid,
    pub enrolled_at: i64,
}

/// One person's true sponsor.
#[derive(Debug, Clone, PartialEq, Serialize)]
pub struct SponsorRecord {
    pub user_id: Uuid,
    pub sponsor_id: Uuid,
}

impl StreamlineEngine {
    /// Describes each of `user_ids` who is in the structure, once each, in the order asked.
    pub fn view(&self, user_ids: &[Uuid], include_recruits: bool) -> StreamlineView {
        let scanned;
        let recruits = if include_recruits && self.config.is_some() {
            scanned = recruits_by_sponsor(&self.true_sponsors);
            &scanned
        } else {
            &self.recruits
        };
        let mut asked = HashSet::new();
        let mut people = Vec::new();
        for &user_id in user_ids {
            let Some(seats) = self.user_streams.get(&user_id) else {
                continue;
            };
            if !asked.insert(user_id) {
                continue;
            }
            people.push(PersonView {
                user_id,
                sponsor_id: self.true_sponsor(user_id),
                recruits: include_recruits.then(|| {
                    recruits
                        .get(&user_id)
                        .into_iter()
                        .flatten()
                        .copied()
                        .collect()
                }),
                streams: seats
                    .iter()
                    .filter_map(|id| self.streams.get(id))
                    .map(|stream| SeatView {
                        id: stream.id,
                        owned: stream.owner_id == user_id,
                        frozen: stream.frozen,
                        created_at: stream.created_at,
                        member_count: stream.member_count(),
                    })
                    .collect(),
            });
        }
        StreamlineView {
            next_stream_id: self.next_stream_id,
            member_count: self.user_streams.len(),
            people,
        }
    }

    /// Describes the whole structure, with streams and sponsors in ID order.
    pub fn state(&self) -> StreamlineState {
        let mut streams: Vec<StreamState> = self
            .streams
            .values()
            .map(|stream| StreamState {
                id: stream.id,
                owner_id: (!stream.owner_id.is_nil()).then_some(stream.owner_id),
                frozen: stream.frozen,
                created_at: stream.created_at,
                people: line(stream),
            })
            .collect();
        streams.sort_unstable_by_key(|stream| stream.id);
        let mut sponsors: Vec<SponsorRecord> = self
            .true_sponsors
            .iter()
            .map(|(&user_id, &sponsor_id)| SponsorRecord {
                user_id,
                sponsor_id,
            })
            .collect();
        sponsors.sort_unstable_by_key(|record| record.user_id);
        StreamlineState {
            next_stream_id: self.next_stream_id,
            streams,
            sponsors,
        }
    }
}

/// A stream's people from the top down.
fn line(stream: &Stream) -> Vec<SeatState> {
    let arena = stream.tree.arena();
    std::iter::successors(arena.root, |slot| {
        arena.nodes[slot.0].children.first().copied()
    })
    .map(|slot| {
        let node = &arena.nodes[slot.0];
        SeatState {
            user_id: node.user_id,
            enrolled_at: node.enrolled_at,
        }
    })
    .collect()
}

#[cfg(test)]
mod tests {
    use super::super::engine::{StreamlineConfig, StreamlineEngine};
    use crate::config::streamline::{FreezeOnDemotion, StreamAssignmentMode};
    use serde_json::json;
    use uuid::Uuid;

    fn u(n: u128) -> Uuid {
        Uuid::from_u128(n)
    }

    /// 1, 2, 3 and 4 in stream 1. 1 and 5 in stream 2, frozen. 3 and 4 are recruits of 2.
    fn with_settings() -> StreamlineEngine {
        let config = StreamlineConfig {
            assignment_mode: StreamAssignmentMode::SponsorStream,
            enrollment_stream_choice: true,
            freeze_on_demotion: FreezeOnDemotion::FreezeOwner,
        };
        let mut engine = StreamlineEngine::new(config, 1000);
        engine.add_member(u(1), u(99), 1001, None).unwrap();
        engine.add_member(u(2), u(1), 1002, None).unwrap();
        engine.add_member(u(3), u(2), 1003, None).unwrap();
        engine.add_member(u(4), u(2), 1004, None).unwrap();
        engine.expand_streams(u(1), 2, 1005).unwrap();
        engine.add_member(u(5), u(1), 1006, Some(2)).unwrap();
        engine.update_stream_allowance(u(1), 1, 1007).unwrap();
        engine
    }

    /// The same structure, read back with its settings removed.
    fn without_settings() -> StreamlineEngine {
        let mut json = serde_json::to_value(with_settings()).unwrap();
        json.as_object_mut().unwrap().remove("config").unwrap();
        serde_json::from_value(json).unwrap()
    }

    #[test]
    fn view_describes_the_people_asked_for_in_order_and_leaves_out_the_rest() {
        for (kind, engine) in [
            ("with settings", with_settings()),
            ("without settings", without_settings()),
        ] {
            let view = engine.view(&[u(3), u(1), u(3), u(9)], true);

            assert_eq!(
                serde_json::to_value(&view).unwrap(),
                json!({
                    "next_stream_id": 3,
                    "member_count": 5,
                    "people": [
                        {"user_id": u(3), "sponsor_id": u(2), "recruits": [], "streams": [
                            {"id": 1, "owned": false, "frozen": false, "created_at": 1000, "member_count": 4}
                        ]},
                        {"user_id": u(1), "sponsor_id": null, "recruits": [u(2), u(5)], "streams": [
                            {"id": 1, "owned": true, "frozen": false, "created_at": 1000, "member_count": 4},
                            {"id": 2, "owned": true, "frozen": true, "created_at": 1005, "member_count": 2}
                        ]}
                    ]
                }),
                "{kind}"
            );
        }
    }

    #[test]
    fn a_snapshot_never_holds_the_recruit_index() {
        let stored = [
            "next_stream_id",
            "stream_owners",
            "streams",
            "true_sponsors",
            "user_streams",
        ];
        let bare = without_settings();
        let full = with_settings();
        assert_eq!(bare.recruits.len(), 2);
        assert!(full.recruits.is_empty(), "{:?}", full.recruits);

        for (engine, extra) in [(bare, None), (full, Some("config"))] {
            let json = serde_json::to_value(&engine).unwrap();
            let mut found: Vec<&str> = json
                .as_object()
                .unwrap()
                .keys()
                .map(String::as_str)
                .collect();
            found.sort_unstable();
            let mut expected: Vec<&str> = stored.into_iter().chain(extra).collect();
            expected.sort_unstable();

            assert_eq!(found, expected);
        }
    }

    #[test]
    fn view_says_a_stream_is_frozen_to_someone_who_does_not_own_it() {
        let view = without_settings().view(&[u(5)], false);

        let seat = &view.people[0].streams[0];
        assert_eq!((seat.id, seat.owned, seat.frozen), (2, false, true));
    }

    #[test]
    fn view_answers_null_recruits_when_not_asked() {
        let view = without_settings().view(&[u(2)], false);

        assert_eq!(
            serde_json::to_value(&view).unwrap()["people"][0]["recruits"],
            json!(null)
        );
    }

    #[test]
    fn view_lists_recruits_in_id_order() {
        for engine in [with_settings(), without_settings()] {
            assert_eq!(
                engine.view(&[u(2)], true).people[0].recruits,
                Some(vec![u(3), u(4)])
            );
        }
    }

    #[test]
    fn state_lists_every_stream_top_down_and_every_true_sponsor() {
        let expected = json!({
            "next_stream_id": 3,
            "streams": [
                {"id": 1, "owner_id": u(1), "frozen": false, "created_at": 1000, "people": [
                    {"user_id": u(1), "enrolled_at": 1001},
                    {"user_id": u(2), "enrolled_at": 1002},
                    {"user_id": u(3), "enrolled_at": 1003},
                    {"user_id": u(4), "enrolled_at": 1004}
                ]},
                {"id": 2, "owner_id": u(1), "frozen": true, "created_at": 1005, "people": [
                    {"user_id": u(1), "enrolled_at": 1005},
                    {"user_id": u(5), "enrolled_at": 1006}
                ]}
            ],
            "sponsors": [
                {"user_id": u(2), "sponsor_id": u(1)},
                {"user_id": u(3), "sponsor_id": u(2)},
                {"user_id": u(4), "sponsor_id": u(2)},
                {"user_id": u(5), "sponsor_id": u(1)}
            ]
        });
        for engine in [with_settings(), without_settings()] {
            assert_eq!(serde_json::to_value(engine.state()).unwrap(), expected);
        }
    }

    #[test]
    fn state_answers_a_null_owner_for_an_ownerless_stream() {
        let mut engine = with_settings();
        engine.remove_member(u(1), 1008).unwrap();

        let state = serde_json::to_value(engine.state()).unwrap();

        assert_eq!(state["streams"][0]["owner_id"], json!(null), "{state}");
    }
}
