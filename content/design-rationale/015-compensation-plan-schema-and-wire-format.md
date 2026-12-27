# 015: Compensation Plan Schema and Wire Format

## The Problem

Decision 008 through 014 define what compensation plan configuration looks like. The config pipeline from DEVELOPMENT.md (ADR-012) establishes three stages: YAML input, Go validation and translation, typed Rust structs for the engine.

That pipeline left open the specifics. What technology validates the YAML? How do field names stay coordinated between YAML and Rust when the Rust types use different names internally? Where does the boundary sit between structural validation and business-rule validation? How much translation work does Go actually do?

These details matter because they determine how much code the Go layer contains, how IDE tooling works for plan authors, and how validation errors surface.

## Decisions

### One Wire Format

The YAML field names from the compensation plan design documents (008-014) are the canonical wire format. Every system component uses these names.

YAML files use the canonical names directly. Rust config types use `#[serde(rename = "wire_name")]` so deserialization accepts the canonical names. Internal Rust field names may differ for readability. Go passes parsed YAML through to Rust with zero field name translation.

Example: the Rust field `minimum_pv` accepts the wire name `min_personal_volume`. The serde rename is invisible to engine logic. Plan authors write `min_personal_volume` in YAML. Go passes it through. Rust reads it as `minimum_pv`.

This eliminates 28 field name mappings that would otherwise live in the Go translation layer. The full list of renames is tracked in the Rust config types via serde attributes.

### JSON Schema (Draft 2020-12)

A single JSON Schema file (`schemas/compensation-plan.schema.json`) validates compensation plan YAML. The schema uses Draft 2020-12 for `if/then/else` support and broad tooling compatibility.

**Monolithic file with `$defs`.** Every type lives in one file. No multi-file `$ref`. Simpler to distribute, load, and version.

**Structure type discriminator.** `StructureConfig` uses `allOf` with `if/then` blocks keyed on the `type` field. Each structure type selects its required fields and commission shape. The same pattern applies to `BinaryCommission` (keyed on `mode`: pairing vs cycle/step).

**Descriptions on every property.** Each field has a 1-3 sentence description so plan authors get inline help without opening documentation.

**Every object refuses a setting it does not define (MLM-1352).** Each object in the schema has `additionalProperties: false`. Maps keyed by names the author picks are the exception. An unknown setting fails the plan check. The error names the object that holds it. A key that belongs to another variant is the one gap, as below. An example is `/payout: additional properties "min_payuot" not allowed`. A dropped pay setting changes what people are paid. The check therefore refuses it before the plan loads.

- **The cost is forward compatibility.** An older program refuses a plan file that uses a newer setting. A new setting goes into the schema before any plan can use it.
- **Maps keyed by names the author picks take keys the author names.** A `rate_table` is keyed by rank. A streamline's `dynamic_compression` is keyed by level. Their key rules stay, such as `dynamic_compression` levels 1 to 255. The schema still checks their values. A value that is an object refuses unknown settings too.
- **A key that only a branch defines is listed on its object as `true`.** `LegPredicate`, breakaway `overrides` and `StructureConfig` do this. The branch gives the key's rules. On some objects, a key that belongs to another variant still passes. Nothing inside it is checked. An example is `differential` on a `multi_tier` breakaway. MLM-1355 tracks it.
- **A top-level `$schema` key and `x-` blocks are refused** like any other unknown key. The `yaml-language-server` comment below still links a YAML file to the schema. A comment is no key.
- **`unevaluatedProperties` is not used.** It counts a key from a branch that does not apply as unevaluated. The plan check would then give an extra `false schema` error beside the real one.

**Amendment: commission and matrix blocks closed (MLM-248, MLM-1349).** The six commission definitions and `MatrixStructureParams` were open. A typo there, or a setting that belongs to another structure type, passed the schema. Go then ignored it, and the plan author got no error. An example is `max_seats_per_person` on a matrix. `pass_up` was the exception, because a business rule refused it on every structure but unilevel. These blocks now refuse any setting they do not define. Go dropped unknown keys in these blocks, so an older binary never kept a newer setting, and the open schema only hid that. A structure also refuses a `structure` or `pruning` block its type does not have. Only matrix and board plan structures take `structure`, and only a matrix takes `pruning`. Such a plan usually loaded, and the block was ignored. A matrix rule could still refuse it or warn on it. MLM-1352 then closed the rest of the schema.

**Nullable fields use `oneOf`.** Fields that accept null in YAML use `"oneOf": [{"$ref": "..."}, {"type": "null"}]`.

The schema lives in a top-level `schemas/` directory. It is a shared artifact consumed by Go, the admin UI, and IDE tooling. The file `schemas/schemas.go` sits beside the schema file. It is a one-file Go package that embeds the schema in the binary.

YAML files reference the schema for IDE autocomplete:

```yaml
# yaml-language-server: $schema=../../schemas/compensation-plan.schema.json
```

### Validation Boundary

The schema and Go have distinct responsibilities. The schema validates structure. Go validates business rules.

**Schema validates:**

| Check | Example |
|-------|---------|
| Required fields | `name`, `version`, `period` must exist. `start_date` required within `period`. |
| Types | `payout_lag_days` is integer, `broad_commission_percent` is number |
| Enums | `length` must be one of `week`, `semi_month`, `month`, `quarter` |
| Numeric ranges | `payout_lag_days`: 0-60, percentages: 0.0-1.0 |
| String patterns | `base_currency`: 3 uppercase letters. A structure's `id`: a lowercase hyphenated UUID, not all zeros |
| Array constraints | `ranks` minItems 1, `structures` minItems 1 |
| Conditional required fields | `type: matrix` requires `structure` block, `mode: pairing` requires `pairing` block |
| Const values | `version: 2` |
| Unknown settings | `cap_per_perod` under `pairing` is refused |

**Go validates:**

| Check | Example |
|-------|---------|
| Cross-field dependencies | `max_group_volume_per_leg` and `max_group_volume_per_leg_fraction` are not both above 0 |
| Unique names and IDs | No two structures share a `name` or an `id` |
| Cross-section references | `qualified_structures` references defined structure names |
| Cross-section dependencies | `pay_once_only` requires `track_achieved_rank: true` |
| Referential integrity | `min_rank` references a rank with lower ordinal |
| Ordering constraints | Ranks sorted by ordinal, tiers sorted by `min_active_legs` |
| Base rank | The lowest rank sets no personal, group or retail volume, no distributor count and no leg quality. It requires no products and has no window or tenure |
| External lookups | Product IDs reference valid catalog products |
| Semantic warnings | `payout_lag_days > 30`, `matrix width^height > 1M`, `max_group_volume_per_leg >= group_volume` when `group_volume > 0` |
| Rate table completeness | Every defined rank should have a rate table entry |

When no volume is negative, a per-leg cap at or above `group_volume` never binds. Go warns about such a fixed cap when `group_volume` is above 0, rather than refusing it.

The schema catches structural mistakes immediately. Wrong type, missing field, bad enum value. Go catches logical mistakes that require understanding relationships between sections.

### Structural Translations (Go)

Five structural differences between the YAML wire format and the Rust types require Go translation. These are shape changes, not field renames.

| Difference | YAML format | Rust format | Go action |
|------------|-------------|-------------|-----------|
| Structure tagging | Flat: `type` field is a sibling of other fields | Adjacent tagged: `type` + `config` wrapper | Wrap sibling fields into a `config` object |
| Donated placement | Two fields: `donated_placement_enabled` + `donated_placement_restriction` | One field: `Option<DonatedPlacementRestriction>` | Collapse boolean + enum to single optional |
| Streamline levels | Map: `1: {min_rank, percent}` | `Vec<StreamlineLevel>` | Convert map entries to ordered vector |
| Binary mode | Flat: `mode` string + sibling config object (`pairing`, `cycle`, `step`) | Externally tagged: `mode: {pairing: {...}}` | Nest the active config under the mode key |
| Binary placement key | `placement.binary` | `placement.binary_placement` | Rename key to avoid collision with structure type name |

### Structure Identity

Each structure carries a required `id`. It says which structure this is. The `name` says what to call it. References inside the plan use the name, because a person reads and edits the plan.

- A rename keeps the `id`. Every reference to the old name has to change in the same edit. The Go pipeline refuses a forgotten rank or placement reference.
- That check looks only for the name. If a new structure takes the old name in the same edit, a forgotten reference points at the new structure. No plan check reports it. Go's `NameMoves` lists each name that has another `id` than in a run of an earlier period.
- A new version of the plan keeps the `id` of each structure it carries over.
- A new structure gets a new `id`, even when it reuses an old name.
- A different plan started from a copy gives every structure a new `id`.

Commission requests use the `id` to find a structure's settings. Rank requests use it to say which tree the worker holds for that structure. Saved results and carried volume are keyed by it too. A rename keeps them.

Nothing fills in a missing `id`. A filled-in value would differ on each load.

### start_date Handling

The JSON Schema requires `start_date` in `PeriodConfig`. The Rust `PeriodConfig` deserializes it as a required date and accepts only `YYYY-MM-DD`. The Go `PeriodConfig` stores it as `*string` (nullable pointer) because Go handles schema validation before the value reaches Rust. If the schema passes, `start_date` is always present by the time translation runs. The nullable Go type is a concession to Go's lack of a non-zero-value string type, not a signal that the field is optional.

The YAML format favors human readability. Flat structures, maps with numeric keys. The Rust format favors type safety. Tagged enums, Option types, vectors. Go bridges the gap.

## What We Considered

**Rust-native wire format.** Let serde's default serialization define the YAML shape. Simpler for developers but produces awkward YAML for plan authors. Adjacent-tagged enums, nested wrappers, and vector syntax are not intuitive for non-technical people configuring compensation plans. The plan author experience is more important than developer convenience.

**Per-field Go mapping.** Go translates every field name between YAML and Rust. This was the default assumption before we counted the renames. With 28 fields that differ, the translation layer would be a significant source of bugs and maintenance burden. Serde rename attributes on the Rust side are simpler, verified by compilation, and require zero Go code.

**Multi-file schema with `$ref`.** Split the schema into one file per config area. Better organization on paper but adds complexity to schema loading, distribution, and versioning. A single file with internal `$defs` is simpler. At roughly 2,500 lines the file is large but manageable.

**Open objects.** The schema first took unknown settings almost everywhere. An old schema then accepted a newer plan's settings. A typo passed the same way. Go dropped it with no error. MLM-1352 closed every object instead.

**OpenAPI or TypeSpec.** Both can generate JSON Schema but add a generation step and constrain the schema to what the generator supports. Direct JSON Schema gives full control over Draft 2020-12 features like `if/then/else` for the structure discriminator.

## What This Enables

- Plan authors get IDE autocomplete and inline validation. The YAML language server reads the schema and provides immediate feedback without running the application.
- Adding a new config field requires updating the Rust struct (with serde rename if names differ) and the JSON Schema. Go passes it through with no mapping code unless the field has a structural difference.
- The Go validation pipeline has a clean first stage. Schema validation catches structural errors. Go validation focuses on business rules.
- Admin UI form generation can consume the same schema. Field types, descriptions, enums, and ranges are all present.
- The engine stays pure. It receives a typed Rust struct and produces commission results. It never parses YAML, reads from the database, or handles raw JSON.
