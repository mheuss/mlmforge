//! Answers about a whole streamline, or about some of its people.

use std::collections::HashSet;

use serde::Serialize;
use uuid::Uuid;

use super::engine::{StreamlineEngine, recruits_by_sponsor};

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
                people: stream.tree.seats().collect(),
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

#[cfg(test)]
mod tests {
    use super::super::change::fixtures::{
        built, freeze, join, leave, open, set_owner, set_sponsor, u,
    };
    use super::super::engine::StreamlineEngine;
    use serde_json::json;

    /// 1, 2, 3 and 4 in stream 1. 1 and 5 in stream 2, frozen. 3 and 4 are recruits of 2.
    fn two_streams() -> StreamlineEngine {
        built(&[
            open(1, 1, 1),
            join(2, 1, Some(1)),
            join(3, 1, Some(2)),
            join(4, 1, Some(2)),
            open(2, 1, 1),
            join(5, 2, Some(1)),
            freeze(&[2]),
        ])
    }

    #[test]
    fn view_describes_the_people_asked_for_in_order_and_leaves_out_the_rest() {
        let view = two_streams().view(&[u(3), u(1), u(3), u(9)], true);

        assert_eq!(
            serde_json::to_value(&view).unwrap(),
            json!({
                "next_stream_id": 3,
                "member_count": 5,
                "people": [
                    {"user_id": u(3), "sponsor_id": u(2), "recruits": [], "streams": [
                        {"id": 1, "owned": false, "frozen": false, "created_at": 11, "member_count": 4}
                    ]},
                    {"user_id": u(1), "sponsor_id": null, "recruits": [u(2), u(5)], "streams": [
                        {"id": 1, "owned": true, "frozen": false, "created_at": 11, "member_count": 4},
                        {"id": 2, "owned": true, "frozen": true, "created_at": 12, "member_count": 2}
                    ]}
                ]
            })
        );
    }

    #[test]
    fn a_snapshot_never_holds_the_recruit_index() {
        let engine = two_streams();
        assert_eq!(engine.recruits.len(), 2);

        let json = serde_json::to_value(&engine).unwrap();
        let mut found: Vec<&str> = json
            .as_object()
            .unwrap()
            .keys()
            .map(String::as_str)
            .collect();
        found.sort_unstable();

        assert_eq!(
            found,
            [
                "next_stream_id",
                "stream_owners",
                "streams",
                "true_sponsors",
                "user_streams",
            ]
        );
    }

    #[test]
    fn view_says_a_stream_is_frozen_to_someone_who_does_not_own_it() {
        let view = two_streams().view(&[u(5)], false);

        let seat = &view.people[0].streams[0];
        assert_eq!((seat.id, seat.owned, seat.frozen), (2, false, true));
    }

    #[test]
    fn view_answers_null_recruits_when_not_asked() {
        let view = two_streams().view(&[u(2)], false);

        assert_eq!(
            serde_json::to_value(&view).unwrap()["people"][0]["recruits"],
            json!(null)
        );
    }

    #[test]
    fn view_lists_recruits_in_id_order() {
        assert_eq!(
            two_streams().view(&[u(2)], true).people[0].recruits,
            Some(vec![u(3), u(4)])
        );
    }

    #[test]
    fn state_lists_every_stream_top_down_and_every_true_sponsor() {
        let expected = json!({
            "next_stream_id": 3,
            "streams": [
                {"id": 1, "owner_id": u(1), "frozen": false, "created_at": 11, "people": [
                    {"user_id": u(1), "enrolled_at": 11},
                    {"user_id": u(2), "enrolled_at": 102},
                    {"user_id": u(3), "enrolled_at": 103},
                    {"user_id": u(4), "enrolled_at": 104}
                ]},
                {"id": 2, "owner_id": u(1), "frozen": true, "created_at": 12, "people": [
                    {"user_id": u(1), "enrolled_at": 12},
                    {"user_id": u(5), "enrolled_at": 105}
                ]}
            ],
            "sponsors": [
                {"user_id": u(2), "sponsor_id": u(1)},
                {"user_id": u(3), "sponsor_id": u(2)},
                {"user_id": u(4), "sponsor_id": u(2)},
                {"user_id": u(5), "sponsor_id": u(1)}
            ]
        });
        assert_eq!(
            serde_json::to_value(two_streams().state()).unwrap(),
            expected
        );
    }

    #[test]
    fn state_answers_a_null_owner_for_an_ownerless_stream() {
        let engine = built(&[
            open(1, 1, 1),
            join(2, 1, Some(1)),
            set_sponsor(&[2], None),
            leave(1),
            set_owner(&[1], None),
        ]);

        let state = serde_json::to_value(engine.state()).unwrap();

        assert_eq!(state["streams"][0]["owner_id"], json!(null), "{state}");
    }
}
