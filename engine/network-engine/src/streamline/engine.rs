//! Streamline engine — manages all streams for one streamline structure.

use crate::snapshot::SnapshotConsistencyError;
use std::collections::{BTreeSet, HashMap, HashSet};

use serde::{Deserialize, Serialize};
use uuid::Uuid;

use super::line::Line;
use super::types::{MemberInfo, StreamPosition, StreamSummary};

/// A single stream in the streamline structure.
#[derive(Debug, Serialize, Deserialize)]
pub struct Stream {
    /// Stream ID (1-based, sequential).
    pub id: u32,
    /// The people in this stream.
    pub tree: Line,
    /// The user who owns this stream (earned via rank).
    pub owner_id: Uuid,
    /// Whether the owner is withheld from earning and recruiting in this stream.
    pub frozen: bool,
    /// When this stream was created.
    pub created_at: i64,
    /// The user at the bottom of the chain (for O(1) append).
    /// None when the stream is empty.
    pub(super) bottom: Option<Uuid>,
}

impl Stream {
    /// How many people sit in this stream.
    pub(super) fn member_count(&self) -> usize {
        self.tree.member_count()
    }

    /// The person at the top of the line.
    pub(super) fn top(&self) -> Option<Uuid> {
        self.tree.seats().next().map(|seat| seat.user_id)
    }

    /// The first way this stream's tree or bottom breaks the shape of a line.
    pub(super) fn shape_fault(&self) -> Option<SnapshotConsistencyError> {
        let tree = match self.tree.checked() {
            Ok(tree) => tree,
            Err(source) => {
                return Some(SnapshotConsistencyError::Stream {
                    stream_id: self.id,
                    source: Box::new(source),
                });
            }
        };
        let arena = tree.arena();
        let child_count = |slot: usize| arena.nodes[slot].children.len();
        let branched = arena
            .index
            .iter()
            .map(|(&user, slot)| (user, child_count(slot.0)))
            .filter(|&(_, count)| count > 1)
            .min_by_key(|&(user, _)| user);
        if let Some((user_id, child_count)) = branched {
            return Some(SnapshotConsistencyError::StreamBranched {
                stream_id: self.id,
                user_id,
                child_count,
            });
        }
        let Some(user_id) = self.bottom else {
            let node_count = self.member_count();
            return (node_count > 0).then_some(SnapshotConsistencyError::StreamBottomMissing {
                stream_id: self.id,
                node_count,
            });
        };
        let Some(slot) = arena.index.get(&user_id) else {
            return Some(SnapshotConsistencyError::StreamBottomNotInTree {
                stream_id: self.id,
                user_id,
            });
        };
        let child_count = child_count(slot.0);
        (child_count > 0).then_some(SnapshotConsistencyError::StreamBottomNotLast {
            stream_id: self.id,
            user_id,
            child_count,
        })
    }

    /// The first person whose sponsor inside the stream is not the person directly above them.
    pub(super) fn sponsor_link_fault(&self) -> Option<SnapshotConsistencyError> {
        let tree = self.tree.numbered();
        let nodes = &tree.arena().nodes;
        let node = nodes.iter().find(|node| node.sponsor != node.parent)?;
        Some(SnapshotConsistencyError::SponsorNotDirectlyAbove {
            stream_id: self.id,
            user_id: node.user_id,
            above: node.parent.map(|slot| nodes[slot.0].user_id),
            sponsor: node.sponsor.map(|slot| nodes[slot.0].user_id),
        })
    }
}

/// Manages all streams for a single streamline structure.
///
/// Tracks stream membership, ownership, and lifecycle.
/// Does NOT implement TreeNavigator because streamline's
/// one-user-to-many-positions model violates the single-position
/// assumption.
#[derive(Debug, Serialize, Deserialize)]
#[serde(from = "StoredStreamline")]
pub struct StreamlineEngine {
    /// All streams keyed by stream ID.
    pub(super) streams: HashMap<u32, Stream>,

    /// Maps each user to all streams they have a position on.
    pub(super) user_streams: HashMap<Uuid, Vec<u32>>,

    /// Maps each user to the streams they own.
    pub(super) stream_owners: HashMap<Uuid, Vec<u32>>,

    /// Each person's true sponsor, for people who have one.
    pub(super) true_sponsors: HashMap<Uuid, Uuid>,

    /// Next stream ID to allocate.
    pub(super) next_stream_id: u32,

    /// Each sponsor's recruits, derived from `true_sponsors`.
    #[serde(skip_serializing)]
    pub(super) recruits: HashMap<Uuid, BTreeSet<Uuid>>,
}

/// A streamline's fields as a snapshot stores them.
#[derive(Deserialize)]
#[serde(expecting = "struct StreamlineEngine")]
struct StoredStreamline {
    streams: HashMap<u32, Stream>,
    user_streams: HashMap<Uuid, Vec<u32>>,
    stream_owners: HashMap<Uuid, Vec<u32>>,
    true_sponsors: HashMap<Uuid, Uuid>,
    next_stream_id: u32,
    #[serde(default, rename = "config", deserialize_with = "refuse_config")]
    _config: (),
}

impl From<StoredStreamline> for StreamlineEngine {
    fn from(stored: StoredStreamline) -> Self {
        let recruits = recruits_by_sponsor(&stored.true_sponsors);
        Self {
            streams: stored.streams,
            user_streams: stored.user_streams,
            stream_owners: stored.stream_owners,
            true_sponsors: stored.true_sponsors,
            next_stream_id: stored.next_stream_id,
            recruits,
        }
    }
}

/// Groups the true-sponsor record by sponsor.
pub(super) fn recruits_by_sponsor(
    true_sponsors: &HashMap<Uuid, Uuid>,
) -> HashMap<Uuid, BTreeSet<Uuid>> {
    let mut recruits: HashMap<Uuid, BTreeSet<Uuid>> = HashMap::new();
    for (&user, &sponsor) in true_sponsors {
        recruits.entry(sponsor).or_default().insert(user);
    }
    recruits
}

/// Refuses a snapshot that holds a `config` key, whatever its value.
fn refuse_config<'de, D: serde::Deserializer<'de>>(_: D) -> Result<(), D::Error> {
    Err(serde::de::Error::custom(
        "this streamline snapshot holds a config key; the engine takes no streamline settings",
    ))
}

impl StreamlineEngine {
    /// Prove a restored engine is internally consistent.
    pub fn validate_restored(&self) -> Result<(), SnapshotConsistencyError> {
        let mut nested: Option<(u32, SnapshotConsistencyError)> = None;
        for (key, stream) in &self.streams {
            // A mismatch between the map key and the stream's own id makes a
            // lookup by the other value silently miss.
            let found = if *key != stream.id {
                Some(SnapshotConsistencyError::StreamIdMismatch {
                    key: *key,
                    stream_id: stream.id,
                })
            } else {
                stream.shape_fault()
            };
            if let Some(err) = found {
                if nested.as_ref().is_none_or(|(held, _)| key < held) {
                    nested = Some((*key, err));
                }
            }
        }
        if let Some((_, err)) = nested {
            return Err(err);
        }

        if self.streams.contains_key(&0) {
            return Err(SnapshotConsistencyError::StreamIdBelowFirst { stream_id: 0 });
        }

        // Runs after the walk above, which is what establishes that a map key
        // is the stream's own id. create_stream inserts on the cursor with no
        // occupancy check, so a cursor at or below a live key replaces that
        // stream and drops every member in its tree.
        if let Some(highest) = self.streams.keys().copied().max() {
            if self.next_stream_id <= highest {
                return Err(SnapshotConsistencyError::StreamIdCursorNotPastEnd {
                    next_stream_id: self.next_stream_id,
                    highest_stream_id: highest,
                });
            }
        }
        if self.next_stream_id == 0 {
            return Err(SnapshotConsistencyError::StreamIdCursorBelowFirst {
                next_stream_id: self.next_stream_id,
            });
        }
        // Past every live key is not enough. A cursor at u32::MAX leaves no id to allocate.
        if self.next_stream_id == u32::MAX {
            return Err(SnapshotConsistencyError::StreamIdCursorExhausted {
                next_stream_id: self.next_stream_id,
            });
        }

        // The reverse of the user_streams walk below. Held on the (stream,
        // user) pair, not the stream alone, since user_ids() returns hash
        // order.
        //
        // The membership pairs are collected into a set first. A Vec::contains
        // per user costs the length of that user's stream list, which makes the
        // walk quadratic in the streams one user holds. Design NFR 4 is O(N+E).
        let mut indexed_pairs: HashSet<(Uuid, u32)> = HashSet::new();
        for (user_id, ids) in &self.user_streams {
            for id in ids {
                indexed_pairs.insert((*user_id, *id));
            }
        }
        let mut unindexed: Option<(u32, Uuid, SnapshotConsistencyError)> = None;
        for stream in self.streams.values() {
            for user_id in stream.tree.user_ids() {
                let indexed = indexed_pairs.contains(&(user_id, stream.id));
                if !indexed
                    && unindexed.as_ref().is_none_or(|(held_id, held_user, _)| {
                        (stream.id, user_id) < (*held_id, *held_user)
                    })
                {
                    unindexed = Some((
                        stream.id,
                        user_id,
                        SnapshotConsistencyError::TreeUserNotIndexed {
                            stream_id: stream.id,
                            user_id,
                        },
                    ));
                }
            }
        }
        if let Some((_, _, err)) = unindexed {
            return Err(err);
        }

        let mut fault: Option<(Uuid, SnapshotConsistencyError)> = None;
        for (user_id, stream_ids) in &self.user_streams {
            // An entry listing no streams is itself a contradiction:
            // membership means at least one. It also slips past the walk
            // below, whose find_map over an empty slice yields nothing.
            let found = if stream_ids.is_empty() {
                Some(SnapshotConsistencyError::UserStreamsEntryEmpty { user_id: *user_id })
            } else {
                stream_ids
                    .iter()
                    .find_map(|stream_id| match self.streams.get(stream_id) {
                        None => Some(SnapshotConsistencyError::StreamAbsent {
                            user_id: *user_id,
                            stream_id: *stream_id,
                        }),
                        Some(stream) if !stream.tree.contains(*user_id) => {
                            Some(SnapshotConsistencyError::UserNotInStreamTree {
                                user_id: *user_id,
                                stream_id: *stream_id,
                            })
                        }
                        Some(_) => None,
                    })
            };
            if let Some(err) = found {
                if fault.as_ref().is_none_or(|(held, _)| user_id < held) {
                    fault = Some((*user_id, err));
                }
            }
        }
        if let Some((_, err)) = fault {
            return Err(err);
        }

        let mut owner_fault: Option<(Uuid, SnapshotConsistencyError)> = None;
        for (user_id, stream_ids) in &self.stream_owners {
            // The walk below passes both. The nil id matches a nil-owner stream.
            // An empty list yields nothing.
            let found = if user_id.is_nil() {
                Some(SnapshotConsistencyError::StreamOwnersKeyNil)
            } else if stream_ids.is_empty() {
                Some(SnapshotConsistencyError::StreamOwnersEntryEmpty { user_id: *user_id })
            } else {
                stream_ids.iter().find_map(|stream_id| {
                    // A distinct variant, so the message names the map that
                    // actually observed the absence.
                    match self.streams.get(stream_id) {
                        None => Some(SnapshotConsistencyError::OwnerStreamAbsent {
                            user_id: *user_id,
                            stream_id: *stream_id,
                        }),
                        Some(stream) if stream.owner_id != *user_id => {
                            Some(SnapshotConsistencyError::StreamOwnerMismatch {
                                user_id: *user_id,
                                stream_id: *stream_id,
                                owner_id: stream.owner_id,
                            })
                        }
                        Some(_) => None,
                    }
                })
            };
            if let Some(err) = found {
                if owner_fault.as_ref().is_none_or(|(held, _)| user_id < held) {
                    owner_fault = Some((*user_id, err));
                }
            }
        }
        if let Some((_, err)) = owner_fault {
            return Err(err);
        }

        let owned_pairs: HashSet<(Uuid, u32)> = self
            .stream_owners
            .iter()
            .flat_map(|(owner, ids)| ids.iter().map(move |id| (*owner, *id)))
            .collect();
        let unindexed_owner = self
            .streams
            .values()
            .filter(|stream| {
                !stream.owner_id.is_nil() && !owned_pairs.contains(&(stream.owner_id, stream.id))
            })
            .min_by_key(|stream| stream.id);
        if let Some(stream) = unindexed_owner {
            return Err(SnapshotConsistencyError::StreamOwnerNotIndexed {
                stream_id: stream.id,
                owner_id: stream.owner_id,
            });
        }

        let misplaced = self
            .streams
            .values()
            .filter_map(|stream| stream.sponsor_link_fault().map(|err| (stream.id, err)))
            .min_by_key(|(stream_id, _)| *stream_id);
        if let Some((_, err)) = misplaced {
            return Err(err);
        }

        let unseated = self
            .streams
            .values()
            .filter(|stream| !stream.owner_id.is_nil() && stream.top() != Some(stream.owner_id))
            .map(|stream| (stream.id, stream.owner_id, stream.top()))
            .min_by_key(|(stream_id, _, _)| *stream_id);
        if let Some((stream_id, owner_id, root)) = unseated {
            return Err(SnapshotConsistencyError::StreamOwnerNotRoot {
                stream_id,
                owner_id,
                root,
            });
        }

        if let Some(stream_id) = self
            .streams
            .values()
            .filter(|stream| stream.owner_id.is_nil() && stream.tree.user_ids().is_empty())
            .map(|stream| stream.id)
            .min()
        {
            return Err(SnapshotConsistencyError::EmptyOwnerlessStream {
                stream_id,
                stream_count: self.streams.len(),
                member_count: self.user_streams.len(),
            });
        }

        let mut below_top: HashMap<Uuid, Vec<u32>> = HashMap::new();
        for stream in self.streams.values() {
            for user_id in stream.tree.user_ids() {
                if stream.tree.get_parent(user_id).ok().flatten().is_some() {
                    below_top.entry(user_id).or_default().push(stream.id);
                }
            }
        }
        let doubled = below_top
            .iter()
            .filter(|(_, ids)| ids.len() > 1)
            .min_by_key(|(user_id, _)| **user_id)
            .map(|(user_id, ids)| (*user_id, ids.clone()));
        if let Some((user_id, mut ids)) = doubled {
            ids.sort_unstable();
            return Err(SnapshotConsistencyError::MemberBelowTopInTwoStreams {
                user_id,
                stream_id: ids[0],
                other_stream_id: ids[1],
            });
        }

        if let Some(&user_id) = self
            .true_sponsors
            .keys()
            .filter(|user| !self.user_streams.contains_key(*user))
            .min()
        {
            return Err(SnapshotConsistencyError::TrueSponsorUserNotMember { user_id });
        }
        if let Some((&user_id, &sponsor_id)) = self
            .true_sponsors
            .iter()
            .filter(|(_, sponsor)| !self.user_streams.contains_key(*sponsor))
            .min_by_key(|(user, _)| **user)
        {
            return Err(SnapshotConsistencyError::TrueSponsorNotMember {
                user_id,
                sponsor_id,
            });
        }
        if let Some(&user_id) = self
            .true_sponsors
            .iter()
            .filter(|(user, sponsor)| user == sponsor)
            .map(|(user, _)| user)
            .min()
        {
            return Err(SnapshotConsistencyError::TrueSponsorIsSelf { user_id });
        }
        if let Some(user_id) = self.lowest_on_a_true_sponsor_cycle() {
            return Err(SnapshotConsistencyError::TrueSponsorCycle { user_id });
        }

        let not_strictly_ascending = |ids: &Vec<u32>| ids.windows(2).any(|pair| pair[0] >= pair[1]);
        if let Some(user_id) = self
            .user_streams
            .iter()
            .filter(|(_, ids)| not_strictly_ascending(ids))
            .map(|(user, _)| *user)
            .min()
        {
            return Err(SnapshotConsistencyError::UserStreamsNotAscending {
                user_id,
                stream_ids: self.user_streams[&user_id].clone(),
            });
        }
        if let Some(user_id) = self
            .stream_owners
            .iter()
            .filter(|(_, ids)| not_strictly_ascending(ids))
            .map(|(user, _)| *user)
            .min()
        {
            return Err(SnapshotConsistencyError::StreamOwnersNotAscending {
                user_id,
                stream_ids: self.stream_owners[&user_id].clone(),
            });
        }
        if let Some((user_id, stream_id, first_stream_id)) = below_top
            .iter()
            .filter_map(|(user, ids)| {
                let seat = *ids.first()?;
                let first = *self.user_streams[user].first()?;
                (first != seat).then_some((*user, seat, first))
            })
            .min_by_key(|(user, _, _)| *user)
        {
            return Err(SnapshotConsistencyError::BelowTopSeatNotFirst {
                user_id,
                stream_id,
                first_stream_id,
            });
        }
        if let Some(stream_id) = self
            .streams
            .values()
            .filter(|s| s.frozen && s.owner_id.is_nil())
            .map(|s| s.id)
            .min()
        {
            return Err(SnapshotConsistencyError::FrozenOwnerlessStream { stream_id });
        }

        Ok(())
    }

    /// Creates a structure with no streams.
    pub fn empty() -> Self {
        Self {
            streams: HashMap::new(),
            user_streams: HashMap::new(),
            stream_owners: HashMap::new(),
            true_sponsors: HashMap::new(),
            next_stream_id: 1,
            recruits: HashMap::new(),
        }
    }

    /// Sets or clears one person's true sponsor, and keeps the recruit index in step.
    pub(super) fn set_true_sponsor(&mut self, user_id: Uuid, sponsor_id: Option<Uuid>) {
        let prior = match sponsor_id {
            Some(sponsor) => self.true_sponsors.insert(user_id, sponsor),
            None => self.true_sponsors.remove(&user_id),
        };
        if let Some(prior) = prior {
            if let Some(held) = self.recruits.get_mut(&prior) {
                held.remove(&user_id);
                if held.is_empty() {
                    self.recruits.remove(&prior);
                }
            }
        }
        if let Some(sponsor) = sponsor_id {
            self.recruits.entry(sponsor).or_default().insert(user_id);
        }
    }

    /// Returns the number of streams.
    pub fn stream_count(&self) -> usize {
        self.streams.len()
    }

    /// Returns a reference to a stream by ID.
    pub fn get_stream(&self, stream_id: u32) -> Option<&Stream> {
        self.streams.get(&stream_id)
    }

    /// Returns every stream, frozen or not.
    pub fn all_streams(&self) -> impl Iterator<Item = &Stream> {
        self.streams.values()
    }

    /// Returns true if the user has a position in any stream.
    ///
    /// Answers from the membership index rather than by walking the trees.
    pub fn contains_member(&self, user_id: Uuid) -> bool {
        self.user_streams.contains_key(&user_id)
    }

    /// Returns every user with a position in any stream, frozen streams included.
    pub fn member_ids(&self) -> impl Iterator<Item = Uuid> + '_ {
        self.user_streams.keys().copied()
    }

    /// Returns the stream IDs a member has positions on.
    pub fn get_member_streams(&self, user_id: Uuid) -> Option<&Vec<u32>> {
        self.user_streams.get(&user_id)
    }

    /// Returns this member's true sponsor, if they have one.
    pub fn true_sponsor(&self, user_id: Uuid) -> Option<Uuid> {
        self.true_sponsors.get(&user_id).copied()
    }

    /// Returns every recorded true sponsor, keyed by the recruit.
    pub fn true_sponsors(&self) -> &HashMap<Uuid, Uuid> {
        &self.true_sponsors
    }

    /// Returns summaries of all streams, sorted by created_at, then id.
    pub fn list_streams(&self) -> Vec<StreamSummary> {
        let mut summaries: Vec<StreamSummary> = self
            .streams
            .values()
            .map(|s| StreamSummary {
                id: s.id,
                owner_id: s.owner_id,
                member_count: s.tree.user_ids().len(),
                frozen: s.frozen,
                created_at: s.created_at,
            })
            .collect();
        summaries.sort_by_key(|s| (s.created_at, s.id));
        summaries
    }

    /// Returns info about a member's positions across all streams.
    pub fn get_member_info(&self, user_id: Uuid) -> Option<MemberInfo> {
        let stream_ids = self.user_streams.get(&user_id)?;

        let mut positions = Vec::new();
        for &stream_id in stream_ids {
            if let Some(stream) = self.streams.get(&stream_id) {
                if let Ok(position) = stream.tree.position(user_id) {
                    positions.push(StreamPosition {
                        stream_id,
                        position,
                        frozen: stream.frozen,
                    });
                }
            }
        }

        Some(MemberInfo { streams: positions })
    }

    /// Creates a new stream with its owner seated as the top member.
    pub(crate) fn create_stream(&mut self, owner_id: Uuid, timestamp: i64) -> u32 {
        let id = self.next_stream_id;
        self.next_stream_id += 1;
        let mut tree = Line::new();
        tree.add_root(owner_id, timestamp)
            .expect("add_root on a fresh tree returned an error");
        let stream = Stream {
            id,
            tree,
            owner_id,
            frozen: false,
            created_at: timestamp,
            bottom: Some(owner_id),
        };
        self.streams.insert(id, stream);
        self.user_streams.entry(owner_id).or_default().push(id);
        self.stream_owners.entry(owner_id).or_default().push(id);
        id
    }

    /// Returns the lowest user on any cycle in `true_sponsors`.
    fn lowest_on_a_true_sponsor_cycle(&self) -> Option<Uuid> {
        // Absent: unvisited. false: on the walk in progress. true: finished.
        let mut visit: HashMap<Uuid, bool> = HashMap::new();
        let mut lowest: Option<Uuid> = None;
        for &start in self.true_sponsors.keys() {
            if visit.contains_key(&start) {
                continue;
            }
            let mut path = Vec::new();
            let mut current = Some(start);
            while let Some(user) = current {
                match visit.get(&user) {
                    Some(false) => {
                        let from = path.iter().position(|&p| p == user).expect("on the path");
                        let low = *path[from..].iter().min().expect("non-empty cycle");
                        lowest = Some(lowest.map_or(low, |held: Uuid| held.min(low)));
                        break;
                    }
                    Some(true) => break,
                    None => {
                        visit.insert(user, false);
                        path.push(user);
                        current = self.true_sponsors.get(&user).copied();
                    }
                }
            }
            for user in path {
                visit.insert(user, true);
            }
        }
        lowest
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::streamline::change::StreamStep;
    use crate::streamline::change::fixtures::{
        built, close, freeze, join, leave, open, set_owner, set_sponsor,
    };

    fn test_uuid(n: u128) -> Uuid {
        Uuid::from_u128(n)
    }

    /// Stream 1 holds only its owner, person 1.
    fn seeded_streamline() -> StreamlineEngine {
        built(&[open(1, 1, 1)])
    }

    /// Seats each (member, sponsor) pair in turn below person 1, who owns stream 1.
    fn chain_of(pairs: &[(u128, u128)]) -> StreamlineEngine {
        let joins = pairs
            .iter()
            .map(|&(user, sponsor)| join(user, 1, Some(sponsor)));
        let steps: Vec<StreamStep> = std::iter::once(open(1, 1, 1)).chain(joins).collect();
        built(&steps)
    }

    /// Person 1 owns streams 1, 2 and 3.
    fn owner_of_three() -> StreamlineEngine {
        built(&[open(1, 3, 1)])
    }

    /// Stream 1 holds only person 2. Its owner has left.
    fn ownerless_streamline() -> StreamlineEngine {
        built(&[
            open(1, 1, 1),
            join(2, 1, Some(1)),
            set_sponsor(&[2], None),
            set_owner(&[1], None),
            leave(1),
        ])
    }

    #[test]
    fn validate_restored_accepts_a_healthy_engine() {
        assert_eq!(seeded_streamline().validate_restored(), Ok(()));
    }

    #[test]
    fn validate_restored_rejects_a_cursor_that_would_reallocate_a_live_stream() {
        // create_stream inserts without an occupancy check, so a cursor at or
        // below a live key replaces that stream and drops its whole tree.
        let mut engine = seeded_streamline();
        engine.next_stream_id = 1;

        assert_eq!(
            engine.validate_restored(),
            Err(SnapshotConsistencyError::StreamIdCursorNotPastEnd {
                next_stream_id: 1,
                highest_stream_id: 1,
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_cursor_with_no_room_to_advance() {
        let mut engine = seeded_streamline();
        engine.next_stream_id = u32::MAX;

        assert_eq!(
            engine.validate_restored(),
            Err(SnapshotConsistencyError::StreamIdCursorExhausted {
                next_stream_id: u32::MAX,
            })
        );
    }

    #[test]
    fn validate_restored_rejects_an_exhausted_cursor_on_an_engine_holding_no_streams() {
        let mut engine = seeded_streamline();
        engine.streams.clear();
        engine.user_streams.clear();
        engine.stream_owners.clear();
        engine.next_stream_id = u32::MAX;

        assert_eq!(
            engine.validate_restored(),
            Err(SnapshotConsistencyError::StreamIdCursorExhausted {
                next_stream_id: u32::MAX,
            })
        );
    }

    #[test]
    fn validate_restored_accepts_the_last_cursor_that_can_still_advance() {
        let mut engine = seeded_streamline();
        engine.next_stream_id = u32::MAX - 1;

        assert_eq!(engine.validate_restored(), Ok(()));
    }

    #[test]
    fn validate_restored_accepts_a_cursor_one_past_the_highest_stream() {
        let engine = seeded_streamline();
        assert_eq!(engine.next_stream_id, 2);
        assert_eq!(engine.validate_restored(), Ok(()));
    }

    #[test]
    fn validate_restored_accepts_a_cursor_on_an_engine_holding_no_streams() {
        let mut engine = seeded_streamline();
        engine.streams.clear();
        engine.user_streams.clear();
        engine.stream_owners.clear();

        assert_eq!(engine.validate_restored(), Ok(()));
    }

    #[test]
    fn validate_restored_rejects_a_stream_filed_under_the_wrong_key() {
        // A mismatch between the map key and the stream's own id makes any
        // lookup by the other value silently miss.
        let mut engine = seeded_streamline();
        let stream = engine.streams.remove(&1).unwrap();
        engine.streams.insert(5, stream);

        assert_eq!(
            engine.validate_restored(),
            Err(SnapshotConsistencyError::StreamIdMismatch {
                key: 5,
                stream_id: 1,
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_bottom_absent_from_its_tree() {
        let mut engine = seeded_streamline();
        engine.streams.get_mut(&1).unwrap().bottom = Some(test_uuid(9));

        assert_eq!(
            engine.validate_restored(),
            Err(SnapshotConsistencyError::StreamBottomNotInTree {
                stream_id: 1,
                user_id: test_uuid(9),
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_missing_bottom_on_a_populated_tree() {
        let mut engine = seeded_streamline();
        engine.streams.get_mut(&1).unwrap().bottom = None;

        assert_eq!(
            engine.validate_restored(),
            Err(SnapshotConsistencyError::StreamBottomMissing {
                stream_id: 1,
                node_count: 1,
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_tree_member_with_no_index_entry() {
        // The reverse of the user_streams walk. contains_member reads the
        // index alone, so an unindexed member is invisible to it.
        let mut engine = seeded_streamline();
        engine.user_streams.remove(&test_uuid(1));

        assert_eq!(
            engine.validate_restored(),
            Err(SnapshotConsistencyError::TreeUserNotIndexed {
                stream_id: 1,
                user_id: test_uuid(1),
            })
        );
    }

    #[test]
    fn validate_restored_names_the_same_stream_offender_every_run() {
        for _ in 0..64 {
            let mut engine = seeded_streamline();
            let owner = engine.streams[&1].owner_id;
            for key in [8u32, 9u32] {
                let mut stream = empty_ownerless_stream(key);
                stream.owner_id = owner;
                stream.bottom = Some(test_uuid(9));
                engine.streams.insert(key, stream);
            }

            assert_eq!(
                engine.validate_restored(),
                Err(SnapshotConsistencyError::StreamBottomNotInTree {
                    stream_id: 8,
                    user_id: test_uuid(9),
                }),
                "the lowest stream key should win regardless of hash order"
            );
        }
    }

    #[test]
    fn validate_restored_names_the_same_user_stream_offender_every_run() {
        for _ in 0..64 {
            let mut engine = seeded_streamline();
            engine.user_streams.insert(test_uuid(3), vec![77]);
            engine.user_streams.insert(test_uuid(2), vec![77]);

            assert_eq!(
                engine.validate_restored(),
                Err(SnapshotConsistencyError::StreamAbsent {
                    user_id: test_uuid(2),
                    stream_id: 77,
                }),
                "the lowest user_id should win regardless of hash order"
            );
        }
    }

    #[test]
    fn validate_restored_names_the_same_owner_offender_every_run() {
        for _ in 0..64 {
            let mut engine = seeded_streamline();
            for n in [3u128, 2u128] {
                engine.stream_owners.insert(test_uuid(n), vec![77]);
            }

            assert_eq!(
                engine.validate_restored(),
                Err(SnapshotConsistencyError::OwnerStreamAbsent {
                    user_id: test_uuid(2),
                    stream_id: 77,
                }),
                "the lowest user_id should win regardless of hash order"
            );
        }
    }

    #[test]
    fn validate_restored_rejects_an_empty_user_streams_entry() {
        // An empty entry would count as membership for a user no tree holds.
        let mut engine = seeded_streamline();
        engine.user_streams.insert(test_uuid(5), vec![]);

        assert_eq!(
            engine.validate_restored(),
            Err(SnapshotConsistencyError::UserStreamsEntryEmpty {
                user_id: test_uuid(5),
            })
        );
    }

    #[test]
    fn validate_restored_names_the_same_unindexed_member_every_run() {
        // Two unindexed members in ONE stream. The hold keys on the pair, so
        // the tree's hash order cannot decide which is named.
        for _ in 0..64 {
            let mut engine = chain_of(&[(2, 1)]);
            engine.user_streams.remove(&test_uuid(1));
            engine.user_streams.remove(&test_uuid(2));

            assert_eq!(
                engine.validate_restored(),
                Err(SnapshotConsistencyError::TreeUserNotIndexed {
                    stream_id: 1,
                    user_id: test_uuid(1),
                }),
                "the lowest (stream, user) pair should win regardless of hash order"
            );
        }
    }

    #[test]
    fn validate_restored_rejects_a_user_stream_that_is_absent() {
        let mut engine = seeded_streamline();
        engine.user_streams.insert(test_uuid(2), vec![77]);

        assert_eq!(
            engine.validate_restored(),
            Err(SnapshotConsistencyError::StreamAbsent {
                user_id: test_uuid(2),
                stream_id: 77,
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_user_absent_from_the_stream_tree() {
        // The state HEU-706 was filed for.
        let mut engine = seeded_streamline();
        engine.user_streams.insert(test_uuid(2), vec![1]);

        assert_eq!(
            engine.validate_restored(),
            Err(SnapshotConsistencyError::UserNotInStreamTree {
                user_id: test_uuid(2),
                stream_id: 1,
            })
        );
    }

    #[test]
    fn validate_restored_tells_an_absent_owner_stream_from_an_absent_user_stream() {
        // The two variants differ only in which map the message names, so
        // assert the variant rather than that it errored.
        let mut engine = seeded_streamline();
        engine.stream_owners.insert(test_uuid(2), vec![77]);

        assert_eq!(
            engine.validate_restored(),
            Err(SnapshotConsistencyError::OwnerStreamAbsent {
                user_id: test_uuid(2),
                stream_id: 77,
            })
        );
    }

    #[test]
    fn validate_restored_rejects_an_owner_the_stream_does_not_name() {
        let mut engine = seeded_streamline();
        // uuid(2) is left out of user_streams entirely, so the owner walk is
        // what fires.
        engine.stream_owners.insert(test_uuid(2), vec![1]);

        assert_eq!(
            engine.validate_restored(),
            Err(SnapshotConsistencyError::StreamOwnerMismatch {
                user_id: test_uuid(2),
                stream_id: 1,
                owner_id: test_uuid(1),
            })
        );
    }

    #[test]
    fn validate_restored_wraps_a_nested_tree_fault_with_its_stream_id() {
        // Injected through serde, the way a real restore produces it, rather
        // than by reaching into state this module cannot touch.
        let engine = seeded_streamline();
        let mut json = serde_json::to_value(&engine).unwrap();
        json["streams"]["1"]["tree"]["arena"]["index"]
            .as_object_mut()
            .unwrap()
            .insert(test_uuid(5).to_string(), serde_json::json!(99));
        let tampered: StreamlineEngine = serde_json::from_value(json).unwrap();

        assert_eq!(
            tampered.validate_restored(),
            Err(SnapshotConsistencyError::Stream {
                stream_id: 1,
                source: Box::new(SnapshotConsistencyError::IndexSlotOutOfRange {
                    user_id: test_uuid(5),
                    slot: 99,
                    node_count: 1,
                }),
            })
        );
    }

    #[test]
    fn validate_restored_accepts_an_engine_after_its_stream_root_is_removed() {
        let engine = ownerless_streamline();
        let stream = engine.get_stream(1).unwrap();
        assert!(stream.tree.get_parent(test_uuid(2)).unwrap().is_none());

        let json = serde_json::to_string(&engine).unwrap();
        let restored: StreamlineEngine = serde_json::from_str(&json).unwrap();

        assert_eq!(restored.validate_restored(), Ok(()));
    }

    #[test]
    fn validate_restored_rejects_a_stream_root_that_has_a_sponsor() {
        let engine = seeded_streamline();
        let mut json = serde_json::to_value(&engine).unwrap();
        let root = &mut json["streams"]["1"]["tree"]["arena"]["nodes"][0];
        root["sponsor"] = serde_json::json!(0);
        root["sponsored"] = serde_json::json!([0]);
        let tampered: StreamlineEngine = serde_json::from_value(json).unwrap();

        assert_eq!(
            tampered.validate_restored(),
            Err(SnapshotConsistencyError::Stream {
                stream_id: 1,
                source: Box::new(SnapshotConsistencyError::RootHasSponsor {
                    slot: 0,
                    user_id: test_uuid(1),
                    sponsor: 0,
                }),
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_stream_member_with_no_sponsor() {
        let engine = chain_of(&[(2, 1), (3, 2)]);
        let mut json = serde_json::to_value(&engine).unwrap();
        let nodes = &mut json["streams"]["1"]["tree"]["arena"]["nodes"];
        nodes[2]["sponsor"] = serde_json::Value::Null;
        nodes[1]["sponsored"] = serde_json::json!([]);
        let restored: StreamlineEngine = serde_json::from_value(json).unwrap();

        assert_eq!(
            restored.validate_restored(),
            Err(SnapshotConsistencyError::Stream {
                stream_id: 1,
                source: Box::new(SnapshotConsistencyError::SponsorlessNodeNotRoot {
                    slot: 2,
                    user_id: test_uuid(3),
                    root: 0,
                }),
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_stream_its_owners_list_omits() {
        let mut engine = built(&[open(1, 2, 1)]);
        engine
            .stream_owners
            .get_mut(&test_uuid(1))
            .unwrap()
            .retain(|&id| id != 2);

        assert_eq!(
            engine.validate_restored(),
            Err(SnapshotConsistencyError::StreamOwnerNotIndexed {
                stream_id: 2,
                owner_id: test_uuid(1),
            })
        );
    }

    #[test]
    fn validate_restored_names_the_lowest_stream_its_owner_index_omits() {
        for _ in 0..64 {
            let mut engine = owner_of_three();
            engine.stream_owners.clear();

            assert_eq!(
                engine.validate_restored(),
                Err(SnapshotConsistencyError::StreamOwnerNotIndexed {
                    stream_id: 1,
                    owner_id: test_uuid(1),
                })
            );
        }
    }

    #[test]
    fn validate_restored_rejects_an_owner_who_is_not_the_streams_top_member() {
        let mut engine = chain_of(&[(2, 1)]);
        engine.streams.get_mut(&1).unwrap().owner_id = test_uuid(2);
        engine.stream_owners.clear();
        engine.stream_owners.insert(test_uuid(2), vec![1]);

        assert_eq!(
            engine.validate_restored(),
            Err(SnapshotConsistencyError::StreamOwnerNotRoot {
                stream_id: 1,
                owner_id: test_uuid(2),
                root: Some(test_uuid(1)),
            })
        );
    }

    /// Empties stream `id`, whose only member is member 1.
    fn empty_stream(engine: &mut StreamlineEngine, id: u32) {
        let stream = engine.streams.get_mut(&id).unwrap();
        stream.tree = Line::new();
        stream.bottom = None;
        engine
            .user_streams
            .get_mut(&test_uuid(1))
            .unwrap()
            .retain(|&s| s != id);
    }

    #[test]
    fn validate_restored_rejects_an_empty_stream_with_an_owner() {
        let mut engine = seeded_streamline();
        let id = engine.create_stream(test_uuid(1), 1001);
        empty_stream(&mut engine, id);

        assert_eq!(
            engine.validate_restored(),
            Err(SnapshotConsistencyError::StreamOwnerNotRoot {
                stream_id: id,
                owner_id: test_uuid(1),
                root: None,
            })
        );
    }

    #[test]
    fn validate_restored_names_the_lowest_stream_whose_owner_is_not_on_top() {
        for _ in 0..64 {
            let mut engine = built(&[open(1, 4, 1)]);
            for id in [3, 2, 4] {
                empty_stream(&mut engine, id);
            }

            assert_eq!(
                engine.validate_restored(),
                Err(SnapshotConsistencyError::StreamOwnerNotRoot {
                    stream_id: 2,
                    owner_id: test_uuid(1),
                    root: None,
                })
            );
        }
    }

    #[test]
    fn validate_restored_accepts_an_engine_every_member_left() {
        let mut engine = chain_of(&[(2, 1)]);
        engine
            .apply_stream_change(&[leave(2), leave(1), close(&[1])])
            .unwrap();

        assert!(engine.list_streams().is_empty());
        assert_eq!(engine.validate_restored(), Ok(()));
    }

    fn empty_ownerless_stream(id: u32) -> Stream {
        Stream {
            id,
            tree: Line::new(),
            owner_id: Uuid::nil(),
            frozen: false,
            created_at: 1000,
            bottom: None,
        }
    }

    #[test]
    fn validate_restored_rejects_an_empty_ownerless_stream_beside_members() {
        for _ in 0..64 {
            let mut engine = chain_of(&[(2, 1)]);
            for id in [9, 7] {
                engine.streams.insert(id, empty_ownerless_stream(id));
            }
            engine.next_stream_id = 10;

            assert_eq!(
                engine.validate_restored(),
                Err(SnapshotConsistencyError::EmptyOwnerlessStream {
                    stream_id: 7,
                    stream_count: 3,
                    member_count: 2,
                })
            );
        }
    }

    #[test]
    fn validate_restored_rejects_a_second_empty_ownerless_stream_with_no_members() {
        let mut engine = StreamlineEngine::empty();
        for id in [1, 2] {
            engine.streams.insert(id, empty_ownerless_stream(id));
        }
        engine.next_stream_id = 3;

        assert_eq!(
            engine.validate_restored(),
            Err(SnapshotConsistencyError::EmptyOwnerlessStream {
                stream_id: 1,
                stream_count: 2,
                member_count: 0,
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_bottom_that_is_not_the_last_member() {
        let mut engine = chain_of(&[(2, 1), (3, 1)]);
        engine.streams.get_mut(&1).unwrap().bottom = Some(test_uuid(2));

        assert_eq!(
            engine.validate_restored(),
            Err(SnapshotConsistencyError::StreamBottomNotLast {
                stream_id: 1,
                user_id: test_uuid(2),
                child_count: 1,
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_lone_empty_ownerless_stream() {
        for (id, frozen) in [(1, false), (1, true), (7, false)] {
            let mut engine = StreamlineEngine::empty();
            let mut stream = empty_ownerless_stream(id);
            stream.frozen = frozen;
            engine.streams.insert(id, stream);
            engine.next_stream_id = id + 1;

            assert_eq!(
                engine.validate_restored(),
                Err(SnapshotConsistencyError::EmptyOwnerlessStream {
                    stream_id: id,
                    stream_count: 1,
                    member_count: 0,
                }),
                "stream {id}, frozen {frozen}"
            );
        }
    }

    /// Links `user` in directly below `above`, who may have someone below them already.
    fn link_below(stream: &mut Stream, user: u128, above: u128) {
        let mut journal = stream.tree.start_journal();
        let (user, above) = (test_uuid(user), test_uuid(above));
        stream.tree.append(&mut journal, Some(above), user, 2000);
    }

    /// Seats `user` below `parent` at the bottom of stream `id`.
    fn seat_below(engine: &mut StreamlineEngine, id: u32, user: u128, parent: u128) {
        let stream = engine.streams.get_mut(&id).unwrap();
        link_below(stream, user, parent);
        stream.bottom = Some(test_uuid(user));
        engine
            .user_streams
            .get_mut(&test_uuid(user))
            .unwrap()
            .push(id);
    }

    #[test]
    fn validate_restored_refuses_a_true_sponsor_at_their_recruits_depth_as_a_branch() {
        let mut engine = chain_of(&[(2, 1)]);
        link_below(engine.streams.get_mut(&1).unwrap(), 3, 1);
        engine.user_streams.insert(test_uuid(3), vec![1]);
        engine.true_sponsors.insert(test_uuid(3), test_uuid(1));
        engine.true_sponsors.insert(test_uuid(2), test_uuid(3));

        assert_eq!(
            engine.validate_restored(),
            Err(SnapshotConsistencyError::StreamBranched {
                stream_id: 1,
                user_id: test_uuid(1),
                child_count: 2,
            })
        );
    }

    #[test]
    fn validate_restored_names_the_lowest_member_with_two_children() {
        for _ in 0..64 {
            let mut engine = chain_of(&[(2, 1), (3, 2), (4, 3)]);
            let stream = engine.streams.get_mut(&1).unwrap();
            for (user, parent) in [(6, 3), (5, 2)] {
                link_below(stream, user, parent);
                engine.user_streams.insert(test_uuid(user), vec![1]);
            }

            assert_eq!(
                engine.validate_restored(),
                Err(SnapshotConsistencyError::StreamBranched {
                    stream_id: 1,
                    user_id: test_uuid(2),
                    child_count: 2,
                })
            );
        }
    }

    #[test]
    fn validate_restored_rejects_a_stream_owners_entry_listing_no_streams() {
        for _ in 0..64 {
            let mut engine = seeded_streamline();
            engine.stream_owners.insert(test_uuid(51), vec![]);
            engine.stream_owners.insert(test_uuid(50), vec![]);

            assert_eq!(
                engine.validate_restored(),
                Err(SnapshotConsistencyError::StreamOwnersEntryEmpty {
                    user_id: test_uuid(50),
                })
            );
        }
    }

    #[test]
    fn validate_restored_rejects_a_stream_owners_entry_for_the_nil_id() {
        for streams in [vec![], vec![1]] {
            let mut engine = ownerless_streamline();
            engine.stream_owners.insert(Uuid::nil(), streams);

            assert_eq!(
                engine.validate_restored(),
                Err(SnapshotConsistencyError::StreamOwnersKeyNil)
            );
        }
    }

    #[test]
    fn validate_restored_accepts_a_true_sponsor_in_another_stream() {
        let engine = built(&[
            open(1, 1, 1),
            join(2, 1, Some(1)),
            open(2, 1, 2),
            join(3, 2, Some(2)),
            set_sponsor(&[3], Some(1)),
            set_owner(&[2], None),
            leave(2),
        ]);

        assert_eq!(engine.true_sponsor(test_uuid(3)), Some(test_uuid(1)));
        assert!(!engine.get_stream(2).unwrap().tree.contains(test_uuid(1)));
        assert_eq!(engine.validate_restored(), Ok(()));
    }

    #[test]
    fn validate_restored_rejects_a_true_sponsor_entry_for_a_non_member() {
        for _ in 0..64 {
            let mut engine = seeded_streamline();
            engine.true_sponsors.insert(test_uuid(51), test_uuid(1));
            engine.true_sponsors.insert(test_uuid(50), test_uuid(1));

            assert_eq!(
                engine.validate_restored(),
                Err(SnapshotConsistencyError::TrueSponsorUserNotMember {
                    user_id: test_uuid(50),
                })
            );
        }
    }

    #[test]
    fn validate_restored_rejects_a_true_sponsor_who_is_not_a_member() {
        for _ in 0..64 {
            let mut engine = chain_of(&[(2, 1), (3, 1)]);
            engine.true_sponsors.insert(test_uuid(3), test_uuid(61));
            engine.true_sponsors.insert(test_uuid(2), test_uuid(60));

            assert_eq!(
                engine.validate_restored(),
                Err(SnapshotConsistencyError::TrueSponsorNotMember {
                    user_id: test_uuid(2),
                    sponsor_id: test_uuid(60),
                })
            );
        }
    }

    #[test]
    fn validate_restored_rejects_a_member_who_is_their_own_true_sponsor() {
        for _ in 0..64 {
            let mut engine = chain_of(&[(2, 1), (3, 1)]);
            engine.true_sponsors.insert(test_uuid(3), test_uuid(3));
            engine.true_sponsors.insert(test_uuid(2), test_uuid(2));

            assert_eq!(
                engine.validate_restored(),
                Err(SnapshotConsistencyError::TrueSponsorIsSelf {
                    user_id: test_uuid(2),
                })
            );
        }
    }

    #[test]
    fn validate_restored_names_the_lowest_member_on_a_true_sponsor_cycle() {
        for _ in 0..64 {
            let mut engine = chain_of(&[(2, 1), (3, 1), (4, 1), (5, 1)]);
            for (user, sponsor) in [(4, 5), (5, 4), (2, 3), (3, 2)] {
                engine
                    .true_sponsors
                    .insert(test_uuid(user), test_uuid(sponsor));
            }

            assert_eq!(
                engine.validate_restored(),
                Err(SnapshotConsistencyError::TrueSponsorCycle {
                    user_id: test_uuid(2),
                })
            );
        }
    }

    #[test]
    fn validate_restored_names_a_cycle_member_rather_than_a_tail_leading_in() {
        for _ in 0..64 {
            let mut engine = chain_of(&[(2, 1), (3, 1), (4, 1), (5, 1), (6, 1)]);
            for (user, sponsor) in [(2, 3), (3, 4), (4, 3), (5, 6), (6, 5)] {
                engine
                    .true_sponsors
                    .insert(test_uuid(user), test_uuid(sponsor));
            }

            assert_eq!(
                engine.validate_restored(),
                Err(SnapshotConsistencyError::TrueSponsorCycle {
                    user_id: test_uuid(3),
                })
            );
        }
    }

    #[test]
    fn validate_restored_accepts_a_stream_with_the_nil_owner() {
        let engine = ownerless_streamline();
        assert!(engine.get_stream(1).unwrap().owner_id.is_nil());

        assert_eq!(engine.validate_restored(), Ok(()));
    }

    /// Copies stream 1 into a new stream 2 and adds stream 2 to every `user_streams`
    /// and `stream_owners` entry.
    fn copy_stream_one(json: &mut serde_json::Value) {
        let mut copy = json["streams"]["1"].clone();
        copy["id"] = serde_json::json!(2);
        json["streams"]["2"] = copy;
        for map in ["user_streams", "stream_owners"] {
            for ids in json[map].as_object_mut().unwrap().values_mut() {
                ids.as_array_mut().unwrap().push(serde_json::json!(2));
            }
        }
        json["next_stream_id"] = serde_json::json!(3);
    }

    /// Makes slot 0 the sponsor of slot 2 in the named stream, in place of slot 1.
    fn skip_a_seat(json: &mut serde_json::Value, stream: &str) {
        let nodes = &mut json["streams"][stream]["tree"]["arena"]["nodes"];
        nodes[2]["sponsor"] = serde_json::json!(0);
        nodes[0]["sponsored"] = serde_json::json!([1, 2]);
        nodes[1]["sponsored"] = serde_json::json!([]);
    }

    #[test]
    fn validate_restored_rejects_a_sponsor_link_that_skips_a_seat() {
        let mut json = serde_json::to_value(chain_of(&[(2, 1), (3, 2)])).unwrap();
        skip_a_seat(&mut json, "1");
        let restored: StreamlineEngine = serde_json::from_value(json).unwrap();

        let err = restored.validate_restored().unwrap_err();

        assert_eq!(
            err,
            SnapshotConsistencyError::SponsorNotDirectlyAbove {
                stream_id: 1,
                user_id: test_uuid(3),
                above: Some(test_uuid(2)),
                sponsor: Some(test_uuid(1)),
            }
        );
        assert_eq!(
            err.to_string(),
            format!(
                "stream 1 holds {} directly below {}; their sponsor in that stream is {}",
                test_uuid(3),
                test_uuid(2),
                test_uuid(1)
            )
        );
    }

    #[test]
    fn validate_restored_rejects_a_sponsor_link_to_someone_below() {
        let mut json = serde_json::to_value(chain_of(&[(2, 1), (3, 2), (4, 3)])).unwrap();
        // Slot 3 sponsors slot 2, and slot 0 sponsors slot 3.
        let nodes = &mut json["streams"]["1"]["tree"]["arena"]["nodes"];
        nodes[2]["sponsor"] = serde_json::json!(3);
        nodes[3]["sponsor"] = serde_json::json!(0);
        for (slot, sponsored) in [(0, vec![1, 3]), (1, vec![]), (2, vec![]), (3, vec![2])] {
            nodes[slot]["sponsored"] = serde_json::json!(sponsored);
        }
        let restored: StreamlineEngine = serde_json::from_value(json).unwrap();

        assert_eq!(
            restored.validate_restored(),
            Err(SnapshotConsistencyError::SponsorNotDirectlyAbove {
                stream_id: 1,
                user_id: test_uuid(3),
                above: Some(test_uuid(2)),
                sponsor: Some(test_uuid(4)),
            })
        );
    }

    #[test]
    fn validate_restored_refuses_a_sponsor_at_the_same_depth_as_a_branch() {
        let engine = chain_of(&[(2, 1), (3, 2)]);
        let mut json = serde_json::to_value(&engine).unwrap();
        // Slot 2 moves up to depth 1 under the root, keeping slot 1 as its sponsor.
        let nodes = &mut json["streams"]["1"]["tree"]["arena"]["nodes"];
        nodes[2]["parent"] = serde_json::json!(0);
        nodes[2]["depth"] = serde_json::json!(1);
        nodes[0]["children"] = serde_json::json!([1, 2]);
        nodes[1]["children"] = serde_json::json!([]);
        let restored: StreamlineEngine = serde_json::from_value(json).unwrap();

        assert_eq!(
            restored.validate_restored(),
            Err(SnapshotConsistencyError::StreamBranched {
                stream_id: 1,
                user_id: test_uuid(1),
                child_count: 2,
            })
        );
    }

    #[test]
    fn validate_restored_names_the_lowest_stream_with_a_misplaced_sponsor_link() {
        for _ in 0..64 {
            let mut json = serde_json::to_value(chain_of(&[(2, 1), (3, 2)])).unwrap();
            copy_stream_one(&mut json);
            skip_a_seat(&mut json, "1");
            skip_a_seat(&mut json, "2");
            let restored: StreamlineEngine = serde_json::from_value(json).unwrap();

            assert_eq!(
                restored.validate_restored(),
                Err(SnapshotConsistencyError::SponsorNotDirectlyAbove {
                    stream_id: 1,
                    user_id: test_uuid(3),
                    above: Some(test_uuid(2)),
                    sponsor: Some(test_uuid(1)),
                })
            );
        }
    }

    #[test]
    fn validate_restored_rejects_a_member_below_the_top_in_two_streams() {
        for _ in 0..64 {
            let engine = chain_of(&[(2, 1), (3, 1), (4, 1)]);
            let mut json = serde_json::to_value(&engine).unwrap();
            copy_stream_one(&mut json);
            let restored: StreamlineEngine = serde_json::from_value(json).unwrap();

            assert_eq!(
                restored.validate_restored(),
                Err(SnapshotConsistencyError::MemberBelowTopInTwoStreams {
                    user_id: test_uuid(2),
                    stream_id: 1,
                    other_stream_id: 2,
                })
            );
        }
    }

    #[test]
    fn validate_restored_rejects_the_one_member_below_the_top_in_two_streams() {
        let mut engine = chain_of(&[(2, 1), (3, 1)]);
        let id = engine.create_stream(test_uuid(1), 1010);
        seat_below(&mut engine, id, 2, 1);

        assert_eq!(
            engine.validate_restored(),
            Err(SnapshotConsistencyError::MemberBelowTopInTwoStreams {
                user_id: test_uuid(2),
                stream_id: 1,
                other_stream_id: id,
            })
        );
    }

    #[test]
    fn validate_restored_refuses_user_streams_that_do_not_ascend() {
        for list in [vec![2, 1, 3], vec![1, 2, 2, 3]] {
            let mut engine = owner_of_three();
            engine.user_streams.insert(test_uuid(1), list.clone());

            assert_eq!(
                engine.validate_restored(),
                Err(SnapshotConsistencyError::UserStreamsNotAscending {
                    user_id: test_uuid(1),
                    stream_ids: list.clone(),
                }),
                "{list:?}"
            );
        }
    }

    #[test]
    fn validate_restored_names_the_lowest_user_with_an_unsorted_list() {
        for _ in 0..64 {
            let mut engine = built(&[open(1, 3, 1), join(2, 1, Some(1)), open(4, 1, 2)]);
            engine.user_streams.insert(test_uuid(1), vec![3, 2, 1]);
            engine.user_streams.insert(test_uuid(2), vec![4, 1]);

            assert_eq!(
                engine.validate_restored(),
                Err(SnapshotConsistencyError::UserStreamsNotAscending {
                    user_id: test_uuid(1),
                    stream_ids: vec![3, 2, 1],
                })
            );
        }
    }

    #[test]
    fn validate_restored_refuses_stream_owners_that_do_not_ascend() {
        for list in [vec![3, 2, 1], vec![1, 2, 2, 3]] {
            let mut engine = owner_of_three();
            engine.stream_owners.insert(test_uuid(1), list.clone());

            assert_eq!(
                engine.validate_restored(),
                Err(SnapshotConsistencyError::StreamOwnersNotAscending {
                    user_id: test_uuid(1),
                    stream_ids: list.clone(),
                }),
                "{list:?}"
            );
        }
    }

    #[test]
    fn validate_restored_names_the_lowest_owner_with_an_unsorted_list() {
        for _ in 0..64 {
            let mut engine = built(&[open(1, 3, 1), join(2, 1, Some(1)), open(4, 2, 2)]);
            engine.stream_owners.insert(test_uuid(1), vec![3, 2, 1]);
            engine.stream_owners.insert(test_uuid(2), vec![5, 4]);

            assert_eq!(
                engine.validate_restored(),
                Err(SnapshotConsistencyError::StreamOwnersNotAscending {
                    user_id: test_uuid(1),
                    stream_ids: vec![3, 2, 1],
                })
            );
        }
    }

    #[test]
    fn a_true_sponsor_fault_is_named_before_a_frozen_stream_fault() {
        let mut engine = ownerless_streamline();
        engine.streams.get_mut(&1).unwrap().frozen = true;
        assert_eq!(
            engine.validate_restored(),
            Err(SnapshotConsistencyError::FrozenOwnerlessStream { stream_id: 1 })
        );

        engine.true_sponsors.insert(test_uuid(2), test_uuid(2));

        assert_eq!(
            engine.validate_restored(),
            Err(SnapshotConsistencyError::TrueSponsorIsSelf {
                user_id: test_uuid(2),
            })
        );
    }

    #[test]
    fn validate_restored_refuses_a_below_top_seat_that_is_not_first() {
        let mut engine = seeded_streamline();
        let owned = engine.create_stream(test_uuid(2), 1001);
        let joined = engine.create_stream(test_uuid(1), 1002);
        seat_below(&mut engine, joined, 2, 1);
        assert_eq!(engine.user_streams[&test_uuid(2)], vec![owned, joined]);

        assert_eq!(
            engine.validate_restored(),
            Err(SnapshotConsistencyError::BelowTopSeatNotFirst {
                user_id: test_uuid(2),
                stream_id: joined,
                first_stream_id: owned,
            })
        );
    }

    #[test]
    fn validate_restored_names_the_lowest_member_with_a_misplaced_seat() {
        for _ in 0..64 {
            let mut engine = seeded_streamline();
            let owned_2 = engine.create_stream(test_uuid(2), 1001);
            let owned_3 = engine.create_stream(test_uuid(3), 1002);
            let joined = engine.create_stream(test_uuid(1), 1003);
            seat_below(&mut engine, joined, 2, 1);
            seat_below(&mut engine, joined, 3, 2);
            assert_eq!(engine.user_streams[&test_uuid(3)], vec![owned_3, joined]);

            assert_eq!(
                engine.validate_restored(),
                Err(SnapshotConsistencyError::BelowTopSeatNotFirst {
                    user_id: test_uuid(2),
                    stream_id: joined,
                    first_stream_id: owned_2,
                })
            );
        }
    }

    #[test]
    fn validate_restored_names_the_lowest_frozen_ownerless_stream() {
        for _ in 0..64 {
            let mut engine = built(&[
                open(1, 2, 1),
                join(2, 1, Some(1)),
                join(3, 2, Some(1)),
                set_sponsor(&[2, 3], None),
                set_owner(&[1, 2], None),
                leave(1),
            ]);
            engine.streams.get_mut(&2).unwrap().frozen = true;
            engine.streams.get_mut(&1).unwrap().frozen = true;

            assert_eq!(
                engine.validate_restored(),
                Err(SnapshotConsistencyError::FrozenOwnerlessStream { stream_id: 1 })
            );
        }
    }

    #[test]
    fn validate_restored_refuses_a_frozen_stream_with_no_owner() {
        let mut engine = ownerless_streamline();
        engine.streams.get_mut(&1).unwrap().frozen = true;

        assert_eq!(
            engine.validate_restored(),
            Err(SnapshotConsistencyError::FrozenOwnerlessStream { stream_id: 1 })
        );
    }

    #[test]
    fn list_streams_returns_sorted_summaries() {
        let mut engine = built(&[open(1, 3, 1)]);
        for (id, created_at) in [(1, 30), (2, 10), (3, 20)] {
            engine.streams.get_mut(&id).unwrap().created_at = created_at;
        }

        let listed: Vec<(u32, i64)> = engine
            .list_streams()
            .iter()
            .map(|s| (s.id, s.created_at))
            .collect();

        assert_eq!(listed, vec![(2, 10), (3, 20), (1, 30)]);
    }

    #[test]
    fn list_streams_orders_streams_opened_together_by_id() {
        for _ in 0..64 {
            let engine = built(&[open(1, 6, 1)]);

            let listed: Vec<u32> = engine.list_streams().iter().map(|s| s.id).collect();

            assert_eq!(listed, vec![1, 2, 3, 4, 5, 6]);
        }
    }

    #[test]
    fn get_member_info_returns_all_positions() {
        let engine = built(&[
            open(1, 1, 1),
            join(2, 1, Some(1)),
            open(2, 2, 2),
            freeze(&[3]),
        ]);

        let info = engine.get_member_info(test_uuid(2)).unwrap();
        let seats: Vec<(u32, usize, bool)> = info
            .streams
            .iter()
            .map(|s| (s.stream_id, s.position, s.frozen))
            .collect();

        assert_eq!(seats, vec![(1, 1, false), (2, 0, false), (3, 0, true)]);
        assert!(engine.get_member_info(test_uuid(9)).is_none());
    }

    #[test]
    fn member_ids_includes_members_of_a_frozen_stream() {
        let mut engine = chain_of(&[(2, 1)]);
        for stream in engine.streams.values_mut() {
            stream.frozen = true;
        }
        assert!(engine.stream_count() > 0);
        assert!(engine.all_streams().all(|s| s.frozen));

        let mut ids: Vec<Uuid> = engine.member_ids().collect();
        ids.sort();
        assert_eq!(ids, vec![test_uuid(1), test_uuid(2)]);
    }

    #[test]
    fn an_empty_engine_holds_no_streams_and_writes_no_config_key() {
        let engine = StreamlineEngine::empty();
        let json = serde_json::to_value(&engine).unwrap();

        assert_eq!(engine.stream_count(), 0);
        assert_eq!(json["next_stream_id"], serde_json::json!(1));
        assert!(json.get("config").is_none(), "{json}");
        assert_eq!(engine.validate_restored(), Ok(()));

        let restored: StreamlineEngine = serde_json::from_value(json.clone()).unwrap();
        assert_eq!(serde_json::to_value(&restored).unwrap(), json);
    }

    #[test]
    fn a_snapshot_with_a_config_key_is_refused_whatever_it_holds() {
        for config in [
            serde_json::Value::Null,
            serde_json::json!({}),
            serde_json::json!({"assignment_mode": "sponsor_stream"}),
        ] {
            let mut json = serde_json::to_value(seeded_streamline()).unwrap();
            json["config"] = config.clone();

            let err = serde_json::from_value::<StreamlineEngine>(json).unwrap_err();

            assert_eq!(
                err.to_string(),
                "this streamline snapshot holds a config key; the engine takes no streamline settings",
                "{config}"
            );
        }
    }

    #[test]
    fn validate_restored_accepts_a_true_sponsor_below_their_recruit() {
        let mut engine = chain_of(&[(2, 1), (3, 2)]);
        engine.true_sponsors.remove(&test_uuid(3));
        engine.true_sponsors.insert(test_uuid(2), test_uuid(3));

        assert_eq!(engine.validate_restored(), Ok(()));
    }

    #[test]
    fn validate_restored_accepts_links_no_join_order_could_make() {
        // Stream 1 holds 1 then 3. Stream 2 holds 2 then 4.
        let mut engine = chain_of(&[(3, 1)]);
        engine.create_stream(test_uuid(2), 1005);
        engine.user_streams.insert(test_uuid(4), Vec::new());
        seat_below(&mut engine, 2, 4, 2);
        engine.true_sponsors.clear();
        engine.true_sponsors.insert(test_uuid(1), test_uuid(4));
        engine.true_sponsors.insert(test_uuid(2), test_uuid(3));

        assert_eq!(engine.validate_restored(), Ok(()));
    }

    #[test]
    fn validate_restored_accepts_a_frozen_owned_stream() {
        let mut engine = chain_of(&[(2, 1)]);
        engine.streams.get_mut(&1).unwrap().frozen = true;

        assert_eq!(engine.validate_restored(), Ok(()));
    }

    #[test]
    fn validate_restored_names_each_kind_of_damage() {
        use SnapshotConsistencyError as Fault;
        type Damage = fn(&mut StreamlineEngine);

        fn stream(engine: &mut StreamlineEngine, id: u32) -> &mut Stream {
            engine.streams.get_mut(&id).unwrap()
        }
        let user = test_uuid;

        let sound = || {
            let mut engine = chain_of(&[(2, 1), (3, 2)]);
            engine.create_stream(test_uuid(1), 1010);
            engine
        };
        assert_eq!(sound().validate_restored(), Ok(()));

        let cases: [(Damage, Fault); 28] = [
            (
                |e| {
                    let moved = e.streams.remove(&2).unwrap();
                    e.streams.insert(5, moved);
                },
                Fault::StreamIdMismatch {
                    key: 5,
                    stream_id: 2,
                },
            ),
            (
                |e| {
                    let mut json = serde_json::to_value(&*e).unwrap();
                    json["streams"]["1"]["tree"]["arena"]["index"]
                        .as_object_mut()
                        .unwrap()
                        .insert(test_uuid(5).to_string(), serde_json::json!(99));
                    *e = serde_json::from_value(json).unwrap();
                },
                Fault::Stream {
                    stream_id: 1,
                    source: Box::new(Fault::IndexSlotOutOfRange {
                        user_id: user(5),
                        slot: 99,
                        node_count: 3,
                    }),
                },
            ),
            (
                |e| link_below(stream(e, 1), 4, 1),
                Fault::StreamBranched {
                    stream_id: 1,
                    user_id: user(1),
                    child_count: 2,
                },
            ),
            (
                |e| stream(e, 1).bottom = None,
                Fault::StreamBottomMissing {
                    stream_id: 1,
                    node_count: 3,
                },
            ),
            (
                |e| stream(e, 1).bottom = Some(test_uuid(9)),
                Fault::StreamBottomNotInTree {
                    stream_id: 1,
                    user_id: user(9),
                },
            ),
            (
                |e| stream(e, 1).bottom = Some(test_uuid(2)),
                Fault::StreamBottomNotLast {
                    stream_id: 1,
                    user_id: user(2),
                    child_count: 1,
                },
            ),
            (
                |e| e.next_stream_id = 2,
                Fault::StreamIdCursorNotPastEnd {
                    next_stream_id: 2,
                    highest_stream_id: 2,
                },
            ),
            (
                |e| e.next_stream_id = u32::MAX,
                Fault::StreamIdCursorExhausted {
                    next_stream_id: u32::MAX,
                },
            ),
            (
                |e| {
                    e.user_streams.remove(&test_uuid(3));
                },
                Fault::TreeUserNotIndexed {
                    stream_id: 1,
                    user_id: user(3),
                },
            ),
            (
                |e| {
                    e.user_streams.insert(test_uuid(5), vec![]);
                },
                Fault::UserStreamsEntryEmpty { user_id: user(5) },
            ),
            (
                |e| {
                    e.user_streams.insert(test_uuid(5), vec![77]);
                },
                Fault::StreamAbsent {
                    user_id: user(5),
                    stream_id: 77,
                },
            ),
            (
                |e| {
                    e.user_streams.insert(test_uuid(5), vec![1]);
                },
                Fault::UserNotInStreamTree {
                    user_id: user(5),
                    stream_id: 1,
                },
            ),
            (
                |e| {
                    e.stream_owners.insert(Uuid::nil(), vec![1]);
                },
                Fault::StreamOwnersKeyNil,
            ),
            (
                |e| {
                    e.stream_owners.insert(test_uuid(2), vec![]);
                },
                Fault::StreamOwnersEntryEmpty { user_id: user(2) },
            ),
            (
                |e| {
                    e.stream_owners.insert(test_uuid(2), vec![77]);
                },
                Fault::OwnerStreamAbsent {
                    user_id: user(2),
                    stream_id: 77,
                },
            ),
            (
                |e| {
                    e.stream_owners.insert(test_uuid(2), vec![1]);
                },
                Fault::StreamOwnerMismatch {
                    user_id: user(2),
                    stream_id: 1,
                    owner_id: user(1),
                },
            ),
            (
                |e| {
                    e.stream_owners.insert(test_uuid(1), vec![1]);
                },
                Fault::StreamOwnerNotIndexed {
                    stream_id: 2,
                    owner_id: user(1),
                },
            ),
            (
                |e| {
                    stream(e, 1).owner_id = test_uuid(2);
                    e.stream_owners.insert(test_uuid(1), vec![2]);
                    e.stream_owners.insert(test_uuid(2), vec![1]);
                },
                Fault::StreamOwnerNotRoot {
                    stream_id: 1,
                    owner_id: user(2),
                    root: Some(user(1)),
                },
            ),
            (
                |e| {
                    e.streams.insert(7, empty_ownerless_stream(7));
                    e.next_stream_id = 8;
                },
                Fault::EmptyOwnerlessStream {
                    stream_id: 7,
                    stream_count: 3,
                    member_count: 3,
                },
            ),
            (
                |e| seat_below(e, 2, 2, 1),
                Fault::MemberBelowTopInTwoStreams {
                    user_id: user(2),
                    stream_id: 1,
                    other_stream_id: 2,
                },
            ),
            (
                |e| {
                    e.true_sponsors.insert(test_uuid(5), test_uuid(1));
                },
                Fault::TrueSponsorUserNotMember { user_id: user(5) },
            ),
            (
                |e| {
                    e.true_sponsors.insert(test_uuid(3), test_uuid(5));
                },
                Fault::TrueSponsorNotMember {
                    user_id: user(3),
                    sponsor_id: user(5),
                },
            ),
            (
                |e| {
                    e.true_sponsors.insert(test_uuid(3), test_uuid(3));
                },
                Fault::TrueSponsorIsSelf { user_id: user(3) },
            ),
            (
                |e| {
                    e.true_sponsors.insert(test_uuid(2), test_uuid(3));
                },
                Fault::TrueSponsorCycle { user_id: user(2) },
            ),
            (
                |e| {
                    e.user_streams.insert(test_uuid(1), vec![2, 1]);
                },
                Fault::UserStreamsNotAscending {
                    user_id: user(1),
                    stream_ids: vec![2, 1],
                },
            ),
            (
                |e| {
                    e.stream_owners.insert(test_uuid(1), vec![2, 1]);
                },
                Fault::StreamOwnersNotAscending {
                    user_id: user(1),
                    stream_ids: vec![2, 1],
                },
            ),
            (
                |e| {
                    e.create_stream(test_uuid(4), 1011);
                    e.create_stream(test_uuid(1), 1012);
                    seat_below(e, 4, 4, 1);
                },
                Fault::BelowTopSeatNotFirst {
                    user_id: user(4),
                    stream_id: 4,
                    first_stream_id: 3,
                },
            ),
            (
                |e| {
                    let first = stream(e, 1);
                    first.owner_id = Uuid::nil();
                    first.frozen = true;
                    e.stream_owners.insert(test_uuid(1), vec![2]);
                },
                Fault::FrozenOwnerlessStream { stream_id: 1 },
            ),
        ];

        for (damage, expected) in cases {
            let mut engine = sound();
            damage(&mut engine);

            assert_eq!(engine.validate_restored(), Err(expected));
        }
    }

    #[test]
    fn validate_restored_rejects_a_next_stream_id_of_zero() {
        let mut engine = StreamlineEngine::empty();
        engine.next_stream_id = 0;

        let found = engine.validate_restored().map_err(|err| err.to_string());

        let expected = "the engine will allocate stream 0 next; stream ids start at 1";
        assert_eq!(found, Err(expected.to_string()));
    }

    #[test]
    fn validate_restored_rejects_a_stream_with_id_zero() {
        let mut engine = chain_of(&[(2, 1)]);
        let mut stream = engine.streams.remove(&1).unwrap();
        stream.id = 0;
        engine.streams.insert(0, stream);
        for ids in engine.user_streams.values_mut() {
            *ids = vec![0];
        }
        engine.stream_owners.insert(test_uuid(1), vec![0]);

        let found = engine.validate_restored().map_err(|err| err.to_string());

        let expected = "the snapshot holds stream 0; stream ids start at 1";
        assert_eq!(found, Err(expected.to_string()));
    }
}
