-- One row per board plan. projected_version is the stream version its rows reflect.
CREATE TABLE board_plans (
    structure_id         UUID PRIMARY KEY,
    width                SMALLINT NOT NULL,
    height               SMALLINT NOT NULL,
    re_entry_enabled     BOOLEAN NOT NULL,
    re_entry_position    TEXT NOT NULL,
    max_cascade_depth    BIGINT NOT NULL,
    max_seats_per_person SMALLINT NOT NULL,
    sponsor_tree_id      UUID NOT NULL,
    next_board_seq       BIGINT NOT NULL,
    projected_version    BIGINT NOT NULL,
    created_at           TIMESTAMPTZ NOT NULL,
    CONSTRAINT board_plans_width_in_range CHECK (width BETWEEN 2 AND 5),
    CONSTRAINT board_plans_height_in_range CHECK (height BETWEEN 1 AND 4),
    CONSTRAINT board_plans_known_re_entry_position CHECK (re_entry_position IN ('bottom', 'sponsor_board')),
    CONSTRAINT board_plans_max_cascade_depth_in_range CHECK (max_cascade_depth BETWEEN 1 AND 1000),
    CONSTRAINT board_plans_one_seat_per_person CHECK (max_seats_per_person = 1),
    CONSTRAINT board_plans_next_board_seq_positive CHECK (next_board_seq >= 1),
    CONSTRAINT board_plans_projected_version_positive CHECK (projected_version >= 1)
);

-- One row per board ever opened. closed_version is null while it is open.
CREATE TABLE boards (
    structure_id     UUID NOT NULL,
    board_id         UUID NOT NULL,
    seq              BIGINT NOT NULL,
    parent_board_id  UUID,
    created_at       TIMESTAMPTZ NOT NULL,
    last_activity_at TIMESTAMPTZ NOT NULL,
    opened_version   BIGINT NOT NULL,
    closed_version   BIGINT,
    close_reason     TEXT,
    PRIMARY KEY (structure_id, board_id),
    CONSTRAINT boards_seq_unique UNIQUE (structure_id, seq),
    CONSTRAINT boards_seq_not_negative CHECK (seq >= 0),
    CONSTRAINT boards_opened_version_positive CHECK (opened_version >= 1),
    CONSTRAINT boards_closed_after_opened CHECK (closed_version >= opened_version),
    CONSTRAINT boards_known_close_reason CHECK (close_reason IN ('cycled', 'dissolved')),
    CONSTRAINT boards_closed_with_reason CHECK ((closed_version IS NULL) = (close_reason IS NULL))
);

-- One row per time a person was seated on a board. left_version is null while
-- they are on it. (seated_version, seated_step, seated_index) orders a board's seats.
CREATE TABLE board_seats (
    structure_id   UUID NOT NULL,
    board_id       UUID NOT NULL,
    seated_version BIGINT NOT NULL,
    seated_step    INTEGER NOT NULL,
    seated_index   INTEGER NOT NULL,
    user_id        UUID NOT NULL,
    left_version   BIGINT,
    PRIMARY KEY (structure_id, board_id, seated_version, seated_step, seated_index),
    CONSTRAINT board_seats_seated_version_positive CHECK (seated_version >= 1),
    CONSTRAINT board_seats_seated_step_not_negative CHECK (seated_step >= 0),
    CONSTRAINT board_seats_seated_index_not_negative CHECK (seated_index >= 0),
    CONSTRAINT board_seats_left_after_seated CHECK (left_version >= seated_version)
);

CREATE UNIQUE INDEX board_seats_active_idx ON board_seats (structure_id, board_id, user_id)
    WHERE left_version IS NULL;

-- One row per time a person joined. left_version is null while they are in.
CREATE TABLE board_members (
    structure_id   UUID NOT NULL,
    user_id        UUID NOT NULL,
    joined_version BIGINT NOT NULL,
    sponsor_id     UUID,
    joined_at      TIMESTAMPTZ NOT NULL,
    left_version   BIGINT,
    leave_reason   TEXT,
    PRIMARY KEY (structure_id, user_id, joined_version),
    CONSTRAINT board_members_joined_version_positive CHECK (joined_version >= 1),
    CONSTRAINT board_members_left_after_joined CHECK (left_version >= joined_version),
    CONSTRAINT board_members_known_leave_reason CHECK (leave_reason IN ('removed', 'compressed', 'finished')),
    CONSTRAINT board_members_left_with_reason CHECK ((left_version IS NULL) = (leave_reason IS NULL))
);

CREATE UNIQUE INDEX board_members_active_idx ON board_members (structure_id, user_id)
    WHERE left_version IS NULL;

-- One row per cycle, with the event that caused it.
CREATE TABLE board_cycles (
    structure_id      UUID NOT NULL,
    version           BIGINT NOT NULL,
    cycle_index       INTEGER NOT NULL,
    event_id          UUID NOT NULL,
    board_id          UUID NOT NULL,
    user_id           UUID NOT NULL,
    outcome           TEXT NOT NULL,
    re_entry_board_id UUID,
    new_board_ids     UUID[] NOT NULL,
    cycled_at         TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (structure_id, version, cycle_index),
    CONSTRAINT board_cycles_version_positive CHECK (version >= 1),
    CONSTRAINT board_cycles_cycle_index_not_negative CHECK (cycle_index >= 0),
    CONSTRAINT board_cycles_known_outcome CHECK (outcome IN ('finished', 'reentered')),
    CONSTRAINT board_cycles_board_unique UNIQUE (structure_id, board_id),
    CONSTRAINT board_cycles_reentered_with_board CHECK ((outcome = 'reentered') = (re_entry_board_id IS NOT NULL)),
    CONSTRAINT board_cycles_has_new_boards CHECK (cardinality(new_board_ids) >= 1)
);

ALTER TABLE tree_snapshots
    DROP CONSTRAINT tree_snapshots_tree_type_check,
    ADD CONSTRAINT tree_snapshots_tree_type_check CHECK (tree_type IN ('unilevel', 'binary', 'matrix', 'streamline', 'board_plan'));
