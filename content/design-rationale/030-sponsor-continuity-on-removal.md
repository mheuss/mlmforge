# 030: Sponsor Continuity on Removal

> Status: in force. Checked 2026-12-14.
>
> Since MLM-554 the engine no longer chooses a new sponsor in a change set on a
> unilevel, binary or matrix tree. Go's placement policy plans every such
> removal. Go's v1 sponsor choice is the nearest surviving sponsor described
> here. The removal's `tree.nodes_changed` event records each choice as a
> `set_sponsor` step. The engine applies those steps and still enforces the
> invariant at the end of every change set. A tombstone clears its live
> recruits' sponsor. A recruit left with no live sponsor refuses the change set
> with `SPONSORLESS_NON_ROOT`. Streamline repairs sponsors inside its own
> engine, by compaction. Since MLM-772 it follows the same roll-up rule. Since
> MLM-1265 a per-person true-sponsor record carries it across streams. Where this document
> says the engine reports the recruits it moved, that was the mechanism before
> MLM-554. MLM-554's decision record is
> `mlmforge-hub:docs/discovery/2026-12-07-mlm-554-tree-policy-realignment-design.md`.

## The Problem

Trees store two edge types. Placement edges are `parent` and `children`. Sponsor edges are `sponsor` and `sponsored`. Decision 021 rules on which calculation reads which. Neither 020 nor 021 says what happens to a sponsor edge when the sponsor is removed.

Every removal path dropped the dying node from its own sponsor's `sponsored` list. None walked the dying node's `sponsored` list, so each person it recruited kept a `sponsor` index pointing at a slot about to be cleared.

That surfaced two ways.

- `Arena::check_edge` rejects an edge whose target holds a nil `user_id`, so the snapshot would not restore. A tree that had lost a recruiter could not be loaded from its own snapshot.
- `Arena::alloc_slot` pops the free list before extending it. Add one more node after the removal and the freed slot goes to the new arrival, while the survivor still names it. The survivor is then sponsored by a live unrelated person. That state restores without error, because the slot is no longer a tombstone.

The second is the worse one. The restore failure is the defect announcing itself. One more placement and it stops announcing.

## The Decision

A removal repairs the sponsor edges pointing at it, at removal time.

| Case | Outcome |
|---|---|
| The dying node has recruits who outlive the removal, and a sponsor who outlives it | Recruits are promoted to the nearest surviving sponsor |
| The dying node has recruits who outlive it, and no sponsor does | The removal is refused |
| The dying node has no recruits who outlive it | The removal proceeds, with or without a sponsor |

The third row is the one that is easy to get wrong. A sponsorless node with nothing pointing at it dangles nothing, so refusing it would break removals that are correct today.

"Nearest surviving sponsor" is usually one step, the grandsponsor. Only a matrix holding-tank removal takes a whole subtree at once. There, a recruit's sponsor can be leaving in the same removal. So the walk continues upward until it reaches someone who is not.

One sponsor choice serves every removal mode on a unilevel, binary or matrix tree.

### The repair runs at removal, not at restore

A validator cannot be the fix. Once a freed slot is reused the stale index names a live node, and nothing distinguishes it from a real sponsor edge. There is no later point at which the information still exists.

### The engine is not the only holder of a sponsor edge

`tree_nodes.sponsor_id` holds one too. Before this decision, the Go store soft-deleted the removed row and touched no other row. The startup bulk load selected only rows where `removed_at` is null. So a repair that lived only in the engine left the store naming a user the load would not return, and the tree stopped rebuilding after a restart.

Repairing one holder and not the other is worse than repairing neither, because the two then disagree and nothing reconciles them.

**The engine must therefore report which recruits it moved, and the projection must write them.** That was what the `remove_node` response field and its protocol move were for. Both landed with this decision. Since MLM-554, Go's planner chooses each new sponsor. The event's `set_sponsor` steps carry each choice to the engine and the store.

The client required that field on decode rather than letting it default. The `apply_change` result keeps the rule. The client refuses a response that omits `tombstoned`, `moved` or `detached_subtrees`. Absence and emptiness are different claims. An empty list says the engine looked and moved nobody, which a caller can act on. A missing key says nothing at all. Defaulting turns silence into the one answer that needs no work, so a worker that dropped the field would read as a worker that had nothing to move. Since MLM-554, `moved` lists placement changes only: nodes a change set placed, or whose parent, slot or depth changed. Sponsor choices travel only in the event's `set_sponsor` steps.

The ordering that requires is not the one ADR-021 first stated. ADR-021 put store projection before engine projection so a failed engine call leaves the table consistent. Removals moved to engine-first before other events did. The moved-recruit list only existed after the engine had run. Since MLM-1251, every event applies to the engine before the store is written. ADR-021 now says so. The stated ordering inverted. The property it protects improved: a failed engine call now leaves the table untouched rather than half-updated.

That inversion is deliberate and is not a concession. A reader meeting it will assume something was given up, and nothing was.

`ADR-NNN` here means a section inside `DEVELOPMENT.md`, not a file in this directory. Both series start at 000 and overlap, so ADR-021 is Tree Persistence as Event Projection while decision 021 is Sponsor vs Placement in Commission Calculations.

## What We Considered

Clear the edge to `None`. Smaller in the arena and larger everywhere else. It makes an unreachable error path in `StreamlineEngine::remove_member` reachable. It also widens what a null sponsor means on the wire. Today it means the node is the root. It would also mean the sponsor left. A caller reading null as "this is the root" would be silently wrong on any tree that has had a removal. That costs a protocol move.

Keep the edge and mark it. The only option that loses nothing: the sponsor tree would record that the recruiter left without crediting anyone else. It is a schema change on `Node`, which is why it was not taken.

Promote to the nearest surviving sponsor. Chosen. It costs nothing on the wire and leaves the streamline path and the property tests untouched. It moves the survivor up, in the same direction `PruningMode::PromoteEarliest` moves a placement child, by a different mechanism.

### This diverges from 021, deliberately

Decision 021 says sponsor edges determine personal qualification, and that sponsoring is a recruiting action while placement is a structural outcome. `count_active_legs` reads `get_sponsored`.

Promotion credits a grandsponsor with a leg they did not personally recruit, on the input to a payout gate. That is in tension with 021's rule and it was named before the choice was made, not discovered afterward. The mechanical cost of the alternatives decided it.

It reaches a second payout input, and this one is sharper. `build_pass_up_context` sorts a sponsor's recruits by `enrolled_at` and takes the first N as the recruits whose commissions pass up. A promoted recruit arrives carrying its original `enrolled_at`, so an early enrollee can sort ahead of the grandsponsor's own recruits and displace one of them out of that set.

`count_active_legs` changes a qualification count. Pass-up changes which downline's commissions a sponsor forfeits.

A reader who finds either contradiction should find it here rather than concluding it was missed.

## Three Components, Two Answers

This decision governs the three tree types directly. Michael decided on 2026-12-15 that credit rolls up to the nearest surviving sponsor in every plan type. Streamline follows that rule inside its own engine. Board plan still decides differently. The populations do not overlap, so one removal gets one answer.

| Component | On removal, a recruit whose recruiter left |
|---|---|
| Unilevel, binary, matrix | Promoted to the nearest surviving sponsor |
| `StreamlineEngine::remove_member` | Given the removed member's in-tree sponsor on that stream, and the removed member's true sponsor in the engine's per-person record. If the removed member is the stream's root, the first remaining member becomes the new root. That member also becomes the in-tree sponsor of the removed root's other recruits. Their true sponsor is still the removed member's true sponsor. |
| `BoardPlanEngine` | Keeps pointing at the departed recruiter, permanently and on purpose |

Streamline's compaction removes and re-adds every descendant. It reads the removed member's sponsor first and gives it to that member's recruits as they are re-added. The placement order the compaction produces is unchanged. A removed member that is not the root, and has no sponsor above it in the stream, gives its recruits its placement parent instead.

A stream's root has no in-tree sponsor, so nobody above it in the stream can take its recruits. The new root stands in on the tree. The engine's true-sponsor record carries the roll-up to the removed root's own sponsor, even when that sponsor sits in another stream. Pay reads the true-sponsor record.

Board plan keeps its `sponsor_map` entries after removal for re-entry routing, and `validate_restored` skips that map by design. That is a requirement the tree types do not have.

Board plan does not follow the roll-up rule yet. MLM-1289 carries that.

## What This Enables

- A tree that has lost a recruiter restores from its own snapshot.
- A survivor is never silently re-pointed at whoever reuses a freed slot.
- A removal that cannot be repaired is refused with a named error rather than producing a tree that fails later somewhere else.

## Known Limits

Re-sponsoring a live node is not possible through the writer. The engine has a `set_sponsor` step. No writer request or event carries one on its own. A refused removal therefore has no operator remedy. MLM-771 carries that.

A sponsorless node whose recruits sit outside its subtree is refused by every removal mode and cannot be removed at all. MLM-775 carries that.

A removal into the holding tank moves each recruit placed outside the subtree onto a surviving sponsor. `TreeWriter.PlaceFromTank` places a user back out of the tank (MLM-1242). Re-placing a user does not move those recruits back. The tank entry holds the user's own sponsor and nothing about who that user recruited.

The removal's `tree.nodes_changed` event names each recruit it moved, as a `set_sponsor` step. This is by design: the removal event is the only record of the move.

The engine has to answer before the store can be written. A removal whose reply is lost, or whose store write fails, leaves the engine and the store disagreeing. The next write or `tree load` redelivers the removal to an engine rebuilt from the stream. That engine still holds the user. It applies the event's steps again. The event already names every new sponsor. The store gets the same answer (MLM-777).

Two removals in one tree have to reach the store in the order the engine applied them. Each removal's event names the recruits it moves, and the store write happens after the engine applies it. If two store writes landed in the opposite order, the later write would carry the earlier answer.

Take root, then A, then B, with C recruited by B. Removing B and then A moves C to A and then to root. If B's store write landed after A's, the store would say C is sponsored by A. Both writes would have done what they were told and neither would fail. The disagreement would surface at the next load of the tree.

This is a different failure class from the lost reply above, and the two should not be read as one problem. That one fails loudly, through a retry that exhausts or a transaction that rolls back. This one would produce no signal at all. A loud failure gets fixed. A silent one gets inherited.

The ordering this decision requires is what makes it necessary to serialise writes per tree. `TreeWriter` does that. It holds a per-tree Postgres advisory lock from before it loads the tree until its projection returns. It calls `HandleEvent` under that lock. So while the lock is held, a second write to the same tree cannot load, append or project in between. A caller of `HandleEvent` that does not hold the tree's lock reopens this gap.

The lock lives on a database connection of its own. If that connection dies, Postgres releases the lock. A second writer can then take it while the first is still writing. What the store ends up holding depends on how far the first writer had got.

If the first writer had already appended, the second writer projects the last event in the stream before it appends. That is the first writer's removal. So both writers now project the removal of B. The store refuses to land it twice. It records the stream version each tree's rows reflect. It checks that version in the same transaction as the row writes. An event below that version is refused and writes nothing. An event at that version runs the soft delete, which requires exactly one active row. Every re-sponsor beside it makes the same check. Whichever writer reaches the store second is refused by one check or the other. Its transaction rolls back with the sponsor updates inside it.

If the first writer's write is the one refused, it reports a projection error. The second writer's removal of A then completes. If the second writer's write is the one refused, its catch-up fails. It appends nothing. Its own removal of A fails even when it was valid. Integration tests cover both outcomes.

The version check also covers a user placed again before the late write lands. The soft delete matches the user's active row, not the row the removal targeted. If B is placed again after the first writer appends, the late removal would match B's new row. The placement that put B back carries a higher version, so the store refuses the late removal before its soft delete runs. An integration test covers this.

If the first writer had only loaded the tree, other writers' events can land before it reads the stream's last event. The writer reads the tree's projected version and its rows in one read before it builds the tree. It goes ahead only when the stream's last event is at that version or one past it. Otherwise it refuses and appends nothing. Two integration tests cover this. In one, a removal would have left a recruit placed in the meantime sponsored by the removed user. In the other, a placement would have gone under a user removed in the meantime.

Before HEU-582, the engine's matrix repairs had no path to the store. Matrix removal never reached the engine through the consumer, so nothing carried their moved recruits to `tree_nodes`. The engine half was done and the store half was not. The rule under The Decision warns about that shape. Whoever wired matrix removal up had to wire both.

HEU-582 closed this limit. A matrix removal now reaches the store in both pruning modes. The consumer projects its re-sponsored recruits with the removed set and the relocations in one transaction, so a holding-tank removal's recruits reach `tree_nodes` as a promotion's do.
