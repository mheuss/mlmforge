# 031: Downline on Removal

> Status: in force. Checked 2026-12-15.

## The Problem

A unilevel or binary member who had anyone placed under them could not be removed. Go's placement policy refused the removal with `HAS_CHILDREN`. Only members at the bottom of the tree could leave. Real distributors who leave usually have a downline.

## The Rule

Michael decided the rule on 2026-12-07, on MLM-1243.

- The removed member's children attach to the removed member's placement parent. They do not attach to the sponsor.
- Unilevel has no slot limit, so every child attaches. The children keep their order and go after the parent's existing children.
- In binary and matrix, a child may take only the slot the removed member freed. So at most one child attaches.
- When the children do not fit, the removal is refused and nothing changes.
- A member with no children is removed as before.
- Sponsorship is separate. Each of the removed member's recruits gets the nearest surviving sponsor. See [030](030-sponsor-continuity-on-removal.md).

## Why the Placement Parent

In binary and matrix, placement follows slots and spillover, not recruitment. So the sponsor is often somewhere else in the tree. The freed slot is under the placement parent. A child that takes it keeps its subtree on the same leg. Every member above keeps that volume on the same side.

## Why Only the Freed Slot

Letting a child take another empty slot under the parent would move a whole subtree from one leg to the other. In binary that changes the parent's pairing. The rule keeps legs where they are.

## The Refusal

The refusal comes from Go's placement policy, before any change set reaches the engine. Its code is `REMOVAL_DOWNLINE_DOES_NOT_FIT`. Its message names:

- each child, with the slot it holds;
- the freed slot the rule uses;
- the parent's other free slots, where an operator could move a child first;
- the shortfall.

The refusal goes back to whoever asked for the removal. It does not go to a site-admin queue for now.

The way out is to move a conflicting child first, then retry. MLM-1255 is the stopgap operator command for that move. MLM-1256 is the site-admin version. Until MLM-1255 lands, no command makes that move.

## Matrix Modes

The rule is the matrix default when a removal names no mode. `promote_earliest` and `holding_tank` stay as explicit modes. See [011](011-matrix-compensation-config.md).

## Where It Lives

The rule is a mode of Go's v1 removal planner, named `attach`. It is the default for every tree type. A removal plans `detach_node` for the member, one `move` per child that attaches, then a `set_sponsor` per recruit. A member with no children plans `detach_leaf` and the sponsor repair, as before. The `tree.nodes_changed` event records mode `attach`. Events stored with mode `leaf` still replay, because replay does not read the mode.

The engine needed no change. Its `move` step already re-homes a node under any tree type, and it checks every slot and depth.

## Not Decided Here

- A per-company removal setting. MLM-1238 and MLM-1246 own plan settings.
- Sending a refused removal to a site-admin exception queue. MLM-1216 owns that design.
