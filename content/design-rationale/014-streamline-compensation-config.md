# 014: Streamline Compensation Configuration

## The Problem

Streamline is architecturally different from the other five structure types. It uses linear chains called "streams" instead of trees. Each stream is a single-file line of distributors. Higher-ranked distributors earn additional streams, which is the primary growth and earning mechanic.

Streamline is the only structure type where compression was actually implemented in the legacy system (all others had it configured but never active). The compression model is "dynamic". Each level has its own rank threshold.

This document covers the configurable options specific to streamline commission calculation, including the monoline variant.

## Structure

Each stream is a linear chain. Width = 1. Each person has exactly one person above and one below. A distributor can have positions on multiple streams within the same structure. This one-to-many mapping (one user to many positions) is unique to streamline.

Owner seats. A stream's owner sits at its top from the moment the stream is created. Their recruits in that stream sit below them and pay them. A person holds at most one place in any one stream. A person sits below the top in at most one stream, the stream they joined. Restore refuses a snapshot that breaks either rule. A purchase pays an upline only in the stream the member joined, because a walk from the top of a stream pays nobody.

**Arena storage model.** Each stream holds a `Line`, which wraps a width-1 `UnilevelTree` with its own arena. The tree's stored depths are not kept up to date. So `Line` hides them (MLM-1234). "Node Visibility Convention" in `docs/development/network-engine.md` says how to read a depth. A `StreamlineEngine` manages the collection of streams with a user-to-streams index.

## Commission Options

### Dynamic Compression

Dynamic compression is the defining commission mechanic for streamline. Each level in the walk has its own minimum rank requirement. If the person at a position does not hold the required rank for that level, they are skipped.

| Option | Type | What it controls |
|--------|------|-----------------|
| **Commissionable depth** | integer | Maximum levels the walk travels. Can be deep (17+ levels is common for streamline). |
| **Per-level configuration** | level x {min_rank, percent} | Each level defines two things: the minimum rank to earn at this level and the commission percentage. |

**How the walk works:**

1. Start from the volume generator.
2. Walk up the stream.
3. At each position, check: does this person hold at least the required rank for the current level?
4. If yes, they earn the level's percentage. Advance the level counter.
5. If no, skip them. The level counter does not advance.
6. Continue until max depth or top of stream.

**Critical behavior: skipping does not consume a level.** This is the same behavior as standard compression in unilevel/matrix/stairstep. The difference is that the skip criteria varies by level (each level has its own rank threshold) rather than being uniform (one status check for all levels).

**Example walk:**

| Position | Person | Rank | Level requires | Result |
|----------|--------|------|---------------|--------|
| 1 above | Alice | Silver | Level 1: Bronze | Earns at Level 1 (qualifies) |
| 2 above | Bob | Bronze | Level 2: Silver | Skipped (Bronze < Silver) |
| 3 above | Carol | Gold | Level 2: Silver | Earns at Level 2 (Bob was skipped) |
| 4 above | Dave | Bronze | Level 3: Gold | Skipped |
| 5 above | Eve | Diamond | Level 3: Gold | Earns at Level 3 (Dave was skipped) |

Carol earns at level 2, not level 3. Eve earns at level 3, not level 5. Rank controls your earning position, not just your earning percentage.

### Streams and Rank Expansion

As a distributor advances in rank, they receive additional streams. This is the primary growth incentive. More streams means more earning positions and more frontline volume sources.

| Option | Type | What it controls |
|--------|------|-----------------|
| **Additional streams per rank** | rank x integer map | How many additional streams each rank grants. The total stream count is 1 (base) plus all additional streams up to and including the current rank. |

Example:

| Rank | Additional | Total Streams |
|------|-----------|---------------|
| Bronze | 0 | 1 |
| Silver | 1 | 2 |
| Gold | 3 | 4 |
| Platinum | 6 | 7 |
| Diamond | 20 | 21 |

An allowance counts seats. The base is the first stream a member sits in, whether they started it or joined it. Raising two members to the same allowance gives them the same number of seats, unless one already holds more. An owned stream that is frozen does not count. Every other seat does, including a joined seat in a stream that is frozen against its owner.

An allowance change creates, freezes and unfreezes owned streams only. That has two effects:

- Under `freeze_owner`, an allowance of 0 freezes every stream a member owns. It leaves the seat they joined. The total above starts at 1, so no rank gives 0.
- Lowering the allowance of a member who owns no stream changes nothing. Raising it above the seats they hold opens a stream they own.

Go refuses an allowance above 65,536. This is a safety limit, not a plan rule. It keeps one request from creating streams without end. The engine has a limit of its own. One change set opens at most 65,536 streams.

Each stream operates independently. New enrollments can be directed into any stream the sponsor sits in that does not withhold the sponsor. Each stream walks independently for commission calculation.

### Stream Freeze on Demotion

`freeze_on_demotion` decides what a demotion does to the owner's streams beyond their new allowance. It takes one of two named values.

| Value | What a demotion does |
|---|---|
| `freeze_owner` | Freezes the owner's excess streams, newest first. |
| `no_effect` | Nothing. The owner keeps earning in every stream they own. |

A frozen stream means the owner is withheld from earning and recruiting in it. Everyone else in it keeps earning and recruiting. This is the one definition of frozen.

| Behavior | What happens |
|---|---|
| Existing positions remain | Nobody moves. |
| The owner cannot recruit there | Placement refuses the owner. Any other member can place a recruit there. |
| The owner earns nothing there | The walk records the owner as a forfeited step. An owner below the level's rank threshold is compressed, as in any stream. |
| Reversible | A promotion unfreezes the owner's frozen streams oldest first, before it creates new ones. |
| Cleared on exit | When the owner leaves, the stream has no owner and is not frozen. |

No allowance change deletes a stream or removes a member.

### Stream Assignment

How new recruits are assigned to a sponsor's streams.

| Option | Values | What it controls |
|--------|--------|-----------------|
| **Assignment mode** | `sponsor_stream` or `round_robin` | Default assignment strategy. Sponsor stream: the recruit joins the first stream the sponsor sits in that does not withhold the sponsor, starting with the stream the sponsor joined. Round robin: the recruit joins the stream with the fewest members, among the streams the sponsor sits in that do not withhold the sponsor. |
| **Per-enrollment choice** | boolean | Whether the sponsor can name any stream they sit in that does not withhold the sponsor for a specific enrollment. The assignment mode is the fallback when no choice is made. |

Per-enrollment choice gives sponsors control over which streams to grow. A sponsor with 5 streams might want to focus new recruits into streams 2 and 3 to build momentum, while leaving stream 1 (which is already deep) alone.

### Owner Exit

When an owner leaves, each stream they owned that still has members continues with no owner. Nobody changes stream. The remaining members close up as in any removal. A member's seat in a stream with no owner still counts toward their allowance. No demotion freezes a stream with no owner. A frozen stream whose owner leaves is no longer frozen. A stream the owner's exit leaves empty is deleted. A stream with no owner is also deleted when a later removal leaves it empty.

### True Sponsors

The engine records one true sponsor per person. The first member has none. Go names the sponsor when a person joins. When a member leaves, Go gives each person they recruited the leaver's true sponsor, in every stream.

Each stream's tree also keeps an in-tree sponsor for every member below its top, because the tree requires one. It is always the person directly above. It says nothing about who recruited whom. Pay reads the true sponsor.

Active-leg tiers count a person's eligible true recruits across every stream. That one count sets their depth cap in every stream they sit in.

### Future Settings

Each of these three decisions is made in one place, so a plan setting can choose another answer later. None is a setting yet. Go makes the first two. "Streamline Rules Live In Go" in `docs/development/network-engine.md` names their code. The engine counts active legs, in `active_leg_counts` in `commission/streamline.rs`.

| Decision | Built | Other options |
|---|---|---|
| Which streams a recruit may join | The streams the sponsor sits in that do not withhold the sponsor | Owned streams first under round robin. The sponsor's newest earned stream under sponsor stream. Round robin without the joined stream. A per-member target stream |
| What happens to an owner's streams when the owner leaves | No owner, or deleted if empty | Transfer to the new top member. Transfer to the leaver's own sponsor |
| How active legs are counted | Per person, across streams | Per stream |

### Who Decides, and What Restore Checks

Go holds a streamline's settings and decides every change (MLM-1234). The engine holds no settings. It applies the steps Go sends, or none of them.

The engine used to decide. Restore then checked three rules that it no longer checks. Go keeps each of them now.

| Rule | Why restore checked it | What keeps it now |
|---|---|---|
| One join order fits every stream at once | No order of joins could build a structure that broke it, so restore took it as damage | A join goes at the end of a stream and names a current member |
| A true sponsor sits above their recruit in every stream that holds both | The old removal looked for sponsors in the stream | The same join rule. A leaver's recruits go to the leaver's own sponsor |
| When `freeze_on_demotion` is `no_effect`, no stream is frozen | The engine held the setting | An allowance change plans no freeze under `no_effect` |

A snapshot damaged in only those three ways restores. Loading a saved streamline compares its seats, sponsors and frozen flags with the tables. That finds the damage, unless the tables hold the same damage.

Two checks are stricter than they were. The in-tree sponsor has to be the person directly above. An empty stream with no owner is always refused.

## Monoline Variant

A monoline (single leg) plan is a degenerate case of streamline. Not a separate plan type. Not a separate tree type. It is a streamline configured with:

| Streamline option | Monoline setting |
|------------------|-----------------|
| Additional streams per rank | 0 for all ranks (only one stream ever) |
| Per-level min_rank | 0 or none (no rank gating at any level) |
| Per-level percent | Simple override percentages |
| Stream assignment | N/A (only one stream exists) |

This produces monoline behavior: one vertical line, first-come-first-served, override commissions on everyone below you. Everyone is in the same stream. New recruits are appended to the bottom.

No separate implementation is needed. The monoline.md discovery file redirects to the streamline file.

## Streamline-Specific Considerations

**Placement.** Append to the bottom of the assigned stream. No position choice beyond stream selection. No holding tank. No forced placement algorithm.

The legacy system supported chronological insertion by timestamp (splice into the middle of a stream). This is fragile. Updating parent pointers mid-chain creates ordering dependencies and race conditions under concurrent enrollment. Append-to-end is the primary placement model. Chronological ordering for edge cases requires proper locking at the application layer.

**Uncompressed mode.** The legacy system only supported the compressed (dynamic) commission walk for streamline. A classic (uncompressed) mode, where every person earns at their actual position's level rate regardless of rank, is lower priority but configurable:

| Option | Type | What it controls |
|--------|------|-----------------|
| **Uncompressed mode enabled** | boolean | Whether a classic (uncompressed) commission mode is available alongside or instead of dynamic compression. |

Most streamline plans use dynamic compression. Uncompressed mode is the exception.

## Implementation Priority

1. Multi-stream position tracking (the defining data model feature, resolved by separate arena per stream)
2. Dynamic compression walk (algorithm is proven from legacy, needs modernization)
3. Stream assignment logic (sponsor_stream + round_robin)
4. Rank-based stream expansion (ties rank advancement to earning positions)
5. Commission cap
6. Classic (uncompressed) mode (lower priority)

## Implementation Status

Implemented in HEU-9. `StreamlineEngine` holds several streams per structure. Each is a width-1 tree. Dynamic compression walk extends the shared walk in walk.rs with per-level rank thresholds. Go picks the stream a recruit joins: the sponsor's stream, the smallest one, or a named one. Go also plans each freeze and unfreeze. Monoline is validated as a zero-config streamline variant. When a person leaves, the engine joins the person below them to the person above. MLM-1265 seated owners at the top of each stream they earn, added true sponsors, and counted active legs per person. MLM-1264 made freezing withhold only the owner, named the setting's values, and removed the destroy path. MLM-1305 counts the stream a member joined toward their allowance. MLM-1306 limits one allowance to 65,536 seats. MLM-1234 moved every placement rule to Go. `StreamlineEngine` now applies steps and holds no settings.

## What This Enables

- A complete streamline plan configurable through per-level rank thresholds, stream expansion per rank, assignment modes, and demotion freeze behavior.
- Monoline plans are a zero-code configuration of the same streamline engine.
- Stream freeze on demotion withholds only the owner. No rank change moves or removes a member.
- Per-enrollment stream choice gives sponsors meaningful control over their earning structure.
