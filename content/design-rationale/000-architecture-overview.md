# 000: Architecture Overview

> **Three of the four diagrams below show shipped code only.** The context
> wiring diagram shows what is wired today and marks what is not. For the target decomposition the system is built toward, read
> [001](001-bounded-contexts.md), which carries its own status banner.

This document is the map. It shows how the pieces fit together so you can find
your way into the rest of the folder. Every other document here explains one
decision in depth. This one explains none of them, it just shows where they sit.

Read this first if you are new. Then follow the links.

## Context Wiring Today

MLMForge is a modular monolith. Eight bounded contexts live under `internal/`.
Only Network Engine and Platform are mostly built. Operations implements one of
its interfaces, and Commerce implements two. The rest are interface and type
declarations waiting to be built.

```mermaid
flowchart TD
    ne["Network Engine<br/>internal/networkengine"]
    pf["Platform<br/>internal/platform"]
    cfg["config"]
    obs["observability"]
    per["period"]
    id["Identity"]
    fin["Financial"]
    com["Commerce"]
    eng["Engagement"]
    ops["Operations"]
    por["Portals"]

    ne --> pf
    ops --> pf
    com --> pf
    ne --> cfg
    ne --> per
    ne -. "signal handler, not wired" .-> obs

    classDef built fill:#2d6a4f,stroke:#1b4332,color:#fff
    classDef support fill:#40516e,stroke:#2b3648,color:#fff
    classDef stub fill:#5a5a5a,stroke:#3d3d3d,color:#ddd,stroke-dasharray: 5 3
    class ne,pf,ops,com built
    class cfg,obs,per support
    class id,fin,eng,por stub
```

Green has an implementation. Blue is a support package, not a bounded context.
Gray and dashed means the package exists but has no method bodies. Three of the
four declare interfaces and types. `portals` is four lines of package comment.
Nothing imports any of them.

Operations is green for `CaseManager`. Its other interfaces have no
implementation. `cmd/mlmforge` turns Network Engine's notices into the ones
Operations takes. Neither package imports the other.

Commerce is green for `OrderStore` and `RefundStore`. Its other interfaces have
no implementation. `mlmforge orders load` saves orders through `OrderStore`. No
command saves refunds yet.

Edges are the non-test imports reported by `go list`. All three cross-context
edges point at Platform. Network Engine, Operations and Commerce import it.
`config` and `period` are pulled in by `rank_driver.go`.

The dashed edge is a relationship the code intends and does not yet have.
`observability.Observer.HandleSignal` is built to receive the worker's signal
lines through `networkengine.WithSignalHandler`, but nothing in production
registers it, so there is no import in either direction. `cmd/mlmforge` uses
`observability` and `platform` and never constructs an `EngineClient`.

There is no event bus. Domain events are declared as structs and nothing emits
or consumes them. Saved events take another path. `mlmforge events deliver` hands
them to subscribers, as ADR-028 in `DEVELOPMENT.md` describes.

| Read next | For |
|-----------|-----|
| [001](001-bounded-contexts.md) | Why these eight contexts, and the dependency graph they are built toward |
| [002](002-context-boundaries.md) | Why a context cannot reach into another one |
| [004](004-interface-contracts.md) | Where interfaces live and how extraction is meant to work |

## The Go to Rust Seam

The Network Engine is the Rust component. It owns tree structures, rank
evaluation, plan validation, streamline and board plan operations, snapshots,
and commission calculation. Every other context is Go. The two talk over NDJSON
on a subprocess pipe, and Go consumers never see Rust.

```mermaid
flowchart LR
    subgraph gop["Go process"]
        caller["Caller code"]
        client["EngineClient<br/>engine_client.go"]
        iface{{"EngineTransport<br/>Call, Close"}}
        stdio["StdioTransport<br/>transport_stdio.go"]
        obs["observability<br/>signal pipeline"]
    end

    subgraph rustp["Rust subprocess: network-engine-worker"]
        loop["main.rs read loop<br/>panic catch_unwind"]
        disp["dispatch by op string"]
        hand["handlers: tree, commission,<br/>board_plan, streamline,<br/>rank, snapshot, common"]
        state[("WorkerState<br/>plan + trees")]
        lib["network-engine crate<br/>tree, commission, rank,<br/>config, streamline, board_plan"]
    end

    caller --> client
    client --> iface
    iface --> stdio
    stdio -- "request line on stdin" --> loop
    loop --> disp
    disp --> hand
    hand <--> state
    hand --> lib
    loop -- "response line on stdout" --> stdio
    loop -- "signal line on stdout" --> stdio
    stdio -- "type=signal" --> obs
    stdio -- "result" --> client

    classDef go fill:#2d6a4f,stroke:#1b4332,color:#fff
    classDef rust fill:#8a4b2a,stroke:#5c3119,color:#fff
    class caller,client,iface,stdio,obs go
    class loop,disp,hand,state,lib rust
```

`EngineTransport` has two methods, `Call` and `Close`. `StdioTransport` is the
only production implementation. Tests use an in-package mock, so no Rust
binary is needed to test a Go consumer. A gRPC transport can implement the same interface later
without touching any consumer.

Responses and log signals share one stdout stream. The Go reader routes each
line by whether it carries `"type": "signal"`.

| Read next | For |
|-----------|-----|
| [003](003-network-engine-design.md) | Why Rust, why CV-only volume, why position-indexed trees |
| [019](019-ndjson-protocol.md) | The envelope, the error code taxonomy, panic recovery, cancellation |
| [023](023-snapshot-persistence.md) | How one structure at a time is serialized and restored |

## A Commission Calculation

Every commission op follows the same shape. The plan is loaded once and
validated at that door. Calculation requests carry data, never config.

```mermaid
flowchart TD
    lp["op: load_plan"]
    val{"validate<br/>CompensationPlan"}
    perr["INVALID_PLAN or<br/>UNSUPPORTED_PLAN_VERSION"]
    store[("WorkerState.plan")]
    calc["op: calculate_unilevel"]
    rp{"require_plan"}
    noplan["NO_PLAN"]
    params["parse params:<br/>structure, plan_structure_id,<br/>snapshots, volume"]
    reqtree{"require_unilevel_tree"}
    snf["STRUCTURE_NOT_FOUND"]
    find{"find_unilevel_structure<br/>by ID in the plan"}
    psnf["PLAN_STRUCTURE_NOT_FOUND"]
    cu["calculate_unilevel<br/>commission/unilevel.rs"]
    prep["prep: build_rank_ordinals,<br/>evaluate_eligibility,<br/>build_pass_up_context"]
    cfgw["LevelWalkConfig"]
    walk["walk_level_commissions<br/>commission/walk.rs"]
    sort["sort_earnings"]
    out["Vec of CommissionEarning"]

    lp --> val
    val -- "fails" --> perr
    val -- "passes" --> store

    calc --> rp
    rp -- "none loaded" --> noplan
    rp -- "found" --> params
    params --> reqtree
    reqtree -- "not held" --> snf
    reqtree -- "held, unilevel" --> find
    find -- "no match" --> psnf
    find -- "match" --> cu

    store -.-> rp
    store -.-> find

    cu --> prep
    prep --> cfgw
    cfgw --> walk
    walk --> sort
    sort --> out

    classDef gate fill:#8a6d1f,stroke:#5c4814,color:#fff
    classDef err fill:#7a2e2e,stroke:#521f1f,color:#fff
    classDef work fill:#2d6a4f,stroke:#1b4332,color:#fff
    class val,rp,reqtree,find gate
    class perr,noplan,snf,psnf err
    class cu,prep,cfgw,walk,sort,out work
```

Unilevel is the example. Matrix, stairstep, generation, and streamline follow
the same path into `walk.rs`. Binary pairs leg volume instead of walking
levels, so it stays standalone. Board plan calculates over cycle events.

There are seven commission ops, one per plan type.

| Read next | For |
|-----------|-----|
| [017](017-commission-calculation-architecture.md) | Snapshot versus rules, flat output, the prep and walk split |
| [022](022-shared-commission-walk.md) | What lives in `walk.rs` and why there is no calculator trait |
| [028](028-commission-config-from-validated-state.md) | Why config comes from state and never from the request |
| [018](018-config-pipeline.md) | The Go-side validation that runs before the plan ever reaches Rust |

## Where Data Lives

Two persistence models coexist on purpose. Tree topology is an event
projection. Commission data is primary data. Completed orders are primary data
too, and so are refunds and chargebacks. ADR-031 and ADR-033 in `DEVELOPMENT.md`
cover them. The diagram leaves them out.

```mermaid
flowchart TD
    ev[("events<br/>append-only, JSONB")]
    tn[("tree_nodes<br/>adjacency")]
    rust["Rust engine<br/>in-memory arenas"]
    cr[("commission_runs")]
    cres[("commission_results")]
    qh[("qualification_history")]
    prov[("provenance<br/>not built")]

    ev -- "TreeEventConsumer projects" --> tn
    ev -- "TreeMutator projects" --> rust
    tn -. "rebuildable from events" .-> ev
    rust -. "rebuildable from events" .-> ev

    cr --> cres
    cres -.-> prov
    rust -- "RankDriver saves evaluate_ranks results" --> qh

    classDef source fill:#40516e,stroke:#2b3648,color:#fff
    classDef proj fill:#2d6a4f,stroke:#1b4332,color:#fff
    classDef primary fill:#8a6d1f,stroke:#5c4814,color:#fff
    classDef missing fill:#5a5a5a,stroke:#3d3d3d,color:#ddd,stroke-dasharray: 5 3
    class ev source
    class tn,rust proj
    class cr,cres,qh primary
    class prov missing
```

Every node is state. Blue is the source of truth for what it feeds. Green is
derived and can be rebuilt from the blue. Yellow is primary data held in
relational tables rather than rebuilt from events. Grey and dashed is not
built.

The two projection arrows are code that exists but is not yet wired. Both
`TreeEventConsumer` and `TreeMutator` are implemented, and no production code
appends a tree event or calls them. `qualification_history` is grouped with the
primary data because that is where rank results are written and read. Decision
027 does not classify it; that grouping is this diagram's, not 027's.

The split exists because of retention, and the retention it guards against is
not built yet. ADR-003 makes Compact the default mode, which purges raw events
after a ninety-day window. Nothing implements it. `PostgresEventStore` has no
purge, and no migration enforces a window, so no event is deleted today.
HEU-19 tracks the work and is unstarted.

The split is defensive on purpose. Commission records are kept for years. Once
retention does land, provenance in the event stream would put a regulatory
requirement one config toggle away from being violated. Deciding that now costs
nothing. Discovering it after the purge ships costs the records.

Every table lives in the `public` schema. `DEVELOPMENT.md` assigns per-context
schemas, but no migration creates one.

| Read next | For |
|-----------|-----|
| [016](016-eventstore-design.md) | The unified store, stream naming, optimistic concurrency |
| [027](027-provenance-as-primary-data.md) | Why commission data is the documented exception to the projection rule |
| [029](029-commission-provenance-on-the-wire.md) | What the engine will emit once provenance lands |

## Where to Go From Here

[INDEX.md](INDEX.md) lists all thirty documents with a status column. The
compensation plan documents, 008 through 015, describe configurable options per
plan type and are best read when you need one of them.
