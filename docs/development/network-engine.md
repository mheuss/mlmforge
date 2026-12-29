# Network Engine Development Guide

Implementation patterns and conventions for the Rust network engine. Read this before working on any tree type or engine component.

This file uses American spelling. Six British spellings were corrected out of it in one day. The sentence you are reading contained the sixth, written while stating the rule.

## Arena Storage Pattern

All tree types use the same storage approach:

- `Vec<Node>` arena for contiguous, cache-friendly node storage
- `HashMap<Uuid, NodeIndex>` for O(1) lookup by user ID
- `NodeIndex(usize)` wrapper for type-safe arena handles
- Free list (`Vec<NodeIndex>`) for tombstone slot reuse

Tree walks follow arena indices directly. No hash lookups during traversal. The HashMap is only used at entry points (resolving a user ID to a node).

Shared arena logic lives in `tree/arena.rs`. Both UnilevelTree and BinaryTree compose the shared `Arena` struct for storage, alloc/free, resolve, BFS downline, upline walk, sponsor walks, and position queries. The abstraction was extracted when the binary tree was implemented.

## Node Visibility Convention

`Node` is the internal arena type. It is also the read-only view returned by traversal methods (`get_parent`, `get_children`, `get_upline`, `get_downline`, `get_branch`).

- `user_id`, `depth`, `enrolled_at` are `pub` — the consumer-facing read surface.
- `parent`, `children` are `pub(crate)` — arena indices that are meaningless outside the tree.

`TreePosition` is the enriched output type with derived data (downline counts, child count, position). Use it when consumers need computed data. Use `&Node` when they need raw traversal results.

A streamline is the exception (MLM-1234). Each of its streams is one line of people. A `Stream` holds them in a `Line`, which wraps a `UnilevelTree`. A streamline change set is a list of steps. Its `Leave` step links the people on either side of the leaver and changes nobody else. Its `Join` step stores no depth for the new person. So the depths in the tree are not kept up to date. No method of `Line` gives one out. The one exception is the fault it keeps when a snapshot held a wrong depth. That fault names the depth.

- `seats` and `get_parent` return `SeatState`, which has no depth.
- `position` counts the people above.
- `numbered` returns a copy of the tree with every depth counted from the top. Call it once and keep the copy when you need many depths.
- Saving a `Line` saves a numbered copy. The saved form is a `UnilevelTree`'s.

## Traversal Pattern

All downline and branch walks use iterative BFS with `VecDeque`. No recursion. This is non-negotiable — recursive traversal blows the stack on deep chains.

- BFS gives level-ordered results, which matches how distributors think about their organization.
- Upline walks follow parent links directly. O(d) where d is depth. No queue needed.
- `is_descendant_of` walks upline from the candidate, not downline from the ancestor. O(d) vs O(n).

Depth limiting is handled by the enqueue guard only. Nodes at the depth boundary are collected but their children are not enqueued.

## Position-Indexed Model

Child position is the key abstraction across tree types:

- **Unilevel:** Position = index in parent's `children` Vec. Unbounded width.
- **Binary:** Position 0 = left leg, position 1 = right leg.
- **Matrix:** Positions 0 through width-1.

The same `get_branch(user, position)` call works across all tree types. `downline_counts` in `TreePosition` uses `HashMap<usize, usize>` because positions can be sparse (binary node with only a right child has position 1 but not 0).

## Error Handling

Every fallible public method returns `Result<T, TreeError>`. No panics for input errors.

The one exception: internal consistency violations (e.g., a node claims a parent that doesn't list it as a child). These indicate a bug in the tree implementation, not bad input. Use `expect` with a clear message. Document the rationale inline.

Error messages follow the pattern: lowercase, no trailing period, context in parentheses. Example: `"position {position} out of range for user {user_id} (has {child_count} children)"`.

### Go error shapes: sentinel or struct

The Go side splits on one question. Does the condition carry a value a caller
would act on?

| Carries | Shape | Matched with |
|---|---|---|
| nothing to act on | `var ErrX = errors.New(...)` | `errors.Is` |
| a value to act on | `type XError struct { ... }`, pointer receiver on `Error()` | `errors.As` |

`ErrTransportClosed`, `ErrWorkerNotExited` and `ErrWorkerUnreaped` are the first
kind. `LiveRunExistsError`, `RunNotFoundError` and `RunNotRunningError` are the
second, and the first of those names its field as the thing that makes the
condition recoverable.

A diagnostic string is not a value to act on. The two protocol-version sentinels
are fixed strings; the call site wraps each one in a message that quotes the
offending wire payload. They are still sentinels, because nothing branches on
that payload.

Wrap with `%w` rather than returning the bare sentinel, so the message keeps its
context while `errors.Is` still reaches the sentinel.

Prefixes group by subject, not by file. `ErrWorker*` is the subprocess: did it
exit, was it reaped. `ErrProtocolVersion*` is the handshake: what does it claim
to speak.

### A stack overflow is not a panic, and recover cannot catch it

An `Error()` method that renders its own cause can recurse without bound if the
cause chain has a cycle. That ends in `fatal error: stack overflow`, which is a
runtime fatal error rather than a panic.

**`recover` does not catch it.** A caller that wraps the call in
`defer recover()` still loses the process.

Reached on HEU-797 by assigning a typed error to its own `Err` field, and by
pointing two typed errors at each other. Both were built by keyed composite
literal from outside the package, which is the shape a test double takes.

So a renderer that walks a cause must either bound the walk or refuse to call
through a cause it could re-enter. Containing the panic is not enough, because
this failure is not a panic.

`errors.Is` has the same unbounded property on a cyclic chain and hangs rather
than crashing. Guarding only the renderer leaves that open.

**A guard inside `Error()` reaches its own package's types and stops there.** A
cause of any other type has to be called, so a caller whose own `Error()`
renders the value holding it still recurses. `Error() string` takes no parameter
to carry a depth, the recursion leaves through a foreign method and comes back,
Go exposes no goroutine identity to key a re-entry set on, and a flag on the
receiver races two goroutines rendering one value. The standard library does not
defend against this either.

**A subprocess test can cover that limit, and one does.** A fatal stack overflow
cannot be recovered in-process, but a child process can be made to die of one
and the parent can assert the exit status and the message.
`debug.SetMaxStack(1 << 20)` keeps it under a second. That is how Go's own
runtime crash tests work.

`errors.Is` is not a precedent here, though it is easy to reach for as one. It
walks `Unwrap` and never calls `Error`, so a cycle closed through `Error` alone
returns at once rather than recursing. The cyclic-chain case above is a
different input.

## Tombstone Deletion

Removed nodes are tombstoned: cleared to `Uuid::nil()` with empty fields, then added to the free list. The next node placed in the tree reuses the slot.

Clear the slot on removal. This releases heap allocations (the children Vec) and marks the slot as dead so stale data is never accidentally read.

A change set removes nodes with three step kinds. `detach_leaf` removes a node with no children and refuses a node that has children. `detach_node` removes one node and leaves its children without a parent. A later step in the same set must move them, or the set is refused. `detach_subtree` removes a node and every node below it. All three refuse the root.

A live node never holds `Uuid::nil()`. Every mutation that adds a user to a tree refuses it with `NilUserId`. A streamline step that names it is refused too. (HEU-710)

`Arena::node` and `Arena::node_mut` hard-assert that the slot is live, in release builds too. Without the assert, a release build returns a freed slot as a node with no edges. Both builds were measured in release on 2026-10-19. The runs interleaved a `debug_assert!` build (A) with an `assert!` build (B):

- Branch collection under the root of a 131,071-node full binary tree, 50 per run, six pairs. A: 217, 231, 243, 211, 217, 220 µs, median 218.5. B: 268, 252, 241, 254, 242, 247 µs, median 249.5. About 31 µs more per collection, +14%.
- `calculate_binary_pairing` on the same tree with all 65,536 leaves as volume sources, 10 per run, eight pairs. A: 116.70, 98.93, 112.04, 102.88, 102.35, 99.73, 103.21, 99.21 ms, median 102.62. B: 103.53, 110.65, 103.97, 105.40, 99.07, 100.04, 100.35, 99.69 ms, median 101.94. No measurable difference.

Where the cost lands, read on 2026-10-19:

- Branch collection (`collect_subtree`, behind binary and matrix `get_branch`) calls `node()` twice per node. That is the first measurement.
- Binary commission's leg-volume pass calls `node()` twice per node across the whole tree. It is the only commission calculator that does. That is the second measurement.
- The other commission calculators walk through `walk_upline`, `bfs_downline`, `get_sponsored` and `get_sponsor`, which index `nodes` directly. Stairstep also calls `get_parent` once per breakaway, which reaches `node()` twice.
- Rank evaluation calls `get_children` from the leg-volume and leg-quality predicates, once per predicate it evaluates.
- Rank evaluation also orders users by depth. It calls `get_position` once per user in each tree that holds the user. Binary and matrix `get_position` call `node()` once.
- Change-set steps call `node()` and `node_mut()` on the nodes they touch. A `detach_subtree` step reads every node in the subtree it detaches. After the steps, every node below a placed or moved node whose depth changed is rewritten through `node_mut()`. A `promote_earliest` removal moves a whole subtree up one level, so each node in it pays that cost. Read 2026-12-14.

Rerun both measurements before changing these asserts back.

When this assert panics inside a check or apply op for change sets, the change handler catches the panic. It marks the tree unusable and answers `TREE_UNUSABLE`. A journal restore that fails does the same. Later ops on that tree answer `TREE_UNUSABLE` until `drop_structure` clears it. A create under that name answers `TREE_EXISTS`. A panic in any other op reaches the worker's `catch_unwind` and answers `INTERNAL_ERROR`. After a panic, nothing restores the engine's state. A freed-slot read is a bug. A loud failure beats a silently wrong payout.

## Testing Conventions

### Unit tests

One logical assertion per test. Build small trees by hand. Test names follow `method_behavior` convention: `add_root_to_empty_tree`, `add_duplicate_user_fails`.

### Test helpers

`test_uuid(n: u8)` generates deterministic UUIDs for small tests. `test_uuid_u16(n: u16)` handles tests exceeding 255 nodes. Shared test helpers live in `tree/test_helpers.rs` and are used by all tree types and property tests.

### Assert what a regression makes false

A test named for a behavior can pass through the exact regression it describes. Both of HEU-611's cases were found by deleting the code the test was supposed to protect and watching it stay green.

Before MLM-1264, `calculate_streamline` skipped frozen streams and reported each skip in a skip list. `mixed_active_and_frozen_returns_earnings_and_a_skip` asserted `!earnings.is_empty()` and that the skip list held one entry. Removing the unfrozen filter made the walk cover frozen streams. The response came back with two earnings and still exactly one skip. Both assertions passed, and the property the test was named for was broken. MLM-1264 removed the skip list. A frozen stream is now walked, and its owner is withheld from earning.

The general shape: asserting a result is non-empty proves something ran, not that the right thing ran. On a partial result, assert what is *absent* — how many walks, which stream ids, which earners — because a regression that does too much leaves every non-emptiness check green.

Deleting the guard and re-running is cheap and it is the only way to know. Do it for any test whose name makes a claim about what did not happen.

### One test can be the only thing holding several guards

Deleting a guard tells you whether *a* test catches it. It does not tell you
*which*. The answer is sometimes "one test carries four checks."

`Arena::validate_restored` checks four edge fields. Two have a dedicated test
naming them. The `sponsor` and `sponsored` checks are killed only by
`validate_restored_checks_every_edge_field`, the loop that walks all four. Two
plausible-looking single-field tests in its place would have left both
unprotected. Every remaining test would still pass.

So when a guard dies, note how many tests died with it. A guard killed by
exactly one test whose name does not mention it is a guard with no owner.

### A guard on the wrong property reports coverage it does not have

Worse than no guard, because it reads as proof.

A round-trip test named for a matrix holding-tank entry asserted four users
placed under the root. That is true whether or not the tank holds anything. It
proves the fixture built, not that the state the test is named for was reached.
The tank was empty on both sides of the round trip. The comparison was one
empty array against another. It passed regardless.

Point the guard at the state in the test's name, not at a side effect of
building the fixture.

### An acceptance test can go vacuous where a rejection test cannot

A rejection test that stops reaching its state starts failing, because the
absence of the error is the failure. An acceptance test that stops reaching its
state keeps passing, because two empty things match.

That asymmetry means a green rejection test is evidence about itself. A green
acceptance test is not. Ask of every acceptance test: if the fixture stopped
producing the state in this test's name, would it still pass? If yes, the test
needs a guard on that state, checked before the thing under test runs.

### Tree member order is not stable

`user_ids` on every tree type, and on `TreeNavigator`, reads a `HashMap`. The
order changes from run to run. A test that only passes when one member comes
first passes or fails at random.

HEU-965 hit this. A test for "the error names the lowest missing ID" placed
node 3 before node 2. A mutant that reported the first missing ID instead of
the lowest still passed it 10 runs in 20, because placement order is not
listing order.

Fix the order the test relies on. Wrap the tree in a test-local
`TreeNavigator` that delegates every method and returns `user_ids` in the
order you need, then assert that order before the call under test.

### The assertion can be wrong rather than the code

Two shapes of this cost time on HEU-797. Both produce a failing test against
correct behavior, which sends the reader to debug the wrong thing.

**`require.NotNil` and `assert.NotNil` reflect.** They report a typed nil as
nil. A nil pointer inside a non-nil `error` interface is not nil at the language
level, and that gap is often the property under test. testify reads it as nil
and fails. A nil slice behaves the same way.

**`errors.Is` can never match a target that is not comparable.** It skips the
equality path for a slice or map target, so the call returns false however the
chain is built. `errors.As` works on those types and is the one to reach for.

Before changing code to satisfy an assertion, check that the assertion measures
what its name says.

### A check that reads state from earlier subtests fails under `-run`

A Go test can share a map across its subtests, filling it in one and reading it in a later one. `go test -run 'TestX/one_case'` runs only the matching subtest. The map is empty, so the check fails though nothing is wrong. A failure in an earlier subtest also leaves the map short, which adds a second, misleading failure.

Make a check across fixtures before the subtest loop, from data the test already holds. `TestDetailCarriesVersionAndKind` works that way. Before its loop, it checks that each extra fixture's wanted kind in `wantKinds` is one a `detailFixtures` entry also has (MLM-1271).

### Property-based tests (proptest)

Every tree type must have these six property tests:

1. **Parent-child consistency.** Bidirectional: every child's parent points back, every parent's children list contains the child.
2. **Depth consistency.** Every node's depth equals parent's depth + 1. Root has depth 0.
3. **Upline completeness.** `get_upline(node, 0)` returns exactly `depth` nodes and ends at root.
4. **Downline containment.** Every node in `get_downline(user, 0)` satisfies `is_descendant_of`.
5. **Count matches collection.** `count_downline` equals `get_downline.len()` for any depth.
6. **Branch partitioning.** Union of all branches equals full downline. No duplicates, no missing nodes.

Use `build_random_tree` with randomized parent selection to generate arbitrary tree shapes. Reduce `node_count` range for O(n^2) properties.

Tree-type-specific invariants go on top of these six. Binary: max 2 children per node. Matrix: fixed width constraint.

### Edge cases

Every tree type must test:

- Empty tree (no root)
- Single-node tree
- Deep chain (1000 nodes)
- Wide fan (1000 children under one node)

These catch stack overflow, off-by-one, and performance issues that unit tests miss.

### Adding a tree type

The tree types are listed by hand, in Go and in the worker. Nothing generates one list from another. One worker unit test compares two of them. It requires `snapshot_label` to name the `tree_type` that `take_snapshot` emits for each `TreeInstance` variant. A new `tree_type` string from an existing variant is not covered. Find every branch on tree type before adding one:

```
git grep -nE 'treeType(Unilevel|Binary|Matrix)|"(unilevel|binary|matrix)" =>' -- '*.go' '*.rs'
```

Some of those branches refuse a type they do not name. Others fall through to a default that treats it like another type. Among them:

- Refuse: the worker's `create_tree` and `restore_snapshot` dispatches, `supportedTreeTypes`, `validateNodes`' slot-rule switch, and `checkNodePlacedShape`.
- Fall through: v1's attach planner. It treats a removed node with no position as unilevel and attaches every child to the parent.
- Fall through: v1's attach refusal. A removed node with a position in a view of width 0 lists the parent's free slots as if the width were 2.
- Fall through: the `nodes_changed` move check. It treats every type it does not list as having no slots. A new type with slots would have its attach moves refused, because they carry a position.
- Fall through: `snapshot_label` in the worker. A type it does not name skips the array check in `restore_snapshot` (MLM-1148).

A refusal fails at runtime, not in a test. A fall-through does not fail at all.

### Proptest regression files and vacuity checks

Proptest writes a `.proptest-regressions` seed file next to a test the first time a case fails. The project checks the legitimate ones in (see `binary_commission_properties.proptest-regressions`) so saved edge cases re-run for everyone.

Two gotchas show up when hardening these tests. A vacuity check deliberately breaks an assertion to confirm it fails, then reverts. That leaves a stray regression file for the artificial failure. Delete it before committing. Scope the delete to the exact file. A `rm tests/*.proptest-regressions` glob also wipes the checked-in ones. Separately, the `FileFailurePersistence::SourceParallel set, but failed to find lib.rs or main.rs` line during integration-test runs is benign. Proptest just cannot locate the crate root from the test binary. A saved seed replays proptest's random stream, not the shrunk input. The `# shrinks to` text after it is a comment. Describe a seed by the test it fails, never by its shrunk case. Came up in HEU-997.

Two more apply when mutating `apply_change` to check that its tests can fail:

* A mutation that breaks `apply_change` for every change set also breaks the test setup that calls it. The resulting failures prove nothing. Narrow the mutation to the step kind under test.
* A property test that fails under a mutation writes `engine/network-engine/proptest-regressions/tree/change/mod.txt`. Delete that file by name before committing.

### A property net can go quiet without failing

A property test that only asserts something holds after each op passes just as
well when the ops stop doing anything. Twice on the restore-validation branch,
the net looked complete and mostly tested an empty engine.

* Streamline. At the time, only a stream owner could sponsor an enrollment. With
  sponsors drawn from all members, about half of adds failed and runs stayed
  near four members.
* Board plan. At the time, the engine decided who could join. It kept the
  sponsor of each removed member. Once every member was removed, no later add
  had a sponsor. 205 of 256 runs sat on an empty engine.

Neither showed up as a failure. A probe that counted peak members, cycles and
full boards found both.

Before trusting a new property net, measure what it reaches. Count the states
its name claims, not only that it passed.

A generator that picks from a filtered list of members must handle an empty
list. A config can let every member leave the filter. With board re-entry off,
every member in a generated run can finish. A board property test once crashed
there, because it picked a sponsor from the seated or waiting members. The fix
was to fall back to a person who is always a legal sponsor.

A test that picks among engine objects by iteration order can also replay
differently, when the engine breaks ties in `HashMap` order. Pick by a key the
strategy controls, such as the lowest occupant, and print the serialized state
on failure. `BoardSet::state` breaks its own ties on `seq`.

### Completeness gate for commission ops

`every_structure_type_has_a_dispatchable_commission_op` (in `network-engine-worker/tests/worker_integration.rs`) stops a new plan type from shipping with an orphaned calculator. It has two halves. `commission_op` is a wildcard-free `match` over every `StructureConfig` variant. Adding a variant without an arm fails to compile the test crate, which forces you to name the op. A runtime loop then sends each named op to a real worker and asserts it never returns `UNKNOWN_OP`, confirming the op is wired into dispatch.

The two halves are not auto-synced. The runtime op list and `EXPECTED_OPS` are hand-maintained, so an op named in the match but omitted from the list slips the count assert. The backstop is the per-op integration test every real calculator gets. The gate also depends on `StructureConfig` staying exhaustive. If it becomes `#[non_exhaustive]`, the match would need a `_` arm and the compile-time forcing function breaks silently.

When you add a plan type: add its `StructureConfig` arm to `commission_op`, add the same op string to the runtime list, and bump `EXPECTED_OPS`.

## Shared Walk Module

Commission calculators that use level-based walks (unilevel, matrix, stairstep Walk 1, streamline, and generation) delegate to `commission/walk.rs`. The walk is generic over `TreeNavigator`. Plan-specific behavior is injected via `LevelWalkConfig` (e.g., matrix height ceiling) and the `should_stop` callback (e.g., stairstep breakaway boundaries). Binary uses pairing mechanics and does not use this module.

The walk function does not sort its output, and since HEU-641 the five commission calculators do not sort either. All five hand their earnings and walks to `walk_order::assemble`, which orders the walks, remaps each earning's collector id to a final walk index, and only then calls `sort_earnings`. Binary and board plan do not go through it. They return their own result types and never produce a walk. Stairstep still combines Walk 1 and Walk 2 before handing them over.

The walk takes a `&mut WalkCollector` as its last parameter and pushes one walk record per volume source as it goes. It records one step per node at each site that consumes a level. It also records a stop on every walk and names the break site when one fired.

Record a step with `walks.push_step`, never with `steps.push`. `push_step` is what holds a result to its step limit. `WalkCollector::push` holds the record limit. It also refuses a finished walk that takes the result over the step limit. Both return an error. The caller passes it up with `?`. A calculator builds its collector with `WalkCollector::new()`. `WalkCollector::discarding()` has no limits. Use it only for walks that no result returns.

In a test of a step site, that site must record the first step over the limit. At least one more step must follow it in the same walk. The test must assert the exact count. Without the later step, `push` gives the same error as `push_step`. The test then passes even when the site skips `push_step`.

The loop tail is one site with two mutually exclusive branches: a node with a rate is `Paid`, and a node whose rate table has no entry at its level falls back to zero and is `Forfeited`. Both consume the level, so one node yields one step either way.

The walk can also fail. A node that reaches its snapshot lookup with no snapshot returns `UplineNotInSnapshot` and no walk is pushed for that source. Walks already pushed for earlier sources stay in the caller's collector, which the caller discards along with the error rather than handing to `walk_order::assemble`.

The public calculators refuse a missing snapshot before the walk runs (HEU-731). So `UplineNotInSnapshot` reaches only a direct caller of the walk.

The `index` on a pushed walk is a collector id, not a position. `walk_order::assemble` replaces it with the real index and remaps the earnings that reference it.

Every caller of this walk passes a real collector. The throwaway-collector pattern belongs to the generation traversal in `generation.rs`, which has an uninstrumented `count_generations_upward` wrapper for stairstep Walk 2. Those earnings carry `walk: null`. That gap is deliberate, not a miss: design-rationale 029 excludes that traversal.

Stairstep calls the walk once per volume source rather than passing the full slice. This is because the `should_stop` closure captures a per-source group leader for breakaway boundary detection.

### A counter compared against a `uN` bound must be wider than `uN`

`walk_level_commissions` counted levels in `u8` and broke on
`level > config.max_depth`, where `max_depth` is also `u8`. At `max_depth: 255`
the counter saturates at 255, `255 > 255` is false, and the break never fires —
every ancestor past position 255 keeps earning at level 255. The bug is
unreachable for every other value, so it hides behind a green suite.

The fix is to widen the counter, not to bound the config: the JSON schema
publishes `"maximum": 255` at every `commissionable_depth` site, so a 254 ceiling
would tighten a published contract in three layers. The walk now counts in `u16`
and narrows back to `u8` once, immediately below the break, where
`level <= max_depth <= u8::MAX` holds by construction. `CommissionEarning.level`
stays `u8`, so nothing changes on the wire.

Same shape to watch for elsewhere: `GenerationCommissionConfig.max_generations`
and `MatrixStructureConfig.height` are unbounded `u8` config fields.
`count_generations_upward` happens to be safe because it checks before
incrementing, but the pattern is worth recognizing. When a loop counter is
compared against a config bound, the counter needs headroom above the bound's
maximum or the comparison is unreachable there. (HEU-612)

### Pass-up testing gotcha

Pass-up is plan-level config (same count for every distributor). In a linear chain tree, each node sponsors exactly one child, so that child is always passed up. This causes cascading skips where nearly every node is skipped. Use wider tree shapes (multiple children per node, with buffer nodes) when testing pass-up to avoid this artifact. Chain topologies are valid for property tests that verify invariants but not for integration tests that assert specific earning patterns.

## Per-Earner Thresholds: Filter Before Emit

Some plans configure per-earner thresholds on a shared walk (e.g., per-rank generation depth: silver caps at 2 generations, diamond caps at 7). Repeating the walk per earner is wasteful. The pattern is:

1. Walk once to the deepest configured cap (`walk_depth = max(default, max(per_rank_values))`)
2. Filter the emitted entries against each earner's own cap before commission emission

The filter sits between the walk primitive and `emit_*_earnings`. It looks up the earner's rank in the snapshot map, resolves the cap via a small helper (`earner_max_generations(rank, cfg)`), and admits entries where `entry.generation <= cap`. Entries for earners not present in the snapshot map should never appear in practice because the boundary set is built from snapshot keys; defensive `unwrap_or(default)` is fine.

Examples in `commission/generation.rs`:
- ThresholdRank source loop: shared walk + per-earner filter (HEU-425)
- SameRank per-rank-ordinal loop: each walk uses `earner_max_generations(rank_name, cfg)` directly because the walk is already partitioned by rank; no separate filter needed

When boundary mode partitions the walk by rank (SameRank), prefer threading the per-earner cap into the walk's termination value. When the walk is shared (ThresholdRank), filter after the walk. Don't reach for the walk primitive's signature — the constraint is at the call site.

## Board Plan Engine

A board plan is many small boards. In the engine it is a `BoardSet` (`board_plan/set.rs`). It holds the boards and who sits on them. It holds no settings, no sponsors and no waiting list. The caller decides every seat and every cycle. "Board Rules Live In Go" below has the rules (MLM-1235).

A `BoardSet` is not a tree type. It doesn't use Arena or implement TreeNavigator. The `TreeInstance::BoardSet` variant returns `None` from `as_navigator()`. Query handlers that call `as_navigator()` must handle the `None` case.

- Board dimensions are capped: width 2-5, height 1-4. A board is a flat position array in BFS order.
- `create_board_plan` makes one empty board. The caller sends its ID and the time. Every later board comes from a `split`. The caller sends those IDs too.
- Boards order by `(created_at, seq)`. The first board gets `seq` 0. In a split, the caller sends each new board's `seq`. The engine refuses any number but the next one, `next_board_seq`. The numbers go up by one in the order the new boards are listed.
- One person can sit on any number of boards, with one seat on each.

`apply_board_change` is the only op that changes a board plan. `check_board_change` tries the same steps and changes nothing. `get_board_plan` reads every board.

A change set is a list of `seat`, `unseat`, `split` and `dissolve` steps. The engine checks each step against the boards as the steps before it left them. A refused step undoes the whole set. A `split` takes the cycled person off the board and seats them nowhere. A `seat` step after it puts them on a new one. A `seat` that fills a board does not cycle it.

`BoardJournal` copies a board before the first change to it. For a board the set made, it keeps only the ID. A panic marks the structure unusable, as for trees. So does an undo that leaves a board unsound.

`BoardSet` refuses a split that would raise `next_board_seq` past `MAX_RESTORED_BOARD_SEQ`. Without that rule, `apply_board_change` could accept a state that `restore_snapshot` refuses.

Each cycle names what happened to the cycled member in `cycled_member_outcome`. `reentered` means they took a seat on `re_entry_board`. `finished` means re-entry is off and they left. `re_entry_board` is set only for `reentered`. Go and the worker refuse any other value, `waiting` included (MLM-1363).

`board_calculate_commissions` pays a list of cycles. It reads the loaded plan and not the boards. It applies the plan's commission eligibility rules to each cycled member, using `distributors`. It requires `cycled_member_outcome` on every cycle. It also requires `structure_id`, the saved structure that made the cycle. When any cycle's `structure_id` is not the request's `structure`, the worker refuses the request with `CYCLE_STRUCTURE_MISMATCH`. In Go, `SavedBoardCycle` holds both fields. `CycleEventDTO` rejects an unknown outcome.

All tree-layer types must remain serde-serializable. That includes BoardSet. See design-rationale 023.

## Timestamps

`enrolled_at` is Unix seconds (i64) throughout the engine. Not milliseconds, not nanoseconds.

It is also load-bearing, not just descriptive. A `promote_earliest` matrix removal moves the removed node's earliest-enrolled child into its slot, so the value decides *who moves up* when someone leaves. Ties go to the lowest slot. The Go removal planner reads the value from the engine. Anything that rebuilds a tree — reload, snapshot restore, migration — must carry `enrolled_at` through unchanged. Lose it or shift it and the tree still looks structurally correct, then promotes the wrong distributor on the next removal, with commission consequences and no error anywhere.

Assert it explicitly in round-trip tests. HEU-534 shipped a matrix reload where the value traveled correctly but nothing checked it; zeroing it during replay left the entire Go package green.

## Rank Evaluation: Empty `qualification.structures`

The `evaluate_ranks` worker handler registers tree navigators only for structures that a rank above the lowest names in its `qualification.structures`. The lowest rank's structures are not read, so a structure only it names needs no tree.

The request's `structures` map says where each plan structure is held. A key is a plan structure ID. Its value is the name the worker holds the tree under. A structure that a higher rank names must have an entry. An entry for a plan structure that no higher rank needs is ignored. Its tree does not have to be loaded. An ID that the loaded plan does not have is refused. In Go, `EvaluateRanks` and `RankDriver` take the map as a `ResolvedStructures` (MLM-774).

A distributor in none of the registered trees is not evaluated. It holds the plan's lowest rank. [Design rationale 026](../../content/design-rationale/026-bottom-up-rank-evaluation.md) covers a distributor in some of them and not others.

So a plan whose higher ranks name no structure gives every distributor the lowest rank. No higher rank is reached. A test that needs a higher rank must create a structure and place the distributor in it. A rank above the lowest must name that structure.

A distributor in no registered tree is never evaluated against a higher rank whose qualification names no structure. HEU-953 tracks it.

Every member of a tree whose structure a rank above the lowest names must have an entry in `distributors`. `evaluate_ranks` refuses a request that leaves one out. The error is `EVALUATION_ERROR` and it names the lowest missing user ID (HEU-965). A test that places a node in such a tree must give that node inputs, even when its rank is not asserted.

## Linking Plan Structures To Saved Structures

`structure_links` says which saved structure serves each plan structure. ADR-030 has the decision (MLM-774).

| Type | What it does |
|---|---|
| `StructureLinkStore` | Stores links. It has a Postgres twin and a memory twin |
| `StructureLinker` | Makes and replaces links. It reads the saved structure's kind from its events. It refuses a kind that the plan structure's type cannot use |
| `StructureResolver` | Finds the saved structure for each structure of a plan. `Resolve` reads today's links. `ResolveRecorded` uses the record that the caller passes. `SavedIDs()` of `LastUses` is one such record. A structure the record does not have gets today's link |

**Only `StructureLinker` may write a link. Only `StructureResolver` may build a `ResolvedStructures`.** The guard is `structure_link_guard_test.go`. Its `linkNames` map lists each guarded name with the files that use it. The test fails when another non-test file uses one. It also fails when a listed file stops using its name. It reads Go names. It does not see SQL that writes the table.

- `PlanResolution.ForRun` fails while any structure of the plan did not resolve. Its error is an `*UnresolvedStructuresError`. It lists each one and why.
- **A commission run takes its set from `ForRun`.** It returns a `RunSet`. `RunInputs` and `CarryInputs` take no other type. The guard refuses another non-test file that names its field or writes `RunSet{x}`. It does not see the inner literal of `[]RunSet{{x}}`.
- **Never pass `PlanResolution.Linked` to a calculation call.** The calls take a `ResolvedStructures`. The compiler allows it. `Linked` returns only what did resolve. A run that skips the missing entries pays the rest and reports no error.
- Rank evaluation uses `Linked`. The worker refuses the request when a rank above the lowest names a structure that is not there. It also refuses when that rank names a streamline or a board. MLM-1230 has the decision to keep that refusal.
- `servingKinds` says which saved kind each plan structure type needs. `StructureLinker` and `StructureResolver` both read it through `kindServing`. A request to the linker gives the type in `LinkRequest.PlanType`.
- `StructureLinker` reads trees, streamlines and board plans.
- `ReplaceLink` takes the saved structure the caller expects to replace. It checks the kind of the new one first. Then, when the active link names another than expected, it returns a `*LinkChangedError` with the current link. A repeat of a replacement that landed gets that error too. Its current link then names the new saved structure.
- `mlmforge links create` and `links replace` call `StructureLinker`. `links list` calls `StructureResolver`. `links history` reads the store (UC-NET-057).
- `CalculateMatrix` takes the shape `RecordedShape` read. It refuses the shape of any tree but the one the set names.

## What A Commission Run Records

Each run saves which saved structure served each plan structure. `commission_run_structures` holds one row for each. ADR-030 has the decision (MLM-774).

To run a period:

1. Call `ResolveRecorded` with `SavedIDs()` of what the run store's `LastUses` returns for the period. A period with no runs has no uses. It gets today's links. **Resolve once.** Use the same `PlanResolution` for the ranks and the run. The ranks take `Linked()`. The run takes `ForRun()`. Nothing compares the two.
2. Load the plan and each saved tree and streamline of the set into the worker. `TreeWriter.Load` loads a tree. `StreamlineWriter.Load` loads a streamline. Build each of these writers over the worker that will calculate. A board plan needs no load to be paid.
3. Evaluate the period's ranks with `RankDriver.EvaluatePeriod` and `Linked()`. It fails when a rank above the lowest names a streamline or a board. This comes before the calculations. The snapshots of a commission request hold each person's rank.
4. Read the carried volume of the earlier period's active run with `ParseCarryForward`. `GetActiveRun` returns that run.
5. Call `PlanCarry`. When it returns a `*CarryChoiceNeededError`, ask a person for each choice it lists. Then call it again with `Choices`. For `keep`, also pass `Held`.
6. Call `ReplaceRun` when the period has an active run. Call `CreateRun` when it has none, also after `VoidRun`.
7. Call `NameMoves`. Show a person which run it compared with, and each name that moved. When there was no run to compare with, say that. If an ID is wrong, call `VoidRun`, correct the plan and start again.
8. For each plan structure, calculate with the run set's `Resolved()` and call `SaveResults`. A board plan is paid from its saved cycles. "Paying a board plan" has the steps. Pass `CarryPlan.Use` as a binary request's `CarryForward`.
9. Build one `CarriedVolume` for each binary structure from the `CarryForward` that its calculation returned. Give it the plan structure ID and name, and the saved structure ID from the run's set. Pass them all to `CarryForwardFrom`. Call `CompleteRun` with the result. It refuses an entry whose saved structure or name differs from the run's record.

These mistakes give a wrong amount and no error. "Paying a board plan" has the ones for a board plan.

- **Take carried volume only from a run whose status is `complete`.** `GetActiveRun` also returns a running run, which has no carried volume yet. A voided run still holds its old volume.
- **Give `CompleteRun` an entry for every binary structure.** A missing entry is not refused. The next period then has no volume for that structure.
- **Give each entry the `CarryForward` of its own calculation.** Nothing notices when two entries have each other's leg amounts.
- **Give `Held` every position of the tree.** It maps the saved structure the run will use to that tree's node UUIDs. Volume of a position that is not in the list goes unused.
- **After a rerun, run each later period that used its carried volume again.** Nothing detects a run that used the old volume.

`plan_structure_runs_integration_test.go` pays two periods in a row against a real worker and Postgres. `saved_streamline_runs_integration_test.go` pays two periods of a plan with a streamline. It renames the streamline between them. `saved_board_runs_integration_test.go` pays two periods of two plan structures that share one board plan. `TestRerun_AfterALinkIsReplaced` covers a rerun in the run store, without a worker.

**A rerun may not change its saved structures unless the caller accepts it.**

`CreateRun` and `ReplaceRun` compare each plan structure with the last run of the period that used it, voided or not. A row that only holds dropped volume is not a use. A difference returns a `*StructuresChangedError` with the run and both UUIDs. A latest run that recorded no structures is refused too. `AcceptChangedStructures` allows both.

- Results and carried volume are keyed by plan structure ID. The `structure` column of `commission_results` holds the name the run recorded.
- `SaveResults` refuses a plan structure that the run did not record, or recorded only for its dropped volume.
- `NameMoves` lists each name that has another plan structure ID than in a run of an earlier period. It gives both IDs. It is a warning, not a refusal. Someone may have given a renamed structure a new ID by mistake.
- `NameMoves` never compares a run with another run of its own period. It finds the nearest earlier period with a run that is not voided. It compares with that run. Periods are in the order of their first runs. So a voided run and the run made again after it are compared with the same run. That changes only when an earlier period was run or voided in between.
- `ComparedWith` names the run it compared with, also when no name moved. It is nil when there was no run to compare with.
- Call `NameMoves` right after each new run.
- `NameMoves` can miss an ID that changed between a run and its own rerun. It shows the change only if the earlier period's run also had that name, with another ID than the rerun has.
- A rerun uses the recorded saved structure as it is now. It does not read the structure as it was at period end (MLM-713).
- `CreateRun` and `ReplaceRun` lock the period with an advisory lock before they read its earlier runs.

### Carried volume from another saved structure

Carried volume belongs to positions in one tree. The engine ignores volume for a position its tree does not hold. It reports nothing. So `PlanCarry` compares the saved structure of each entry with the one the run uses.

| Case | Allowed choices |
|---|---|
| Same saved structure | None needed. The volume is used |
| Another saved binary tree | `keep` or `drop` |
| The plan does not have the plan structure, or its saved structure is not a binary tree | `drop` |
| Every position holds zero | None needed. There is nothing to use |

- `keep` uses the volume of each position that `CarryInputs.Held` lists for the new tree.
- The run saves the choice and the volume it did not use. That volume never feeds a later period. A rerun of the same period chooses again. Nothing compares the two choices. Read the earlier one with `GetRunStructures`. Show it to the person.
- `PlanCarry` refuses a choice that no carried volume needs.

## Contract-Test Harness: `setup_raw` for Byte-Sensitive Fixtures

`engine/network-engine-worker/tests/contract_tests.rs` and `internal/networkengine/contract_test.go` round-trip fixture setup steps through `serde_json::Value` / `map[string]any`, which sorts object keys. Go's `json.Marshal` always sorts, and the Rust side sorts too since `serde_json::Value` is a `BTreeMap`.

Use `setup_raw` when the fixture needs to control its own bytes. Malformed JSON, duplicate keys, or a specific key order the assertion depends on — none of those survive a round-trip through a map. `setup_raw` lines are sent verbatim as NDJSON. `setup` and `setup_raw` are mutually exclusive per fixture, and the harness asserts it.

It is no longer required just because a fixture loads a plan. That rule existed because sorting puts `config` before `type` in an adjacently-tagged `StructureConfig`, which made serde buffer the content, which stripped the string-to-`u8` coercion that a `rate_table` keyed by `u8` needs. Loading a plan through `setup` failed outright. HEU-648 fixed that with `deserialize_with` helpers in `engine/network-engine/src/serde_helpers.rs`, so either key order parses now.

Existing plan fixtures still use `setup_raw`. Leave them: changing a fixture's encoding path changes the bytes the worker sees, which is not a change worth making without a reason.

Pattern: `request_raw` exists for the same reason on the request side. If you find yourself adding a new escape hatch for `params`, follow that precedent.

## Contract-Test Harness: Numbers Compare As Exact Decimals

Both contract runners compare numbers as exact decimals. A fixture may write `500` or `500.0`. The worker writes every decimal in normalized form, with no trailing zeros. A string is never equal to a number, so a quoted `"500"` still fails against `500`.

## Contract-Test Harness: No Per-Fixture Filter

`contract_tests.rs` holds exactly one test function, `contract_fixtures_match_worker_behavior`, which loops over every fixture in `engine/testdata/contracts/`. Fixture names are not test names.

Filtering by one — `cargo test --test contract_tests calculate_streamline` — matches zero tests, prints `0 passed; 1 filtered out`, and **exits 0**. That reads as a pass, which is worse than a failure.

Run it unfiltered. To confirm a specific fixture actually executed, add `-- --nocapture`: the harness prints `contract: <name> -- <description>` for each one.

That line is indented two spaces, so `grep '^contract: '` matches nothing and exits nonzero **with no test failure** — the same reads-as-a-pass trap in a different disguise. Grep without the anchor.

HEU-583's plan specified the filtered form on three steps, including the two that changed the money path and the wire contract. Following it literally would have recorded "Expected: PASS" against a run that asserted nothing.

The trap is not specific to contract tests. Any name filter that matches nothing prints `filtered out` and exits 0. HEU-611 hit it in `worker_integration`: `cargo test -p network-engine-worker --test worker_integration streamline` never ran `repeated_source_yields_distinguishable_skip_records`, because that name contains no "streamline". The plan prescribed that filter for three steps and the test was RED at the time, so the step would have reported a pass over a test that had never executed.

A filter selects on the *test function's* name, and a suite's tests are not all named after the thing they test. Read the `N passed` count against the number of tests you expect, or run unfiltered. `0 passed` is the loud case; the quiet one is a filter that catches most of a group and drops one.

## Contract-Test Harness: A Message That Extends Another Breaks Its Fixture

`message_contains` matches a substring. It cannot anchor the end of the message.

So a new error message that starts with an older message's whole text makes the older fixture match both. HEU-1009 hit this. It added a nil-sponsor refusal for holding-tank entries whose message began with the whole text of the nil-user refusal. The nil-user fixture's `message_contains` then matched both. Both refusals were removed with the engine's holding tank.

When you add a sibling variant, make its message differ from the older one before the older text ends. Otherwise, pin the distinction in a Rust unit test that asserts the variant.

## For A Mutation Check, Read The Go Contract Runner

The Rust contract runner is one test. It panics on the first fixture that does not match, so it names one failure and hides the rest.

The Go `TestContractFixtures` runs each fixture as its own subtest. It names every fixture that fails. When you break a behaviour to see which fixtures pin it, read the Go runner.

The Go runner talks to the built worker. Rebuild the worker after the mutation, and again after you restore the file. (HEU-960)

## A Calculator-Level Determinism Test Cannot Catch The Walk Sort

`walk_order::assign_indexes` sorts a response's walks into a total order, but
for all five calculators that sort is a no-op. They already emit in the order
it produces.

| Calculator | Emission order | Sort is |
| -- | -- | -- |
| `calculate_unilevel` | one `walk_level_commissions` call over the whole `volume` slice | a no-op |
| `calculate_matrix` | same | a no-op |
| `calculate_stairstep` | `for source in volume` | a no-op |
| `calculate_generation` SameRank | rank-outer over `unique_ranks`, sorted by ordinal first, then `for source in volume` | a no-op |
| `calculate_streamline` | every stream sorted by stream id (HEU-969) | a no-op |

So a "two runs produce identical indexes" property written against any
calculator cannot fail. Deleting the sort outright leaves it green. The sort's
own unit tests in `walk_order.rs` pin it. Streamline emitted in `HashMap` order
until HEU-969 sorted its streams.

Two traps apply to any test that relies on `HashMap` order. Build **two** engines rather than running one twice: a
single `HashMap` repeats its own iteration order, so the one-engine version is
vacuous. And two separately built maps get different `RandomState` keys but not
necessarily a different order for a small table, so `prop_assume!` that the two
emission orders actually differ, or roughly half the small cases prove nothing.

Before HEU-969, this was verified by deleting the sort and watching which tests failed. (HEU-641)

## Numbers Are Exact Decimals

- `AuthoredDec` and `Dec` read JSON numbers only, and refuse a quoted number.
- Adding, subtracting and multiplying give the exact result or a `NumericError`, never a rounded one.
- Six operations are inexact. E1 to E4 each have one rule:
  - E1 is `div_ratio`, the reported volume ratio. It follows rust_decimal 1.43's `checked_div`: half to even at the largest scale of 28 or below that fits 96 bits.
  - E2 is `mul_div_ratio`, the volume-ratio payout. It rounds once, half to even, at 13 places. When 13 places do not fit 96 bits, it uses the largest smaller scale that does.
  - E3 is `mul_div_trunc`. It truncates toward zero at a given scale.
  - E4 is `floor_div`, a cycle count. It rounds down to an integer.
- The other two round money. Each earning's money is rounded to the plan currency's minor unit with `round_minor`, ties away from zero.
- An aggregate cap is split with `allocate_largest_remainder` in whole minor units, so the shares sum exactly to the cap.
- `sum_exceeds` compares a sum with a bound exactly, in wide integers. An aggregate cap uses it, so a group whose total does not fit a `Dec` is still settled.
- An authored value must have an absolute value below 10^15, with at most 10 decimal places.
- serde_json's `arbitrary_precision` is a normal dependency of both crates. A number on the wire never passes through `f64`.
- Tests write decimal values with `d!()`, and compare against a literal with `assert_d!`.
- A request line that does not parse as a request gets `INVALID_REQUEST` with an empty `id`.

## sha2 0.11 Returns An Array With No `LowerHex`

`Sha256::digest` in sha2 0.11 returns a `hybrid_array::Array`, not something
that implements `LowerHex`. The 0.10 idiom does not compile:

```rust
format!("{:x}", Sha256::digest(bytes))   // does not compile on 0.11
```

Format a byte at a time instead. `engine/network-engine-worker/src/handlers/common.rs`
has the working shape.

The dependency is declared `default-features = false`, which turns off the
`oid` feature. That costs 7 new lockfile entries: `sha2`, `digest`,
`crypto-common`, `block-buffer`, `hybrid-array`, `typenum` and `cpufeatures`.
Leaving defaults on additionally pulls `const-oid`, which nothing here needs.
(HEU-641)

## Rust Tests: Package Scope Used To Lie (fixed, HEU-648)

`cargo test -p network-engine-worker` is safe now. It was not before 2026-08-22, and the history is worth keeping because the failure mode was so convincing.

`network-engine` used to enable `serde_json/preserve_order` as a dev-dependency. `network-engine-worker`'s tests inherited it through Cargo feature unification, which needs both crates in the same build. Scoping to one crate dropped the feature, `serde_json::Value` reverted to sorted keys, and any test that round-tripped a plan through `Value` broke on the adjacently-tagged `StructureConfig` with `invalid type: string "1", expected u8`. It looked like a real deserialize bug. It was a build-scope artifact, and it nearly produced a false "main is red" report during HEU-603.

HEU-648 removed the feature. The integer-keyed config maps now parse their keys on either path, so key order stopped mattering and nothing needs `preserve_order` to hold. Every build that includes the worker links the same `serde_json`. `cargo tree -i serde_json` reports `arbitrary_precision, default, raw_value, std` for each of these: `-e normal,features --workspace`, `-e all --workspace` and `-e all -p network-engine-worker`. `-p network-engine` on its own has no `raw_value`.

Two rules survive, for different reasons:

- **Run the full suite anyway.** It takes about 1.5 seconds, so scoping buys nothing, and a per-package run is one more thing to get wrong.
- **Lint with `cargo clippy --all-targets --workspace -- -D warnings`.** That is what CI runs (`.github/workflows/ci.yml`), and `--all-targets` is what catches lints in test code. HEU-560 added it.

### The production binary is no longer a third configuration

It used to be. `preserve_order` was dev-only, so `cargo build` never activated it and the shipped worker sorted keys while the wide test build did not. Nothing in the test suite exercised the bytes production emitted.

That is closed. The same NDJSON request piped through a `cargo build -p network-engine-worker` binary and a `cargo build --workspace --all-targets` binary now produces byte-identical output. `network-engine-worker/src/protocol.rs` carries a regression test, `value_payload_emits_sorted_keys`, that fails if `preserve_order` ever re-enters the graph — though only at workspace scope, since a `-p` run would not pull the dev-dependency in either.

`handle_load_plan` still deserializes straight off the `RawValue` (`network-engine-worker/src/handlers/common.rs`) rather than through `Value`, which remains the right shape for a hot path. But routing plan-bearing params through `parse_params` is no longer a correctness hazard.

## Serde And Cargo Gotchas (HEU-648)

Four things that cost real time on HEU-648. All are live traps for the next
person, not history.

### `Option<T>` plus `deserialize_with` silently makes a field required

Serde reads a bare `Option<T>` field as `None` when the key is absent. Adding
`deserialize_with` **disables that**, and the field starts erroring on absence.
Measured:

| Field shape | Absent key |
|---|---|
| `Option<T>` | `Ok(None)` |
| `Option<T>` + `deserialize_with` | `Err("missing field")` |
| `Option<T>` + `default` + `deserialize_with` | `Ok(None)` |

Always pair the two. `config/bonus.rs`'s `decreasing_rates` shows the shape.
Getting this wrong is a silent wire-contract break: every payload omitting the
field starts failing, and no existing test necessarily covers absence.

### `from_value` coerces integer map keys; serde's `Content` buffer does not

`serde_json::from_value::<T>(v)` deserializes integer map keys fine, because
serde_json's own map-key deserializer coerces numeric strings. Serde's `Content`
buffer — reached through a tagged enum whose content arrives before its tag —
does not.

The consequence for tests: **a test that uses `from_value` to "exercise the
buffered path" is not exercising it.** It passes against code that has no key
handling at all. To reach the buffer you need a tagged enum with the content key
emitted first. `config/bonus.rs`'s `BufferProbe` test enum does exactly that.

### A test can read an enum's variant names from its derived `Deserialize`

A hand-written list of every variant, such as `EligibilityRule::ALL`, goes stale when a variant is added. An exhaustive `match` forces an edit where the variant is handled. It does not force one in the list.

`#[derive(Deserialize)]` on a fieldless enum passes every variant's name to `Deserializer::deserialize_enum`. A test `Deserializer` that records that slice and returns an error gets the names without changing the enum. The test then checks that the list holds each name once. `all_lists_every_rule_once` in `commission/mod.rs` is an example.

Two serde attributes break the check:

- A `#[serde(skip)]` or `#[serde(skip_deserializing)]` variant is left out, so the test cannot see it.
- A `#[serde(alias)]` adds a name, so the count no longer matches the variants.

### `pub(crate)` helpers used only from `#[cfg(test)]` fail `clippy --all-targets`

A helper introduced in one commit and first used in the next is dead code in
between, and `cargo clippy --all-targets --workspace -- -D warnings` rejects it.
If your branch may not contain a red commit, a helper has to land in the same
commit as its first real caller. This reshapes commit boundaries, so plan for it
rather than discovering it at commit time.

### Cargo does not relink on a bare feature-graph change

Comparing what two build configurations emit — say `cargo build -p foo` against
`cargo build --workspace --all-targets` — requires `touch`ing a source file
between the builds. Otherwise the second build reuses the first artifact, the
outputs are trivially identical, and the comparison proves nothing. This one is
quiet: the check appears to pass.

## An Over-Wide Integer From A `Value` Is A Bare "invalid number" (HEU-993)

The engine builds `serde_json` with `arbitrary_precision`. Under that feature,
the same over-wide integer gets two different refusals:

| Parsed with | Refusal for 256 in a `u8` field |
|---|---|
| `serde_json::from_str` | ``invalid value: integer `256`, expected u8`` |
| `serde_json::from_value` | `invalid number` |

The `from_value` message names neither the value nor the type. The exception is
a field inside an adjacently tagged enum, such as a structure config, when its
content arrives before its tag. Serde buffers that content. The buffered path
gives the full message under either call. With the tag first, nothing is
buffered.

A test that asserts on a deserialize error message should parse from text. That
is also how the worker reads a request.

## Worker Binary Freshness

The Go integration suite fails if the Rust worker binary is older than a `.rs` file the binary is built from (`staleWorkerBinary` in `transport_test.go`, HEU-615). A stale binary used to be picked up silently, so a green `go test ./...` could mean the Rust half of the seam was never rebuilt.

Running `go test` while a `cargo build` or `cargo test` is rebuilding the worker trips this check across the whole suite. Each integration test fails with `worker binary <path> is older than <file>` or `worker at <path> is older than <file>`. Build first, then run the Go suite on its own.

The walk skips two things it cannot be stale against.

`engine/target/` holds sources cargo regenerates during the same build that produces the binary. Counting them would report the binary as stale against its own output.

`<crate>/tests/` holds Rust integration tests. Cargo compiles those as separate crates linked into their own test binaries, never into `network-engine-worker`. Counting them produced a failure that no rebuild could clear, because cargo had nothing to relink and the binary's mtime never moved (HEU-634).

The exclusion is anchored to the crate root, meaning a `tests` directory sitting beside a `Cargo.toml`. A `tests` directory under `src/` is a unit-test module, declared with `mod tests;` and compiled into the crate, so it stays in the walk. Matching on the directory name alone would skip it and silently re-open the false green the guard exists to close.

When the guard fires it names the offending file. Rebuild:

```bash
(cd engine && cargo build --workspace)
```

Do not `touch` the binary itself. That clears the guard without rebuilding, which is exactly the stale-binary state HEU-615 exists to catch.

`cargo fmt` is the trigger people do not expect. It rewrites `.rs` files. Running it after a build makes the binary stale. The next `go test ./...` then turns every worker-dependent test red at 0.00s. The formatter looks like the culprit and is not. Rebuild and re-run.

## Chain The Two Suites With `&&`, Never `;`

The suite spans two toolchains. A single "did it pass" answer needs both. `;` does not give you one:

```bash
go test -timeout 20m ./... ; (cd engine && cargo test)     # reports only cargo's status
go test -timeout 20m ./... && (cd engine && cargo test)    # reports the first failure
```

Both halves carry their own `cd`, because there is no `Cargo.toml` at the
repository root and a bare `cargo` command run from there fails before it tests
anything.

With `;`, a green Rust run masks a failed Go run. The shell then exits 0. This is not hypothetical: a run that reported exit 0 on this branch had 41 failing Go tests in it.

Report a pass as a count per runner, not as one exit status. Naming both totals and both denominators is checkable. "Exit 0" hides how many commands the status covered.

## An Absent Worker Binary Fails In CI And Skips Locally

`findWorkerBinaryAt` skips when the worker binary is missing, which is what lets
`go test ./...` work on a machine with no Rust toolchain. When `CI` is set it
fails instead. Tests reach it through the `findWorkerBinary` wrapper.

The reason is that `go test` counts a skipped test as a success. CI once ran the
whole Go suite with no worker binary present and reported green while every test
that needed a live worker did nothing (HEU-660). The Go job now builds the
worker before the suite runs, and the guard is what tells us if that build ever
comes out again.

If you meet this failure locally, something in your environment is setting `CI`.
The message names the path it checked and the value it read.

## The Freshness Verdict Is Cached Per Instance, Not Per Package

`workerFreshness` caches one staleness answer so the source walk runs once
rather than on every call. The verdict belongs to the binary and source root it
was computed from.

This used to be three package-level variables behind a `sync.Once`, which meant
the first caller to reach it fixed the answer for every later caller no matter
what they asked about. That is fine while one pair of paths is the only pair in
play, and it broke the moment a test passed a different pair: the cached "not
stale" verdict from a temp directory answered the real tree's question, and
HEU-615's guard silently stopped firing. Found in review during HEU-660.

If you need a verdict about a different binary or source root, construct your
own `workerFreshness`. Do not reach for the package one.

## Streamline: Rank Gates Qualification, Not Rate

`calculate_streamline` builds its rate table so every plan rank maps to the *same* per-level percents (`commission/streamline.rs`). Rank does not change what a level pays. It only decides whether a distributor clears that level's `min_rank` threshold, through the dynamic-compression check in `walk.rs`.

This is the opposite of unilevel and matrix, where `rate_table` is keyed by rank and a higher rank earns a higher percentage. A test that raises a snapshot's rank on streamline expecting a bigger payout will see no change — the distributor either qualifies at that level or is skipped entirely.

## Qualification History Persistence

`evaluate_ranks` is stateless in the Rust engine. Per-period rank results are
persisted on the Go side via `QualificationHistoryStore`, behind the opt-in
`WithPersistence(periodID, store)` option on `EngineClient.EvaluateRanks`.

### Write semantics

`SaveResult(ctx, periodID, evaluation)` replaces the period completely. The
Postgres implementation runs `DELETE FROM qualification_history WHERE
period_id = $1` followed by `pgx.CopyFrom` inside one transaction. This is
the only correct pattern: per-row UPSERT cannot remove users dropped from a
re-evaluation, breaking BR5 from the design.

### The recorded structures

`SaveResult` also records the saved structure that each plan structure used, in
the same transaction. `GetStructures` reads what the latest evaluation used. A
structure that the latest evaluation left out keeps its row, marked as not used.
`LastUses` reads those rows too.

`SaveResult` returns a `*StructuresChangedError` when a plan structure would use
another saved structure than in its last use in the period. It changes nothing.
`AcceptChangedStructures` in the evaluation allows the change. `EvaluateRanks` sets
it for the option `AcceptingChangedStructures()`.

To rank a period again on the saved structures it used, pass `SavedIDs()` of this
store's `LastUses` to `ResolveRecorded`. Accept a change only when a person says
that the old structure was wrong.

`Backfill` passes one set for all its periods. It stops at the first period that
used another saved structure. It names that period. Backfill the periods before
and after a move in separate calls.

When the latest evaluation recorded no structures, the next one that has some is
refused until the caller accepts it. That holds even when an earlier evaluation
of the period did record some. The period's current ranks came from the latest
evaluation. Nothing says which saved structures it used. The store cannot
tell an evaluation that used none from one saved before migration 000019. A
period with no ranks is not refused for this. An evaluation that uses no
structures is not refused either.

### period_id contract

The store treats `period_id` as opaque and compares it in byte order.
Callers must zero-pad so the strings sort correctly: `"2026-05"`,
`"2026-W21"`. Mixed widths like `"2026-1"` / `"2026-10"` / `"2026-2"` sort
incorrectly. The shared qualification history store suite has a case for this
failure mode.

### Read semantics

- `GetByPeriod(periodID)` — ordered by `user_id` ASC. PK serves this query
  directly.
- `GetByUserAndPeriodRange(userID, fromPeriod, toPeriod)` — inclusive on
  both ends, ordered by `period_id` ASC. The `(user_id, period_id)`
  secondary index serves this as a leftmost-prefix range scan.
- `GetByUsersAndPeriodRange(userIDs, fromPeriod, toPeriod)` — the batched
  form of the above: one bounded read for a set of distributors over a
  period range, inclusive on both ends. Ordered by `period_id` ASC, then
  `user_id` ASC. The same `(user_id, period_id)` index serves it
  (`user_id = ANY(...)` plus range). An empty `userIDs` or
  `fromPeriod > toPeriod` returns no rows. Missing `(user, period)` pairs
  are omitted, never synthesized as Unranked (BR7). `BuildHistoryWindow`
  uses this as the single bounded read that replaced the per-period
  `GetByPeriod` fan-out (HEU-516).

Missing rows mean "not evaluated for this period." Rows with `rank IS NULL`
hold an Unranked result. The engine returns one only for a plan with no
ranks (HEU-761). The HEU-446 window and tenure gates treat both as below
threshold.

### Error contract on the engine client

`EvaluateRanks` returns the engine result and a wrapped store error when
the worker call succeeded but the store write failed. NFR4 guarantees no
half-replaced data — prior period rows are intact. The caller can retry
the store write or surface the failure. A retry does not help with a
`*StructuresChangedError`. The returned ranks were not saved.

## Period ID Labels (`internal/period`)

`internal/period` turns a plan's `PeriodConfig` (length + `start_date`) into
ordered, lexicographically sortable `period_id` labels. It also gives the moment
each period starts and ends in the company's time zone. It reads no clock and no
database. The periodic `RankDriver` (use-case UC-NET-010) uses it to size and
build the prior-period axis.

Labels are worked out from calendar dates. `period.Date` is a year, a month and a
day, with no clock time. A label never depends on a time zone. Code that has a
clock time turns it into the company's date with `Zones.DateOf` first. In a
Denver company, 20:00 on October 31 is October 31. In UTC it is already
November 1.

Label formats, all zero-padded so the strings sort chronologically: month
`2006-01`, quarter `YYYY-QN`, semi-month `YYYY-MM-H{1,2}` (H1 = days 1-15,
H2 = 16-end), week `ISOyear-Www`.

Non-obvious: a **week `period_id` is the ISO week of the anchor-aligned 7-day
bucket start**, which can differ from the input date's own ISO week. Weeks are
7-day buckets off the plan's `start_date` grid, not calendar Mon-Sun weeks, and
the label is `bucketStart.ISOWeek()`. Consecutive buckets still map to
consecutive ISO weeks (7 days shifts the weekday by zero and the ISO week by
one), so labels stay sortable and unique. `TestLabelSortable` verifies this
across 53-week ISO years. Do not "fix" the label to use the input date's ISO
week.

### Period start and end

`Sequence.Bounds` takes a date and the company's zones. It returns the moment
the period starts and the moment the next one starts. Each is the first moment of
a date in the company's time zone (ADR-032). That is midnight, unless the clocks
skip midnight that night.

- `platform.TimeZoneStore.Load` returns the zones (UC-PLATFORM-008). Load them
  once for a run. With no zone set, its error wraps `platform.ErrNoTimeZone`.
- **Do not build a period start or end with `time.Date`.** Outside
  `internal/period`, a guard test refuses `time.Date` in any non-test file it
  does not list.

An admin sets the zone with `mlmforge timezone set`. These limits apply:

1. The first zone applies to all dates, so check it as soon as it is set. A later
   change applies only from its own date, which is at least two days ahead. A
   date that has already started keeps the zone it had, even if no pay run has
   used it.
2. The period that is running when the zone changes gets longer or shorter once,
   by the time difference.
3. One installation serves one company, and it has one time zone.
4. Rolling back migration 000024 deletes the history, and past periods can then
   move.

**To cancel a change that has not applied yet, set another one from the same
date. Give it the zone that applies on the day before that date.** The date has
to be at least two days away. The new change also replaces every other pending
change that starts on or after that date. A replaced change stays replaced. Set
it again if you still need it.

## Nil Go Collections Marshal as `null`

This bites every request DTO with a map or slice, not one handler. Read it
before adding a handler that takes a collection param.

A nil Go map or slice marshals to JSON `null`, not `{}` or `[]`. On the Rust
side `#[serde(default)]` covers an **absent** key; it does not cover a key
present with a null value. So a caller that leaves a collection unset sends the
one shape neither serde path accepts, and the whole request dies with
`INVALID_PARAMS`.

The trap is that the failing call is usually the *natural* one — a first period
with no prior counts, a period with no volume events, a plan with no history.

### Two fixes, and when each applies

**Engine-side null tolerance** is the default. The worker treats request params
as unvalidated input (design rationale 028), so it should not depend on one
client's marshalling. Use the `network_engine::serde_helpers::null_as_empty`
helper:

| The field is | Attribute | Absent | Null |
|---|---|---|---|
| Required | `#[serde(deserialize_with = "null_as_empty")]` | error | empty |
| Optional | `#[serde(default, deserialize_with = "null_as_empty")]` | empty | empty |

Do **not** reach for Go's `omitempty` on a required field. On its own it breaks
the call: when the collection is empty the key vanishes, the required attribute
has no `default` to fall back on, and the caller gets `INVALID_PARAMS`. The real
trap is what comes next — add `serde(default)` to make it work again and a
dropped field becomes indistinguishable from an empty one, which on a money path
pays zero instead of complaining. Keep required fields null-tolerant and nothing
more.

**Caller-side normalization** is the older approach, still used by
`RankDriver.EvaluatePeriod` for `evaluate_ranks`. It normalizes nil to empty at
all three levels before the call, and copies the distributors map first so it
never mutates the provider's stored input. On its own it only binds callers you
control, so on a field without the engine-side fix a non-Go client sending null
still fails. `evaluate_ranks` now has both, which makes the normalization belt
and braces there. Prefer the engine-side fix for anything new.

Go's `omitempty` is a complement to either, not a fix on its own — it keeps the
bad shape off the wire, but on a field without the engine-side fix the worker
still rejects that shape from anyone else.

### Current state

Across all seven commission handlers (the six siblings plus
`board_calculate_commissions`) and `evaluate_ranks`, every top-level named
request collection is now null-tolerant (HEU-626). What differs between them is
only whether *absent* is also allowed. Nested and query-op collections are a
separate matter; HEU-632 tracks the three that remain, listed below.

- `board_calculate_commissions` — fixed both ways (HEU-603). `cycle_events` is
  required and null-tolerant; `period_cycle_counts` is optional, null-tolerant,
  and carries `omitempty` on the Go side. `distributors` is required and
  null-tolerant. Both maps refuse two keys that name one UUID (MLM-1271,
  MLM-1365).
- `evaluate_ranks` — `structures`, `distributors`, `volume_sources`, and each
  distributor's `active_products` are required and null-tolerant. `RankDriver.EvaluatePeriod`
  still normalizes nil to empty before the call; that is now belt and braces
  rather than the thing keeping it working, and it only ever bound Go callers.
  A real `PeriodInputProvider` (HEU-505) may hand over nils without an
  `INVALID_PARAMS` error. `distributors` refuses two keys that name one UUID
  (MLM-1365).
- The six other commission handlers — `snapshots` and `volume` are required and
  null-tolerant. `carry_forward` is optional and no longer depends on Go's
  `omitempty` to stay correct. Binary pairing's `ownership` is an
  `Option<HashMap<..>>`. Absent and null are `None`, and a map is `Some`, even
  when empty. `snapshots`, `carry_forward` and `ownership` refuse two keys that
  name one UUID (MLM-1365).
- `history_window` and `history` are optional and null-tolerant, and keep
  `omitempty` + `serde(default)` so a no-gate plan omits them. Absent, null, and
  empty all mean "no history". `history` refuses two keys that name one UUID
  (MLM-1365).

One helper, `network_engine::serde_helpers::null_as_empty`, backs every top-level
request collection the next paragraph does not name.
HEU-626 moved it out of `config` and deleted a second, independently written
copy that had grown in `handlers/board_plan.rs`. Note it widens null to
`T::default()` for any `T: Default` — on a collection that reads as "empty", but
on a numeric field it would silently produce `0`.

Every pay or rank request map keyed by member or position, except `ownership`,
uses `null_as_empty_unique_uuid_keys`.
It reads null the same way and also refuses two keys that name one UUID,
repeated or spelled differently. A derived map would keep the last of them, so
key order could change a payout (MLM-1271, MLM-1365). Binary pairing's
`ownership` uses `optional_unique_uuid_keys`, which refuses the same second key
and reads null as `None`.

One narrowing rode along with HEU-626. The serde work only widens what the
worker accepts. `calculate_generation` is the exception: it now *rejects*
requests it used to answer with `Ok([])`.

- Volume naming a source with no entry in `snapshots` returns
  `SourceNotInSnapshot` (`CALCULATION_ERROR` on the wire). Before, a
  generation-only structure (`level_commissions_enabled: false`) paid nobody and
  reported success, because nothing on that path validated the sources —
  `walk_level_commissions` does it, and generation only reaches that walk when
  level commissions are on.
- When `boundary_rank` is missing from the plan's rank ladder, that arm returns
  early, above the per-source loop, so it used to skip validation entirely.
  Source validation is hoisted above the boundary logic, which closes it. All
  three checks now surface on this path, not just the snapshot one —
  `InvalidCvAmount` and `SourceNotInTree` existed before but sat below the
  early return.

Both were silent zeros on a money path, which is why they were worth closing
inside this ticket rather than after it. Callers that relied on the old lenient
answer will now see an error. Nothing calls `CalculateGeneration` outside tests
today, so the practical blast radius is zero — but HEU-556, HEU-46, and HEU-47
wire these methods up, and they should expect the strict behavior.

Since HEU-731 a source in the tree with no snapshot is refused earlier.
The error is `DistributorNotInSnapshot`.
The `SourceNotInSnapshot` described above reaches only a direct caller of the
per-source check.

`walk::validate_source` owns the check order, and a caller that hands it the
source it is validating gets that order for free. Two calculators reproduce the
order themselves instead. Binary never reaches it: it resolves an owner before
the snapshot lookup, so it validates its own way. Streamline does reach it, once
per surviving source per stream, but only after a filter has already dropped the
sources its own pre-loop exists to catch. HEU-611 added that pre-loop, described
below.

A second narrowing rode along with HEU-611. `calculate_streamline` now
rejects requests it used to answer with `Ok([])`, for the same reason generation
did.

- Volume naming a source held by no stream returns `SourceNotInTree`. Before, the
  per-stream filter dropped it before any walk ran and the call reported success
  with empty earnings.
- The snapshot half was narrower than it looked. At the time only unfrozen
  streams were walked. A source in one of them with no snapshot already errored.
  The filter keyed on tree membership, and the walk validated whatever survived
  it. What was new was `SourceNotInSnapshot` for a source no *unfrozen*
  stream held, which no walk ever reached.
- The checks run in a pre-loop over the whole `volume` slice, ahead of the stream
  walks, because streamline has no single tree to hand `validate_source` — it has
  one tree per stream. That is why the CV/tree/snapshot order is written out a
  second time rather than delegated.
- A source held only by a *frozen* stream is deliberately not an error. Since
  MLM-1264 a frozen stream is walked like any other. Its owner is withheld from
  earning. The other members above the source are paid. The skip list that
  used to report such a source left the wire with MLM-1264.

Same blast radius as the generation narrowing: nothing calls `CalculateStreamline`
outside tests today.

Since HEU-731 a stream member with no snapshot is refused earlier, frozen
streams included. The error is `DistributorNotInSnapshot`.
So the pre-loop's `SourceNotInSnapshot` reaches no caller of
`calculate_streamline`.

Still null-intolerant, tracked by HEU-632. These are nested or query-op
collections the ticket deliberately stopped short of:

- `history`'s inner per-period map. `{"<uuid>": null}` has no defined meaning —
  absent-key and `Some(None)` are the two documented states, and a null inner
  map is neither. `evaluation_inputs_still_rejects_null_inner_history` pins the
  current behavior.
- `cycle_events[].new_boards`.

### Testing it

Pin the wire shape with assertions on the raw bytes. Unmarshaling into the Go
struct collapses `null`, `[]`, and omitted into the same empty value, so a
round-trip test proves nothing. Assert the literal bytes — `"active_products":[]`
present and `:null` absent (`rank_driver_test.go`), or `assert.JSONEq` on the
whole param set (`TestEngineClient_CalculateBoardCommissions_NilCollections`).

Cover both halves on the Rust side too: one test that null is accepted, one that
absent still fails. See `board_calculate_accepts_null_collections` and
`board_calculate_still_requires_cycle_events`.

## Load Preflight: What It Checks, and Why

Every load runs `preflight` over the store's active rows before it restores a snapshot or creates the structure. See "Building A Tree From Its Stream" for the build itself. The invariants below are not obvious from the code and matter to anyone touching preflight, the projection, or the worker's tree handlers.

### A root's stored sponsor is dropped on reload

A `place_root` step takes no sponsor, and the engine root carries `sponsor: None`. So whatever `sponsor_id` a depth-0 row holds is projection metadata, not a replay input, and reload discards it. Round-tripping a tree therefore does not preserve the root's stored sponsor.

Preflight deliberately exempts that field from every check a non-root gets: no nil check, no self-reference check, no existence check. Validating it would reject rows the engine can restore perfectly well, and counting it as a sponsor link makes the root wait on a member it sponsors, which rejects the whole tree as a cycle.

Root parent and position are the opposite. `place_root` has no parent or position field. A depth-0 row carrying either describes a topology the engine cannot reproduce. Preflight rejects it.

### Preflight refuses a sponsor cycle

A load replays in stream order. The rows' own order does not matter to it. A `place` step resolves the sponsor when it adds a node, so the stream already has each sponsor ahead of the members they recruited.

Preflight refuses two kinds of loop.

- A loop made only of sponsor links. `orderBySponsor` finds it. The engine refuses to make one, and refuses a snapshot that holds one.
- A loop made only of parent links. `validateNodes` refuses it. Every non-root row's depth must be one more than its parent's.

A loop through both kinds is legal (MLM-1277). A `promote_earliest` removal can move a member above their own sponsor. With 6 above 4, 4 above 5, and 6 sponsored by 5, the links run 6, 5, 4, 6. Preflight once looked for an order that put each member after both their parent and their sponsor. No such order exists for that tree, so it could never be loaded or changed again.

The engine refuses a placement whose sponsor is missing with `CHANGE_STEP_REFUSED`. The message names the rule `SPONSOR_NOT_FOUND`. A missing parent names `USER_NOT_FOUND`. The engine checks the parent first. So a placement missing both names the parent. `TreeWriter.Place` checks the sponsor before it asks the engine. It refuses a new member whose sponsor is not in the tree with the policy code `SPONSOR_NOT_IN_TREE` (MLM-1312). Before HEU-940, unilevel and binary reported a missing sponsor as `USER_NOT_FOUND`, so older logs show that code for this fault.

`preflight` keeps only `orderBySponsor`'s error.

### Matrix and binary require a position on every non-root row

Reload replays each matrix and binary placement as a `place` step that carries the event's `position`. Preflight rejects a nil position on either type rather than defaulting to 0. A silent 0 places the node in the wrong slot, and the divergence is invisible afterwards.

Unilevel carries no position. It appends to the parent's child list. Preflight rejects a unilevel non-root row that has a position, the same way it rejects a root that has one (HEU-563). A unilevel `place` step with a numeric position is refused with `CHANGE_STEP_REFUSED`, and the message names the rule `POSITION_NOT_ALLOWED`. A `check_change` of it is refused the same way. A `null` position on a unilevel step, and any position on a `place_root` step, are accepted and dropped today (MLM-1281).

### Why preflight validates everything before mutating anything

A load that fails partway leaves a partly built tree in the worker. The engine may refuse a call after the create stage while the worker stays usable. A caller may then drop the tree with `drop_structure`. The engine refuses the same input the same way. A reload succeeds only once the cause has changed. UC-NET-032 covers this. Preflight is meant to catch engine refusals before the create. This path should be rare. After a timeout, a cancellation or a crash, the client is closed or the worker is gone. Starting over then means a new worker. Each CLI command starts its own worker. A failed load ends with it. Either way, a partial load costs a full rebuild. So preflight proves a load is sound before the first engine call.

A load checks its input in two phases. `validateTreeConfig` checks the shape before the active rows are read. `preflight` then checks the rows, and passes an empty set. A tree with zero rows still reports configuration errors, because the shape check comes first.

### Matrix events carry authoritative placement (HEU-553)

`node_placed` events are the single statement of placement. The payload requires `tree_type`. Matrix and binary events require an explicit `position`. Unilevel events must omit it. The consumer rejects an event that fails a payload check before either projection, so those rejections land nowhere. The rejected payload classes: wrong stream, unknown type, missing position, negative position, matrix position above the u8 ceiling (255), binary position outside 0..1, unilevel position present. All but the first are `node_placed`'s own. The stream check is shared: `root_added` and `nodes_changed` reject a mismatched stream too, through the same helper. Placements project through `apply_change`, so the engine applies exactly the stored parent and position. The engine refuses a double-claimed slot before the store is written. A partial unique index (migration 000004) refuses the insert behind it.

These limits remain:

- The gate rejects matrix positions above the u8 ceiling (255), which no width can accept. The real bound is the tree's width, which the placement payload does not carry. Under `TreeWriter`, `check_change` refuses such a position before the append. An event appended without the writer is refused by the engine and leaves no row. HEU-554 decides the direction for this gap. The fix ships under it.
- Redelivery is bounded (HEU-576). The scope is the event in flight. `TreeWriter` provides it by calling `HandleEvent` synchronously, in process, under the tree's lock. The writer skips the stream's last event when the load already replayed it. When the engine refuses a redelivered removal, the delivery fails. The store is untouched. When a removal's store write did not land, the next write or `tree load` redelivers it to an engine rebuilt from the stream. One arriving after a later placement landed in full is below the tree's projected version. The consumer refuses it before the engine call. The store also refuses it (HEU-857). `TreeWriter` does not reach that case. Catch-up redelivers only the stream's last event. A removal followed by a later placement is no longer the last event.

Matrix reload is no longer blocked by the placement divergence HEU-553 fixed.

### The event id is the redelivery discriminator

`tree_nodes.id` is the event ID. The insert names the primary key as its `ON CONFLICT` arbiter and does nothing on a match. An already-stored event is then reported as a skipped row rather than raising. The engine call comes before the insert, so a skip follows a successful apply. The handler reads the row back. It succeeds only when the row is this event's own and still active. It refuses every other state. A conflict against a different event's row is a separate signal and raises. Which constraint gets named when several are violated at once is not settled. The two stores are not pinned to agree on it (HEU-794).

### A tombstone carries the event that removed it

`tree_nodes.id` holds the placing event's ID. A removal cannot use it as a discriminator. Comparing a removal event's ID against it is false on every path, including a removal that genuinely never landed.

Migration 000007 adds `removed_by_event_id`. `ProjectChange` writes it in the tombstone's own statement. The stamp lands with the tombstone or not at all. The column is null while the row is active. A rejection's soft delete leaves it null. That soft delete undoes an insert. It is not a removal (HEU-850).

`GetNodeIncludingRemoved` reads a user's row in one tree, tombstoned or not. An active row wins over any tombstone. Among tombstones the newest wins. On equal removal times, it returns the highest id (HEU-803). The id order is defined for canonical hyphenated UUIDs. A redelivered removal arriving after the user was placed again is below the tree's projected version. On a tree with a projection row, the consumer refuses it before the engine call, so no second stamp lands. `ProjectChange` refuses it too (HEU-857). A tree created before migration 000009 has no projection row, so neither check refuses the removal there. The consumer applies a removal in the engine before the store write. When the engine refuses it, no stamp lands.

The stamp says which event removed a row. It does not order several removals of the same user. HEU-789 asks that question.

## Tree Writes Go Through `TreeWriter`

`TreeWriter` appends every tree event (HEU-301). `mlmforge tree add-root`, `tree place`, `tree place-from-tank`, `tree drop-from-tank`, `tree remove`, `tree move` and `tree reject-event` drive it, and `tree load` drives its `Load`. Code that appends to a tree stream without it breaks each guarantee below.

### One writer per tree at a time

Each write holds a per-tree Postgres advisory lock from before the load until projection returns. The event store's version check serialises appends. It does not serialise decisions. Two runs can each load a tree. Each can decide correctly against what it saw. Together they can still write a state neither would have allowed. The lock closes that gap.

- The lock uses the two-key form. The first key is a fixed namespace for tree writes. The second is FNV-1a over the tree ID's 16 bytes. Changing that function lets two binaries take different keys for one tree.
- Every tree ID is canonicalised before it names a stream or a lock. Two spellings of one ID would otherwise name two streams and two locks.
- The lock sits on a connection of its own, outside the stores' pool. On a one-connection pool, a lock holding the pool's only connection would deadlock the stores.
- The lock is session-scoped. A writer that crashes drops its connection. The lock goes with it.
- The lock connection turns off `idle_session_timeout`. This stops the server from ending an idle lock session and dropping its lock (MLM-1320). The tree lock therefore needs Postgres 14 or later. An older server refuses the connection. A pooler must pass the setting through to the server as a startup parameter.
- The lock needs a direct Postgres session. Behind a pooler in transaction mode, the lock and the unlock can run on different server sessions. Then the lock excludes nothing.
- The writer does not re-check the lock while it holds it. If the server ends the lock's session mid-write, another writer can take the lock. The first writer learns of it only at unlock, as `ReleaseErr`.
- A test that simulates a lost lock ends the lock's backend with `pg_terminate_backend(pid, timeout)`. The one-argument form returns once the signal is sent, not once the backend has exited. The waiting form returns false if the backend outlives the timeout.
- In the two HEU-784 removal tests, a store write left a sponsor naming a removed user. The next write then refused to load the tree. It appended nothing. That holds while every write command reads the tree's rows fresh and preflights them, as the CLI does today.
- The wait is bounded, 30 seconds by default. The timeout names the tree and the wait. It does not say another process holds the lock, because the writer cannot see that.
- The timeout is a `TreeLockWaitError` wrapping the locker's own error. That error is often `context.DeadlineExceeded`. Match `TreeLockWaitError` with `errors.As` before testing for a context error. Otherwise a lock timeout reads as the caller's own deadline.
- The lock is cheap because a CLI invocation lasts seconds. A long-lived service that holds a connection for every tree operation re-examines it rather than inheriting it.

### The engine is scratch

Each run of a write command or `tree load` starts a worker. It rebuilds the tree in the worker from the tree's event stream, under the lock, starting from a stored snapshot when one is usable. `tree reject-event` does not rebuild the tree when the stream already ends with a rejection. Every run discards the worker on exit. The engine gives the removal planner a view of the tree. It checks the change set, then applies it. What HEU-789 and HEU-813 record as unreachable under the writer holds only while the engine is scratch. So does HEU-777's repair, which redelivers a removal to an engine rebuilt from the stream. A service that keeps an engine in memory reopens HEU-789, HEU-813 and that repair.

### One engine per write in a writer integration test

A `TreeWriter` write builds the tree in its engine before it catches up. With no usable snapshot, it creates the tree from the stream. When that engine already holds the tree, the create fails with `TREE_EXISTS`. A writer integration test therefore gives each write its own engine from `it.engine(t)`. The last write's engine applies the newest event live, not by replay. A restart check therefore loads the tree into a fresh engine after the last write and compares the two.

### The projected version

The store records one version per tree, the stream version its rows reflect, in `tree_projections` (migration 000009). `ProjectInsert`, `ProjectChange` and `ProjectRejection` check it in the same transaction as their row writes. An event below it is refused with `ProjectionRefusedError` and writes nothing. An event at it runs the existing redelivery logic, which writes nothing for an event the store already holds. A move stamps no tombstone. The store treats a move as held when every relocated user's active row already sits at its target parent, slot and depth. It then writes no node or tank rows. Otherwise it projects the move. Both stores apply the same rule. A removal at the projected version can find that its tombstone matches no active row. It then writes nothing if the rows its event stamped in the tree are exactly its removed users (HEU-935). The users its event entered in the holding tank must also be exactly the users it sends there. Any other set of stamped rows, or none, is an error. So is any other set of tank entries. Both stores return that error as `RemovalMismatchError`. They return the same type when the tombstone matched some of the removed users but not all (HEU-1049). `TreeStore` declares no write that skips the check (HEU-864). Trees created before migration 000009 have no projection row, and the writer refuses them once their stream passes version 1. `ProjectChange` and `ProjectRejection` read the tombstone time with `clock_timestamp()` after taking the projection lock. A write that waited on the lock is not stamped with its transaction's start time (HEU-866).

### Who asked, and why

Every request that appends carries an `Actor`: type, ID, verified, permission and request ID. The caller sets all five. The writer stores them in the event's `Metadata`, with the reason when one is given (MLM-1311).

**Do not read event metadata in replay or projection.**

A tree must rebuild the same with its metadata and without it. An event appended before MLM-1311 has none. `TestReplayStream_TheTreeDoesNotDependOnTheMetadata` and `TestTreeWriter_ATreeLoadsTheSameWithItsMetadataAndWithout` check a replay and a load.

- The writer refuses an actor whose type or permission is absent, blank or padded with whitespace. The ID and the request ID must each be a UUID other than the nil one. It checks before it reads any store.
- `AddRoot`, `Place`, `PlaceFromTank`, `DropFromTank`, `Remove`, `Move` and `HoldingTank` refuse the nil UUID as a tree ID, with `invalid_request`. `HoldingTank` also refuses it as a sponsor ID. `Load`, `RecordedShape` and `Reject` accept that tree ID. A saved tree that has it still loads, and `Reject` can repair it. `Reject` cannot create a tree, because it refuses a stream with no events (MLM-1323).
- The writer does not check that the permission matches the change, or that the ID belongs to an admin. The CLI records every actor as unverified.
- A removal, a move, a drop from the holding tank and a rejection need a reason. A root and a placement need one when the request names an enrollment time.
- A reason must be valid UTF-8 with no NUL byte. A rejection's reason passes the same check.
- The writer removes the whitespace around a reason and stores the rest unchanged. It records no reason when an optional one is blank. The CLI refuses a `--reason` that is given and blank, on every tree write command.
- A rejection keeps its reason in its payload, not in the metadata.
- The writer reads its own clock for the time of a removal, a move or a drop. It reads it under the lock, after catch-up. No request can name that time.
- With no `--enrolled-at`, `add-root` and `place` read the time before they wait for the tree lock. Two placements close together can record times out of stream order. A typed `--enrolled-at` can do the same.
- A placement from the holding tank keeps the `enrolled_at` that its tank entry holds.
- Two rules depend on enrollment times, in whole seconds.
  - A matrix `promote_earliest` removal promotes the child with the earliest `enrolled_at`. A tie keeps the lowest slot.
  - Pass-up commissions rank a sponsor's recruits by `enrolled_at`. A tie ranks by user ID.

### Before the append

- Version 1 of a tree's stream records the tree type. For a matrix it also records the width and spillover. Every later write reads the shape from there. A version 1 that is not a complete `root_added` refuses the write.
- `HandleEvent` takes the shape that version 1 records. The consumer refuses a placement or `nodes_changed` whose `tree_type` disagrees with it. That refusal is unprojectable and comes before any store or engine call. `reject-event` can then clear it. A `nodes_changed` with no `tree_type` is refused too. An event the store applied before HEU-942 is different. A mismatched placement whose row passes the load's preflight stays stuck, because only replay refuses it.
- The consumer refuses a `root_added`, a `node_placed` or a `nodes_changed` step whose `user_id`, `parent_id` or `sponsor_id` is not a canonical UUID (HEU-933). Canonical means the value equals `uuid.Parse(value).String()`. That value is lowercase and hyphenated, with no `urn:uuid:` prefix and no braces. It also refuses the nil UUID in those fields, except as a root's `sponsor_id`. The refusal is unprojectable and comes before any store or engine call. `reject-event` can then clear it. Replay runs the same ID checks. An event the store applied before HEU-933 with a non-canonical ID now fails replay. Replay's refusal is not evidence. `reject-event` cannot clear such an event when replay is the only check that refuses it. A stored row whose user or sponsor ID is the nil UUID is still cleared, because the load preflight refuses it before replay. A tree whose usable snapshot already covers such an event still loads, because replay starts after the snapshot. Found by reading the code on 2026-10-20. No test pinned it then.
- `TreeWriter` does not take the label from its caller. It copies it from version 1. So a mismatched label can only come from an event appended without the writer.
- `add-root` on a stream that already has a version 1 is refused when its type, matrix width or spillover differs from what version 1 records. A matrix flag on a non-matrix tree is refused. Matrix flags left off the request match. On an empty stream the check runs again under the lock. A root that landed between the first check and the lock is what the second check compares against.
- A matrix `Place` with no parent and no position takes its slot from the tree's policy (MLM-1253). The writer plans it after catch-up, from `get_subtree` of the sponsor. It appends a `node_placed` that names the chosen parent and position, so replay needs no policy. A matrix request with only one of parent and position is refused with `POSITION_REQUIRED`. A unilevel or binary request with no parent is refused the same way. So is a binary request with no position. v1 chooses no placement for those types.
- Removing a tree's root is refused with `CANNOT_REMOVE_ROOT`. Nothing is appended. The root is always the company (Michael, 2026-12-08, MLM-1259). That replaces his 2026-09-23 ruling, which let a unilevel or binary root be removed and replaced. A stream whose root removal was projected under the old ruling now fails replay. `reject-event` cannot clear it. Wipe that database. No live installation existed when the rule changed.
- The writer reads the tree's projected version and its active rows in one consistent read. It builds the tree from the stream through that version, then reads the stream's last version. It goes ahead only when the last version is the projected version or one past it. A tree with no projection row whose stream ends past version 1 is refused with `ProjectionMissingError`, unless the stream ends with a pending rejection. Any other mismatch is refused with `StreamMovedError`. Neither appends anything.
- The stream's last event is redelivered through `HandleEvent` when it is one past the projected version. Under the lock it is the only event that can be unprojected. The one exception is the event a pending rejection names. Catch-up accepts `tree.root_added`, `tree.node_placed`, `tree.nodes_changed`, `tree.tank_entry_dropped` and `tree.event_rejected` as the stream's last event. It never redelivers a rejection. A rejection the store has applied sits at the projected version. Catch-up checks its target. A write or `tree load` on a stream ending in a rejection the store is one or two versions behind is refused with `RejectionPendingError`, which names `tree reject-event`. A wider gap is refused with `StreamMovedError`, or `ProjectionMissingError` when the tree has no projection row (HEU-850). A last event of any other type refuses the write before `HandleEvent` is called. `HandleEvent` returns an error for a type it does not know, and projects nothing.
- `check_change` asks the engine whether the change set would apply. The worker runs the same steps and final-state checks as `apply_change`, then undoes them. The writer does not predict whether the engine will accept the change set. Go's policy and payload checks still refuse some of the same shapes before the engine sees them.

### Refusals that are stored

Three refusals are stored as a `placement.refused` event (MLM-1312). Every other refusal stores nothing.

| Code | Raised by |
|---|---|
| `SPONSOR_NOT_IN_TREE` | `Place`, for a new member whose sponsor is not in the tree |
| `NO_SURVIVING_SPONSOR` | `PlaceFromTank`, when the climb runs out of recorded sponsors |
| `REMOVAL_DOWNLINE_DOES_NOT_FIT` | `Remove`, for an attach removal whose children do not fit |

**Do not store a refusal on the tree's own stream.**

The tree's stream version is matched against its projection. Replay reads every event on that stream. The refusal goes on `refusal-{tree ID}`. That stream's category is `refusal`.

**Store a refusal before the tree lock is released.**

Otherwise another write can place the person first. The refusal would then land after the placement. `TestTreeWriter_ARefusalIsSavedWhileTheTreeLockIsHeld` checks it.

- `Place` refuses a person in the tank first. Next it looks for the person in the tree. A person already there skips the sponsor check and goes to the engine. The engine refuses them. They therefore never get a stored refusal. For anyone else, it checks the sponsor before it asks the engine.
- `Place` counts a sponsor who is in the holding tank as not in the tree. It refuses with `SPONSOR_NOT_IN_TREE`. That refusal is stored. Unless the request sets `SkipWaitingSponsor`, `PlaceFromTank` refuses with `SPONSOR_IN_HOLDING_TANK` when it reaches a waiting sponsor before one who is in the tree. That refusal is not stored.
- The event's ID is the request ID. A second refusal of the same request stores nothing. The first one stands, even when the second has another reason.
- On any append error, the writer looks for the ID on the tree's refusal stream. Found means stored. Not found, or a failed read, returns `RefusalNotRecordedError`. It wraps the refusal. So `errors.As` to `*PolicyRefusal` still works.
- `Remove` and `PlaceFromTank` read the person's sponsor and enrollment time before the save. If that read fails, no append is tried. The write returns `RefusalNotRecordedError` with no `EventID`.
- `WriteResult.Refusal` names the stored event. That can be an event an earlier try of the same request stored. It is nil when no stored refusal was confirmed. After a `RefusalNotRecordedError`, the refusal may still be stored.
- The save runs on a context detached from the caller's, for at most 5 seconds. A read after a failed save gets another 5. The tree stays locked for both.
- A process that dies between the refusal and the save loses the refusal. The tree is unchanged.

#### Known limit: a long refusal stream

The read after a failed save loads every event on the tree's refusal stream, while the tree lock is held. A second refusal of one request takes the same path. If the stream is long enough, the read reaches its 5 second limit. The caller then gets `RefusalNotRecordedError`. That error says it is unknown whether the refusal was recorded. The commands exit 4. The refusal may be stored.

Nobody has measured how many refusals that takes. The fix would be to look the event up by ID with `EventStore.ReadEvent`. The writer does not do that yet.

### Notices for other contexts

`NoticeReader` turns one saved event into notices for another context (MLM-1314). ADR-028 says which context owns which part.

| Event | Notice |
|---|---|
| `tree.nodes_changed` that sent people to the holding tank | `NoticeTanked`, one for each person |
| `tree.node_placed`, `tree.root_added` | `NoticePlaced` |
| `tree.tank_entry_dropped` | `NoticeDropped` |
| `tree.event_rejected` | `NoticeUndone` |
| `placement.refused` with `SPONSOR_NOT_IN_TREE` or `NO_SURVIVING_SPONSOR` | `NoticeRefused` |
| Any other `tree.nodes_changed` or `placement.refused`, and `tree.node_removed` | None |
| Any streamline or board plan event | None |
| A type the reader does not know | None. The reader returns an error |

Two checks come first for an event on a tree stream:

- If the stored tree has not reached the event, the reader returns an error that wraps `platform.ErrNotReady`.
- If the next event on the stream rejects it, the reader gives no notice, whatever its type.

**Do not return an empty list for a type the reader does not know.**

That would count the event as handled. Nothing would deliver it again. With an error, the event parks as `failed`. Later events for its tree wait behind it. Each run of `events deliver` tries it again. It goes through once the reader knows the type.

A new `EventType` constant needs a case in the reader. `TestNoticeReader_KnowsEveryEventTypeOfThePackage` fails without one.

### Refusal codes

`AddRoot`, `Place`, `PlaceFromTank`, `DropFromTank`, `Remove` and `Move` can refuse a request because of what it asks. The error then holds a `*RefusedError` (MLM-1317). Match it with `errors.As`. `Code` names the reason. The text and the wrapped error are the same as without the code. An error with no code from these methods is not a mistake in the request, with one exception. The event store refuses metadata over 32 MiB, such as a very long reason, and that error has no code. An error with no code can be a fault, a lock wait, an append conflict or a writer used twice. `HoldingTank` and `Reject` give a code only for a malformed request or a tree with no events.

**Do not set a code while a tree loads or catches up.**

A failed load can carry the same engine code as a refusal. A code there would blame the caller for a broken tree. `TestTreeWriter_AFailedLoadOrCatchUpCarriesNoCode` checks each method that loads a tree.

- `codePolicyRefusal` gives a policy refusal its code. `write` calls it on an error from the plan or the check.
- A refused step gets a code only when the request gave the refused value. Each write that calls `checkChange` passes it the rules that get a code. The table below lists them.
- `POSITION_REQUIRED` has no entry in `policyRefusalCodes`. A policy returns it when the tree view has no slot width. In that case the request named no slot. `checkPlaceRequest` codes a request that lacks a parent or a position.
- `stepRule` reads the rule out of a `CHANGE_STEP_REFUSED` message. `contracts/ndjson-engine-protocol.md` in the hub repository promises that format. A message that does not parse gets no code. Neither does a rule with no entry in `stepRuleCodes`.
- `engine/testdata/contracts/lists/change_step_rules.json` lists every rule a step can break. A Rust test compares it with the engine's rules. A Go test compares it with `stepRuleCodes`. The Rust test lists by hand which `TreeError` values a step can raise.
- The writer codes its own refusals with `refusedAs`, where it refuses. A new refusal that the request causes needs one.
- A plain `USER_NOT_FOUND` answer gets a code in two places. One is where the writer reads the person to remove or move. The other is where it reads the sponsor of a `Place` with no parent.
- The replay and the consumer share some ID and shape checks with the writer. Those checks return no code. The writer adds one where it calls them on a request.
- A spillover sponsor the engine lacks gets a code only when the store lacks them too. If the store holds them, the two disagree. That is a fault.
- No other refusal code depends on comparing the store with the engine. The load before a write compares who is in the tree, their depth and their enrollment second. A mismatch after a full replay fails the write with no code. A mismatch after a snapshot load makes the writer replay the whole stream first. The load does not compare parents, positions or sponsors. If the two disagree on one of those, a code can blame the caller for a fault. For example, `Place` gives `position_taken` when the engine holds someone in the slot, even if the store shows it empty.
- `RefusalNotRecordedError` wraps the refusal. So `errors.As` finds the refusal's code through it.
- A stored `placement.refused` event holds the policy code, not the `RefusalCode`. A `RefusalCode` does not mean the refusal was stored. `WriteResult.Refusal` does.

These step rules get a code.

| Write | Rules |
|---|---|
| `AddRoot`, `Move` | Every rule |
| `Place` with a parent | Every rule except `SPONSOR_NOT_FOUND` |
| `Place` with no parent | `USER_ALREADY_EXISTS` |
| `PlaceFromTank` with a parent | `USER_NOT_FOUND`, `POSITION_OCCUPIED`, `INVALID_POSITION`, `POSITION_REQUIRED`, `POSITION_NOT_ALLOWED` |
| `PlaceFromTank` with no parent, `Remove` | None. The writer or the policy chose the values |

To add a step rule:

1. Add it to `change_step_rules.json` and to `stepRuleCodes`. Tests fail until both have it. One case fails no test: an existing `TreeError` that a step starts to return.
2. Check the rules each write in the table passes. No test fails when one is wrong for the new rule.

To add a policy code, add it to `policyRefusalCodes`, or to the table below. No test fails when it is in neither.

These carry no code.

| Error | Why |
|---|---|
| `SPONSORLESS_WITH_RECRUITS` | A broken invariant (MLM-1297) |
| A refused step or slot that the policy or the store chose | The request did not give the refused value. The caller cannot fix it |
| `CHANGE_FINAL_STATE_REFUSED`, `SPONSORLESS_NON_ROOT` | They are about the tree the plan's steps leave, not about one value in the request |
| `TREE_UNUSABLE`, `TREE_EXISTS` | A fault in the engine or in the caller's use of it |
| A refused `Load` | An operator runs it and reads the text. Some refusals are a `TreeLoadRejectedError` |
| A refused `RecordedShape` | It reads a tree for a matrix commission. It changes nothing |
| `Reject`, apart from a bad request or a tree with no events | An operator runs it and reads the text |

### Three outcomes for an append

`Append` can commit and still return an error. Four kinds of append error mean the store refused the event. They are a concurrency conflict, a taken claim, a duplicate event ID and a validation refusal. On any other append error, the writer reads the version it tried. The read runs on a context detached from the caller's. What it finds decides the outcome:

- Its own event: appended. With a `repeat`, another try of the same request may have saved that event instead. The write cannot tell. It reports the event as its own save. It also checks that the event holds the same request. An event that another request saved is refused with `request_id_reused`. If the two cannot be compared, the outcome is unknown.
- Another event: not appended at that version. A write with a `repeat` then looks for its event by ID. Another try may have saved it at a later version. So its error does not say that the write's own event was not appended.
- No event: treated as not appended. The error states only what the read found. A caller cancelled during COMMIT can see the commit fail while the server finishes it. The read may run before the commit is visible. Such an event shows up as the stream's last event. The next write or `tree load` redelivers it. When that event is a rejection, the write or load is refused instead, with `RejectionPendingError`.
- The read fails: unknown. The CLI exits 1.

A write with a `repeat` also looks for its event by ID after a concurrency conflict or a duplicate event ID. "Saving a streamline" says how it answers.

A confirmed append is a success even when projection fails. The exception is a write with a `repeat` whose event was rejected, or could not be checked for a rejection. "Saving a streamline" has that. A projection error does not show the store is behind. So the writer reads the tree's projected version on a detached context and reports it as `Observed`. The CLI exits by what it saw:

- At or past the appended version, it exits 0 and states the version. The exception is a removal whose projection returned `RemovalMismatchError`. It exits 3 and states how many of the event's users the tombstone matched (HEU-1049).
- Exactly one below, it exits 3, states what it saw, and says the next write or `tree load` redelivers the event. An appended version 1 with no projection row is one below.
- Further below, with no row and an appended version past 1, or when the read fails, it exits 3 and states what it saw.
- A projection the store refused as below its version observes a later version. It exits 0. Its warning names no redelivery.

What `WriteResult` carries:

- `Stream`, set on every path that reaches the lock.
- `EventID` and `Version`, set once the append is confirmed, or when the write answers with an earlier try's event. A write that returns an error sets neither.
- `AlreadySaved`, set when an earlier try of the same request saved the change. This write appended nothing. `EventID` and `Version` are the earlier event's. Only a write with a `repeat` sets it.
- `Placed`, the parent and slot an appended `node_placed` records, set once the append is confirmed. It is nil for every other event. The slot is nil in a unilevel tree. `tree place` and `tree place-from-tank` print it (MLM-1283).
- `CaughtUp`, the redelivered last event. It can be set when the write returns an error. After `request_rejected`, it can name the rejected event itself. The tables may then still hold that change. MLM-1377 covers this.
- `ProjectionErr`, why the tables may not be level with `EventID`. It is a projection failure after the append was confirmed. With `AlreadySaved`, it says that the tables could not be brought level, or were not seen level.
- `Observed`, the projected version that was read, or the read's error. It is set with `ProjectionErr`.
- `Refusal`, the stream and event ID of a refusal confirmed as stored.
- `Warnings`, what the write observed and carried on past, in order: load fallbacks and snapshot outcomes.
- `ReleaseErr`, set on every path after the lock is taken, including when the write returns an error.

### The core that writers share

`TreeWriter`, `StreamlineWriter` and `BoardWriter` embed `writerCore`, which holds the parts of a write that any event-sourced structure needs. A `structureKind` supplies the rest. `treeKind` is the tree's. `streamlineKind` is the streamline's. `boardKind` is the board plan's.

| The core does | The kind supplies |
|---|---|
| Takes the lock and reports its release error | The noun its messages use. That noun also starts the stream name |
| Builds the structure from a snapshot or the stream, and compares it with the rows | The rows, the check on them, the create call, and both comparisons |
| Replays the stream and skips rejected events. Reports the progress of a long replay | The event types it knows, and each one's engine call |
| Redelivers a saved event, appends, and projects | The projection of one event |
| Claims the structure's ID with its first event | Nothing |
| Answers a request that was saved before, for a write with a `repeat` | How two requests differ |
| Takes a snapshot every 1,000 events | The type a snapshot records |
| Stores a refusal | `refusalToStore` and the refusal's stream. `refusalToStore` reads the code and message out of the error. A write whose refusals are stored brings its own refusal event, through `refusalSource` |
| Rejects a stuck event | The types that can be rejected, and which errors show an event cannot apply |

To add a kind:

1. Write its events, its tables and its store. The store returns the projected version and the active rows from one consistent read.
2. Write its `kindFacts`, its `structureKind` and its `replayKind`. Its `replay` passes `report` on to `replayEvents`. Test that a slow replay of the kind reports its progress.
3. Decide what a snapshot with no active rows means. A tree refuses one in `compareRestored`, because a snapshot holds a root. A streamline accepts one, because everyone can leave it. A board plan accepts one too. It then has one or more empty boards.
4. Let both snapshot stores take its type. The Postgres table has a check on `tree_type`. The memory store reads `snapshotTypes`. The shared snapshot suite stores one snapshot of each type. Add the new type there too.
5. Write its public writer. It parses requests, chooses the shape and calls `write`, `load` and `reject`. A write whose refusals are stored also passes a `refusalSource`. A write that saves one change per request ID passes a `repeat`, from `newRepeatCheck`.
6. Make its `project` refuse a rejection of a type that cannot be rejected. Replay refuses one. When `reject` resumes a rejection already in the stream, only `project` checks the type.
7. Refuse an ID that another kind already uses. Each kind's create checks the other kinds' streams under the lock, with `refuseIDInUse`. Add the new kind's stream to that check in `TreeWriter.AddRoot`, `StreamlineWriter.Create` and `BoardWriter.Create`. A snapshot and a lock are found by ID alone. Two kinds with one ID would share them. The core also claims the ID with the structure's first event. The event store refuses an ID that another stream has claimed. That covers a writer that lost its lock after the check. A new kind gets it with no code. Add its stream prefix to the two queries under MLM-1346 in ADR-021. Migration 000022 claims only trees, streamlines and board plans. If it is ever rolled back and applied again, run the second query to find the new kind's missing claims.
8. Decide what notices its events give. `NoticeReader` returns an error for a type it does not know.
9. Let a plan structure link to it. Teach `StructureLinker.savedKind` to read its stream. Give it a `SavedKind`. Add that to `known`. Add it to `servingKinds`. Widen the `saved_kind` checks on `structure_links` and `commission_run_structures`. Name the new kind in the help of `mlmforge links`.

- A write's `plan` can find that nothing has to change. It then returns `errNothingToChange`. The core appends nothing and sets `Unchanged` on the result.
- The core refuses a write that has neither a `plan` nor a check from `build`. A write that needs no check returns one that always passes.
- The lockers and the memory snapshot store say "structure" in their errors, whatever the kind.

Some shared errors keep tree names, such as `TreeLockWaitError` and its `TreeID` field. Each of those has a private noun. `TestWriterCore_NamesNoTreeInItsStrings` fails when the core builds one without it.

### Loading through the writer

`tree load` calls `TreeWriter.Load`. It takes the tree's lock and runs the same fence as a write. When the stream's last version is the projected version plus one, it redelivers that event through `HandleEvent`. When the stream ends with a rejection one or two past the store, it refuses with `RejectionPendingError` instead (HEU-850). When they are equal it redelivers nothing, so a load with nothing behind prints what it printed before HEU-777. After a redelivery it reads the projected version again and reports it when the redelivery did not advance it. The node count is the active row count from the load's read when nothing was redelivered, and a fresh read when something was. `LoadResult` carries `Warnings` the same way `WriteResult` does.

- Load's `--tree-type` and matrix flags must match version 1, with `add-root`'s rule. Matrix flags left off match.
- A fence refusal exits 1 and changes no store rows or projected version. The scratch engine may already be loaded, and is discarded.
- A failed read of version 1, or of the projected version and rows, comes before any engine call, so it is a `TreeLoadRejectedError` of kind `store_read_failed` and follows the retry rule. Anything after the engine load is not retried.
- A version 1 that is not a valid `root_added` also stops the load before any engine call. It is a `TreeLoadRejectedError` of kind `stored_root_invalid`. It is not retried. Its message names the stream and version 1. The operator can use that to find the stored event (MLM-1218).
- A tree created before migration 000009 has no projection row, and load refuses it once its stream passes version 1.

### Building A Tree From Its Stream

Every load builds the tree in the engine from the tree's events, not from `tree_nodes`.

- The projected version and the active rows come from one consistent read, `TreeStore.ProjectedRows`. A writer that lost its lock can still project late (HEU-857). Two separate reads could pair an old version with newer rows.
- The store preflight still runs over the rows first, and still blocks the load with `TreeLoadRejectedError`. It is the only check on the rows themselves.
- With a usable snapshot, the load restores it and replays the events after it through the projected version. Otherwise it replays the whole stream. Replay stops at the projected version. `catchUp` keeps the stream's last event.
- Replay skips an event when the next event is a rejection naming it. Only a rejection at or below the projected version counts. One at the projected version plus one is a pending rejection, as before.
- Replay never calls `HandleEvent` and never writes the store. HEU-789 stays parked while only `tree_writer.go` calls `HandleEvent`. `TestHandleEventGuardHoldsOnTheModule` fails when a non-test file other than `tree_writer.go` refers to `HandleEvent` (HEU-1108).
- A replay that runs for ten seconds or more reports its progress (MLM-1234). This holds for trees, streamlines and board plans. There is at least ten seconds between two reports. `OnReplayProgress` sets the function that gets them. A writer with none set reports nothing. The tree and streamline commands print each report on stderr. A report names the structure, the version reached and the target version.
- Set the progress function before the writer is used (MLM-1234). Two replays at once can call it at the same time. The structure stays locked during the call. So the function must return quickly. It must not call the writer, because that call can wait for the same lock.
- Replay reports only between two events. One slow event or one slow read delays the report until it ends. The last event can be applied after the last check. Its time is then not reported. The clock starts with the replay. So the time to restore a snapshot does not count. When a build from a snapshot fails, the full replay can report too. Its first report can show a lower version than the one before.
- A load takes no snapshot when it ends, however long it ran (MLM-1234). A load changes no events. A snapshot would also add its cost to the load while the lock is held. A later write can take one. The snapshot rule below says when.
- After the build, the load compares the engine's root and downline with the rows on user, depth and enrollment second. It does not compare parent, position or sponsor, and it does not read the holding tank.
- On the snapshot path, an engine refusal during restore or replay drops the structure. So does a mismatch. The load then deletes the snapshot and replays the whole stream. It reports one warning. On the full path, either fails the load with `TreeReplayError` and attempts no drop. A transport or context failure fails the load with `TreeReplayError` and attempts no drop. So does a restore refused with `TREE_EXISTS`, because the load did not build that structure.
- The load deletes a snapshot and warns when any of these hold. The snapshot is above the projected version. It is of another tree type. Its bytes are not valid JSON. The next event is a rejection naming its version.
- A snapshot warning states what the load observed and what happened to the snapshot. The replay that follows reports its own result.
- A write whose projection succeeded takes a snapshot when the stream is 1000 events past the stored one. The write that crosses the threshold pays the whole snapshot cost while it holds the lock. A put that fails is a warning. The writer records each attempt in `tree_snapshot_attempts`. It skips the snapshot until the stream is 1000 events past the last attempt (HEU-914). A failed attempt always counts. A stored attempt counts when the load could not read the snapshot, kept one at or past it, or projected a version at or past it. Limits of the backoff:
  - While reading the last attempt fails, no snapshot is taken. Load replay grows without a bound. Every write past the threshold warns.
  - While recording an attempt fails, every write past the threshold takes the snapshot again.
  - A take or put that fails because the caller cancelled counts as a failed attempt. The next snapshot then waits 1000 events.
  - When the snapshot read fails, the backoff saves only the take. Every load still replays the full stream.
  - When a load drops a snapshot, no snapshot is taken until the stream is 1000 past the dropped one. Each load in between replays the full stream. Each write that skips the snapshot warns. When the snapshot read failed, the warning is that read's error (HEU-1022).
  - A database restore from backup can leave `tree_snapshot_attempts` ahead of the stream. A failed attempt there makes every write past the threshold skip with a warning until the stream is 1000 past it. While the snapshot read fails, a stored attempt there makes those writes skip. Their only warning is the read's error. Once the stream passes it, they skip again until the stream is 1000 past it. A skip whose load used no snapshot warns that it skipped, unless the snapshot read failed. That read's error is then the warning. While the snapshot read succeeds and the stream is below it, the backoff ignores it. A snapshot that every load drops is then taken on every write past the threshold.
- A full replay that fails after a drop leaves a partly built structure in the worker. That is safe only because each command owns its worker. A long-lived caller, such as HEU-298's reconciliation, must drop the structure before reusing the worker.
- A snapshot must fit in one `bytea` field, which caps at 1 GB. At about 230 bytes per matrix node, that is near 4.3M nodes.

### An error that wraps another reaches every `errors.As`

A wrapper with `Unwrap() []error`, or a `fmt.Errorf` with two `%w`, exposes both errors to every `errors.As` call down the chain. A dispatch written for one error type finds it inside the wrapper too.

- HEU-297 found this the hard way. A fence refusal was wrapped beside the failed build so the operator would see both. `rejectionEvidence` then found the build's preflight `TreeLoadRejectedError` inside the wrapper and counted it as evidence. `Reject` appended a rejection through the fence.
- Before adding a wrapper that carries a second error, list every `errors.As` dispatch the chain can reach. For the load error types, today that includes `rejectionEvidence`, each kind's `cannotApply`, `snapshotFallsBack`, `dropBuilt`, `treeLoadRetryable` and `loadFailureMessage`. Confirm each one handles the wrapper on purpose.
- A wrapper that carries a build failure is never reject evidence. `rejectionEvidence` gives each such type its own early "no evidence" return, with a test. `RefusedAfterFailedBuildError` and the drop-stage `TreeReplayError` have one.
- One replay-stage `TreeReplayError` is evidence. It is replay refusing the stream's last event with a code in `rejectionRefusalCodes`, when that event is a `node_placed` (HEU-930). The rule reads the outermost `TreeReplayError`. A drop-stage wrapper around a replay refusal is therefore never evidence. A rejection tombstones the row that placement committed. A removal is excluded, because a rejection cannot undo a removal the store applied.

### A `json.RawMessage` parameter fails before the worker sees it

`EngineClient` marshals each request before it writes to the worker. A `json.RawMessage` field holding bytes that are not valid JSON fails that marshal. The error is a client-side encoding error, not an `EngineError`, so code that dispatches on engine refusals does not see a refusal.

- The writer test fakes never marshal, so a unit test over them cannot show this. HEU-297's snapshot restore hit it: a stored snapshot whose bytes were not JSON failed every load of the tree with no fallback.
- Validate the bytes with `json.Valid` before the call when they come from storage. The load treats a snapshot that fails the check as unusable and deletes it.

## Streamline Rules Live In Go

Go holds a streamline's settings as `StreamlineSettings` (MLM-1234). The engine holds none of them. Create the engine's structure with `CreateEmptyStreamline`. The first event of a saved streamline records its settings.

`resolveStreamlinePolicy` returns the rules for those settings. `streamlinePlanner` turns a join, a removal or an allowance change into steps. It reads at most one view and makes at most one check. It applies nothing. The engine checks the shape of the steps and applies them.

| Seam | What it decides |
|---|---|
| `StreamChooser` | Which stream a new person joins |
| `StreamExit` | What happens to a leaver's streams |
| `RecruitSponsors` | Who sponsors a leaver's recruits |
| `StreamAllowance` | Which streams freeze, unfreeze or open when a person's total changes |

**The engine does not check these three rules. Go has to keep them.**

- A true sponsor sits above their recruit in every stream that holds both.
- One join order fits every stream at once.
- When `FreezeOnDemotion` is `no_effect`, no stream is frozen.

`TestStreamlineHistories_KeepTheRulesTheEngineDoesNotCheck` runs random requests. It checks all three on the engine's own state. Under `no_effect` it also requires that no `freeze` step is planned. A new rule for a seam has to keep all three.

A frozen stream is withheld only from its owner. The owner cannot recruit into it, is not paid from it, and does not count it toward their total. Another person who sits in it still counts that seat and can still recruit into it.

`resolveStreamlinePolicy` refuses a setting it does not know. A new value for a setting needs a case there. Add the value to `everyStreamlineSettings` too. Otherwise the rules test never runs it.

`maxStreamAllowance` is a business limit. The engine has a separate guard on how many streams one change set opens. `stream_change_limits.json` holds the guard. A Rust test compares it with the engine. A Go test fails when the limit is above it.

### Saving a streamline

`StreamlineWriter` saves a streamline through the shared core (MLM-1234). It has `Create`, `Join`, `Remove`, `SetAllowance`, `Load` and `Reject`. The planner decides each change under the lock, after the streamline is loaded.

| Event | What it holds | Can be rejected |
|---|---|---|
| `streamline.created` | The settings. It is always version 1 | No |
| `streamline.changed` | The steps, the policy that planned them, and the request | Yes |
| `streamline.event_rejected` | The event it rejects | No |

- Replay applies the steps. It reads neither the policy nor the request. An old streamline therefore does not change when the rules do.
- `changed_at` in a `streamline.changed` payload is when the change takes effect. For a join that is its enrollment time. That time can be in the past. The event's own timestamp says when it was saved.
- A refused join is saved only when its code is `sponsor_not_in_streamline`. It goes on the `streamline_refusal-<id>` stream as a `streamline.join_refused` event. That event's ID is the request ID. A retry with the same ID saves it once.
- Two joins can be sent with one request ID. Both can be refused with that code. Only the first refusal is saved. `Join` then compares the person and the sponsor. It does not compare the stream or the enrollment time.
    - When the saved refusal is on the same streamline and names another person or sponsor, or cannot be read, `Join` returns `RefusalNotRecordedError` with `Stored` set.
    - When it is on another streamline, `Stored` is nil. The error then wraps `DuplicateEventIDError`.
    - A tree does not make this check (UC-NET-046).
- A `streamline.changed` payload over the event store's size limit is refused before the append. Nothing changes.
- A step's time must be in the years 0 to 9999. An event with any other step time is refused when it is read. `Reject` can clear it.
- The engine applies a change before the tables do. The tables then get it on a context that outlives the caller's.

One request ID saves at most one change (MLM-1326). This covers `Create`, `Join`, `Remove` and `SetAllowance`.

- The event's ID comes from the request ID, through `requestEventID`. ADR-029 has the rule.
- **That rule can never change.**
- The write looks for that event under the lock, before it plans anything. When the event is there, the write appends nothing and sets `AlreadySaved`. If the tables are behind that event, it tries to bring them level. A failure there goes in `ProjectionErr`. That failure alone is not returned as an error, because the event is saved.
- It compares the saved request with this one. It compares the operation, the person, the sponsor, the stream and the total. For a create it compares the settings. It compares the enrollment time only when this request names one. It does not compare the reason or who asked.
- A difference is refused with `request_id_reused`. So is an ID that saved an event on another stream.
- A request whose event was rejected is refused with `request_rejected`.
- Another write can save the event after this one looked for it. That happens when this write lost its lock, or when the other names another streamline. The append is then refused, or its reply is lost and another event holds the version. The write looks for the event by ID and answers from it. It applies nothing, because it may no longer hold the lock. When no event has the ID, it returns the append's error.
- Another writer can reject the event while this write runs, if this write lost its lock. So the write looks for a rejection once more before it reports a save. It reads the event after the saved one. A new save does this after its projection. A repeat does it after its last read of the tables.
- When that event is a rejection, the write is refused with `request_rejected`. The read can fail, or the rejection can name another event. The error then says that the event was saved. It also says that whether the event was rejected is unknown. With either error, `EventID`, `Version`, `AlreadySaved`, `ProjectionErr` and `Observed` are empty. The error's text has the event ID, the version and any projection error. A write that is refused here takes no snapshot.
- `Join`, `Remove` and `SetAllowance` look the streamline up before the check. A used request ID on a streamline that does not exist is refused with `streamline_not_found`, not `request_id_reused`. Nothing is saved.
- A version 5 UUID is refused as a request ID. It looks like an event ID, such as one copied from a result.
- `Reject` has no repeat check. Its `EventID` already names what it rejects.

The check does not cover these:

- A change saved before the check existed. Its event has a random ID, so a repeat runs again.
- A request ID that saved no change. The request runs again when it is sent again. Its first try may have been refused, found nothing to change, or failed before it saved. So a `SetAllowance` that saved no change can undo a newer one when it is sent again.
- A join that named an enrollment time and is sent again without one. It counts as the same request. The first time stays.
- A write that loses its lock after it looked for the event and before it plans. Another try can save the request in that gap. The first try can then be refused, for example because the person is already seated. Nothing is saved twice. The same request sent again gets the right answer.
- A `SetAllowance` that loses its lock in the same gap. When another try saved the total, this one finds nothing to change. It returns `Unchanged` with no error and no `EventID`. The total is as asked. The same request sent again returns the event.
- A rejection saved after a write's last check for one. The write can still answer that the change was saved. It can also store a snapshot that holds the rejected change. No load succeeds on a snapshot of a rejected event. The same request sent again is refused with `request_rejected`.
- A write that loses both its lock and its append's reply. Another try can save the request before the write reads the version it tried. Both tries then report the save as their own. Neither sets `AlreadySaved`. The first one also projects the event without the lock. MLM-1377 has what a late projection can do to the tables.

Four tables hold what a streamline looks like now: `streamlines`, `streamline_streams`, `streamline_seats` and `streamline_members` (migration 000020).

- A seat or a member who leaves keeps their row, with `left_version` set. A closed stream keeps its row, with `closed_version` set.
- `(seated_version, seated_step)` orders a stream from the top down. No seat below changes when somebody above leaves.
- The tables have no foreign keys. Only projection and a rebuild write them.
- Every load compares the active rows with the engine's copy. It compares the next stream ID and each person's sponsor. It compares each open stream's owner, frozen flag, creation time and seats in order, with their enrollment times.
- Every load also checks the rows on their own. The settings must match the first event. The active members must be exactly the people who hold a seat.
- A load does not compare `joined_at`, the streamline's `created_at` or the version columns with the engine.
- One change can seat a person, remove them and seat them again. Their second member row then takes the place of the first, because both have the same `joined_version`.

`StreamlineWriter.RebuildTables` replaces one streamline's rows with the rows its events give (MLM-1326).

- It holds the streamline's lock from start to end. A write that waits for the lock gives up after 30 seconds and changes nothing. A long rebuild can outlast that wait.
- It builds the streamline in the worker from every event and ignores any snapshot. It then writes the rows from the same events in one transaction. All rows are replaced or none are.
- It compares the new rows with the worker's copy, as a load does. The worker holds only what is active. So the rows of people who left and streams that closed have no second check.
- It then compares every column of the new rows with the old ones. It reports what differs before it commits. When nothing differs, it commits nothing.
- The transaction locks the `streamlines` row before it reads anything else. When that row exists, a projection by a writer that lost its lock then waits. It goes on against the new rows. A wait longer than `lock_timeout` fails that projection instead. The event is saved. The next load applies it, unless it is a rejection. A load then stops and names `reject-event`. With no row, a late change finds none and is not projected.
- **Update the `streamlines` row in place.** A waiting projection finds no row after a delete and an insert. Its event is then not projected.
- With no `streamlines` row to lock, the insert of the new one waits for a create that is not committed yet. A create that comes later finds the row and changes nothing.
- It reads the events on the transaction that holds the row. A pool with one connection has no other to give. So the events and the streamline tables have to be in one Postgres database. The rebuild does not work with another event store behind the `EventStore` interface. That transaction has to be READ COMMITTED. Otherwise the second read of the last event misses an event saved while it waited for the row.
- It reads the stream's last event again under the row lock. When the stream has grown since the first read, it refuses and changes nothing. A second run includes the new event.
- When the commit returns an error, the rows may have been replaced. The error says so. It is safe to run the rebuild again.
- It removes the rows of a rejected change that a late projection stored. MLM-1377 has how that happens.
- It changes nothing when the worker refuses an event. The error names the event.

An error names the rebuild command when the stored rows show that a rebuild can help. `rowsNeedRebuild` decides that. It covers rows that are missing, differ from the events or are more than one event behind. It leaves out rows that are ahead of the events, and rejections that are not projected yet. It also leaves out an event that the command tried to replay and could not. When the projected version or the last event cannot be read, an error about wrong rows names no command. A load replays only up to the stored rows' version. So an error can name the rebuild although a later event is bad. The rebuild then changes nothing and names that event. `kindFacts.rebuildCommand` holds the command. Trees and board plans have none. Their messages do not change.

`TestMeasureStreamline` times joins, removals, loads and a rebuild of emptied tables. Their cost grows with a streamline's length. It also times some engine calls on their own. Build the debug and release workers first. Set `MLMFORGE_MEASURE_STREAMLINE` to a number of people, 40 or more. The limits it reports are for 100,000 people. The rebuild has no limit. On 2026-12-28 it took about 20 seconds for 100,000 joins. It took about 36 seconds when 50,000 of those people had then left. It starts a Postgres of its own with `fsync` on. The shared test container turns `fsync` off. A write there never waits for the disk.

To compare two versions, run them in turn on the same machine, more than once each. The load on the machine changes the times. On 2026-12-26, two runs taken 90 minutes apart differed by 1.2 to 2 times on most steps. The change between them did not touch some of those steps. Runs taken in turn showed no slowdown.

### Streamline refusal codes

- A refusal the policy or the planner makes carries its code from where it refuses.
- `streamStepRuleCodes` has a code for each rule in `stream_step_rules.json`. A test compares the two.
- The planner gives a refused step a code only when the request can cause that refusal. An allowance change or a first join can cause `STREAM_IDS_EXHAUSTED`. A join that names a closed stream can cause `STREAM_NOT_FOUND`. Any other refused step keeps no code. The request did not cause it.
- The planner also has a code ready for `TOO_MANY_STREAMS_OPENED` on an allowance change. `maxStreamAllowance` refuses the request before that can happen.
- `plan_not_accepted` is the code for step rules that no request can break. `EMPTY_LIST` and `STREAM_ID_NOT_NEXT` are two of them. Nothing returns the code yet.

## Board Rules Live In Go

`resolveBoardPolicy` returns the rules for a board plan's recorded settings (MLM-1235). `boardPlanner` turns a join, a leave, a compression, a dissolve or a single cycle into steps. It reads the boards once and makes at most one check. It applies nothing. The engine checks the shape of the steps and applies them.

The engine holds no settings. `BoardWriter` makes the structure with `CreateChangeSetBoardPlan`, saves the settings and calls the planner.

| Rule | Where |
|---|---|
| Which board a person sits on | `BoardPolicy.Seats` |
| How a full board splits | `BoardPolicy.Split` |
| Whether a cycled person returns | `BoardPolicy.ReturnAfterCycle` |
| How many cycles deep one chain can go | `BoardPolicy.MaxCascadeDepth` |
| Whether the number of boards allows a dissolve | `BoardPolicy.CheckDissolve` |
| Who is seated after a dissolve | `BoardPolicy.AfterDissolve` |

`BoardPolicy.Seats` seats joiners, returning people and the people of a dissolved board.

`SponsorLines` gives the people above someone who are still in the sponsor tree, nearest first. One change uses one `SponsorLines`. It opens its transaction on the first read, reads each person once, and is closed before the engine check. A read after that is an error. A line's `Above` climbs only as far as the caller reads it. A line that loops gives its error there.

- `LinesOf` starts a seated person's line at the sponsor recorded when they joined. `RecordedSponsors` gives that sponsor. A seated person it leaves out is an error, unless `JoinerLine` gave their line first.
- `JoinerLine` starts a joiner's line at the sponsor the tree holds. It is an error for a person who already has a line from their recorded sponsor.

**Every new board needs an ID the structure has never used.**

The engine can refuse only an ID that a board holds now. `newBoardPlanner` gives each new board a random ID.

A board that fills at the cascade limit stays full. The next join, leave or compression cycles it. So does a dissolve of another board. A dissolve of the full board itself is refused. A single cycle takes only the oldest full board.

A join, a leave and a compression first cycle every full board, oldest first. A dissolve does this after it takes its board away. Each of those cycles starts a new chain with the whole cascade limit. A leave or a compression then cycles the person's own board once if it is full. Then it takes them off every board they still sit on.

With re-entry off, a person who cycles out is finished. They can join again.

A refusal carries its code from where the policy or the planner makes it. An engine check that refuses a plan keeps no code.

### Saving a board plan

`BoardWriter` saves a board plan through the shared core (MLM-1235). It has `Create`, `Join`, `Leave`, `Compress`, `Dissolve`, `CycleOne`, `Load`, `Reject` and `SavedCycles`. The planner decides each change under the lock, after the boards are loaded.

| Event | What it holds | Can be rejected |
|---|---|---|
| `board.created` | The settings, the sponsor tree and the first board's ID. It is always version 1 | No |
| `board.changed` | The steps, the cycles they caused, the joiner's sponsor, the policy and the request | Yes |
| `board.event_rejected` | The event it rejects | No |

- `Create` copies the settings from a loaded plan. A later change to that plan does not reach a structure that already exists.
- Replay applies the steps. It runs no board rule. It reads neither the policy nor the request, so an old board plan does not change when the rules do.
- `cycles` has one entry for each `split` step, in order. An event whose cycles do not match its steps is refused before the append and again when it is read.
- `changed_at` is read under the lock, so a change that waited does not carry an older time. A machine's clock can still step back. The engine and the rows order boards by the same whole-second time and number, so they still agree.
- `Leave`, `Compress`, `Dissolve`, `CycleOne` and `Reject` need a reason. `Create` and `Join` do not.
- A change over the event store's size limit is refused with `change_too_large`. When every change is that large, run `CycleOne` until no board is full.
- No refusal is saved.
- `Reject` accepts a last event that cannot be read, or that the engine refuses.
- Known limit: `Reject` refuses an event that only the tables refuse. Every load and write of that board plan then fails, and no `BoardWriter` call clears it. The engine lets one person sit on two boards, so an event that seats someone on a second board can cause this. A join like that fails in the tables. Any other change like that is stored, and the next load refuses the rows. The planner makes neither.
- With `sponsor_board` seating, a change reads the sponsor lines of its first 100 returning people one at a time. It reads the top two rows of every board in one call (`prepareReturns`) after 100 cycles. It does so again each time that number doubles. Those people are the likeliest to return next. Every read of the sponsor tree also sends each ID read so far. Many small reads therefore cost more than a few large ones.
- A person whose recorded sponsor has no row in the sponsor tree has an empty sponsor line. A change that reads that line still goes ahead. `Warnings` then names the person, the sponsor and the tree. With `bottom` seating, only a joiner's own sponsor is checked. With `sponsor_board` seating, so is the sponsor of each person whose line was climbed.

Five tables hold what a board plan looks like now: `board_plans`, `boards`, `board_seats`, `board_members` and `board_cycles` (migration 000021).

- A closed board keeps its row, with `closed_version` and `close_reason`. A seat someone left keeps its row, with `left_version`. A member who left keeps theirs, with `left_version` and `leave_reason`.
- `(seated_version, seated_step, seated_index)` orders the people on a board from the top seat down.
- `board_members` holds the sponsor each person joined with. A sponsor line starts there, and then climbs the sponsor tree. Both are read in one transaction.
- The tables have no foreign keys. Projection is the only thing that writes them.
- Every load compares the open boards with the engine's: ID, number, parent, times and people in order. It also compares the next board number.
- Every load also checks the rows on their own. The settings must match the first event. The active members must be exactly the people who hold a seat.

`TestMeasureBoards` times two joins, a leave, two dissolves, rebuilds and three large changes, on 5x4 and 2x1 boards. One join cycles 101 full boards. It therefore reads one batch of sponsors. One dissolve is of people with a long sponsor line. The large changes are full boards with each kind of seating, and one chain of 1,000 cycles. Their times include the event append and leave out the rebuild. It also compares the cost of a step on a large plan and a small one. Build the debug and release workers first. Set `MLMFORGE_MEASURE_BOARDS` to a number of people, 2,000 or more. The limits it reports are for 100,000 people. It starts a Postgres of its own with `fsync` on. What it prints as "the rest" includes starting the worker and taking the lock. That is so for the joins, the leave, the dissolves and the rebuilds.

### Paying a board plan

`BoardWriter.SavedCycles` returns the cycles a board plan saved between two times, in the order they happened. `period.Sequence.Bounds` gives the two times for a period, in the company's time zone. `CalculateBoardCommissions` takes the cycles as they are. UC-NET-058 has the calls.

- A cycle belongs to the period that holds its `cycled_at`. That is the time of the change that caused it. A period holds its start and not its end.
- The read takes the board plan's lock. It refuses when the stored rows are not level with the events, because a cycle could be missing. `Load` brings them level. When `Load` returns a `*RejectionPendingError`, call `Reject` first.
- **Take the board plan's ID from the run's set, with `Resolved().Get`.** A link can be replaced. The old board plan may have no cycles in the period. Then the request is empty, the worker accepts it, and nobody is paid.
- **Send all of a period's cycles in one request per plan structure.** `max_cycles_per_period` counts the cycles in the request, and what `period_cycle_counts` adds. Two requests that each hold part of a period can pay a member past that limit, with no error.
- **Leave `PeriodCycleCounts` empty when one request holds the whole period.** Counts from an earlier period can make the worker pay too little, with no error.
- **Send the `Distributors` of the run's own period.** The worker applies the plan's commission eligibility rules to each cycled member. A member who fails one is paid 0, and `FailedEligibilityRules` names the rules. The cycle still counts toward `max_cycles_per_period`. Every cycled member needs an entry, including one who left the board or the company. A missing member refuses the whole request. So does a negative `personal_volume` in any entry, or two keys that name one member.
- The read refuses an end that is later than the writer's clock, with the code `period_not_ended`. It reads the clock under the lock and to the second. Changes read it the same way. A later change can still fall inside a period already read. A clock that steps back can cause this. So can two machines whose clocks differ, or a change that loses its lock while it is being saved. The read cannot see a change that lost its lock. MLM-592 has the follow-up.
- The read does not wait for the payout lag. The caller has to.
- A `CycleOne` that is sent again cycles the next full board. `SavedCycles` returns that extra cycle like any other, and a request ID does not stop it. MLM-1369 has the fix. It comes before anything pays people from these cycles.
- The worker does not need to hold the board plan. A cycle can be paid after its board is gone.
- Two plan structures can link to one saved board plan. Each pays its own rate for the same cycles.

### Board rule tests

`TestBoardHistories_KeepEveryoneSeatedOnce` runs random requests under every setting. It checks that the right people are seated, each on one board. `TestBoardHistories_EndWithTheExpectedBoards` runs fixed requests and compares the boards they end with.

When you change a rule, add a fixed case for it to `fixedBoardHistories`. Add a new setting value to `everyBoardSettings`. The random test reads it.

Until MLM-1235 the engine had board rules of its own. Before those rules went, a test ran the same requests through them and through Go's rules.

## Looking Up One Person

`LookUpPerson` reads one person's place with no tree lock and no engine (MLM-1316). `mlmforge tree show-person` prints what it returns.

- `PostgresTreeStore.ReadPerson` reads the tree's projected version, the person's row, their children and their holding-tank entry in one `REPEATABLE READ` snapshot. So the version matches the rows.
- A second, separate read gets the stream's last version. A write landing between the two makes the answer say the tree is behind. Run the lookup again to read the newer rows. In the other order, an event appended between the two reads and not yet projected would go unseen.
- A lookup reports a tree that is behind. It redelivers nothing and changes nothing.
- A tree exists when its stream has an event or the store has a version for it. A tree with no projection row reads as version 0.
- A waiting person's sponsor is the one their tank entry records. `tree place-from-tank` passes a sponsor who has left the tree and is not in the tank. With `--skip-waiting-sponsor` it also passes one who is in the tank. So it can place them under someone else.

## Looking Up One Streamline

`LookUpStreamline` reads what the store holds for one streamline, with no lock and no engine (MLM-1326). `Place` on its result says where one person is. `Stream` returns one open stream, and its people with their sponsors from the top down. `mlmforge streamline show` prints all three.

- It reads the stored rows first and the last event second, as `LookUpPerson` does. The order has the same reason.
- It reports a streamline that is behind. It redelivers nothing and changes nothing.
- A streamline exists when its stream has an event or the store has rows for it. One with events and no rows is reported as behind.

## Worker Shutdown

Three things about closing a worker that are not obvious from the code, all
found by review on HEU-640 after the first two attempts at the fix were wrong.

### A blocked reader wedges the worker

`readLoop` is the only reader of the worker's stdout and the only sender on the
`lines` channel, and that send blocks once the channel is full. Nothing drains
`lines` between the return of one `Call` and the start of the next.

So a worker that keeps writing after answering fills the channel, which stops
`readLoop` reading, which fills the OS stdout pipe, which blocks the worker in
`write`. A worker blocked in `write` never reaches its stdin read, so it never
sees the EOF that closing stdin sends it, and waiting for it to exit never
finishes.

The design note that draining stdout continuously keeps the worker from
blocking on a full pipe is true only while something is draining. Shutdown is
the gap.

### `WaitDelay` is not a deadline for `Wait`

`exec.Cmd.WaitDelay` bounds the wait for I/O to finish **after the process has
exited**, or after an attached `Context` is done. A command built without a
context and still running is bounded by neither: its timer has not started.

So `WaitDelay` does not rescue a wait on a process that will not die. It rescues
a wait on a process that has died while its output is still being copied. Those
are different failures and they need separate bounds.

### Nested deadlines must not share a constant (HEU-671)

Following from the above: the reap bound and `WaitDelay` are nested. `WaitDelay`
bounds the inner wait `os/exec` performs; the reap bound is how long we wait for
that to finish. They were the same 2-second constant, and the outer one
systematically preempted the inner one.

The values were equal but the start points were not. `killAndReap` arms its
timer immediately after the kill. `os/exec` arms `WaitDelay` only once
`Process.Wait` observes the exit, a few milliseconds later. That is not a fair
race, it is a loaded one, and it lands the same way nearly always: measured, the
reap arrived 50-150us after the reap bound had already fired, on essentially
every orphaned-child shutdown. `Close` reported a reap failure for a reap that
had happened.

Two things worth taking from it. Equal constants do not imply a symmetric race,
and the only thing that decides one is when each timer starts, which is not
visible from the constant names. And a race that looks 50/50 from the values can
be near-deterministic in practice, so "nondeterministic but both outcomes are
correct" is a claim to measure rather than reason about.

`reapBound` is now `waitIODelay + 500ms`, written as a delta so the ordering
survives someone retuning the inner bound.

One consequence for testing: once the reap bound outlasts `WaitDelay`, reaching
the unreaped path at all needs a worker that survives `SIGKILL`. No test can
arrange that portably, so the revision logic behind it is driven at the seam
rather than through a subprocess.

### An orphaned grandchild keeps stderr open

Stderr is copied into a buffer rather than being a file, so `os/exec` allocates
a pipe and a goroutine to copy it, and `Wait` does not return until that copy
sees EOF. EOF needs every write end closed.

Killing the worker does not close a write end that a child inherited and still
holds. A worker that spawns anything outliving it therefore keeps `Wait` blocked
after the kill, which is the case `WaitDelay` covers.

### Testing this

A worker script that emits a few hundred short lines proves nothing: it fits in
the pipe buffer, so the worker never blocks and the wedge never happens. The
payload has to exceed both the channel and the pipe.

Three lines here were each deletable with the whole suite green until tests were
written specifically to fail without them. A shutdown path that is only
exercised by well-behaved workers is not exercised at all.

## Reply Errors Do Not Close The Transport

Inside a call, `StdioTransport` marks itself closed only when the call's context
ends. An unmarshal failure or a response-ID mismatch returns an error and leaves
the transport open. The worker may already have run the request. The stream may
now be out of step.

So an error that is not an `*EngineError` says nothing about whether the client
is usable. Only an `*EngineError` comes from a reply that was read in step.

## The Forfeiting Branches In The Level Walk

The level walk records a step at each branch that consumes a level. These are
the branches that consume a level and do not pay.

Anchored by content rather than by line number. These have rotted three times.

| Branch | Condition |
| -- | -- |
| `saturating_add` with the `// forfeit level` comment | Node is ineligible and was not compressed |
| `saturating_add` under the `max_earning_depth` check | Per-distributor depth cap from active leg tiers |
| the trailing `saturating_add` at the bottom of the node loop, **when `rate` is zero** | Eligible, uncompressed, but the rate table has no entry for this rank at this level |
| `saturating_add` under the `withheld_earner` check | Node is the earner the caller withheld |

**The third is the one that reads as safe, and the ticket, the plan and the
implementation brief all missed it.** The others `continue`, so they look like
the exceptional paths. The third is the unconditional increment every surviving
node reaches, and it forfeits only when the rate lookup falls back to
`unwrap_or(AuthoredDec::ZERO)`.

Missing it leaves `steps.len()` short by one for every zero-rate node. That
compiles, passes every existing fixture, and silently breaks the one property
walk records exist to provide.

It is reachable rather than theoretical. Any plan whose `max_depth` exceeds the
deepest level in its rate table hits it, as does a rank the rate table does not
list. A test for it needs a plan with that shape or it cannot reach the case.

**Non-consuming skips record nothing**, correctly. Pass-up and both compression
branches never advance the counter, so omitting them keeps reconstruction exact.
(HEU-641)

### Why an older document may list another branch

One more branch stood here until HEU-609. A node absent from the snapshot map
forfeited a level when neither compression nor dynamic thresholds were
configured, and was skipped without consuming one when either was. It now
returns `UplineNotInSnapshot` before reaching either, so it consumes nothing and
records no step. Anything written before that change merged may still count it.

The condition matters to anyone reconstructing the old behavior per calculator.
Streamline never set compression and always set dynamic thresholds, so "when
compression was on" would send a reader to the wrong branch for the calculator
most likely to be asked about.

## Adding A Parameter To A `pub` Function Is A Breaking Change

Worth stating because a design document got this wrong and the error survived
several reviews before anyone checked it.

The provenance work threads a `&mut` collector into both instrumented
traversals rather than changing their return types. One stated reason was that an
out-parameter avoids breaking `count_generations_upward`'s public signature.
That is false. Adding a parameter breaks a `pub` item exactly as changing the
return type does. Every caller has to change either way.

What actually preserves the public signature is the split: `count_generations_upward`
stays as a thin uninstrumented wrapper with its original parameters, and a
crate-internal helper takes the collector. That was a separate decision, and it is
doing the work the out-parameter was credited with.

The out-parameter still won, on two grounds that hold. It matches
`emit_generation_earnings`, which already accumulates through a `&mut Vec`, so it
introduces no second convention. And it keeps the diff in the traversal bodies and
the five calculators rather than spreading it across the most densely tested files
in the repo.

The objection that out-parameters are less idiomatic than returning a value was
raised and overruled on that precedent. Recorded so a reviewer can see it was
decided rather than defaulted into. (HEU-641)

## A `debug_assert` Discriminator Makes A Test Pass In Release

A test that pins the order of two checks needs something that tells the orders
apart. When the only thing available is a `debug_assert`, the test passes in
release on the exact ordering it exists to reject.

`walk::validate_broad_pct` is the case that produced this. It asserts and
otherwise only logs, so it never returns an error. A test asserting that the
rank check runs before it reads:

- **debug:** rank check first returns `Err`. Moved below, the assert fires and
  the test fails. It discriminates.
- **release:** the assert compiles out. Moved below, the rank check still runs
  and still returns the same `Err`. The test passes on the broken order.

It does not skip and it does not error. It reports green.

Gate the test on the thing it depends on:

```rust
#[test]
#[cfg(debug_assertions)]
fn unknown_rank_is_rejected_before_the_broad_pct_guard() {
```

That turns a false pass into no test, which is honest. Say in the docblock why
the gate is there, or the next reader deletes it.

Prefer a discriminator that survives both profiles. Anything that returns a
distinguishable value works: a second `Result`-returning guard, an early `Ok`
with no earnings, a different error variant. Reach for the `debug_assert` only
when the function under test has nothing else, and add a release-safe pin
alongside it rather than instead of it.

CI does not currently catch this. `.github/workflows/ci.yml` runs the suite
in debug, so a debug-only pin is live there. The protection is a convention
rather than a guard, and the failure is silent if that convention changes.
(HEU-608)

## Narrowing a struct field breaks assertions at run time, not compile time

`testify`'s `assert.Equal` compares types as well as values. An untyped constant
lands as `int`, so `assert.Equal(t, 1, x)` fails the moment `x` becomes
`uint32`. It still compiles, and `go build` and `go vet` both stay clean.

Sweep the package for comparisons against any field you narrow. `assert.Len`
and `assert.True` are not type-sensitive. Struct literals with untyped constants
convert at compile time and are fine. What breaks is `assert.Equal` and an
explicitly typed literal such as `map[string]int{...}`.

HEU-606 narrowed 14 wire DTO fields. Two breaks were compile errors and six were
run-time assertion failures, so building was not enough to find them.

## What `validate_restored` Still Does Not Check

All four arms above the arena check their own structures against each other.
HEU-750 closed the last of them.

The arena proves one rooted tree. Parent and child edges name each other, and
so do sponsor and sponsored edges. Exactly one live node has no parent, and it
is the root. The root has no sponsor (HEU-916). Every other live node has one
(MLM-1288). Every sponsor chain ends. Every
free-list entry names a tombstone. Every tombstone is on the free list. Binary
and matrix also prove each parent's occupied slots, in slot order, equal its
`children`. HEU-732, HEU-712, HEU-744 and HEU-734 added these. A board plan has
no arena and holds no sponsors. None of these checks reach it.

A cycle through `parent` edges never needed its own check. The depth pass
requires a child to sit one below its parent, so a parent chain cannot return.

In a streamline, each stream's saved depths are checked when the snapshot is
read (MLM-1234). `Line` compares each one with the depth counted from the top.
When one differs, `Line` keeps the fault the tree check finds. Every later check
of that stream returns it.

When a streamline change set is undone, the engine checks the streams it
touched (MLM-1234). That check works on a copy with its depths counted again. So
it cannot see a stored depth that went wrong after the read. It reports broken
links and a wrong record of the last person.

Links can agree with each other and still give the wrong line. Two people may
have changed places, or one person may be gone. So `Line` keeps a digest of its
order. The digest is a sum with one hash for each person, taken with the person
directly above them. Each change to the line updates it. An undo puts the earlier
digest back. The check then counts the digest again from the links and compares
the two. The digest is never saved. Reading a snapshot counts it from the links.
A new method that changes the links of a `Line` must update the digest too.
Without that, a sound structure is refused as `TREE_UNUSABLE` after the next undo
that touches that stream.

Streamline also proves each stream's owner lists that stream in `stream_owners`
(MLM-1291). Each person's sponsor inside a stream is the person directly above
them (MLM-1234). A stream with an owner has that owner at its top. A person sits
below the top in at most one stream. Every key and value in `true_sponsors` is a
member. Nobody is their own true sponsor. The record holds no cycle. No
`stream_owners` entry is empty or keyed by the nil id. No empty stream lacks an
owner. A stream's bottom has no children (MLM-1265, MLM-1296). No member has two
children in one stream. So every stream is a chain (MLM-1294). Each
`user_streams` and `stream_owners` list strictly ascends. A member's
below-the-top seat is the first entry in their `user_streams` list. No frozen
stream lacks an owner (MLM-1301). The next stream ID is not 0. No stream has
ID 0. A snapshot with a `config` key is refused while it is read (MLM-1234).

Restore does not check three streamline rules that Go keeps. They are a true
sponsor's place above their recruit, one join order that fits every stream, and
no frozen stream under `no_effect`. "Streamline Rules Live In Go" names the test
for them.

Two of the checks were placement rules rather than shape rules. Go owns those
now (MLM-1234). No series of joins and removals could build a structure that broke
the sponsor rule or the join order rule. So restore took one as damage. The
frozen check needed a setting the engine no longer holds. Design rationale 014
has the full table.

This gap is recorded rather than fixed.

A restored board that is already full is accepted. A chain of cycles that
reaches `max_cascade_depth` leaves a full board standing until a later change
cycles it. So a saved board plan can hold one. Restore does not cycle it.

Read a `validate_restored` docblock as the boundary of what that arm proves. An
arm that proves less than its name suggests is the failure this file already
describes one section up: a guard on the wrong property reports coverage it does
not have, and reads as proof.

## A Counting Method That Tracks The Truth Loosely Is Worse Than One Obviously Wrong

`grep -c '#\[error("'` over `snapshot.rs` was used to count error variants. It
returned 25 when the answer was 34, because nine variants wrap the message onto
the next line and the pattern requires the quote on the same line as the
attribute.

The number was then handed to a reviewer as part of its brief.

After three variants were added, the same grep returns 26 against a true 37. It
moved in the right direction and stayed wrong. A method that drifts with the
truth reads as working, which is what makes it harder to catch than one that
returns something absurd.

Count enum variants by pairing each attribute to the identifier that follows it,
or by counting the identifiers directly. Confirm only one enum in the file
carries the attribute, or you are counting two things and reporting one.

## The MSRV Is Not Enforced, And Knowing That Does Not Protect You

`rust-version = "1.85.0"` is declared in both engine crates. CI and local runs
build with the version `engine/rust-toolchain.toml` pins. Nothing compiles the
workspace against the declared version, so a syntax feature newer than 1.85
reaches a commit and passes every gate. `clippy::incompatible_msrv` covers std
APIs, not syntax.

Let-chains, `if let Some(x) = y && cond`, are the ones that keep landing. They
need 1.88.

Awareness is not the mitigation. The ticket documenting this gap was written,
and the same fault was reproduced in a new guard about two hours later on the
same branch, caught by reading rather than by any gate. Write the nested `if`.
HEU-745 holds the fix.

## Probing rustup Can Install Toolchains

`engine/rust-toolchain.toml` names a toolchain. When that toolchain is missing,
`rustup show active-toolchain` and `rustup toolchain list` can each install it.
Both were seen doing so on rustup 1.29. A scratch rustup home that one of them
filled measured 624M.

rustup's changelog says `RUSTUP_AUTO_INSTALL=0` turns automatic install off
from 1.28.1 on. Set it for a probe. To probe from a clean state, give the probe
its own `RUSTUP_HOME` and `CARGO_HOME` under `engine/target/`.

## A Reviewer Pointed At A Worktree Reports On The Worktree

A long-lived branch drifts behind its base. A file the branch never touches can
be corrected upstream while the branch keeps the old copy.

A reviewer reading that branch quotes the old copy accurately and reports a real
defect. Someone checking from the main checkout quotes the corrected copy,
accurately, and concludes the reviewer misread. Both are right about their own
tree and the disagreement is about which tree, not about the sentence.

This cost a round trip on HEU-706. The finding was a version banner that was
stale on the branch and already fixed on `main` by two commits the branch's base
predated. The rebase resolved it with no commit.

When a finding cites a file, check it in the tree the finding came from, and say
which tree in the answer.

## The Board Plan Validator's Walk Order

`BoardSet::validate_restored` runs four walks, in this order.

| Step | Walk | Which fault it names |
|---|---|---|
| 1 | Dimensions | The width or height out of range |
| 2 | Each board: its key against its ID, a nil ID, a parent that is nil or the board itself, its seat count, a gap, then each occupant for a nil ID, a second seat and a missing `member_boards` entry | The first fault on the faulty board with the lowest key |
| 3 | Each `member_boards` entry: an empty list, a board that does not exist, a board that does not seat them | The first fault for the lowest user ID |
| 4 | Board `seq`: the counter's range, a `seq` at or above the counter, a repeated `seq` | The counter, if it is out of range. Then the lowest `seq` at or above it. Then the lowest repeated `seq` |

The maps iterate in hash order. Steps 2 and 3 look at every entry and name the lowest. So one payload always gets the same answer.

It has no check for one person on two boards. A `BoardSet` allows that.

Reordering the walks changes which fault a payload reports. Every fault reaches the wire as `INCONSISTENT_SNAPSHOT`. What a fixture pins is the message, by substring.

## A Validator And Its Producer Are One Change

The engine once held a board plan's rules. A person could sit on one board only.
A new restore check refused a board plan that seated one user on two. It was
correct and it could not ship alone.

The engine's own add op produced that state. A member waiting for a seat was
absent from `member_boards` by design. So the duplicate check missed them, the
waiting list seated them, and the enrollment seated them again. The call
returned `Ok`.

Ship the guard alone and a live engine starts writing snapshots it can never
load back. A silent seating bug becomes an unrecoverable board plan.

So when a guard rejects a state, find out whether anything in the crate produces
it. If something does, that producer is the other half of the same change, not a
follow-up ticket. Drive the public API hard enough to find out, because the state
that matters is the one the engine reaches on its own.

## Three Classes Of Restore Defect

A restored structure can be wrong in three ways, and they need different checks.

| Class | What is wrong | Closed by | Still open |
|---|---|---|---|
| Structures disagree | Two structures in one type describe different states | HEU-750 | |
| The graph is wrong | An edge, a root, or a cycle | HEU-732, HEU-712, HEU-744, HEU-734 | |
| A shape is violated | One structure breaks a rule the engine's own mutators keep | HEU-760, for a gap above an occupant | |

The third is the one that hides. Nothing disagrees with anything, so a
structure-to-structure check passes and the payload looks consistent.

HEU-706 closed two instances before anyone named the class. A board plan saved
its count of positions. Restore recomputed it from width and height rather than
trust it. The engine keeps a cached count correct. A caller does not. A
`BoardSet` saves no such count. `next_stream_id` must be past
the highest live key, for the same reason.

The question to ask of any field on a restorable type: does a mutator maintain a
property of this that the type system does not? If so, a restore does not run
that mutator.

## A Restart Comparison Does Not See Unilevel Sibling Order

2026-12-15, MLM-1243.

`requireSameTree` compares each user's parent, sponsor, depth, slot and enrolled_at. A unilevel child has no slot. Two engines that hold the same children in different orders pass it.

A restart test that claims an order asserts it with `get_children` on both engines.

## A Test Helper That Does Not Call The Thing Under Test

A board plan test helper checked three properties by hand: map key equals board
id, no occupant on two boards, every occupant indexed. Three of the guards in
`validate_restored` checked the same three things.

It never called `validate_restored`.

So the constraint that the validator must accept engine output was asserted by
nothing, and three of the guards had never run against a real engine at all.
The helper looked like coverage and reported on something else.

If a helper exists to prove a function behaves on real data, it has to call that
function. Restating its checks by hand proves the restatement.

## A Protocol Bump Is More Sites Than It Looks, And The Last Bump's Commit Is A Bad Guide To Them

Moving `PROTOCOL_VERSION` means changing every site in one commit. A partial
move rejects a worker that is otherwise correct, because `engine_client.go`
compares the version by exact equality.

The number is frozen at 33 until the first release. A change that would have
moved it gets a `frozen` row in the hub's Version allocation table instead. The
Go and Rust constants stay at 33.

Treat the sites below as a starting point rather than a checklist. The list
goes stale the first time a site is added or dropped, and it will do so quietly,
because nothing checks the list against the tree.

The literals live in `network-engine-worker/src/protocol.rs`,
`network-engine-worker/tests/worker_integration.rs`,
`engine/testdata/contracts/ping.json`, `internal/networkengine/engine_client.go`,
and more than once in `internal/networkengine/transport_test.go`.

The version history lives in the Version allocation table of
`contracts/ndjson-engine-protocol.md` in the hub repository, not this one. The
`Moved to N by ...` block above the Go constant is not extended. The prose to
check is the ticket list in
`content/design-rationale/017-commission-calculation-architecture.md`, when the
change is one that note tracks.

The other `protocol_version` literals in `transport_test.go` are stub-worker
payloads that never reach the handshake. They stay.

A bump also adds a test. `internal/networkengine/engine_client_test.go` gets a
`TestNewCheckedClient_RefusesAVersionNWorker`, where N is the version the bump
retires. Copy the previous one and change the number in its name, its payload
and its `Reported` assertion. Grepping for the outgoing number cannot find this
site, because the test does not exist yet. Nothing fails when it is skipped.

Deriving the list from the files the previous bump touched gives a wrong answer.
The version-8 commit also changed `DEVELOPMENT.md` and `019-ndjson-protocol.md`,
for key-order wording rather than the number. Grep the tree for the outgoing
number instead.

### The field that justified the bump has to be required on decode

A bump is a claim that the wire means something new. If the new field decodes to
a usable zero value when it is missing, nothing enforces the claim, and a worker
that dropped the field looks like a worker with nothing to say.

`encoding/json` leaves a plain slice nil for a missing key or `null`. It decodes
`[]` as a non-nil empty slice. So a plain slice can tell the two apart, but only
for a caller that checks `== nil`. A caller that checks `len` reads silence as an
empty answer. A missing key and an empty list are different claims. An empty
list says the worker looked and found nothing, which a caller can act on. A
missing key says nothing at all. Decode such a field into a `*[]T` and reject
nil, so silence fails loudly instead of becoming the one answer that requires no
work.

This is the same technique the `ping` handshake uses on `protocol_version`, and
it is worth reaching for on any field whose presence is the point.

## A Canned Mock Response Answers Every Op But `apply_change`, So A New Response Field Goes Untested

`recordingTransport` in `tree_consumer_test.go` answers `apply_change` from the
steps it is sent, unless a test sets `err`. Each placed user is reported at
depth 1 under the parent its step names. Each `detach_leaf` and `detach_node`
user is tombstoned. `detached_subtrees` is always empty. Every other op gets one
`response` field, `{"ok":true}` unless a test sets it.

That makes a consumer test read as coverage of whatever the engine call returns,
when it is really coverage of one fixed or computed payload. A response field
added to one operation is absent from every one of those tests and nothing says
so. An earlier removal test decoded a reply with no `responsored` key and
passed, until strict decode turned the silence into a failure.

When you add a field to one operation's response, set the response on the tests
that exercise that operation. For `apply_change`, add the field to the computed
answer instead. A green suite is not evidence that the tests carry it.

## A Removal Projects As One Transaction In Four Steps

A matrix removal can tombstone a whole subtree and move nodes that were not removed. `apply_change` reports both. `tombstoned` names who left. `moved` names every survivor whose parent, slot or depth changed, and where it now sits. `detached_subtrees` lists the members of each detached subtree and says whether it went to the tank. The consumer takes each re-sponsored recruit and its new sponsor from the change set's `set_sponsor` steps.

`ProjectChange` writes all of it in one transaction, in this order:

1. Enter every tanked user in `holding_tank`.
2. Tombstone and stamp every removed user's row.
3. Repoint every re-sponsored row.
4. Move every relocated row.

The order matters. A tank entry copies its user's placed version from the live row, so it runs before the tombstones. `idx_tree_nodes_tree_parent_position_active` is a unique index that is not deferrable, and Postgres checks it row by row. A promoted node takes the slot its removed parent held. That slot is free only after step 2. An attach removal in any tree type moves its children in step 4. A binary or matrix child takes the slot step 2 frees.

Inside step 4 the row order is undefined. So a relocation that changes parent or slot has to target a slot that is free after step 2 and that no other relocation vacates. A relocation that changes only depth keeps its own slot, and no other relocation targets it. The memory store refuses a relocation that breaks this rule. `TestTreeConsumer_SeededMatrixRemovalsKeepEveryRowOnTheEngine` checks it against the real index.

Each step runs as set-based statements of at most a fixed size, all inside the one transaction. The removal's deadline grows with the rows it writes.

## The Holding Tank

The `holding_tank` table holds an entry for each user a removal sent to the tank.

`TreeWriter.Place` refuses a user who has an active tank entry, with `USER_IN_HOLDING_TANK`. Nothing is appended. Projecting a placement closes the user's active tank entry. Rejecting that placement reopens it. `TreeWriter.PlaceFromTank` places a user out of the tank (MLM-1242). Their sponsor is the first user up the recorded sponsor history who is still in the tree. The policy's `TankSponsors` seam makes that choice. When the climb first reaches a sponsor with an active tank entry, the write is refused with `SPONSOR_IN_HOLDING_TANK` and names them. `SkipWaitingSponsor` climbs past every such sponsor (MLM-1310). A sponsor with no active row and no active entry is always climbed past. When the request names no parent, the `Slots` seam picks the slot below the new sponsor. When the climb runs out of recorded sponsors, the write is refused with `NO_SURVIVING_SPONSOR`. `ProjectTankDrop` closes a user's active tank entry for a `tree.tank_entry_dropped` (MLM-1007).

Placement policy v1 lists the holding tank in the order users first joined the tree, with ties by user ID (MLM-1247). A user never placed in the tree counts as joining when they entered the tank.

## Rounding A Rounded Quotient Can Invent A Tie

`checked_div` already rounds, at whatever scale its 96-bit coefficient allows. Rounding that result again at 13 places gives the right answer in almost every case. It goes wrong when the first rounding lands exactly on a 13-place midpoint. The true quotient was a little above or below that midpoint, but the second rounding sees a tie and breaks it to even. That can pick the wrong neighbor.

E2 sends any quotient that lands on a 13-place midpoint to the wide path, which rounds once from the exact quotient (HEU-969).

When testing a rounding step that follows another rounding, build fake ties in both directions and both signs. A true value just above the midpoint and one just below must round apart.

## `arbitrary_precision` Changes Some Serde Error Text

The engine enables serde_json's `arbitrary_precision` feature, so it can read numbers exactly. That changes some error messages:

- A bare number where an internally tagged enum is expected reports ``missing field `type` ``. Before the feature was on, the message named the enum (HEU-988).
- serde_json re-spells `1e15` as `1e+15` before `AuthoredDec` sees the text. A refusal then quotes `1e+15`, which the caller never wrote (HEU-985).
- Since serde_json 1.0.157, a bare `-0` where a map is expected is reported as `number`, not as integer `0`. Inside a buffered field, such as an internally tagged enum, it is refused rather than read as 0 (MLM-1245).
- A hand-written visitor that calls `deserialize_any` gets a non-integer number through `visit_map`, not `visit_f64`. An integer too wide for u64 or i64 arrives the same way. Without a `visit_map`, the refusal reads `invalid type: map`. That names a type the caller never sent (MLM-1264).

Assert the text you observe.

## A serde_json Bump Needs The Go Suite Too

The Go decode-agreement tests pin the worker's exact serde error text. After the serde_json 1.0.157 bump, a Rust-only run passed and two Go tests failed (MLM-1239). Run the full test command after any serde_json bump.

## Two Plan Decode Errors That Mislead A Test

- An error inside an internally tagged enum loses part of its path. A leg predicate's bad `min_personal_volume` reports `leg_quality[0].predicate` and does not name `min_personal_volume`.
- A test that a bare `NaN` is refused cannot fail. JSON has no `NaN` literal, so serde_json rejects it as a syntax error. A quoted `"NaN"` is valid JSON, but it is refused as `invalid type: string` before any decimal text is parsed. That pins the rule that a threshold must be a JSON number. To test the decimal grammar itself, parse the text with `AuthoredDec::from_str`.

## A Journal Diff Cannot Report A Node The Change Set Placed

The undo journal records a slot's prior value the first time a step writes it. Comparing those values with the final tree finds nodes that existed before the set. It cannot find a node the set placed. A newly allocated slot has no prior value. A reused slot's prior value belongs to a different user.

`moved` was first built only from that comparison, and it skipped placed nodes on purpose. A node placed early in a set and then carried along by a later move of its ancestor never had its final depth reported (MLM-1249). `moved` now lists the placed nodes as well.

When a change-set result has to cover nodes the set placed, collect them as the steps run. Do not derive them from the journal.

## A Guard In The Shared Lookup Misses Handlers That Read State Directly

`TREE_UNUSABLE` was first enforced in the shared tree lookups. The board plan and streamline helpers read `state.trees` themselves, so their ops answered as if the tree were healthy (MLM-1249). Each of those helpers now refuses first too.

When you add a refusal that applies to every op on a structure, list every `state.trees` read in `handlers/`, not only the shared lookups. Then add a test that sends each op to a structure in that state.

## Prove A Newer Restore Check Runs After An Older One

Build a snapshot with one older fault and one newer fault. Assert the older error. First assert the newer fault alone gives its own error. Building an older fault can bring a newer one with it. In MLM-1301's first ordering test, the join-order cycle also put a below-the-top seat out of order. That newer refusal hid the two frozen-stream cases. They now pair with a true-sponsor fault instead. Each case asserts its newer fault alone first.
