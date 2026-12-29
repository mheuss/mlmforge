# Development

## Architectural Decision Records

Significant technical decisions with context and rationale.

### ADR-001: Go + Rust Dual-Language Architecture

**Status:** Accepted

**Context:** MLMForge needs to be both a high-performance commission calculation engine and a full-featured web application platform. The commission engine must walk trees of millions of nodes with predictable performance. The web layer needs high concurrency for API serving.

**Decision:** Use Rust for the Network Engine (commission calculations, tree walking, volume aggregation, bonus computation) and Go for everything else (HTTP API, business logic, all other bounded contexts). Rust engine runs as a subprocess with NDJSON over stdin/stdout (StdioTransport). A gRPC transport can replace this for distributed deployment.

**Consequences:**
- Two languages means two build systems, two test suites, two sets of conventions
- Smaller contributor pool for Rust components
- Exceptional performance for the critical path (commission calculations)
- Go's single-binary deployment enables simple "out of the box" experience
- Clear architectural boundary between the engine and the application layer

### ADR-002: Modular Monolith with Clean Extraction

**Status:** Accepted

**Context:** MLMForge must serve both startups (single binary, minimal ops) and enterprises (independently scaled services). Building microservices from day one adds operational complexity that kills the "works out of the box" goal.

**Decision:** Build as a modular monolith with 8 bounded contexts communicating through well-defined in-process interfaces. Each context owns its own PostgreSQL schema. Contexts can be extracted to independent services by swapping in-process calls for gRPC/NATS without code changes.

**Consequences:**
- Simple deployment for small companies (single binary + single Postgres)
- Requires discipline to maintain context boundaries (no cross-schema joins)
- Extraction to microservices is a deployment decision, not a rewrite
- Schema-per-context adds some complexity to database management
- Interface design is critical. Get it wrong and extraction becomes painful

### ADR-003: Event Sourcing for Commission Engine

**Status:** Accepted

**Context:** Commission calculations in MLM are the source of disputes, regulatory audits, and the most complex business logic. No existing platform provides adequate audit trails or the ability to simulate plan changes.

**Decision:** The Network Engine is fully event-sourced. All commission-relevant activity is stored as immutable events. Current state is derived by replaying events. Two retention modes: Compact (default, 90-day window then snapshot) and Full (indefinite, enables simulation).

**Consequences:**
- Complete audit trail for every commission dollar calculated
- Enables "what-if" compensation plan simulation (killer feature)
- Historical recalculation by replaying events
- More storage required (mitigated by compact mode)
- Steeper learning curve for contributors unfamiliar with event sourcing
- All contexts emit domain events to the event bus (not just the engine)

### ADR-004: Three-Tier Extensibility Model

**Status:** Accepted

**Context:** MLMForge must serve companies with radically different customization needs, from "just configure a plan" to "we need custom business logic in the commission engine."

**Decision:** Three extension tiers ordered by proximity to the core:
1. **Configuration (YAML/JSON).** 90% of companies. Comp plans, ranks, bonuses as data.
2. **WASM plugins.** Hot path extensions inside the Rust engine. Near-native speed, sandboxed.
3. **Webhooks + NATS event bus.** Warm path (sync HTTP) and cold path (async events) for external integrations.

**Consequences:**
- Configuration-first means most companies never write code
- WASM adds complexity but provides safe, fast in-process extensibility
- Webhooks are universally understood and language-agnostic
- NATS event bus provides async integration and observability for free
- Plugin SDK must be well-documented and easy to use

### ADR-005: PostgreSQL as Primary Datastore

**Status:** Accepted

**Context:** Need a database that handles event store, relational data, JSON payloads, and scales from a single instance to distributed deployments.

**Decision:** PostgreSQL for all contexts. Event store implemented as partitioned tables with JSONB payloads. Enterprise deployments can swap in EventStoreDB or Kafka for the event store via the `EventStore` interface.

Amended 2026-12-28 by MLM-1326: `mlmforge streamline rebuild-tables` needs the events and the streamline tables in one Postgres database. Another event store needs that command changed first.

**Consequences:**
- Single database technology simplifies operations for small deployments
- PostgreSQL handles event store patterns well (append-only, partitioned, JSONB)
- Enterprise has a clean upgrade path to specialized event stores
- Schema-per-context within a single Postgres instance is straightforward
- Avoids polyglot persistence complexity in early stages

### ADR-006: Context Boundary Immutability

**Status:** Accepted

**Context:** The legacy system has multiple contexts directly mutating each other's data. Financial sets `user.status`, Commerce creates orders on behalf of billing, Operations modifies order state. This creates hidden coupling, conflicting mutations, and no single audit point for state changes.

**Decision:** Bounded contexts are not directly mutable from outside. All mutations go through the owning context's command interface. If Financial needs to change a user's status, it calls Identity's `StatusTransition` command. Identity validates and applies the change. No context writes to another context's schema.

**Consequences:**
- Every state change has a single audit point in the owning context
- Conflicting mutations are impossible. The owner validates and serializes
- Slightly more ceremony for cross-context operations (command call vs. direct write)
- State machines and validation rules live in exactly one place
- Cleaner extraction to services later. Already communicating via interfaces

### ADR-007: Enrollment Orchestration Pattern

**Status:** Accepted

**Context:** Enrollment touches 5 bounded contexts (Identity, Financial, Network Engine, Commerce, Engagement) in a specific sequence. The legacy system handles this as a 400-line procedural script. Payment failure behavior is not universal. Some companies require payment to succeed before enrollment completes. Others prefer to create the user in a pending state and have CS or the sponsor collect payment later.

**Decision:** Lightweight saga orchestrator living in Identity. The orchestrator knows the company's enrollment policy (payment-required vs. payment-deferred), coordinates the sequence (create user → attempt payment → branch on policy → place on tree → set up autoship), and handles rollback based on progress. Non-critical steps (welcome email, autoship) are fire-and-forget events from the orchestrator. Event choreography rejected because contexts would need to know each other's enrollment policies, creating distributed business logic.

**Consequences:**
- Single place to understand the enrollment workflow
- Configurable payment-failure behavior without changing any downstream context
- Rollback logic is centralized, not distributed
- Identity takes on coordination responsibility beyond just user CRUD
- If similar cross-context orchestrations emerge (e.g., user removal), the pattern can be extracted into a shared orchestration library

### ADR-008: Event Bus Strategy

**Status:** Accepted

**Context:** The system needs domain events for cross-context communication (income recording, rank changes, order completion, etc.). NATS is the target for distributed deployments, but the modular monolith starts as a single binary.

**Decision:** In-process event bus first, extract to NATS when decomposing. Define event interfaces as Go interfaces now. The in-process implementation is function calls behind those interfaces. When a context is extracted to a service, swap in NATS without changing producer or consumer code. This directly follows ADR-002 (modular monolith with clean extraction).

**Consequences:**
- No infrastructure dependency (NATS) required for development or small deployments
- Event interfaces are designed for async semantics from day one (at-least-once, idempotent handlers)
- In-process implementation is simpler to debug and test
- Extraction to NATS is a configuration change, not a code change
- Must resist the temptation to rely on in-process synchronous guarantees that won't exist after extraction

### ADR-009: Sponsor as Tree Relationship

**Status:** Accepted

**Context:** The legacy system stores `sponsor_id` on the user record, but sponsor is fundamentally a tree relationship. It is the parent node in the enrollment/unilevel tree. Sponsors can change (compression when a sponsor drops out). Every tree type (binary, unilevel, matrix, stairstep, streamline) has a parent/upline concept. Storing sponsor on the user record creates a denormalized copy that drifts when tree operations occur.

**Decision:** Remove `sponsor_id` from the user entity entirely. Network Engine owns all tree relationships, including the enrollment tree where "sponsor" equals "parent node." Contexts that need sponsor information query Network Engine's `TreeNavigator` interface. If performance becomes an issue after microservice extraction, add a cached projection then.

**Consequences:**
- Identity knows who you are. Network Engine knows where you sit
- Sponsor compression is a single-context operation (Network Engine only)
- No denormalization drift between Identity and Network Engine
- Contexts that previously joined on `users.sponsor_id` now call `TreeNavigator`
- In the modular monolith, this is a function call. No performance concern
- Clean separation of identity data from network topology data

### ADR-010: Domain Events for Cross-Context Data Flow

**Status:** Accepted

**Context:** Multiple contexts need to record income in Financial (Network Engine for commissions, Commerce for store sales, Engagement for co-op/events). A command-style interface (`Financial.RecordIncome(...)`) creates outbound dependencies from each producer to Financial. The same pattern applies to other cross-context data flows.

**Decision:** Producers emit domain events describing what happened (`CommissionEarned`, `OrderCompleted`, `CoopSharePurchased`). Financial listens and records income internally. This pattern applies generally: contexts announce facts about their domain, interested consumers react. Requires at-least-once delivery with idempotent handlers, dead letter queue for failed processing, alerting, and manual reconciliation tooling in Operations.

**Consequences:**
- Producers are decoupled from Financial's income schema
- Financial decides how to categorize, aggregate, and store income
- Events themselves serve as an audit trail
- Natural fit with event sourcing (ADR-003)
- Eventually consistent. Producers don't get synchronous confirmation of recording
- Dead letter queue and reconciliation tooling are required infrastructure

### ADR-011: Reporting Ownership

**Status:** Accepted

**Context:** The legacy system has 28+ report types spanning all contexts, all living in a single reporting module. Some reports query a single context's data. Others join data across multiple contexts.

**Decision:** Hybrid ownership. Single-context reports live with their owning context (e.g., "commission detail by period" in Network Engine, "product sales by category" in Commerce). Cross-cutting reports that join data from 2+ contexts live in Operations (e.g., "distributor performance" spanning commissions + orders + rank). Each context exposes query interfaces that Operations can call for cross-cutting reports.

**Consequences:**
- Domain experts own their reports and can evolve them independently
- Cross-cutting reports have a clear home (Operations)
- Operations depends on query interfaces from other contexts
- Report ownership is determined by a simple rule: how many contexts does it query?
- Avoids a monolithic reporting module that knows about every context's internals

### ADR-012: Compensation Plan Configuration Storage

**Status:** Accepted. The amendment at the end supersedes part 1.

**Context:** Compensation plan configuration is the primary customization surface for MLMForge. Plans define commission structures, rank hierarchies, bonus programs, qualification rules, and dozens of plan-type-specific options. This configuration surface will grow significantly as new plan types, bonus types, and options are added. The design principles commit to "configuration over code" where 90% of companies customize through data, not programming.

**Decision:** Three-part design.

1. **Hybrid database storage.** Relational tables for the structural skeleton (plans, structures, ranks, bonuses). JSONB columns for detailed configuration within each entity. The relational shell provides queryability and referential integrity for high-level relationships. JSONB absorbs growth in plan-type-specific options without schema migrations.

2. **Typed Rust structs as the engine contract.** The Network Engine receives a fully deserialized, strongly typed `CompensationPlan` struct. The engine never parses YAML, reads from the database, or handles raw JSON. It takes typed config plus events and produces commission results.

3. **Go application layer owns the config pipeline.** YAML file (or admin UI input) → validate against schema → store in PostgreSQL → load from PostgreSQL → deserialize to Rust struct → pass across the subprocess boundary (StdioTransport). Validation, versioning, and persistence are Go responsibilities. The engine is a pure function of config + events.

**Database schema shape:**

Superseded. None of these tables was built. See the amendment at the end.

| Table | Relational columns | JSONB |
|-------|-------------------|-------|
| `compensation_plans` | id, name, version, status, created_at, activated_at, archived_at | none |
| `plan_structures` | id, plan_id, structure_type | config (commission rates, compression, depth, volume settings) |
| `plan_ranks` | id, plan_id, name, ordinal | qualification (volume thresholds, leg requirements, grace periods) |
| `plan_bonuses` | id, plan_id, structure_id, bonus_type | config (rates, depth, windows, eligibility rules) |

**Version lifecycle:** Draft → Active → Archived. Only one version active per plan. Multiple drafts can coexist. Activating a new version archives the current one.

**Immutability rules:**
- Draft versions are freely editable.
- Active and archived versions are immutable. No exceptions.
- To modify an active plan, clone it to a new draft, edit the draft, then activate it.
- Every commission run records the plan version it used. Replay always uses the pinned version.

**Period binding:** New version activation takes effect at the next period boundary by default. An explicit `activate_immediately` override exists for corrections, requires admin confirmation, and leaves an audit trail.

**Consequences:** The amendment below changes four of these.
- Adding new config options requires updating the Rust struct and YAML schema, not a database migration
- Relational shell enables queries like "which plans use binary structures?" without parsing JSONB
- Plan versioning is a new row with a bumped version number. JSONB configs are immutable snapshots.
- Active-means-immutable eliminates ambiguity. No edge cases around "was this version used yet?"
- Clone-to-draft workflow is simple and auditable
- WASM plugin references fit naturally as fields within the JSONB config
- The engine stays pure and testable. Pass in a struct, get commission results out.
- Admin UI forms map to the relational entities. Detail editing works against JSONB within each entity.
- Draft versions can be simulated against historical or synthetic data before activation
- Trade-off: some config lives in JSONB without relational constraints. Validation must happen in the Go layer before storage.

#### Amendment, 2026-12-23: a plan is one document

This supersedes part 1 and its table. Parts 2 and 3 stand.

The four tables were never built. None is planned. A plan is one document. `schemas/compensation-plan.schema.json` defines it. The Go pipeline checks it as a whole. In the engine, `CompensationPlan::validate` rechecks the rules that affect money. The plan hash covers all of the JSON that Go sends to `load_plan`.

Nothing stores a plan yet. When something does, it stores the whole document. The reasons:

- Active and archived versions are immutable. For one document, that is one rule about one value. For four tables, every write to a structure, rank or bonus row has to follow it.
- A commission run pins its plan by hash. A plan kept in four tables has to be put back together in a fixed order before it can be hashed. Row order would then decide whether two hashes match.
- The schema, the wire format, `load_plan` and both validators already take the plan as one value.

A plan's status and its activation and archive dates do not go in the document. They change when a version is activated or archived. The document must stay the same then, because its hash identifies it. The document has no field for the plan's own version number either. Its `version` field is the schema version. Where the version number, status and dates are kept is not decided.

Part 1 wanted tables so that a query could ask which plans use a binary structure. Data derived from the documents could answer that later. None has been built.

A structure in a document has no primary key. Each one carries its identity in the document instead, as a required `id`. References inside the plan use the structure's name. The Go rules refuse a name that the plan does not have.

Three consequences above no longer hold:

- The relational shell answers queries without parsing JSONB.
- Admin UI forms map to the relational entities, with detail editing in JSONB.
- Plan versioning is a new row with a bumped version number. Each version is still its own immutable document. How its number is kept is not decided.

The trade-off now covers the whole plan. No database constraint checks any part of it. Validation must therefore happen before storage.

Where another consequence says JSONB, read it as the plan document.

### ADR-013: Commission Run Integrity and Mid-Period Plan Changes

**Status:** Accepted

**Context:** Commission runs produce financial records that may be paid to distributors. Plan version changes can happen mid-period via the `activate_immediately` override (ADR-012). The system must handle the interaction between immutable commission records, plan version changes, and payout state without losing audit trail or creating inconsistent financial data.

**Decision:** Commission runs and their records are immutable. Mid-period plan changes are handled differently based on payout state.

**Commission run data model:**
- Every commission run records the period, plan version, and status. It also records the saved structure that each plan structure used (ADR-030).
- Every commission record traces back to the run that produced it via `run_id`.
- Runs have a `superseded_by` field linking a voided run to its replacement.

**Mid-period change handling:**

1. **No run has executed this period.** No conflict. Next run uses the new version.
2. **Run completed, commissions unpaid.** Old run is voided (not deleted). New run executes against the same period with the new plan version. Payout process only sees the new results. The period lag (`payout_lag_days`) provides a natural buffer for this scenario.
3. **Run completed, commissions paid.** Old run remains as historical fact. New run executes and produces adjustment records. Adjustments are the per-distributor delta between old and new results. Positive adjustments are added to the next payout cycle. Negative adjustments are deducted from future payouts.

**Adjustment records are first-class entities.** They reference both the original run and the replacement run. They are not manual overrides or hacks. The payout process checks for pending adjustments before disbursing.

**Consequences:**
- Complete audit trail. Every commission traces to a run, every run traces to a plan version.
- Voided runs are archived, never deleted. Full history is preserved.
- Adjustment records make mid-period changes transparent and auditable.
- Negative adjustments (clawbacks) are operationally sensitive. Admin UI must surface clear warnings before triggering scenario 3.
- A rerun pays on the saved structures that the period's earlier runs recorded. A caller has to accept any difference (ADR-030).
- The engine remains pure. It runs config + events → results. Voiding, re-running, and delta calculation are Go application layer responsibilities.
- Period lag serves as a natural safety net. Most mid-period corrections land in scenario 2, not scenario 3.

### ADR-014: Streamline Compensation Configuration

**Status:** Accepted

Full document: [`content/design-rationale/014-streamline-compensation-config.md`](content/design-rationale/014-streamline-compensation-config.md)

**Summary:** Streamline uses linear chains (streams) instead of trees. Each stream is a separate arena with width=1. Dynamic compression is the defining mechanic: each level has its own minimum rank requirement. Distributors can hold positions on multiple streams. Monoline is a streamline variant with a single stream.

### ADR-015: Compensation Plan Schema and Wire Format

**Status:** Accepted

Full document: [`content/design-rationale/015-compensation-plan-schema-and-wire-format.md`](content/design-rationale/015-compensation-plan-schema-and-wire-format.md)

**Summary:** YAML field names are the canonical wire format. Rust uses `#[serde(rename)]` to match. Go passes names through with zero translation. JSON Schema (Draft 2020-12) validates structure. It refuses a setting it does not define (MLM-1352). Go validates business rules. Five structural differences (structure tagging, donated placement, streamline levels, binary mode tagging, binary placement key rename) require Go translation.

### ADR-016: EventStore Design

**Status:** Accepted

Full document: [`content/design-rationale/016-eventstore-design.md`](content/design-rationale/016-eventstore-design.md)

**Summary:** A single EventStore in Platform handles both event sourcing (Network Engine) and domain events (all contexts). JSON envelope with `json.RawMessage` payload. Streams named `{category}-{id}` for efficient cross-stream queries. Optimistic concurrency via expected version parameter. PostgreSQL implementation uses pgx v5 with JSONB. In-memory implementation for testing. An event can carry a claim key. Only one stream may own a key (MLM-1346).

### ADR-017: Commission Calculation Architecture

**Status:** Accepted

Full document: [`content/design-rationale/017-commission-calculation-architecture.md`](content/design-rationale/017-commission-calculation-architecture.md)

**Summary:** Seven architectural decisions for all commission calculators. Snapshots carry facts, calculators apply rules. A flat, ungrouped `earnings` list inside a `CommissionCalculationResult`. Two-phase prep+walk pattern. Matrix reuses the unilevel walk (only difference is effective depth ceiling). No shared trait until three concrete implementations exist. Compression is part of the walk, not post-processing. Strict on caller-supplied state, upline snapshots and restored engine indexes included, which reversed the earlier leniency about missing upline nodes on 2026-09-10.

### ADR-018: Config Pipeline

**Status:** Accepted

Full document: [`content/design-rationale/018-config-pipeline.md`](content/design-rationale/018-config-pipeline.md)

**Summary:** The Go validation pipeline runs five stages in order: JSON Schema validation, YAML unmarshal, commission resolution (two-pass parsing by structure type), business-rule validation (with error/warning severity), and structural translation to Rust-compatible JSON. A `Commission` marker interface provides compile-time safety for the seven commission types.

### ADR-019: NDJSON Protocol

**Status:** Accepted

Full document: [`content/design-rationale/019-ndjson-protocol.md`](content/design-rationale/019-ndjson-protocol.md)

**Summary:** The Go/Rust subprocess protocol uses NDJSON (one JSON object per line) over stdin/stdout. Requests carry an `id` and `op` field. Responses carry the same `id` with an `ok` boolean. A fixed error code taxonomy (`STRUCTURE_NOT_FOUND`, `USER_NOT_FOUND`, `INVALID_PARAMS`, etc.) enables typed error handling on the Go side. The Rust worker recovers from panics via `catch_unwind`. Go supports context cancellation for blocked reads. JSON object key order is explicitly not part of the contract; Go decodes by struct tag and must not depend on it (HEU-648). It is also not stable: since HEU-743 removed the `serde_json::Value` hop, `HashMap`-backed fields emit in an order fixed per map instance. Snapshotting the same live structure twice is reproducible. A rebuilt or restored copy of it is not. Array element order is outside the contract too, unless the op that returns the array defines one. Go must not depend on an order the op does not define.

### ADR-020: Tree Topology Separation

**Status:** Accepted

Full document: [`content/design-rationale/020-tree-topology-separation.md`](content/design-rationale/020-tree-topology-separation.md)

**Summary:** Tree structures are pure topology. They enforce shape constraints and provide traversals but contain no placement logic, holding tank knowledge, or business rules. The Go platform layer decides where to place a node. The tree validates the position and wires it up. Sponsor edges are topological data stored alongside placement edges for cache-friendly traversal during commission calculations. Since MLM-554, Go also decides where a removal moves each surviving node and who sponsors each recruit whose sponsor leaves. Go keeps the holding tank in Postgres. Since MLM-1234, Go decides every streamline change too. Since MLM-1235, Go decides every board plan change. The engine holds no settings for either.

### ADR-021: Tree Persistence as Event Projection

**Status:** Accepted

Amended 2026-10-14 by HEU-297: startup no longer bulk-loads the adjacency table.

Amended 2026-12-25 by MLM-1234: a streamline is saved the same way. Its events are the source of truth. The `streamlines`, `streamline_streams`, `streamline_seats` and `streamline_members` tables (migration 000020) and the engine are projections of them. A streamline's writer calls the engine itself. It has no consumer.

**Rolling back migration 000020 makes every changed streamline unusable until its rows are rebuilt. Applying it again creates empty tables.** The rollback keeps the events. The writer of a changed streamline then refuses to load it, change it or reject its last event.

Amended 2026-12-28 by MLM-1326: `mlmforge streamline rebuild-tables` writes one streamline's rows again from its events. After the migration is applied again, run it once for each streamline that has no rows. Read UC-NET-060 in `docs/use-cases/network-engine.md` first. It has the steps and the limits. This query lists those streamlines:

```sql
SELECT substr(e.stream, 12) AS streamline_id
  FROM events e
 WHERE e.stream LIKE 'streamline-%'
   AND e.version = 1
   AND NOT EXISTS (SELECT 1 FROM streamlines s WHERE 'streamline-' || s.structure_id = e.stream);
```

Amended 2026-12-26 by MLM-1235: a board plan is saved the same way. Its events are the source of truth. The engine and five tables are projections of them. The tables are `board_plans`, `boards`, `board_seats`, `board_members` and `board_cycles`. Migration 000021 adds them. A board plan's writer calls the engine itself. It has no consumer.

**Rolling back migration 000021 makes every changed board plan unusable. Applying it again does not fix that.** The rollback keeps the events. Nothing puts the table rows of a changed board plan back. Its writer then refuses to load it, change it or reject its last event. MLM-1364 is the ticket for a rebuild command.

Amended 2026-12-26 by MLM-1346: one ID belongs to one tree, streamline or board plan. The first event of each claims its ID in the `event_claims` table. The claim commits with the event. The database refuses a second claim. So the rule holds even when a writer has lost its lock. A create of another kind that loses answers `structure_id_in_use` and saves nothing. When both creates are the same kind, the second save gets the concurrency error and stores nothing. That has not changed.

Migration 000022 adds the table and claims the ID of every structure already saved. It fails when two saved structures share an ID. The tables stay as they were. The migration record is left dirty at 22. To recover:

1. List the shared IDs. The error names only one of them.

   ```sql
   SELECT lower(structure_id) AS structure_id, string_agg(stream, ', ' ORDER BY stream) AS streams
   FROM (
       SELECT stream, substring(stream FROM
           '^(?:tree|streamline|board)-([[:xdigit:]]{8}(?:-[[:xdigit:]]{4}){3}-[[:xdigit:]]{12})$') AS structure_id
       FROM events
       WHERE version = 1
   ) AS first_events
   WHERE structure_id IS NOT NULL
   GROUP BY 1
   HAVING count(*) > 1;
   ```

2. Decide which structure keeps each ID. No command removes the other one. Someone has to delete it by hand. Take a backup first. Delete in one transaction.

   **Delete events by the exact stream name, never by the ID. Both structures have the same ID.**

   A tree also has a `refusal-<id>` stream. A streamline also has a `streamline_refusal-<id>` stream. Delete those events with the structure's own.

   | Kind | Tables that hold its rows |
   |---|---|
   | Tree | `tree_nodes`, `holding_tank`, `tree_projections`, `case_entries`, `cases` |
   | Streamline | `streamlines`, `streamline_streams`, `streamline_seats`, `streamline_members` |
   | Board plan | `board_plans`, `boards`, `board_seats`, `board_members`, `board_cycles` |

   - Before you choose, look for the ID in `structure_links.saved_structure_id`, `board_plans.sponsor_tree_id` and `cases.tree_id`. A plan, a board plan or an open case can depend on the structure you delete.
   - Delete a tree's `case_entries` before its `cases`. An entry finds its case by `case_id`.
   - Before you delete the events in `tree-<id>` and `refusal-<id>`, delete the rows in `event_deliveries_parked` and `case_events` that have their `event_id`. A parked event that is gone fails on every later delivery run.
   - Delete the ID's rows in `tree_snapshots` and `tree_snapshot_attempts` too. Both tables find a row by the ID alone. The structure that stays then loads from its events.
   - Keep the rows in `commission_run_structures` and `rank_evaluation_structures`. They record past runs.
3. Run `mlmforge migrate reset-dirty`. It sets the record to 21, clean.
4. Run `mlmforge migrate up`.

The migration waits for open saves. New saves wait behind it. To limit that wait, set `lock_timeout`, for example `PGOPTIONS='-c lock_timeout=5s' mlmforge migrate up`. `PGOPTIONS` is ignored when the database URL has an `options` parameter. Then add `lock_timeout=5s` to the URL as its own parameter. When the time runs out, the command prints `canceling statement due to lock timeout`. It adds no table. Run `mlmforge migrate version` to see the record. If it reads 22, dirty, run steps 3 and 4 to try again. If it is clean, run step 4.

**Stop every binary built before this change. Then migrate. Then start the new one.**

An old binary saves no claim. A new binary cannot create a structure until the migration has run. This query lists the saved structures that have no claim. After a deploy in that order it returns no rows.

```sql
SELECT claim_key, stream
FROM (
    SELECT 'structure:' || lower(substring(stream FROM position('-' IN stream) + 1)) AS claim_key, stream
    FROM events
    WHERE version = 1
      AND stream ~ '^(tree|streamline|board)-[[:xdigit:]]{8}(-[[:xdigit:]]{4}){3}-[[:xdigit:]]{12}$'
) AS saved
WHERE NOT EXISTS (
    SELECT 1 FROM event_claims AS c WHERE c.claim_key = saved.claim_key AND c.stream = saved.stream
);
```

If it returns rows, look for an old binary that is still running, and stop it. Then put `INSERT INTO event_claims (claim_key, stream)` above the query and run it again. That saves the missing claims. If it fails on a duplicate key, run the query in step 1. If it lists the ID, two saved structures share it. Follow step 2 and delete the claim of the structure you removed. If it does not list the ID, the claim that holds the key is wrong or left over. Delete that claim. In both cases, run the insert again afterward.

Stop the new binary before you roll back migration 000022. The rollback drops the claims. Applying the migration again claims the saved IDs again. It fails if two structures share one by then.

**After migration 000022, deleting a structure's events by hand means deleting its `event_claims` row too.**

Until that row is gone, no other kind of structure can use the ID. Find the row by its `stream`, not by its key. Another structure can hold the key.

**Context:** Tree topology lives in the Rust engine's in-memory arena at runtime. The engine is ephemeral. Without persistence, tree state is lost on restart and invisible to reporting tools.

**Decision:** Tree mutations are events appended to the EventStore (extends ADR-003). A synchronous in-process consumer projects each event into two targets: a PostgreSQL adjacency table (the read model for reporting and admin tools) and the Rust engine (the runtime authority). The EventStore is the single source of truth. The adjacency table and engine are derived projections that can be rebuilt from events.

**Consequences:**
- The EventStore owns durability. The adjacency table and engine are rebuildable.
- Every placement checks, appends, applies, then projects. The writer asks the engine whether the change applies. The writer then appends the event. The consumer applies it in the engine once, then writes the store. A failed apply leaves the store untouched. The event stays in the stream for the next delivery.
- A removal is a `nodes_changed` event. It also calls the engine first, since HEU-766. A removal repairs the sponsor edges pointing at the dying node. Go's removal planner picks each new sponsor. The event carries it. The store writes commit together afterwards. See [030](content/design-rationale/030-sponsor-continuity-on-removal.md).
- Since MLM-1251, the store also holds each tree's holding tank, in `holding_tank` (migration 000013). `ProjectChange` enters the users a removal sends to the tank in the transaction that tombstones them. `ProjectInsert` closes a user's open tank entry in the transaction that places them. `ProjectRejection` reopens any entry the rejected event closed. `TreeWriter.Place` refuses a user with an open entry. `TreeWriter.PlaceFromTank` places them. Projecting that placement closes the entry (MLM-1242). `ProjectTankDrop` closes a user's active tank entry for a `tree.tank_entry_dropped` (MLM-1007). `HoldingTank` lists the open entries in the order the tree's policy gives. Policy v1 lists users in the order they first joined the tree, with ties by user ID.
- Since HEU-297, every load builds the engine from the event stream, restoring a stored snapshot when one is usable. Before HEU-297 it bulk-loaded the adjacency table in depth order.
- Since HEU-914, `tree_snapshot_attempts` (migration 000011) holds each tree's last snapshot attempt that reached the engine. It records the version, whether the store kept the snapshot, and what the attempt observed. A write past the 1000-event threshold skips the snapshot while its version is less than 1000 past that attempt. A failed attempt always counts. A stored attempt counts when the load could not read the snapshot, kept one at or past it, or projected a version at or past it. A failed attempt replaces a stored one at any version. The attempt is recorded on a detached context. A take or put the caller cancelled counts as a failed attempt. Limits:
  - While reading the last attempt fails, no snapshot is taken. Load replay grows without a bound. Every write past the threshold warns.
  - While recording an attempt fails, every write past the threshold takes the snapshot again.
  - When the snapshot read fails, the backoff saves only the take. Every load still replays the full stream.
  - When a load drops a snapshot, no snapshot is taken until the stream is 1000 past the dropped one. Each load in between replays the full stream. Each write that skips the snapshot warns. When the snapshot read failed, the warning is that read's error (HEU-1022).
  - A database restore from backup can leave `tree_snapshot_attempts` ahead of the stream. A failed attempt there makes every write past the threshold skip with a warning until the stream is 1000 past it. While the snapshot read fails, a stored attempt there makes those writes skip. Their only warning is the read's error. Once the stream passes it, they skip again until the stream is 1000 past it. A skip whose load used no snapshot warns that it skipped, unless the snapshot read failed. That read's error is then the warning. While the snapshot read succeeds and the stream is below it, the backoff ignores it. A snapshot that every load drops is then taken on every write past the threshold.
- The synchronous consumer is the initial implementation. If projection latency becomes a concern, the consumer can be made asynchronous without changing the event schema.
- Projection is idempotent for the event currently in flight. HEU-576 added this. The writer redelivers the stream's last event only when the store is one version behind it. A redelivered placement whose row the store already holds completes when that row is active and carries the event's ID. Any other row is refused. A redelivered removal goes to the engine first. When the engine refuses it, the delivery fails. The store is untouched. The consumer also refuses a placement or removal whose `tree_type` disagrees with the type that version 1 records, as unprojectable. Then `reject-event` can clear it (HEU-942). `reject-event` cannot clear a mismatched event the store applied before HEU-942 when replay is the only check that refuses it. The consumer also refuses an event whose user, parent or sponsor ID is not a canonical UUID. It also refuses the nil UUID where one is not allowed. That refusal is unprojectable. Then `reject-event` can clear it (HEU-933). An event the store applied before HEU-933 with a non-canonical ID fails replay. Replay's refusal is not evidence. `reject-event` cannot clear such an event when replay is the only check that refuses it. A redelivered removal arriving after a later placement landed in full is below the tree's projected version. The consumer refuses it before the engine call. The store also refuses it (HEU-857). The remaining cases where a redelivery is refused or unsafe are tracked separately.
- Decided on HEU-820, built under HEU-811. A tombstoned row carries the ID of the event that removed it, in `removed_by_event_id` (migration 000007). The column is null while the row is active. `ProjectChange` compares a removal's event ID against `removed_by_event_id`, not against `tree_nodes.id`. `tree_nodes.id` holds the placing event's ID. The two can never match. The stamp says which event removed a row. It does not order several removals of one user. HEU-789 asks that question. When a removal tombstones no active row, `ProjectChange` reads the rows its event already stamped. The removal is already projected when those rows are exactly its users. Its tank entries must also be exactly its tanked users. An already-projected removal changes no row. Any other removal whose tombstones do not match its users fails with `RemovalMismatchError`.
- The column has no backfill. No tombstone predates it. Migration 000007 must be applied before `TreeWriter` runs.
- Decided on HEU-857. `tree_projections` (migration 000009) holds each tree's projected version. The consumer writes through `ProjectInsert`, `ProjectChange` and `ProjectRejection`, which check it. `TreeStore` declares no write that skips the check (HEU-864). The table has no backfill. A tree created before it has no projection row. The writer refuses it once its stream passes version 1. Such databases are recreated.
- Every tree write goes through `TreeWriter` (HEU-301). It holds a per-tree Postgres advisory lock from before the load until projection returns. The lock sits on a connection of its own, outside the stores' pool. `HandleEvent` is therefore serialized per tree while the writer holds its lock. That is the answer HEU-777 asked to have written down. A writer whose lock connection dies mid-write loses that serialization. A second writer can then take the lock while the first is still writing. The store's projected version keeps that safe. The store refuses a projection below it. The writer refuses to append unless the stream's last event is at that version or one past it (HEU-857). [Design rationale 030](content/design-rationale/030-sponsor-continuity-on-removal.md) says what the store holds in the cases the tests cover.
- The lock is cheap because a CLI invocation lasts seconds. A long-lived service that holds a connection for every tree operation is a different proposition. Whoever builds one re-examines the lock rather than inheriting it.
- The engine is scratch per invocation. The writer rebuilds the tree from its event stream under the lock before every write, starting from a stored snapshot when one is usable. What HEU-789, HEU-807 and HEU-813 record as unreachable under the writer holds only while that is true. So does HEU-777's repair, which redelivers a removal to an engine rebuilt from the stream.
- Since HEU-582, matrix removal reaches the store. The worker reports every node the removal moved. `ProjectChange` tombstones the removed set and applies the moves in one transaction. When a removal's projection did not commit, the next write or `tree load` redelivers the event. That load builds a fresh worker only to the projected version, so the worker lacks the removal and can apply it. Like HEU-777's repair, that holds only while the engine is scratch per invocation. Whoever builds a long-lived worker re-examines removal redelivery. HEU-298 would need a long-lived worker.

### ADR-022: Migration Framework

**Status:** Accepted

**Context:** Database schema was managed inline via `CreateSchema()` methods that executed raw DDL. This approach has no version tracking, no rollback capability, and no way to coordinate schema changes across deployments.

**Decision:** Use golang-migrate with versioned SQL files in `migrations/`. A CLI command (`./mlmforge migrate up/down/version/reset-dirty`) applies, rolls back or inspects migrations, and resets a dirty record. `reset-dirty --after-failed-down` resets the record after a failed down. In production, migrations run as a Kubernetes Job before application pods start. Schema changes follow the backward-compatible expand-and-contract pattern: add new columns/tables first (expand), deploy code that uses them, then remove old columns/tables (contract) in a later migration.

**Consequences:**
- All DDL lives in versioned, reviewable SQL files. No inline schema management.
- Rollback is explicit via `migrate down`. Each migration must have a working down file.
- The expand-and-contract pattern means zero-downtime deployments but requires two migrations for breaking schema changes.
- Replaces the `CreateSchema()` approach. Existing inline DDL was moved to migration 000001.
- `migrate reset-dirty` recovers from a failed `migrate up`. It moves a record of "N, dirty" to the migration before N, clean. That is correct only while each up file runs as one implicit transaction. Under that condition, a failed up at N leaves the schema at N-1. A failed write of the record after the file committed also leaves "N, dirty", with N applied. So the CLI tells the operator to run `reset-dirty` only when the error shows Postgres refused the migration file itself. Its later dirty-record text defers to that instruction and spells out no steps. SQLSTATE `40003` does not count as a refusal, after a failed `up` or a failed `down`. When the output of the failed run is lost, the CLI cannot tell which case applies and gives no recipe. A failed write of the record after `up` or `down` ran its file leaves the record dirty. The failed run cannot tell whether the file's commit landed. So the CLI gives no recipe. It tells the operator not to run `reset-dirty` in either form. Recovery needs a person to compare the schema with the migration files and correct `schema_migrations` by hand. `reset-dirty` reads and writes the record under the mlmforge migration lock.
- These checks hold that assumption. A unit test fails when an up or down file contains `BEGIN`, `COMMIT`, `ROLLBACK`, `ABORT`, `CONCURRENTLY`, `CALL`, `START TRANSACTION`, `END TRANSACTION`, `END WORK` or `PREPARE TRANSACTION` as a whole word, in any case. The test guards those named forms only. A bare `END` is not guarded. Both forms of `reset-dirty` assume two things. A migration file is never edited, renumbered or removed after it has been applied anywhere. Every version has an up file and a down file. A guard test checks the pairing. `up`, `down` and `reset-dirty` refuse a database URL that turns on `x-multi-statement`.
- A failed `migrate down` whose error shows Postgres refused the file prints `reset-dirty --after-failed-down`. That command moves the record forward one migration, clean. It is correct only while each down file runs as one implicit transaction.
- Every migrate command takes the mlmforge migration lock before golang-migrate touches the record. It is a session advisory lock held on the connection golang-migrate then uses. Two migrate commands exclude each other whatever form their URLs name the database in (HEU-861). `up` and `down` also hold golang-migrate's own lock for their whole run. Another migration client cannot apply a file between two of mlmforge's. When golang-migrate's lock fails, `up` and `down` report it without recovery text (HEU-860). Another client can take golang-migrate's lock after the driver opened. Then `up`, `down` and `reset-dirty` wait until a second signal ends them.
- The first SIGINT or SIGTERM ends a connect, a wait for the mlmforge lock, or the driver open at once. The first signal also stops `up` after the running file. The second ends the process (HEU-835). The driver open waits behind any client holding golang-migrate's lock. Every migrate session sets `client_connection_check_interval`. When the process is killed, the server rolls the running file back. A value set in the URL or in `PGOPTIONS` overrides it. A killed `up` leaves "N, dirty" with the schema at N-1. A killed `down` leaves "N-1, dirty" with the schema at N. A network that dies without closing the TCP connection is not covered. The file may then commit. The record does not show which case happened. Before running `reset-dirty` after a killed or lost run, compare the schema with migration file N.
- Migrate needs Postgres 14 or later. It also needs a direct or session-pooled connection. A transaction-pooling proxy can run the session advisory lock and the migration on different server sessions. The check interval needs a server platform that supports `client_connection_check_interval`. A connection pooler in front of the server must pass the `options` startup parameter through. Every migrate command refuses `x-migrations-table`, `x-migrations-table-quoted`, `x-statement-timeout`, `x-multi-statement-max-size`, and an `x-multi-statement` value that is neither true nor false.
- `migrate up` skips a migration numbered below the database's version, and reports success. The record holds one version, not a list of what ran (MLM-1378). CI catches this before merge instead. `scripts/check-migration-numbers.sh HEAD^1` runs in the Go job. It fails when a migration file new since main is numbered at or below main's highest. It also fails when two files share one number and direction. A renamed migration counts as new. It fails unless its new number is above main's highest.
- **To renumber when another branch merges a migration first:** merge main into your branch. `git mv` both files to the next free number. Update everything that names the old number. Push. This is safe only while the migration has not been applied to a shared database.
- The check can be stale. A pull request is checked against main as it was when CI ran. If another pull request adds a migration and merges first, the push run for the later merge reports the clash. What follows depends on the numbers.
  - **Same number:** every later push run fails, and so does every pull request's CI, until one migration is renumbered.
  - **Lower number:** only that one push run fails. Later runs pass while main still holds the out-of-order migration.
  - Either way, renumber as soon as a push run fails.
- After a rebase merge of several commits, the push run compares only the last commit with the one before it.

### ADR-023: Soft Delete for Tree Topology

**Status:** Accepted

**Context:** When a distributor is removed from a tree, the placement history has reporting and audit value. Hard deletes would destroy this history.

**Decision:** Use a `removed_at` timestamp column instead of hard deletes. Active-node queries filter on `removed_at IS NULL`. A partial unique index on `(tree_id, user_id) WHERE removed_at IS NULL` enforces uniqueness for active nodes while allowing historical duplicates (a user removed and later re-placed).

**Consequences:**
- Placement history is preserved for reporting and compliance audits.
- Active-node queries use the partial index for efficient lookups without scanning removed rows.
- Historical queries can include removed nodes by omitting the `removed_at IS NULL` filter.
- Table size grows over time. If this becomes a concern, archival of old removed rows is a future optimization.

### ADR-024: Rank Evaluation Architecture

**Status:** Accepted

**Context:** The Rust commission engine takes `DistributorSnapshot { rank: String, ... }` as input but no code in the repo computes that rank. The Rust config has a fully formed `RankDefinition` shape, but no evaluator reads it. Three rank-epic sibling tickets (HEU-444 distributor count predicates, HEU-445 history persistence, HEU-446 windowed/tenure) cannot ship until per-period rank evaluation exists. The architectural question is where evaluation lives, given that tree walks (for GV, leg volumes, distributor counts) live in the Rust engine and Go has no in-process tree access.

**Decision:** Rank evaluation lives in the Rust engine as a top-level `src/rank/` module, peer to `commission/` and `tree/`. It is exposed as a standalone NDJSON worker op `evaluate_ranks`, matching the convention every other engine operation already follows. The evaluator iterates rank evaluation to a least fixpoint (see design-rationale 026) so a distributor's rank evaluation can rely on already-computed descendant ranks for `DistributorCountRequirement.min_rank`. Inputs are a new `EvaluationInputs` type carrying per-distributor primitives plus volume sources; the plan and trees come from `WorkerState`. Output is `HashMap<UserId, EvaluatedRank>` where `EvaluatedRank` is either `Qualified { rank, ordinal }` or `Unranked`. The existing `DistributorSnapshot.rank: String` field stays as an opt-in override path for what-if simulation.

**Consequences:**
- Tree-aware predicates run in-process where the trees live. No N round-trips per distributor over NDJSON.
- The engine becomes self-sufficient. Callers no longer need to source rank from "somewhere" before running commission.
- Rank evaluation is a peer concern to commission, not a sub-concern. The module layout reflects that.
- Rank evaluation iterates to a least fixpoint (HEU-460), not a single pass. Passes repeat over an accumulating descendant-rank map until no rank changes, bounded by a pass-count guard that returns `RankEvaluationDidNotConverge`. Predicates that read descendant ranks must stay monotone so the loop converges. Predicates that depend on ancestors would widen the model and require rethinking.
- Aspirational rank types in `internal/networkengine/types.go` (`RankGroup`, `RankDescriptor`, `QualificationRule`, `QualificationStatus`, `RuleProgress`, `RankEvent`, `Rank`) are deleted. The Go side uses thin wire DTOs over the Rust types, matching the established pattern for tree, commission, and snapshot ops.
- Streamline and board plan structures are excluded from rank evaluation in HEU-443. They do not expose `TreeNavigator` and rank semantics for those structures differ enough that bolting on evaluation now would be premature.
- Backward compat for callers that already supply `DistributorSnapshot.rank` directly is preserved. No commission flow is forced to use the new op.
- Every plan's lowest rank requires nothing. Its structure entries set no personal, group or retail volume, no distributor count and no leg quality. A per-leg volume cap is allowed, fixed or as a fraction. It requires no products and has no window or tenure. Go `validateRanks` and the engine's `CompensationPlan::validate` both refuse a plan that breaks this, and name the rank (HEU-761).
- Every plan's rank ordinals are strictly ascending in list order, from 1 to 65535, and no two ranks share a name. No rank sets a negative volume threshold. Go and the engine both refuse a plan that breaks this (HEU-646, HEU-752, HEU-753, HEU-974).
- The evaluator never evaluates the lowest rank. Every distributor in the inputs holds at least that rank, including a distributor in no registered tree. `Unranked` is unreachable from `evaluate_ranks` for a plan with any rank. The variant stays, and Go still sends an Unranked history period as a nil ordinal.
- `evaluate_ranks` takes `structures`, a map from plan structure ID to the name the worker holds that structure under. It refuses a map that leaves out a structure a rank above the lowest names. It also refuses an ID the loaded plan does not have (MLM-774).
- `evaluate_ranks` refuses inputs that leave out a member of any tree a rank above the lowest names. The error names the lowest missing user ID. Distributors outside those trees are allowed (HEU-965).
- A distributor missing from a tree that a rank names does not make the evaluation fail. Design-rationale 026 has the rule (MLM-1338).
- The `DistributorSnapshot.rank` override path does not accept "unranked". Every calculator that takes snapshots refuses a snapshot rank the plan does not define. A caller that builds commission snapshots from rank evaluation must use the evaluated rank's name. Every evaluated distributor has one.

---

### ADR-025: Go Toolchain and Scanner Pinning

**Status:** Accepted

**Context:** Four Go version numbers disagreed. `go.mod` declared `go 1.25.0` with `toolchain go1.25.11`, CI pinned 1.25.13, and developer machines ran whatever mise last installed. A local `govulncheck` reported nine findings where CI reported zero. Five were standard-library advisories that existed only on the local toolchain. Four of those traced into production code. They read as the serious half of the report. A local `go mod tidy` once rewrote `go.mod` into a tree CI refused to build. Commit `782490c` raised CI's pin alone and left the toolchain directive behind. CI stayed green, because a CI Go newer than the directive raises no error.

**Decision:** Pin the Go toolchain in a tracked `mise.toml` setting both `[tools] go` and `[env] GOTOOLCHAIN`. Keep `go.mod`'s two directives and every Go tool version in the workflow files on the same line. Move them in one commit. Give the vulnerability scan one tracked definition in `scripts/audit-go.sh` that CI and the local audit command both invoke. Assert the pins agree in CI with `scripts/check-go-pins.sh`. Test both scripts against fixtures.

**Consequences:**
- The two `go.mod` directives do different jobs. `toolchain` raises a too-old local Go to exactly its version, downloading it if needed. Neither directive can hold a newer local Go down. The directive covers machines behind the pin. `mise.toml` covers machines ahead of it. Both are load-bearing for opposite populations.
- A fresh clone needs `mise trust .` once. `mise.toml` sets `[env] GOTOOLCHAIN`, so mise refuses it until trusted rather than reading it. The repo looks pinned and the shell is not.
- mise merges a local config over `mise.toml`, and the merged value is what runs. Both `mise.local.toml` and `.mise.local.toml` do it. Either one present beside the tracked file is refused by the pin check, because agreement read from the tracked file alone would be wrong. Both spellings are gitignored at the repo root.
- A shell opened before a version change keeps the old toolchain on `PATH`. `mise current` reports the config, not the shell. Check `go version` in the shell that will run the gate.
- Raising the toolchain breaks prebuilt Go analysis tools built against an older Go. golangci-lint panics or refuses to load its config. A prebuilt govulncheck exits 1 with no findings printed. That looks like a scan with no results, not a failure. Raise every pinned tool in the same commit. Rebuild local prebuilt ones.
- A tool installed with `go install` and no `GOBIN` lands in the active toolchain's bin directory. That directory sits ahead of mise's shims on `PATH`. The tool shadows the mise-managed copy silently. Set `GOBIN` explicitly.
- The mechanism above is not limited to the toolchain bin directory. A hand-installed binary in a personal `bin` directory also precedes mise's shims. The analysis tools this repo pins are commonly installed that way. The ADR named the mechanism and one location. A different location is where the lint outage came from, recorded in HEU-806. The bullet below is how to find out which one applies to you.
- Setting `GOBIN` does not always hold. On 2026-09-18 an install run through `mise exec` discarded an explicit `GOBIN` and landed the binary inside mise's own install tree. `mise ls` reported the version mise had installed. `mise which` returned the binary that would actually run. The two disagreed. Nothing said so. Ask `command -v`. Run that path.
- The scan has one definition, so changing its scope is a tracked, reviewable diff. `.claude/sop.md` points at the script rather than restating it, because that file is gitignored and reaches no other clone.
- The scan covers every package, test-only ones included. As of 2026-12-23, no finding is accepted. `govulncheck` has no way to record an accepted finding. A future finding with no fix needs a new decision, made when it appears.

---

### ADR-026: Operator-Appended Rejection Events

**Status:** Accepted

**Context:** Every tree write redelivers the stream's last event before it appends its own. An event that fails every redelivery leaves the tree refusing every write. The events table is append-only, so nothing removes the event (HEU-850).

**Decision:** An operator command, `mlmforge tree reject-event`, appends a `tree.event_rejected` event naming the stream's last event. It appends only after retrying the event and seeing an error that shows the event cannot apply. Applying the rejection soft-deletes any active row whose ID is the rejected event's ID. It leaves `removed_by_event_id` null. It reopens any holding-tank entry that event closed. It moves the projected version to the rejection's. No event is deleted or rewritten.

**Consequences:**
- A rejected event did not happen. Rejecting a removal leaves the user in the tree.
- Version 1 still defines the tree's type and matrix shape after its root is rejected. A tree's shape belongs to its compensation plan.
- Every projection of a rejection first checks that the event before it is the one it names. A reader that replays or repairs a stream must look ahead for rejections, and must run the same check before projecting one.
- Resuming a pending rejection does not retry its event or re-check the evidence. It trusts a well-formed rejection's evidence, because only `reject-event`, `StreamlineWriter.Reject` and `BoardWriter.Reject` produce one. That trust rests on two things. `EventStore.Append` is internal to this module. Only the writers built on `writerCore` call it outside tests. That last part is a convention.
- A write or `tree load` on a stream ending in a rejection the store is one or two versions behind refuses and names `reject-event`. Rerunning `reject-event` projects the rejection without appending another.

---

### ADR-027: Rust Toolchain Pinning

**Status:** Accepted

**Context:** CI installed Rust with `dtolnay/rust-toolchain@stable` in two jobs, so each run built with whatever stable was current that day. The clippy step runs with `-D warnings`. On 2026-11-12, rust 1.100.0 raised three `clippy::needless_range_loop` errors. PR #224 failed its Rust job on code it did not touch. Local runs used each developer's default toolchain. Locally, rustc 1.98.0 passed (HEU-639).

**Decision:** Pin the Rust toolchain in `engine/rust-toolchain.toml` with an exact three-part version. CI installs it with `rustup toolchain install --no-self-update` run in `engine/`. Each CI job fails when `rustup show active-toolchain` does not name that file. No workflow or other config file repeats the version. Rust is not added to `mise.toml`.

**Consequences:**
- Raising the toolchain is a commit that edits the file. New clippy lints fail on that branch, not on an unrelated one. Fix them in the same commit.
- `cargo +<toolchain>`, `RUSTUP_TOOLCHAIN` and a `rustup override` all take precedence over the file. A shell with one of them set does not build with the pin. `rustup show active-toolchain` run in `engine/` names the file when the file is in charge.
- rustup 1.28.0 does not install a missing pin on use. Later releases do, unless `RUSTUP_AUTO_INSTALL=0` is set. Run `rustup toolchain install` with no arguments in `engine/`. It installs the pin and its components. Sources: rustup's 1.28.0 changelog entry says it stopped installing a missing active toolchain on use. The same entry lists the no-argument install. rustup's 1.28.2 changelog entry says `RUSTUP_AUTO_INSTALL` arrived in 1.28.1. rustup's environment-variable docs give that variable a default of 1. A value of 1 installs on use.
- `rustup toolchain install` also updates rustup itself unless given `--no-self-update`.
- Components belong to one toolchain. The pin installs the minimal profile plus `clippy` and `rustfmt`. rustup's `rust-analyzer` proxy therefore fails in `engine/` until the editor components are added to the pinned toolchain. Run `rustup component add rust-src rust-analyzer` in `engine/` after the first install and after each bump. They stay out of the toolchain file because CI does not need them.
- The `rust-version` fields in the crate manifests are the MSRV floor. The pin is the version builds use. Nothing enforces the floor. HEU-745 holds that.
- Rust stays out of `mise.toml`. rustup reads the toolchain file on its own. A `mise.toml` entry would be a second copy of the version.

---

### ADR-028: Event Delivery

**Status:** Accepted

**Context:** ADR-010 has contexts react to each other's events, with at-least-once delivery, a dead letter list and alerting. Events were saved and nothing handed them to anyone (MLM-1313).

**Decision:** `mlmforge events deliver` runs once and exits. Cron runs it. Each subscriber is defined in code, with a name, its stream categories and a `Handle` function. Platform saves how far each subscriber got. An event it cannot handle is parked. Later events with the same ordering key are parked behind it. The ordering key is the stream name after its first hyphen. For a tree stream, that is the tree ID. A run delivers only up to a position that no later save can land under. Design rationale 016 records how it finds one.

**Consequences:**
- A crash between handling an event and saving the position delivers that event again. A `Handle` must accept the same event twice.
- **Any code that inserts into `events` must take the shared append lock.** Delivery can skip an event saved without it.
- A subscriber's name is its saved position. Renaming one starts it again from the first event. When two subscribers share a name, the command runs none and exits 1.
- A category added to an existing subscriber starts from the saved position. Its older events are never delivered to that subscriber.
- Before removing a category, wait until it has no open rows. A retry reads only the subscriber's current categories. A retried row from a removed one is marked `failed` and stays that way.
- One run per subscriber holds a session advisory lock on a connection of its own. If that connection drops, a second run can start. A run stops when the saved position is not the one it last read.
- Rows in `event_deliveries_parked` that are not `resolved` are open. They are the dead letter list. A run retries them key by key and stops each key at the first one still not handled. A run that finishes prints the ones that remain. Rows are never deleted.
- A `failed` row needs a person to look. Find it by `subscriber` and `event_id`, because two subscribers can park the same event. Read its `last_error` and fix the cause. A later run retries the event. No command skips one.
- A `not_ready` row is normal. It clears once the subscriber can handle the event. A `blocked` row was not tried, because an earlier event with its key was open. Neither changes the exit code.
- The command exits 1 when a subscriber it ran has a `failed` row, when that run stopped early, or on any other error. A run that stopped early leaves no saved progress to repair. Fix what the error names. The next run starts from the saved position. If every run stops at the append lock, look for a stalled save. Design rationale 016 covers that.
- Nothing sends an alert. MLM-296 owns that. Until then, someone has to read the cron output.
- A `Handle` that panics parks its event as `failed`, like any other fault. `last_error` then holds the panic value and a stack trace. When `Handle` returned an error and reading that error panicked, the text says so. If the call also kept a connection, the run saves nothing. The trace is then only in the command's error output.
- A `Handle` that never returns holds its subscriber's lock. Every later run then says the lock is held and skips that subscriber. The skip does not change the exit code. No deadline applies to one event. A `Handle` must return when its context ends. One that ignores its context keeps running after the first SIGINT or SIGTERM. The command prints a stopping notice for that signal. A signal sent after the notice ends the process. A second signal sent before the notice can be lost. One case differs. A script's background job can start with SIGINT ignored. A second SIGINT then does nothing. SIGTERM works in both cases.
- **A `Handle` must release every database connection it takes, on every path, a panic included.** After each call the run waits up to 2 seconds for every connection taken from the pool to be released. If even one is not, the run saves nothing for that event. The command stops and exits 1. The error names the subscriber and the event. No later subscriber runs. The next run delivers the event again. If the leak happens every time, every run stops at that event until someone fixes the subscriber.
- That check counts what was taken from the pool and not released. It does not use the pool's own count of connections in use. That count includes a released connection while pgx is closing it. On a stalled network, that normally takes 15 seconds at most. It can take 20 when the connection was released with a transaction still open. A run that used it would report a subscriber that did release its connection. `CountPoolConns` adds the counter to a pool's config. A run refuses a pool whose config holds no counter. Call `CountPoolConns` before the pool is opened. If it is called later, a run can accept the pool and miss every leak. The counter does not see `AcquireAllIdle`. A hijacked connection looks like one that was never released. A `Handle` must not call `AcquireAllIdle` or `Hijack`.
- The check covers the whole pool. Only the run and its subscriber may use the pool while the run is going. A goroutine that a subscriber starts must give back its connection before `Handle` ends. The function that builds a subscriber must keep none. When a builder keeps a connection, the error can name another subscriber. The check runs only after `Handle`. A connection kept anywhere else can still hang the command when it exits. The run has released the subscriber locks by then. Later runs can take them. Anything the kept connection holds stays held until the process ends. Send that process SIGTERM, wait for the notice, and send SIGTERM again.
- A stalled network can delay the command. When a context ends during a query, pgx closes that connection in the background. The command closes its pool before it exits, unless a run found a leak. Closing the pool waits for that connection. It normally adds 15 seconds at most after a first Ctrl-C. It can add 20 when a connection was released with a transaction still open. A subscriber's own timeout can end a query too. The run then goes on while pgx closes the connection. That connection keeps its place in the pool. If the pool is full, the run's next database call waits. A signal sent after the stopping notice ends the process at once, except in the ignored SIGINT case above.
- The session that holds a subscriber's lock has `application_name` `mlmforge-delivery-lock` in `pg_stat_activity`. Every subscriber's lock uses that name. If a run is stuck, send SIGTERM to the `mlmforge events deliver` process. Wait until it prints that it is stopping. Then send SIGTERM again. That ends the process by the signal. A shell then reports exit status 143. After SIGINT it reports 130. The run saves nothing for the event it was on. The next run delivers that event again. What the subscriber did outside its own open transaction stays.
- `last_error` holds the text of the last failure. A row that moves from `failed` to `not_ready` keeps it.
- The lock connection turns off `idle_session_timeout`. That setting needs Postgres 14 or later. The lock connection must be direct or session-pooled. A pooler must accept that startup parameter.

**Cases (MLM-1314):** `operations-cases` is the first subscriber. It keeps one case for each person waiting for a place in a tree. Three contexts each own one part.

| Context | Part |
|---|---|
| Platform | Delivers the events and says when a subscriber's last run finished |
| Network Engine | Turns one saved event into notices. A notice says that a person was tanked, refused, placed or dropped, or that an earlier event was rejected |
| Operations | Keeps cases and their history |

- **Operations must never read tree payloads or tree tables.** `cmd/mlmforge` hands it notices.
- A notice is worked out each time its event is delivered. No event is saved for it.
- An event the stored tree has not reached is `not_ready`. An event that the next event on its stream rejects gives no notice.
- An event type the notice reader does not know is an error. The event parks as `failed`. Later events for its tree wait behind it. Each run tries it again.
- The case and its history entry are saved in one transaction. The history allows one entry per event, person and kind of notice. A notice handled twice changes nothing.
- A person has at most one open case per tree. A case closes when the person is placed, added as the tree's root or dropped. It also closes when an admin withdraws it. Only a case that a refused placement opened can be withdrawn.
- Rejecting the event that closed a case opens it again. It stays closed if the person has a newer open case in that tree.
- An event that is handled after its own rejection closes no case. `case_events` holds the ID of each rejected event. A run that lost its lock can hand over a placement after another run handled its rejection. That placement then changes nothing. Handling a placement, drop or rejection notice locks the event's row before it reads any case. A placement and its rejection therefore wait for each other.
- A placement, a new root or a drop closes only a case that an earlier event opened. Events delivered again from the start leave later cases alone.
- A person placed at the first try has no case. If that placement is later rejected, they are in no tree and on no list.
- Withdrawals exist only in the case tables.
- **Rolling back migration 000017 loses every withdrawal.**
- The rollback also deletes the saved position of `operations-cases`. After the migration is applied again, the next delivery makes the cases again from the saved events. They get new IDs. A case that an admin withdrew is open again, unless a later saved event closes it.
- Nothing deletes a case. MLM-781 decides how long to keep them.

---

### ADR-029: HTTP API and Refusal Codes

**Status:** Accepted

Amended 2026-12-27 by MLM-1326: one request ID saves at most one change. Michael decided this on 2026-12-27. For a streamline, it replaces the rules below about a repeated write.

- A change's event ID is worked out from its request ID. It is a version 5 UUID. The namespace is `6d1f3c52-8a0e-4b7d-9c35-2e7a41f0b986`. The name is the request ID as lowercase text with hyphens.
- **The namespace and the form of the name can never change.** With another one, a saved request looks new. A repeat of it can then be saved again.
- **The caller saves the request ID before the first try. It uses the same ID on every retry.** A retry with another ID is a new change.
- A repeat gets the first answer. It saves nothing. If the first try's change was saved and not applied, the repeat tries to apply it. A repeat that ran at the same moment as the first try can leave that to the next write or load.
- The same ID on a request that asks for something else is refused with `request_id_reused`. If the change was rejected with `Reject`, a repeat is refused with `request_rejected`. A new try needs a new request ID.
- An ID that saved no change can be used again. The request then runs again. The first try may have been refused, found nothing to change, or failed before it saved.
- `StreamlineWriter` does this now. A repeated tree change still runs again. MLM-1370 has that. So does a repeated board plan change. It can cycle a second board. MLM-1369 has that.
- The version check below is still planned.

**Context:** The only way to change a tree is to run `mlmforge tree` on a machine that can reach the database. No login exists. So an API could not tell who is calling (MLM-1303). The tree writer returned some refusals as plain text. A program could not tell them apart (MLM-1317).

**Decision:** Michael decided these on 2026-12-22.

- The Go code that the commands and a later API both call is built first. The command line is its only consumer. The API is designed and not built.
- The API waits for real logins. No stand-in keys are issued.
- Outside companies connect later, "in a very complete way". The API is not open to the internet yet.
- A command that looks up one person's place is built first too (MLM-1316).

The rest was settled in the design review for MLM-1303.

When the server is built:

- The API is its own package, `internal/httpapi`. It is not part of Portals.
- The server listens only on its own machine unless told otherwise.
- Each tree write gets its own engine worker. The number that run at once is limited.
- The API publishes its own error codes. Anything unlisted is a plain server error with a request ID.
- Paths start with `/v1`. One OpenAPI file in this repo is the source for the API.
- A repeated write runs again. A caller can name the tree version it read. The write is refused if that version is no longer current.
- A client must not repeat a write by itself after an unknown result. It looks the person up first.
- Once a write starts, it finishes even if its caller disconnects. A write answers 202 when its change is saved but not confirmed as applied.

Built now:

- `TreeWriter` returns a code when it refuses a tree change because of what was asked. The code says nothing about HTTP. A refused step has a code only when the request gave the refused value. The same holds for an enrollment date that cannot be saved. A refused load has no code. A refused `reject-event` has one only for a malformed request or a tree with no events.

**Consequences:**
- **A refusal gets its code only while the writer plans and checks the request.** A failed load can carry the same engine code. It is not the caller's fault.
- A new rule that a step can break needs an entry in `engine/testdata/contracts/lists/change_step_rules.json` and a code in Go. Tests fail without them. One case fails no test: an existing `TreeError` that a step starts to return. Its caller gets no code.
- `CHANGE_FINAL_STATE_REFUSED` and `SPONSORLESS_NON_ROOT` have no code. They are about the tree the plan's steps leave, not about one value in the request.
- `SPONSORLESS_WITH_RECRUITS` has no code. It means a broken invariant (MLM-1297).
- The commands print the same text as before.
- Until the server exists, only someone who can reach the database can change a tree.

### ADR-030: Links From Plan Structures To Saved Structures

**Status:** Accepted

**Context:** Each structure in a compensation plan has a permanent `id`. A saved tree has a UUID. Nothing recorded which saved tree serves which plan structure. A name cannot say. A rename changes it. A new structure can take an old name (MLM-774).

**Decision:** The Network Engine's Go code owns the link. The table `structure_links` holds one row per link. A row has the plan structure ID, the saved structure's UUID and kind, who made the link, when, and why.

- The Rust worker keeps no links. Each calculation and rank request names the saved structure and the plan structure.
- The plan does not hold the link. Authors write a plan before its tree exists. An archived plan cannot change.
- The table is relational and not event-sourced. `content/design-rationale/027-provenance-as-primary-data.md` requires commission data to outlive event retention.

**Consequences:**
- A new link can replace an old one. Nothing removes a link. The old row keeps its end time. The new row points to it.
- Two plan structures may use one saved structure. The plan's settings decide which ones pay there.
- `StructureLinker` reads what a saved structure is from its events. The link stores the kind. A saved structure never changes kind.
- `StructureLinker` refuses a kind that the plan structure's type cannot use. The plan can change the type later.
- `StructureResolver` finds the saved structure for each structure of a plan. It refuses the same kinds.
- **A commission run takes its set from `ForRun`, and never from `Linked()`.** `Linked()` can leave out a structure. A run that skips the missing entries pays the rest and reports no error. `ForRun` returns its own type, `RunSet`. The run store takes no other. A calculation call still takes either set. Its caller has to use the run's.
- Rank evaluation takes `Linked()`.
- A run records the saved structure and the name of each plan structure. A rank evaluation records the saved structure. Doing either again on another saved structure is refused until the caller accepts it. The system cannot tell a corrected link from a move to a new tree. A person has to say which it is.
- Results and carried volume are keyed by plan structure ID. A rename changes neither.
- Volume carried on another saved structure needs a choice, `keep` or `drop`. The run saves the choice and the volume it did not use.
- Only the resolver may build a set. A test fails when another non-test file names the set's constructor or its field.
- Nothing can tell that a link names the wrong saved structure of the right kind. The stored person and reason are the record of who chose it.
- `mlmforge links` makes, replaces and shows links (MLM-1328). It takes a plan structure by its ID, and never by its name. No API makes a link yet.
- **Rolling back migration 000018 deletes every link and its history.** Someone has to make the links again before a plan can pay.
- **Rolling back migration 000019 deletes the structure records of every run and rank evaluation.** The carried volume that runs left unused goes too. So do the plan structure ID of every result and the number that orders the runs. If the database holds results, the migration cannot be applied again.
- Migration 000019 fails on a database that holds commission results. The schema stays as it was. The migration record is left dirty at 19. ADR-022 says when `migrate reset-dirty` may clear it. Someone has to decide what those rows belong to.

### ADR-031: Completed Orders Are Kept In Tables

**Status:** Accepted

**Context:** Ranks and commissions need the volume each distributor sold in a period. Nothing saved orders (MLM-1371).

**Decision:** Commerce keeps completed orders in two tables, `orders` and `order_items`. They are the source of truth. Nothing rebuilds them from events.

- ADR-003 calls for deleting events after 90 days by default. Nothing deletes them yet. A chargeback or a dispute can come later than that.
- An order is named by its shop and the ID that shop gave it. Two shops can use the same number. Every order must name its shop. A company with one shop sends one fixed name. Michael decided this on 2026-12-28. It replaces the first design. That design assumed one numbering system for each installation.
- **A shop's name must never change once orders are saved under it. Always spell it the same way. Capitals count.** `web` and `Web` are two shops. If the name changed, a resent order would be saved again and count twice.
- The same order saved again changes nothing. `Save` refuses other content under a saved shop and ID.
- Each line saves the price and CV for one unit. A later catalog change can't alter an old order.
- `Volume` takes a start and an end time. It returns the distributor's own orders and their customers' orders as separate numbers, for each order type. It adds up the orders of every shop. `Volume` works out the totals on each read. It does not store them.
- A paid autoship order is saved as an `OrderCompleted`. An `AutoshipProcessed` event has no unit price or unit CV.

Michael decided two rules on 2026-12-27. The caller of `Volume` applies them. The store does not.

- A customer's order counts toward the distributor's personal volume by default. A plan setting is meant to say otherwise. The plan schema has none yet.
- A period ends at midnight in the company's own time zone. ADR-032 has the setting.

**Consequences:**
- Nothing saves an `OrderCompleted` event yet. ADR-010 still calls for one. This is a delay. MLM-1376 tracks it. `EventStore.Append` opens its own transaction. Saving an order and its event together needs a change there first.
- An order saved after its period was read is not in the earlier total. `saved_at` records when each order was saved. It is set before the order can be read. An order that a read missed can therefore have an earlier `saved_at` than that read. MLM-592 decides how a period closes.
- A refunded order counts in full until MLM-950 is done. ADR-033 covers refunds and chargebacks.
- `mlmforge orders load` saves the orders of a file (MLM-1372). [`docs/order-file.md`](docs/order-file.md) describes the file.
- **No real orders may be loaded until MLM-1380 is settled.** No command can correct or remove one saved order. No code enforces this limit.
- Nothing records who ran a load or from which file. MLM-1381 covers that.
- Nothing defines who issues a customer's UUID. MLM-1383 covers that.
- Nothing in the code can detect a shop that was renamed or spelled another way. `orders load` marks a shop that had no saved orders, as a hint. It lists the first 20 shops that have an order it did not refuse. After them it lists up to 20 more that had no saved orders. The output says when one of the other shops had no saved orders.
- Some Go types still name an order by its ID alone. MLM-1379 covers them.
- `Save` does not check that the distributor, customer, market or products exist. It does not check that the total matches the lines. An order with the wrong `UserID` gives its volume to that ID.
- **Rolling back migration 000023 deletes every saved order.**

### ADR-032: Periods Follow the Company's Time Zone

**Status:** Accepted

**Context:** A pay period ended at midnight UTC. A company in Denver closed its month at 5 or 6 in the evening. The rank driver took a `time.Time` and used the date it carried. On a UTC server that gave the wrong month on the last evening (MLM-1375).

**Decision:** A period starts and ends at the first moment of its boundary dates in the company's time zone. **Every period start and end comes from `period.Sequence.Bounds` with the company's zones.**

- Postgres holds the zone and every change to it, in `company_time_zones`. Platform owns the table. `platform.TimeZoneStore` reads and writes it.
- One installation has one zone. A plan does not hold it. An active plan cannot change (ADR-012), and two plans could name different zones.
- A change starts on a calendar date. The last recorded change that covers a date applies. No row is edited.
- A change after the first needs two days' notice, counted in UTC dates. It is refused when its first date would begin before the day before it does.
- A missing zone is an error. Nothing reads it as UTC.
- Labels and ranks take a `period.Date`, which has no clock time.

**Consequences:**
- No accepted change moves a start or end that has passed. The first zone is the exception, because it applies to all dates.
- **The first zone cannot be corrected for past dates.** It applies to all dates, and a later change needs two days' notice. Check it as soon as it is set.
- The period that is running at a change gets longer or shorter once.
- A caller loads the zones once for a run. A caller that has a clock time turns it into a date with `Zones.DateOf`.
- A guard test fails when a non-test file outside `internal/period` uses `time.Date`, unless the test lists that file. It cannot see a time that is built another way. `BoardWriter.SavedCycles` and `OrderStore.Volume` take any two times. Review has to catch a wrong one.
- A government can change its clock rules. Newer zone data can then move the computed end of an old period. MLM-592 covers saving the start and end that a run used.
- `mlmforge timezone` sets the zone and shows its history.
- **Rolling back migration 000024 deletes the history.** Past periods can then move.

### ADR-033: Refunds and Chargebacks Are Records of Their Own

**Status:** Accepted

**Context:** A refunded order looked the same as one that was kept. Nothing saved a refund or a chargeback (MLM-1373).

**Decision:** Commerce keeps them in `order_refunds`, `order_refund_items` and `order_chargebacks`. Each one points at its order. A refund or a chargeback doesn't change after it is saved. The order never changes.

- A shop and the ID it gave a refund name one refund. A shop and the gateway's dispute ID name one chargeback. The same record saved again changes nothing. Other content under a saved ID is refused.
- A chargeback names one order. A dispute can cover payments for several orders. Only the order it names shows the chargeback.
- The distributor and the CV come from the saved order. An order never changes. So they aren't copied. A record whose order isn't saved is refused.
- An item of a refund names the order's line number and the product on it. One order can sell a product on two lines with different CV.
- The refunds of one order can't add up to more than its total. Michael decided this on 2026-12-28. A larger amount is usually a script error. Cents sent as dollars is one example. Nothing can correct a saved refund. The refunds also can't return more units of a line than the order has.
- `SaveRefund` locks the order's row. Two refunds of one order saved at the same time can't both be saved when only one fits the limits.
- A chargeback has no limit. The bank sets its amount.
- `RefundStore.Refunds` returns records and no totals. A total would settle a question that MLM-950 holds.
- Commerce records that an order was refunded or charged back. Financial owns the payment: the refund through the gateway, the dispute case and the fees. The two are not linked yet.

**Consequences:**
- No volume, rank or pay changes. A refunded order counts in full until MLM-950 is done.
- **Refunds and chargebacks of one order can together pass the order's total.** MLM-950 has to limit what it takes back.
- **`RefundStore.Refunds` is a report. It doesn't say in which period a refund counts for pay.** It picks a record by when the refund or chargeback happened. A late one is listed in a period that was already paid.
- **A refund counts in the period it arrives in. Past periods never move.** Michael ruled this. MLM-950 decides which stored time says when a refund arrived. A search on `saved_at` alone can miss one. A refund that a read missed can have an earlier `saved_at` than that read.
- A shop that refunds more than the order's total can't save that refund.
- Nothing loads refunds yet. MLM-1385 covers a file of them.
- Nothing can correct a saved refund or chargeback. A dispute sent again with a new amount is refused. The first version stays. MLM-1380 covers corrections.
- The kind of refusal can depend on timing. A record with the wrong currency or distributor is always refused. If its ID is new, it breaks a rule. If a correct record is already saved under that ID, it is a conflict.
- Saved refunds and chargebacks depend on their order. Their distributor is read from it. So is a refund's CV. The limits are checked only when a refund is saved. Postgres refuses to delete an order that has a refund or a chargeback. If MLM-1380 lets an order be corrected or removed, it has to decide what happens to its refunds and chargebacks.
- Nothing records that a chargeback was won or withdrawn. MLM-1384 covers that.
- Nothing saves an event for a refund or a chargeback.
- The reasons are free text. Code can't tell whether one holds personal data.
- **Rolling back migration 000025 deletes every saved refund and chargeback.** The orders stay.

---

## Context-Specific Development Guides

For implementation patterns specific to a bounded context, see the relevant guide:

- **Network Engine:** [`docs/development/network-engine.md`](docs/development/network-engine.md). Arena storage, traversal patterns, testing conventions for Rust tree types

---

## Technical Notes

### Patterns

Common patterns used in this codebase.

- **Bounded Context pattern:** Each of the 8 contexts has its own package, schema, and public interface. No direct access to another context's internals.
- **Context immutability:** Contexts are not directly mutable from outside. All mutations go through the owning context's command interface (ADR-006).
- **EventStore interface:** Abstract interface for event persistence. Unified store for event sourcing (Network Engine) and domain events (all contexts). JSON envelope with opaque payload, category-ID stream naming, optimistic concurrency. Default implementation is PostgreSQL with pgx v5. Enterprise can swap in EventStoreDB or Kafka (ADR-016). The 2026-12-28 amendment to ADR-005 names one exception.
- **Domain events for data flow:** Contexts announce facts about their domain via events. Interested consumers react. Producers don't depend on consumers (ADR-010).
- **Event delivery:** A context that reacts to saved events registers a `platform.Subscriber`. `mlmforge events deliver` hands it the events in its categories. Each arrives at least once. Order holds within one stream key. An event it cannot handle holds back the later ones with that key (ADR-028).
- **Configuration-as-data:** Compensation plans, rank definitions, and bonus rules are expressed as YAML/JSON data structures, not code.
- **Configuration ownership:** Infrastructure config (SMTP, encryption, sessions) lives in Platform. Domain-specific business rules (autoship_notify_days, rank_check_promotion_only, minimum_commission_check) live in their owning context.
- **Interface-driven design:** All cross-context communication goes through Go interfaces, enabling both in-process and remote implementations.
- **Saga orchestration:** Complex cross-context workflows use a lightweight saga pattern. The orchestrator lives in the context that initiates the workflow (ADR-007).
- **Batch migration path:** Legacy cron bots → Phase 1: scheduled jobs within owning context → Phase 2: event-driven triggers where possible → Phase 3: multi-context bots become orchestrated workflows.

### Bounded Contexts

| Context | Language | Schema | Responsibility |
|---------|----------|--------|---------------|
| Network Engine | Rust | `network_engine` | Tree structures, commissions, ranks, bonuses |
| Commerce | Go | `commerce` | E-commerce, autoship, coupons, fulfillment |
| Financial | Go | `financial` | Payments, billing, wallet, accounting |
| Identity & Access | Go | `identity` | Users, enrollment, RBAC |
| Engagement | Go | `engagement` | Communications, events, CRM, media |
| Operations | Go | `operations` | Reporting, CS, CMS, config, i18n, cases of people waiting for a place |
| Portals | Go | `portals` | Admin UI, distributor back office (thin API consumers) |
| Platform | Go | `platform` | Runtime, jobs, config, event persistence, encryption, sessions, audit |

### Gotchas

Non-obvious behaviors, workarounds, known quirks.

- The Rust subprocess boundary uses NDJSON over stdin/stdout. All requests and responses are serialized as JSON. Use the StdioTransport wrapper for all engine communication.
- Event store compact mode purges raw events after the retention window. If you need historical data, ensure full mode is enabled before the window closes.
- Swapping `%w` for `%s` when a message moves into a typed error is safe only while no reachable cause implements `fmt.Formatter`. The two verbs render differently for one that does, because `%w` rewrites the verb to `v` before the formatter is consulted.
- The Rust engine computes volume and money as exact decimals, not floating point. Each calculator rounds each earning's money to the plan currency's ISO 4217 minor unit, ties away from zero, before it returns. Volume and rates are not rounded to a minor unit. A payout must be the sum of its rounded earnings. The minor units come from `internal/currency/minor_units.csv`, which Go embeds and Rust includes.

### External Integrations

Notes on third-party services, APIs, dependencies.

- **NATS.** Event bus for async communication between contexts and external systems
- **Payment gateways.** Abstracted behind a payment broker interface (specific gateways TBD)
- **Shipping carriers.** Abstracted behind a shipping provider interface
- **Tax calculation.** Will integrate with services like Avalara/TaxJar
