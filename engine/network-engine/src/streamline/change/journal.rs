//! Records each part of a streamline before its first change in a change set.

use std::collections::HashMap;

use uuid::Uuid;

use crate::streamline::engine::{Stream, StreamlineEngine};
use crate::tree::change::journal::Journal;

/// A stream's prior values.
struct HeldStream {
    owner_id: Uuid,
    frozen: bool,
    bottom: Option<Uuid>,
    tree: Journal,
}

impl HeldStream {
    fn of(stream: &Stream) -> Self {
        HeldStream {
            owner_id: stream.owner_id,
            frozen: stream.frozen,
            bottom: stream.bottom,
            tree: Journal::start(stream.tree.arena()),
        }
    }
}

/// Prior values of everything a stream change set touched.
pub(super) struct StreamJournal {
    next_stream_id: u32,
    opened: u32,
    /// None for a stream this change set opened.
    streams: HashMap<u32, Option<HeldStream>>,
    closed: Vec<Stream>,
    user_streams: HashMap<Uuid, Option<Vec<u32>>>,
    stream_owners: HashMap<Uuid, Option<Vec<u32>>>,
    true_sponsors: HashMap<Uuid, Option<Uuid>>,
}

impl StreamJournal {
    /// Starts a journal for one change set.
    pub(super) fn start(engine: &StreamlineEngine) -> Self {
        StreamJournal {
            next_stream_id: engine.next_stream_id,
            opened: 0,
            streams: HashMap::new(),
            closed: Vec::new(),
            user_streams: HashMap::new(),
            stream_owners: HashMap::new(),
            true_sponsors: HashMap::new(),
        }
    }

    /// How many streams this change set has opened.
    pub(super) fn opened(&self) -> u32 {
        self.opened
    }

    /// Every stream this change set wrote to, in ID order.
    pub(super) fn touched_streams(&self) -> Vec<u32> {
        let mut ids: Vec<u32> = self.streams.keys().copied().collect();
        ids.sort_unstable();
        ids
    }

    /// Every person whose seats this change set wrote to, in ID order.
    pub(super) fn touched_people(&self) -> Vec<Uuid> {
        let mut ids: Vec<Uuid> = self.user_streams.keys().copied().collect();
        ids.sort_unstable();
        ids
    }

    /// Records a stream this change set just opened.
    pub(super) fn record_opened(&mut self, stream_id: u32) {
        self.streams.insert(stream_id, None);
        self.opened += 1;
    }

    /// Records a person's stream list.
    pub(super) fn record_user_streams(&mut self, engine: &StreamlineEngine, user_id: Uuid) {
        self.user_streams
            .entry(user_id)
            .or_insert_with(|| engine.user_streams.get(&user_id).cloned());
    }

    /// Records an owner's stream list.
    pub(super) fn record_stream_owners(&mut self, engine: &StreamlineEngine, owner_id: Uuid) {
        self.stream_owners
            .entry(owner_id)
            .or_insert_with(|| engine.stream_owners.get(&owner_id).cloned());
    }

    /// Records a person's true sponsor, then sets or clears it.
    pub(super) fn set_true_sponsor(
        &mut self,
        engine: &mut StreamlineEngine,
        user_id: Uuid,
        sponsor_id: Option<Uuid>,
    ) {
        self.true_sponsors
            .entry(user_id)
            .or_insert_with(|| engine.true_sponsor(user_id));
        engine.set_true_sponsor(user_id, sponsor_id);
    }

    /// Records a stream, then hands it to `edit` with the journal for its tree.
    pub(super) fn edit_stream(
        &mut self,
        engine: &mut StreamlineEngine,
        stream_id: u32,
        edit: impl FnOnce(&mut Stream, &mut Journal),
    ) {
        let stream = engine
            .streams
            .get_mut(&stream_id)
            .unwrap_or_else(|| panic!("the streams map holds no stream {stream_id}"));
        match self
            .streams
            .entry(stream_id)
            .or_insert_with(|| Some(HeldStream::of(stream)))
        {
            Some(held) => edit(stream, &mut held.tree),
            None => {
                // This journal is never restored.
                let mut unread = Journal::start(stream.tree.arena());
                edit(stream, &mut unread);
            }
        }
    }

    /// Takes a stream out of the structure and keeps it for an undo.
    pub(super) fn close_stream(&mut self, engine: &mut StreamlineEngine, stream_id: u32) {
        let stream = engine
            .streams
            .remove(&stream_id)
            .unwrap_or_else(|| panic!("the streams map holds no stream {stream_id}"));
        self.streams
            .entry(stream_id)
            .or_insert_with(|| Some(HeldStream::of(&stream)));
        self.closed.push(stream);
    }

    /// Puts every recorded value back.
    pub(super) fn restore(self, engine: &mut StreamlineEngine) {
        // Closed streams come back first, so the loop below finds them.
        for stream in self.closed {
            engine.streams.insert(stream.id, stream);
        }
        for (stream_id, prior) in self.streams {
            let Some(held) = prior else {
                engine.streams.remove(&stream_id);
                continue;
            };
            let stream = engine
                .streams
                .get_mut(&stream_id)
                .unwrap_or_else(|| panic!("the streams map holds no stream {stream_id}"));
            stream.owner_id = held.owner_id;
            stream.frozen = held.frozen;
            stream.bottom = held.bottom;
            held.tree.restore(&mut stream.tree);
        }
        for (user_id, prior) in self.user_streams {
            put(&mut engine.user_streams, user_id, prior);
        }
        for (owner_id, prior) in self.stream_owners {
            put(&mut engine.stream_owners, owner_id, prior);
        }
        for (user_id, prior) in self.true_sponsors {
            engine.set_true_sponsor(user_id, prior);
        }
        engine.next_stream_id = self.next_stream_id;
    }
}

fn put(map: &mut HashMap<Uuid, Vec<u32>>, key: Uuid, value: Option<Vec<u32>>) {
    match value {
        Some(value) => {
            map.insert(key, value);
        }
        None => {
            map.remove(&key);
        }
    }
}
