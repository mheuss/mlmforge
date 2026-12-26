-- One row per streamline. projected_version is the stream version its rows reflect.
CREATE TABLE streamlines (
    structure_id             UUID PRIMARY KEY,
    assignment_mode          TEXT NOT NULL,
    enrollment_stream_choice BOOLEAN NOT NULL,
    freeze_on_demotion       TEXT NOT NULL,
    next_stream_id           BIGINT NOT NULL,
    projected_version        BIGINT NOT NULL,
    created_at               TIMESTAMPTZ NOT NULL,
    CONSTRAINT streamlines_known_assignment_mode CHECK (assignment_mode IN ('sponsor_stream', 'round_robin')),
    CONSTRAINT streamlines_known_freeze_on_demotion CHECK (freeze_on_demotion IN ('freeze_owner', 'no_effect')),
    CONSTRAINT streamlines_next_stream_id_positive CHECK (next_stream_id >= 1),
    CONSTRAINT streamlines_projected_version_positive CHECK (projected_version >= 1)
);

-- One row per stream ever opened. closed_version is null while it is open.
CREATE TABLE streamline_streams (
    structure_id   UUID NOT NULL,
    stream_id      BIGINT NOT NULL,
    owner_id       UUID,
    frozen         BOOLEAN NOT NULL,
    created_at     TIMESTAMPTZ NOT NULL,
    opened_version BIGINT NOT NULL,
    closed_version BIGINT,
    PRIMARY KEY (structure_id, stream_id),
    CONSTRAINT streamline_streams_stream_id_positive CHECK (stream_id >= 1),
    CONSTRAINT streamline_streams_opened_version_positive CHECK (opened_version >= 1),
    CONSTRAINT streamline_streams_closed_after_opened CHECK (closed_version >= opened_version)
);

-- One row per time a person was seated in a stream. left_version is null while
-- they are in it. (seated_version, seated_step) orders a stream from the top down.
CREATE TABLE streamline_seats (
    structure_id   UUID NOT NULL,
    stream_id      BIGINT NOT NULL,
    seated_version BIGINT NOT NULL,
    seated_step    INTEGER NOT NULL,
    user_id        UUID NOT NULL,
    enrolled_at    TIMESTAMPTZ NOT NULL,
    left_version   BIGINT,
    PRIMARY KEY (structure_id, stream_id, seated_version, seated_step),
    CONSTRAINT streamline_seats_stream_id_positive CHECK (stream_id >= 1),
    CONSTRAINT streamline_seats_seated_version_positive CHECK (seated_version >= 1),
    CONSTRAINT streamline_seats_seated_step_not_negative CHECK (seated_step >= 0),
    CONSTRAINT streamline_seats_left_after_seated CHECK (left_version >= seated_version)
);

CREATE UNIQUE INDEX streamline_seats_active_idx ON streamline_seats (structure_id, user_id, stream_id)
    WHERE left_version IS NULL;

-- One row for each event that made a person a member. left_version is null while
-- they are in.
CREATE TABLE streamline_members (
    structure_id   UUID NOT NULL,
    user_id        UUID NOT NULL,
    joined_version BIGINT NOT NULL,
    sponsor_id     UUID,
    joined_at      TIMESTAMPTZ NOT NULL,
    left_version   BIGINT,
    PRIMARY KEY (structure_id, user_id, joined_version),
    CONSTRAINT streamline_members_joined_version_positive CHECK (joined_version >= 1),
    CONSTRAINT streamline_members_left_after_joined CHECK (left_version >= joined_version)
);

CREATE UNIQUE INDEX streamline_members_active_idx ON streamline_members (structure_id, user_id)
    WHERE left_version IS NULL;

ALTER TABLE tree_snapshots
    DROP CONSTRAINT tree_snapshots_tree_type_check,
    ADD CONSTRAINT tree_snapshots_tree_type_check CHECK (tree_type IN ('unilevel', 'binary', 'matrix', 'streamline'));
