//! Streamline engine — manages all streams for one streamline structure.

use crate::snapshot::SnapshotConsistencyError;
use std::collections::{BTreeSet, HashMap, HashSet};

use serde::{Deserialize, Serialize};
use uuid::Uuid;

use crate::config::streamline::{FreezeOnDemotion, StreamAssignmentMode};
use crate::tree::unilevel::UnilevelTree;

use super::error::StreamlineError;
use super::types::{
    AddMemberResult, ExpansionResult, FreezeResult, MemberInfo, RemoveMemberResult, StreamPosition,
    StreamSummary,
};

/// The most seats one allowance can ask for.
pub const MAX_STREAM_ALLOWANCE: u32 = 65_536;

/// A single stream in the streamline structure.
#[derive(Debug, Serialize, Deserialize)]
pub struct Stream {
    /// Stream ID (1-based, sequential).
    pub id: u32,
    /// The width-1 UnilevelTree for this stream.
    pub tree: UnilevelTree,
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
    /// Whether this stream withholds `user_id` from earning and recruiting.
    fn withholds(&self, user_id: Uuid) -> bool {
        self.frozen && self.owner_id == user_id
    }

    /// How many people sit in this stream.
    pub(super) fn member_count(&self) -> usize {
        self.tree.arena().index.len()
    }

    /// The person at the top of the line.
    pub(super) fn top(&self) -> Option<Uuid> {
        let arena = self.tree.arena();
        arena.root.map(|slot| arena.nodes[slot.0].user_id)
    }

    /// The first way this stream's tree or bottom breaks the shape of a line.
    pub(super) fn shape_fault(&self) -> Option<SnapshotConsistencyError> {
        if let Err(source) = self.tree.validate_restored() {
            return Some(SnapshotConsistencyError::Stream {
                stream_id: self.id,
                source: Box::new(source),
            });
        }
        let arena = self.tree.arena();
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
        let nodes = &self.tree.arena().nodes;
        let node = nodes.iter().find(|node| node.sponsor != node.parent)?;
        Some(SnapshotConsistencyError::SponsorNotDirectlyAbove {
            stream_id: self.id,
            user_id: node.user_id,
            above: node.parent.map(|slot| nodes[slot.0].user_id),
            sponsor: node.sponsor.map(|slot| nodes[slot.0].user_id),
        })
    }

    /// The first person whose sponsor inside the stream sits level with them or below.
    fn sponsor_depth_fault(&self) -> Option<SnapshotConsistencyError> {
        let nodes = &self.tree.arena().nodes;
        nodes.iter().find_map(|node| {
            let sponsor = &nodes[node.sponsor?.0];
            (sponsor.depth >= node.depth).then_some(
                SnapshotConsistencyError::SponsorNotAboveMember {
                    stream_id: self.id,
                    user_id: node.user_id,
                    depth: node.depth,
                    sponsor_id: sponsor.user_id,
                    sponsor_depth: sponsor.depth,
                },
            )
        })
    }
}

/// Engine configuration for stream assignment and lifecycle.
///
/// Separate from StreamlineCommissionConfig. This controls placement
/// and stream management, not commission calculation.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct StreamlineConfig {
    /// How new enrollees are assigned to streams.
    pub assignment_mode: StreamAssignmentMode,
    /// Whether sponsors can choose a stream for each enrollment.
    pub enrollment_stream_choice: bool,
    /// What a demotion does to the owner's excess streams.
    pub freeze_on_demotion: FreezeOnDemotion,
}

/// Manages all streams for a single streamline structure.
///
/// Tracks stream membership, ownership, and lifecycle.
/// Does NOT implement TreeNavigator because streamline's
/// one-user-to-many-positions model violates the single-position
/// assumption. Individual streams are UnilevelTrees that do
/// implement TreeNavigator.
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

    /// Placement and demotion settings, when the structure holds any.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub(super) config: Option<StreamlineConfig>,

    /// Each sponsor's recruits, derived from `true_sponsors`. Empty while `config` is set.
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
    #[serde(default, deserialize_with = "settings_object")]
    config: Option<StreamlineConfig>,
}

impl From<StoredStreamline> for StreamlineEngine {
    fn from(stored: StoredStreamline) -> Self {
        let recruits = if stored.config.is_none() {
            recruits_by_sponsor(&stored.true_sponsors)
        } else {
            HashMap::new()
        };
        Self {
            streams: stored.streams,
            user_streams: stored.user_streams,
            stream_owners: stored.stream_owners,
            true_sponsors: stored.true_sponsors,
            next_stream_id: stored.next_stream_id,
            config: stored.config,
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

/// Reads a settings object, refusing null.
fn settings_object<'de, D: serde::Deserializer<'de>>(
    deserializer: D,
) -> Result<Option<StreamlineConfig>, D::Error> {
    StreamlineConfig::deserialize(deserializer).map(Some)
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
            .filter_map(|stream| {
                let found = if self.config.is_some() {
                    stream.sponsor_depth_fault()
                } else {
                    stream.sponsor_link_fault()
                };
                found.map(|err| (stream.id, err))
            })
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

        let fresh = self.config.is_some()
            && self.streams.len() == 1
            && self.user_streams.is_empty()
            && self.streams.get(&1).is_some_and(|stream| !stream.frozen);
        if !fresh {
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

        if self.config.is_some() {
            let mut inverted: Option<SnapshotConsistencyError> = None;
            let mut lowest: Option<Uuid> = None;
            for (&user_id, &sponsor_id) in &self.true_sponsors {
                if lowest.is_some_and(|held| held <= user_id) {
                    continue;
                }
                let mut stream_ids = self.user_streams[&user_id].clone();
                stream_ids.sort_unstable();
                let found = stream_ids.into_iter().find_map(|stream_id| {
                    let arena = self.streams[&stream_id].tree.arena();
                    let depth_of =
                        |user: Uuid| arena.index.get(&user).map(|idx| arena.nodes[idx.0].depth);
                    let depth = depth_of(user_id)?;
                    let sponsor_depth = depth_of(sponsor_id)?;
                    (sponsor_depth >= depth).then_some(
                        SnapshotConsistencyError::TrueSponsorBelowMember {
                            user_id,
                            sponsor_id,
                            stream_id,
                            depth,
                            sponsor_depth,
                        },
                    )
                });
                if let Some(err) = found {
                    lowest = Some(user_id);
                    inverted = Some(err);
                }
            }
            if let Some(err) = inverted {
                return Err(err);
            }

            if let Some(user_id) = self.lowest_outside_a_join_order() {
                return Err(SnapshotConsistencyError::JoinOrderCycle { user_id });
            }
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
        if self
            .config
            .as_ref()
            .is_some_and(|config| config.freeze_on_demotion == FreezeOnDemotion::NoEffect)
        {
            if let Some(stream_id) = self
                .streams
                .values()
                .filter(|s| s.frozen)
                .map(|s| s.id)
                .min()
            {
                return Err(SnapshotConsistencyError::FrozenStreamUnderNoEffect { stream_id });
            }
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
    /// Creates a new engine with one empty initial stream.
    ///
    /// The initial stream has no owner yet. The first member added
    /// becomes the bootstrap case.
    pub fn new(config: StreamlineConfig, timestamp: i64) -> Self {
        let initial_stream = Stream {
            id: 1,
            tree: UnilevelTree::new(),
            owner_id: Uuid::nil(),
            frozen: false,
            created_at: timestamp,
            bottom: None,
        };
        let mut streams = HashMap::new();
        streams.insert(1, initial_stream);

        Self {
            streams,
            user_streams: HashMap::new(),
            stream_owners: HashMap::new(),
            true_sponsors: HashMap::new(),
            next_stream_id: 2,
            config: Some(config),
            recruits: HashMap::new(),
        }
    }

    /// Creates a structure with no streams and no settings.
    pub fn without_settings() -> Self {
        Self {
            streams: HashMap::new(),
            user_streams: HashMap::new(),
            stream_owners: HashMap::new(),
            true_sponsors: HashMap::new(),
            next_stream_id: 1,
            config: None,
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

    /// The settings, refusing a structure that holds none.
    fn settings(&self) -> Result<&StreamlineConfig, StreamlineError> {
        self.config.as_ref().ok_or(StreamlineError::NoSettings)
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

    /// Returns the streams that are not frozen.
    pub fn unfrozen_streams(&self) -> impl Iterator<Item = &Stream> {
        self.streams.values().filter(|s| !s.frozen)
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

    /// Removes a member from all streams they have positions on, and
    /// closes the gap each removal leaves in that stream's chain.
    pub fn remove_member(
        &mut self,
        user_id: Uuid,
        _timestamp: i64,
    ) -> Result<RemoveMemberResult, StreamlineError> {
        self.settings()?;
        let stream_ids = self
            .user_streams
            .remove(&user_id)
            .ok_or(StreamlineError::MemberNotFound(user_id))?;

        let mut removed_from = Vec::new();

        for &stream_id in &stream_ids {
            let stream = match self.streams.get_mut(&stream_id) {
                Some(s) => s,
                None => continue,
            };

            if !stream.tree.contains(user_id) {
                continue;
            }

            // Collect the chain below the target for compaction.
            let descendants: Vec<(Uuid, Uuid, i64)> = stream
                .tree
                .get_downline(user_id, 0)
                .unwrap_or_default()
                .iter()
                .map(|node| {
                    let sponsor_id = stream
                        .tree
                        .get_sponsor(node.user_id)
                        .ok()
                        .flatten()
                        .map(|s| s.user_id)
                        .unwrap_or(node.user_id);
                    (node.user_id, sponsor_id, node.enrolled_at)
                })
                .collect();

            // Get the parent of the target for re-attachment.
            let parent_id = stream
                .tree
                .get_parent(user_id)
                .ok()
                .flatten()
                .map(|p| p.user_id);

            // Read before the removals below.
            // A sponsor among the descendants may not be back in the tree when
            // a recruit is re-added, so it is skipped.
            // A non-root with no usable sponsor falls back to its parent.
            // A root has neither, so its first descendant stands in as the in-tree sponsor.
            let heir = stream
                .tree
                .get_sponsor(user_id)
                .ok()
                .flatten()
                .map(|s| s.user_id)
                .filter(|s| !descendants.iter().any(|&(d, _, _)| d == *s))
                .or(parent_id)
                .or_else(|| descendants.first().map(|&(first, _, _)| first));

            // Remove from leaf up: descendants in reverse, then the target.
            for &(desc_id, _, _) in descendants.iter().rev() {
                stream.tree.remove_node(desc_id).map_err(|e| {
                    StreamlineError::TreeError(format!("remove descendant {desc_id}: {e}"))
                })?;
            }
            stream
                .tree
                .remove_node_allowing_root(user_id)
                .map_err(|e| StreamlineError::TreeError(format!("remove target {user_id}: {e}")))?;

            let mut current_parent = parent_id;
            for (i, &(desc_id, original_sponsor, enrolled_at)) in descendants.iter().enumerate() {
                let sponsor = if original_sponsor == user_id {
                    heir.unwrap_or(desc_id)
                } else {
                    original_sponsor
                };

                match current_parent {
                    Some(pid) => {
                        stream
                            .tree
                            .add_node(desc_id, pid, sponsor, enrolled_at)
                            .map_err(|e| {
                                StreamlineError::TreeError(format!(
                                    "re-add descendant {desc_id}: {e}"
                                ))
                            })?;
                    }
                    None => {
                        stream.tree.add_root(desc_id, enrolled_at).map_err(|e| {
                            StreamlineError::TreeError(format!("re-root descendant {desc_id}: {e}"))
                        })?;
                    }
                }
                current_parent = Some(desc_id);

                if i == descendants.len() - 1 {
                    stream.bottom = Some(desc_id);
                }
            }

            if descendants.is_empty() {
                stream.bottom = parent_id;
            }

            if stream.tree.user_ids().is_empty() {
                stream.bottom = None;
            }

            removed_from.push(stream_id);
        }

        self.roll_up_true_sponsors(&HashSet::from([user_id]));

        if let Some(owned_ids) = self.stream_owners.remove(&user_id) {
            for stream_id in owned_ids {
                self.release_owned_stream(stream_id);
            }
        }
        for &stream_id in &removed_from {
            if self
                .streams
                .get(&stream_id)
                .is_some_and(|s| s.owner_id.is_nil() && s.tree.user_ids().is_empty())
            {
                self.streams.remove(&stream_id);
            }
        }

        Ok(RemoveMemberResult { removed_from })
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
    pub fn get_member_info(&self, user_id: Uuid) -> Result<MemberInfo, StreamlineError> {
        let stream_ids = self
            .user_streams
            .get(&user_id)
            .ok_or(StreamlineError::MemberNotFound(user_id))?;

        let mut positions = Vec::new();
        for &stream_id in stream_ids {
            if let Some(stream) = self.streams.get(&stream_id) {
                if let Ok(pos) = stream.tree.get_position(user_id) {
                    positions.push(StreamPosition {
                        stream_id,
                        position: pos.depth as usize,
                        frozen: stream.frozen,
                    });
                }
            }
        }

        Ok(MemberInfo { streams: positions })
    }

    /// Adds a member to the engine.
    pub fn add_member(
        &mut self,
        user_id: Uuid,
        sponsor_id: Uuid,
        timestamp: i64,
        stream_id_override: Option<u32>,
    ) -> Result<AddMemberResult, StreamlineError> {
        self.settings()?;
        if user_id.is_nil() {
            return Err(StreamlineError::NilUserId);
        }
        if self.user_streams.contains_key(&user_id) {
            return Err(StreamlineError::MemberAlreadyExists(user_id));
        }

        // Bootstrap: first member in the engine.
        if self.user_streams.is_empty() {
            return self.bootstrap_first_member(user_id, sponsor_id, timestamp);
        }

        // Validate sponsor exists in the engine.
        if !self.user_streams.contains_key(&sponsor_id) {
            return Err(StreamlineError::SponsorNotFound(sponsor_id));
        }

        let target_stream_id = self.find_placement_stream(sponsor_id, stream_id_override)?;

        let stream = self
            .streams
            .get_mut(&target_stream_id)
            .expect("find_placement_stream returned a valid stream ID");

        // Append to the bottom of the chain.
        let position = match stream.bottom {
            Some(bottom_id) => {
                // A restored engine can name a bottom or a sponsor this tree
                // does not hold. Report what add_node observed rather than
                // asserting a condition this line never checked.
                stream
                    .tree
                    .add_node(user_id, bottom_id, sponsor_id, timestamp)
                    .map_err(|e| StreamlineError::TreeError(e.to_string()))?;
                let parent_depth = stream
                    .tree
                    .get_parent(user_id)
                    .expect("just added")
                    .expect("has parent")
                    .depth;
                parent_depth as usize + 1
            }
            None => {
                stream
                    .tree
                    .add_root(user_id, timestamp)
                    .map_err(|e| StreamlineError::TreeError(e.to_string()))?;
                0
            }
        };

        stream.bottom = Some(user_id);
        self.true_sponsors.insert(user_id, sponsor_id);
        self.user_streams
            .entry(user_id)
            .or_default()
            .push(target_stream_id);

        Ok(AddMemberResult {
            stream_id: target_stream_id,
            position,
        })
    }

    /// Seat the first member of an engine that holds no member.
    fn bootstrap_first_member(
        &mut self,
        user_id: Uuid,
        _sponsor_id: Uuid,
        timestamp: i64,
    ) -> Result<AddMemberResult, StreamlineError> {
        let stream_id = match self.streams.get_mut(&1) {
            Some(stream) => {
                stream
                    .tree
                    .add_root(user_id, timestamp)
                    .expect("empty tree has no root");
                stream.owner_id = user_id;
                stream.bottom = Some(user_id);
                self.stream_owners.entry(user_id).or_default().push(1);
                self.user_streams.entry(user_id).or_default().push(1);
                1
            }
            // Stream 1 is gone. Allocate a new id rather than recreate it.
            None => {
                self.require_stream_ids(1)?;
                self.create_stream(user_id, timestamp)
            }
        };

        Ok(AddMemberResult {
            stream_id,
            position: 0,
        })
    }

    /// Raises a user's stream allowance on promotion.
    pub fn expand_streams(
        &mut self,
        user_id: Uuid,
        total_allowed: u32,
        timestamp: i64,
    ) -> Result<ExpansionResult, StreamlineError> {
        self.settings()?;
        require_allowance_within_limit(total_allowed)?;
        if !self.user_streams.contains_key(&user_id) && !self.stream_owners.contains_key(&user_id) {
            return Err(StreamlineError::MemberNotFound(user_id));
        }

        let (unfrozen, new_stream_ids) = self.raise_allowance(user_id, total_allowed, timestamp)?;
        Ok(ExpansionResult {
            new_stream_ids,
            unfrozen,
        })
    }

    /// Applies a rank change to the owner's stream allowance.
    pub fn update_stream_allowance(
        &mut self,
        user_id: Uuid,
        total_allowed: u32,
        timestamp: i64,
    ) -> Result<FreezeResult, StreamlineError> {
        let freeze_on_demotion = self.settings()?.freeze_on_demotion;
        require_allowance_within_limit(total_allowed)?;
        if !self.stream_owners.contains_key(&user_id) {
            return Err(StreamlineError::NoOwnedStreams(user_id));
        }
        let counted = self.seats_counted_toward_allowance(user_id);
        let mut result = FreezeResult {
            frozen: Vec::new(),
            unfrozen: Vec::new(),
            created: Vec::new(),
        };
        if total_allowed < counted {
            if freeze_on_demotion == FreezeOnDemotion::FreezeOwner {
                let excess = (counted - total_allowed) as usize;
                let newest_first: Vec<u32> = self
                    .owned_streams_oldest_first(user_id)
                    .into_iter()
                    .rev()
                    .filter(|&(_, frozen)| !frozen)
                    .map(|(id, _)| id)
                    .take(excess)
                    .collect();
                for id in newest_first {
                    if let Some(stream) = self.streams.get_mut(&id) {
                        stream.frozen = true;
                        result.frozen.push(id);
                    }
                }
            }
        } else if total_allowed > counted {
            let (unfrozen, created) = self.raise_allowance(user_id, total_allowed, timestamp)?;
            result.unfrozen = unfrozen;
            result.created = created;
        }
        Ok(result)
    }

    /// Creates a new stream with its owner seated as the top member.
    pub(crate) fn create_stream(&mut self, owner_id: Uuid, timestamp: i64) -> u32 {
        let id = self.next_stream_id;
        self.next_stream_id += 1;
        let mut tree = UnilevelTree::new();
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

    /// The owner's streams, oldest first by `(created_at, id)`, with each one's frozen flag.
    fn owned_streams_oldest_first(&self, owner: Uuid) -> Vec<(u32, bool)> {
        let mut owned: Vec<(i64, u32, bool)> = self
            .stream_owners
            .get(&owner)
            .into_iter()
            .flatten()
            .filter_map(|id| self.streams.get(id).map(|s| (s.created_at, s.id, s.frozen)))
            .collect();
        owned.sort_unstable_by_key(|&(created_at, id, _)| (created_at, id));
        owned
            .into_iter()
            .map(|(_, id, frozen)| (id, frozen))
            .collect()
    }

    /// How many of the member's seats count toward their allowance.
    fn seats_counted_toward_allowance(&self, user_id: Uuid) -> u32 {
        self.user_streams
            .get(&user_id)
            .into_iter()
            .flatten()
            .filter_map(|id| self.streams.get(id))
            .filter(|stream| !stream.withholds(user_id))
            .count() as u32
    }

    /// Raises the owner's allowance to `total_allowed`, returning the unfrozen and created ids.
    fn raise_allowance(
        &mut self,
        owner: Uuid,
        total_allowed: u32,
        timestamp: i64,
    ) -> Result<(Vec<u32>, Vec<u32>), StreamlineError> {
        let missing = total_allowed.saturating_sub(self.seats_counted_toward_allowance(owner));
        let unfrozen: Vec<u32> = self
            .owned_streams_oldest_first(owner)
            .into_iter()
            .filter(|&(_, frozen)| frozen)
            .map(|(id, _)| id)
            .take(missing as usize)
            .collect();
        let to_create = missing - unfrozen.len() as u32;
        // Refuse before the first change, so a refused raise leaves the engine as it was.
        self.require_stream_ids(to_create)?;

        for id in &unfrozen {
            if let Some(stream) = self.streams.get_mut(id) {
                stream.frozen = false;
            }
        }
        let created = (0..to_create)
            .map(|_| self.create_stream(owner, timestamp))
            .collect();
        Ok((unfrozen, created))
    }

    /// Refuses when fewer than `needed` stream ids are left.
    fn require_stream_ids(&self, needed: u32) -> Result<(), StreamlineError> {
        let left = (u32::MAX - 1).saturating_sub(self.next_stream_id);
        if needed > left {
            return Err(StreamlineError::StreamIdsExhausted { needed, left });
        }
        Ok(())
    }

    /// Rolls the true-sponsor record up past the members in `gone`.
    fn roll_up_true_sponsors(&mut self, gone: &HashSet<Uuid>) {
        let mut resolved: HashMap<Uuid, Option<Uuid>> = HashMap::new();
        let orphaned: Vec<(Uuid, Uuid)> = self
            .true_sponsors
            .iter()
            .filter(|(user, sponsor)| !gone.contains(user) && gone.contains(sponsor))
            .map(|(user, sponsor)| (*user, *sponsor))
            .collect();
        for (user, sponsor) in orphaned {
            match self.nearest_survivor(sponsor, gone, &mut resolved) {
                Some(heir) => {
                    self.true_sponsors.insert(user, heir);
                }
                None => {
                    self.true_sponsors.remove(&user);
                }
            }
        }
        self.true_sponsors.retain(|user, _| !gone.contains(user));
    }

    /// Settles a stream whose owner has left.
    fn release_owned_stream(&mut self, stream_id: u32) {
        let Some(stream) = self.streams.get_mut(&stream_id) else {
            return;
        };
        if stream.tree.user_ids().is_empty() {
            self.streams.remove(&stream_id);
        } else {
            stream.owner_id = Uuid::nil();
            stream.frozen = false;
        }
    }

    /// Follows true sponsors up from `start` to the first person not in `gone`.
    fn nearest_survivor(
        &self,
        start: Uuid,
        gone: &HashSet<Uuid>,
        resolved: &mut HashMap<Uuid, Option<Uuid>>,
    ) -> Option<Uuid> {
        let mut path = Vec::new();
        let mut seen = HashSet::new();
        let mut current = start;
        let answer = loop {
            if !gone.contains(&current) {
                break Some(current);
            }
            if let Some(&known) = resolved.get(&current) {
                break known;
            }
            path.push(current);
            seen.insert(current);
            match self.true_sponsors.get(&current) {
                // A loop in the record has no survivor on it.
                Some(&next) if !seen.contains(&next) => current = next,
                _ => break None,
            }
        };
        for member in path {
            resolved.insert(member, answer);
        }
        answer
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

    /// Returns the lowest member no join order can place, given every stream
    /// parent link and every true sponsor as "joined before".
    fn lowest_outside_a_join_order(&self) -> Option<Uuid> {
        let mut later: HashMap<Uuid, Vec<Uuid>> = HashMap::new();
        let mut waiting: HashMap<Uuid, usize> =
            self.user_streams.keys().map(|&user| (user, 0)).collect();
        let mut link = |earlier: Uuid, user: Uuid| {
            later.entry(earlier).or_default().push(user);
            *waiting.entry(user).or_default() += 1;
        };
        for stream in self.streams.values() {
            let nodes = &stream.tree.arena().nodes;
            for user in stream.tree.user_ids() {
                let slot = stream.tree.arena().index[&user];
                if let Some(parent) = nodes[slot.0].parent {
                    link(nodes[parent.0].user_id, user);
                }
            }
        }
        for (&user, &sponsor) in &self.true_sponsors {
            link(sponsor, user);
        }

        let mut ready: Vec<Uuid> = waiting
            .iter()
            .filter(|&(_, &count)| count == 0)
            .map(|(&user, _)| user)
            .collect();
        while let Some(user) = ready.pop() {
            waiting.remove(&user);
            for next in later.remove(&user).unwrap_or_default() {
                let count = waiting.get_mut(&next).expect("counted when linked");
                *count -= 1;
                if *count == 0 {
                    ready.push(next);
                }
            }
        }
        waiting.into_keys().min()
    }

    /// The streams a sponsor's next recruit may join, in the sponsor's seat order.
    fn placement_candidates(&self, sponsor_id: Uuid) -> Vec<u32> {
        self.user_streams
            .get(&sponsor_id)
            .into_iter()
            .flatten()
            .copied()
            .filter(|id| {
                self.streams
                    .get(id)
                    .is_some_and(|s| !s.withholds(sponsor_id))
            })
            .collect()
    }

    /// Determines which stream a new member should be placed in.
    fn find_placement_stream(
        &self,
        sponsor_id: Uuid,
        stream_id_override: Option<u32>,
    ) -> Result<u32, StreamlineError> {
        let settings = self.settings()?;
        let candidates = self.placement_candidates(sponsor_id);

        if let Some(override_id) = stream_id_override {
            if !settings.enrollment_stream_choice {
                return Err(StreamlineError::StreamChoiceNotAllowed);
            }
            let stream = self
                .streams
                .get(&override_id)
                .ok_or(StreamlineError::StreamNotFound(override_id))?;
            if stream.withholds(sponsor_id) {
                return Err(StreamlineError::StreamFrozen(override_id));
            }
            if !candidates.contains(&override_id) {
                return Err(StreamlineError::SponsorNotInStream(sponsor_id, override_id));
            }
            return Ok(override_id);
        }

        match settings.assignment_mode {
            StreamAssignmentMode::SponsorStream => candidates.first().copied(),
            // min_by_key keeps the first of equal minimums, so a tie goes to the earlier seat.
            StreamAssignmentMode::RoundRobin => candidates
                .iter()
                .copied()
                .min_by_key(|id| self.streams[id].tree.user_ids().len()),
        }
        .ok_or(StreamlineError::NoStreamsAvailable)
    }
}

/// Refuses an allowance above the limit.
fn require_allowance_within_limit(total_allowed: u32) -> Result<(), StreamlineError> {
    if total_allowed > MAX_STREAM_ALLOWANCE {
        return Err(StreamlineError::AllowanceAboveLimit {
            total_allowed,
            limit: MAX_STREAM_ALLOWANCE,
        });
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    fn default_config() -> StreamlineConfig {
        StreamlineConfig {
            assignment_mode: StreamAssignmentMode::SponsorStream,
            enrollment_stream_choice: false,
            freeze_on_demotion: FreezeOnDemotion::FreezeOwner,
        }
    }

    fn choice_config() -> StreamlineConfig {
        StreamlineConfig {
            assignment_mode: StreamAssignmentMode::SponsorStream,
            enrollment_stream_choice: true,
            freeze_on_demotion: FreezeOnDemotion::FreezeOwner,
        }
    }

    fn round_robin_config() -> StreamlineConfig {
        StreamlineConfig {
            assignment_mode: StreamAssignmentMode::RoundRobin,
            enrollment_stream_choice: false,
            freeze_on_demotion: FreezeOnDemotion::FreezeOwner,
        }
    }

    fn test_uuid(n: u128) -> Uuid {
        Uuid::from_u128(n)
    }

    fn seeded_streamline() -> StreamlineEngine {
        let mut engine = StreamlineEngine::new(default_config(), 1000);
        engine
            .add_member(test_uuid(1), test_uuid(99), 1000, None)
            .unwrap();
        engine
    }

    #[test]
    fn add_member_refuses_a_nil_user_id_on_an_empty_engine_and_changes_nothing() {
        let mut engine = StreamlineEngine::new(default_config(), 1000);
        let before = serde_json::to_string(&engine).unwrap();
        let owners_before = engine.stream_owners.clone();

        assert!(matches!(
            engine.add_member(Uuid::nil(), test_uuid(99), 1000, None),
            Err(StreamlineError::NilUserId)
        ));
        assert_eq!(engine.stream_owners, owners_before);
        assert!(engine.streams[&1].tree.user_ids().is_empty());
        assert_eq!(serde_json::to_string(&engine).unwrap(), before);
    }

    #[test]
    fn add_member_refuses_a_nil_user_id_on_a_seeded_engine_and_changes_nothing() {
        let mut engine = seeded_streamline();
        let before = serde_json::to_string(&engine).unwrap();
        let owners_before = engine.stream_owners.clone();

        assert!(matches!(
            engine.add_member(Uuid::nil(), test_uuid(1), 2000, None),
            Err(StreamlineError::NilUserId)
        ));
        assert_eq!(engine.stream_owners, owners_before);
        assert_eq!(serde_json::to_string(&engine).unwrap(), before);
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
            let base = engine.streams.get(&1).unwrap();
            let (owner, created) = (base.owner_id, base.created_at);
            for key in [8u32, 9u32] {
                let mut s = StreamlineEngine::new(default_config(), created);
                let mut stream = s.streams.remove(&1).unwrap();
                stream.id = key;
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
        // contains_member reads the index alone, so an empty entry made it
        // answer true for a user no tree holds, and add_member then refused
        // that user permanently.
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
            let mut engine = StreamlineEngine::new(default_config(), 1000);
            engine
                .add_member(test_uuid(1), test_uuid(99), 1000, None)
                .unwrap();
            engine
                .add_member(test_uuid(2), test_uuid(1), 1001, None)
                .unwrap();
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
        let mut engine = StreamlineEngine::new(default_config(), 1000);
        engine
            .add_member(test_uuid(1), test_uuid(99), 1000, None)
            .unwrap();
        engine
            .add_member(test_uuid(2), test_uuid(1), 1001, None)
            .unwrap();
        engine.remove_member(test_uuid(1), 1002).unwrap();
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
        let mut engine = seeded_streamline();
        engine.expand_streams(test_uuid(1), 2, 1001).unwrap();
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
            let mut engine = seeded_streamline();
            engine.expand_streams(test_uuid(1), 3, 1001).unwrap();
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
        stream.tree = UnilevelTree::new();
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
            let mut engine = seeded_streamline();
            engine.expand_streams(test_uuid(1), 4, 1001).unwrap();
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
    fn validate_restored_accepts_an_empty_stream_with_the_nil_owner() {
        let engine = StreamlineEngine::new(default_config(), 1000);

        let stream = engine.get_stream(1).unwrap();
        assert!(stream.owner_id.is_nil());
        assert!(stream.tree.user_ids().is_empty());
        assert_eq!(engine.validate_restored(), Ok(()));
    }

    #[test]
    fn validate_restored_accepts_an_engine_every_member_left() {
        let mut engine = chain_of(&[(2, 1)]);
        engine.remove_member(test_uuid(2), 1010).unwrap();
        engine.remove_member(test_uuid(1), 1011).unwrap();

        assert!(engine.list_streams().is_empty());
        assert_eq!(engine.validate_restored(), Ok(()));
    }

    fn empty_ownerless_stream(id: u32) -> Stream {
        Stream {
            id,
            tree: UnilevelTree::new(),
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
        let mut engine = StreamlineEngine::new(default_config(), 1000);
        engine.streams.insert(2, empty_ownerless_stream(2));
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
    fn validate_restored_rejects_a_lone_empty_ownerless_stream_other_than_stream_one() {
        let mut engine = StreamlineEngine::new(default_config(), 1000);
        engine.streams.clear();
        engine.streams.insert(7, empty_ownerless_stream(7));
        engine.next_stream_id = 8;

        assert_eq!(
            engine.validate_restored(),
            Err(SnapshotConsistencyError::EmptyOwnerlessStream {
                stream_id: 7,
                stream_count: 1,
                member_count: 0,
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_lone_frozen_empty_stream() {
        let mut engine = StreamlineEngine::new(default_config(), 1000);
        engine.streams.get_mut(&1).unwrap().frozen = true;

        assert_eq!(
            engine.validate_restored(),
            Err(SnapshotConsistencyError::EmptyOwnerlessStream {
                stream_id: 1,
                stream_count: 1,
                member_count: 0,
            })
        );
    }

    /// Seats `user` below `parent` at the bottom of stream `id`.
    fn seat_below(engine: &mut StreamlineEngine, id: u32, user: u128, parent: u128) {
        let stream = engine.streams.get_mut(&id).unwrap();
        stream
            .tree
            .add_node(test_uuid(user), test_uuid(parent), test_uuid(parent), 2000)
            .unwrap();
        stream.bottom = Some(test_uuid(user));
        engine
            .user_streams
            .get_mut(&test_uuid(user))
            .unwrap()
            .push(id);
    }

    /// Member 1 at the top of stream 1, member 2 below them, and stream 2
    /// earned by member 2.
    fn two_with_an_earned_stream() -> StreamlineEngine {
        let mut engine = StreamlineEngine::new(choice_config(), 1000);
        engine
            .add_member(test_uuid(1), test_uuid(99), 1000, None)
            .unwrap();
        engine
            .add_member(test_uuid(2), test_uuid(1), 1001, None)
            .unwrap();
        engine.expand_streams(test_uuid(2), 2, 1002).unwrap();
        engine
    }

    #[test]
    fn validate_restored_rejects_a_member_below_their_own_grand_recruit() {
        for _ in 0..64 {
            let mut engine = StreamlineEngine::new(choice_config(), 1000);
            engine
                .add_member(test_uuid(1), test_uuid(99), 1000, None)
                .unwrap();
            engine
                .add_member(test_uuid(2), test_uuid(1), 1001, None)
                .unwrap();
            engine
                .add_member(test_uuid(3), test_uuid(2), 1002, None)
                .unwrap();
            engine.expand_streams(test_uuid(3), 2, 1003).unwrap();
            seat_below(&mut engine, 2, 1, 3);

            assert_eq!(
                engine.validate_restored(),
                Err(SnapshotConsistencyError::JoinOrderCycle {
                    user_id: test_uuid(1),
                })
            );
        }
    }

    #[test]
    fn validate_restored_rejects_two_members_each_above_the_other() {
        for _ in 0..64 {
            let mut engine = two_with_an_earned_stream();
            seat_below(&mut engine, 2, 1, 2);
            engine.true_sponsors.clear();

            assert_eq!(
                engine.validate_restored(),
                Err(SnapshotConsistencyError::JoinOrderCycle {
                    user_id: test_uuid(1),
                })
            );
        }
    }

    #[test]
    fn validate_restored_rejects_a_join_order_cycle_closed_by_a_true_sponsor() {
        for _ in 0..64 {
            let mut engine = two_with_an_earned_stream();
            engine
                .add_member(test_uuid(3), test_uuid(2), 1003, Some(2))
                .unwrap();
            engine.true_sponsors.clear();
            engine.true_sponsors.insert(test_uuid(1), test_uuid(3));

            assert_eq!(
                engine.validate_restored(),
                Err(SnapshotConsistencyError::JoinOrderCycle {
                    user_id: test_uuid(1),
                })
            );
        }
    }

    #[test]
    fn validate_restored_refuses_a_true_sponsor_at_their_recruits_depth_as_a_branch() {
        let mut engine = chain_of(&[(2, 1)]);
        let stream = engine.streams.get_mut(&1).unwrap();
        stream
            .tree
            .add_node(test_uuid(3), test_uuid(1), test_uuid(1), 1002)
            .unwrap();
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
                stream
                    .tree
                    .add_node(test_uuid(user), test_uuid(parent), test_uuid(parent), 1010)
                    .unwrap();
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
            let mut engine = StreamlineEngine::new(default_config(), 1000);
            engine.stream_owners.insert(Uuid::nil(), streams);

            assert_eq!(
                engine.validate_restored(),
                Err(SnapshotConsistencyError::StreamOwnersKeyNil)
            );
        }
    }

    #[test]
    fn validate_restored_rejects_a_true_sponsor_below_their_recruit() {
        for _ in 0..64 {
            let mut engine = chain_of(&[(2, 1), (3, 1), (4, 1), (5, 1)]);
            engine.true_sponsors.insert(test_uuid(3), test_uuid(5));
            engine.true_sponsors.insert(test_uuid(2), test_uuid(4));

            assert_eq!(
                engine.validate_restored(),
                Err(SnapshotConsistencyError::TrueSponsorBelowMember {
                    user_id: test_uuid(2),
                    sponsor_id: test_uuid(4),
                    stream_id: 1,
                    depth: 1,
                    sponsor_depth: 3,
                })
            );
        }
    }

    #[test]
    fn validate_restored_accepts_a_true_sponsor_in_another_stream() {
        let mut engine = StreamlineEngine::new(choice_config(), 1000);
        engine
            .add_member(test_uuid(1), test_uuid(99), 1000, None)
            .unwrap();
        engine
            .add_member(test_uuid(2), test_uuid(1), 1001, None)
            .unwrap();
        let earned = *engine
            .expand_streams(test_uuid(2), 2, 1002)
            .unwrap()
            .new_stream_ids
            .first()
            .expect("the expansion creates a stream");
        engine
            .add_member(test_uuid(3), test_uuid(2), 1003, Some(earned))
            .unwrap();
        engine.remove_member(test_uuid(2), 1004).unwrap();

        assert_eq!(engine.true_sponsor(test_uuid(3)), Some(test_uuid(1)));
        assert!(
            !engine
                .get_stream(earned)
                .unwrap()
                .tree
                .contains(test_uuid(1))
        );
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
    fn a_removal_that_empties_an_ownerless_stream_deletes_it() {
        let mut engine = chain_of(&[(2, 1)]);
        engine.remove_member(test_uuid(1), 1010).unwrap();
        assert!(engine.get_stream(1).unwrap().owner_id.is_nil());

        let result = engine.remove_member(test_uuid(2), 1011).unwrap();

        assert_eq!(result.removed_from, vec![1]);
        assert!(engine.get_stream(1).is_none());
        assert!(engine.list_streams().is_empty());
        assert_eq!(engine.validate_restored(), Ok(()));

        let placed = engine
            .add_member(test_uuid(3), test_uuid(99), 1012, None)
            .unwrap();
        assert_eq!((placed.stream_id, placed.position), (2, 0));
        assert_eq!(engine.validate_restored(), Ok(()));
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
        let mut engine = chain_of(&[(2, 1)]);
        engine.remove_member(test_uuid(1), 1001).unwrap();
        assert!(engine.get_stream(1).unwrap().owner_id.is_nil());

        assert_eq!(engine.validate_restored(), Ok(()));
    }

    /// Moves slot 2's sponsor from slot 0 to slot 3 in the named stream's arena.
    fn sponsor_three_from_four(json: &mut serde_json::Value, stream: &str) {
        let nodes = &mut json["streams"][stream]["tree"]["arena"]["nodes"];
        nodes[2]["sponsor"] = serde_json::json!(3);
        nodes[0]["sponsored"] = serde_json::json!([1, 3]);
        nodes[3]["sponsored"] = serde_json::json!([2]);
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

    #[test]
    fn validate_restored_rejects_a_recruit_whose_sponsor_sits_below_it() {
        let engine = chain_of(&[(2, 1), (3, 2), (4, 2)]);
        let mut json = serde_json::to_value(&engine).unwrap();
        // Slot 2's sponsor moves from slot 1 to slot 3.
        let nodes = &mut json["streams"]["1"]["tree"]["arena"]["nodes"];
        nodes[2]["sponsor"] = serde_json::json!(3);
        nodes[1]["sponsored"] = serde_json::json!([3]);
        nodes[3]["sponsored"] = serde_json::json!([2]);
        let restored: StreamlineEngine = serde_json::from_value(json).unwrap();

        assert_eq!(
            restored.validate_restored(),
            Err(SnapshotConsistencyError::SponsorNotAboveMember {
                stream_id: 1,
                user_id: test_uuid(3),
                depth: 2,
                sponsor_id: test_uuid(4),
                sponsor_depth: 3,
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_member_sponsored_from_the_bottom_of_the_stream() {
        let engine = chain_of(&[(5, 1), (2, 1), (3, 2), (4, 1)]);
        let mut json = serde_json::to_value(&engine).unwrap();
        // Slot 1's sponsor moves from slot 0 to slot 4.
        let nodes = &mut json["streams"]["1"]["tree"]["arena"]["nodes"];
        nodes[1]["sponsor"] = serde_json::json!(4);
        nodes[0]["sponsored"] = serde_json::json!([2, 4]);
        nodes[4]["sponsored"] = serde_json::json!([1]);
        let restored: StreamlineEngine = serde_json::from_value(json).unwrap();

        assert_eq!(
            restored.validate_restored(),
            Err(SnapshotConsistencyError::SponsorNotAboveMember {
                stream_id: 1,
                user_id: test_uuid(5),
                depth: 1,
                sponsor_id: test_uuid(4),
                sponsor_depth: 4,
            })
        );
    }

    #[test]
    fn validate_restored_rejects_a_sponsor_below_when_the_rest_name_the_root() {
        let engine = chain_of(&[(2, 1), (3, 1), (4, 1)]);
        let mut json = serde_json::to_value(&engine).unwrap();
        sponsor_three_from_four(&mut json, "1");
        let restored: StreamlineEngine = serde_json::from_value(json).unwrap();

        assert_eq!(
            restored.validate_restored(),
            Err(SnapshotConsistencyError::SponsorNotAboveMember {
                stream_id: 1,
                user_id: test_uuid(3),
                depth: 2,
                sponsor_id: test_uuid(4),
                sponsor_depth: 3,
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
    fn validate_restored_names_the_lowest_stream_with_a_sponsor_below() {
        for _ in 0..64 {
            let engine = chain_of(&[(2, 1), (3, 1), (4, 1)]);
            let mut json = serde_json::to_value(&engine).unwrap();
            copy_stream_one(&mut json);
            sponsor_three_from_four(&mut json, "1");
            sponsor_three_from_four(&mut json, "2");
            let restored: StreamlineEngine = serde_json::from_value(json).unwrap();

            assert_eq!(
                restored.validate_restored(),
                Err(SnapshotConsistencyError::SponsorNotAboveMember {
                    stream_id: 1,
                    user_id: test_uuid(3),
                    depth: 2,
                    sponsor_id: test_uuid(4),
                    sponsor_depth: 3,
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
        let stream = engine.streams.get_mut(&id).unwrap();
        stream
            .tree
            .add_node(test_uuid(2), test_uuid(1), test_uuid(1), 1011)
            .unwrap();
        stream.bottom = Some(test_uuid(2));
        engine.user_streams.get_mut(&test_uuid(2)).unwrap().push(id);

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
    fn expand_streams_seats_the_owner_at_the_top_of_each_new_stream() {
        let mut engine = seeded_streamline();

        let result = engine.expand_streams(test_uuid(1), 3, 1001).unwrap();

        assert_eq!(result.new_stream_ids, vec![2, 3]);
        for id in [2, 3] {
            assert_eq!(chain(&engine, id), ids(&[1]));
            assert_eq!(engine.get_stream(id).unwrap().bottom, Some(test_uuid(1)));
        }
        let positions: Vec<(u32, usize)> = engine
            .get_member_info(test_uuid(1))
            .unwrap()
            .streams
            .iter()
            .map(|p| (p.stream_id, p.position))
            .collect();
        assert_eq!(positions, vec![(1, 0), (2, 0), (3, 0)]);
        assert_eq!(engine.validate_restored(), Ok(()));
    }

    #[test]
    fn update_stream_allowance_seats_the_owner_in_a_stream_it_creates() {
        let mut engine = seeded_streamline();

        let result = engine
            .update_stream_allowance(test_uuid(1), 2, 1001)
            .unwrap();

        assert_eq!(result.created, vec![2]);
        assert_eq!(chain(&engine, 2), ids(&[1]));
        let info = engine.get_member_info(test_uuid(1)).unwrap();
        assert!(
            info.streams
                .iter()
                .any(|p| p.stream_id == 2 && p.position == 0)
        );
        assert_eq!(engine.validate_restored(), Ok(()));
    }

    #[test]
    fn an_earned_stream_takes_a_second_recruit_under_round_robin() {
        let mut engine = StreamlineEngine::new(round_robin_config(), 1000);
        let owner = test_uuid(1);
        engine.add_member(owner, test_uuid(99), 1000, None).unwrap();
        engine.expand_streams(owner, 2, 1001).unwrap();

        let placed: Vec<u32> = (2..=5u128)
            .map(|n| {
                engine
                    .add_member(test_uuid(n), owner, 1000 + n as i64, None)
                    .unwrap()
                    .stream_id
            })
            .collect();

        assert_eq!(placed, vec![1, 2, 1, 2]);
        assert_eq!(chain(&engine, 1), ids(&[1, 2, 4]));
        assert_eq!(chain(&engine, 2), ids(&[1, 3, 5]));
        assert_eq!(sponsor_on(&engine, 2, test_uuid(3)), Some(owner));
        assert_eq!(sponsor_on(&engine, 2, test_uuid(5)), Some(owner));
        assert_eq!(engine.validate_restored(), Ok(()));
    }

    #[test]
    fn an_earned_stream_takes_many_named_recruits() {
        let mut engine = StreamlineEngine::new(choice_config(), 1000);
        let owner = test_uuid(1);
        engine.add_member(owner, test_uuid(99), 1000, None).unwrap();
        engine.expand_streams(owner, 2, 1001).unwrap();

        for n in 2..=4u128 {
            let result = engine
                .add_member(test_uuid(n), owner, 1000 + n as i64, Some(2))
                .unwrap();
            assert_eq!((result.stream_id, result.position), (2, n as usize - 1));
            assert_eq!(sponsor_on(&engine, 2, test_uuid(n)), Some(owner));
        }

        assert_eq!(chain(&engine, 2), ids(&[1, 2, 3, 4]));
        assert_eq!(engine.validate_restored(), Ok(()));
    }

    #[test]
    fn an_owners_earned_stream_with_members_continues_with_no_owner() {
        let mut engine = StreamlineEngine::new(choice_config(), 1000);
        let (s, a, b) = (test_uuid(1), test_uuid(2), test_uuid(3));
        engine.add_member(s, test_uuid(99), 1000, None).unwrap();
        engine.add_member(a, s, 1001, None).unwrap();
        let earned = *engine
            .expand_streams(a, 2, 1002)
            .unwrap()
            .new_stream_ids
            .first()
            .expect("the expansion creates a stream");
        engine.add_member(b, a, 1003, Some(earned)).unwrap();

        engine.remove_member(a, 1004).unwrap();

        let stream = engine.get_stream(earned).unwrap();
        assert!(stream.owner_id.is_nil());
        assert_eq!(chain(&engine, earned), vec![b]);
        assert!(!engine.stream_owners.contains_key(&a));
        assert!(!engine.stream_owners.contains_key(&b));
        assert_eq!(engine.validate_restored(), Ok(()));
    }

    #[test]
    fn an_owners_stream_left_empty_by_their_exit_is_deleted() {
        let mut engine = chain_of(&[(2, 1)]);
        let earned = *engine
            .expand_streams(test_uuid(2), 2, 1010)
            .unwrap()
            .new_stream_ids
            .first()
            .expect("the expansion creates a stream");

        engine.remove_member(test_uuid(2), 1011).unwrap();

        assert!(engine.get_stream(earned).is_none());
        assert_eq!(engine.validate_restored(), Ok(()));
    }

    #[test]
    fn the_first_members_exit_leaves_stream_one_with_no_owner() {
        let mut engine = chain_of(&[(2, 1)]);

        engine.remove_member(test_uuid(1), 1010).unwrap();

        assert!(engine.get_stream(1).unwrap().owner_id.is_nil());
        assert_eq!(chain(&engine, 1), ids(&[2]));
        assert!(engine.stream_owners.is_empty());
    }

    #[test]
    fn the_sole_members_exit_deletes_stream_one_and_the_next_member_starts_a_new_stream() {
        let mut engine = seeded_streamline();

        engine.remove_member(test_uuid(1), 1010).unwrap();

        assert!(engine.get_stream(1).is_none());
        let result = engine
            .add_member(test_uuid(2), test_uuid(99), 1011, None)
            .unwrap();
        assert_eq!((result.stream_id, result.position), (2, 0));
        assert_eq!(engine.get_stream(2).unwrap().owner_id, test_uuid(2));
        assert_eq!(engine.validate_restored(), Ok(()));
    }

    #[test]
    fn update_stream_allowance_refuses_a_member_who_owns_no_stream() {
        let mut engine = chain_of(&[(2, 1)]);
        let refused = Err(StreamlineError::NoOwnedStreams(test_uuid(2)));

        let with_owner = engine.update_stream_allowance(test_uuid(2), 2, 1010);
        assert_eq!(with_owner.map(|_| ()), refused);

        engine.remove_member(test_uuid(1), 1011).unwrap();
        let after_owner_left = engine.update_stream_allowance(test_uuid(2), 2, 1012);
        assert_eq!(after_owner_left.map(|_| ()), refused);
    }

    #[test]
    fn a_batch_roll_up_resolves_shared_and_looping_chains() {
        let mut engine = seeded_streamline();
        let id = test_uuid;
        // 2 -> 3 -> 4 -> 1 survives at the top. 5 and 6 both hang off 2.
        // 7 and 8 sponsor each other. 9 hangs off that loop. 11 hangs off 10,
        // who has no entry.
        for (user, sponsor) in [
            (2, 3),
            (3, 4),
            (4, 1),
            (5, 2),
            (6, 2),
            (7, 8),
            (8, 7),
            (9, 7),
            (11, 10),
        ] {
            engine.true_sponsors.insert(id(user), id(sponsor));
        }
        let gone: HashSet<Uuid> = [2, 3, 4, 7, 8, 10].map(id).into_iter().collect();

        engine.roll_up_true_sponsors(&gone);

        assert_eq!(engine.true_sponsor(id(5)), Some(id(1)));
        assert_eq!(engine.true_sponsor(id(6)), Some(id(1)));
        assert_eq!(engine.true_sponsor(id(9)), None);
        assert_eq!(engine.true_sponsor(id(11)), None);
        let mut keys: Vec<Uuid> = engine.true_sponsors.keys().copied().collect();
        keys.sort();
        assert_eq!(keys, vec![id(5), id(6)]);
    }

    #[test]
    fn bootstrap_first_member() {
        let mut engine = StreamlineEngine::new(default_config(), 1000);
        let result = engine
            .add_member(test_uuid(1), test_uuid(99), 1000, None)
            .unwrap();
        assert_eq!(result.stream_id, 1);
        assert_eq!(result.position, 0);
        assert!(engine.contains_member(test_uuid(1)));
        // First member owns stream 1.
        let stream = engine.get_stream(1).unwrap();
        assert_eq!(stream.owner_id, test_uuid(1));
    }

    #[test]
    fn add_second_member_sponsor_stream() {
        let mut engine = StreamlineEngine::new(default_config(), 1000);
        engine
            .add_member(test_uuid(1), test_uuid(99), 1000, None)
            .unwrap();
        let result = engine
            .add_member(test_uuid(2), test_uuid(1), 1001, None)
            .unwrap();
        assert_eq!(result.stream_id, 1);
        assert_eq!(result.position, 1);
    }

    #[test]
    fn each_member_sponsoring_the_next_fills_one_stream() {
        for config in [default_config(), round_robin_config()] {
            let mut engine = StreamlineEngine::new(config, 1000);
            engine
                .add_member(test_uuid(1), test_uuid(99), 1000, None)
                .unwrap();
            for n in 2..=5u128 {
                let result = engine
                    .add_member(test_uuid(n), test_uuid(n - 1), 1000 + n as i64, None)
                    .unwrap();
                assert_eq!(result.stream_id, 1);
                assert_eq!(result.position, n as usize - 1);

                let tree = &engine.get_stream(1).unwrap().tree;
                let sponsor = tree.get_sponsor(test_uuid(n)).unwrap().unwrap();
                assert_eq!(sponsor.user_id, test_uuid(n - 1));
            }
        }
    }

    /// Seats member 2 in stream 2, which member 1 owns.
    fn member_two_seated_in_stream_two(assignment_mode: StreamAssignmentMode) -> StreamlineEngine {
        let config = StreamlineConfig {
            assignment_mode,
            ..choice_config()
        };
        let mut engine = StreamlineEngine::new(config, 1000);
        engine
            .add_member(test_uuid(1), test_uuid(99), 1000, None)
            .unwrap();
        engine.expand_streams(test_uuid(1), 2, 1001).unwrap();
        engine
            .add_member(test_uuid(2), test_uuid(1), 1002, Some(2))
            .unwrap();
        engine
    }

    #[test]
    fn a_recruit_joins_the_stream_the_sponsor_sits_in() {
        for mode in [
            StreamAssignmentMode::SponsorStream,
            StreamAssignmentMode::RoundRobin,
        ] {
            let mut engine = member_two_seated_in_stream_two(mode);

            let result = engine
                .add_member(test_uuid(3), test_uuid(2), 1003, None)
                .unwrap();

            assert_eq!(result.stream_id, 2);
            assert_eq!(result.position, 2);
        }
    }

    #[test]
    fn a_non_owner_seated_only_in_a_frozen_stream_recruits_into_it() {
        for mode in [
            StreamAssignmentMode::SponsorStream,
            StreamAssignmentMode::RoundRobin,
        ] {
            let mut engine = member_two_seated_in_stream_two(mode);
            engine
                .update_stream_allowance(test_uuid(1), 1, 2000)
                .unwrap();
            assert!(engine.get_stream(2).unwrap().frozen);

            let result = engine
                .add_member(test_uuid(3), test_uuid(2), 2001, None)
                .unwrap();

            assert_eq!((result.stream_id, result.position), (2, 2));
        }
    }

    #[test]
    fn a_non_owner_names_a_frozen_stream_by_override() {
        let mut engine = member_two_seated_in_stream_two(StreamAssignmentMode::SponsorStream);
        engine
            .update_stream_allowance(test_uuid(1), 1, 2000)
            .unwrap();
        assert!(engine.get_stream(2).unwrap().frozen);

        let result = engine
            .add_member(test_uuid(3), test_uuid(2), 2001, Some(2))
            .unwrap();

        assert_eq!((result.stream_id, result.position), (2, 2));
    }

    #[test]
    fn a_round_robin_owner_skips_their_frozen_stream() {
        let config = StreamlineConfig {
            assignment_mode: StreamAssignmentMode::RoundRobin,
            ..choice_config()
        };
        let mut engine = StreamlineEngine::new(config, 1000);
        engine
            .add_member(test_uuid(1), test_uuid(99), 1000, None)
            .unwrap();
        engine.expand_streams(test_uuid(1), 3, 1001).unwrap();
        for (n, stream) in [(2, 1), (3, 1), (4, 2)] {
            engine
                .add_member(test_uuid(n), test_uuid(1), 1000 + n as i64, Some(stream))
                .unwrap();
        }
        engine
            .update_stream_allowance(test_uuid(1), 2, 2000)
            .unwrap();
        let state: Vec<(u32, usize, bool)> = engine
            .list_streams()
            .iter()
            .map(|stream| (stream.id, stream.member_count, stream.frozen))
            .collect();
        assert_eq!(state, vec![(1, 3, false), (2, 2, false), (3, 1, true)]);

        let result = engine
            .add_member(test_uuid(5), test_uuid(1), 2001, None)
            .unwrap();

        assert_eq!((result.stream_id, result.position), (2, 2));
    }

    #[test]
    fn a_sponsor_stream_owner_skips_their_frozen_first_seat() {
        let mut engine = StreamlineEngine::new(default_config(), 1000);
        engine
            .add_member(test_uuid(1), test_uuid(99), 1000, None)
            .unwrap();
        engine.expand_streams(test_uuid(1), 2, 999).unwrap();
        engine
            .update_stream_allowance(test_uuid(1), 1, 2000)
            .unwrap();
        assert!(engine.get_stream(1).unwrap().frozen);
        assert!(!engine.get_stream(2).unwrap().frozen);

        let result = engine
            .add_member(test_uuid(2), test_uuid(1), 2001, None)
            .unwrap();

        assert_eq!((result.stream_id, result.position), (2, 1));
    }

    #[test]
    fn a_frozen_streams_owner_is_refused_with_and_without_an_override() {
        let mut engine = member_two_seated_in_stream_two(StreamAssignmentMode::SponsorStream);
        engine
            .update_stream_allowance(test_uuid(1), 0, 2000)
            .unwrap();

        assert_eq!(
            engine
                .add_member(test_uuid(3), test_uuid(1), 2001, Some(2))
                .unwrap_err(),
            StreamlineError::StreamFrozen(2)
        );
        assert_eq!(
            engine
                .add_member(test_uuid(3), test_uuid(1), 2001, None)
                .unwrap_err(),
            StreamlineError::NoStreamsAvailable
        );
    }

    #[test]
    fn an_owner_recruits_into_the_stream_they_sit_in() {
        let mut engine = seeded_streamline();
        engine
            .add_member(test_uuid(2), test_uuid(1), 1001, None)
            .unwrap();
        engine.expand_streams(test_uuid(2), 2, 1002).unwrap();

        for n in 3..=4u128 {
            let result = engine
                .add_member(test_uuid(n), test_uuid(2), 1000 + n as i64, None)
                .unwrap();
            assert_eq!(result.stream_id, 1);
        }
        assert_eq!(chain(&engine, 2), ids(&[2]));
    }

    #[test]
    fn an_override_naming_a_stream_the_sponsor_sits_in_is_accepted() {
        let mut engine = member_two_seated_in_stream_two(StreamAssignmentMode::SponsorStream);

        let result = engine
            .add_member(test_uuid(3), test_uuid(2), 1003, Some(2))
            .unwrap();

        assert_eq!((result.stream_id, result.position), (2, 2));
    }

    #[test]
    fn round_robin_includes_the_stream_the_sponsor_joined() {
        let mut engine = StreamlineEngine::new(round_robin_config(), 1000);
        engine
            .add_member(test_uuid(1), test_uuid(99), 1000, None)
            .unwrap();
        engine
            .add_member(test_uuid(2), test_uuid(1), 1001, None)
            .unwrap();
        engine.expand_streams(test_uuid(2), 3, 1002).unwrap();

        let placed: Vec<u32> = (3..=5u128)
            .map(|n| {
                engine
                    .add_member(test_uuid(n), test_uuid(2), 1000 + n as i64, None)
                    .unwrap()
                    .stream_id
            })
            .collect();

        assert_eq!(placed, vec![2, 3, 1]);
    }

    #[test]
    fn an_override_naming_a_stream_the_sponsor_does_not_sit_in_is_refused() {
        let mut engine = member_two_seated_in_stream_two(StreamAssignmentMode::SponsorStream);

        let err = engine
            .add_member(test_uuid(3), test_uuid(2), 1003, Some(1))
            .unwrap_err();

        assert_eq!(err, StreamlineError::SponsorNotInStream(test_uuid(2), 1));
        assert!(!engine.contains_member(test_uuid(3)));
    }

    #[test]
    fn a_stream_with_no_bottom_refuses_the_recruit_with_a_tree_error() {
        let mut engine = seeded_streamline();
        engine.streams.get_mut(&1).unwrap().bottom = None;

        let err = engine
            .add_member(test_uuid(2), test_uuid(1), 1001, None)
            .unwrap_err();

        assert!(matches!(err, StreamlineError::TreeError(_)), "got {err:?}");
        assert!(!engine.contains_member(test_uuid(2)));
    }

    #[test]
    fn add_member_round_robin() {
        let mut engine = StreamlineEngine::new(round_robin_config(), 1000);
        engine
            .add_member(test_uuid(1), test_uuid(99), 1000, None)
            .unwrap();

        // Give the sponsor a second stream.
        engine.create_stream(test_uuid(1), 1001);

        // Both streams hold one member.
        let r1 = engine
            .add_member(test_uuid(2), test_uuid(1), 1002, None)
            .unwrap();
        assert_eq!(r1.stream_id, 1);

        // Stream 1 now holds two members and stream 2 holds one.
        let r2 = engine
            .add_member(test_uuid(3), test_uuid(1), 1003, None)
            .unwrap();
        assert_eq!(r2.stream_id, 2);
    }

    #[test]
    fn add_member_explicit_stream_override() {
        let mut engine = StreamlineEngine::new(choice_config(), 1000);
        engine
            .add_member(test_uuid(1), test_uuid(99), 1000, None)
            .unwrap();
        engine.create_stream(test_uuid(1), 1001);

        let result = engine
            .add_member(test_uuid(2), test_uuid(1), 1002, Some(2))
            .unwrap();
        assert_eq!(result.stream_id, 2);
    }

    #[test]
    fn reject_duplicate_member() {
        let mut engine = StreamlineEngine::new(default_config(), 1000);
        engine
            .add_member(test_uuid(1), test_uuid(99), 1000, None)
            .unwrap();
        let err = engine
            .add_member(test_uuid(1), test_uuid(99), 1001, None)
            .unwrap_err();
        assert_eq!(err, StreamlineError::MemberAlreadyExists(test_uuid(1)));
    }

    #[test]
    fn reject_an_owners_override_into_their_frozen_stream() {
        let mut engine = StreamlineEngine::new(choice_config(), 1000);
        engine
            .add_member(test_uuid(1), test_uuid(99), 1000, None)
            .unwrap();
        engine.create_stream(test_uuid(1), 1001);

        // Freeze stream 2.
        engine.streams.get_mut(&2).unwrap().frozen = true;

        let err = engine
            .add_member(test_uuid(2), test_uuid(1), 1002, Some(2))
            .unwrap_err();
        assert_eq!(err, StreamlineError::StreamFrozen(2));
    }

    #[test]
    fn reject_nonexistent_sponsor() {
        let mut engine = StreamlineEngine::new(default_config(), 1000);
        engine
            .add_member(test_uuid(1), test_uuid(99), 1000, None)
            .unwrap();
        let err = engine
            .add_member(test_uuid(2), test_uuid(50), 1001, None)
            .unwrap_err();
        assert_eq!(err, StreamlineError::SponsorNotFound(test_uuid(50)));
    }

    fn no_effect_config() -> StreamlineConfig {
        StreamlineConfig {
            assignment_mode: StreamAssignmentMode::SponsorStream,
            enrollment_stream_choice: false,
            freeze_on_demotion: FreezeOnDemotion::NoEffect,
        }
    }

    /// Member 1 owns streams 1, 2 and 3, all created at 1000.
    fn owner_of_three(config: StreamlineConfig) -> StreamlineEngine {
        let mut engine = StreamlineEngine::new(config, 1000);
        engine
            .add_member(test_uuid(1), test_uuid(99), 1000, None)
            .unwrap();
        engine.create_stream(test_uuid(1), 1000);
        engine.create_stream(test_uuid(1), 1000);
        engine
    }

    #[test]
    fn a_frozen_stream_unfreezes_when_its_owner_leaves() {
        let mut engine = chain_of(&[(2, 1)]);
        engine
            .update_stream_allowance(test_uuid(1), 0, 1010)
            .unwrap();
        assert!(engine.get_stream(1).unwrap().frozen);

        engine.remove_member(test_uuid(1), 1011).unwrap();

        let stream = engine.get_stream(1).unwrap();
        assert!(stream.owner_id.is_nil(), "owner {}", stream.owner_id);
        assert!(!stream.frozen, "stream 1 is still frozen");
        assert_eq!(engine.validate_restored(), Ok(()));
        let placed = engine
            .add_member(test_uuid(3), test_uuid(2), 1012, None)
            .unwrap();
        assert_eq!(placed.stream_id, 1);
    }

    #[test]
    fn the_next_member_after_a_frozen_sole_owner_leaves_is_not_seated_frozen() {
        let mut engine = seeded_streamline();
        engine
            .update_stream_allowance(test_uuid(1), 0, 1010)
            .unwrap();

        engine.remove_member(test_uuid(1), 1011).unwrap();
        assert!(
            engine.get_stream(1).is_none(),
            "stream 1 outlived its sole owner"
        );
        let placed = engine
            .add_member(test_uuid(2), test_uuid(99), 1012, None)
            .unwrap();

        assert!(!engine.get_stream(placed.stream_id).unwrap().frozen);
        engine
            .add_member(test_uuid(3), test_uuid(2), 1013, None)
            .unwrap();
    }

    #[test]
    fn transitions_under_each_freeze_on_demotion_value() {
        for (value, frozen_after_demotion) in [
            (FreezeOnDemotion::FreezeOwner, vec![3, 2]),
            (FreezeOnDemotion::NoEffect, vec![]),
        ] {
            let config = StreamlineConfig {
                freeze_on_demotion: value,
                ..choice_config()
            };
            let mut engine = owner_of_three(config);
            let placed = engine
                .add_member(test_uuid(2), test_uuid(1), 1001, Some(3))
                .unwrap();
            assert_eq!(placed.stream_id, 3, "{value:?} placement");

            let demoted = engine
                .update_stream_allowance(test_uuid(1), 1, 2000)
                .unwrap();
            assert_eq!(demoted.frozen, frozen_after_demotion, "{value:?} demotion");

            let mut engine: StreamlineEngine =
                serde_json::from_value(serde_json::to_value(&engine).unwrap()).unwrap();
            assert_eq!(engine.validate_restored(), Ok(()), "{value:?} round trip");

            let promoted = engine.expand_streams(test_uuid(1), 3, 2001).unwrap();
            let mut unfrozen = frozen_after_demotion.clone();
            unfrozen.sort_unstable();
            assert_eq!(promoted.unfrozen, unfrozen, "{value:?} promotion");
            assert!(promoted.new_stream_ids.is_empty(), "{value:?} promotion");

            let demoted_again = engine
                .update_stream_allowance(test_uuid(1), 1, 2002)
                .unwrap();
            assert_eq!(
                demoted_again.frozen, frozen_after_demotion,
                "{value:?} second demotion"
            );
            let mut frozen_before_exit: Vec<u32> = engine
                .all_streams()
                .filter(|s| s.frozen)
                .map(|s| s.id)
                .collect();
            frozen_before_exit.sort_unstable();
            assert_eq!(frozen_before_exit, unfrozen, "{value:?} before exit");
            engine.remove_member(test_uuid(1), 2003).unwrap();
            if value == FreezeOnDemotion::FreezeOwner {
                assert!(engine.all_streams().all(|s| !s.frozen), "{value:?} exit");
            }
            assert_eq!(engine.validate_restored(), Ok(()), "{value:?} after exit");
        }
    }

    #[test]
    fn validate_restored_refuses_user_streams_that_do_not_ascend() {
        for list in [vec![2, 1, 3], vec![1, 2, 2, 3]] {
            let mut engine = owner_of_three(default_config());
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
            let mut engine = owner_of_three(default_config());
            engine
                .add_member(test_uuid(2), test_uuid(1), 1001, None)
                .unwrap();
            let earned = engine.create_stream(test_uuid(2), 1002);
            engine.user_streams.insert(test_uuid(1), vec![3, 2, 1]);
            engine.user_streams.insert(test_uuid(2), vec![earned, 1]);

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
            let mut engine = owner_of_three(default_config());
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
            let mut engine = owner_of_three(default_config());
            engine
                .add_member(test_uuid(2), test_uuid(1), 1001, None)
                .unwrap();
            let first = engine.create_stream(test_uuid(2), 1002);
            let second = engine.create_stream(test_uuid(2), 1003);
            engine.stream_owners.insert(test_uuid(1), vec![3, 2, 1]);
            engine
                .stream_owners
                .insert(test_uuid(2), vec![second, first]);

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
    fn a_join_order_cycle_is_named_before_any_newer_fault() {
        type Inject = fn(&mut StreamlineEngine);
        let faults: [(&str, Inject); 3] = [
            ("user_streams", |e| {
                e.user_streams.get_mut(&test_uuid(3)).unwrap().reverse();
            }),
            ("stream_owners", |e| {
                e.stream_owners.get_mut(&test_uuid(3)).unwrap().reverse();
            }),
            ("below-the-top seat", |_| {}),
        ];
        for (name, inject) in faults {
            let mut engine = StreamlineEngine::new(choice_config(), 1000);
            engine
                .add_member(test_uuid(1), test_uuid(99), 1000, None)
                .unwrap();
            engine
                .add_member(test_uuid(2), test_uuid(1), 1001, None)
                .unwrap();
            engine
                .add_member(test_uuid(3), test_uuid(2), 1002, None)
                .unwrap();
            engine.expand_streams(test_uuid(3), 3, 1003).unwrap();
            seat_below(&mut engine, 2, 1, 3);
            assert_eq!(engine.user_streams[&test_uuid(1)], vec![1, 2], "{name}");
            inject(&mut engine);

            assert_eq!(
                engine.validate_restored(),
                Err(SnapshotConsistencyError::JoinOrderCycle {
                    user_id: test_uuid(1),
                }),
                "{name}"
            );
        }
    }

    #[test]
    fn a_true_sponsor_fault_is_named_before_a_frozen_stream_fault() {
        type Inject = fn(&mut StreamlineEngine) -> SnapshotConsistencyError;
        let faults: [(&str, Inject); 2] = [
            ("frozen under no_effect", |e| {
                e.config.as_mut().unwrap().freeze_on_demotion = FreezeOnDemotion::NoEffect;
                e.streams.get_mut(&1).unwrap().frozen = true;
                SnapshotConsistencyError::FrozenStreamUnderNoEffect { stream_id: 1 }
            }),
            ("frozen with no owner", |e| {
                e.config.as_mut().unwrap().enrollment_stream_choice = true;
                let left = *e
                    .expand_streams(test_uuid(5), 2, 1010)
                    .unwrap()
                    .new_stream_ids
                    .first()
                    .expect("the expansion creates a stream");
                e.add_member(test_uuid(6), test_uuid(5), 1011, Some(left))
                    .unwrap();
                e.remove_member(test_uuid(5), 1012).unwrap();
                e.streams.get_mut(&left).unwrap().frozen = true;
                SnapshotConsistencyError::FrozenOwnerlessStream { stream_id: left }
            }),
        ];
        for (name, inject) in faults {
            let mut engine = chain_of(&[(2, 1), (3, 1), (4, 1), (5, 1)]);
            let newer = inject(&mut engine);
            assert_eq!(engine.validate_restored(), Err(newer), "{name} alone");

            engine.true_sponsors.insert(test_uuid(2), test_uuid(4));
            assert_eq!(
                engine.validate_restored(),
                Err(SnapshotConsistencyError::TrueSponsorBelowMember {
                    user_id: test_uuid(2),
                    sponsor_id: test_uuid(4),
                    stream_id: 1,
                    depth: 1,
                    sponsor_depth: 3,
                }),
                "{name}"
            );
        }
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
    fn validate_restored_refuses_a_frozen_stream_under_no_effect() {
        let mut engine = owner_of_three(no_effect_config());
        engine.streams.get_mut(&2).unwrap().frozen = true;

        assert_eq!(
            engine.validate_restored(),
            Err(SnapshotConsistencyError::FrozenStreamUnderNoEffect { stream_id: 2 })
        );

        let mut freezing = owner_of_three(default_config());
        freezing.streams.get_mut(&2).unwrap().frozen = true;
        assert_eq!(freezing.validate_restored(), Ok(()));
    }

    #[test]
    fn validate_restored_names_the_lowest_frozen_stream_under_no_effect() {
        for _ in 0..64 {
            let mut engine = owner_of_three(no_effect_config());
            engine.streams.get_mut(&3).unwrap().frozen = true;
            engine.streams.get_mut(&2).unwrap().frozen = true;

            assert_eq!(
                engine.validate_restored(),
                Err(SnapshotConsistencyError::FrozenStreamUnderNoEffect { stream_id: 2 })
            );
        }
    }

    #[test]
    fn validate_restored_names_the_lowest_frozen_ownerless_stream() {
        for _ in 0..64 {
            let mut engine = StreamlineEngine::new(choice_config(), 1000);
            engine
                .add_member(test_uuid(1), test_uuid(99), 1000, None)
                .unwrap();
            let earned = engine.create_stream(test_uuid(1), 1001);
            engine
                .add_member(test_uuid(2), test_uuid(1), 1002, None)
                .unwrap();
            engine
                .add_member(test_uuid(3), test_uuid(1), 1003, Some(earned))
                .unwrap();
            engine.remove_member(test_uuid(1), 1010).unwrap();
            engine.streams.get_mut(&earned).unwrap().frozen = true;
            engine.streams.get_mut(&1).unwrap().frozen = true;

            assert_eq!(
                engine.validate_restored(),
                Err(SnapshotConsistencyError::FrozenOwnerlessStream { stream_id: 1 })
            );
        }
    }

    #[test]
    fn validate_restored_refuses_a_frozen_stream_with_no_owner() {
        let mut engine = chain_of(&[(2, 1)]);
        engine.remove_member(test_uuid(1), 1010).unwrap();
        engine.streams.get_mut(&1).unwrap().frozen = true;

        assert_eq!(
            engine.validate_restored(),
            Err(SnapshotConsistencyError::FrozenOwnerlessStream { stream_id: 1 })
        );
    }

    #[test]
    fn expand_streams_unfreezes_oldest_first_before_creating() {
        let mut engine = owner_of_three(default_config());
        engine
            .update_stream_allowance(test_uuid(1), 1, 2000)
            .unwrap();

        let same = engine.expand_streams(test_uuid(1), 3, 2001).unwrap();
        assert_eq!(same.unfrozen, vec![2, 3]);
        assert!(same.new_stream_ids.is_empty());

        engine
            .update_stream_allowance(test_uuid(1), 1, 2002)
            .unwrap();
        let more = engine.expand_streams(test_uuid(1), 4, 2003).unwrap();
        assert_eq!(more.unfrozen, vec![2, 3]);
        assert_eq!(more.new_stream_ids.len(), 1);
        assert!(engine.all_streams().all(|s| !s.frozen));
    }

    /// How many of a member's seats do not withhold them.
    fn open_seats(engine: &StreamlineEngine, user_id: Uuid) -> usize {
        engine
            .get_member_info(user_id)
            .unwrap()
            .streams
            .iter()
            .filter(|seat| {
                let owner = engine.get_stream(seat.stream_id).unwrap().owner_id;
                !(seat.frozen && owner == user_id)
            })
            .count()
    }

    #[test]
    fn seats_counted_toward_allowance_are_those_that_do_not_withhold_the_member() {
        let mut engine = owner_of_three(default_config());
        engine
            .add_member(test_uuid(2), test_uuid(1), 1001, None)
            .unwrap();
        assert_eq!(engine.seats_counted_toward_allowance(test_uuid(1)), 3);
        assert_eq!(engine.seats_counted_toward_allowance(test_uuid(2)), 1);

        engine.streams.get_mut(&1).unwrap().frozen = true;

        assert_eq!(engine.seats_counted_toward_allowance(test_uuid(1)), 2);
        assert_eq!(engine.seats_counted_toward_allowance(test_uuid(2)), 1);
        assert_eq!(engine.seats_counted_toward_allowance(test_uuid(3)), 0);
    }

    #[test]
    fn a_starter_and_a_joiner_with_the_same_allowance_hold_the_same_seats() {
        for (config, after_lowering) in [(default_config(), 1), (no_effect_config(), 3)] {
            let mut engine = StreamlineEngine::new(config, 1000);
            let (starter, joiner) = (test_uuid(1), test_uuid(2));
            engine
                .add_member(starter, test_uuid(99), 1000, None)
                .unwrap();
            engine.add_member(joiner, starter, 1001, None).unwrap();

            for user in [starter, joiner] {
                let result = engine.expand_streams(user, 2, 1002).unwrap();
                assert_eq!(result.new_stream_ids.len(), 1, "{user} raised to 2");
                assert_eq!(open_seats(&engine, user), 2, "{user} raised to 2");

                let result = engine.update_stream_allowance(user, 3, 1003).unwrap();
                assert_eq!(result.created.len(), 1, "{user} raised to 3");
                assert_eq!(open_seats(&engine, user), 3, "{user} raised to 3");

                engine.update_stream_allowance(user, 1, 1004).unwrap();
                assert_eq!(
                    open_seats(&engine, user),
                    after_lowering,
                    "{user} lowered to 1"
                );

                let result = engine.expand_streams(user, 3, 1005).unwrap();
                assert!(result.new_stream_ids.is_empty(), "{user} raised back to 3");
                assert_eq!(open_seats(&engine, user), 3, "{user} raised back to 3");
            }
            assert_eq!(engine.validate_restored(), Ok(()));
        }
    }

    #[test]
    fn a_joined_seat_still_counts_after_the_streams_owner_leaves() {
        let mut engine = chain_of(&[(2, 1)]);
        let joiner = test_uuid(2);
        engine.expand_streams(joiner, 2, 1010).unwrap();

        engine.remove_member(test_uuid(1), 1011).unwrap();

        assert!(engine.get_stream(1).unwrap().owner_id.is_nil());
        assert_eq!(engine.seats_counted_toward_allowance(joiner), 2);
        let expanded = engine.expand_streams(joiner, 2, 1012).unwrap();
        assert!(expanded.new_stream_ids.is_empty() && expanded.unfrozen.is_empty());
        let updated = engine.update_stream_allowance(joiner, 2, 1013).unwrap();
        assert!(
            updated.frozen.is_empty() && updated.unfrozen.is_empty() && updated.created.is_empty()
        );
        assert_eq!(engine.get_member_streams(joiner), Some(&vec![1, 2]));
    }

    #[test]
    fn only_an_update_applies_the_freeze_setting_to_a_member_over_their_allowance() {
        for (config, frozen) in [(default_config(), vec![3]), (no_effect_config(), vec![])] {
            let mut engine = StreamlineEngine::new(config, 1000);
            let joiner = test_uuid(2);
            engine
                .add_member(test_uuid(1), test_uuid(99), 1000, None)
                .unwrap();
            engine.add_member(joiner, test_uuid(1), 1001, None).unwrap();
            engine.create_stream(joiner, 1002);
            engine.create_stream(joiner, 1003);
            assert_eq!(engine.validate_restored(), Ok(()));

            let expanded = engine.expand_streams(joiner, 2, 1004).unwrap();
            assert!(expanded.new_stream_ids.is_empty() && expanded.unfrozen.is_empty());
            assert_eq!(open_seats(&engine, joiner), 3);

            let updated = engine.update_stream_allowance(joiner, 2, 1005).unwrap();
            assert_eq!(updated.frozen, frozen);
            assert!(updated.unfrozen.is_empty() && updated.created.is_empty());
            assert_eq!(engine.get_member_streams(joiner), Some(&vec![1, 2, 3]));
        }
    }

    #[test]
    fn an_allowance_of_zero_freezes_owned_streams_and_leaves_the_joined_seat() {
        let mut engine = chain_of(&[(2, 1)]);
        engine.expand_streams(test_uuid(2), 2, 1010).unwrap();

        let result = engine
            .update_stream_allowance(test_uuid(2), 0, 1011)
            .unwrap();

        assert_eq!(result.frozen, vec![2]);
        assert!(!engine.get_stream(1).unwrap().frozen);
        assert_eq!(open_seats(&engine, test_uuid(2)), 1);
    }

    #[test]
    fn an_allowance_at_the_limit_is_granted_by_both_operations() {
        let mut expanded = seeded_streamline();
        let result = expanded
            .expand_streams(test_uuid(1), MAX_STREAM_ALLOWANCE, 1001)
            .unwrap();
        assert_eq!(
            result.new_stream_ids.len(),
            MAX_STREAM_ALLOWANCE as usize - 1
        );

        let mut updated = seeded_streamline();
        let result = updated
            .update_stream_allowance(test_uuid(1), MAX_STREAM_ALLOWANCE, 1001)
            .unwrap();
        assert_eq!(result.created.len(), MAX_STREAM_ALLOWANCE as usize - 1);
        assert_eq!(updated.stream_count(), MAX_STREAM_ALLOWANCE as usize);
    }

    #[test]
    fn an_allowance_above_the_limit_is_refused_and_changes_nothing() {
        for total_allowed in [MAX_STREAM_ALLOWANCE + 1, u32::MAX] {
            let mut engine = owner_of_three(default_config());
            engine
                .update_stream_allowance(test_uuid(1), 1, 1001)
                .unwrap();
            let before = serde_json::to_value(&engine).unwrap();
            let refusal = StreamlineError::AllowanceAboveLimit {
                total_allowed,
                limit: MAX_STREAM_ALLOWANCE,
            };

            assert_eq!(
                engine
                    .expand_streams(test_uuid(1), total_allowed, 1002)
                    .unwrap_err(),
                refusal
            );
            assert_eq!(
                engine
                    .update_stream_allowance(test_uuid(1), total_allowed, 1002)
                    .unwrap_err(),
                refusal
            );
            assert_eq!(serde_json::to_value(&engine).unwrap(), before);
        }
    }

    #[test]
    fn a_raise_that_needs_more_ids_than_are_left_is_refused_and_changes_nothing() {
        let mut engine = owner_of_three(default_config());
        engine
            .update_stream_allowance(test_uuid(1), 1, 1001)
            .unwrap();
        engine.next_stream_id = u32::MAX - 3;
        let before = serde_json::to_value(&engine).unwrap();
        let refusal = StreamlineError::StreamIdsExhausted { needed: 3, left: 2 };

        assert_eq!(
            engine.expand_streams(test_uuid(1), 6, 1002).unwrap_err(),
            refusal
        );
        assert_eq!(
            engine
                .update_stream_allowance(test_uuid(1), 6, 1002)
                .unwrap_err(),
            refusal
        );
        assert_eq!(serde_json::to_value(&engine).unwrap(), before);

        let result = engine.expand_streams(test_uuid(1), 5, 1003).unwrap();
        assert_eq!(result.unfrozen, vec![2, 3]);
        assert_eq!(result.new_stream_ids, vec![u32::MAX - 3, u32::MAX - 2]);

        // The last id is held back so the engine can restore its own snapshot.
        assert_eq!(engine.next_stream_id, u32::MAX - 1);
        assert_eq!(engine.validate_restored(), Ok(()));
        engine.next_stream_id = u32::MAX;
        assert_eq!(
            engine.validate_restored(),
            Err(SnapshotConsistencyError::StreamIdCursorExhausted {
                next_stream_id: u32::MAX,
            })
        );
    }

    #[test]
    fn a_raise_that_only_unfreezes_needs_no_stream_ids() {
        let mut engine = owner_of_three(default_config());
        engine
            .update_stream_allowance(test_uuid(1), 1, 1001)
            .unwrap();
        engine.next_stream_id = u32::MAX - 1;

        let result = engine
            .update_stream_allowance(test_uuid(1), 3, 1002)
            .unwrap();

        assert_eq!(result.unfrozen, vec![2, 3]);
        assert!(result.created.is_empty());
    }

    #[test]
    fn a_first_member_who_needs_a_new_stream_is_refused_when_no_ids_are_left() {
        let mut engine = seeded_streamline();
        engine.remove_member(test_uuid(1), 1001).unwrap();
        assert!(engine.get_stream(1).is_none());
        engine.next_stream_id = u32::MAX - 1;
        let before = serde_json::to_value(&engine).unwrap();

        let err = engine
            .add_member(test_uuid(2), test_uuid(99), 1002, None)
            .unwrap_err();

        assert_eq!(
            err,
            StreamlineError::StreamIdsExhausted { needed: 1, left: 0 }
        );
        assert_eq!(serde_json::to_value(&engine).unwrap(), before);
    }

    #[test]
    fn equal_timestamps_freeze_and_unfreeze_by_stream_id() {
        let mut engine = owner_of_three(default_config());
        engine.stream_owners.insert(test_uuid(1), vec![3, 2, 1]);

        let lowered = engine
            .update_stream_allowance(test_uuid(1), 1, 2000)
            .unwrap();
        assert_eq!(lowered.frozen, vec![3, 2]);

        let raised = engine
            .update_stream_allowance(test_uuid(1), 2, 2001)
            .unwrap();
        assert_eq!(raised.unfrozen, vec![2]);
        assert!(engine.get_stream(3).unwrap().frozen);
    }

    #[test]
    fn no_effect_lowering_changes_nothing() {
        let mut engine = owner_of_three(no_effect_config());

        let result = engine
            .update_stream_allowance(test_uuid(1), 1, 2000)
            .unwrap();

        assert!(
            result.frozen.is_empty() && result.unfrozen.is_empty() && result.created.is_empty()
        );
        assert_eq!(engine.stream_count(), 3);
        assert!(engine.all_streams().all(|s| !s.frozen));
    }

    #[test]
    fn no_effect_raise_counts_every_owned_stream() {
        let mut engine = owner_of_three(no_effect_config());
        engine
            .update_stream_allowance(test_uuid(1), 1, 2000)
            .unwrap();

        let result = engine
            .update_stream_allowance(test_uuid(1), 2, 2001)
            .unwrap();

        assert!(result.created.is_empty() && result.unfrozen.is_empty());
        assert_eq!(engine.stream_count(), 3);
    }

    #[test]
    fn a_demotion_keeps_every_stream_and_member() {
        for config in [
            choice_config(),
            StreamlineConfig {
                enrollment_stream_choice: true,
                ..no_effect_config()
            },
        ] {
            let mut engine = owner_of_three(config);
            engine
                .add_member(test_uuid(2), test_uuid(1), 1001, Some(3))
                .unwrap();

            engine
                .update_stream_allowance(test_uuid(1), 0, 2000)
                .unwrap();

            assert_eq!(engine.stream_count(), 3);
            assert_eq!(engine.get_member_streams(test_uuid(2)), Some(&vec![3]));
            assert_eq!(engine.validate_restored(), Ok(()));
        }
    }

    #[test]
    fn a_frozen_zero_allowance_keeps_the_stream_and_refuses_the_next_add() {
        let mut engine = StreamlineEngine::new(default_config(), 1000);
        engine
            .add_member(test_uuid(1), test_uuid(99), 1000, None)
            .unwrap();
        engine
            .update_stream_allowance(test_uuid(1), 0, 1001)
            .unwrap();

        let result = engine.add_member(test_uuid(2), test_uuid(1), 1002, None);

        assert!(engine.get_stream(1).unwrap().frozen);
        assert!(
            matches!(result, Err(StreamlineError::NoStreamsAvailable)),
            "got {result:?}"
        );
    }

    // --- Task 3: expand_streams and update_stream_allowance ---

    #[test]
    fn expand_streams_creates_new() {
        let mut engine = StreamlineEngine::new(default_config(), 1000);
        engine
            .add_member(test_uuid(1), test_uuid(99), 1000, None)
            .unwrap();
        // User has 1 stream, expand to 3.
        let result = engine.expand_streams(test_uuid(1), 3, 1001).unwrap();
        assert_eq!(result.new_stream_ids.len(), 2);
        assert_eq!(engine.stream_count(), 3);
        // New streams are owned by user 1.
        for &id in &result.new_stream_ids {
            let stream = engine.get_stream(id).unwrap();
            assert_eq!(stream.owner_id, test_uuid(1));
            assert!(!stream.frozen);
        }
    }

    #[test]
    fn expand_streams_noop_at_limit() {
        let mut engine = StreamlineEngine::new(default_config(), 1000);
        engine
            .add_member(test_uuid(1), test_uuid(99), 1000, None)
            .unwrap();
        let result = engine.expand_streams(test_uuid(1), 1, 1001).unwrap();
        assert!(result.new_stream_ids.is_empty());
        assert_eq!(engine.stream_count(), 1);
    }

    #[test]
    fn freeze_excess_streams_newest_first() {
        let mut engine = StreamlineEngine::new(default_config(), 1000);
        engine
            .add_member(test_uuid(1), test_uuid(99), 1000, None)
            .unwrap();
        // Expand to 4 streams.
        engine.expand_streams(test_uuid(1), 4, 1001).unwrap();
        assert_eq!(engine.stream_count(), 4);

        // Drop allowance to 2. Streams 3 and 4 should freeze (newest first).
        let result = engine
            .update_stream_allowance(test_uuid(1), 2, 2000)
            .unwrap();
        assert_eq!(result.frozen.len(), 2);
        // Newest first means stream 4 frozen before stream 3.
        assert!(result.frozen.contains(&4));
        assert!(result.frozen.contains(&3));
        assert!(engine.get_stream(3).unwrap().frozen);
        assert!(engine.get_stream(4).unwrap().frozen);
        assert!(!engine.get_stream(1).unwrap().frozen);
        assert!(!engine.get_stream(2).unwrap().frozen);
    }

    #[test]
    fn unfreeze_oldest_first() {
        let mut engine = StreamlineEngine::new(default_config(), 1000);
        engine
            .add_member(test_uuid(1), test_uuid(99), 1000, None)
            .unwrap();
        engine.expand_streams(test_uuid(1), 4, 1001).unwrap();
        // Freeze down to 1.
        engine
            .update_stream_allowance(test_uuid(1), 1, 2000)
            .unwrap();
        // All 3 extra streams frozen.
        assert!(engine.get_stream(2).unwrap().frozen);
        assert!(engine.get_stream(3).unwrap().frozen);
        assert!(engine.get_stream(4).unwrap().frozen);

        // Unfreeze back to 3. Oldest frozen first = stream 2, then 3.
        let result = engine
            .update_stream_allowance(test_uuid(1), 3, 2000)
            .unwrap();
        assert_eq!(result.unfrozen.len(), 2);
        assert!(!engine.get_stream(2).unwrap().frozen);
        assert!(!engine.get_stream(3).unwrap().frozen);
        assert!(engine.get_stream(4).unwrap().frozen);
    }

    #[test]
    fn freeze_then_unfreeze_round_trip() {
        let mut engine = StreamlineEngine::new(default_config(), 1000);
        engine
            .add_member(test_uuid(1), test_uuid(99), 1000, None)
            .unwrap();
        engine.expand_streams(test_uuid(1), 3, 1001).unwrap();

        // Freeze to 1, then back to 3.
        engine
            .update_stream_allowance(test_uuid(1), 1, 2000)
            .unwrap();
        let result = engine
            .update_stream_allowance(test_uuid(1), 3, 2000)
            .unwrap();
        assert_eq!(result.unfrozen.len(), 2);
        // All streams should be active again.
        for id in 1..=3 {
            assert!(!engine.get_stream(id).unwrap().frozen);
        }
    }

    #[test]
    fn a_frozen_stream_rejects_its_owners_placement() {
        let mut engine = StreamlineEngine::new(choice_config(), 1000);
        engine
            .add_member(test_uuid(1), test_uuid(99), 1000, None)
            .unwrap();
        engine.expand_streams(test_uuid(1), 2, 1001).unwrap();

        // Freeze stream 2.
        engine
            .update_stream_allowance(test_uuid(1), 1, 2000)
            .unwrap();

        // Try to place in frozen stream 2 via override.
        let err = engine
            .add_member(test_uuid(2), test_uuid(1), 1002, Some(2))
            .unwrap_err();
        assert_eq!(err, StreamlineError::StreamFrozen(2));
    }

    // --- Task 4: remove_member and query methods ---

    #[test]
    fn remove_member_from_single_stream() {
        let mut engine = StreamlineEngine::new(default_config(), 1000);
        engine
            .add_member(test_uuid(1), test_uuid(99), 1000, None)
            .unwrap();
        engine
            .add_member(test_uuid(2), test_uuid(1), 1001, None)
            .unwrap();
        engine
            .add_member(test_uuid(3), test_uuid(1), 1002, None)
            .unwrap();
        // Chain: 1 → 2 → 3. Remove middle node (2).
        let result = engine.remove_member(test_uuid(2), 1003).unwrap();
        assert_eq!(result.removed_from, vec![1]);
        assert!(!engine.contains_member(test_uuid(2)));
        // Chain should be 1 → 3 after compaction.
        assert!(engine.contains_member(test_uuid(1)));
        assert!(engine.contains_member(test_uuid(3)));
        let stream = engine.get_stream(1).unwrap();
        assert_eq!(stream.tree.user_ids().len(), 2);
    }

    #[test]
    fn a_compaction_keeps_a_members_seat_order() {
        let mut engine = chain_of(&[(2, 1), (3, 1)]);
        engine.expand_streams(test_uuid(3), 2, 1010).unwrap();

        engine.remove_member(test_uuid(2), 1011).unwrap();

        assert_eq!(engine.get_member_streams(test_uuid(3)), Some(&vec![1, 2]));
        let result = engine
            .add_member(test_uuid(4), test_uuid(3), 1012, None)
            .unwrap();
        assert_eq!(result.stream_id, 1);
    }

    #[test]
    fn remove_member_from_multiple_streams() {
        let mut engine = seeded_streamline();
        engine.create_stream(test_uuid(1), 1001);
        engine
            .add_member(test_uuid(2), test_uuid(1), 1002, None)
            .unwrap();

        let result = engine.remove_member(test_uuid(1), 1003).unwrap();

        assert_eq!(result.removed_from, vec![1, 2]);
        assert!(!engine.contains_member(test_uuid(1)));
        assert_eq!(engine.validate_restored(), Ok(()));
    }

    #[test]
    fn remove_nonexistent_member_errors() {
        let mut engine = StreamlineEngine::new(default_config(), 1000);
        engine
            .add_member(test_uuid(1), test_uuid(99), 1000, None)
            .unwrap();
        let err = engine.remove_member(test_uuid(50), 1001).unwrap_err();
        assert_eq!(err, StreamlineError::MemberNotFound(test_uuid(50)));
    }

    #[test]
    fn removing_an_owner_orphans_a_populated_stream_and_deletes_empty_ones() {
        let mut engine = StreamlineEngine::new(default_config(), 1000);
        engine
            .add_member(test_uuid(1), test_uuid(99), 1000, None)
            .unwrap();
        engine.expand_streams(test_uuid(1), 3, 1001).unwrap();
        engine
            .add_member(test_uuid(2), test_uuid(1), 1002, None)
            .unwrap();

        engine.remove_member(test_uuid(1), 1003).unwrap();

        assert!(engine.get_stream(1).unwrap().owner_id.is_nil());
        assert!(engine.get_stream(2).is_none());
        assert!(engine.get_stream(3).is_none());
    }

    /// Builds an engine from member 1, then adds each (member, sponsor) pair in order.
    fn chain_of(pairs: &[(u128, u128)]) -> StreamlineEngine {
        let mut engine = seeded_streamline();
        for (i, &(member, sponsor)) in pairs.iter().enumerate() {
            engine
                .add_member(test_uuid(member), test_uuid(sponsor), 1001 + i as i64, None)
                .unwrap();
        }
        engine
    }

    fn ids(ns: &[u128]) -> Vec<Uuid> {
        ns.iter().map(|&n| test_uuid(n)).collect()
    }

    /// Returns a stream's members from the root down, one child per member.
    fn chain(engine: &StreamlineEngine, stream_id: u32) -> Vec<Uuid> {
        let tree = &engine.get_stream(stream_id).unwrap().tree;
        let Some(root) = tree
            .user_ids()
            .into_iter()
            .find(|uid| tree.get_parent(*uid).unwrap().is_none())
        else {
            return Vec::new();
        };
        let mut members = vec![root];
        let mut current = root;
        loop {
            let children = tree.get_children(current).unwrap();
            match children.as_slice() {
                [] => break,
                [only] => {
                    current = only.user_id;
                    members.push(current);
                }
                _ => panic!(
                    "stream {stream_id}: member {current} has {} children",
                    children.len()
                ),
            }
        }
        members
    }

    fn sponsor_on(engine: &StreamlineEngine, stream_id: u32, user_id: Uuid) -> Option<Uuid> {
        engine
            .get_stream(stream_id)
            .unwrap()
            .tree
            .get_sponsor(user_id)
            .unwrap()
            .map(|s| s.user_id)
    }

    #[test]
    fn removing_a_mid_chain_member_keeps_the_rest_in_order() {
        let mut engine = chain_of(&[(2, 1), (3, 1), (4, 3), (5, 3)]);
        engine.remove_member(test_uuid(3), 1010).unwrap();

        assert_eq!(chain(&engine, 1), ids(&[1, 2, 4, 5]));
        assert_eq!(sponsor_on(&engine, 1, test_uuid(2)), Some(test_uuid(1)));
        assert_eq!(engine.validate_restored(), Ok(()));
    }

    #[test]
    fn removing_a_stream_root_keeps_the_rest_in_order() {
        let mut engine = chain_of(&[(2, 1), (3, 2), (4, 1), (5, 1)]);
        engine.remove_member(test_uuid(1), 1010).unwrap();

        assert_eq!(chain(&engine, 1), ids(&[2, 3, 4, 5]));
        assert_eq!(sponsor_on(&engine, 1, test_uuid(2)), None);
        assert_eq!(sponsor_on(&engine, 1, test_uuid(3)), Some(test_uuid(2)));
        assert!(engine.get_stream(1).unwrap().owner_id.is_nil());
        assert!(engine.stream_owners.is_empty());
        assert_eq!(engine.validate_restored(), Ok(()));
    }

    #[test]
    fn removing_a_member_with_no_recruits_changes_no_sponsor() {
        let mut engine = chain_of(&[(2, 1), (3, 1), (4, 1)]);
        engine.remove_member(test_uuid(2), 1010).unwrap();

        assert_eq!(chain(&engine, 1), ids(&[1, 3, 4]));
        assert_eq!(sponsor_on(&engine, 1, test_uuid(3)), Some(test_uuid(1)));
        assert_eq!(sponsor_on(&engine, 1, test_uuid(4)), Some(test_uuid(1)));
        assert_eq!(engine.validate_restored(), Ok(()));
    }

    #[test]
    fn removing_a_member_keeps_the_sponsors_it_did_not_hold() {
        let mut engine = chain_of(&[(2, 1), (3, 2), (4, 1), (5, 2), (6, 4)]);
        engine.remove_member(test_uuid(2), 1010).unwrap();

        assert_eq!(chain(&engine, 1), ids(&[1, 3, 4, 5, 6]));
        assert_eq!(sponsor_on(&engine, 1, test_uuid(4)), Some(test_uuid(1)));
        assert_eq!(sponsor_on(&engine, 1, test_uuid(6)), Some(test_uuid(4)));
        assert_eq!(engine.validate_restored(), Ok(()));
    }

    #[test]
    fn a_removed_members_recruits_get_its_sponsor_not_the_new_parent() {
        let mut engine = chain_of(&[(2, 1), (3, 1), (4, 3), (5, 3)]);
        engine.remove_member(test_uuid(3), 1010).unwrap();

        assert_eq!(sponsor_on(&engine, 1, test_uuid(4)), Some(test_uuid(1)));
        assert_eq!(sponsor_on(&engine, 1, test_uuid(5)), Some(test_uuid(1)));
        assert_eq!(engine.validate_restored(), Ok(()));
    }

    #[test]
    fn a_removed_roots_other_recruits_get_the_new_root() {
        let mut engine = chain_of(&[(2, 1), (3, 2), (4, 1), (5, 1)]);
        engine.remove_member(test_uuid(1), 1010).unwrap();

        assert_eq!(sponsor_on(&engine, 1, test_uuid(4)), Some(test_uuid(2)));
        assert_eq!(sponsor_on(&engine, 1, test_uuid(5)), Some(test_uuid(2)));
        // Member 1 had no true sponsor, so its recruits have none either.
        assert_eq!(engine.true_sponsor(test_uuid(4)), None);
        assert_eq!(engine.true_sponsor(test_uuid(5)), None);
        assert_eq!(engine.true_sponsor(test_uuid(3)), Some(test_uuid(2)));
        assert_eq!(engine.validate_restored(), Ok(()));
    }

    #[test]
    fn add_member_records_the_true_sponsor_and_bootstrap_records_none() {
        let engine = chain_of(&[(2, 1), (3, 2)]);

        assert_eq!(engine.true_sponsor(test_uuid(1)), None);
        assert_eq!(engine.true_sponsor(test_uuid(2)), Some(test_uuid(1)));
        assert_eq!(engine.true_sponsor(test_uuid(3)), Some(test_uuid(2)));
    }

    #[test]
    fn removing_a_member_hands_its_recruits_its_true_sponsor() {
        let mut engine = chain_of(&[(2, 1), (3, 2), (4, 2)]);

        engine.remove_member(test_uuid(2), 1010).unwrap();

        assert_eq!(engine.true_sponsor(test_uuid(3)), Some(test_uuid(1)));
        assert_eq!(engine.true_sponsor(test_uuid(4)), Some(test_uuid(1)));
        assert!(!engine.true_sponsors.contains_key(&test_uuid(2)));
    }

    #[test]
    fn removing_a_member_with_no_true_sponsor_leaves_its_recruits_with_none() {
        let mut engine = chain_of(&[(2, 1), (3, 1)]);

        engine.remove_member(test_uuid(1), 1010).unwrap();

        assert_eq!(engine.true_sponsor(test_uuid(2)), None);
        assert_eq!(engine.true_sponsor(test_uuid(3)), None);
        assert_eq!(sponsor_on(&engine, 1, test_uuid(3)), Some(test_uuid(2)));
    }

    #[test]
    fn removing_an_owner_rolls_their_recruits_up_in_every_stream() {
        let mut engine = StreamlineEngine::new(choice_config(), 1000);
        let (s, a, b, c, d) = (
            test_uuid(1),
            test_uuid(2),
            test_uuid(3),
            test_uuid(4),
            test_uuid(5),
        );
        engine.add_member(s, test_uuid(99), 1000, None).unwrap();
        engine.add_member(a, s, 1001, None).unwrap();
        let earned = *engine
            .expand_streams(a, 2, 1002)
            .unwrap()
            .new_stream_ids
            .first()
            .expect("the expansion creates a stream");
        engine.add_member(b, a, 1003, Some(earned)).unwrap();
        engine.add_member(c, a, 1004, Some(earned)).unwrap();
        engine.add_member(d, a, 1005, None).unwrap();

        engine.remove_member(a, 1006).unwrap();

        assert_eq!(chain(&engine, earned), vec![b, c]);
        assert_eq!(sponsor_on(&engine, earned, b), None);
        assert_eq!(sponsor_on(&engine, earned, c), Some(b));
        assert_eq!(sponsor_on(&engine, 1, d), Some(s));
        for recruit in [b, c, d] {
            assert_eq!(engine.true_sponsor(recruit), Some(s));
        }
        assert_eq!(engine.validate_restored(), Ok(()));
    }

    #[test]
    fn only_the_removed_members_recruits_change_sponsor_in_a_mixed_chain() {
        let mut engine = chain_of(&[(2, 1), (3, 2), (4, 1), (5, 2), (6, 4)]);
        engine.remove_member(test_uuid(2), 1010).unwrap();

        assert_eq!(sponsor_on(&engine, 1, test_uuid(3)), Some(test_uuid(1)));
        assert_eq!(sponsor_on(&engine, 1, test_uuid(5)), Some(test_uuid(1)));
        assert_eq!(sponsor_on(&engine, 1, test_uuid(4)), Some(test_uuid(1)));
        assert_eq!(sponsor_on(&engine, 1, test_uuid(6)), Some(test_uuid(4)));
        assert_eq!(engine.validate_restored(), Ok(()));
    }

    #[test]
    fn each_stream_hands_recruits_on_by_its_own_sponsor_edge() {
        // Stream 1 is 1, 2, 6, 3. Member 6 was recruited by 1 and member 3 by 2.
        let mut engine = chain_of(&[(2, 1), (6, 1), (3, 2)]);
        // Stream 2 is 2, 4, 7, 5, owned by member 2.
        let stream_id = engine.create_stream(test_uuid(2), 1010);
        let stream = engine.streams.get_mut(&stream_id).unwrap();
        stream
            .tree
            .add_node(test_uuid(4), test_uuid(2), test_uuid(2), 1012)
            .unwrap();
        stream
            .tree
            .add_node(test_uuid(7), test_uuid(4), test_uuid(4), 1013)
            .unwrap();
        stream
            .tree
            .add_node(test_uuid(5), test_uuid(7), test_uuid(2), 1014)
            .unwrap();
        stream.bottom = Some(test_uuid(5));
        for n in [4, 7, 5] {
            engine.user_streams.insert(test_uuid(n), vec![stream_id]);
        }

        engine.remove_member(test_uuid(2), 1020).unwrap();

        assert_eq!(chain(&engine, 1), ids(&[1, 6, 3]));
        assert_eq!(sponsor_on(&engine, 1, test_uuid(3)), Some(test_uuid(1)));
        assert_eq!(chain(&engine, stream_id), ids(&[4, 7, 5]));
        assert_eq!(
            sponsor_on(&engine, stream_id, test_uuid(5)),
            Some(test_uuid(4))
        );
        assert_eq!(engine.validate_restored(), Ok(()));
    }

    #[test]
    fn a_non_root_with_no_sponsor_is_refused_at_restore_and_hands_recruits_to_its_parent() {
        let engine = chain_of(&[(2, 1), (3, 2), (4, 3), (5, 3)]);
        let mut json = serde_json::to_value(&engine).unwrap();
        // Slot 1 is member 2 and slot 2 is member 3.
        let nodes = &mut json["streams"]["1"]["tree"]["arena"]["nodes"];
        nodes[2]["sponsor"] = serde_json::Value::Null;
        nodes[1]["sponsored"] = serde_json::json!([]);
        let mut restored: StreamlineEngine = serde_json::from_value(json).unwrap();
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

        restored.remove_member(test_uuid(3), 1010).unwrap();

        assert_eq!(chain(&restored, 1), ids(&[1, 2, 4, 5]));
        assert_eq!(sponsor_on(&restored, 1, test_uuid(4)), Some(test_uuid(2)));
        assert_eq!(sponsor_on(&restored, 1, test_uuid(5)), Some(test_uuid(2)));
        assert_eq!(restored.validate_restored(), Ok(()));
    }

    #[test]
    fn a_member_whose_sponsor_sits_below_it_is_refused_at_restore_and_hands_recruits_to_its_parent()
    {
        let engine = chain_of(&[(2, 1), (3, 2), (4, 1)]);
        let mut json = serde_json::to_value(&engine).unwrap();
        // Slots 0 to 3 are members 1 to 4. Member 2's sponsor moves from 1 to 4.
        let nodes = &mut json["streams"]["1"]["tree"]["arena"]["nodes"];
        nodes[1]["sponsor"] = serde_json::json!(3);
        nodes[0]["sponsored"] = serde_json::json!([3]);
        nodes[3]["sponsored"] = serde_json::json!([1]);
        let mut restored: StreamlineEngine = serde_json::from_value(json).unwrap();
        assert_eq!(
            restored.validate_restored(),
            Err(SnapshotConsistencyError::SponsorNotAboveMember {
                stream_id: 1,
                user_id: test_uuid(2),
                depth: 1,
                sponsor_id: test_uuid(4),
                sponsor_depth: 3,
            })
        );
        assert_eq!(sponsor_on(&restored, 1, test_uuid(2)), Some(test_uuid(4)));

        restored.remove_member(test_uuid(2), 1010).unwrap();

        assert_eq!(chain(&restored, 1), ids(&[1, 3, 4]));
        assert_eq!(sponsor_on(&restored, 1, test_uuid(3)), Some(test_uuid(1)));
        assert_eq!(sponsor_on(&restored, 1, test_uuid(4)), Some(test_uuid(1)));
        assert_eq!(restored.validate_restored(), Ok(()));
    }

    #[test]
    fn a_member_whose_sponsor_sits_below_it_is_refused_at_restore_and_hands_recruits_to_its_parent_not_the_root()
     {
        let engine = chain_of(&[(5, 1), (2, 5), (3, 2), (4, 1)]);
        let mut json = serde_json::to_value(&engine).unwrap();
        // Slots 0 to 4 are members 1, 5, 2, 3 and 4. Member 2's sponsor moves from 5 to 4.
        let nodes = &mut json["streams"]["1"]["tree"]["arena"]["nodes"];
        nodes[2]["sponsor"] = serde_json::json!(4);
        nodes[1]["sponsored"] = serde_json::json!([]);
        nodes[4]["sponsored"] = serde_json::json!([2]);
        let mut restored: StreamlineEngine = serde_json::from_value(json).unwrap();
        assert_eq!(
            restored.validate_restored(),
            Err(SnapshotConsistencyError::SponsorNotAboveMember {
                stream_id: 1,
                user_id: test_uuid(2),
                depth: 2,
                sponsor_id: test_uuid(4),
                sponsor_depth: 4,
            })
        );
        assert_eq!(sponsor_on(&restored, 1, test_uuid(2)), Some(test_uuid(4)));

        restored.remove_member(test_uuid(2), 1010).unwrap();

        assert_eq!(chain(&restored, 1), ids(&[1, 5, 3, 4]));
        assert_eq!(sponsor_on(&restored, 1, test_uuid(3)), Some(test_uuid(5)));
        assert_eq!(sponsor_on(&restored, 1, test_uuid(4)), Some(test_uuid(1)));
        assert_eq!(restored.validate_restored(), Ok(()));
    }

    #[test]
    fn list_streams_returns_sorted_summaries() {
        let mut engine = StreamlineEngine::new(default_config(), 1000);
        engine
            .add_member(test_uuid(1), test_uuid(99), 1000, None)
            .unwrap();
        engine.expand_streams(test_uuid(1), 3, 1001).unwrap();

        let summaries = engine.list_streams();
        assert_eq!(summaries.len(), 3);
        // Sorted by created_at.
        assert!(summaries[0].created_at <= summaries[1].created_at);
        assert!(summaries[1].created_at <= summaries[2].created_at);
        assert_eq!(summaries[0].id, 1);
    }

    #[test]
    fn list_streams_orders_streams_from_one_expansion_by_id() {
        for _ in 0..64 {
            let mut engine = StreamlineEngine::new(default_config(), 1000);
            engine
                .add_member(test_uuid(1), test_uuid(99), 1000, None)
                .unwrap();
            engine.expand_streams(test_uuid(1), 6, 1001).unwrap();

            let listed: Vec<u32> = engine.list_streams().iter().map(|s| s.id).collect();

            assert_eq!(listed, vec![1, 2, 3, 4, 5, 6]);
        }
    }

    #[test]
    fn get_member_info_returns_all_positions() {
        let mut engine = StreamlineEngine::new(default_config(), 1000);
        engine
            .add_member(test_uuid(1), test_uuid(99), 1000, None)
            .unwrap();
        engine
            .add_member(test_uuid(2), test_uuid(1), 1001, None)
            .unwrap();

        let info = engine.get_member_info(test_uuid(2)).unwrap();
        assert_eq!(info.streams.len(), 1);
        assert_eq!(info.streams[0].stream_id, 1);
        assert_eq!(info.streams[0].position, 1);
    }

    #[test]
    fn member_ids_includes_members_of_a_frozen_stream() {
        let mut engine = seeded_streamline();
        engine
            .add_member(test_uuid(2), test_uuid(1), 1001, None)
            .unwrap();
        for stream in engine.streams.values_mut() {
            stream.frozen = true;
        }
        assert!(engine.stream_count() > 0);
        assert_eq!(engine.unfrozen_streams().count(), 0);

        let mut ids: Vec<Uuid> = engine.member_ids().collect();
        ids.sort();
        assert_eq!(ids, vec![test_uuid(1), test_uuid(2)]);
    }

    #[test]
    fn without_settings_holds_no_streams_and_writes_no_config_key() {
        let engine = StreamlineEngine::without_settings();
        let json = serde_json::to_value(&engine).unwrap();

        assert_eq!(engine.stream_count(), 0);
        assert_eq!(json["next_stream_id"], serde_json::json!(1));
        assert!(json.get("config").is_none(), "{json}");
        assert_eq!(engine.validate_restored(), Ok(()));

        let restored: StreamlineEngine = serde_json::from_value(json.clone()).unwrap();
        assert_eq!(serde_json::to_value(&restored).unwrap(), json);
    }

    #[test]
    fn a_null_config_does_not_read_as_no_settings() {
        let mut json = serde_json::to_value(StreamlineEngine::without_settings()).unwrap();
        json["config"] = serde_json::Value::Null;

        let read = serde_json::from_value::<StreamlineEngine>(json);

        assert!(read.is_err(), "a null config was read as {read:?}");
    }

    #[test]
    fn a_structure_with_settings_still_writes_them() {
        let json = serde_json::to_value(StreamlineEngine::new(default_config(), 1000)).unwrap();

        assert_eq!(json["config"]["freeze_on_demotion"], "freeze_owner");
    }

    #[test]
    fn old_mutations_refuse_a_structure_without_settings_and_change_nothing() {
        type Op = fn(&mut StreamlineEngine) -> Result<(), StreamlineError>;
        let ops: [(&str, Op); 4] = [
            ("add_member", |e| {
                e.add_member(test_uuid(1), test_uuid(9), 1, None)
                    .map(|_| ())
            }),
            ("remove_member", |e| {
                e.remove_member(test_uuid(1), 1).map(|_| ())
            }),
            ("expand_streams", |e| {
                e.expand_streams(test_uuid(1), 2, 1).map(|_| ())
            }),
            ("update_stream_allowance", |e| {
                e.update_stream_allowance(test_uuid(1), 2, 1).map(|_| ())
            }),
        ];
        for (name, op) in ops {
            let mut engine = StreamlineEngine::without_settings();
            let before = serde_json::to_value(&engine).unwrap();

            assert_eq!(op(&mut engine), Err(StreamlineError::NoSettings), "{name}");
            assert_eq!(serde_json::to_value(&engine).unwrap(), before, "{name}");
        }
    }

    /// The same structure with its settings removed.
    fn stripped(engine: &StreamlineEngine) -> StreamlineEngine {
        let mut json = serde_json::to_value(engine).unwrap();
        json.as_object_mut().unwrap().remove("config").unwrap();
        serde_json::from_value(json).unwrap()
    }

    #[test]
    fn a_true_sponsor_below_their_recruit_is_refused_only_with_settings() {
        let mut engine = chain_of(&[(2, 1), (3, 2)]);
        engine.true_sponsors.remove(&test_uuid(3));
        engine.true_sponsors.insert(test_uuid(2), test_uuid(3));

        assert!(matches!(
            engine.validate_restored(),
            Err(SnapshotConsistencyError::TrueSponsorBelowMember { .. })
        ));
        assert_eq!(stripped(&engine).validate_restored(), Ok(()));
    }

    #[test]
    fn a_join_order_cycle_is_refused_only_with_settings() {
        // Stream 1 holds 1 then 3. Stream 2 holds 2 then 4.
        let mut engine = chain_of(&[(3, 1)]);
        engine.create_stream(test_uuid(2), 1005);
        engine.user_streams.insert(test_uuid(4), Vec::new());
        seat_below(&mut engine, 2, 4, 2);
        engine.true_sponsors.clear();
        engine.true_sponsors.insert(test_uuid(1), test_uuid(4));
        engine.true_sponsors.insert(test_uuid(2), test_uuid(3));

        assert!(matches!(
            engine.validate_restored(),
            Err(SnapshotConsistencyError::JoinOrderCycle { .. })
        ));
        assert_eq!(stripped(&engine).validate_restored(), Ok(()));
    }

    #[test]
    fn a_frozen_owned_stream_is_accepted_without_settings() {
        let mut engine = chain_of(&[(2, 1)]);
        engine.config.as_mut().unwrap().freeze_on_demotion = FreezeOnDemotion::NoEffect;
        engine.streams.get_mut(&1).unwrap().frozen = true;

        assert_eq!(
            engine.validate_restored(),
            Err(SnapshotConsistencyError::FrozenStreamUnderNoEffect { stream_id: 1 })
        );
        assert_eq!(stripped(&engine).validate_restored(), Ok(()));
    }

    #[test]
    fn a_sponsor_link_that_skips_a_seat_is_refused_only_without_settings() {
        let engine = chain_of(&[(2, 1), (3, 1)]);

        assert_eq!(engine.validate_restored(), Ok(()));
        let err = stripped(&engine).validate_restored().unwrap_err();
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
    fn a_lone_empty_stream_is_refused_only_without_settings() {
        let engine = StreamlineEngine::new(default_config(), 1000);

        assert_eq!(engine.validate_restored(), Ok(()));
        assert_eq!(
            stripped(&engine).validate_restored(),
            Err(SnapshotConsistencyError::EmptyOwnerlessStream {
                stream_id: 1,
                stream_count: 1,
                member_count: 0,
            })
        );
    }

    #[test]
    fn both_kinds_refuse_the_same_damage_with_the_same_error() {
        use SnapshotConsistencyError as Fault;
        type Damage = fn(&mut StreamlineEngine);

        fn stream(engine: &mut StreamlineEngine, id: u32) -> &mut Stream {
            engine.streams.get_mut(&id).unwrap()
        }
        let user = test_uuid;

        // Stream 1 holds 1, 2 and 3 from the top. Stream 2 holds 1.
        let sound = || {
            let mut engine = chain_of(&[(2, 1), (3, 2)]);
            engine.create_stream(test_uuid(1), 1010);
            engine
        };
        assert_eq!(sound().validate_restored(), Ok(()));
        assert_eq!(stripped(&sound()).validate_restored(), Ok(()));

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
                |e| {
                    stream(e, 1)
                        .tree
                        .add_node(test_uuid(4), test_uuid(1), test_uuid(1), 2000)
                        .unwrap();
                },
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

            let found = engine.validate_restored();

            assert_eq!(found, Err(expected));
            assert_eq!(stripped(&engine).validate_restored(), found);
        }
    }

    #[test]
    fn both_kinds_refuse_a_next_stream_id_of_zero() {
        let mut engine = StreamlineEngine::new(default_config(), 1000);
        engine.streams.clear();
        engine.next_stream_id = 0;

        let found = [&engine, &stripped(&engine)]
            .map(|engine| engine.validate_restored().map_err(|err| err.to_string()));

        let expected =
            Err("the engine will allocate stream 0 next; stream ids start at 1".to_string());
        assert_eq!(found, [expected.clone(), expected]);
    }

    #[test]
    fn both_kinds_refuse_a_stream_with_id_zero() {
        let mut engine = chain_of(&[(2, 1)]);
        let mut stream = engine.streams.remove(&1).unwrap();
        stream.id = 0;
        engine.streams.insert(0, stream);
        for ids in engine.user_streams.values_mut() {
            *ids = vec![0];
        }
        engine.stream_owners.insert(test_uuid(1), vec![0]);

        let found = [&engine, &stripped(&engine)]
            .map(|engine| engine.validate_restored().map_err(|err| err.to_string()));

        let expected = Err("the snapshot holds stream 0; stream ids start at 1".to_string());
        assert_eq!(found, [expected.clone(), expected]);
    }
}
