# 023: Snapshot Persistence

## The Problem

Tree types in the network engine reconstruct from domain event replay. For the board plan engine, which manages many small boards with cycling history, full replay becomes expensive over time. Server outages and hardware failures require fast recovery.

## Decision

All tree-layer data structures must remain serde-serializable. Snapshot persistence uses `serde_json`. Go handles storage and scheduling.

`take_snapshot` and `restore_snapshot` work on one named structure at a time, not on the whole worker. The handler reads a `structure` param and serializes that entry of `WorkerState.trees`. The loaded plan and every other structure are outside the snapshot, so recovering a worker means restoring each structure and calling `load_plan` again. Go stores the latest snapshot of each tree in `tree_snapshots`, and a write takes a new one every 1000 events (HEU-297).

### Constraint

This constraint covers these types: Arena, Node, UnilevelTree, BinaryTree, MatrixTree, StreamlineEngine, Stream, BoardPlanEngine, BoardSet, and Board. Adding a non-serializable field to any of them breaks snapshot persistence. Function pointers, file handles and runtime-only state are examples. This is a breaking change.

`Line` holds a stream's people. Its `Serialize` and `Deserialize` are written by hand (MLM-1234). It saves only its tree. A new field on `Line` does not survive a save and a load unless both change too. The compiler asks for a value on read. It does not notice that the save leaves the field out.

### Format

JSON via `serde_json`. Debuggable and adequate for the data sizes involved. Format can be swapped to bincode or MessagePack by changing one line — serde derives are format-agnostic.

The envelope around that JSON carries a `format` number beside `tree_type` and `data`. The worker restores only the format it writes. A load that meets any other format deletes the snapshot and replays the stream. Format 2 dropped the matrix tree's holding tank and spillover fields (MLM-554). A tree snapshot holds the tree only. The holding tank lives in Postgres.

### Recovery Flow

1. A write whose projection succeeded takes a snapshot once the stream is 1000 events past the stored one.
2. Go stores the snapshot bytes with the stream version they were taken at.
3. A load restores the snapshot and replays the events after it, through the tree's projected version.
4. A load that cannot use a snapshot deletes it and replays the whole stream.

## What This Enables

- Fast crash recovery without full event replay
- Point-in-time state inspection for debugging
- Board plan viability (many boards with cycling history would make replay impractical)
