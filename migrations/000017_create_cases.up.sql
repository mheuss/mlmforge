-- One row per wait for a place in a tree. closed_at is null while the case is
-- open. closed_by_event_id is null while it is open and when it was withdrawn.
CREATE TABLE cases (
    id                 UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    kind               TEXT NOT NULL CHECK (kind IN ('tank', 'refused_placement')),
    tree_id            UUID NOT NULL,
    user_id            UUID NOT NULL,
    sponsor_id         UUID,
    enrolled_at        TIMESTAMPTZ NOT NULL,
    code               TEXT,
    opened_at          TIMESTAMPTZ NOT NULL,
    opened_by_event_id UUID NOT NULL,
    opened_position    BIGINT NOT NULL CHECK (opened_position >= 1),
    closed_at          TIMESTAMPTZ,
    closed_by_event_id UUID,
    outcome            TEXT CHECK (outcome IN ('placed', 'dropped', 'withdrawn')),
    CONSTRAINT cases_closed_with_outcome CHECK ((closed_at IS NULL) = (outcome IS NULL)),
    CONSTRAINT cases_closing_event CHECK ((closed_by_event_id IS NOT NULL) = (outcome IS NOT NULL AND outcome <> 'withdrawn')),
    CONSTRAINT cases_tank_not_withdrawn CHECK (kind <> 'tank' OR outcome IS DISTINCT FROM 'withdrawn')
);

CREATE UNIQUE INDEX idx_cases_one_open ON cases (tree_id, user_id)
    WHERE closed_at IS NULL;

CREATE INDEX idx_cases_closed_by_event ON cases (closed_by_event_id)
    WHERE closed_by_event_id IS NOT NULL;

-- One row per notice a case took, and one per withdrawal. A withdrawal has no
-- event. The actor columns are null when the event records nobody.
CREATE TABLE case_entries (
    id             BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    case_id        UUID NOT NULL REFERENCES cases (id),
    user_id        UUID NOT NULL,
    kind           TEXT NOT NULL CHECK (kind IN ('tanked', 'refused', 'placed', 'dropped', 'undone', 'withdrawn')),
    event_id       UUID,
    happened_at    TIMESTAMPTZ NOT NULL,
    sponsor_id     UUID,
    code           TEXT,
    actor_type     TEXT,
    actor_id       TEXT,
    actor_verified BOOLEAN,
    permission     TEXT,
    request_id     TEXT,
    reason         TEXT,
    recorded_at    TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    CONSTRAINT case_entries_event CHECK ((event_id IS NULL) = (kind = 'withdrawn')),
    CONSTRAINT case_entries_withdrawn_by CHECK (kind <> 'withdrawn' OR
        (COALESCE(actor_type, '') <> '' AND COALESCE(actor_id, '') <> '' AND COALESCE(reason, '') <> '')),
    CONSTRAINT case_entries_one_per_notice UNIQUE (event_id, user_id, kind)
);

CREATE INDEX idx_case_entries_case ON case_entries (case_id, id);

-- One row per event that closed a case or was rejected. undone is true once the
-- event is rejected.
CREATE TABLE case_events (
    event_id UUID PRIMARY KEY,
    undone   BOOLEAN NOT NULL
);
