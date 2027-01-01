# Network Engine Use-Cases

Use-cases for the Network Engine bounded context.

## Table of Contents

- [UC-NET-001: Pass-up skip set precomputation](#uc-net-001-pass-up-skip-set-precomputation)
- [UC-NET-002: Snapshot persistence constraint](#uc-net-002-snapshot-persistence-constraint)
- [UC-NET-003: Generation boundary counting via breakaway_set](#uc-net-003-generation-boundary-counting-via-breakaway_set)
- [UC-NET-004: Per-earner thresholds via filter-before-emit](#uc-net-004-per-earner-thresholds-via-filter-before-emit)
- [UC-NET-005: Bottom-up rank evaluation with accumulating descendant context](#uc-net-005-bottom-up-rank-evaluation-with-accumulating-descendant-context)
- [UC-NET-006: Per-leg structural rank qualification](#uc-net-006-per-leg-structural-rank-qualification)
- [UC-NET-007: Integer-keyed BTreeMap behind serde's Content buffer](#uc-net-007-integer-keyed-btreemap-behind-serdes-content-buffer)
- [UC-NET-008: Per-period rank result persistence](#uc-net-008-per-period-rank-result-persistence)
- [UC-NET-009: Windowed and tenure rank-qualification gates](#uc-net-009-windowed-and-tenure-rank-qualification-gates)
- [UC-NET-010: Periodic rank-evaluation driver](#uc-net-010-periodic-rank-evaluation-driver)
- [UC-NET-011: Cross-language integer width contract](#uc-net-011-cross-language-integer-width-contract)
- [UC-NET-012: Preflight validation before an irreversible mutation](#uc-net-012-preflight-validation-before-an-irreversible-mutation)
- [UC-NET-013: Naming a sponsor cycle in stored rows](#uc-net-013-naming-a-sponsor-cycle-in-stored-rows)
- [UC-NET-014: Pre-projection event gate with database backstop](#uc-net-014-pre-projection-event-gate-with-database-backstop)
- [UC-NET-015: Immutable run registry with a visibility-flip results store](#uc-net-015-immutable-run-registry-with-a-visibility-flip-results-store)
- [UC-NET-016: Removing a wire field without a red interval](#uc-net-016-removing-a-wire-field-without-a-red-interval)
- [UC-NET-017: Reading a nil caller collection as empty](#uc-net-017-reading-a-nil-caller-collection-as-empty)
- [UC-NET-018: Telling an absent JSON key from an explicit null](#uc-net-018-telling-an-absent-json-key-from-an-explicit-null)
- [UC-NET-019: Walk collection through a caller-owned collector](#uc-net-019-walk-collection-through-a-caller-owned-collector)
- [UC-NET-020: Rebuilding a narrow-mirror list from the Rust side](#uc-net-020-rebuilding-a-narrow-mirror-list-from-the-rust-side)
- [UC-NET-021: Validate a restored structure before storing it](#uc-net-021-validate-a-restored-structure-before-storing-it)
- [UC-NET-022: Move JSON across the seam without building a `Value`](#uc-net-022-move-json-across-the-seam-without-building-a-value)
- [UC-NET-023: Repair inbound edges before tombstoning a node](#uc-net-023-repair-inbound-edges-before-tombstoning-a-node)
- [UC-NET-024: Adding a response field a caller must not ignore](#uc-net-024-adding-a-response-field-a-caller-must-not-ignore)
- [UC-NET-025: Four-outcome reconcile on a refused mutation](#uc-net-025-four-outcome-reconcile-on-a-refused-mutation)
- [UC-NET-026: Deciding when a failed tree load is worth retrying](#uc-net-026-deciding-when-a-failed-tree-load-is-worth-retrying)
- [UC-NET-027: Serialising writes to one tree across processes](#uc-net-027-serialising-writes-to-one-tree-across-processes)
- [UC-NET-028: Resolving an append whose reply was lost](#uc-net-028-resolving-an-append-whose-reply-was-lost)
- [UC-NET-029: Refusing a projection that arrives out of order](#uc-net-029-refusing-a-projection-that-arrives-out-of-order)
- [UC-NET-030: Loading a tree whose store may be one event behind its stream](#uc-net-030-loading-a-tree-whose-store-may-be-one-event-behind-its-stream)
- [UC-NET-031: Recovering a tree stuck behind an event that cannot apply](#uc-net-031-recovering-a-tree-stuck-behind-an-event-that-cannot-apply)
- [UC-NET-032: Start a structure over in the same worker](#uc-net-032-start-a-structure-over-in-the-same-worker)
- [UC-NET-033: Rebuilding a tree from a snapshot and its stream](#uc-net-033-rebuilding-a-tree-from-a-snapshot-and-its-stream)
- [UC-NET-034: Projecting a removal that moves other nodes](#uc-net-034-projecting-a-removal-that-moves-other-nodes)
- [UC-NET-035: Exact decimal values for volume and money](#uc-net-035-exact-decimal-values-for-volume-and-money)
- [UC-NET-036: Bounding a retried expensive step across processes](#uc-net-036-bounding-a-retried-expensive-step-across-processes)
- [UC-NET-037: Applying an ordered change set all at once or not at all](#uc-net-037-applying-an-ordered-change-set-all-at-once-or-not-at-all)
- [UC-NET-038: Reading a whole subtree in one call](#uc-net-038-reading-a-whole-subtree-in-one-call)
- [UC-NET-039: Refusing every call on a tree that failed mid-change](#uc-net-039-refusing-every-call-on-a-tree-that-failed-mid-change)
- [UC-NET-040: Planning a placement or removal in Go](#uc-net-040-planning-a-placement-or-removal-in-go)
- [UC-NET-041: Placing a user back from the holding tank](#uc-net-041-placing-a-user-back-from-the-holding-tank)
- [UC-NET-042: Moving a member with no placement policy](#uc-net-042-moving-a-member-with-no-placement-policy)
- [UC-NET-043: Dropping a user from the holding tank](#uc-net-043-dropping-a-user-from-the-holding-tank)
- [UC-NET-044: Recording which admin changed a tree, and why](#uc-net-044-recording-which-admin-changed-a-tree-and-why)
- [UC-NET-045: Showing where one person sits in a tree](#uc-net-045-showing-where-one-person-sits-in-a-tree)
- [UC-NET-046: Storing a refused placement or removal](#uc-net-046-storing-a-refused-placement-or-removal)
- [UC-NET-047: Reading why a tree change was refused](#uc-net-047-reading-why-a-tree-change-was-refused)
- [UC-NET-048: Telling another context what a tree event means for a person](#uc-net-048-telling-another-context-what-a-tree-event-means-for-a-person)
- [UC-NET-049: Changing a streamline whole or not at all](#uc-net-049-changing-a-streamline-whole-or-not-at-all)
- [UC-NET-050: Giving a plan structure a permanent identity](#uc-net-050-giving-a-plan-structure-a-permanent-identity)
- [UC-NET-051: Planning a streamline change in Go](#uc-net-051-planning-a-streamline-change-in-go)
- [UC-NET-052: Saving a board plan and its changes](#uc-net-052-saving-a-board-plan-and-its-changes)
- [UC-NET-053: Linking a plan structure to its saved structure](#uc-net-053-linking-a-plan-structure-to-its-saved-structure)
- [UC-NET-054: Deciding what to do with volume carried on another tree](#uc-net-054-deciding-what-to-do-with-volume-carried-on-another-tree)
- [UC-NET-055: Saving a streamline and its changes](#uc-net-055-saving-a-streamline-and-its-changes)
- [UC-NET-056: Saving a new kind of structure](#uc-net-056-saving-a-new-kind-of-structure)
- [UC-NET-057: Linking plan structures from the command line](#uc-net-057-linking-plan-structures-from-the-command-line)
- [UC-NET-058: Paying a board plan from its saved cycles](#uc-net-058-paying-a-board-plan-from-its-saved-cycles)
- [UC-NET-059: Working on a saved streamline from the command line](#uc-net-059-working-on-a-saved-streamline-from-the-command-line)
- [UC-NET-060: Rebuilding a streamline's stored rows](#uc-net-060-rebuilding-a-streamlines-stored-rows)
- [UC-NET-061: Separate worker signals from replies](#uc-net-061-separate-worker-signals-from-replies)
- [UC-NET-062: Limit walk records and steps before decoding a commission result](#uc-net-062-limit-walk-records-and-steps-before-decoding-a-commission-result)

---

### UC-NET-001: Pass-up skip set precomputation

**Added:** 0.x (HEU-23)
**Files:** `engine/network-engine/src/commission/walk.rs`

**Problem:** Australian X-Up requires skipping distributors in the commission walk for volume from their first N sponsored recruits. The skip decision depends on both the current node AND the volume source, unlike compression which is per-node only.

**Solution:** `build_pass_up_context()` precomputes a `PassUpContext` containing `HashMap<Uuid, HashSet<Uuid>>` — maps each distributor to the set of source IDs that should trigger skipping. Enrollment order is determined by sorting `get_sponsored()` results by `Node.enrolled_at` with UUID tiebreak. When `includes_commissions = true`, the skip set expands to include the full subtree via `get_downline(recruit, 0)`.

**Usage:**
```rust
let ctx = walk::build_pass_up_context(tree, &pass_up_config, &participant_ids);
// Pass to LevelWalkConfig as pass_up: Some(&ctx)
// Walk loop checks ctx.skip_sets.get(&node.user_id).contains(&source.source_id)
```

**Notes:** The generation calculator (HEU-11) does not use pass-up. It passes `pass_up: None` to the level walk config because generation plans define boundaries by rank, not enrollment order. When testing pass-up with plan-level config, avoid linear chain trees — every node's single child gets passed up, causing cascading skips. Use wider trees with multiple children per node.

---

### UC-NET-002: Snapshot persistence constraint

**Added:** 0.x (HEU-30)
**Files:** `engine/network-engine/src/tree/`, `engine/network-engine/src/board_plan/`

**Problem:** A board plan holds many small boards with cycling history. Full event replay becomes expensive over time. All tree-layer data structures must support serialization for snapshot persistence.

**Solution:** All types in the tree layer derive `serde::Serialize` and `serde::Deserialize`. Those types are Arena, Node, UnilevelTree, BinaryTree, MatrixTree, StreamlineEngine, Stream, BoardSet and Board. `Line` holds a stream's people. It implements both traits by hand. It saves a `UnilevelTree` with every depth counted from the top (MLM-1234). Snapshot persistence uses `serde_json`. Go stores one snapshot per structure in `tree_snapshots` and restores it on load, replaying the events after it (UC-NET-033).

**Usage:**
```rust
// Serialize full engine state
let snapshot = serde_json::to_string(&board_set)?;
// Deserialize on recovery, then prove the result before storing it
let board_set: BoardSet = serde_json::from_str(&snapshot)?;
board_set.validate_restored()?;
```

**Notes:** Adding a non-serializable type (function pointers, file handles, runtime-only state) to any tree-layer struct breaks snapshot persistence. This is a breaking change. See design-rationale 023. Deserializing is half the recovery flow; UC-NET-021 covers the other half.

---

### UC-NET-003: Generation boundary counting via breakaway_set

**Added:** 0.x (HEU-11)
**Files:** `engine/network-engine/src/commission/generation.rs`

**Problem:** The standalone generation calculator needs to walk upward through the tree counting rank boundaries. The `count_generations_upward()` utility already does this for stairstep Walk 2 generation overrides, but its `breakaway_set` parameter is named for the stairstep context.

**Solution:** Reuse the shared upward count directly. Map boundary-rank nodes to the `breakaway_set` parameter.

Since HEU-641 there are two entry points. `count_generations_upward_instrumented` takes a snapshot map and a `&mut WalkCollector` and records a walk. `count_generations_upward` is a thin uninstrumented wrapper over it that discards the collector. Standalone generation calls the instrumented one. Stairstep Walk 2 keeps the wrapper, because design-rationale 029 excludes that traversal from provenance, so its earnings carry `walk: null`.

Threading a collector is only available to a caller inside the `network-engine` crate. UC-NET-019 carries the visibility constraint and the reason for it.

In SameRank mode the caller stamps the rank onto the walks each pass pushed, because the rank is what separates those walks in the response's total order. A pass records the collector length before walking so it knows which walks were its own. The `boundary_check` closure controls whether ineligible nodes create boundaries (`ineligible_creates_boundary` flag). For ThresholdRank mode, one boundary set serves all sources. For SameRank mode, a separate boundary set is built per unique `(rank_name, ordinal)` pair, and results are filtered to earners at exactly that ordinal. The rank name is preserved alongside the ordinal so the per-walk termination depth can resolve via `earner_max_generations` (see UC-NET-004).

**Usage:**
```rust
// ThresholdRank: one boundary set for all sources, one walk per source.
// Walk depth is the deepest configured cap (walk_depth helper); per-earner
// filtering happens after the walk (see UC-NET-004).
let boundary_set: HashSet<Uuid> = /* nodes at or above the threshold ordinal */;

let mut walks = WalkCollector::new();
let entries = count_generations_upward_instrumented(
    tree, source_id, &boundary_set, &boundary_check, walk_depth(cfg),
    empty_consumes, Some(snapshots), &mut walks,
)?;

// SameRank: per-(rank_name, ordinal) walks with exact-ordinal filtering.
// Each walk's termination depth is the per-rank cap (earner_max_generations).
for &(rank_name, ordinal) in &unique_ranks {
    let walk_max = earner_max_generations(rank_name, cfg);
    let boundary_set = /* nodes >= ordinal */;
    let first = /* walks.len(), so this pass knows which walks are its own */;
    let entries = count_generations_upward_instrumented(
        tree, source_id, &boundary_set, &check, walk_max,
        empty_consumes, Some(snapshots), &mut walks,
    )?;
    walks.stamp_rank(first, rank_name);
    let filtered = entries.into_iter().filter(|e| earner_ordinal(e) == ordinal).collect();
}
```

**Notes:** The `breakaway_set` name is a semantic mismatch documented in design-rationale 024. If a third consumer appears (HEU-288 infinity commission mode), extract a shared interface with a cleaner name. The project's three-case abstraction threshold applies. Update: a third consumer arrived in HEU-428 — `walk_multi_tier_overrides` in `engine/network-engine/src/commission/stairstep.rs` uses `count_generations_upward` with `|_| true` for boundary detection. The abstraction trigger is technically met but the semantic-mismatch payoff is muted for this consumer (its boundary set IS the breakaway set). Defer the rename until HEU-288 or a future consumer makes the rename pay. The `(rank_name, ordinal)` dedup key relies on rank ordinals being unique across the rank ladder. Go and the engine both refuse a plan whose rank ordinals repeat or do not ascend.

---

### UC-NET-004: Per-earner thresholds via filter-before-emit

**Added:** 0.x (HEU-425)
**Files:** `engine/network-engine/src/commission/generation.rs`

**Problem:** Some plans configure per-earner thresholds on a shared walk (e.g., per-rank generation depth where silver earners cap at 2 generations and diamond earners cap at 7). Repeating the walk per earner is wasteful and complicates the call graph.

**Solution:** Walk once to the deepest configured cap, then filter the emitted entries against each earner's own cap before commission emission. Two helpers cooperate:
- `earner_max_generations(rank, cfg)` returns the per-earner cap with default fallback
- `walk_depth(cfg)` returns the deepest cap any earner needs (max of default and all per-rank values)

The filter sits between the walk primitive and `emit_*_earnings`. Look up the earner's rank in the snapshot map, resolve the cap via the helper, admit entries where `entry.generation <= cap`. The filter itself is purely at the call site and this pattern did not change it.

The primitive underneath did change in HEU-641. This caller now takes `count_generations_upward_instrumented`, which additionally accepts a snapshot map and a `&mut WalkCollector`. `emit_generation_earnings` gained a `collector_id` telling it which walk these entries came from.

That id is passed rather than derived from the source. SameRank runs one traversal per rank and source, so deriving it would collapse every rank onto one walk. The output would still be well-formed, and every earning would still point at a real walk, so no test would fail.

**Usage:**
```rust
// ThresholdRank: walk once to the deepest cap, then filter per-earner
let collector_id = walks.len() as u32;
let gen_entries = count_generations_upward_instrumented(
    tree, source.source_id, &boundary_set, &boundary_check,
    walk_depth(cfg), cfg.empty_generation_consumes_number,
    Some(snapshots), &mut walks,
)?;
let filtered: Vec<_> = gen_entries.into_iter()
    .filter(|entry| {
        let rank = snapshots.get(&entry.earner_id).map(|s| s.rank.as_str()).unwrap_or("");
        entry.generation <= earner_max_generations(rank, cfg)
    })
    .collect();
emit_generation_earnings(&filtered, source, cfg, /* ... */, collector_id, &mut earnings)?;
```

**When to use this pattern:**
- The walk is shared across earners (one walk per source, not per earner)
- Per-earner thresholds vary based on earner attributes (rank, status, etc.)
- The threshold is a one-sided cap (admit if `value <= cap`), not a complex predicate

**When NOT to use this pattern:**
- The walk can be naturally partitioned by the threshold attribute (e.g., SameRank already walks per rank ordinal — thread the cap into walk termination instead, like UC-NET-003 SameRank example)
- The threshold requires walking deeper than otherwise necessary AND most earners have low caps (you'll do extra walk work for entries that get trimmed)

**Notes:** The defensive `unwrap_or("")` for missing snapshots is unreachable in current code (the boundary set is built from snapshot keys), but is forward-compatible. If an internal invariant is broken upstream, prefer `expect("...")` to fail loudly. Empty per-rank maps must produce identical results to the absent-field case — regression-guarded by `calculate_generation_empty_per_rank_map_preserves_*_behavior` tests.

---

### UC-NET-005: Bottom-up rank evaluation with accumulating descendant context

**Added:** 0.x (HEU-443), fixpoint iteration added in HEU-460
**Files:** `engine/network-engine/src/rank/evaluator.rs`, `engine/network-engine/src/rank/mod.rs`, `engine/network-engine/src/rank/predicates.rs`

**Problem:** Per-period rank evaluation needs a `DistributorCountRequirement` predicate that counts downline distributors whose evaluated rank meets a threshold (`min_rank`). The descendants haven't been evaluated yet when the ancestor is processed top-down, so the count is always zero.

**Solution:** `evaluate_ranks` iterates to a fixpoint. `iterate_to_fixpoint` re-runs evaluation passes over an accumulating `already: HashMap<Uuid, EvaluatedRank>` until a pass changes no rank. Each `evaluate_distributor` call reads descendants' computed ranks from `already` and writes its own result back. Rank evaluation is monotone, so iteration from an empty map converges to the least fixpoint — a unique result independent of pass order, including for plans with circular cross-tree ancestry. `evaluation_order_for_users` (deepest-first, max depth across trees, UUID tiebreak) is retained as a heuristic that minimizes pass count. The final HashMap is moved into a `BTreeMap<Uuid, EvaluatedRank>` so JSON serialization emits user-id keys in ascending order (NFR2).

**Usage:**
```rust
// engine-side
let result = network_engine::rank::evaluate_ranks(&plan, &trees, &inputs)?;
// result.ranks: BTreeMap<Uuid, EvaluatedRank>
//   - Qualified { rank: "silver", ordinal: 2 }
//   - Unranked, only for a plan with no ranks

// Go-side via EngineClient
result, err := client.EvaluateRanks(ctx, structures, networkengine.EvaluateRanksRequest{...})
// result.Ranks: map[string]EvaluatedRankDTO with kind-tagged JSON
```

**When to use this pattern:**
- A predicate needs to inspect already-computed values of descendants (rank, status, etc.)
- The walk order is deterministic and the function returns must be deterministic (NFR2)

**When NOT to use this pattern:**
- The predicate only inspects the user's own primitives (use a simpler top-down pass)
- The result needs to depend on ancestors' evaluations (no current predicate reads upward, so the pattern does not serve this today — but the fixpoint `already` map does hold ancestor ranks, so downward-only walking is a predicate convention, not a loop limitation)

**Notes:** The ladder-ascent semantics inside `evaluate_distributor` start at the lowest rank without evaluating it. They then iterate every higher rank in ascending ordinal and pick the highest passing one. A failed rank does NOT short-circuit. Higher ranks may still pass and be selected. This handles ladder gaps where a distributor satisfies rank N+1 but not rank N (e.g., missing a required product unique to N). The plan schema refuses an empty `min_rank` with `schema_violation`. For callers that skip the schema, `validateDistributorCountFields` in `rules.go` refuses it. The engine's `load_plan` refuses it too. That leaves `UnknownMinRank` on an empty `min_rank` as defense in depth.

The worker handler registers tree navigators only for structures that a rank above the lowest names in its `qualification.structures`. A distributor in none of those trees is not evaluated and holds the lowest rank. [Design rationale 026](../content/design-rationale/026-bottom-up-rank-evaluation.md) covers a distributor in some of them and not others. The network-engine development note "Rank Evaluation: Empty `qualification.structures`" covers what that means for tests.

Every member of those trees must have an entry in `distributors`. `evaluate_ranks` refuses a request that leaves one out. The error names the lowest missing user ID (HEU-965). `structures_above_lowest_rank` gives the set of structures. The worker handler and `evaluate_ranks` both use it.

---

### UC-NET-006: Per-leg structural rank qualification

**Added:** 0.x (HEU-444)
**Files:** `engine/network-engine/src/rank/predicates.rs`, `engine/network-engine/src/config/rank.rs`

**Problem:** A rank can require N frontline legs that each contain a qualifying node. For example "3 legs each containing a Gold distributor" or "2 legs each with a 200+ personal-volume distributor". `DistributorCountRequirement` (UC-NET-005) counts the flat downline and cannot express a per-leg structural requirement.

**Solution:** `leg_quality_meets` evaluates a `Vec<LegQualityRequirement>` against a distributor's frontline legs. A "leg" is a direct child plus that child's entire subtree. For each requirement it counts the legs whose subtree contains a node matching the requirement's `LegPredicate`. It passes only when every requirement's leg count is met, so requirements are AND-combined. Three single-responsibility functions split the work: `leg_quality_meets` does per-requirement leg counting, `leg_contains_match` scans one leg's subtree and short-circuits on the first match, and `node_matches` tests one node against `ContainsRank` or `ContainsPersonalVolume`. It is wired into `satisfies` next to `distributor_count`, and is the sibling predicate of `distributor_count_meets`.

**Usage:**
```rust
// StructureQualification.leg_quality: Vec<LegQualityRequirement>
// LegQualityRequirement { count: u16, predicate: LegPredicate }
// LegPredicate::ContainsRank { min_rank } | LegPredicate::ContainsPersonalVolume { min_personal_volume }
//
// satisfies() calls leg_quality_meets alongside distributor_count_meets.
// Both AND-combine into the structure's qualification result.
```

**When to use this pattern:**
- A rank criterion is about the shape of individual legs, not the flat downline total
- The criterion is "at least N legs that each satisfy a per-leg condition"

**Notes:** `ContainsRank` reads each node's evaluated rank from the `already` map, so it depends on UC-NET-005's fixpoint rank evaluation having populated that map. An empty `leg_quality` is an exact no-op. It makes no tree calls, which preserves pre-feature behavior (BR5). Go validation and the engine's `load_plan` both refuse a `ContainsRank` `min_rank` that is undefined or not below its own rank. `node_matches` raises `UnknownMinRank` as defense in depth. `capped_gv_meets` counts each frontline leg's CV toward group volume up to the structure's per-leg cap. It adds personal volume uncapped (HEU-960). A fraction cap is the exact decimal product of the fraction and `group_volume`, resolved to a fixed cap once per `evaluate_ranks` (HEU-966).

---

### UC-NET-007: Integer-keyed BTreeMap behind serde's Content buffer

**Added:** 0.x (HEU-428), widened 0.x (HEU-648)
**Files:** `engine/network-engine/src/serde_helpers.rs`

**Problem:** Serde buffers a tagged enum's content into an intermediate
`Content` representation, and that buffer strips `serde_json`'s
string-to-integer map-key coercion. JSON like `{"1": 0.05}` then fails to
deserialize into `BTreeMap<u8, _>`. The inner type passes its own tests in
isolation; the failure only appears at the tagged-enum boundary, with the
message `invalid type: string "1", expected u8`.

Both tagging modes reach it:

| Tagging | When it buffers |
|---|---|
| Internal (`#[serde(tag = "type")]`) | Always |
| Adjacent (`#[serde(tag = "type", content = "config")]`) | Whenever the content key arrives **before** the tag |

Adjacent tagging was originally chosen to dodge this (`engine/network-engine/src/config/mod.rs`,
`StructureConfig`) and it does help, because type-first input skips the buffer.
It is not a fix. Any sorted-key JSON emitter puts `config` before `type`
alphabetically, including `serde_json::Value`, and the buffer comes back.

**Solution:** A `deserialize_with` helper on the field that reads the map with
`String` keys first, then parses them. Three shapes live in
`engine/network-engine/src/serde_helpers.rs`:

| Helper | Field shape |
|---|---|
| `u8_keyed_map` | `BTreeMap<u8, AuthoredDec>` |
| `rank_keyed_u8_map` | `BTreeMap<String, BTreeMap<u8, AuthoredDec>>` |
| `optional_u8_keyed_map` | `Option<BTreeMap<u8, AuthoredDec>>` |

```rust
#[serde(deserialize_with = "crate::serde_helpers::u8_keyed_map")]
pub rates: BTreeMap<u8, AuthoredDec>,
```

**When to use this pattern:**
- A type owns a `BTreeMap<Int, _>` field that needs to accept JSON string keys.
- That type is reachable through any tagged enum, internal or adjacent, or
  through any other path that buffers.

**Two traps.**

`Option<T>` needs `#[serde(default, deserialize_with = "...")]`. Serde reads a
bare `Option<T>` as `None` when the key is absent, and `deserialize_with`
disables that, so without `default` the field silently becomes required.

Key spellings must stay as permissive as the rest of the stack. The schema's
`propertyNames` patterns are `^0*(...)` and Go's `validateU8MapKeys`
(`internal/config/rules.go`) uses `strconv.ParseUint`, so both accept `"01"`.
Rejecting it in Rust alone would make the worker refuse plans the validated Go
pipeline passed. The helpers accept it and reject only the genuinely ambiguous
case: two spellings of one key in the same map, where one rate would silently
win. `validateU8MapKeys` reports the same collision Go-side so the author sees
it before the engine does.

**Notes:** Discovered in HEU-428 Task 2 when restructuring `BreakawayConfig`
into an `OverrideStrategy` tagged enum. Rejected alternatives: pulling
`serde_json` into main deps (heavier surface change), a `Value`-based manual
deserialize (requires the dep), and a hand-rolled `Visitor` (verbose).

HEU-648 widened this entry. The adjacent-tagging half was missing, and the
gap was load-bearing: a `serde_json/preserve_order` dev-feature held key order
across the whole workspace so the buffer was never hit under `cargo test`. The
shipped binary never had that feature, so the test build and the shipped build
disagreed. Eight call sites now carry a helper, the feature is gone, and the
private copy of the helper that lived in `engine/network-engine/src/config/stairstep.rs` was folded into
`serde_helpers.rs`. The `deserialize_with` precedent in
`engine/network-engine/src/config/bonus.rs` is `null_as_empty`, a different
serde edge covered by UC-NET-017.

---

### UC-NET-008: Per-period rank result persistence

**Added:** v0.0.1 (HEU-445)
**Files:** `internal/networkengine/qualification_history_store.go`,
`internal/networkengine/qualification_history_store_postgres.go`,
`internal/networkengine/engine_client.go`

**Problem:** Per-period rank evaluation results need durable storage so windowed and tenure predicates can read history across periods, without changing the Rust engine's stateless wire protocol.

**Solution:** Opt-in `WithPersistence(periodID, store)` option on `EngineClient.EvaluateRanks`. Writes use DELETE-then-`pgx.CopyFrom` inside one transaction so re-evaluation completely replaces a period (BR5). PK is `(period_id, user_id)`; secondary `(user_id, period_id)` index serves multi-period reads.

**Usage:**
```go
store := networkengine.NewPostgresQualificationHistoryStore(pool)
result, err := client.EvaluateRanks(ctx, structures, req,
    networkengine.WithPersistence("2026-05", store))
```

**Notes:** The store also records the saved structure that each plan structure used. A new evaluation on another one is refused, unless the call passes `AcceptingChangedStructures()` (MLM-774). So is one with structures, when the period has ranks and its latest evaluation recorded none. "The recorded structures" in `docs/development/network-engine.md` says how to rank a period again on the structures it used. `period_id` is opaque and compared in byte order. The Postgres column pins this with `COLLATE "C"`. Callers must zero-pad so widths sort correctly. Missing rows mean "not evaluated". Rows with `rank IS NULL` hold an Unranked result, which the engine returns only for a plan with no ranks (HEU-761). On store-write failure the engine result is still returned alongside a wrapped error (NFR4: prior period rows survive). The `qualificationHistoryCopySource` is the reference adapter for future bulk-write callers in this codebase. HEU-516 added `GetByUsersAndPeriodRange`, a batched read that returns a distributor set's rows across a period range in one index-served query.

---

### UC-NET-009: Windowed and tenure rank-qualification gates

**Added:** v0.0.1 (HEU-446)
**Files:** `engine/network-engine/src/rank/predicates.rs`, `engine/network-engine/src/config/rank.rs`, `engine/network-engine/src/rank/evaluator.rs`, `internal/networkengine/history_window.go`, `internal/config/rules.go`

**Problem:** A rank can require sustained past performance, not just current-period criteria. Two shapes: "achieved >= rank R in N of the last M periods" (windowed, G2) and "held >= rank R for X consecutive periods" (tenure, G13). The current-period evaluator (UC-NET-005) only sees the current snapshot.

**Solution:** Two optional, additive gates on `RankQualification` — `window: Option<RankQualificationWindow>` and `tenure: Option<TenureRequirement>` — read a caller-supplied prior-period achieved-rank history. Go's `BuildHistoryWindow` fetches the window from the `QualificationHistoryStore` (UC-NET-008), pivots it per-distributor, and passes it into the stateless `evaluate_ranks` op as `history_window` (most-recent-first axis) plus `history`. The Rust evaluator reads both through an `EvalCtx` bundle. `windowed_meets` counts at-or-above-threshold periods in the M most-recent and passes at N; `tenure_meets` requires the X most-recent to be consecutively at-or-above. Both AND-combine with base criteria in `satisfies`.

**Usage:**
```rust
// RankQualification.window: Option<RankQualificationWindow { threshold_rank, qualifying_periods: u8, window_periods: u8 }>
// RankQualification.tenure: Option<TenureRequirement { threshold_rank, periods: u8 }>
// satisfies() AND-combines window + tenure with the structure/base criteria.
```
```go
// axis is most-recent-first (period_id DESC); BuildHistoryWindow pivots store rows to per-distributor history.
_, hist, _ := networkengine.BuildHistoryWindow(ctx, store, []uuid.UUID{u}, axis)
res, _ := client.EvaluateRanks(ctx, structures, networkengine.EvaluateRanksRequest{ /* ... */ HistoryWindow: axis, History: hist })
```

**When to use this pattern:**
- A rank gate depends on prior-period achieved rank, not just the current snapshot.
- The gate is "N of the last M" (windowed) or "X consecutive" (tenure).

**Notes:** A missing history key or an Unranked (`null`) period both count as below-threshold (BR6). An insufficient axis (shorter than the window) fails the gate (BR5). The threshold rank may be equal or higher ordinal than the current rank — unlike `min_rank`, there is no lower-only rule. Validation (N>=1, M>=1, N<=M, threshold existence) lives in Go `validateRanks`. The engine's `load_plan` also checks threshold existence. `MaxHistoryDepth` sizes the axis. The fail-loud empty-axis guard (`TimeGateWithoutHistory`, BR9) is engine-side because the Go client has no plan. Builds on UC-NET-008 (persistence). The periodic driver that generates `period_id`s is HEU-501. `BuildHistoryWindow`'s fetch is now a single bounded `GetByUsersAndPeriodRange` over the requested distributors and axis range (HEU-516), replacing the original per-period `GetByPeriod` fan-out, which fetched every distributor's row for each period and discarded all but the requested distributors'.

---

### UC-NET-010: Periodic rank-evaluation driver

**Added:** v0.0.1 (HEU-501)
**Files:** `internal/networkengine/rank_driver.go`,
`internal/networkengine/period_input_provider.go`,
`internal/period/period.go`, `internal/period/date.go`, `internal/period/zones.go`

**Problem:** Windowed and tenure gates (UC-NET-009) need per-period rank history to exist — something must evaluate and persist each period in order, supply the prior-period axis, and backfill a range, without the Rust engine (which is stateless and has no clock).

**Solution:** `RankDriver` composes the existing pieces for one period: `config.MaxHistoryDepth` sizes the axis, `period.Sequence.PriorLabels` builds the strictly-prior DESC axis, `BuildHistoryWindow` (UC-NET-008) fetches it, and `EvaluateRanks(WithPersistence)` evaluates and persists. `Backfill` loops the same call oldest-first so each period reads the rows the earlier ones just wrote. Per-period distributor inputs come from an injected `PeriodInputProvider` (the seam for a real volume/order source). The pure `internal/period` package turns a plan's `PeriodConfig` into ordered, sortable `period_id` labels, worked out from calendar dates (`period.Date`; week, semi-month, month, quarter).

**Usage:**
```go
driver, _ := networkengine.NewRankDriver(client, store, plan, provider)
// One period (the date falls anywhere inside it):
date, _ := period.ParseDate("2026-06-10")
_, _ = driver.EvaluatePeriod(ctx, structures, date)
// From a clock time, with the company's zones (UC-PLATFORM-008):
_, _ = driver.EvaluatePeriod(ctx, structures, zones.DateOf(at))
// Backfill a contiguous range of dates, oldest-first, accumulating history:
_ = driver.Backfill(ctx, structures, from, to)
```

**When to use this pattern:**
- You need to populate or backfill `qualification_history` so windowed/tenure gates have an axis to read.
- You need ordered, sortable `period_id`s from a plan's period config.

**Notes:** `EvaluatePeriod` and `Backfill` refuse a period that was ranked on another saved structure, unless the call passes `AcceptingChangedStructures()`. UC-NET-008 has the other case and the way to use the old structures. The driver normalizes nil `distributors`/`volume_sources`/`active_products` to `{}`/`[]` before the engine call. Since HEU-626 the engine reads an explicit `null` as empty on all three, so that normalization is belt and braces rather than a requirement — it only ever bound Go callers, and a non-Go client sending `null` is now fine (see UC-NET-017 and `docs/development/network-engine.md`). A no-gate plan (depth 0) sends no history axis. `Backfill` is fail-stop. The first failing period stops the run and is named. Earlier periods stay persisted. Re-running replaces them (full-replacement `SaveResult`). A retry with the same structures is safe. Evaluating a period before the plan's start is rejected (BR9). Single-plan/context assumption: `qualification_history` PK is `(period_id, user_id)` with no plan/tenant scope (multi-plan scoping is HEU-506). Builds on UC-NET-008 (persistence) and UC-NET-009 (gates).

---

### UC-NET-011: Cross-language integer width contract

**Added:** v0.0.1 (HEU-513)
**Files:** `engine/testdata/config_contract/width_manifest.json`,
`internal/config/width_contract_test.go`,
`engine/network-engine/tests/config_width_contract.rs`,
`internal/config/genfixtures_test.go`

**Problem:** The compensation-plan config contract is hand-maintained in three places — `schemas/compensation-plan.schema.json`, Go `internal/config`, and the Rust engine config. A Go `int` mirroring a Rust `u8` accepts 300, then fails deep inside the engine or truncates. Nothing caught the drift, and nothing stopped a new field from reintroducing it.

**Solution:** `width_manifest.json` is the single list of every narrow-mirror field. Each entry carries `go_type`, `rust_type`, `over_max`, and three RFC 6901 pointers — `schema_pointer` (schema), `go_pointer` (authoring shape), `engine_pointer` (post-`translateToEngine` wire shape) — so each layer mutates one field of a real payload in its own shape. Five tests read it. Go: `TestConfigContract_FieldsMatchAndRejectOverMax` (the declared Go type still matches the manifest, and `over_max` is rejected by the real two-pass decode), `TestConfigContract_SchemaMaxWithinType` (the schema's `maximum` fits the type's capacity), `TestConfigContract_NoUntypedIntFields` (package-wide AST scan — any signed int field in `internal/config` must be manifested or allow-listed with a reason), and `TestConfigContractFixturesMatchPipeline` (live `translateToEngine` output byte-equals each committed fixture). Rust: `rust_config_rejects_over_max_widths` deserializes each engine fixture pristine first, then sets one field to `over_max` and requires serde to reject.

**Usage:**
```bash
# After adding a config field that mirrors a narrow Rust type:
# 1. Add a manifest entry (or an allow_list entry with a reason). A struct the
#    manifest has not named before also goes in configStructRegistry in
#    width_contract_test.go.
# 2. Regenerate the engine fixtures:
REGEN_FIXTURES=1 go test ./internal/config/ -run TestGenerateConfigContractFixtures
# 3. Run both halves of the contract (cargo must run from engine/ — no root Cargo.toml):
go test ./internal/config/ && (cd engine && cargo test --test config_width_contract)
```

**When to use this pattern:**
- You are adding a config field that mirrors a narrow Rust type.
- A new integer field fails `TestConfigContract_NoUntypedIntFields`.

**Notes:** Completeness is enforced Go-side only — the Rust test pins known fields, and the AST scan is what stops new drift. That scan is AST-only, so a signed int hidden behind a named type (`type Depth int32`) or an embedded field slips past; catching those would need a `go/types`-based scan. Commission fields sit behind `CommissionRaw` and only decode into their typed struct during `resolveCommissions`, which is why the Go test uses the real two-pass decode — unmarshalling the plan alone never exercises them. The decode stops before business validation deliberately, so a rejection proves the field's *type* rejected the value rather than some business rule capping it. Both boundary tests fail loudly on an unresolvable pointer instead of passing vacuously. `TestConfigContractFixturesMatchPipeline` is what keeps the Rust half honest: the fixtures are only REGEN-written, never compared, so without the golden check a `translate.go` regression would desync them from real output while the Rust test read stale files and stayed green. A field with `omitempty` (e.g. `board_cycling.max_cascade_depth`) must keep a non-default value in its fixture or its `engine_pointer` will not resolve. Go struct names do not map to Rust struct names — `UnilevelCommission.CommissionableDepth` is Rust `LevelCommissionConfig.max_depth`, and `BoardCyclingConfig` lives in two Rust modules — which is why the Rust side deserializes the whole plan instead of mapping per-struct. `REGEN_FIXTURES` must be exactly `1`. The parallel scan for wire DTO fields in `wire_types.go` is not built yet (HEU-544). See `docs/development/config-types.md`.

---

### UC-NET-012: Preflight validation before an irreversible mutation

**Added:** Unreleased (HEU-534, refined HEU-566)
**Files:** `internal/networkengine/tree_loader.go`, `internal/networkengine/tree_loader_errors.go`, `internal/networkengine/tree_writer.go`, `internal/networkengine/tree_kind.go`, `internal/networkengine/writer_core_snapshot.go`

**Problem:** A tree load builds the engine from a snapshot or the event stream. A build that fails partway leaves a structure in the worker. A retry in the same worker has to drop it first.

**Solution:** Prove the input is sound before the first engine call, in two phases split by what they read. `validateTreeConfig` checks the tree type, and for a matrix the width and spillover. It reads no rows. The writer runs it while it builds the tree's shape, before it reads any row. For a tree with no version 1, the writer first checks the request's own fields. A matrix request missing a width or spillover fails there with a plain error. So does a request for another type that carries either. The engine is not called. `preflight` then checks the active rows. `validateNodes` checks empty user IDs, the nil UUID, duplicates, exactly one depth-0 root, the root's parent and position, self-references, reference existence, depth consistency, slot occupancy, and no position on a unilevel node. `orderBySponsor` proves the sponsor links hold no cycle. The writer's `build` runs `preflight` before it restores a snapshot or creates the structure. A preflight refusal is a `TreeLoadRejectedError`. The engine was never called.

**Usage:**
```go
func (c *writerCore[S, R]) build(ctx context.Context, id string, shape S, projected int64, rows R, prep *prepared) error {
	noun := c.kind.facts().noun
	if err := c.kind.checkRows(id, shape, rows); err != nil {
		return fmt.Errorf("load %s %s; nothing was appended: %w", noun, id, err)
	}
	// Restore a usable snapshot, or create the structure and replay the stream.
	...
}

func (k treeKind) checkRows(tree string, shape treeShape, rows []TreeNodeRow) error {
	return preflight(tree, shape.treeType, shape.config(), rows)
}
```

**Notes:** The pattern generalises to any external system with no undo: an engine that cannot undo a lost reply, an API without a rollback, a third party that charges on first call. Two things make it worth the duplication of engine rules in Go. First, the validation must mirror what the remote actually enforces, so it is only as good as that audit — `TestTreePersistence_PreflightRefusalLeavesTheEngineLoadable` proves the guarantee against the real worker rather than a stub, and asserts a *corrected retry succeeds*, which is the part no fake can demonstrate. Second, the mirroring drifts silently if the remote adds a rule; the Rust side keeps its own runtime checks, so preflight is a second line of defence rather than a replacement. Deliberately not covered: divergence between what the store recorded and what the remote actually did — both can be internally consistent, so no read-side validation can detect it. HEU-553 closed the write-side contract for placement, and HEU-582 closed it for matrix removal. HEU-942 made the consumer refuse a type label that disagrees with the stream's version 1. The matrix width bound (HEU-554) remains open. Related: UC-NET-013, which supplies the sponsor cycle check.

One ordering trap the split exists to avoid is an empty-input short circuit above the configuration checks. It hides configuration errors while the input stays empty. HEU-566 found two loads that returned nil on a zero-row tree. One was a matrix load with no width and spillover. The other named an unsupported type. Configuration describes the structure, not its contents. Its validity never depends on row count. The writer validates the shape before it reads any row. Preflight passes an empty set.

---

### UC-NET-013: Naming a sponsor cycle in stored rows

**Added:** Unreleased (HEU-534, HEU-561, MLM-1277)
**Files:** `internal/networkengine/tree_loader.go`

**Problem:** A tree whose sponsor links form a cycle is bad data, and a load has to refuse it before the first engine call. The refusal has to name the members on the cycle.

**Solution:** Kahn's algorithm over a min-heap. `orderBySponsor` makes each non-root node wait on its sponsor, seeds the heap with the nodes that wait on nobody, and pops in `(depth, enrolled_at, user_id)` order so the result is the same however the store broke ties. If nodes remain, `cycleError` walks from one of them to a concrete cycle and names it.

**Usage:**
```go
if _, err := orderBySponsor(treeID, nodes); err != nil {
    return err // names a real cycle, e.g. "z1 -> z2 -> z1"
}
```

**Notes:** Three non-obvious parts. Parent links must **not** count. A legal tree can loop through a mix of parent and sponsor links, and counting both refuses it. The root's stored sponsor must **not** count either. The engine's `place_root` step takes no sponsor. Counting it makes the root wait on a member it sponsors, which rejects the whole tree as a cycle. And when reporting a cycle, do not print the stuck set: it is the cycle members *plus everything blocked behind them*, and the blocked nodes usually dominate, so any prefix names only bystanders. Walk to an actual cycle instead — every stuck node's sponsor is itself stuck, so following sponsors from any stuck node closes a loop within `len(stuck)` steps, in O(n) and without a DFS. Related: UC-NET-012, which supplies the validation half and guarantees the preconditions this relies on.

---
### UC-NET-014: Pre-projection event gate with database backstop

**Added:** Unreleased (HEU-553), redelivery discriminator moved to the store layer in HEU-576, root uniqueness in HEU-810, type match in HEU-942, ID check in HEU-933
**Files:** `internal/networkengine/tree_consumer.go`, `internal/networkengine/tree_store.go` (`ErrNodeAlreadyProjected`, `ErrActiveUserConflict`, `ErrSlotConflict`, `ErrRootConflict`), `internal/networkengine/tree_store_postgres.go` (`insertNode`, `ProjectInsert`), `internal/networkengine/tree_store_memory.go` (`insertNode`, `ProjectInsert`), `migrations/000004_add_tree_nodes_slot_unique.up.sql`, `migrations/000006_add_tree_nodes_root_unique.up.sql`, `internal/networkengine/tree_events.go` (`checkNodePlacedShape`, `checkNodePlacedOnStream`, `checkNodesChangedShape`, `checkChangeStep`, `checkCanonicalID`, `checkRootAddedIDs`, `checkNodePlacedIDs`)

**Problem:** A projection consumer writes one event into two targets, the engine and then the adjacency store. An event that cannot be applied faithfully must not land in either. A stored row the engine never honored is silent divergence, and some malformed rows make reload preflight refuse the whole tree. Per-event validation cannot see races between events, and redelivering an already-stored event must stay distinguishable from corruption.

**Solution:** Three layers. A gate at the top of the handler rejects everything checkable from the payload and the shape the stream records at version 1. It runs before either projection. A rejected event leaves no trace outside the EventStore. It checks stream identity, canonical user, parent and sponsor IDs (HEU-933), a known `tree_type` that matches the recorded one (HEU-942), and per-type position rules. A `tree.nodes_changed` must carry the recorded `tree_type`. The consumer refuses every `tree.node_removed`. Partial unique indexes arbitrate what the gate cannot see. `idx_tree_nodes_tree_parent_position_active` (migration 000004) resolves two events claiming one slot. `idx_tree_nodes_tree_root_active` (migration 000006) resolves two claiming to root one tree. Both resolve at the insert, loudly, with the store still reloadable. A root is outside the slot index. That index covers only rows carrying a position. That is why the root needed its own index. The insert names the primary key as its `ON CONFLICT` arbiter and does nothing on a match. A row already carrying this event's id is skipped and reported rather than raising. A row conflicting only on one of the partial unique indexes raises. The layers do not make the two projections atomic. The engine call comes first and is never retried. The store write follows it. A store failure after the engine call leaves the store one event behind its stream. The next write or tree load rebuilds the engine and redelivers that event (UC-NET-030).

**Notes:** Distinct from UC-NET-012, which preflights an irreversible bulk replay. Here each event is individually recoverable. So the gate stays thin. It checks only rules that the payload and the recorded shape can answer. The database owns cross-event races. The gate does not yet check the matrix width bound (HEU-554). The u8 ceiling is gated. The width..255 band is the documented residual. A placement whose store insert finds a row already carrying its event ID succeeds only when that row is the user's active row. Otherwise the consumer refuses it with `ErrReplayedPlacement`. That check runs after the engine call. An event below the projected version is refused before the engine call (UC-NET-029). Catch-up redelivers only the stream's last event, and only when it is one past the projected version (UC-NET-030). `MemoryTreeStore` mirrors all four constraints and checks the row id in its own pass. That makes the discriminator unit-testable against the double. The two stores do not agree on which constraint they name when several are violated at once (HEU-794).

---

### UC-NET-015: Immutable run registry with a visibility-flip results store

**Added:** v0.0.1 (HEU-555)
**Files:** `internal/networkengine/commission_run_store.go`,
`internal/networkengine/commission_run_store_postgres.go`,
`internal/networkengine/commission_run_store_memory.go`,
`migrations/000005_create_commission_tables.up.sql`

**Problem:** A batch job produces up to a million rows per period. The rows must be an audit record retained for years, a re-run must not destroy the prior one, and readers must never see a half-written batch. Holding a million-row write inside one transaction readers can see is not viable.

**Solution:** Split the run's *status* from its *rows*. A `commission_runs` row carries mutable status (`running` → `complete` → `voided`) and `superseded_by`; `commission_results` rows carry `run_id`. Completion is the visibility flip: `GetLiveResults` returns rows only for a completed, non-voided run, so the bulk write happens against a `running` run outside any replacement transaction and becomes visible atomically via one status update. Re-running calls `ReplaceRun`, which voids the old run and opens its replacement in one transaction — lock, void, insert, link, in that order, because the partial unique index forbids inserting before the void and the foreign key forbids linking before the insert. Writes replace per `(run_id, plan_structure_id)`, so a retry after an uncertain commit leaves one copy. A run also records which saved structure served each plan structure (UC-NET-053). A rerun on another saved structure is refused until the caller accepts it.

**Usage:**
```go
store := networkengine.NewPostgresCommissionRunStore(pool)
in := networkengine.RunInputs{
    PlanHash:   planHash, // from networkengine.PlanHash
    Structures: set,      // from PlanResolution.ForRun
    Carry:      carry,    // from networkengine.PlanCarry
}
runID, _ := store.CreateRun(ctx, "2026-01", in)
_ = store.SaveResults(ctx, runID, teamBonusID, rows) // invisible so far
_ = store.CompleteRun(ctx, runID, carryForward)      // now live
live, _ := store.GetLiveResults(ctx, "2026-01")

// Re-run the period. The old run is voided, not deleted, and keeps its results.
// again is a RunInputs whose set comes from ResolveRecorded (UC-NET-053).
newID, _ := store.ReplaceRun(ctx, runID, again)
```

**When to use this pattern:**
- A batch write too large to hold inside a transaction readers can see.
- Results that must be superseded without being destroyed.
- A re-run whose partial output must never be visible.

**Notes:** One active run per period comes from a period lock and a check. A partial unique index on `(period_id) WHERE status <> 'voided'` backs them up. The same-period rule for `superseded_by` is a composite foreign key against `UNIQUE (id, period_id)` — it does not need a trigger. Voiding preserves `completed_at` and `carry_forward`, which is why the completion CHECK is one-directional: a biconditional would make complete → voided impossible without erasing the audit fact the row exists to hold. Audit timestamps use `clock_timestamp()`, not `now()`, which is stamped at BEGIN and can predate a lock wait. Both implementations run one shared behavioral suite; see `docs/development/postgres-stores.md` for the Go/Postgres seams that suite exists to catch. HEU-576 built a second one, `runTreeStoreSuite` in `internal/networkengine/tree_store_suite_test.go`. The shared-suite rule for every memory/Postgres store pair is in the "Pair the implementations through one suite" section of `docs/development/postgres-stores.md`. The store has no production caller until HEU-592. HEU-595 adds `ListRuns` for walking the supersede chain, and HEU-596 owns the read-path paging contract.

---

### UC-NET-016: Removing a wire field without a red interval

**Added:** v0.0.2 (HEU-583), applied to board plan in HEU-603
**Files:** `engine/network-engine-worker/tests/worker_integration.rs` (`calculate_streamline_ignores_request_scoped_config`, `board_calculate_ignores_request_scoped_config`, `board_calculate_ignores_malformed_request_config`, `board_calculate_rejects_legacy_shape_without_structure`), `internal/networkengine/engine_client_test.go` (`TestEngineClient_CalculateStreamline_MockParams`, `TestEngineClient_CalculateBoardCommissions_MockParams`)

**Problem:** Deleting a field from an NDJSON request is a breaking change across two languages. Doing it in one commit leaves every intermediate commit red for one side or the other, and a caller still sending the field silently gets a different answer with nothing to catch it.

**Solution:** Three ordered steps. They rely on the worker's request params not setting `#[serde(deny_unknown_fields)]`. An extra param is ignored unless the handler refuses it by name, as `create_board_plan` does with `config`.

1. Migrate every caller to the new source **first**, leaving the old field in place. Both suites stay green against the unchanged worker.
2. Flip the handler to read from the new source. Callers still sending the old field are silently ignored, and unchanged expected results are what prove the migration was behavior-preserving.
3. Delete the field and its now-orphaned types.

This inverts the obvious order. HEU-583's plan deliberately deviated from its own design's delivery phases to get it, on two verified facts: no `deny_unknown_fields` anywhere, and `setup`/`setup_raw` mutual exclusivity in the contract harness.

**Guarding it:** one test sends the *legacy* wire shape with a hostile value and asserts the payout still comes from the new source. Make the two halves of the payload differ deliberately:

- a **valid** old-shaped field catches "re-added and honored" — the calculation pays the hostile value.
- a **deliberately malformed** one catches "re-added at all" — it fails deserialization before anything reads it, which is the leading indicator, since a field usually reappears unused before something wires it up.

Without that test, reintroducing the field leaves the entire suite green. Verified by mutation: re-adding the field and preferring it failed exactly one test out of seventy.

**When to use this pattern:** any handler still taking request-scoped config. Both handlers that were on the wrong side of it have moved — `calculate_streamline` in HEU-583, `board_calculate_commissions` in HEU-603. The other five commission handlers never carried request config. `handle_create_board_plan` was the same shape, though it is not a commission handler. It took config off the request and never validated it. It now refuses config (MLM-607).

One asymmetry showed up on the board application. Streamline carried two legacy fields, so a single request could hold a valid-hostile value in one and a malformed value in the other. Board carried only `config`, and one field cannot be both at once, so the two halves of the guard became two tests instead of one request. Count the legacy fields before assuming one test covers both halves.

**Notes:** The silence that makes the migration safe is also unobservable — nothing reports that a caller sent an ignored field. HEU-613 covers that. Do not add `deny_unknown_fields` until callers have migrated, or the red interval this pattern avoids comes straight back.

---

### UC-NET-017: Reading a nil caller collection as empty

**Added:** Unreleased (HEU-626)
**Files:** `engine/network-engine/src/serde_helpers.rs` (`null_as_empty`, `null_as_empty_unique_uuid_keys`, `optional_unique_uuid_keys`), `engine/network-engine-worker/src/handlers/commission.rs`, `engine/network-engine-worker/src/handlers/streamline.rs`, `engine/network-engine-worker/src/handlers/board_plan.rs`, `engine/network-engine/src/rank/types.rs`, `internal/networkengine/engine_client_test.go` (the `_NilCollections` tests), `engine/network-engine-worker/src/main.rs` (`every_member_keyed_map_refuses_one_member_named_by_two_keys`)

**Problem:** A nil Go map or slice marshals to JSON `null`, not `{}` or `[]`. On the Rust side `#[serde(default)]` covers an *absent* key; it does not cover a key present with a null value. So a caller that leaves a collection unset sends the one shape neither plain serde path accepts, and the whole request dies with `INVALID_PARAMS`.

The trap is that the failing call is usually the *natural* one — a first period with no prior counts, a period with no volume events, a plan with no history. It also only shows up from clients you do not control, which is why it sat unnoticed. The rank driver normalized nils away explicitly, so its caller could never send one; the commission methods have no non-test caller yet, so nothing exercised the shape at all.

**Solution:** One helper, applied by requiredness. `null_as_empty` deserializes through `Option<T>` and unwraps to `T::default()`, which widens null and nothing else.

| The field is | Attribute | Absent | Null |
|---|---|---|---|
| Required | `#[serde(deserialize_with = "null_as_empty")]` | error | empty |
| Optional | `#[serde(default, deserialize_with = "null_as_empty")]` | empty | empty |

The required row is the point. Widening null must not quietly widen absent, or a caller who forgets a field is paid zero instead of being told. Guard both halves, one absence test per required field — a single guard still passes if someone adds `default` to the other field.

**Usage:**

```rust
use network_engine::serde_helpers::null_as_empty;

// Required: absent stays a loud INVALID_PARAMS.
#[serde(deserialize_with = "null_as_empty")]
volume: Vec<VolumeSource>,

// Optional: absent and null both mean empty.
#[serde(default, deserialize_with = "null_as_empty")]
history_window: Vec<String>,
```

**Notes:** The reason this is catalogued rather than left in the dev guide: the repo grew **two** independently written copies of this helper before anyone noticed — `deserialize_null_default` in `engine/network-engine/src/config/`, then `null_as_default` added to `engine/network-engine-worker/src/handlers/board_plan.rs` by HEU-603, which did the identical job. One helper, one name, one place.

The `T: Default` widening is the caveat. On a collection, `default` reads as "empty", which is what it is for. On a numeric field it would silently produce `0` — the name is chosen so that misuse reads wrong at the call site.

Do not reach for Go's `omitempty` on a required field to solve this. On its own it breaks the call: when the collection is empty the key vanishes, and a required field has no `default` to fall back on. Adding `default` to fix that is the actual hazard — a dropped field becomes indistinguishable from an empty one, which on a money path pays zero.

Widening `snapshots: null` to empty does not open a silent-zero path of its own. Since HEU-731 every calculator that takes a tree refuses a request unless every distributor it requires has a snapshot. For most structures that is each tree node. For binary it is the owner of each position. That check runs before any walk, so absence cannot reach an active-leg count, a group volume or a generation boundary set. The per-source checks described next and the walk's upline check stay in the code as defense in depth.

Those per-source checks reject volume naming a source with no snapshot. `walk::validate_source` does this for the level-based walks. `binary.rs` does it for pairing. It resolves the owner first and reports that UUID instead. Streamline runs the same rejection a second time, over all volume, before any stream is walked. Its per-stream filter would otherwise drop a source no walk reaches.

HEU-632 tracks two fields that still refuse null. One is `history`'s inner per-period map. A null there has no defined meaning. Absent-key and `Some(None)` are the two documented states. The other is `cycle_events[].new_boards`.

A map keyed by member or position ID has one more hazard. Two keys can name one UUID, repeated or spelled differently, and a derived map keeps the last of them. `null_as_empty_unique_uuid_keys` reads null the same way as `null_as_empty` and refuses that second key. Every member-keyed or position-keyed map in a pay or rank request uses it, except binary pairing's `ownership` (MLM-1271, MLM-1365). `ownership` uses `optional_unique_uuid_keys`, which refuses the same second key and reads null as `None`.

Cross-reference UC-NET-007, the other `deserialize_with` serde-edge entry, and `docs/development/network-engine.md` for the fuller treatment including the Go-side wire assertions.

---

### UC-NET-018: Telling an absent JSON key from an explicit null

**Added:** Unreleased (HEU-640)
**Files:** `internal/networkengine/engine_client.go` (`pingResult`, `carriesVersionKey`, `renderForError`, `Ping`, `ErrProtocolVersionAbsent`, `ErrProtocolVersionUnreadable`), `internal/networkengine/engine_client_test.go` (the ping rejection tests)

**Problem:** The client refuses a worker that does not report a protocol version. Two different workers reach that outcome and they need two different remedies. An old worker answers `ping` with the bare string `"pong"` and has to be rebuilt. A worker that sends `{"protocol_version": null}`, or a value that will not decode, is reporting something the client cannot read.

Decoding alone cannot separate them. `encoding/json` leaves a pointer field nil for an absent key and for an explicit `null` alike. Both arrive at the same nil, so the error message would have to guess which one happened.

**Solution:** Decode for the happy path. Inspect the raw bytes only to choose the error.

`pingResult.ProtocolVersion` is a `*int` rather than an `int`. That separates "no version" from a worker claiming version 0, which a plain `int` collapses into one.

When the pointer is nil, `carriesVersionKey` re-unmarshals the payload into `map[string]json.RawMessage` and asks whether the key is there at all, whatever its value decodes to. Present means unreadable. Absent means versionless. Each branch gets its own message naming its own fix.

The key match uses `strings.EqualFold` because `encoding/json` matches field tags case-insensitively. The diagnosing path has to agree with the accepting path about what counts as a version key. Otherwise a worker sending `Protocol_Version` is told it sent no version, when the decoder would have accepted it.

**Usage:**

```go
version, err := client.Ping(ctx)
if err == nil {
    // Worker is reachable and reports a version this client can read.
    return version, nil
}
switch {
case errors.Is(err, networkengine.ErrProtocolVersionAbsent):
    // Worker reported no version at all. It predates the field; rebuild it.
case errors.Is(err, networkengine.ErrProtocolVersionUnreadable):
    // Worker sent the key with a value this client cannot read.
default:
    // Transport or worker failure, unrelated to versioning.
}
```

**Notes:** Quoting the payload back is what makes the message actionable, and it is also the risk. The response is wire data and otherwise unbounded, so `renderForError` caps it. The cap is a byte count and the payload may hold multi-byte runes, so the cut can land mid-rune. `strings.ToValidUTF8` drops the partial rune, which keeps the text readable wherever it is logged. An empty payload renders as a quoted empty string rather than nothing, so the message never trails off. The two causes are also matchable without reading the text. `ErrProtocolVersionAbsent` and `ErrProtocolVersionUnreadable` are the sentinels, and `%w` records each one, so `errors.Is` tells them apart. The format string still renders the payload, so the message a reader sees is unchanged.

Related serde and JSON edge entries: UC-NET-007 covers a Rust-side decode edge, and UC-NET-017 covers null versus absent on the Rust side of this same wire. This entry is the Go side of that distinction, reached for the opposite reason. UC-NET-017 widens null to empty so a call can succeed. This one keeps null and absent apart so a failure can say which it was.

---

### UC-NET-019: Walk collection through a caller-owned collector

**Added:** Unreleased (HEU-641, documented in HEU-690)
**Files:** `engine/network-engine/src/commission/walk_collector.rs` (`WalkCollector`), `engine/network-engine/src/commission/walk.rs` (`walk_level_commissions`, `LevelWalkConfig`), `engine/network-engine/src/commission/generation.rs` (`count_generations_upward`, `count_generations_upward_instrumented`, `emit_generation_earnings`), `engine/network-engine/src/commission/walk_order.rs` (`assemble`, `assign_indexes`), `engine/network-engine/src/commission/types.rs` (`Walk`, `WalkStep`, `WalkStop`, `CommissionCalculationResult`), and the five calculators that thread a collector: `engine/network-engine/src/commission/unilevel.rs`, `engine/network-engine/src/commission/matrix.rs`, `engine/network-engine/src/commission/stairstep.rs`, `engine/network-engine/src/commission/generation.rs`, `engine/network-engine/src/commission/streamline.rs`

**Problem:** The five commission calculators have to return a record of every traversal alongside their earnings, and every walk index in a response has to come out the same on a second run over identical input.

**Solution:** A traversal takes a caller-supplied `walks: &mut WalkCollector` and appends to it. It keeps whatever it already returned. `walk_level_commissions` still returns earnings, `count_generations_upward_instrumented` still returns generation entries.

An out-parameter is the less idiomatic choice and it was taken on purpose. `emit_generation_earnings` in `generation.rs` already accumulates into a caller-supplied `Vec`. Matching the convention that was there beat adding a second one.

The collector holds the result to its size limits. A step or record over a limit is an error. The calculator returns that error in place of a result. It counts across every traversal it is handed, so the limits cover the whole response. Design-rationale 029 gives the numbers.

The collector belongs to the calculator, not to the traversal, so one calculator can accumulate across several calls. Stairstep calls once per volume source. Streamline calls once per stream. Generation in SameRank mode calls once per rank and source, and records the collector length first so it knows which walks that pass pushed.

A pushed walk carries a collector id in `Walk::index`, not its final index. The real index does not exist yet, because it depends on every other walk in the response.

`walk_order::assemble` is the single assembly point. All five calculators end in it. It sorts the walks into the total order, overwrites each `index`, remaps every earning's collector id to the index its walk now has, sorts the earnings, and attaches the plan identity. Doing any of that per-calculator is what would let one of them take an index from emission order.

`count_generations_upward` needed a wrapper split rather than a signature change. The public function delegates to `count_generations_upward_instrumented` and throws the collector away.

The reason for the split is the snapshot map, not the collector. Without snapshots there is no rank to put in a step's `earner_rank`, and the wrapper's callers have no reason to supply one.

Two stairstep Walk 2 call sites use the uninstrumented wrapper deliberately, because design-rationale 029 excludes that traversal from provenance. Its earnings carry `walk: null`, which is a recorded absence rather than a missing field. The test `stairstep_walk_two_earnings_carry_null_walk` asserts that no Walk 2 path emits a walk.

**Usage:**
```rust
// The calculator owns the collector and threads it through every traversal
// it runs. The traversal's return value is unchanged by instrumentation.
let mut walks = WalkCollector::new();
let earnings = walk::walk_level_commissions(
    tree, &config, &eligibility_cache, snapshots, volume,
    |_| false,
    &mut walks,
)?;

// One assembly point. Index assignment and the earning remap happen here,
// never in the calculator.
Ok(walk_order::assemble(
    earnings, walks.into_walks(), volume, &rank_ordinals, plan_identity, minor_units,
))
```

```rust
// Reading the result. An earning's `walk` indexes `result.walks`; None is
// the recorded gap, not a lookup failure.
for earning in &result.earnings {
    match earning.walk {
        Some(index) => audit(&result.walks[index as usize]),
        None => note_uninstrumented(earning),
    }
}
```

**Notes:** Two things about a `Walk` read the opposite way round from the obvious one.

`stopped_at` names the node the walk did not visit. It is the ancestor the traversal was about to process when it stopped, so it never appears in `steps`. A reader joining the two finds nothing, and that is the correct result rather than a gap.

`steps` is the consumed subset of the path, not the ordered node list. Nodes skipped by compression or pass-up never advance the counter and are absent. Do not read `steps` as the full traversal.

`stopped_at` is absent for `root_reached` and present for the other three stops, since only those have a node that caused them.

A traversal does not always push a walk. `count_generations_upward_instrumented` emits none when the upline lookup fails, because a traversal that never reached a root cannot honestly report any of the four stops. That arm returns no entries either, so no earning is left holding a collector id no walk carries. HEU-681 owns the underlying defect.

`count_generations_upward_instrumented`, `walk`, `walk_collector` and `walk_order` are all crate-internal. The `pub` wrapper is the only entry point reachable from outside `network-engine`, so threading a collector is a choice available only to a caller inside the crate.

Call-site detail for the generation calculators lives in UC-NET-003 and UC-NET-004. This entry covers the shape they share.

---

### UC-NET-020: Rebuilding a narrow-mirror list from the Rust side

**Added:** Unreleased (HEU-606)
**Files:** `internal/networkengine/wire_types_width_test.go`,
`internal/networkengine/wire_types.go`

**Problem:** `TestWireTypesNarrowMirrors` pins wire DTO widths against a
hand-written list. The list was built by searching Go for narrowly-typed fields.
That search finds only fields that are still narrow. A mirror that had already
widened to `int` was invisible to the method meant to catch it.

The list read as complete while 18 rows were missing. Fourteen of those pinned
fields the search could not have found. They had already widened. The
other four were still narrow and had simply never been added. Only the first
group is evidence about the method.

**Solution:** Build the list from the reference side. Walk the narrow fields of
the Rust wire types and pair each one with its Go counterpart. Do not walk Go
and ask which fields look narrow. Fields the pairing shows as
widened get narrowed first, then pinned.

Rust `usize` is the case to exclude deliberately. Go `int` is the correct mirror
for it. `position`, `child_count`, `member_count`, `filled_count`,
`total_positions`, `filled_positions` and `volume_index` are not drift. Sorting
those out is most of the work. Getting it wrong in the other direction narrows
a field that was already right.

**Verifying it:** widen each pinned field and confirm that row's subtest fails.
A row that still passes is pinning nothing. Sweep every row rather than
sampling. That is what makes the guard's coverage a measurement instead of an
assumption.

Separate a build failure from a test failure. Both print `FAIL`. A mutation
that breaks a caller never runs the test at all. Counting it as caught
overstates what was measured. That case is not a pass and not a defect.
It means the compiler guards that field too. This mutation cannot reach the
row.

When a row comes back that way, retry it with a target type that keeps the
callers compiling instead of `int`. How many rows land there is a property of
the target you pick, not of the table. Three passes over this same table with
different targets reported seven, five and four. Do not quote a number for it.
Read the row names the script prints.

Run from the repo root, on a clean tree. Interrupting the loop leaves the file
mutated.

```bash
F=internal/networkengine/wire_types.go
T=$(mktemp -d)

# Scope the edit to one struct block. A file-wide regex hits the wrong field
# when two structs share a field name, as EngineNode and EnginePosition both
# do with Depth.
cat > "$T/widen.py" <<'PY'
import re, sys
p, struct, field, newtype = sys.argv[1:5]
lines = open(p).read().split('\n')
s = next(i for i, l in enumerate(lines) if l.startswith(f'type {struct} struct {{'))
e = next(i for i in range(s + 1, len(lines)) if lines[i] == '}')
for i in range(s + 1, e):
    m = re.match(r'^(\t' + re.escape(field) + r'\s+)(\S+)(.*)$', lines[i])
    if m:
        lines[i] = m.group(1) + newtype + m.group(3)
        open(p, 'w').write('\n'.join(lines))
        sys.exit(0)
sys.exit(f'{struct}.{field} not found')
PY

go test ./internal/networkengine/ -run TestWireTypesNarrowMirrors -v > "$T/base.txt" 2>&1 \
  || { cat "$T/base.txt"; echo "baseline is not green, aborting"; exit 1; }
awk '/--- PASS: TestWireTypesNarrowMirrors\// {sub(/^.*TestWireTypesNarrowMirrors\//, ""); print $1}' "$T/base.txt" > "$T/rows.txt"
[ -s "$T/rows.txt" ] || { echo "no rows collected, aborting"; exit 1; }
echo "sweeping $(wc -l < "$T/rows.txt") rows"

while read -r row; do
  python3 "$T/widen.py" "$F" "${row%%.*}" "${row#*.}" int || { echo "MUTATE FAILED: $row"; continue; }
  out=$(go test ./internal/networkengine/ -run "TestWireTypesNarrowMirrors/$row" 2>&1)
  if   echo "$out" | grep -q 'build failed'; then echo "COMPILER CAUGHT IT, row unproven: $row"
  elif echo "$out" | grep -q FAIL;           then :   # the row did its job
  else                                            echo "NOT PINNED: $row"
  fi
  git checkout -- "$F"
done < "$T/rows.txt"
rm -rf "$T"
```

A `NOT PINNED` line is a defect. A `COMPILER CAUGHT IT` line is not. It
means that row is still unmeasured.

The pairing covers DTO struct fields. A narrow Rust wire field whose Go
counterpart is a function parameter is not reachable this way, and several
exist. Sweeping the struct file alone reports a list that reads complete and
is not.

**When to use this pattern:**
- A hand-maintained list is supposed to enumerate everything of some kind.
- The method that built it cannot observe the failure it exists to catch.

**Notes:** The search direction is the whole point. A count taken over the wrong
population looks identical to a complete one. The AST drift scan (HEU-544)
removes the hand-maintained list and is the longer-term answer. This pattern is
what to do until then. Use it for any list a scan does not cover. The config side
solves the same problem with a manifest rather than a scan. That is UC-NET-011.

---

### UC-NET-021: Validate a restored structure before storing it

**Added:** 0.x (HEU-706)
**Files:** `engine/network-engine/src/snapshot.rs`, `engine/network-engine-worker/src/handlers/snapshot.rs`

**Problem:** A restore request carries a whole engine built by the caller. Deserializing proves the shape parses. It proves nothing about whether the stored indexes point at anything real.

**Solution:** Each restorable type exposes `validate_restored()`, returning `SnapshotConsistencyError`. The handler calls it between deserializing and storing, and reports a failure as `INCONSISTENT_SNAPSHOT`. A payload that never deserializes still reports `INVALID_PARAMS`, so a caller can tell a malformed message from a self-contradicting one. Before deserializing unilevel, binary or matrix data, the handler refuses with `INVALID_PARAMS` a top-level key the named type lacks and another of those types has (HEU-1111). For every structure type, it refuses with `INVALID_PARAMS` data sent as a JSON array instead of an object (MLM-1148). Serde's derived structs would read the array as the fields in order.

**Usage:**
```rust
let engine: StreamlineEngine = serde_json::from_str(params.data.get())?;
engine.validate_restored()?;
state.trees.insert(name, TreeInstance::Streamline(engine));
```

`params.data` is a `Box<RawValue>`, not a `Value`. Do not reach for
`from_value` here. Building the `Value` costs a full tree for a large snapshot. It also collapses
duplicate keys, which the protocol rejects. HEU-743 changed this call.

**Notes:** Read the docblock on the arm you are calling. It states what that arm proves, and the arms differ. Two failures shaped this. A validator that rejects what the crate itself produces is worse than the gap it closes, so a check that looks obviously right is worth testing against real engine output first. And a check that reads as complete while covering one direction is the failure mode HEU-750 exists to close. The arena refuses a root that has a sponsor (HEU-916). It refuses a tombstone the free list does not name (HEU-1126). It refuses a live non-root with no sponsor (MLM-1288). Board plan has no arena root. None of the three reaches it. Streamline also refuses a stream its owner's `stream_owners` list omits (MLM-1291). It refuses a person whose sponsor inside a stream is not the person directly above them (MLM-1234). It refuses an owner who is not their stream's top member. It refuses a person who sits below the top in two streams. It refuses a true-sponsor record that names a non-member, a self-sponsor or a cycle. It refuses an empty or nil-keyed `stream_owners` entry. It refuses an empty stream with no owner. It refuses a stream bottom that has children (MLM-1265, MLM-1296). It refuses a member with two children in one stream (MLM-1294). It refuses a `user_streams` or `stream_owners` list that does not strictly ascend. It refuses a below-the-top seat that is not first in its member's list. It refuses a frozen stream with no owner (MLM-1301). It refuses a next stream ID of 0 and a stream whose ID is 0 (MLM-1234). A snapshot with a `config` key is refused while it is read (MLM-1234). Restore does not check three streamline rules that Go keeps. The development guide lists them, under "What `validate_restored` Still Does Not Check".

---

### UC-NET-022: Move JSON across the seam without building a `Value`

**Added:** 0.x (HEU-743)
**Files:** `engine/network-engine-worker/src/protocol.rs`, `engine/network-engine-worker/src/handlers/snapshot.rs`

**Problem:** A `serde_json::Value` built on the way to or from the wire is a second copy of the payload, in the shape that costs most. It is `BTreeMap`-backed. Every object key carries tree overhead the typed struct does not. On a 170 MiB response the tree cost 1.5 GiB.

**Solution:** Neither direction goes through `Value`. Outbound, `Response::success` is generic over the result. It serializes the result once into a `Box<RawValue>`. Each handler's own `Serialize` then writes the wire bytes. Inbound, a params field typed `Box<RawValue>` captures the payload's bytes. The handler deserializes straight from them.

**Usage:**
```rust
// Outbound: the handler hands over its typed result, nothing else.
Response::success(request.id.clone(), &result)

// Inbound: capture the bytes, deserialize from them.
struct Params {
    data: Box<serde_json::value::RawValue>,
}
let tree: UnilevelTree = serde_json::from_str(params.data.get())?;
```

**When to use this pattern:**
- A payload crosses the process boundary. Nothing in between needs to inspect it.
- The payload can be large, or is a whole engine or tree.

**Notes:** Three things to know before reaching for it.

A `RawValue` cannot nest inside a `json!` literal, because `json!` builds a `Value`. Only a `Value` nests in one. Declare a small struct instead.

Never put `#[serde(flatten)]` on a `RawValue` field. It emits serde_json's private marker as an object key rather than the raw JSON. It does that silently rather than erroring. A `RawValue` inside a flattened struct is fine. The field itself is not.

Dropping the `Value` changes behaviour, not just cost. `Value` sorts object keys and collapses duplicate ones. Removing it makes key order follow the struct or the map. It also makes a duplicate struct field an error instead of last-wins. Both are wire-observable. HEU-743 moved the protocol version for the second.

---

### UC-NET-023: Repair inbound edges before tombstoning a node

**Status:** Deprecated. MLM-1234 removed the code this entry describes. Nothing in the engine replaces it. Go plans the repair (UC-NET-040, UC-NET-051).
**Added:** Unreleased (HEU-766)
**Files:** `engine/network-engine/src/tree/arena.rs` (`surviving_sponsor`, `surviving_recruits`, `check_sponsored_removable`, `reparent_sponsored`), `engine/network-engine/src/tree/node.rs` (`Responsored`), `engine/network-engine/src/tree/error.rs` (`SponsorlessWithRecruits`, `SponsorCycle`), `engine/network-engine/src/tree/unilevel.rs`

**Problem:** A tombstone clears a slot. Every edge pointing *out* of the dying node goes with it, and those are easy to see because they are fields on the node being removed. Edges pointing *in* are not, because they live on other nodes. Each removal path dropped the dying node from its own sponsor's list and walked nothing else, so every recruit it had kept an index into a slot about to be cleared.

The reason a later validator cannot fix it: the arena's free list hands a cleared slot to the next arrival. Once that happens the stale index names a live node, and no property distinguishes it from an edge someone meant. The information needed to repair it exists only at removal.

**Solution:** Two phases. `check_sponsored_removable` runs before any mutation and can refuse. `reparent_sponsored` runs after the node is unlinked from its parent and its sponsor, and before it is tombstoned.

`check_sponsored_removable` takes a set of dying nodes. Every caller outside tests passes a single node. For each dying node it collects the recruits that outlive the removal, then walks up the sponsor chain past any other node in the set. No survivor in that chain means the recruits would be orphaned, so the removal is refused rather than half-applied.

`reparent_sponsored` then builds the full plan of `(node, recruits, new sponsor)` and applies it. Planning before mutating is what makes the walk safe: a chain read while the same chain is being rewritten gives a different answer depending on visit order.

Two guards the walk needs and does not get for free:

- The upward walk is bounded by the arena's slot count. A chain longer than that has revisited a node, which is a cycle, and it reports `SponsorCycle` rather than looping.
- A target that is itself one of the recruits being moved would end up sponsoring itself. Checked in the precondition, so the removal is refused before it writes anything.

**Notes:** The refusal is the part to get right. A node with no surviving sponsor and *no* recruits must still be removable, or correct removals start failing. Only the combination of surviving recruits and no surviving sponsor is refused.

A change set does not use this repair. On a unilevel, binary or matrix tree, its detach steps leave each surviving recruit with no sponsor. Go plans a `set_sponsor` step for each one (UC-NET-040). The final-state check refuses a non-root node left with no sponsor. See design rationale 030.

---

### UC-NET-024: Adding a response field a caller must not ignore

**Added:** Unreleased (HEU-766)
**Files:** `engine/network-engine-worker/src/protocol.rs` (`PROTOCOL_VERSION`), `engine/network-engine-worker/src/handlers/change.rs`, `internal/networkengine/engine_client_change.go` (`applyChangeWire`, `movedWire`, `detachedSubtreeWire`, `detachedMemberWire`, `ApplyChange`, `movedFrom`, `detachedFrom`), `internal/networkengine/engine_client.go` (`expectedProtocolVersion`)

**Problem:** Adding a field to a response is normally free. A client that ignores it is still correct, so the protocol version does not have to move.

That reasoning fails when the field carries work the caller has to do. HEU-766 met this when the old `remove_node` op gained the list of recruits whose sponsor it changed. The Go projection held the same edges in `tree_nodes.sponsor_id`, and nothing reconciled the two afterwards. A client that ignored the field wrote a store that disagreed with the engine about who sponsors whom. `apply_change` has the same property. The consumer writes its `tombstoned`, `moved` and `detached_subtrees` lists into the store.

Repairing one holder and not the other is worse than repairing neither.

**Solution:** Move the version, and make the field required on decode.

The version move alone only rejects a client built before the field existed. It says nothing about a client built after it and wired up wrong. The decode requirement is what closes that.

Decode the field into a pointer, and reject the response when the pointer is nil.

`encoding/json` leaves a plain slice nil for a missing key or `null`. It decodes `[]` as a non-nil empty slice. So a plain slice can tell the two apart, but only for a caller that checks `== nil`. A caller that checks `len` reads silence as an empty answer. The pointer puts the difference in the type.

**When to use this pattern:** any added response field where ignoring it leaves two systems holding the same fact. Apply it at every decode site for that field, not just the one the feature goes through. A rule enforced at one decode site is not enforced at the others.

**Notes:** This is the mirror of UC-NET-016, which covers removing a *request* field without a red interval. The technique is the one UC-NET-018 uses on `protocol_version`, reached for a different reason: there it separates two failure causes so the message can name the fix, here it separates silence from an answer.

Each `moved` and `detached_subtrees` entry decodes through a wire struct whose members are pointers too. A missing or null required member is refused with an error naming the field. A `moved` entry needs `user_id`, `parent_id` and `depth`.

Absence and emptiness are different claims. An empty list says the engine looked and moved nobody, which a caller can act on. A missing key says nothing at all. Letting it default turns silence into the one answer that requires no work.

---

### UC-NET-025: Four-outcome reconcile on a refused mutation

**Status:** Deprecated. MLM-1251 removed the code this entry describes. Nothing replaces it.
**Added:** Unreleased (HEU-576), removal stamp read in HEU-811
**Files:** `internal/networkengine/tree_consumer.go` (`withRetry`, `reconcileOutcome`, `reconcileNotApplicable`, `reconcileConverged`, `reconcileDiverged`, `reconcileInconclusive`), `internal/networkengine/tree_store.go` (`GetNodeByRemovalEvent`)

**Problem:** A projection consumer retries a refused engine call. Some refusals mean the engine already holds what the event asked for, so retrying them burns the budget and then reports a failure where the two systems actually agree.

**Solution:** `withRetry` takes an optional `reconcile` closure and consults it on every failed attempt, before it sleeps. The closure inspects the engine and the store and returns one of four `reconcileOutcome` values. `reconcileConverged` returns nil immediately, `reconcileDiverged` returns an error and stops retrying, and `reconcileNotApplicable` and `reconcileInconclusive` both fall through to the next attempt. Any other value returns an error on the first attempt, so an outcome added without a case cannot pass on a later attempt (HEU-816). The closure is not consulted once the context is done, so a clean shutdown reports the cancellation rather than an inspection fault.

**Usage:**
```go
// A converged outcome returns nil without fn having succeeded, so anything
// fn assigns is still unset. Carry that fact out on a flag.
alreadyProjected := false

err := c.withRetry(ctx, op, treeID, userID, func() error {
    return engineCall()
}, func(ctx context.Context, err error) (reconcileOutcome, error) {
    if !isEngineCode(err, wantCode) {
        return reconcileNotApplicable, nil
    }
    // The removal path asks first for the row its own event stamped. A read
    // keyed on tree and user prefers a later active placement over it.
    stamped, serr := c.store.GetNodeByRemovalEvent(ctx, treeID, eventID)
    if serr != nil {
        return reconcileInconclusive, serr
    }
    if stamped != nil {
        alreadyProjected = true
        return reconcileConverged, nil
    }
    row, gerr := c.store.GetNodeIncludingRemoved(ctx, treeID, userID)
    if gerr != nil {
        return reconcileInconclusive, gerr
    }
    // Without this event's stamp, an active row is divergence.
    if row != nil && row.RemovedAt == nil {
        return reconcileDiverged, fmt.Errorf("the store holds an active row the engine refused")
    }
    // This read runs second, so it can see a stamp another writer committed
    // after the stamp read. Trust the later read.
    if row != nil && row.RemovedByEventID != nil && sameUUID(*row.RemovedByEventID, eventID) {
        alreadyProjected = true
        return reconcileConverged, nil
    }
    // Any other tombstone, or no row, is an event that replay cannot apply.
    return reconcileDiverged, unprojectable(fmt.Errorf("no row carries this removal's stamp, and the read returned %s", describeExistingRow(row)))
})
if err != nil {
    return err
}
if alreadyProjected {
    return nil
}
```

**When to use this pattern:** any retry loop over a remote mutation where the remote can refuse a call because it already did the work. Reach for it once "this failed" and "this was already done" arrive as the same error.

**Notes:** Four outcomes rather than two, because each pair splits on a different question. `notApplicable` and `inconclusive` both retry, but the first says the error is not one reconcile can speak to and the second says the inspection itself failed. Keeping `inconclusive` apart from `diverged` is what stops a timed-out query being reported as the engine disagreeing. `diverged` returning a nil error is backfilled with the engine error at the call site, because reporting the one outcome that means the two systems disagree as success is the worst answer the loop can give. The three handlers in `tree_consumer.go` are the worked examples, and `handleNodeRemoved` is the one that needs the flag, since its engine reply carries the only copy of the moved list. Related: UC-NET-014, which owns the gate and the database backstop this sits behind. The Usage block is the removal path's shape. The stamp read comes before the tree-and-user read. That order lets a refused redelivery converge on its own tombstone when a later placement never reached the engine (HEU-811). The tree-and-user read checks the stamp again, because another writer can project the removal between the two reads (HEU-868). A placement redelivered after its parent was removed is refused before it reaches its guard (HEU-813). The root path's damage is refused at the store by migration 000006 (HEU-810). In the placement and root paths, a USER_NOT_FOUND from get_position is an answer, not a failed inspection (HEU-815).

---

### UC-NET-026: Deciding when a failed tree load is worth retrying

**Added:** Unreleased (HEU-788)
**Files:** `cmd/mlmforge/treeload.go` (`treeLoadRetryable`, `runTreeLoad`)

**Problem:** A caller that retries a `TreeWriter.Load` failure has to tell an infrastructure blip apart from a failure that will fail the same way forever. The error kind alone does not carry enough to decide.

**Solution:** `treeLoadRetryable` allowlists rather than denylists. A cause nobody enumerated defaults to stopping. It retries one case: a `TreeLoadRejectedError` whose `Kind` is `TreeLoadStoreReadFailed` and whose wrapped error `pgconn.SafeToRetry` reports never reached the server. Everything else stops. Cancellation is checked first and separately. `TreeLoadStoreReadFailed` covers a refused connection, a cancelled context and a row that will not decode. Only the first of those can succeed on a second attempt. The CLI's retry loop never drops a structure between attempts. Each command starts its own worker. A failed load ends with it. `tree load` goes through `TreeWriter.Load`. Its read of version 1 and its read of the projected version and rows also fail as `TreeLoadStoreReadFailed`. Both come before any engine call.

**Usage:**
```go
_, err := w.Load(ctx, req)
if err != nil && treeLoadRetryable(err) {
    // Only reachable for a store read that never left the client.
    _, err = w.Load(ctx, req)
}
```

**Notes:** A `TreeReplayError` is never retried. The allowlist is the load-bearing part. Denylisting would mean a new failure mode is retried by default. The failure modes here include ones that never terminate. Related: UC-NET-012 owns the preflight that produces `TreeLoadRejectedError` before any engine call. This entry owns the retry half, which runs after a load has failed. Neither restates the other.

---

### UC-NET-027: Serialising writes to one tree across processes

**Added:** Unreleased (HEU-301)
**Files:** `internal/networkengine/tree_writer.go`, `internal/networkengine/writer_core.go`, `internal/networkengine/tree_lock_postgres.go`, `internal/networkengine/tree_lock_memory.go`

**Problem:** Two processes can each load a tree. Each can decide correctly against what it saw. Together they can append a state neither would have allowed. An event store's version check serialises appends, not decisions.

**Solution:** `TreeWriter` holds a per-tree Postgres advisory lock from before the load until projection returns. The lock sits on a connection of its own. Before the lock, it refuses a request whose user, parent or sponsor ID the consumer would refuse, using the same per-event ID checks (HEU-959). It also refuses the nil UUID as a tree ID, which `Load` and `Reject` accept (MLM-1323). Under the lock it reads the tree's projected version and rebuilds the tree in a scratch engine. It refuses the write unless the stream's last event is at the projected version or one past it. When that event is one past, it redelivers it. A removal is planned in Go after that, from the rebuilt tree (UC-NET-040). A placement is refused while the user has an active holding-tank entry. The writer asks `check_change` whether the change set would apply, appends, and projects the stored copy. `MemoryTreeLocker` is a real per-tree lock for tests.

**Usage:**
```go
w := networkengine.NewTreeWriter(events, store, snapshots, engine, networkengine.NewPostgresTreeLocker(dbURL))
res, err := w.Place(ctx, networkengine.PlaceRequest{
    TreeID: tree, UserID: user, ParentID: parent, SponsorID: sponsor, Position: &slot, EnrolledAt: at, Actor: actor, Reason: reason,
})
if res.ReleaseErr != nil {
    // report it, on the error path too
}
if err != nil {
    return err // nothing is known to have been appended
}
if res.ProjectionErr != nil {
    // The event is durable. res.Observed says whether the store was seen
    // current. When it is exactly one behind, the next write or tree load
    // redelivers the event.
}
```

**Notes:** A writer makes one write per tree per engine. Each write rebuilds its tree in the engine. A second write through the same engine is refused with `TREE_EXISTS`. Build a new writer over a new worker for each write, as the CLI does. The lock is cheap only because a CLI invocation lasts seconds. The scratch engine is what makes several HEU-789 and HEU-813 conclusions hold. It is also what lets HEU-777's repair redeliver a removal to an engine rebuilt from the stream. A long-lived service re-examines both. `check_change` runs the same steps and final-state checks as `apply_change`, then undoes them (UC-NET-037). The writer does not predict whether the engine will accept the change set. Go's policy and payload checks still refuse some of the same shapes before the engine sees them. See `docs/development/network-engine.md`, "Tree Writes Go Through `TreeWriter`". To test a writer that loses its lock partway through, see `lockKillingEvents`, `lockKillingLoadStore` and `terminateTreeLockHolder` in `internal/networkengine/tree_writer_lost_lock_integration_test.go`.

---

### UC-NET-028: Resolving an append whose reply was lost

**Added:** Unreleased (HEU-301)
**Files:** `internal/networkengine/writer_core.go`, `internal/networkengine/tree_writer_errors.go`

**Problem:** `EventStore.Append` returns the commit's error. A commit can land while its reply is lost. A caller that treats every error as "not appended" can report a placement that happened as one that did not. This entry narrows that to one case, a read that finds no event.

**Solution:** On an append error that is neither a concurrency conflict nor a validation refusal, the writer reads the version it tried. The read runs on a context detached from the caller's. Its own event there means appended. Another event there means not appended at that version. No event there is treated as not appended. The error states only what the read found. A failed read returns `AppendOutcomeUnknownError`, naming both errors.

**Usage:**
```go
_, err := w.Remove(ctx, req)
var unknown *networkengine.AppendOutcomeUnknownError
if errors.As(err, &unknown) {
    // exit non-zero, because the operation is not known to have been performed
}
```

**Notes:** Compare event IDs by value. A Postgres round trip returns a canonical UUID. A conflict message leaves out the store's `ActualVersion`. That value can hold a version nobody read. When the read finds no event, the message states only that. A commit that a cancel during COMMIT hid from the read turns up as the stream's last event. The next write or `tree load` redelivers it, because the stream is then one past the tree's projected version. When that event is a rejection, the write or load is refused instead, with `RejectionPendingError`. A CLI matches `AppendOutcomeUnknownError` before any context error, because it unwraps to both of its errors.

---

### UC-NET-029: Refusing a projection that arrives out of order

**Added:** Unreleased (HEU-857)
**Files:** `internal/networkengine/tree_store.go`, `internal/networkengine/tree_store_postgres.go`, `internal/networkengine/tree_store_memory.go`, `internal/networkengine/tree_consumer.go`, `internal/networkengine/writer_core.go`, `internal/networkengine/tree_writer_errors.go`, `migrations/000009_create_tree_projections.up.sql`

**Problem:** A writer that loses its lock can project its event after later events have projected. The store then goes backwards. Nothing reports it. A writer that loses its lock after loading can also append from an engine that missed events.

**Solution:** `tree_projections` holds each tree's projected version. `ProjectInsert` and `ProjectChange` check it in the same transaction as their row writes. They refuse an event below it with `ProjectionRefusedError`. The writer reads the version before it loads. It appends only when the stream's last event is at that version or one past it.

**Usage:**
```go
err := store.ProjectInsert(ctx, row, event.Version)
var refused *networkengine.ProjectionRefusedError
if errors.As(err, &refused) {
    // A later event is already projected. This one wrote nothing.
}
```

**Notes:** An event at the projected version runs the existing redelivery logic, which writes nothing for an event the store already holds. The Postgres writes run at Read Committed and create the projection row at 0 before locking it. Two first projections then queue. `TreeStore` declares no write that skips the check (HEU-864). The consumer also reads the projected version before each engine call. An event below it is refused with the same error and never reaches the engine. An event at the projected version passes. The read is not atomic with the engine call. See HEU-789 and HEU-1024.

---

### UC-NET-030: Loading a tree whose store may be one event behind its stream

**Added:** Unreleased (HEU-777)
**Files:** `internal/networkengine/tree_writer.go`, `internal/networkengine/writer_core.go`, `cmd/mlmforge/treeload.go`, `cmd/mlmforge/structurereport.go`

**Problem:** A write can append its event and then fail to update the store, so a load that reads only the store builds a tree one event short of its stream.

**Solution:** `TreeWriter.Load` takes the tree's lock and runs the same fence a write runs. When the stream's last event is one past the projected version, it redelivers that event and reads the projected version again. When the stream ends with a rejection one or two past the store, it refuses with `RejectionPendingError` instead. It refuses a stream two or more past the store, behind it, or past version 1 with no projection row.

**Usage:**
```go
w := networkengine.NewTreeWriter(events, store, snapshots, engine, networkengine.NewPostgresTreeLocker(dbURL))
res, err := w.Load(ctx, networkengine.LoadRequest{TreeID: tree, TreeType: "unilevel"})
if res.CaughtUp != nil {
    // Report the redelivery, even when err is set.
}
if res.ReleaseErr != nil {
    // Report it, on the error path too.
}
for _, warning := range res.Warnings {
    // Report each one, on the error path too.
}
if err != nil {
    return err
}
// res.Nodes counts the tree the load left.
```

**Notes:** `MatrixWidth` and `MatrixSpillover` left nil take the shape recorded at version 1. A conflicting value is refused with add-root's rule. Build a new writer over a new worker for each load, as UC-NET-027 says for writes. Retry only what `treeLoadRetryable` allows (UC-NET-026).

---

### UC-NET-031: Recovering a tree stuck behind an event that cannot apply

**Added:** Unreleased (HEU-850)
**Files:** `internal/networkengine/tree_writer_reject.go`, `internal/networkengine/tree_writer.go`, `internal/networkengine/writer_core.go`, `internal/networkengine/writer_core_reject.go`, `internal/networkengine/tree_loader.go`, `internal/networkengine/tree_writer_errors.go`, `internal/networkengine/tree_events.go`, `internal/networkengine/tree_consumer.go`, `internal/networkengine/tree_store.go`, `internal/networkengine/tree_store_postgres.go`, `internal/networkengine/tree_store_memory.go`, `cmd/mlmforge/treereject.go`, `cmd/mlmforge/treeload.go`, `cmd/mlmforge/structurereport.go`

**Problem:** An event that fails every redelivery leaves its tree refusing every write. The stream is append-only, so the event cannot be dropped.

**Solution:** `TreeWriter.Reject` takes the tree's lock and retries the stream's last event the way a write would. It appends a `tree.event_rejected` naming that event only when the retry's error shows the event cannot apply. Applying the rejection soft-deletes any active row whose ID is the rejected event's ID. It moves the projected version to the rejection's. When the stream already ends with a rejection, `Reject` projects it if the store is one or two versions behind. It reports it if the store is already there.

**Usage:**
```go
w := networkengine.NewTreeWriter(events, store, snapshots, engine, networkengine.NewPostgresTreeLocker(dbURL))
res, err := w.Reject(ctx, networkengine.RejectRequest{TreeID: tree, EventID: stuck, Actor: actor, Reason: "sponsor never enrolled"})
if res.ReleaseErr != nil {
    // Report it, on the error path too.
}
if err != nil {
    return err // refused, or the append's outcome is unknown
}
if res.ProjectionErr != nil {
    obs := res.Observed
    if !obs.Found || obs.Err != nil || obs.Version < res.Version {
        // The rejection is in the stream and not seen applied. Run Reject again.
    }
}
```

**Notes:** A rejected event did not happen. Rejecting a removal leaves the user in the tree. Version 1 still sets the tree's shape after its root is rejected. Build a new writer over a new worker for each call, as UC-NET-027 says for writes. A write or load that meets a pending rejection refuses with `RejectionPendingError`. The consumer refuses a placement or removal whose `tree_type` disagrees with the type that version 1 records. `Reject` clears it on its first run (HEU-942). A removal is a `tree.nodes_changed`, and one with no `tree_type` is refused too. An event the store applied before HEU-942 is different. `Reject` refuses a mismatched placement whose row passes the load's preflight. It also refuses any `tree.node_removed`, and so do the consumer and replay. Those trees stay stuck. A placement whose row the store committed before the engine refused it is cleared when replay refuses it with a refusal code (HEU-930). The consumer also refuses an event whose user, parent or sponsor ID is not a canonical UUID. It also refuses the nil UUID where one is not allowed. `Reject` clears it (HEU-933). An event the store applied before HEU-933 with a non-canonical ID fails replay. A replay that fails on a non-canonical ID carries no refusal code. It is not evidence. `Reject` cannot clear such an event when replay is the only check that refuses it. Related: UC-NET-027, UC-NET-030.

---

### UC-NET-032: Start a structure over in the same worker

**Added:** Unreleased
**Files:** `internal/networkengine/structure_dropper.go`, `internal/networkengine/engine_client.go`, `internal/networkengine/writer_core.go`, `internal/networkengine/writer_core_snapshot.go`, `engine/network-engine-worker/src/handlers/tree.rs`

**Problem:** A snapshot build can leave a structure partly built. This happens when the engine refuses the build or when the build disagrees with the store. The structure blocks a full replay under its name.

**Solution:** `DropStructure` removes the named structure of any kind through `drop_structure` and answers whether it existed. Absence is not an error, so a caller can drop unconditionally before a rebuild without first asking whether the structure exists. The loaded plan stays in place.

**Usage:**
```go
// A snapshot build the engine refused, or one that disagreed with the store,
// is dropped before the full replay.
if !snapshotFallsBack(buildErr) {
	return fmt.Errorf("load %s %s; nothing was appended: %w", noun, id, buildErr)
}
if err := c.dropBuilt(ctx, id, projected, restored, buildErr); err != nil {
	return fmt.Errorf("load %s %s; nothing was appended: %w", noun, id, err)
}
...
return c.buildFromStream(ctx, id, shape, projected, rows)
```

**Notes:**
- Take `StructureDropper`, not a wider interface. The `TreeMutator` family does not carry it.
- Preflight is meant to catch engine refusals before the create. This path should be rare.
- A drop recovers only from an engine refusal, or from a snapshot build that disagreed with the store. After a timeout, a cancellation or a worker crash, the client is closed or the worker is gone. Start a new worker instead. It starts empty.
- Hold the client exclusively from the drop to the end of the rebuild. Nothing else enforces that.
- The caller owns the structure name, not whatever an earlier holder built under it. A `TREE_EXISTS` from the restore means another structure already held the name. `snapshotFallsBack` refuses to drop it.
- A `TREE_EXISTS` from the restore can also mean an unusable tree holds the name (UC-NET-039).

---

### UC-NET-033: Rebuilding a tree from a snapshot and its stream

**Added:** Unreleased
**Files:** `internal/networkengine/tree_kind.go`, `internal/networkengine/writer_core_snapshot.go`, `internal/networkengine/writer_core_replay.go`, `internal/networkengine/tree_replay.go`, `internal/networkengine/snapshot_store.go`

**Problem:** A tree load must rebuild the engine from the tree's events, not from `tree_nodes`. The load must also not grow with the stream's length forever.

**Solution:** Restore the latest snapshot at version S, replay events S+1 through the projected version into the engine only, then compare the engine's membership with the store's rows. Fall back to replaying the whole stream on an engine refusal or a mismatch.

**Notes:** A drop and full replay follow two causes only: an engine refusal, or a mismatch on the snapshot path. After a transport or context failure the client is closed, and the next command starts a new worker. Read the projected version and the rows in one consistent read. The event after the snapshot decides whether the snapshot is usable. A snapshot whose bytes are not valid JSON is unusable, because the client cannot send it. A snapshot that cannot be stored is attempted once per 1000 events, not on every write. `SnapshotStore.LastAttempt` and `RecordAttempt` read and write the last attempt (HEU-914).

### UC-NET-034: Projecting a removal that moves other nodes

**Added:** Unreleased (HEU-582)
**Files:** `internal/networkengine/tree_store.go`, `internal/networkengine/tree_store_postgres.go`, `internal/networkengine/tree_engine_calls.go`, `internal/networkengine/tree_consumer.go`

**Problem:** A removal can tombstone more than one user and move survivors. The store has to follow all of it or none of it.

**Solution:** The consumer builds one `RemovalProjection` from the change set and the `apply_change` result. The engine reports the tombstoned users, the moved nodes and the detached subtrees. The re-sponsored recruits come from the change set's `set_sponsor` steps. `ProjectChange` takes the projection. In one transaction, Postgres enters the tanked users, tombstones the removed set, repoints sponsors, then moves the relocated rows. The memory twin stages the whole result and validates it before it changes a row.

**Usage:**
```go
r, err := engine.ApplyChange(ctx, treeID, steps, eventID)
if err != nil {
	return err
}
projection := networkengine.RemovalProjection{
	Users:       r.Tombstoned,
	Responsored: responsored,
	Relocated:   relocated,
	Tanked:      tanked,
	EnteredAt:   changedAt,
}
return store.ProjectChange(ctx, treeID, projection, eventID, eventVersion)
```

**Notes:**
- `Users` is the engine's `Tombstoned` list. A promote_earliest removal's list holds only the removed user.
- An empty `Users` is refused.
- A relocation that changes parent or slot must target a slot that is free once the removed rows are tombstoned, and that no other relocation vacates. A depth-only relocation keeps its own slot.
- Each step runs as statements of at most a fixed number of rows, inside the one transaction. The consumer gives a removal a deadline that grows with the rows it writes.

### UC-NET-035: Exact decimal values for volume and money

**Added:** Unreleased (HEU-969)
**Files:** `engine/network-engine/src/decimal.rs`, `engine/network-engine/src/commission/finalize.rs`, `engine/network-engine/src/test_support.rs`, `internal/dec/dec.go`, `internal/currency/minor_units.csv`

**Problem:** Thresholds, caps and payouts must compare and add exactly. A float can miss. 0.29 x 100000 in `f64` is 28999.999999999996, not 29000.

**Solution:** Rust holds volume and money as `Dec`, and plan values as `AuthoredDec`. The `try_*` methods are exact or return a `NumericError`. Six named operations are inexact. Four of them are `div_ratio`, `mul_div_ratio`, `mul_div_trunc` and `floor_div`. The other two round money to the plan currency's minor unit: `round_minor` rounds an earning, and `allocate_largest_remainder` splits an aggregate cap in whole minor units. `Dec::sum_exceeds` compares a sum with a bound exactly in wide integers, for totals a `Dec` cannot hold. Go holds the same values as `dec.Amount`. Both sides write bare JSON numbers, and the engine writes them normalized.

**Usage:**
```rust
let gv = personal.dec().try_add(leg_cv)?;
if gv >= required.dec() {
    // qualified
}
let paid = matched.mul_div_ratio(pairing.percent, multiplier, min_leg, max_leg)?;
```

**Notes:**
- `Dec` has no arithmetic operators. Use the `try_*` methods so every overflow is handled.
- In tests, build values with `d!` and compare them with `assert_d!`.
- A `NumericError` names the operation and its inputs. Its kind is `Overflow`, `Precision`, `DivisionByZero`, `Negative` or `NotWholeUnits`.

### UC-NET-036: Bounding a retried expensive step across processes

**Added:** Unreleased (HEU-914)
**Files:** `internal/networkengine/writer_core_snapshot.go`, `internal/networkengine/snapshot_store.go`, `internal/networkengine/snapshot_store_postgres.go`, `internal/networkengine/snapshot_store_memory.go`, `migrations/000011_create_tree_snapshot_attempts.up.sql`

**Problem:** A step that is expensive and can fail every time must not run again on every command, even though the CLI builds a new `TreeWriter` per command.

**Solution:** `tree_snapshot_attempts` holds one row per structure with the version of the last attempt, whether it stored, and what it observed. The writer reads `LastAttempt` before the step and backs off while that attempt is recent. After the step, it records the attempt with `RecordAttempt`.

**Usage:**
```go
last, found, err := store.LastAttempt(ctx, treeID)
if err != nil {
	return // skip the step and warn
}
if found && version-last.Version < interval {
	return // back off
}
stored, observed := runExpensiveStep()
recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
defer cancel()
err = store.RecordAttempt(recordCtx, networkengine.SnapshotAttempt{
	TreeID: treeID, Version: version, Stored: stored, Observed: observed,
})
```

**Notes:**
- Record successful attempts too. Without them, a read of the result that keeps failing makes every command run the step again.
- `Observed` must be text a `TEXT` column can hold. The writer replaces NUL bytes and invalid UTF-8 before it records.
- `RecordAttempt` keeps the highest version. A failed attempt replaces a stored one at any version.
- The writer skips the step while the attempt counts and is less than 1000 versions behind. It also skips when the read fails.
- The writer records the attempt after the step, on a detached, bounded context. A caller's cancellation still leaves a record.
- A stored attempt counts when the load could not read the snapshot. It also counts when the load kept one at or past it, or projected a version at or past it (UC-NET-033).

---

### UC-NET-037: Applying an ordered change set all at once or not at all

**Added:** Unreleased (MLM-1249)
**Files:** `engine/network-engine/src/tree/change/mod.rs`, `engine/network-engine/src/tree/change/steps.rs`, `engine/network-engine/src/tree/change/checks.rs`, `engine/network-engine/src/tree/change/journal.rs`, `engine/network-engine-worker/src/handlers/change.rs`, `engine/network-engine-worker/src/handlers/change_set.rs`, `internal/networkengine/engine_client_change.go`

**Problem:** One event can place, move, detach and re-sponsor several users, and the tree has to take all of it or none of it.

**Solution:** `ApplyChange` sends an ordered list of `ChangeStep`s to unilevel, binary or matrix trees. The engine runs each step, then checks the final state, and undoes every write through a journal on any refusal. `CheckChange` runs the same steps and checks, then undoes them whether they passed or not.

**Usage:**
```go
steps := []networkengine.ChangeStep{
	{Kind: networkengine.StepPlace, UserID: recruit, ParentID: &parent, Position: &slot, SponsorID: &sponsor, EnrolledAt: &at},
	{Kind: networkengine.StepMove, UserID: mover, ParentID: &newParent, Position: &newSlot},
}
if err := client.CheckChange(ctx, tree, steps); err != nil {
	var ee *networkengine.EngineError
	if errors.As(err, &ee) && ee.Code == "CHANGE_STEP_REFUSED" {
		return refuseEvent(ee.Message)
	}
	return err
}
result, err := client.ApplyChange(ctx, tree, steps, eventID)
if err != nil {
	return err
}
return project(result.Tombstoned, result.Moved, result.DetachedSubtrees)
```

**Notes:**
- A refusal answers `CHANGE_STEP_REFUSED` with the step index and kind, `CHANGE_FINAL_STATE_REFUSED` with the check and users, or `SPONSORLESS_NON_ROOT`.
- A change set cannot place a user whom one of its earlier steps detached. The refusal names the rule `DETACHED_USER_CANNOT_BE_PLACED`. A later change set can place them.
- `moved` lists every live non-root node the set placed. It also lists every node whose parent, slot or depth changed, and every node a step moved. It is sorted by user ID. A root placed by `place_root` is not listed.
- `tombstoned` and each detached subtree's `members` are in tombstone order.
- `event_id` must not be blank. It is carried into a `TREE_UNUSABLE` answer if the change fails partway (UC-NET-039).
- A nil `steps` slice is sent as an empty list and applies nothing.

---

### UC-NET-038: Reading a whole subtree in one call

**Added:** Unreleased (MLM-1249)
**Files:** `engine/network-engine/src/tree/change/subtree.rs`, `engine/network-engine-worker/src/handlers/change.rs`, `internal/networkengine/engine_client_change.go`

**Problem:** A caller that plans a change set needs every node under a user, with parent, slot, depth and sponsor, in one call.

**Solution:** `GetSubtree` returns every node in a user's subtree as `SubtreeNode`s, breadth-first, with each parent's children in order. Each entry carries the parent, position, depth, sponsor, enrollment time and the users it sponsors.

**Usage:**
```go
nodes, err := client.GetSubtree(ctx, tree, userID)
if err != nil {
	return err
}
for _, n := range nodes {
	plan.add(n.UserID, n.ParentID, n.Position, n.Depth)
}
```

**Notes:**
- The first entry is the requested user. Its `ParentID` is nil only when that user is the root.
- `Sponsored` carries no defined order. Sort it before comparing.
- An unknown user is refused.
- `GetSubtree` refuses a null response. It also refuses an entry with an absent, null or empty `user_id`. So does an entry with no `depth`, `enrolled_at` or `sponsored`, or an empty ID in `sponsored`. So does an entry with an empty `parent_id` or `sponsor_id`. An absent or null `parent_id`, `position` or `sponsor_id` reads as nil.

---

### UC-NET-039: Refusing every call on a tree that failed mid-change

**Added:** Unreleased (MLM-1249)
**Files:** `engine/network-engine-worker/src/handlers/common.rs`, `engine/network-engine-worker/src/handlers/change.rs`, `engine/network-engine-worker/src/handlers/change_set.rs`, `engine/network-engine-worker/src/state.rs`, `engine/network-engine-worker/src/handlers/tree.rs`

**Problem:** A panic or failed journal restore mid-change can leave a tree half-changed, so calls served from it would return wrong state.

**Solution:** The worker records the structure in its unusable map, with the cause, the phase and the event ID. `refuse_unusable` runs first in every lookup that reads or changes a structure, so each such op answers `TREE_UNUSABLE` with that detail. `drop_structure` clears it.

**Usage:**
```go
_, err := client.ApplyChange(ctx, tree, steps, eventID)
var ee *networkengine.EngineError
if errors.As(err, &ee) && ee.Code == "TREE_UNUSABLE" {
	if _, err := client.DropStructure(ctx, tree); err != nil {
		return err
	}
	return rebuild(ctx, tree) // replay from the snapshot and stream
}
```

**Notes:**
- Every op on the existing structure answers `TREE_UNUSABLE`, board plan and streamline ops included. `drop_structure` is the exception. A handler that reads or changes an existing structure refuses an unusable tree before it touches the tree.
- Every op that creates or restores a structure under that name answers `TREE_EXISTS`. The message says that an unusable tree holds the name.
- The process stays up. Only the one structure stops serving calls.
- A panic does not attempt a restore. The tree is left as the steps left it.

### UC-NET-040: Planning a placement or removal in Go

**Added:** Unreleased (MLM-1250)
**Files:** `internal/networkengine/placement_policy.go`, `internal/networkengine/placement_view.go`, `internal/networkengine/placement_plan.go`, `internal/networkengine/tree_writer.go` (`TreeWriter`)

**Problem:** Placement and removal rules have to change per tree and per version without changing the engine.

**Solution:** `loadTreeView` reads the target's subtree and sponsor upline in two engine calls. `resolvePolicy` returns a `Policy`. It also takes a `TakenSlots`, which the attach refusal reads to name the parent's free slots. The policy's `Slots`, `Removal`, `Sponsors` and `TankSponsors` plan the change. Its `Tank` orders the holding tank. `planPlacement` and `planRemoval` return a list of `ChangeStep` for `ApplyChange`.

**Usage:**
```go
p := resolvePolicy(shape, history, takenSlots)
v, err := loadTreeView(ctx, client, structure, userID, width)
if err != nil {
	return err
}
steps, err := planRemoval(v, p, userID, RemovalPromoteEarliest)
var refusal *PolicyRefusal
if errors.As(err, &refusal) {
	return refusal // CANNOT_REMOVE_ROOT, REMOVAL_DOWNLINE_DOES_NOT_FIT, ...
}
if err != nil {
	return err
}
if _, err := client.ApplyChange(ctx, structure, steps, eventID); err != nil {
	return err
}
```

**Notes:**
- `TreeWriter` plans every removal with v1. It also plans every matrix placement with no parent and no position.
- v1 reproduced the engine's placement rules. A parity test checked that write by write until MLM-1252 removed the engine's rules and the test with them.
- v1 refuses every root removal with `CANNOT_REMOVE_ROOT`. The root check comes before the attach fit check, which comes before sponsor repair.
- `planPlacement` is for a placement where the policy chooses the slot, the matrix spillover. `TreeWriter.Place` calls it for a matrix request with no parent and no position (MLM-1253). A unilevel placement names its parent. A binary placement names its parent and position. Both go straight to `ChangeSet.Place`. v1's `ChooseSlot` refuses a width-0 view with `POSITION_REQUIRED`.
- Every tree type takes `RemovalAttach`, the default. A unilevel removal moves every child to the parent. A binary or matrix removal moves one child into the freed slot, or refuses with `REMOVAL_DOWNLINE_DOES_NOT_FIT`. Only that refusal reads the parent's taken slots, through the `TakenSlots` seam. A matrix also takes `RemovalPromoteEarliest` or `RemovalHoldingTank`. Any other mode is a plain error, not a `PolicyRefusal`.
- `TreeWriter` backs `SponsorHistory` with `TreeStore.SponsorOf`. v1's `ChooseSponsor` ignores it. v1's `ChooseTankSponsor` reads it (UC-NET-041).
- `InSubtree` is the only field that marks a node outside the subtree. A sponsor-upline node carries its `Depth`, `SponsorID` and `EnrolledAt`. It has no `ParentID`, `Position`, `Children` or `Sponsored`. A recruit outside the subtree carries only its `SponsorID`.
- Related: UC-NET-037, UC-NET-038.

### UC-NET-041: Placing a user back from the holding tank

**Added:** Unreleased (MLM-1242, MLM-1177, MLM-1310)
**Files:** `internal/networkengine/tree_writer_from_tank.go`, `internal/networkengine/placement_v1_tank_sponsor.go`, `cmd/mlmforge/treewrite.go`

**Problem:** A user in the holding tank has to go back into the tree. Their recorded sponsor may have left it, or may be waiting in the tank too.

**Solution:** `TreeWriter.PlaceFromTank` plans after catch-up. The policy's `TankSponsors` seam climbs `SponsorHistory` to the first sponsor with an active row. It refuses if it first reaches a sponsor who is in the tank, unless `SkipWaitingSponsor` is set. The slot is the request's parent and position, or the `Slots` seam's choice below the new sponsor. The write appends an ordinary `tree.node_placed`. Replay and the tank projection need nothing new.

**Usage:**
```go
res, err := writer.PlaceFromTank(ctx, networkengine.PlaceFromTankRequest{TreeID: tree, UserID: user, Actor: actor})
var refusal *networkengine.PolicyRefusal
if errors.As(err, &refusal) {
	return refusal // SPONSOR_IN_HOLDING_TANK, NO_SURVIVING_SPONSOR, USER_NOT_IN_HOLDING_TANK, POSITION_REQUIRED
}
if err != nil {
	return err
}
if res.ProjectionErr != nil {
	return res.ProjectionErr // appended, not observed projected
}
```

**Notes:**
- The user keeps the `enrolled_at` their tank entry holds.
- A refusal appends nothing to the tree's stream. The user stays in the tank. `NO_SURVIVING_SPONSOR` is stored on the refusal stream (UC-NET-046).
- `SkipWaitingSponsor` climbs past every sponsor who is in the tank. When the user's own sponsor is the one waiting, placing that sponsor first keeps them as the sponsor.
- A history that loops is a plain error, not a `PolicyRefusal`. It names the users walked, in order.
- `TreeWriter.Place` still refuses a user with an active tank entry, with `USER_IN_HOLDING_TANK`.
- Related: UC-NET-040.

### UC-NET-042: Moving a member with no placement policy

**Added:** Unreleased (MLM-1255)
**Files:** `internal/networkengine/tree_writer.go` (`TreeWriter.Move`), `internal/networkengine/tree_events.go` (`checkNodesChangedShape`), `cmd/mlmforge/treewrite.go` (`tree move`)

**Problem:** An operator has to move a member and its downline, for example to free a slot that a refused removal needs.

**Solution:** `TreeWriter.Move` builds one `move` step and asks no policy. It appends a `tree.nodes_changed` whose reason is `operator_move` and whose policy is `operator`. The engine's `check_change` decides whether the move is allowed. The stores project it as relocations with no removed users.

**Usage:**
```go
res, err := writer.Move(ctx, networkengine.MoveRequest{TreeID: tree, UserID: member, ParentID: newParent, Position: &slot, Actor: actor, Reason: reason})
if err != nil {
	return err // a refusal appends nothing. After an AppendOutcomeUnknownError the event may have landed.
}
if res.ProjectionErr != nil {
	return res.ProjectionErr // appended, not observed projected
}
```

**Notes:**
- A unilevel move takes no position. The member goes after the new parent's children. Binary and matrix moves need one.
- A move that changes neither the parent nor the slot is refused before anything is appended. Unilevel has no slot, so only the parent counts. The refusal is a `*RefusedError` with `RefusalAlreadyThere`, not a `PolicyRefusal`.
- The sponsor does not change.
- The shape check needs exactly one move, of `reason.user_id`. It refuses a reason kind other than `remove` or `operator_move`.
- Related: UC-NET-034, UC-NET-040, UC-NET-047.

### UC-NET-043: Dropping a user from the holding tank

**Added:** Unreleased (MLM-1007)
**Files:** `internal/networkengine/tree_writer_drop_from_tank.go`, `internal/networkengine/tree_consumer.go`, `cmd/mlmforge/treewrite.go`

**Problem:** A user in the holding tank needs a way out besides `place-from-tank`, such as after `NO_SURVIVING_SPONSOR` or leaving the business.

**Solution:** `TreeWriter.DropFromTank` checks the user's active tank entry under the tree lock. It appends a `tree.tank_entry_dropped` and projects it. `TreeStore.ProjectTankDrop` closes the entry. The event makes no engine call. Replay skips it as a no-op.

**Usage:**
```go
res, err := writer.DropFromTank(ctx, networkengine.TankDropRequest{TreeID: tree, UserID: user, Actor: actor, Reason: reason})
var refusal *networkengine.PolicyRefusal
if errors.As(err, &refusal) {
	return refusal // USER_NOT_IN_HOLDING_TANK
}
if err != nil {
	return err
}
if res.ProjectionErr != nil {
	return res.ProjectionErr // appended, not observed projected
}
```

**Notes:**
- The tree must be a matrix.
- The drop changes no `tree_nodes` row and no other user's tank entry.
- A dropped user enrolls again with `TreeWriter.Place`, with a new `enrolled_at`.
- A drop that projected cannot be rejected. Place the user again with `tree place` instead.
- `tree reject-event` can reject a drop whose entry was already gone when the projection ran.
- Related: UC-NET-041.

### UC-NET-044: Recording which admin changed a tree, and why

**Added:** Unreleased (MLM-1311)
**Files:** `internal/networkengine/tree_actor.go`, `internal/networkengine/tree_writer.go`, `internal/networkengine/tree_writer_from_tank.go`, `internal/networkengine/tree_writer_drop_from_tank.go`, `internal/networkengine/tree_writer_reject.go`, `cmd/mlmforge/treeactor.go`

**Problem:** An operator needs to know which admin made a tree change, and why.

**Solution:** Each `TreeWriter` request takes an `Actor`, which the caller fills in full. The writer stores it in the event's `Metadata`, with the reason when one is given. It refuses an incomplete actor before it reads any store.

**Usage:**
```go
actor := networkengine.Actor{
	Type:       networkengine.ActorTypeAdmin,
	ID:         adminID,
	Verified:   false, // true only for a checked admin
	Permission: networkengine.PermissionTreeRemove,
	RequestID:  requestID, // one UUID per request
}
res, err := writer.Remove(ctx, networkengine.RemoveRequest{TreeID: tree, UserID: user, Actor: actor, Reason: reason})
if err != nil {
	return err
}
if res.ProjectionErr != nil {
	return res.ProjectionErr // appended, not observed projected
}
```

**Notes:**
- A removal, a move, a drop and a rejection need a reason. A placement and a root need one only when the request names `EnrolledAt`.
- A zero `EnrolledAt` records the writer's current time.
- `Reject` stores its reason in the payload, not in the metadata.
- The writer does not check that `Permission` matches the change. The caller owns that.
- An event appended before MLM-1311 has null metadata.
- Related: UC-NET-027.

### UC-NET-045: Showing where one person sits in a tree

**Added:** Unreleased (MLM-1316)
**Files:** `internal/networkengine/person_lookup.go`, `internal/networkengine/tree_store_postgres.go`, `cmd/mlmforge/treeshowperson.go`

**Problem:** An admin has to see a person's parent, slot and sponsor before changing the tree.

**Solution:** `LookUpPerson` reads the person, the people directly below them, their holding-tank entry and the tree version in one snapshot. It then reads the last saved event's version. It takes no lock, starts no engine worker and writes nothing.

**Usage:**
```go
place, err := networkengine.LookUpPerson(ctx, events, store, treeID, userID)
var noTree *networkengine.TreeNotFoundError
var noPerson *networkengine.PersonNotInTreeError
if errors.As(err, &noTree) || errors.As(err, &noPerson) {
	return notFound(err)
}
if err != nil {
	return err
}
if note := place.Versions.Note(); note != "" {
	warn(note)
}
if place.Waiting != nil {
	return showWaiting(place.Waiting)
}
return showPlace(place.Placed)
```

**Notes:**
- A person who was removed and is not in the holding tank is not in the tree.
- `Slot` is nil for a root and in a unilevel tree. Slots count from 0.
- Related: UC-NET-041, UC-NET-043.

### UC-NET-046: Storing a refused placement or removal

**Added:** Unreleased (MLM-1312)
**Files:** `internal/networkengine/tree_refusal.go`, `internal/networkengine/tree_writer.go`, `internal/networkengine/writer_core.go`, `internal/networkengine/writer_core_reject.go`, `internal/platform/types.go`, `cmd/mlmforge/treewrite.go`, `cmd/mlmforge/structurereport.go`

**Problem:** An admin has to be able to find a placement or removal that was refused, after the command that asked for it has ended.

**Solution:** `TreeWriter` stores three refusals as a `placement.refused` event on the stream `RefusalStreamName` returns, before it releases the tree lock. The event's ID is the request ID. So one request leaves at most one refusal. The write still returns the refusal as its error.

**Usage:**
```go
res, err := writer.Place(ctx, networkengine.PlaceRequest{TreeID: tree, UserID: user, SponsorID: sponsor, Actor: actor})
var unrecorded *networkengine.RefusalNotRecordedError
if errors.As(err, &unrecorded) {
	return retryLater(actor.RequestID, err) // refused, and the refusal was not confirmed as stored
}
var refusal *networkengine.PolicyRefusal
if errors.As(err, &refusal) && res.Refusal != nil {
	return showRefusal(refusal, res.Refusal.EventID)
}
if err != nil {
	return err
}
```

**Notes:**
- The stored codes are `SPONSOR_NOT_IN_TREE`, `NO_SURVIVING_SPONSOR` and `REMOVAL_DOWNLINE_DOES_NOT_FIT`. `res.Refusal` is nil for any other refusal.
- Check for `RefusalNotRecordedError` first. It also matches `*PolicyRefusal`.
- A retry with the same request ID tries the write again. It can succeed. If it is refused again, the first refusal stands.
- Use one request ID for one request. Suppose a second request reuses it on the same tree and is refused with a stored code. It then reports the first request's refusal as its own.
- Suppose an event on another stream already holds the request ID, and the write is refused with a stored code. The write then returns a `RefusalNotRecordedError` that wraps `DuplicateEventIDError`. Only a retry with a new request ID can store the refusal.
- A stored `SPONSOR_NOT_IN_TREE` or `NO_SURVIVING_SPONSOR` refusal leaves a person waiting. `mlmforge cases list` shows them after the next delivery. Read any stored refusal with `EventStore.ReadStream` on the stream `RefusalStreamName` returns.
- `SponsorID` in the payload is absent when no sponsor is recorded for the person.
- Related: UC-NET-028, UC-NET-040, UC-NET-041, UC-NET-044, UC-NET-047, UC-NET-048.

### UC-NET-047: Reading why a tree change was refused

**Added:** Unreleased (MLM-1317)
**Files:** `internal/networkengine/refusal_code.go`, `internal/networkengine/tree_writer.go`

**Problem:** A program that changes a tree must tell a request it can correct from a fault, without reading the error's text.

**Solution:** `AddRoot`, `Place`, `PlaceFromTank`, `DropFromTank`, `Remove` and `Move` can refuse a request because of what it asks. The error then holds a `*RefusedError`. Its `Code` is one of the `Refusal…` constants. The error's text is unchanged.

**Usage:**
```go
res, err := writer.Move(ctx, networkengine.MoveRequest{
	TreeID: tree, UserID: user, ParentID: parent, Actor: actor, Reason: reason,
	Position: position, // a slot on a binary or matrix tree, nil on a unilevel tree
})
if res.ReleaseErr != nil {
	// report it, on the error path too
}
var refused *networkengine.RefusedError
switch {
case errors.As(err, &refused) && refused.Code == networkengine.RefusalAlreadyThere:
	return nil // nothing to do
case errors.As(err, &refused):
	return showRefusal(refused.Code, err)
case err != nil:
	return fmt.Errorf("move %s: %w", user, err) // no code
}
if res.ProjectionErr != nil {
	return res.ProjectionErr // appended, not observed projected
}
```

**Notes:**
- An error with no code from one of those six methods is not a mistake in the request, with one exception. The event store refuses metadata over 32 MiB, such as a very long reason, and that error has no code. An error with no code can be a fault, a lock wait, an append conflict or a writer used twice. After an `AppendOutcomeUnknownError` the event may have landed. After a `TreeLockWaitError` or an append conflict, the request can be tried again.
- A code does not prove the tree is healthy. The load before a write does not compare everything the store and the engine hold. The development guide says what it leaves out, under "Refusal codes".
- `Load` and `RecordedShape` never give a code. `HoldingTank` and `Reject` give one only for a malformed request or a tree with no events. Read the error's text there.
- Do not search the error for an engine code. A failed load can carry the same one.
- `RefusalPersonNotInTree` can mean the person or the parent. The code does not say which. The error's text holds the missing ID.
- `Place` gives `RefusalSponsorNotInTree` for a new person whose sponsor is waiting in the holding tank. `PlaceFromTank` gives `RefusalSponsorInTank` for a waiting sponsor, unless the request sets `SkipWaitingSponsor`.
- No write returns `RefusalHasPeopleBelow`, `RefusalRootCannotTakeSponsor`, `RefusalSponsorIsSelf` or `RefusalSponsorLoop` today. They cover engine rules that only a planned removal's steps can break.
- No write returns `RefusalPersonJustRemoved` today. It covers placing a person that an earlier step of the same change removed. No write sends such a change.
- `RefusalNotRecordedError` also holds the refusal's code. Check for it first when the caller has to know whether the refusal was stored. `WriteResult.Refusal` names a stored one.
- Related: UC-NET-028, UC-NET-040, UC-NET-046.

### UC-NET-048: Telling another context what a tree event means for a person

**Added:** Unreleased (MLM-1314)
**Files:** `internal/networkengine/notices.go`, `internal/networkengine/tree_store.go` (`TankedBy`)

**Problem:** Another context has to react when a person starts or stops waiting for a place, without reading tree payloads or tree tables.

**Solution:** `NoticeReader.Notices` takes one saved event and returns a `Notice` for each person it affects. A removal does not list who it sent to the holding tank. The reader gets them from the `holding_tank` rows that the event made.

**Usage:**
```go
reader := networkengine.NewNoticeReader(platform.NewPostgresEventStore(pool), networkengine.NewPostgresTreeStore(pool))
sub := platform.Subscriber{
	Name:       "engagement-waiting-list",
	Categories: networkengine.NoticeCategories(),
	Handle: func(ctx context.Context, e platform.Event) error {
		notices, err := reader.Notices(ctx, e)
		if err != nil {
			return err // wraps platform.ErrNotReady when the stored tree has not reached e
		}
		return send(ctx, notices)
	},
}
```

**Notes:**
- Pass the error on as it is. The delivery loop can then see `platform.ErrNotReady`.
- An event that the next event on its stream rejects gives no notice. A rejection gives `NoticeUndone`, which names the rejected event and no person.
- An event type the reader does not know is an error. When you add a type, decide what notice it gives, or that it gives none.
- A person added as a tree's root gets `NoticePlaced` too.
- `NoticePlaced` names the sponsor the person was placed under. That can be someone other than the sponsor they waited for.
- `Actor` is nil for an event saved before events recorded who asked.
- Notices are worked out again on each delivery. The caller has to accept the same one twice.
- Related: UC-PLATFORM-005, UC-NET-044, UC-NET-046, UC-OPS-001.

### UC-NET-049: Changing a streamline whole or not at all

**Added:** Unreleased (MLM-1234)
**Files:** `internal/networkengine/engine_client_streamline.go`, `engine/network-engine/src/streamline/change/`, `engine/network-engine/src/streamline/line.rs`, `engine/network-engine/src/streamline/reads.rs`, `engine/network-engine-worker/src/handlers/stream_change.rs`, `engine/network-engine-worker/src/handlers/change_set.rs`

**Problem:** A caller that decides a streamline change has to know that the engine took all of it or none of it.

**Solution:** The caller sends ordered `StreamStep` values. The engine runs them in order and then checks the state they leave. A refusal undoes every earlier step. `CheckStreamChange` gives the same answer as `ApplyStreamChange` and applies nothing. Either can answer `TREE_UNUSABLE`, which leaves the structure unusable.

**Usage:**
```go
view, err := engine.GetStreamlineView(ctx, structure, []string{sponsor}, false)
if err != nil {
	return err
}
steps := []networkengine.StreamStep{{
	Kind:       networkengine.StreamStepJoin,
	UserID:     recruit,
	StreamID:   chooseStream(view), // the caller's own rule
	SponsorID:  &sponsor,
	EnrolledAt: enrolledAt,
}}
if err := engine.CheckStreamChange(ctx, structure, steps); err != nil {
	return err
}
return engine.ApplyStreamChange(ctx, structure, steps, eventID)
```

**Notes:**
- Create the structure with `CreateEmptyStreamline`.
- `eventID` must not be blank. A `TREE_UNUSABLE` answer names it if the change fails partway.
- `SponsorID` is the person's true sponsor. Nil means they have none. Their seat does not follow from it.
- The first person joins through `open_streams`. It seats the owner at the top of each new stream.
- In a change set with a `leave` step, give the leaver's recruits another sponsor or none. After the `leave` step, close the streams the leaver sat in alone. Give each other stream they owned to its new top person, or to nobody. A frozen stream needs an owner. Unfreeze it before you leave it with none.
- The first `open_streams` step in a set starts at the view's `NextStreamID`. A later one starts after the IDs the earlier ones took. A closed stream's ID is not used again.
- A `StreamStep` read from JSON must have exactly the keys its kind takes. Otherwise the read fails.
- After `TREE_UNUSABLE`, drop the structure and build it again (UC-NET-039).
- Related: UC-NET-037, UC-NET-039, UC-NET-051.

### UC-NET-050: Giving a plan structure a permanent identity

**Added:** Unreleased (MLM-774)
**Files:** `schemas/compensation-plan.schema.json`, `internal/config/rules.go`, `engine/network-engine/src/config/structure_id.rs`, `internal/networkengine/resolved_structures.go`

**Problem:** A name cannot say whether a plan structure was renamed or replaced. A renamed structure has a new name. A new structure can reuse an old one.

**Solution:** Every plan structure carries a required `id`. Go holds it as `config.PlanStructureID` and Rust as `PlanStructureId`. Neither is a plain UUID. This stops code from passing a saved tree's UUID in its place by mistake.

A `ResolvedStructures` pairs each plan structure's ID with the saved tree, streamline or board it uses. Every commission call takes the set and one ID. `EvaluateRanks` and `RankDriver` take the set.

**Usage:**
```yaml
structures:
  - name: Team Bonus   # was "Primary"
    id: 3f0c6a52-8d1e-4b7a-9c35-6e2f1a4d7b08   # unchanged by the rename
    type: unilevel
```

**Notes:**
- The set comes from the stored links. UC-NET-053 shows how. The worker cannot tell whether a tree belongs to a plan structure.
- `PLAN_STRUCTURE_NOT_FOUND` means the loaded plan does not have the ID, or has it under another type. `STRUCTURE_NOT_FOUND` means the worker does not hold the structure. `board_calculate_commissions` does not need a held board and never returns it.
- Saved results and carried volume are keyed by the ID (UC-NET-015, UC-NET-054). `NameMoves` lists each name that has another ID than in a run of an earlier period.
- Keep the `id` in a rename and in a new version of the plan. A different plan started from a copy needs a new `id` for every structure.

### UC-NET-051: Planning a streamline change in Go

**Added:** Unreleased (MLM-1234)
**Files:** `internal/networkengine/streamline_planner.go`, `internal/networkengine/streamline_policy.go`, `internal/networkengine/streamline_v1_join.go`, `internal/networkengine/streamline_v1_exit.go`, `internal/networkengine/streamline_v1_allowance.go`

**Problem:** Streamline seating rules have to follow a company's settings. They also have to change without a change to the engine.

**Solution:** `resolveStreamlinePolicy` returns a `StreamlinePolicy` for the streamline's settings. `streamlinePlanner` reads one view, plans `StreamStep` values with the policy, and has the engine check them. The caller applies them.

**Usage:**
```go
policy, err := resolveStreamlinePolicy(settings)
if err != nil {
	return err
}
planner := streamlinePlanner{engine: engine, structure: structure, policy: policy}
steps, err := planner.PlanAllowance(ctx, userID, total, at)
var refused *RefusedError
if errors.As(err, &refused) {
	return refused // invalid_request, allowance_above_limit, person_not_in_streamline, stream_ids_exhausted
}
if err != nil {
	return err
}
if len(steps) == 0 {
	return nil // nothing has to change
}
return engine.ApplyStreamChange(ctx, structure, steps, eventID)
```

**Notes:**
- To change a saved streamline, call `StreamlineWriter` (UC-NET-055). It plans, saves and applies the change.
- Create the structure with `CreateEmptyStreamline`. The engine holds no settings.
- A plan fits only the structure it was read from. Let nothing else change the structure between the plan and the apply.
- Times are Unix seconds. Cut a time to whole seconds before the call.
- The first person joins with no sponsor and gets a stream of their own. A stream chosen on that join is refused. No stream is open yet. Everyone later must name a sponsor.
- The first person can leave. Their recruits then have no sponsor. On a tree that removal is refused.
- `nearestSurvivor` climbs the sponsor chain to the first sponsor who is not leaving. The tree policy uses it too.
- An error with no `RefusedError` is a fault, not a mistake in the request.
- Related: UC-NET-040, UC-NET-049, UC-NET-055.

### UC-NET-052: Saving a board plan and its changes

**Added:** Unreleased (MLM-1235)
**Files:** `internal/networkengine/board_writer.go`, `internal/networkengine/board_kind.go`, `internal/networkengine/board_events.go`, `internal/networkengine/board_store_postgres.go`, `migrations/000021_create_board_plans.up.sql`

**Problem:** A board plan has to outlive the engine process. Each cycle pays money, so each one needs a record of the change that caused it.

**Solution:** `BoardWriter` saves each change as one event under the board plan's lock. The event holds the steps and the cycles. The engine and five tables are then brought level with it. A later command builds the boards again from the events, or from a snapshot and the events after it.

**Usage:**
```go
writer := networkengine.NewBoardWriter(events, networkengine.NewPostgresBoardStore(pool), snapshots, engine, locker)

result, err := writer.Join(ctx, networkengine.BoardJoinRequest{StructureID: boards, UserID: recruit, Actor: actor})
if result.ReleaseErr != nil {
	reportUnlock(result.ReleaseErr) // the caller's own step. Set on the error path too
}
var refused *networkengine.RefusedError
if errors.As(err, &refused) {
	return askAgain(refused.Code) // the caller's own step
}
if err != nil {
	return err // not known to be saved
}
if result.ProjectionErr != nil {
	return reportSaved(result.EventID, result.ProjectionErr) // saved. The next write or load tries it again
}
```

**Notes:**
- Build a new writer over a new worker for each call, as UC-NET-055 says.
- Call `Create` first, with a plan from `config.Pipeline.Load`, the ID of its board plan structure, and a unilevel tree for the sponsors.
- A person has to be in the sponsor tree to join. Someone who has left the tree can still cycle, return and leave.
- `Leave` can find that a cycle finished the person first. The event is saved and `LeaverFinished` is true.
- `Compress` refuses an empty list with `invalid_request`. It skips people who have no seat. It sets `Unchanged` and saves nothing when no board has to change.
- A `ProjectionErr` does not undo the save. After a `ProjectionErr` from any call but `Reject`, do not send the request again. The next write or load tries the event again.
- After a `ProjectionErr` from `Reject`, call `Reject` again with the same `EventID`. Writes and loads refuse with `RejectionPendingError` until then.
- An `AppendOutcomeUnknownError` means the event may have been saved. It names the stream, the version and the event ID. Look for that event before you send the request again.
- A request ID does not stop you from saving the same change again. Suppose a person leaves and later joins again. Sending the first leave again saves a new event and removes them. Sending a `CycleOne` again cycles the next full board, if there is one.
- `Leave`, `Compress`, `Dissolve`, `CycleOne` and `Reject` need a reason.
- `CycleOne` starts with the oldest full board, and leaves the other full boards. When the returning person fills a board, that board cycles too, up to `max_cascade_depth`. Use `CycleOne` when every other change is refused with `change_too_large`.
- `Dissolve` refuses a full board, and the last one.
- A structure ID is a UUID that no tree, streamline or board plan uses. Each writer refuses an ID that another kind uses. The code is `structure_id_in_use`. Two creates at the same moment cannot both save an ID. When a board plan already uses the ID, `Create` answers `board_plan_already_exists`.
- Read `Warnings`. One of them can say that a person's sponsor is not in the sponsor tree. With `bottom` seating, only a joiner's own sponsor is checked.
- `Reject` clears a last event that cannot be read, or that the engine refuses. It does not clear one that only the tables refuse. It refuses `board.created`.
- Board events give no notices.
- No command calls the writer yet.
- Related: UC-NET-050, UC-NET-055, UC-NET-056, UC-NET-058.

### UC-NET-053: Linking a plan structure to its saved structure

**Added:** Unreleased (MLM-774)
**Files:** `internal/networkengine/structure_linker.go`, `internal/networkengine/structure_resolver.go`, `internal/networkengine/structure_link_store.go`, `migrations/000018_create_structure_links.up.sql`

**Problem:** A plan says how each structure pays. It does not say which saved tree, streamline or board plan holds its people.

**Solution:** `StructureLinker` stores a link from a plan structure's ID to the UUID of a saved tree, streamline or board plan. The link also holds a person and a reason. `StructureResolver` reads the links for a plan and returns the `ResolvedStructures` that the pay and rank calls take.

**Usage:**
```go
if _, err := linker.Link(ctx, networkengine.LinkRequest{
	PlanID: teamBonusID, PlanType: "unilevel", SavedID: treeID, Actor: actor, Reason: "launch",
}); err != nil {
	return err
}

resolved, err := resolver.Resolve(ctx, plan)
if err != nil {
	return err
}
// Rank evaluation takes what is linked.
if _, err := driver.EvaluatePeriod(ctx, resolved.Linked(), date); err != nil {
	return err
}

// A commission run needs every structure.
structures, err := resolved.ForRun()
var missing *networkengine.UnresolvedStructuresError
if errors.As(err, &missing) {
	return askForLinks(missing.Structures) // the caller's own step
}
if err != nil {
	return err
}
result, err := client.CalculateUnilevel(ctx, structures.Resolved(), teamBonusID, req)
if err != nil {
	return err
}
return savePay(result) // the caller's own step
```

**Notes:**
- **A commission run never uses `Linked()`.** It can leave out a structure. A run that skips the missing entries pays the rest and reports no error. `RunInputs` takes only what `ForRun` returns.
- A rerun passes `SavedIDs()` of the run store's `LastUses` to `ResolveRecorded`, to get the saved structures that the period's earlier runs used. "What A Commission Run Records" in `docs/development/network-engine.md` has every step.
- The worker must already hold the plan and every tree and streamline a call reads. `Resolve` loads none of them.
- A rename keeps the link, because the plan structure's `id` stays. A structure with a new `id` has no link, even when it takes an old name.
- Two plans that share an `id` share its link. Give a copied plan new IDs (UC-NET-050).
- `Link` and `ReplaceLink` first refuse a saved structure of a kind that `PlanType` cannot use. The caller takes `PlanType` from the plan. Nothing else checks that it is the structure's type.
- After that check, `Link` answers a repeat with the link that is there. It refuses another saved structure with a `*LinkExistsError`.
- `ReplaceLink` needs the UUID it expects to replace. Read a `*LinkChangedError` before asking again. Someone else may have replaced the link.
- The store keeps a replaced link. `LinkHistory` returns every link, oldest first.
- A replaced link changes what the first run of a period uses. A rerun that uses `ResolveRecorded` keeps the recorded saved structure. UC-NET-054 covers carried volume.
- A plan structure's type can change if its tree can serve the new type. One example is unilevel to stairstep. For any other change, `ForRun` refuses the plan.
- `Link` returns a `*SavedStructureNotFoundError` for a UUID that no saved tree, streamline or board plan has. The error names each stream it read. `Link` checks `PlanType` first. An unknown type gets a plain error.
- `mlmforge links` does this from the command line (UC-NET-057).
- Related: UC-NET-050, UC-NET-055, UC-NET-057.

---

### UC-NET-054: Deciding what to do with volume carried on another tree

**Added:** Unreleased (MLM-774)
**Files:** `internal/networkengine/carry_plan.go`, `internal/networkengine/commission_carry_forward.go`, `internal/networkengine/run_structures.go`

**Problem:** A binary structure carries unmatched volume into the next period. That volume belongs to positions in one tree. When the plan structure moves to another tree, the engine drops what the new tree does not hold and reports nothing.

**Solution:** Each carried entry names the saved structure it was earned on. `PlanCarry` compares that with the one the run will use. When they differ and a position holds volume, it returns a `*CarryChoiceNeededError` until the caller passes a choice that is allowed. `drop` always is. `keep` needs the run to use a binary tree. The run saves the choice and the volume it did not use.

**Usage:**
```go
// earlier is the active run of the period before. Its status is complete.
carried, err := networkengine.ParseCarryForward(earlier.CarryForward)
if err != nil {
	return err
}
carry, err := networkengine.PlanCarry(networkengine.CarryInputs{
	Carried: carried, Structures: set, Choices: choices, Held: positions,
})
var needed *networkengine.CarryChoiceNeededError
if errors.As(err, &needed) {
	return askForChoices(needed.Undecided) // the caller's own step
}
if err != nil {
	return err
}
req.CarryForward = carry.Use(teamBonusID)
```

**Notes:**
- Pass the same `CarryPlan` to `CreateRun` or `ReplaceRun`. They refuse one that was planned for another set.
- `Held` maps a saved structure to its node UUIDs. `keep` needs the one the run will use. **Give the full list.** Volume of a position that is not in it goes unused. No error says so.
- A rename needs no choice. A new `id` with an old name gets no volume. When the plan no longer has the old `id`, volume carried on it needs a `drop`.
- A record in version 1 is refused. It is keyed by name.
- Related: UC-NET-015, UC-NET-053.

---

### UC-NET-055: Saving a streamline and its changes

**Added:** Unreleased (MLM-1234)
**Files:** `internal/networkengine/streamline_writer.go`, `internal/networkengine/streamline_kind.go`, `internal/networkengine/streamline_events.go`, `internal/networkengine/streamline_store_postgres.go`, `migrations/000020_create_streamlines.up.sql`

**Problem:** A streamline has to outlive the engine process, with a record of who changed it.

**Solution:** `StreamlineWriter` saves each change as one event under the streamline's lock. The engine and four tables are then brought level with it. A later command builds the streamline again from its events, or from a snapshot and the events after it.

**Usage:**
```go
writer := networkengine.NewStreamlineWriter(events, networkengine.NewPostgresStreamlineStore(pool), snapshots, engine, locker)

// actor.RequestID is a UUID the caller saved before the first try. Every retry uses it again.
result, err := writer.Join(ctx, networkengine.StreamlineJoinRequest{
	StructureID: streamline, UserID: recruit, SponsorID: sponsor, Actor: actor,
})
if result.ReleaseErr != nil {
	reportUnlock(result.ReleaseErr) // the caller's own step. Set on the error path too
}
var unrecorded *networkengine.RefusalNotRecordedError
if errors.As(err, &unrecorded) {
	var taken *platform.DuplicateEventIDError
	if errors.As(err, &taken) && unrecorded.ReadErr == nil {
		return askWithNewID(err) // another event has the request ID
	}
	return retryLater(actor.RequestID, err) // refused, and the refusal was not confirmed as stored
}
var refused *networkengine.RefusedError
if errors.As(err, &refused) {
	return askAgain(refused.Code) // the caller's own step
}
if err != nil {
	return err // it can say that the event was saved. A retry uses the same request ID
}
if result.ProjectionErr != nil {
	return reportSaved(result.EventID, result.ProjectionErr) // saved. The next write or load tries it again
}
```

**Notes:**
- Build a new writer over a new worker for each call. A call that builds the streamline leaves it in the engine. A later call through that engine that has to build it again fails with `TREE_EXISTS`.
- Call `Create` first, with the `StreamlineSettings`. A person joining an empty streamline names no `SponsorID`. Anyone joining one with people in it must name one of them.
- **Save the request ID before the first try. Use it on every retry.** If an earlier try saved the change, a retry saves nothing new. When that retry returns no error, `EventID` and `Version` are the saved event's. `AlreadySaved` is usually true. It can be false when two tries ran at the same moment. If no try saved it, the retry runs the request again and can save it. A request sent with a new ID is a new change.
- An `AppendOutcomeUnknownError` means the event may have been saved. It names the stream, the version and the event ID. Send the same request again with the same request ID. For `Reject`, call it again with the same `EventID`.
- A `ProjectionErr` does not undo the save. The next write or load tries the event again. So does the same request sent again.
- A repeat does not undo a newer change. Suppose one request sets a total to 4 and a later one sets it to 1. Sending the first request again leaves the total at 1.
- **Read the person's streams before you send a `SetAllowance` again.** One that saved no change did not use up its request ID. Sending it again can undo a newer change.
- Use one request ID for one request. The code is `request_id_reused` when the ID already saved something else. That first change stays saved. The code is `request_rejected` when `Reject` cleared the request's event. In both cases this request's change does not stand. Send the request with a new request ID if you still want it.
- Some errors say that the event was saved and that whether it was rejected is unknown. Send the same request again with the same request ID.
- A write can return no error although its event is rejected a moment later. That takes a writer that lost its lock. The same request sent again is refused with `request_rejected`.
- After any other refusal, the request can be sent again with the same ID. It runs again, unless another try saved it. A write that loses its lock can be refused although another try saved the change. The same request sent again then returns `AlreadySaved`.
- `Create`, `Join`, `Remove` and `SetAllowance` always refuse a version 5 UUID as a request ID. The `EventID` of a change they saved is one. The code is `invalid_request`, unless the call is refused for something else first, such as `streamline_not_found`.
- After a `ProjectionErr` from `Reject`, call `Reject` again with the same `EventID`. Writes and loads refuse with `RejectionPendingError` until then.
- Check for `RefusalNotRecordedError` before `RefusedError`. A `RefusalNotRecordedError` also matches `*RefusedError`.
- Suppose a refused join was saved. A join on another streamline, or one that names another person or sponsor, then uses its request ID. It is refused with the same code. That join returns `RefusalNotRecordedError`. Its refusal is not saved. Send it with a new request ID.
- `SetAllowance` sets `Unchanged` and saves nothing when the person already has that total. A repeat of it runs again.
- A structure ID is a UUID that no tree or board plan uses. `Create` refuses the ID of either. The tree's `AddRoot` and the board plan's `Create` refuse a streamline's. The code is `structure_id_in_use`. Two creates at the same moment cannot both save an ID.
- `Remove` and `Reject` need a reason. So does a join that names its enrollment time.
- Enrollment times are cut to whole seconds before the change is planned.
- `Reject` clears a last event that can never be applied. It refuses `streamline.created`.
- Streamline events give no notices.
- Some errors say to run `mlmforge streamline rebuild-tables`. The stored rows are then missing, differ from the events, or are more than one event behind. UC-NET-060 says how to put them right.
- `mlmforge streamline` calls the writer from the command line (UC-NET-059).
- To pay a saved streamline, link a plan structure to it (UC-NET-053).
- Related: UC-NET-027, UC-NET-044, UC-NET-051, UC-NET-052, UC-NET-053, UC-NET-056, UC-NET-059, UC-NET-060.

---

### UC-NET-056: Saving a new kind of structure

**Added:** Unreleased (MLM-1234)
**Files:** `internal/networkengine/writer_core.go`, `internal/networkengine/writer_core_reject.go`, `internal/networkengine/writer_core_repeat.go`, `internal/networkengine/writer_core_replay.go`, `internal/networkengine/writer_core_snapshot.go`

**Problem:** Trees, streamlines and boards need the same care when they are saved. Each needs one lock, one event at a time, recovery after a stop, and snapshots.

**Solution:** `writerCore` does that work for any kind of structure. A kind says how its rows, events and engine calls differ, through `structureKind`, `kindFacts` and `replayKind`. A writer embeds the core and adds one method for each request.

**Usage:**
```go
// planSteps and payloadOf stand for the kind's own code. meta comes from newTreeEventMetadata.
return w.write(ctx, structureWrite[StreamlineSettings]{
	id:    id,
	shape: settings,
	plan: func(ctx context.Context, settings StreamlineSettings) (platform.NewEvent, writeCheck, error) {
		steps, err := planSteps(ctx, settings) // reads the loaded structure, and has the engine check the steps
		if err != nil {
			return platform.NewEvent{}, nil, err
		}
		if len(steps) == 0 {
			return platform.NewEvent{}, nil, errNothingToChange
		}
		event, err := newTreeEvent(EventTypeStreamlineChanged, payloadOf(steps), meta)
		return event, nil, err
	},
	repeat: repeat, // from newRepeatCheck. Without it, a repeated request runs again.
})
```

**Notes:**
- "To add a kind" in `docs/development/network-engine.md` lists the steps.
- Use `plan` when the change depends on the loaded structure. Use `build` when it does not. `build` must return a check.
- A `plan` that has already checked its steps returns a nil `writeCheck`.
- Set `repeat` to save one change per request ID. `newRepeatCheck` makes it from the request ID and a function that says how two requests differ. The core then sets the event's ID.
- `newTreeEvent` builds an event for any kind, whatever its name says.
- A writer makes one call per structure per engine, as UC-NET-055 says.
- `OnReplayProgress` sets a function that gets the progress of a long replay. It is optional. Set it before the first call.
- A new exported method on `TreeWriter` needs an entry in `tree_writer_nil_tree_id_test.go`. This includes a method that `TreeWriter` gets from the core. Put it in `nilTreeRequests` when it refuses the nil tree ID, and in `allowed` when it does not. `TestTreeWriter_EveryExportedMethodHasANilTreeIDDecision` fails without one. A `-run` filter can leave that test out.
- The core's own messages take the kind's noun. `TestWriterCore_NamesNoTreeInItsStrings` fails when one says "tree".
- Related: UC-NET-037, UC-NET-052, UC-NET-055.

---

### UC-NET-057: Linking plan structures from the command line

**Added:** Unreleased (MLM-1328)
**Files:** `cmd/mlmforge/links.go`, `internal/config/embedded_schema.go`, `schemas/schemas.go`

**Problem:** A plan cannot pay until each of its structures is linked to a saved structure. An operator needs to make those links, correct a wrong one, and see who made each one.

**Solution:** `mlmforge links` has four commands. `list` shows what each structure of a plan links to. `create` makes a first link. `replace` points a structure at another saved structure. `history` shows every link a structure has had.

**Usage:**
```bash
mlmforge links list --plan plan.yaml
mlmforge links create --plan plan.yaml --plan-structure-id "$STRUCTURE" --saved-id "$TREE" --admin-id "$ADMIN" --reason "launch"
mlmforge links replace --plan plan.yaml --plan-structure-id "$STRUCTURE" --current-saved-id "$TREE" --saved-id "$OTHER_TREE" --admin-id "$ADMIN" --reason "wrong tree"
mlmforge links history --plan-structure-id "$STRUCTURE"
```

**Notes:**
- A plan structure is named by its `id` in the plan file. The commands never match a name.
- The saved ID of a tree is the `--tree-id` it was made with. No command lists the saved trees, streamlines or board plans.
- `create` refuses when the structure is linked to another saved structure. Use `replace` to change that link.
- The admin ID is recorded as unverified. Nothing checks who runs the command.
- `replace` refuses when the active link is not the one `--current-saved-id` names. It prints the active one. Someone else may have replaced the link. Or an earlier try of yours was saved. Read `links history` before you run it again.
- A replaced link changes what the first run of a period uses. A rerun that uses `ResolveRecorded` keeps the saved structure that the period's earlier run recorded (UC-NET-053). A rerun on another one is refused until the caller accepts it (UC-NET-015).
- The binary holds the plan schema. `config.NewEmbeddedPipeline` checks a plan without a schema file. Use it in any command that takes a plan.
- "An exit code says whether the operation asked for was performed" in `docs/development/cobra-commands.md` has the exit codes.
- Related: UC-NET-015, UC-NET-044, UC-NET-050, UC-NET-053, UC-NET-054, UC-NET-059.

---

### UC-NET-058: Paying a board plan from its saved cycles

**Added:** Unreleased (MLM-1235)
**Files:** `internal/networkengine/board_writer.go`, `internal/networkengine/wire_types.go`, `internal/period/period.go`, `engine/network-engine/src/commission/board_plan.rs`

**Problem:** A board plan pays for each cycle. A run has to pay every cycle of its period once, at the rates of the right plan structure.

**Solution:** `BoardWriter.SavedCycles` returns the cycles a board plan saved in a period. `CalculateBoardCommissions` pays them at the rates of one plan structure. Each cycle names the board plan it came from. The worker refuses the whole request when one came from another. The worker applies the plan's commission eligibility rules to each cycled member. A member who fails one is paid 0, and the earning's `FailedEligibilityRules` names the rules.

**Usage:**
```go
// structures is the RunSet that ForRun returned.
saved, ok := structures.Resolved().Get(salesBoardID)
if !ok {
	return fmt.Errorf("the run has no plan structure %s", salesBoardID)
}
zones, err := platform.NewTimeZoneStore(pool).Load(ctx)
if err != nil {
	return err
}
start, end := periods.Bounds(date, zones) // periods is the plan's *period.Sequence, and date is a day in the period
cycles, err := boards.SavedCycles(ctx, saved.SavedID.String(), start, end) // boards is a *networkengine.BoardWriter
if err != nil {
	return err
}
inputs, err := provider.InputsFor(ctx, periods.Label(date)) // provider is the run's PeriodInputProvider
if err != nil {
	return err
}
result, err := client.CalculateBoardCommissions(ctx, structures.Resolved(), salesBoardID,
	networkengine.CalculateBoardCommissionsRequest{CycleEvents: cycles, Distributors: inputs.Distributors})
if err != nil {
	return err
}
return savePay(result) // the caller's own step
```

**Notes:**
- The period starts and ends in the company's time zone. UC-PLATFORM-008 reads it.
- `SavedCycles` refuses a period that has not ended, with the code `period_not_ended`. It does not wait for the payout lag.
- Take the board plan's ID from the run's set, as above. With another board plan's ID, the cycles can come back empty. The worker then pays nobody and reports no error.
- Send all of a period's cycles in one request per plan structure. Leave `PeriodCycleCounts` empty. `max_cycles_per_period` counts the cycles in the request. Two requests can pay a member past it, with no error.
- Send the `Distributors` of the run's own period, the one the cycles were saved in. (MLM-1271)
- Give every cycled member an entry, including one who later left the board or the company. A missing member refuses the whole request with `CALCULATION_ERROR`.
- A negative `personal_volume` in any entry refuses the whole request with `CALCULATION_ERROR`. Two keys that name one member refuse it with `INVALID_PARAMS`.
- An ineligible cycle still counts toward `max_cycles_per_period`, and the board still splits.
- `SavedCycles` refuses a board plan whose stored rows are not level with its events. Call `BoardWriter.Load`, then read again. When `Load` returns a `*RejectionPendingError`, call `Reject` first.
- A `CycleOne` that is sent again saves an extra cycle. `SavedCycles` returns it like any other, and a request ID does not stop it. MLM-1369 has the fix. It comes before anything pays people from these cycles.
- When two plan structures link to one board plan, pay each of them with the same cycles.
- The worker has to hold the plan. It does not have to hold the board plan.
- `ResultFromBoardCycleEarning` turns an earning into a row that the run store saves.
- Nothing pays a board plan from a command yet.
- Related: UC-NET-050, UC-NET-053, UC-NET-056.

---

### UC-NET-059: Working on a saved streamline from the command line

**Added:** Unreleased (MLM-1326)
**Files:** `cmd/mlmforge/streamline.go`, `cmd/mlmforge/streamlinewrite.go`, `cmd/mlmforge/streamlineshow.go`, `cmd/mlmforge/streamlinereject.go`, `cmd/mlmforge/structurereport.go`, `internal/networkengine/streamline_lookup.go`, `internal/config/streamline.go`

**Problem:** An operator needs to create a saved streamline, change it, look at it, and repair one that no longer loads.

**Solution:** `mlmforge streamline` has eight commands. `create`, `join`, `remove` and `set-allowance` change a streamline. `show` prints what is stored. `load` rebuilds the streamline and checks it. It also applies the last saved event when the stored rows are one event behind. When that event is a rejection, it refuses instead and names `reject-event`. `reject-event` clears a last event that cannot be applied. `rebuild-tables` replaces the stored rows (UC-NET-060).

**Usage:**
```bash
mlmforge streamline create --streamline-id "$STREAMLINE" --plan plan.yaml --plan-structure-id "$STRUCTURE" --admin-id "$ADMIN" --reason "launch"
mlmforge streamline join --streamline-id "$STREAMLINE" --user-id "$FIRST" --admin-id "$ADMIN"
mlmforge streamline join --streamline-id "$STREAMLINE" --user-id "$PERSON" --sponsor-id "$FIRST" --admin-id "$ADMIN"
mlmforge streamline set-allowance --streamline-id "$STREAMLINE" --user-id "$FIRST" --total 2 --admin-id "$ADMIN" --reason "new rank"
mlmforge streamline show --streamline-id "$STREAMLINE" --user-id "$PERSON"
mlmforge streamline show --streamline-id "$STREAMLINE" --stream-id 1
mlmforge streamline remove --streamline-id "$STREAMLINE" --user-id "$PERSON" --admin-id "$ADMIN" --reason "asked to leave"
mlmforge streamline load --streamline-id "$STREAMLINE"
mlmforge streamline reject-event --streamline-id "$STREAMLINE" --event-id "$EVENT" --admin-id "$ADMIN" --reason "cannot apply"
```

**Notes:**
- **To run a change again after a failure, pass the first run's request ID in `--request-id`.** Each command that appends prints that ID on stderr. Without it, a second run asks for a new change.
- A second run with the same ID saves nothing when the first one saved the change. It prints the first run's event. A `join` also prints the saved enrollment time. The second run is refused if the first run's event was rejected. The change then needs a new request ID.
- **Before you run `set-allowance` again, check the person's streams with `show`.** A run that saved no change did not use up its request ID. Running it again can undo a change that was made since. `show --user-id` does not say which streams are frozen.
- Use one request ID for one join. A join whose sponsor is not in the streamline is refused, and the refusal is saved under that ID. A join on another streamline, or one that names another person or sponsor, can be refused for the same reason with that ID. It then exits 4, and its refusal is not saved. Leave out `--request-id` for a different join.
- `reject-event` takes no `--request-id`. Run it again with the same `--event-id`. Once a later change is saved, that run is refused.
- Run `rebuild-tables` when an error names it. `load` cannot put those rows right. Follow the steps in UC-NET-060. They start with a backup.
- `create` reads the three settings from the plan structure's `streams` block. It refuses a structure with no such block. A later edit to the plan file does not change a saved streamline.
- A person who joins an empty streamline names no `--sponsor-id`. Anyone else has to name a person who is in the streamline.
- `show` reads the stored rows and the last saved event. It starts no worker and takes no lock.
- `show --user-id` prints one person's sponsor, the streams they sit in and the streams they own.
- `show --stream-id` prints one open stream's people from the top down, each with their sponsor. It cannot be used with `--user-id`.
- The admin ID is recorded as unverified. Nothing checks who runs the command.
- To pay the streamline, link a plan structure to it with `mlmforge links create` (UC-NET-057).
- "An exit code says whether the operation asked for was performed" in `docs/development/cobra-commands.md` has the exit codes.
- Related: UC-NET-055, UC-NET-057, UC-NET-060.

---

### UC-NET-060: Rebuilding a streamline's stored rows

**Added:** Unreleased (MLM-1326)
**Files:** `cmd/mlmforge/streamlinerebuild.go`, `internal/networkengine/streamline_rebuild.go`, `internal/networkengine/writer_core_rebuild.go`, `internal/networkengine/streamline_store_rebuild.go`, `internal/networkengine/row_differences.go`

**Problem:** A streamline's stored rows can be lost or wrong while its saved events are right. A rollback of migration 000020 is one cause.

**Solution:** `mlmforge streamline rebuild-tables` writes one streamline's rows again from all its saved events, under its lock. It checks the new rows against the worker's streamline and prints what differs from the old rows. Then it replaces them, all at once or not at all.

**Usage:** Look at the versions and make a backup first.
```bash
mlmforge streamline show --streamline-id "$STREAMLINE"
pg_dump --data-only -t streamlines -t streamline_streams -t streamline_seats -t streamline_members "$DATABASE_URL" > "streamline-rows-$(date +%s).sql"
```

Go on only when the backup worked and the streamline version is not higher than the one its saved events end at.
```bash
set -o pipefail
mlmforge streamline rebuild-tables --streamline-id "$STREAMLINE" 2>&1 | tee -a "rebuild-$STREAMLINE.txt"
mlmforge streamline load --streamline-id "$STREAMLINE"
```

**Notes:**
- **Stop when `show` prints a streamline version higher than the one its saved events end at.** Its note gives both versions. With no note, the two are equal. `load` gives them in its error and names no command. When `show` itself fails, run `load`. An error that names `rebuild-tables` means that the version in `streamlines` is not ahead. Saved events may have been lost. A rebuild deletes what is left of those changes. Find out why first.
- **Stop when the backup holds a version higher than the last saved event's.** Check this when `show` says that the stored streamline records no version. Its `streamlines` row is gone then. Rows of the other three tables can be left. Their `opened_version`, `closed_version`, `seated_version`, `joined_version` and `left_version` columns hold versions. After a rollback of migration 000020 no rows are left. You can skip this then.
- **Back up the four tables before you rebuild. Check that the backup worked.** The command prints the old rows and replaces them in one run. It lists at most 20 for each table. After a rollback of migration 000020 there are no old rows. You can skip this then.
- **Keep the output of every run.** Check first that the file can be written. The rebuild goes on when `tee` cannot open it. `tee -a` adds to the file. A second run does not erase the first.
- The command saves no event and records no admin.
- For each table it prints how many rows were missing, extra or different. It also prints up to 20 of those rows as JSON. Extra rows come first, then different ones, then missing ones. The events cannot give the old values of the first two again.
- Read the differences for people who left and streams that closed yourself. Nothing else checks those rows.
- It exits 0 when it replaced the rows, and when nothing differed. Stdout says which. Without `pipefail`, the shell reports the exit code of `tee`.
- It exits 1 on any failure. When the rebuild itself fails, the error says that no row was changed. An error from before that does not say so. A bad flag is one example. When the commit returned an error, it says that the outcome is unknown. Run the command again then. When the second run says that nothing differed, the rows match the events. The first run has the list of old rows.
- When it finds that a change was saved while it ran, it refuses. Run it again.
- It cannot help when the worker refuses a saved event. The error names the event. `reject-event` clears a last event that cannot be applied, when the stored rows match the events before it.
- When the rows are missing, wrong or too far behind and the last event is bad, neither command can fix the streamline. **Do not delete the event.** Keep both errors and give them to a developer.
- An error can name `reject-event` for a rejection that is already saved. `reject-event` cannot help when the stored version is one below the rejection's. It then reports each time that the rejection was not projected. Run `rebuild-tables` instead. MLM-1377 has how that happens.
- `load` can fail to apply the last event because leftover rows are in the way. A duplicate key error is one sign of this. That error names no command. A rebuild puts such rows right too.
- **Run it when the streamline is quiet.** Another change to that streamline waits up to 30 seconds. Then it fails and changes nothing. A long rebuild can take longer than that. On 2026-12-28 a rebuild from empty tables took about 20 seconds for 100,000 joins. It took about 36 seconds when 50,000 of those people had then left.
- After a rollback of migration 000020, apply it again. ADR-021 in `DEVELOPMENT.md` has a query that lists the streamlines with no rows. Run the command once for each.
- Board plans have no such command. MLM-1364 is the ticket for one.
- Related: UC-NET-055, UC-NET-059.

---

### UC-NET-061: Separate worker signals from replies

**Added:** Unreleased
**Files:** `internal/networkengine/transport_stdio.go`, `internal/networkengine/signal.go`

**Problem:** The worker can write telemetry before a reply on the same stdout pipe. Reading one line per request can give a caller a log event as its result.

**Solution:** Let `StdioTransport.readLoop` own stdout. For each request, `Call` forwards signal frames to the optional handler and keeps reading for the response.

**Usage:**
```go
transport, err := networkengine.NewStdioTransport(binary,
	networkengine.WithSignalHandler(onSignal))
if err != nil {
	return err
}
defer transport.Close()
reply, err := transport.Call(ctx, op, params)
if err != nil {
	return err
}
return consume(reply)
```

**Notes:** The handler runs synchronously, so keep it short. If cancellation interrupts the wait for a reply, replace the transport. It marks itself closed to keep a late response from reaching the next caller.

---

### UC-NET-062: Limit walk records and steps before decoding a commission result

**Added:** Unreleased
**Files:** `internal/networkengine/commission_walk_limits.go`, `internal/networkengine/commission_walk_limits_test.go`

**Problem:** A result can exceed the step budget even when each individual commission walk is small.

**Solution:** Decode into `CommissionCalculationResultDTO`. Its `UnmarshalJSON` uses `checkWalkLimits` to count records and total steps across the result before building the full walks.

**Usage:**
```go
var result networkengine.CommissionCalculationResultDTO
if err := json.Unmarshal(reply, &result); err != nil {
	return fmt.Errorf("decode commission result: %w", err)
}
return publish(result)
```

**Notes:** Discard the result on any error. A failed count can leave an earlier value in a reused destination. The check limits walk counts, so callers still need to consider the size of the raw response.
