# 020: Tree Topology Separation

> Status: the rule holds for unilevel, binary and matrix trees, for streamline
> and for board plan. Checked 2026-12-26.
>
> Until MLM-554 the matrix tree broke it. It chose slots by spillover, stored
> its spillover strategy and kept its own holding tank. MLM-554 moved slot
> choice, repositioning after a removal, sponsor repair and the holding tank to
> Go's placement policy. The holding tank is a Postgres table. The engine's
> trees apply the change sets Go plans, and check shape and invariants.
> Streamline is not one of these tree types. MLM-1234 did the same for it. Go
> chooses streams and sponsors and holds the settings. The engine applies the
> steps. MLM-1235 did the same for board plan. Go chooses seats, decides when a
> board cycles, and holds the settings. MLM-554's decision record is
> `mlmforge-hub:docs/discovery/2026-12-07-mlm-554-tree-policy-realignment-design.md`.

## The Problem

The Network Engine implements multiple tree structures (unilevel, binary, matrix). Each structure has different placement strategies. Unilevel auto-appends children. Binary requires left/right choice with spillover. Matrix uses forced placement within a fixed grid.

Where does placement logic live? Inside the tree data structure, or in the caller?

The unilevel tree was implemented first (decision 007) and makes no placement decisions. The caller passes a parent ID and the tree appends. But this was never stated as an architectural principle. Without an explicit decision, someone implementing binary might reasonably put spillover logic inside the tree struct.

## Decisions

### Trees Are Pure Topology

Tree structures enforce shape constraints and provide traversal operations. They do not contain placement logic, holding tank knowledge, or business rules.

A tree knows:
- Its structural constraints (unilevel: unbounded children; binary: max 2; matrix: fixed width)
- Placement topology (parent-child relationships)
- Sponsor topology (who recruited whom)
- Depth, position indices, traversal over both edge types

A tree does not know:
- Why a user was placed at a given position
- Whether a holding tank exists
- What spillover strategy is active
- Whether per-user placement preferences are set

### Sponsor Edges Are Data, Not Logic

Trees store two edge types: placement edges (parent/children) and sponsor edges (sponsor/sponsored). The sponsor relationship is topological data. Storing it does not make the tree placement-aware.

The tree never uses sponsor edges to make placement decisions. It stores them so that commission calculators can walk the sponsor upline without bouncing between separate data structures. Both edge types live in the same arena for cache-friendly traversal.

### The Caller Decides Placement

Go's placement policy is responsible for:
1. Determining which position a new user occupies
2. Resolving spillover (walking the subtree to find the first open slot)
3. Consulting per-user placement preferences
4. Managing holding tanks (parking users who need manual placement)
5. Sending the final answer to the tree as a `place` step, naming user, parent, position, sponsor and enrolled_at

The tree validates the request (position in range, not already occupied, user doesn't already exist) and wires it up. If the position is invalid, the tree returns an error. It never silently picks an alternative.

### Position Validation Is a Tree Responsibility

While placement decisions are the caller's job, position enforcement is the tree's job. Each tree type validates positions against its own constraints:

- **Unilevel:** No position. A step appends to the parent's child list. A numeric position is refused with `POSITION_NOT_ALLOWED`.
- **Binary:** Position must be 0 (left) or 1 (right). Position must not already be occupied.
- **Matrix:** Position must be within the configured width. Position must not already be occupied.

This is validation, not decision-making. The tree says "that position is invalid" but never says "let me pick a better one."

## What We Considered

**Spillover inside the tree.** Binary trees could expose `add_node_with_spillover(user_id, sponsor_id, side)` that walks the subtree to find the first available slot. This is convenient but couples the tree to a specific placement strategy. Not all binary plans use the same spillover algorithm. Some companies override spillover for certain ranks. Baking one strategy into the tree forces all callers into that behavior.

**Placement trait on trees.** Define a `PlacementStrategy` trait that trees implement. This adds indirection without benefit. The Go layer already has the business context (user preferences, rank overrides, holding tank state) needed to make placement decisions. A Rust trait can't access that context without threading it through the protocol.

**Hybrid approach.** Expose both `add_node(exact position)` and `add_node_suggested(preferences)` on the tree. This muddies the API surface and creates two paths to the same mutation, which complicates testing and reasoning about state.

## What This Enables

- **Testable trees.** Tree tests verify topology and traversal without mocking placement services, sponsor lookups, or preference stores.
- **Swappable placement strategies.** A company can change from balanced spillover to power-leg spillover without touching the tree implementation.
- **Consistent API.** Every tree type takes the same `place` step: caller provides exact placement, tree validates and wires. No special cases per structure type.
- **Holding tank compatibility.** Per-structure holding tanks (decision 003) work naturally. A user sits in the binary holding tank while already placed on the unilevel. The tree doesn't need to know about this.
