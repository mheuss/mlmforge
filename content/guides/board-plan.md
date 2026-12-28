# Board Plan Guide

Board plan is a cycling variant of matrix. Small fixed-size matrices fill with distributors. When a board fills completely, the top position cycles out. That member earns a fixed commission when they meet the plan's `commission_eligibility` rules. The board splits into new boards.

## How It Works

1. A small matrix (e.g., 2x2) is created as a "board"
2. Members fill the board from top to bottom in BFS order
3. When all positions are filled, the person at the top cycles out
4. The board splits — each direct child of the root becomes the root of a new board
5. The cycled-out person takes the first open position on a board, if re-entry is on. The re-entry mode picks the board
6. The process repeats

## Configuration

```yaml
structures:
  - name: Sales Board
    id: 3f0c6a52-8d1e-4b7a-9c35-6e2f1a4d7b08
    type: board_plan
    structure:
      width: 2
      height: 2
      max_seats_per_person: 1
    commission:
      board_cycling:
        cycle_commission: 500.00
        re_entry_enabled: true
        re_entry_position: bottom
        max_cycles_per_period: 5
        max_cascade_depth: 10
        stall_threshold_periods: 3
        inactive_compression: true
  - name: Sponsor Tree
    id: b7e94d10-52c6-4f3b-8a1d-0c9e7f6a2d41
    type: unilevel
    # ... unilevel config required
```

Each structure has a permanent `id`. Keep it when you rename the structure or write a new version of the plan. Give a new structure a new UUID. When you copy a plan to start a different one, give every structure a new UUID.

Saved results and carried volume are stored under the `id`. A rename keeps them. A structure with a new `id` starts with none, even when it reuses an old name.

### Dimension Caps

Board plans use small matrices. Width is capped at 2-5 and height at 1-4.

| Config | Positions | Notes |
|--------|-----------|-------|
| 2x2    | 7         | Most common |
| 2x3    | 15        | Medium |
| 3x2    | 13        | Wide |
| 3x3    | 40        | Large |
| 5x4    | 781       | Maximum allowed |

`max_seats_per_person` says how many boards one person can sit on. Leave it out or set it to 1. No other value is accepted yet.

### Companion Unilevel

Board plan structures require a companion unilevel structure. The board plan handles cycling and cycle commissions only. The unilevel handles sponsor-based level commissions.

### Board Cycling Options

| Field | Type | Description |
|-------|------|-------------|
| `cycle_commission` | number > 0 | Fixed dollar amount per cycle |
| `re_entry_enabled` | boolean | Auto re-enter after cycling out |
| `re_entry_position` | `bottom` or `sponsor_board` | Which board new and returning members go to |
| `max_cycles_per_period` | integer >= 1 | How many cycles one member is paid for in a period. Later cycles still happen and pay nothing |
| `max_cascade_depth` | integer 1-1000 | How many cycles deep one chain can go (default 10). A board that fills at the limit stays full until a later change cycles it |
| `stall_threshold_periods` | integer >= 1 | Inactive periods before a board is stalled. Required, but nothing uses it yet |
| `inactive_compression` | boolean | Remove inactive members from boards. Required, but nothing uses it yet |

A board plan copies its seating settings when it is created. Those are `width`, `height`, `max_seats_per_person`, `re_entry_enabled`, `re_entry_position` and `max_cascade_depth`. A later version of the plan does not change them for a board plan that already exists. `cycle_commission` and `max_cycles_per_period` come from the plan that is loaded when cycles are paid.

A cycle pays nothing when its member fails a `commission_eligibility` rule. The board still splits, and the cycle still counts toward `max_cycles_per_period`. The earning lists the rules the member failed.

## Re-Entry Modes

The mode picks a board for a returning member. It also picks one for a new member, and for each person on a board that is dissolved.

Bottom: The person goes to the oldest board with an open position. Older boards fill first.

Sponsor Board: The person goes to the board of the nearest person above them who is on one. A new member's search starts at their sponsor in the sponsor tree. Anyone already in the board plan starts at the sponsor recorded when they joined it. The search then climbs the sponsor tree. When the board it finds is full, they go to the oldest board with an open position. The same happens when nobody above them is on a board.

## Stall Detection

`stall_threshold_periods` is a setting in the plan file. Nothing looks for stalled boards yet.

A board can be dissolved. Everyone on it is seated on another board in the same change, by the re-entry mode. A full board cannot be dissolved until it has cycled. The last board cannot be dissolved. No command dissolves a board yet.

## Inactive Compression

`inactive_compression` is a setting in the plan file. Nothing looks for inactive members yet.

A list of people can be taken off their boards. On each board, everyone behind the person who left moves up one position. This keeps one inactive person from holding up a board. No command does this yet.
