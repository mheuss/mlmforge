# Config Types: Go and Rust Alignment

The compensation plan config rides on two type systems. Plans are authored in YAML, validated against a JSON schema, decoded into Go structs (`internal/config/`), and round-tripped to Rust as JSON for the commission engine (`engine/network-engine/src/config/`).

For every config field, three layers must agree on what's valid:

1. **JSON schema** (`schemas/compensation-plan.schema.json`) — the contract for plan authors. First validation gate.
2. **Go field type** (`internal/config/types.go`) — second gate, runs at YAML unmarshal.
3. **Rust field type** (`engine/network-engine/src/config/`) — final gate, runs at JSON deserialize via serde.

Drift between layers causes silent failures. The patterns below avoid them.

## Field types must match byte-widths

A Go field that mirrors a Rust `u8` should be `uint8`, not `int`. A Go `int` will accept `300` at YAML unmarshal, then either truncate or fail when round-tripped to Rust's `u8`. Catch the error at the Go layer where the user gets a clear unmarshal error, not at the Rust FFI boundary where the error is opaque.

The same rule applies to `u16` ↔ `uint16`, `u32` ↔ `uint32`, etc. If you find yourself typing `int` to mirror an unsigned Rust type, stop.

Recent precedents:
- `GenerationCommissionConfig.MaxGenerations`: `int` → `uint8` (HEU-425)
- `BreakawayGenerationConfig.MaxGenerations`: `int` → `uint8` (HEU-425)

This file covers the compensation-plan config. The Go and Rust wire DTOs are a
second surface with the same rule and a different guard: `TestWireTypesNarrowMirrors`
pins them by reflection rather than from a manifest.

HEU-606 found 14 fields that had already widened on that surface. A Go-side
search for narrowly-typed fields cannot find those, because they no longer look
narrow. UC-NET-020 records the method that can.

## Map types: declare the value type explicitly

For maps that round-trip to Rust `BTreeMap<K, V>`:
- Go: `map[string]uint8` (or matching value type), not `map[string]int` or `map[string]any`
- JSON schema: declare `additionalProperties: {type: integer, minimum: ..., maximum: ...}` on the value type
- Use `omitempty` on the JSON/YAML tags **when the Rust mirror has `#[serde(default)]`** so an empty map round-trips cleanly. When it does not (e.g. `additional_per_rank` / Rust `additional_streams`), keep the field required and present instead — see "Fail-loud validation on bypass paths" below.

Empty maps and absent fields must produce identical results at every layer. Add a regression test for this when the field is added — three configurations (explicit empty, default-constructed, populated-with-no-op-values) should produce identical engine output. A test that compares only empty maps against each other proves nothing.

## Mirroring a tagged Rust enum as a Go flat struct

When a Rust config type is an internally-tagged enum (`#[serde(tag = "type")]`), the Go mirror is a flat struct. It has a `Type` discriminator field plus every variant's fields side by side.

Do not put `omitempty` on the variant fields. Go marshals the non-selected variant's field as a zero value. Rust serde ignores that extra field when it deserializes the tagged enum. `omitempty` would instead drop a legitimate zero value, such as a real `min_personal_volume: 0`. The Rust field has no `serde(default)` to recover it.

The JSON schema discriminates the variants with `oneOf`. Each branch pins the discriminator with `const`. Each variant's own field carries a constraint strict enough that a zero-valued non-selected field cannot satisfy the wrong branch. For example, `min_rank` carries `minLength: 1`. The empty-string `min_rank` that Go emits on a `contains_personal_volume` predicate then fails the `contains_rank` branch, so `oneOf` stays unambiguous.

Test the wire shape from both sides. A Go test should assert the marshaled JSON carries the zero-valued non-selected field. A Rust test should deserialize that exact Go-emitted payload. Neither half can drift silently.

The Go-side assertion must pair `assert.Contains(t, m, key)` with `assert.Nil(t, m[key])`. `assert.Nil(t, m[missing])` on a `map[string]any` passes whether the key is JSON `null` OR absent, so `Nil` alone does not catch a future `omitempty` regression that drops the key. The two assertions together pin both "key present" and "value is null."

```go
// Catches both shape drift modes:
//   - value changes from null to a real value: Nil fails
//   - omitempty regression drops the key:      Contains fails
assert.Contains(t, m, "differential")
assert.Nil(t, m["differential"])
```

Reference: `LegPredicate` (HEU-444), `OverrideStrategy` (HEU-428).

## Schema additions are mandatory for new fields

When you add a field to a Go config struct that gets serialized:

1. Add the field to `schemas/compensation-plan.schema.json` under the appropriate `$defs` entry
2. Add a fixture exercising it to `internal/config/testdata/valid/`
3. Register the fixture in the hardcoded lists. `TestSchemaValidatesAllValidFixtures` (`schema_test.go`) and `TestPipelineAllValidFixtures` (`pipeline_test.go`) both iterate explicit slices. Fixtures are not auto-discovered.

The schema is what tells plan authors when they typo a field name. Every object in it has `additionalProperties: false`. A plan that sets a field the schema lacks is refused (MLM-1352). Maps keyed by names the author picks are the exception. A key that belongs to another variant also passes. Nothing inside it is checked (MLM-1355). A new field goes into the schema before any plan can use it. Go does not catch typos itself. Of the plan's types, Rust uses `deny_unknown_fields` on only `StructureQualification` (HEU-960) and `MinOverride`.

A structure also refuses a `structure` or `pruning` block its type does not have. Only matrix and board plan structures take `structure`. Only a matrix takes `pruning`. Each type's branch in `StructureConfig`'s `allOf` sets the blocks it lacks to `false`. Each branch's `if` requires `type`, so a structure with no type gets one error, `missing property 'type'`. Without that `required`, every branch matches a structure with no type (MLM-1349).

### A new object in the schema

- Give it `"additionalProperties": false`. `TestEveryPlanObjectRefusesUnknownSettings` in `closed_schema_test.go` fails on an object that takes any key.
- A key that only an `allOf`, `oneOf` or `then` branch defines goes in the object's own `properties` as `true`. The branch keeps the key's rules. Without that line, the object refuses the key even where the branch allows it.
- A map keyed by names the author picks gets a schema as its `additionalProperties`. Add its pointer to `TestOnlyMapsKeyedByAuthorNamesTakeAnyKey`.
- Use `additionalProperties`, not `unevaluatedProperties`. Decision 015 says why.
- An unknown setting inside a block that is one branch of a `oneOf` gets more than the refusal. The other branch adds its own error. Most often that branch is null. The error then says the block should be null. Some blocks also repeat the refusal. Examples are a pool's velocity block and a breakaway's `differential` and `fixed_override` blocks. MLM-1356 tracks it. A bad value inside such a block gets the same extra error (MLM-1264). In a test, match the refusal by path and message, as `TestAnUnknownSettingInAnOptionalBlockIsRefusedWhereItIs` does.

### Invalid fixtures: mutate a valid one

The steps above cover valid fixtures. Invalid ones work differently. They are registered in no list, and each gets its own named test.

Build them by mutating a valid fixture rather than hand-writing a standalone file:

```go
base := readFixture(t, "valid/streamline-plan.yaml")
require.Empty(t, p.validateSchema(base), "base fixture should validate cleanly")

over := replaceInYAML(t, base, level1Valid, level1+"5.0")
```

The `require.Empty` line is the point. It re-proves on every CI run that the base is valid apart from the mutation, so the test cannot pass for an unrelated reason. A hand-written invalid fixture can only assert that once, by hand, at authoring time. When the schema later tightens, that file can start failing for a second reason. The test stays green while the constraint it was written to pin is gone.

`replaceInYAML` (`testhelpers_test.go`) replaces the first match and fails the test if the anchor is missing. Anchor on enough lines to be unique. A bare `percent: 0.10` also matches `broad_commission_percent` if that field ever takes the same value.

Worked examples: `TestSchemaRejectsStreamlineLevelOverU8`, `TestSchemaRejectsOverMaxBounds`, `TestSchemaRejectsStreamlinePercentOutOfRange`.

### Plan structures in fixtures need an `id`

Every structure in a plan fixture carries its own `id`. The tests in `plan_fixture_ids_test.go` read the YAML plans, the contract fixtures and the generated engine fixtures. They fail when an `id` is missing, malformed or repeated in one plan.

Fixtures number their structures from `5a000000-0000-4000-8000-000000000001`. In Rust, `test_support::plan_structure_id(1)` gives the same value. A structure added to a copied plan takes the next number.

## Boundary tests for narrow types

For any field with a constrained range (`uint8`, `uint16`, etc.), add a table-driven boundary test:

| Case | Value | Expectation |
|------|-------|-------------|
| zero | 0 | Pass or fail (decide the contract — see HEU-442) |
| max | 255 (for u8) | Pass |
| one above max | 256 | Fail at unmarshal |
| large overflow | 300 | Fail at unmarshal |
| negative | -1 | Fail at unmarshal |

The boundary test enforces the type narrowing. A future refactor that "helpfully" wraps the field in a custom unmarshaler that clamps would break the contract; this test catches it.

## Validation lives in `rules.go`

Cross-field invariants (e.g., "every key in `MaxGenerationsPerRank` must reference a defined rank") belong in `internal/config/rules.go`, not in the schema. The schema validates structure and value ranges; `rules.go` validates relationships between fields.

Pattern to follow: `validateStructureRefs` for reference checks. Look at `Breakaway.Overrides.Differential.RankRates` validation as a template — it uses `ValidationError` with code `undefined_reference` and a JSON-pointer-style path like `/structures/{i}/commission/breakaway/overrides/differential/rank_rates`.

Every check in `rules.go` also follows these rules (MLM-1329):

- In a message, print a name from the plan with `quoteKey`, and a list of names with `listNames`. YAML aliases can repeat one long name many times.
- Walk a map in sorted key order, for example with `slices.Sorted(maps.Keys(m))`. The same plan must give the same errors on every run.
- Call the check from `validateBusinessRules`. That function limits how many errors come back.

## Cross-layer enforcement of byte-width caps

A field whose *value* fits a narrow Rust type (`u8`, `u16`) is handled by the byte-width and boundary-test patterns above. A field whose *collection length* fits a narrow type is different. The schema enforces structure, Go validates relationships, and Rust often does an inner-loop `try_from` that panics if the cap is exceeded. All three layers must agree.

Concrete case from HEU-428: `walk_multi_tier_overrides` derives each tier's 1-based depth floor as a `u8` (`u8::try_from(tier_index + 1)`). A 256th tier panics the calculator. The fix is to enforce the cap consistently at every layer above:

1. **Schema** (`schemas/compensation-plan.schema.json`): add `maxItems: 255` (or `maximum: <upper>` for scalar fields) so plan authors get a clear schema_violation at YAML load.
2. **Go validator** (`internal/config/rules.go`): mirror the cap as a `len(slice) > 255` check, with the same `invalid_value` code as other structural checks. The schema is the first gate but `rules.go` is what runs in tests that bypass schema validation.
3. **Rust engine**: keep the `try_from` as the inner-loop guard. The `.expect(...)` message can now truthfully name the upstream guards.

Pair the cap with two boundary tests at the Go layer:
- The inclusive max (e.g., 255 tiers): must be accepted with zero validation errors.
- One above the max (e.g., 256 tiers): must produce exactly one `invalid_value` error at the slice's path.

Without the matching Go check, the schema alone is the gate. Test fixtures that bypass schema validation (`validateBusinessRules` direct calls) can construct 256+ entries and trip the Rust panic at calculate time. The Go check prevents this.

### Two-sided ranges need four boundary points, at every layer

Two boundary tests are right for a one-sided cap. A two-sided range needs four: over the max, under the min, and both inclusive endpoints.

`StreamlineLevel.percent` is the worked example (HEU-584). It is a fraction in `[0, 1]`, gated by `minimum`/`maximum` in the schema and by `level.Percent < 0 || level.Percent > 1` in `rules.go`. Cover only the out-of-range cases and the comparison stays free to tighten to `<= 0 || >= 1` with the whole suite green. That silently rejects `percent: 0` (no commission at this level) and `percent: 1.0` (full payout), both of which the schema still accepts. Legal config gets refused, and the two Go gates disagree with nothing to catch it.

Pin the endpoints at each layer separately. Endpoint coverage at the schema layer does not constrain `rules.go`, and the reverse holds too. Splitting the out-of-range cases into one test per branch matters for the same reason: a single "out of range" test leaves the other half of the comparison deletable.

## Automated drift guards (HEU-513)

The patterns above are the discipline; four test-time guards enforce them in CI so the contract cannot silently drift again.

- **Width manifest** (`engine/testdata/config_contract/width_manifest.json`): a single source of truth listing each width-constrained field by JSON pointer and its expected `uintN` width. `width_contract_test.go` drives per-field boundary assertions from it, and the manifest doubles as the human-readable index of the whole contract surface.

  **The manifest's `reason` field is unparsed, and a wrong one keeps a field unguarded.** `width_contract_test.go` matches entries by `go_struct` and `go_field` and never reads `reason`, so an `allow_list` exemption carries a free-text justification no test can falsify. HEU-723 found `RankDefinition.Ordinal` exempted as "Rust u32; not a narrow byte-width mirror" when the Rust field is `u16`. The wrong type is what kept it off the guarded list. A plan with `ordinal: 70000` cleared the schema and Go's `int`, then died at Rust serde. That is the opaque cross-boundary failure this contract exists to prevent. HEU-753 moved the field to the guarded list, with a `uint16` Go type and a schema maximum. When you change a field's valid range, re-derive its manifest entry. An exemption outlives its justification silently.

- **AST completeness scan** (`TestConfigContract_NoUntypedIntFields`, `width_contract_test.go`): parses the `internal/config` package AST and fails if any struct field is, or wraps, a signed integer (`int`, `int8`…`int64`) — including behind a pointer, slice, map key, map value, or inline struct. A small allow-list names the genuinely-signed fields. This is what turns "a new field typed `int`" into a red build instead of latent drift. Being AST-only, it does not see a signed int behind a named type (`type Depth int32`) or an embedded field; config wire types use neither today (a `go/types`-based scan would be needed if that changes).

- **Golden fixture guard** (`TestConfigContractFixturesMatchPipeline`, `genfixtures_test.go`): byte-compares each committed `engine/testdata/config_contract/fixtures/*.json` against live `translateToEngine` output, locking the wire shape and key order (`taggedStructure` emits `type` before `config` in each structure; a `map[string]any` would emit them alphabetically. Since HEU-648 both orders deserialize, so this is about keeping the golden bytes stable rather than about parsing. See the comment on it in `translate.go`). The Rust side (`config_width_contract.rs`) loads those same fixtures and asserts they deserialize and reject over-max values, so a `translate.go` change that desyncs the fixtures fails on the Go side before the Rust side reads a stale file. Regenerate intentionally with `REGEN_FIXTURES=1 go test ./internal/config/ -run TestGenerateConfigContractFixtures` (the guard requires the value to be exactly `1`).

- **Rate-map key-width guard**: level-keyed rate maps are Go `map[string]dec.Amount` but Rust `BTreeMap<u8, AuthoredDec>`, so the *key* carries a byte-width too. `validateRateKeyWidths` / `validateU8MapKeys` (`rules.go`) reject a key outside `[0, 255]` or non-numeric, and the schema mirrors the bound with a `propertyNames` pattern. They also reject two spellings of one key in the same map (`duplicate_value`): the pattern is `^0*(...)`, so `"1"` and `"01"` are both valid property names that name one Rust `u8` entry, and one rate would silently win. The engine rejects the same collision (HEU-648). The AST scan above also recurses into map *keys*, so a narrow-key map typed with a signed key is caught too.

**Streamline level keys do not go through this guard.** Rate tables reach `validateU8MapKeys` through `validateRateTableU8Keys`: each structure's table via `getRateTable`, and the fast-start bonus's table directly. `getRateTable`'s switch covers Unilevel, Matrix, Stairstep and Generation and returns `nil` for `StreamlineCommission`. `validateRateKeyWidths` also calls `validateU8MapKeys` directly for the other bonus maps and the generation rates, and none of those calls covers `dynamic_compression`. So a `"1"`/`"01"` collision on `dynamic_compression` never produces `duplicate_value`. It is still rejected, but by `non_sequential_levels` in `validateStreamlineCommission`: the sorted level list becomes `[1, 1, ...]` and fails the `n != j+1` check at index 1. The practical difference is the error the plan author sees. The code is a sequencing one. The message says which level is given more than once. Level 0 is rejected by the schema's `propertyNames` pattern, by `sortStreamlineLevels`, and by `validateStreamlineCommission`'s own `invalid_level_key` check.

Go splits streamline level parity across two files. `validateStreamlineCommission` enforces the set of levels. It sorts a copy of the level keys first. So it is indifferent to order and would accept `[2, 1]`. The order comes from `sortStreamlineLevels` in `translate.go`, which sorts ascending before the array is handed to Rust. The engine's `StreamlineCommissionConfig::validate` checks for a contiguous ascending run starting at 1. That looks stricter than `rules.go` alone. It is not, but only because that sort exists.

## Fail-loud validation on bypass paths (HEU-513)

The three-layer model has three bypass paths, and a money-seam invariant must be guarded on all of them:

- A caller that builds a plan programmatically or hand-writes a fixture reaches `validateBusinessRules` **without the schema** — so `rules.go` must own the invariant, not just the schema.
- A caller that feeds JSON straight to the engine bypasses Go entirely — so the Rust `*::validate` impls (`engine/network-engine/src/config/validate.rs`) must own it too.
- A request-scoped worker handler that deserializes its own plan or structure config from request params bypasses even `CompensationPlan::validate`. The HEU-517 gate runs only in `handle_load_plan`. `handle_calculate_streamline` did this and was fixed by HEU-583; `handle_board_calculate_commissions` by HEU-603. Both now resolve their structure from the plan in `WorkerState`. The *create* door is still open: `handle_create_board_plan` (`engine/network-engine-worker/src/handlers/board_plan.rs`) deserializes a `BoardPlanConfig` straight from request params and stores it in `WorkerState.trees` without ever running `BoardPlanConfig::validate`. It is latent, because the stored copy's `cycle_commission` feeds no payout now that the calculate path rates from the plan, but HEU-607 tracks it. Treat request-scoped params as unvalidated input when adding or changing handlers, and prefer sourcing config from `WorkerState` (design rationale 028).

Guard both. Examples on this seam:

- `max_generations >= 1` (a 0 excludes every earner): guarded in `rules.go` **and** Rust `GenerationCommissionConfig::validate` for the main generation config, and again for the stairstep `BreakawayGenerationConfig` single-walk override — the sibling is easy to miss.
- Matrix `spillover_direction`: the schema and Rust `MatrixStructureParams::validate` accept only `breadth_first`; `rules.go` rejects any other non-empty value so the Go bypass fails loud at load rather than opaquely at the engine.
- `start_date` required on the period (Go `validatePeriod`). The Rust field has no default. The schema's `"format": "date"` is an annotation. The compiler in `pipeline.go` leaves format assertion off. A malformed date therefore passes the schema. `validatePeriod` refuses it.
- `max_seats_per_person` on a board plan: the schema accepts only 1, and `BoardWriter.Create` refuses any other value. Rust has a default and no range check, because no engine code reads the field. The field is there so a later release can raise the limit without a new event format.

The guiding rule is *fail loud*: a malformed value should earn a clear, coded rejection, not a silent default. `StreamConfig.AdditionalPerRank` is the deliberate counter-example to the general "use `omitempty` + `serde(default)`" map rule — its Rust mirror `additional_streams` intentionally has NO `serde(default)`, so the Go field keeps NO `omitempty` and the schema *requires* it. A missing value then earns a loud Rust rejection instead of a silent empty default. `TestAdditionalPerRank_EmptyStaysPresent` pins this against a future `omitempty` "fix" (HEU-513 Task 8A).

A schema `required` list checks only that a key is present. A `"type": "string"` field still accepts `""`. Every required name-like string carries `minLength: 1` in the schema. Examples are a rank, structure, pool or payment method name. An empty value is then a `schema_violation`. The items of an array of such names carry it too, on `items`. Give a new one the same constraint. Strings already held by an `enum` or a `pattern` do not need it. Neither does a string whose empty value has a meaning of its own. Where a mode decides whether the string is used, constrain it only in that mode with `if` and `then`. A `format` does not count. The pipeline does not assert formats, so a `format` string still accepts `""` unless something else refuses it. Came up in HEU-992 and was ruled in HEU-1001.

## Testing an optional `oneOf [$ref, null]` object

An optional config object declared as `"oneOf": [{ "$ref": "#/$defs/X" }, { "type": "null" }]` has the shape used for `window` and `tenure` on `RankQualification`, and for `distributor_count` on `StructureQualification`. It emits TWO `schema_violation` leaves when a required sub-field is missing:

1. The missing-property error on the `$ref` branch.
2. An "expected null, got object" error from the failed `null` branch.

Both leaves carry the same `Code` (`schema_violation`) and the same `Path` (the gate object). Only the `Message` distinguishes them — the real one names the missing field.

So a missing-required-field test must assert on the message, not the count or the path:

```go
// Wrong: len(errs) == 1 fails — the oneOf emits two leaves.
// Wrong: asserting Code or Path alone matches both leaves.
// Right: pin the real leaf by the field name in its message.
require.Contains(t, err.Error(), "threshold_rank")
```

Discovered in HEU-446 (windowed/tenure gates) and applied to the gate rejection tests.

## `json.Marshal` Rewrites A `json.RawMessage` Two Ways

Anything that hashes or compares plan bytes across the Go/Rust seam has to know
this. `json.Marshal` on a struct holding a `json.RawMessage` field does not pass
the raw bytes through. It **compacts** insignificant whitespace, and it
**escapes** `<`, `>` and `&` into the six-byte forms `\u003c`, `\u003e` and
`\u0026`.

`internal/networkengine/plan_hash.go` hashes stage-5 pipeline output. The worker
hashes the bytes that arrive in `Request.params`. Between them sits exactly that
marshal, in `transport_stdio.go`.

**The two sides agree today only because `translateToEngine` also ends in
`json.Marshal`,** so the bytes are already compact and already escaped before the
transport sees them. Moving that function to a `json.Encoder` with
`SetEscapeHTML(false)` is an ordinary-looking refactor that splits the two hashes
apart for any plan whose name contains an ampersand.

Two things follow:

- A same-slice test cannot see either transformation. It hashes one buffer twice
  and passes whatever the boundary did in between. Drive a real worker.
- No fixture in `internal/config/testdata/valid` contains `<`, `>` or `&`, so
  nothing in the repo exercises the escaping half by accident. The test that
  does substitutes a name carrying those characters into the fixture bytes in
  memory.

Still unguarded: `PlanHash` fed bytes that never came from `json.Marshal` at
all, carrying a raw `&`. A jsonb round trip would produce that shape. (HEU-641)

## A schema `not` built from numeric keywords also matches a mistyped value

`minimum`, `maximum`, `exclusiveMinimum` and `exclusiveMaximum` apply only to numbers. A value of another type passes them.

So a `not` that requires two fields, each with `exclusiveMinimum: 0`, also matches when one field is `"abc"` or `null` and the other is above 0. The plan then gets a second error that reports a rule it did not break, beside the real type error.

Put `"type": "number"` beside each keyword inside the `not`. Then the `not` matches only when both values are numbers above 0. (HEU-960)

## Schema Message Overrides And `oneOf` Errors

- Key a `leafMessage` override on the schema location. An override that matches the instance path's last token also fires for a user-chosen map key with the same name. A rank named `freeze_on_demotion` under `additional_per_rank` is one. Match `ve.SchemaURL` with `strings.HasSuffix` on `#/$defs/<Def>/properties/<field>` (MLM-1264).
- A field inside a `oneOf` with null reports a second error at its parent. A test should find its error by path, not assume the plan gets one error (MLM-1264).
- An override can name what the error is about. `structureIDMessages` reads the structure's name from the converted plan at `ve.InstanceLocation`. A leaf that reports several missing fields needs one message for the overridden field and one for the rest (MLM-774).
- Limit what an override prints of the author's value. Cut long text with `quoteKey`. Name a list or a mapping by its kind. YAML aliases can make a short plan hold a very long list (MLM-774).
- Check what the library prints before you add a new schema keyword. Its messages for `pattern` and `additionalProperties` print the plan's own text in full. `leafMessage` replaces both (MLM-1329).
- A `false` schema reports only "false schema". For a block under `StructureConfig`'s `allOf`, `leafMessage` prints `a structure of this type takes no "<block>" block` instead. A `false` schema anywhere else needs its own override (MLM-1349).
