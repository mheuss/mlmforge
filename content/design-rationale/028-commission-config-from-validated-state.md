# 028: Commission Config Comes From Validated State

## The Problem

The engine is the system of record for money. Decision 018 gives Go the referential and business-rule checks. HEU-517 added a second gate in Rust, because the engine does not trust that the Go pipeline ran. That gate lives in `handle_load_plan`. It validates a `CompensationPlan` and stores it in `WorkerState`.

A gate only works if every money path goes through it. Commission handlers need two things to calculate: the plan, for the rank ladder, and one structure's config, for the rates. Where should those come from?

When this decision was made, five of the seven handlers read both from `WorkerState` and two took them from the request. That difference was not a decision. It was an accident, and it produced HEU-583, where a `calculate_streamline` request carrying `percent: 5.0` computed a 500% rate and the engine paid it. Both have since moved: streamline under HEU-583, board plan under HEU-603.

## The Decision

Commission handlers read the plan and the structure config from `WorkerState`. Never from request params.

A handler finds its structure's config in the loaded plan by the plan structure's `id`. Each request names two things (MLM-774):

- `structure` is the name the worker holds the tree, streamline or board structure under. For a saved tree, that is its UUID.
- `plan_structure_id` is the `id` of the plan entry that holds the settings.

The worker does not store which one goes with which. The caller says so on every request. A plan entry's name plays no part in the lookup. Renaming it changes nothing here.

Request params carry only per-calculation data, such as those two values, the distributor snapshots, and the volume. Binary pairing also takes `carry_forward` and `ownership`, neither of which is policy config.

## The Reasoning

**Validation happens once, at the boundary.** `handle_load_plan` is the only door the *compensation plan* walks through, so `WorkerState.plan` is valid by construction. A commission handler does not re-validate it and does not need to know how validation works.

"Valid" means whatever the validators check, no more. Making them the sole point of trust raises the cost of a hole in one. HEU-612 was the worked example. `StreamlineCommissionConfig::validate` left `commissionable_depth` unbounded above and did not check `dynamic_compression` for ordering, gaps, or duplicates. A hand-rolled plan could defeat the depth limit and pay one level's rate against another level's rank threshold. Both holes are closed, but not both at this boundary: the table checks live in the validator, while the depth limit is enforced one layer in, by the walk counting levels in `u16`. Concentrating trust at the boundary is still the right shape — it just means the boundary has to be worth trusting.

Settings that a structure held for itself were a separate door. `handle_create_board_plan` took a `BoardPlanConfig` from request params and stored it. It checked only the width and height bounds. `BoardPlanConfig::validate` never ran on that path. That door is closed (MLM-607). The engine takes no board plan settings (MLM-1235) and no streamline settings (MLM-1234). Go records a streamline's settings in its first event. It does the same for the board plan settings that decide seating. `BoardWriter.Create` copies those from the plan in its request. Board pay reads its settings from the loaded plan. Nothing checks a streamline's settings against the plan's `streams` block. That is HEU-598, open question 1.

So "valid by construction" is a claim about the plan, not about all of `WorkerState`. HEU-603 closed a different gap. It was on the board *calculate* path, not the create path.

**Config on the request creates a second door.** Adding `plan.validate()` to the streamline handler would not have fixed HEU-583. `validate` walks `plan.structures`. The request carried a separate `structure_config` field that fed the calculator directly. Two sources of the same config can disagree, and the one that drove the math was the one nothing checked.

**The type system cannot help while config rides the request.** `StreamlineCommissionConfig::validate` is private to `network-engine`. The worker is a different crate. Validating a bare structure config from a handler would have required widening that API, which adds a second way to do the same thing.

**Lookup in the plan removes a whole error class.** A handler finds its config in the plan by ID. No calculation request supplies a config, so there is no supplied config to disagree with the structure. The streamline handler previously carried an explicit equality check for exactly that case. Lookup in the plan made the check unnecessary.

The class it removes is config-versus-structure mismatch. It does not cover a tree paired with the wrong plan structure. The worker checks that the tree is of a kind the calculation can walk. It cannot tell whether that tree belongs to that plan structure. In Go, the pairs come from one `ResolvedStructures` value. `StructureResolver` builds it from the stored links (ADR-030 in `DEVELOPMENT.md`).

It does not cover data-versus-structure mismatch either. For boards, a check covers one part of that. Each `cycle_events` entry in `board_calculate_commissions` names the saved structure it came from. One that differs from the request's `structure` refuses the whole request with `CYCLE_STRUCTURE_MISMATCH`. The worker still cannot tell whether `structure` belongs to `plan_structure_id`. The result does not name the plan that was used. MLM-614 tracks both gaps.

**The guard the gate restores is narrower than it sounds.** `BoardPlanConfig::validate` checks one thing: `cycle_commission` is non-negative. Decimal values cannot be NaN or infinite, so there is no non-finite case to check.

**Per-calculation data is different.** Snapshots and volume change every call and describe a period, not a policy. They belong on the request. Config describes policy and belongs in state.

This rule is about config. It is not a claim that request params cannot move money — they still can, and validating them is a separate arc that is partly done.

Three examples were listed here as current in 2026-09-11. Two have since closed: an asserted `snapshot.rank` absent from the plan's ladder is now rejected (HEU-608, protocol 5), and a node reaching its snapshot lookup with no snapshot now returns `UplineNotInSnapshot` (HEU-609, protocol 6). **A repeated volume `source_id` still pays twice (HEU-610), and that one is open.**

Sourcing config from state closes one door, not the room. Which doors are shut is recorded by protocol version in the hub's Version allocation table rather than described here, because describing it is what made this paragraph false within a day of two merges.

## Revisit Trigger

This rule is a call-site convention. Nothing in the type system enforces it. A new handler can still take config from the request, and nothing will fail until someone sends a bad value.

HEU-597 makes the rule structural by pushing a `ValidatedPlan` newtype through all seven calculators. When that lands, "validated" stops being something a reviewer has to notice and starts being something the compiler checks. Revisit this document then and record that the convention became a type.

A second trigger: if a genuine what-if or preview use case appears, where a caller wants to calculate against a hypothetical plan without changing worker state. That is a real need this rule does not serve. It should be met with an explicit preview operation that validates its input, not by relaxing the rule for one handler.

## What This Means

- All seven commission handlers call `require_plan` before reading params.
- Each has a `find_*_structure` helper that finds its structure's config in the loaded plan by ID.
- A missing plan returns `NO_PLAN`. `PLAN_STRUCTURE_NOT_FOUND` is the code for an ID that the plan does not have, or has under another type. A rank above the lowest that names a structure the plan does not have gets it too. A tree or streamline that the worker does not hold returns `STRUCTURE_NOT_FOUND`. Decision 019 lists all three.
- When the tree and the ID are both wrong, a `calculate_*` operation reports the tree. `evaluate_ranks` checks the IDs in `structures` first, even when the tree is unusable. `board_calculate_commissions` does not look the board up. It reports the ID. Two checks come before that one. A cycle from another structure gets `CYCLE_STRUCTURE_MISMATCH`. Then a `structure` that the worker has marked unusable gets `TREE_UNUSABLE`.
- Callers call `load_plan` before any `calculate_*` operation.
- No `calculate_*` request carries a plan or a structure config.
- Go has no per-structure config DTOs. The plan travels once, as raw JSON, through `LoadPlan`.

`docs/development/config-types.md` lists three bypass paths where a money-seam invariant must be guarded. This rule closes the third one, where a worker handler deserializes config from request params. That file tracks the seam. Both calculate handlers that were on the wrong side of it have moved. `create_board_plan` no longer takes settings.
