# 019: NDJSON Protocol

## The Problem

Decision 003 establishes that the Rust engine runs as a subprocess communicating via NDJSON over stdin/stdout. That decision covered the "why" (performance, language boundary) but not the protocol specifics. How are requests correlated with responses? What happens when the worker panics? How does Go cancel a blocked read? How does the worker's own logging reach Go? What error codes does the worker return?

These details matter for reliability, debuggability, and the Go-Rust contract.

## Decisions

### Request-Response Envelope

Every message is a single JSON object followed by a newline. Requests flow from Go to Rust on stdin. Responses flow from Rust to Go on stdout.

Request:
```json
{"id": "req-1", "op": "get_children", "params": {"structure": "Main", "user_id": "00000000-0000-0000-0000-000000000001"}}
```

Response (success):
```json
{"id": "req-1", "ok": true, "result": [...]}
```

Response (error):
```json
{"id": "req-1", "ok": false, "error": {"code": "STRUCTURE_NOT_FOUND", "message": "structure 'Main' not found"}}
```

The `id` field correlates requests with responses. The Go transport generates monotonically increasing IDs (`req-1`, `req-2`, ...) and validates that the response ID matches. A mismatch indicates a protocol desynchronization and is treated as a fatal error.

The `ok` boolean makes success/failure unambiguous without inspecting the `result` or `error` fields. `result` is omitted on error. `error` is omitted on success.

A request may also carry two optional fields, `trace_id` and `span_id`. They let the worker's log output correlate with the Go caller's trace. Both are omitted when the caller has no active trace. The worker echoes them onto any signal a request produces. The next section describes them.

The same request with trace context set:
```json
{"id": "req-1", "op": "get_children", "trace_id": "4bf92f3577b34da6a3ce929d0e0e4736", "span_id": "00f067aa0ba902b7", "params": {"structure": "Main", "user_id": "00000000-0000-0000-0000-000000000001"}}
```

### Signal Messages

The worker emits its log output as signals. They flow from Rust to Go on stdout, interleaved with responses. This carries structured logs across the language boundary without a second channel.

A signal is a single JSON object followed by a newline:

```json
{"type": "signal", "level": "warn", "target": "network_engine::commission::binary", "message": "pairing percent outside [0.0, 1.0]", "fields": {"percent": 1.4}, "trace_id": "...", "span_id": "...", "timestamp": "2026-07-03T12:00:00Z"}
```

The `type` field is the discriminator. Signals always carry `"type": "signal"`. Responses never carry a `type` field. The Go reader routes each stdout line by this field. A line with `"type": "signal"` goes to the observability pipeline. Any other line is a response.

The remaining fields describe the log event. `level` is the severity (`error`, `warn`, `info`, `debug`, or `trace`). `target` is the Rust module path that emitted it. `message` is the human-readable text. `fields` holds the structured key-value pairs from the log call. `timestamp` is RFC3339.

`trace_id` and `span_id` appear only when the triggering request carried them. They tie the signal back to the Go operation that caused it.

### RawValue for Params

The Rust `Request` struct deserializes `params` as `Box<serde_json::value::RawValue>` instead of `serde_json::Value`. This preserves the raw JSON bytes without intermediate parsing.

`serde_json::Value` uses `BTreeMap` for objects, which reorders keys alphabetically. Before HEU-648 this broke two things: non-string map keys (like the `u8` level keys in rate tables, where integer keys are serialized as JSON strings) and adjacently-tagged enums when the `type` field appears after the content field.

`RawValue` avoids both problems. The handler deserializes params directly into the target type, bypassing the intermediate `Value` representation. When params are omitted, a default of `{}` is used.

### Error Code Taxonomy

The worker returns an error code in the `error.code` field. The codes are
grouped below by the area that raises them. Codes are shared across areas
where the condition is the same, so each one is listed once.

**Tree topology.** Raised by `tree_error_to_response` in `handlers/common.rs`,
which maps every `TreeError` variant, plus a few handler-level checks.

| Code | Meaning |
|------|---------|
| `STRUCTURE_NOT_FOUND` | The worker holds no structure under this name |
| `USER_NOT_FOUND` | Referenced user does not exist in the tree |
| `USER_ALREADY_EXISTS` | User already exists in the tree |
| `ROOT_ALREADY_EXISTS` | Tree already has a root node |
| `POSITION_OCCUPIED` | Target position in the tree is already taken |
| `INVALID_POSITION` | Position value is out of range for this tree type |
| `TREE_EXISTS` | A structure with this name already exists. Also returned when restoring a snapshot over a live structure |
| `HAS_CHILDREN` | Cannot remove a node that has children |
| `CANNOT_REMOVE_ROOT` | Cannot remove the root node |
| `TREE_EMPTY` | Operation requires at least one node and the tree has none |
| `INVALID_WIDTH` | Configured matrix width is not valid |
| `SPONSOR_NOT_FOUND` | Named sponsor does not exist. Also raised by streamline placement |
| `UNSUPPORTED_SPILLOVER` | The requested spillover strategy is not implemented for this tree type |
| `SPONSORLESS_WITH_RECRUITS` | Cannot remove a node whose recruits outlive it when no sponsor of its own does. See [030](030-sponsor-continuity-on-removal.md) |
| `SPONSOR_CYCLE` | A sponsor chain did not reach an end within the number of slots in the tree |
| `NIL_USER_ID` | A `place_root` or `place` step named the nil UUID as its user id. Also raised by streamline |

Since MLM-554, every node change to a unilevel, binary or matrix tree goes
through a change set. A step refused for a reason in this table arrives as
`CHANGE_STEP_REFUSED`, with the code named in its message. Go refuses some
removals and placements before it sends a change set to the engine. Its
refusals carry the codes `CANNOT_REMOVE_ROOT`, `REMOVAL_DOWNLINE_DOES_NOT_FIT`,
`SPONSORLESS_WITH_RECRUITS`, `POSITION_REQUIRED`, `USER_IN_HOLDING_TANK`,
`USER_NOT_IN_HOLDING_TANK`, `NO_SURVIVING_SPONSOR`, `SPONSOR_NOT_IN_TREE` and
`SPONSOR_IN_HOLDING_TANK`.
Those refusals are Go errors and never cross the wire. Some engine rules share
a name, such as `POSITION_REQUIRED`. The engine's refusals arrive inside
`CHANGE_STEP_REFUSED`.

**Plan loading and lookup.** Raised by `handle_load_plan`, and by the commission
and rank handlers when they read the loaded plan. See [028](028-commission-config-from-validated-state.md).

| Code | Meaning |
|------|---------|
| `INVALID_PLAN` | Plan failed to deserialize, or failed validation |
| `UNSUPPORTED_PLAN_VERSION` | Plan `version` is not supported by this engine build. The version is read before the rest of the plan. A plan of another version therefore gets this code even when its other fields would not load |
| `NO_PLAN` | The operation requires a loaded plan and `load_plan` has not been called |
| `PLAN_STRUCTURE_NOT_FOUND` | The loaded plan has no structure with this ID, or has one of another type. `evaluate_ranks` also returns it when a rank above the lowest names a structure the plan does not have. Loading a tree does not fix it |

**Board plan.** Mapped from `BoardPlanError` in `handlers/board_plan.rs`.

| Code | Meaning |
|------|---------|
| `BOARD_NOT_FOUND` | Named board does not exist in the structure |
| `MEMBER_NOT_FOUND` | Referenced member is not on the board. Also raised by streamline |
| `MEMBER_ALREADY_EXISTS` | Member is already on the board. Also raised by streamline |
| `NO_BOARDS_AVAILABLE` | No board has an open slot for placement |
| `BOARD_FULL` | `board_dissolve` named a board whose positions are all filled. A later operation that passes its preconditions cycles it |
| `INVALID_DIMENSIONS` | Board width or height is outside the allowed bounds |
| `MEMBER_AWAITING_REASSIGNMENT` | Member is held for reassignment and cannot be placed |

`board_calculate_commissions` raises one more code itself.

| Code | Meaning |
|------|---------|
| `CYCLE_STRUCTURE_MISMATCH` | A `cycle_events` entry names another saved structure than the request does. The message names the first one. Nothing is paid |

**Streamline.** Mapped from `StreamlineError` in `handlers/streamline.rs`.

| Code | Meaning |
|------|---------|
| `STREAM_NOT_FOUND` | Named stream does not exist in the structure |
| `STREAM_FROZEN` | The sponsor owns the named stream, and a demotion froze it |
| `STREAM_CHOICE_NOT_ALLOWED` | Caller supplied a stream but the config does not permit enrollment stream choice |
| `SPONSOR_NOT_IN_STREAM` | Sponsor does not sit in the stream they named |
| `NO_STREAMS_AVAILABLE` | No stream can take the placement |
| `NO_OWNED_STREAMS` | The user whose stream allowance is being updated owns no stream |
| `STREAM_IDS_EXHAUSTED` | The request needs more new stream IDs than the structure has left. The message gives both numbers |
| `TREE_ERROR` | A `TreeError` surfaced from inside a stream's underlying `UnilevelTree` |
| `STREAMLINE_ERROR` | Fallback for a streamline condition with no dedicated code |

**Calculation and state.**

| Code | Meaning |
|------|---------|
| `CALCULATION_ERROR` | Commission calculation failed. The input data is bad, or the walks are over a size limit |
| `EVALUATION_ERROR` | Rank evaluation failed, including non-convergence |
| `SERIALIZATION_ERROR` | Snapshot could not be serialized |
| `INCONSISTENT_SNAPSHOT` | Snapshot data deserialized and then disagreed with itself |

**Change sets.** Raised for a tree by `apply_change` and `check_change` in
`handlers/change.rs`, through `change_error_to_response` and
`unusable_response` in `handlers/common.rs`. Raised for a streamline by
`apply_stream_change` and `check_stream_change` in `handlers/stream_change.rs`.
Raised for a board plan by `apply_board_change` and `check_board_change` in
`handlers/board_change.rs`. Every check and apply op runs through `run_change_set` in
`handlers/change_set.rs`, which marks a structure unusable.
A refused set leaves the structure as it was.

| Code | Meaning |
|------|---------|
| `CHANGE_STEP_REFUSED` | A step was refused. The message names the step's index and kind, then the rule or tree code, such as `ROOT_CANNOT_DETACH` |
| `CHANGE_FINAL_STATE_REFUSED` | Every step ran, but the final state failed a check. The message names the check, and the users or streams involved |
| `SPONSORLESS_NON_ROOT` | Trees only. A user other than the root is left with no live sponsor. The message names the user and the step |
| `TREE_UNUSABLE` | A change set panicked or failed to restore the structure. Later ops on that structure answer it until `drop_structure` removes it. An op that would create a structure under that name answers `TREE_EXISTS` instead |

**Protocol.**

| Code | Meaning |
|------|---------|
| `INVALID_REQUEST` | Request JSON itself is malformed |
| `INVALID_PARAMS` | Params are malformed or not a JSON object. Omitting `params` entirely is legal and deserializes as `{}`, so a genuinely required field that is absent returns `MISSING_PARAM` instead. `restore_snapshot` also answers it when unilevel, binary or matrix data carries a top-level field that the named `tree_type` lacks and another of those types has (HEU-1111). It also answers it when snapshot `data` is a JSON array instead of an object, for every structure type (MLM-1148). `restore_snapshot` also answers it when the snapshot's `format` is not the one this worker restores (MLM-554). A unilevel `place` or `move` step with a numeric `position` is refused instead, as `CHANGE_STEP_REFUSED` with rule `POSITION_NOT_ALLOWED`. A `null` position on such a step is accepted and dropped today. So is any `position` on a `place_root` step. MLM-1281 will refuse both with `INVALID_PARAMS`. A matrix `create_tree` whose `spillover` is present but not a string gets it too (MLM-1207). So does a streamline `total_allowed` above 65,536 (MLM-1306). So does a `create_streamline` that sends some of its settings without the rest (MLM-1234) |
| `MISSING_PARAM` | A required parameter is absent |
| `INVALID_UUID` | A user ID is not a valid UUID |
| `UNKNOWN_OP` | Unrecognized operation name |
| `UNSUPPORTED_OP` | Known operation, but not supported for this structure type. A streamline made with settings takes no stream change sets. One made without them takes none of the four older mutation ops (MLM-1234). A board plan with settings and one without take different ops. Each answers this to the other's ops (MLM-1235) |
| `INTERNAL_ERROR` | Handler panicked unexpectedly |

The codes grew more specific during implementation. The original design used
generic codes like `NO_TREE`, `NOT_FOUND`, and `DUPLICATE_USER`. Implementation
revealed that callers need finer distinctions, for example `POSITION_OCCUPIED`
versus `USER_ALREADY_EXISTS`, and `TREE_EXISTS` versus `ROOT_ALREADY_EXISTS`.
None of the generic codes survive in the worker. Two codes this document once
reserved, `NO_ROOT` and `PARSE_ERROR`, were never implemented and have been
dropped. `NO_ROOT`'s condition is reported as `STRUCTURE_NOT_FOUND` or
`TREE_EMPTY`, and `PARSE_ERROR`'s as `INVALID_PARAMS` or `INVALID_REQUEST`.

On the Go side, `EngineError` wraps these codes. Callers use `errors.As` to
match on specific codes without parsing error message strings.

### Panic Recovery

The worker's main loop wraps each `dispatch` call in `panic::catch_unwind`. If a handler panics, the worker returns an `INTERNAL_ERROR` response and continues processing the next request. The check and apply ops for change sets are the exception, described below.

Without this, a panic in any handler would crash the process. The Go side would see EOF on stdout and need to restart the worker. With catch_unwind, one bad request does not break the connection. The Go caller gets a typed error and can decide whether to retry or surface it.

`AssertUnwindSafe` is used because the handler takes `&mut WorkerState`. The check and apply ops for change sets catch their own panics first. A panic there can leave the tree half-changed. A journal restore that fails leaves it the same way. Either way the worker marks that structure unusable. That call and every later op on it answer `TREE_UNUSABLE` until `drop_structure` removes it. A create under that name answers `TREE_EXISTS`.

### Context Cancellation

A background goroutine owns the read side of stdout. It runs for the life of the transport and drains stdout line by line into a buffered channel.

`StdioTransport.Call` writes the request to stdin, then reads lines from the channel. It forwards signals to a registered signal handler and returns the first response to the caller. The handler is opt-in: with none registered, `deliverSignal` drops the line (`transport_stdio.go:258`). `observability.Observer.HandleSignal` is the intended handler, wired via `WithSignalHandler`, but nothing in production registers it today. The read selects against `ctx.Done()`.

```
write request to stdin
loop:
  select:
    case line received:
      signal   -> forward to observability, keep reading
      response -> unmarshal and return
    case context cancelled: return ctx.Err()
```

This prevents a hung worker from blocking the Go caller indefinitely. A caller with a timeout context gets a clean cancellation instead of waiting forever for a response that may never come.

A dedicated reader also removes the pipe-buffer deadlock a synchronous reader risks. A per-call synchronous read stops when the caller cancels. The worker can then block writing to a full stdout pipe. The background reader keeps reading after a cancellation and buffers what arrives, so a cancelled caller no longer strands the worker. The worker is single-threaded and emits signals only while handling a request. On a normal call, the request's signals and its response all arrive within that call's window, so the channel returns to empty. Cancellation is the exception. The worker may finish and write a response after `Call` has already returned `ctx.Err()`, and the reader buffers that late line. To keep it from being read as the next call's response, a cancelled `Call` marks the transport closed. Later calls fail the closed check and return before reading, so the stale line never reaches the id check.

The mutex ensures only one request is in flight at a time. Combined with the atomic `closed` flag (checked before acquiring the mutex), this prevents races between concurrent `Call` and `Close` operations.

### Stderr Capture

The worker's stderr is piped to a `bytes.Buffer` in the Go transport. When a read from stdout fails (e.g., the worker crashes and Go gets EOF), the error message includes the stderr contents.

This surfaces Rust panic messages, assertion failures, and any `eprintln!` diagnostic output. Without stderr capture, a worker crash would produce only "read response: EOF" with no indication of why the worker died.

### Intentionally Unexposed Operations

The Rust library provides `get_branch`, `count_downline`, and `count_branch` operations that are not exposed through the NDJSON protocol. These are internal operations used during commission calculations (e.g., active leg counting). Exposing them would add protocol surface area without a Go-side caller. They remain available for future exposure if needed.

### Mode-Dispatched Operations

Some operations serve multiple calculation modes through one op string, selected by the loaded plan rather than a distinct op.

`calculate_binary_pairing` handles both binary modes. When the plan's `BinaryCommissionMode` is `CycleStep`, the call dispatches internally to the private `calculate_binary_cycle_step`, so those results are reachable over the seam through `calculate_binary_pairing`. There is deliberately no separate `calculate_binary_cycle_step` op. A Go caller selects the mode by the plan it loads, not by the op it sends.

The commission ops are `calculate_unilevel`, `calculate_binary_pairing`, `calculate_matrix`, `calculate_stairstep`, `calculate_generation`, `calculate_streamline`, and `board_calculate_commissions`. That is one op per plan type.

### JSON Object Key Order Is Not Part Of The Contract

Object key order in worker responses is not stable. It is not an
interoperability guarantee. The Go side must not depend on it.

Go decodes with `encoding/json` struct tags, which ignore order. A reorder on
the Rust side is a heads-up that something changed, not a compatibility break.
Nothing on either side may compare raw response bytes.

For the record, since the mechanism is easy to re-derive wrongly:

| What | Order emitted |
|---|---|
| Struct fields in a result payload | Declaration order |
| `HashMap` fields in a result payload | Unspecified, and it varies per map instance |
| A `serde_json::Value` payload | Sorted, because `Value` is backed by a `BTreeMap` |
| The response envelope (`id`, `ok`, `result`, `error`) | Struct declaration order, which is *not* alphabetical |

So "the worker sorts its keys" is false. It was true of payloads until HEU-743,
which stopped routing results through `Value` on the way to the wire. Sorting
was a side effect of that hop, not a decision. The hop cost several times what
the bytes did.

The `HashMap` row is the one that surprises. Its size is easy to get wrong. Rust's default hasher takes a fresh key for every map it builds, not one
per process. So the variable is the map instance, not the run.

What that means in practice:

- Two `take_snapshot` calls on the same live structure return identical bytes.
  Same map, untouched, same order.
- Two structures built by the same sequence of calls are not reproducible
  against each other, in the same process, seconds apart.
- A structure restored from its own snapshot is not reproducible against the
  snapshot it came from. Restore builds a new map.

Not reproducible, rather than guaranteed to differ. A different seed does not
force a different order. A map small enough will come out the same by chance. One matching pair proves nothing.

The restore case is the one to remember. Round-tripping a snapshot does not
reproduce it.

This section covers object key order. Array element order is outside the
contract too, unless the op that returns the array defines one. An array built
from a map's iteration order has no defined order, so an op that defines one
has to sort it, or build it from an ordered walk instead of the map.

Nothing consumes those bytes by comparison today. Content-addressing a
snapshot, diffing two of them, and hashing one for an integrity check all need
a stable order established first. That order belongs in the engine's own types,
not on the wire.

This was worth stating because it was briefly untrue. Until HEU-648, a
`serde_json/preserve_order` dev-feature reached the worker through Cargo feature
unification under `cargo test` and `cargo clippy --all-targets`, but never under
`cargo build`. `Value` payloads emitted insertion order in test builds and
sorted order in the shipped binary, so the wire format was verified against a
configuration that never shipped. `network-engine-worker/src/protocol.rs` holds
a regression test, `value_payload_emits_sorted_keys`, that fails if that feature
returns. It fires only at workspace scope, which is what CI runs.

Deterministic-and-build-independent is the property that matters. If a future
change moves responses off `serde_json::Value` and serializes from typed structs
instead, the emitted order changes and that is not a contract break. The
volume work in design rationale 029 is a live candidate for exactly that.

## What We Considered

**Multiplexed requests.** Allow multiple in-flight requests with ID-based response matching. The subprocess model is inherently single-threaded (one stdin, one stdout). Multiplexing adds complexity for no throughput benefit. The mutex serializes requests, which matches the worker's single-threaded dispatch loop.

**Streaming responses.** Large result sets (full downline queries) could stream as multiple NDJSON lines. This complicates the protocol (framing, end-of-stream markers) and the Go transport (buffered reads, partial result handling). Single-response-per-request is simpler. If result sets become too large, pagination at the operation level (e.g., `get_downline` with depth limits) is the right solution.

**Separate error channel.** Use stderr for structured error responses, stdout for success only. This breaks the request-response correlation. A single channel with the `ok` flag is simpler and keeps each request paired with exactly one response.

**Protobuf wire format.** Binary serialization for performance. Adds a code generation step and tooling dependency. NDJSON is human-readable, debuggable with `cat`, and fast enough for the expected message sizes. The protocol overhead is negligible compared to the tree walk computation.

## What This Enables

- **Debuggable protocol.** NDJSON messages are human-readable. Pipe the worker's stdin/stdout to a file and inspect the conversation directly.
- **Typed error handling.** Go callers match on error codes, not message strings. Adding a new error code requires no Go-side changes until a caller needs to handle it specifically.
- **Resilient worker.** A panic in one handler does not crash the process. The Go side sees a typed error and the connection stays alive.
- **Clean cancellation.** Go contexts propagate through to the transport layer. Timeouts and cancellations work as expected.
- **Cross-language observability.** The worker's logs cross the boundary as signals on the same stdout stream, correlated by trace context when the request carried it. The Go side can forward them to its telemetry pipeline by registering a handler. That wiring is not in place yet, so signals are drained and discarded today.
