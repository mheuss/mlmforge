# 016: EventStore Design

## The Problem

Domain events need persistent storage. Network Engine rebuilds tree state from event replay (event sourcing). All bounded contexts communicate through domain events (cross-context data flow, decision 004). The legacy system had no event persistence. Events were fire-and-forget function calls. If a handler failed or the system crashed, the event was lost.

Two distinct use cases share the same storage pattern: append-only writes and sequential reads. Event sourcing writes to a single stream and replays in version order. Domain event consumers read across all streams of a category in insertion order. Both need optimistic concurrency to prevent conflicting writes.

## Decisions

### Unified Store

A single `EventStore` handles both event sourcing and domain events. The API is the same: append events to a named stream, read a stream by version, read a category by global position. Stream names distinguish the use case. `commission-period-2026-01` is event sourcing. `order-abc123` is a domain event stream.

We considered separate stores for each pattern. The read/write semantics are identical. Separate stores would duplicate the interface, the schema, the concurrency logic, and the testing. One store with category-based reads covers both cases.

### JSON Envelope

Events use a common `Event` envelope. The payload is `json.RawMessage`. The store writes and reads the payload as opaque JSON. It does not interpret, validate, or deserialize the contents.

```go
type Event struct {
    ID             string
    Stream         string
    Type           string
    Version        int64
    GlobalPosition int64
    Payload        json.RawMessage
    Metadata       json.RawMessage
    Timestamp      time.Time
}
```

Callers marshal their domain events (like `OrderCompleted`) into JSON before calling `Append`. This keeps the store decoupled from domain types. Adding a new event type requires no store changes.

The alternative was a generic `any` payload with type registration. This adds complexity for no benefit. JSON is the wire format. Domain events are already JSON-serializable.

### Category-ID Stream Naming

Streams follow the convention `{category}-{id}`. The category is everything before the first hyphen. `order-abc123` has category `order`. `commission-period-2026-01` has category `commission`.

`ReadCategory` uses this convention to query across all streams of a type. In PostgreSQL, `split_part(stream, '-', 1)` extracts the category. A functional index makes the query efficient without a separate column.

We considered a separate `category` column. The naming convention is simpler. It avoids schema redundancy and forces consistent stream naming across all contexts.

### Optimistic Concurrency

`Append` takes an `expectedVersion` parameter. If the stream's current version does not match, the append fails with a `ConcurrencyError`.

Three modes:
- `expectedVersion = 0`. Stream must be new (no events yet)
- `expectedVersion = N`. Stream must have exactly N events
- `expectedVersion = -1`. Skip the check, append unconditionally

The PostgreSQL implementation enforces concurrency at two levels. The application checks `MAX(version)` before inserting. The `UNIQUE(stream, version)` constraint catches races that slip through the application check. Both produce the same `ConcurrencyError`.

We considered pessimistic locking (`SELECT FOR UPDATE`). Optimistic concurrency is simpler and performs better under low contention, which is the expected case for stream writes. Concurrent writes to the same stream are a bug in most scenarios, not a normal workload.

### Repeated Event IDs

An event ID can be stored once, across all streams. `Append` refuses a repeated ID with a `DuplicateEventIDError` and stores nothing from that append. The error names the event's place in the append and its ID. It does not say where the ID was first used. The expected version is checked first. One that is already stale at that check returns `ConcurrencyError`, even when the ID is also taken. On Postgres, an append that loses a race after the check can return either error.

A caller that uses its request ID as the event ID can therefore save the same request twice and store one event. It passes -1 as the expected version. So the repeat gets this error. On this error, the caller reads its own stream for the ID. If the ID is not there, another event holds it.

`ReadEvent` finds an event by its ID, on any stream. A caller that works out its event ID from its request ID uses this to find an earlier try. It reads before it appends. Two tries at the same moment can both find nothing. `Append` then refuses the second. The rule that makes the ID must stay the same for as long as the events are kept. ADR-029 in `DEVELOPMENT.md` has the Network Engine's rule.

### Claim Keys

An event can carry a `ClaimKey`. The first stream to save an event with a key owns that key. `Append` refuses the key from any other stream with a `ClaimTakenError` and stores nothing. The owner can use its key again. Network Engine uses this so that no two structures share an ID.

The claim commits with the events. In Postgres it is a row in `event_claims`. The claim key is the primary key. An append that meets another stream's open claim waits for it. If the first commits, the second is refused. If the first rolls back, the second goes ahead.

An append takes one claim key at most. It refuses more with `ErrInvalidEvent`. Two appends can therefore never wait for each other's claims.

`Append` checks the expected version first, then the claim, then the event IDs. An append that waits for a claim holds the shared append lock and no event row. The append it waits for has that lock already and never asks for it again. So `SafePosition` cannot deadlock with them.

**A store that replaces this one must save the claim and the events together.**

We considered a trigger on the events table. The rule for naming streams would then live in SQL and in Go.

### Pagination

Both `ReadStream` and `ReadCategory` accept a `limit int64` parameter. A limit of 0 means "read all matching events." A positive limit caps the result set.

`ReadStream` also takes `fromVersion` (inclusive start position within a stream). `ReadCategory` takes `afterPosition` (exclusive cursor against the global insertion order). Together, these support incremental consumption: read a batch, record the last position, resume from there. A reader that must not miss an event reads no further than the [safe position](#safe-read-position).

The 0-means-unlimited convention avoids a separate "read all" method. Callers that need full replay pass 0. Callers that need bounded reads pass a positive value. The PostgreSQL implementation adds `LIMIT $N` to the query only when the limit is positive.

### Safe Read Position

`global_position` comes from a sequence. Two appends can overlap. The one with the higher position can commit first. A reader that saved the higher position would never see the lower one.

In Postgres, `Append` takes a shared advisory lock before it inserts. Appends do not wait for each other on that lock. `DeliverySource.SafePosition` takes the same lock exclusively. That waits for every open append. It then reads the highest position in a statement of its own. No later append can land at or below that number. A reader passes it to `DeliverySource.ReadRange` as `upTo` and never saves a position above it.

Both transactions run at READ COMMITTED. A snapshot taken before the wait would miss an append that finished during it.

`SafePosition` waits at most 2 seconds for the lock. New appends queue behind it for that long plus one indexed read. An append whose own `lock_timeout` is shorter can fail while it queues. It saves nothing. The 2 seconds do not limit the read itself. A `SafePosition` client that goes idle for 2 seconds while holding the lock loses it. Shorter pauses add to the wait.

An append whose client stalls holds the shared lock until its connection dies. Until then `SafePosition` fails after its 2 seconds. Each call queues new appends for that long. Do not retry it in a tight loop.

**Any code that inserts into the events table must take the shared lock.**

A binary built before this lock existed does not take it. While one still runs, `SafePosition` can miss its open appends.

We considered a transaction ID watermark. The database can hand out positions in a different order from transaction IDs. A watermark therefore also needs a new column and a two-part position.

### Platform Ownership

The `EventStore` interface and implementations live in `internal/platform/`, alongside `ConfigStore`, `AuditWriter`, and `JobScheduler`. Platform provides infrastructure. All contexts import from Platform.

We considered putting the interface in a shared contracts package. This contradicts decision 004: interfaces live in the provider's package. We considered putting it in Network Engine since event sourcing is its primary use case. But domain events are system-wide. Platform is the right home for shared infrastructure.

### pgx v5 Driver

The PostgreSQL implementation uses `github.com/jackc/pgx/v5` with `pgxpool` for connection pooling. No `database/sql` abstraction layer.

The project is committed to PostgreSQL (see ADR-005 in DEVELOPMENT.md). There is no need for database portability. pgx provides native JSONB support, connection pooling, and direct access to PostgreSQL-specific features like `split_part` in queries. The `database/sql` abstraction would add indirection without benefit.

### Two Implementations

`PostgresEventStore` for production. `MemoryEventStore` for testing. Both satisfy the `EventStore` and `DeliverySource` interfaces.

The in-memory implementation uses a mutex-protected map and slice. It provides the same behavioral guarantees as PostgreSQL: atomic multi-event appends, version-based concurrency, category matching via first-hyphen extraction.

Each test of behavior both stores share is one body that runs against both. The PostgreSQL run needs a test container. Outside CI it skips when no container starts. In CI a failed start fails the run.

## What We Considered

**EventStoreDB or Kafka.** Purpose-built event stores. Adds operational complexity that is not justified at this stage. The `EventStore` interface is the abstraction point. Enterprise deployments can swap in a specialized store without changing any consumer.

Amended 2026-12-28 by MLM-1326: `mlmforge streamline rebuild-tables` needs the events and the streamline tables in one Postgres database. Another event store needs that command changed first.

**Separate streams table.** A `streams` table tracking current version per stream, avoiding `MAX(version)` queries. Adds a second table to maintain atomically. PostgreSQL's `COALESCE(MAX(version), 0)` is efficient with the unique constraint index. The extra table is premature optimization.

**Snapshot support.** Periodic snapshots to avoid replaying the full event history. Deferred until the commission engine is implemented. The interface does not preclude adding snapshots later.

**Retention and partitioning.** Compact mode (purge after window) vs full mode (retain forever). Deferred to a separate task. The append-only table can be partitioned later without changing the interface.

## What This Enables

- **Event sourcing for tree topology.** Tree mutations are stored as events, and both the adjacency table and the in-memory Rust engine are rebuilt by replaying them. Commission runs, results, and qualification history are not event sourced. They are primary relational data, and `commission_runs` is a mutable row with a `status` and a `superseded_by`. Decision [027](027-provenance-as-primary-data.md) explains why that is deliberate.
- **Domain event persistence.** `OrderCompleted`, `AutoshipProcessed`, and other cross-context events survive process crashes. Consumers can replay from a position to catch up after failures.
- **Audit trail.** Every event is immutable and timestamped. The global position provides a total ordering across all streams.
- **Clean extraction path.** The `EventStore` interface can be backed by PostgreSQL, EventStoreDB, or a message broker. Consumer code does not change. The 2026-12-28 amendment above names one exception.
