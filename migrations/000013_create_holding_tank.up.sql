-- One row per stay in a tree's holding tank. left_at is null while the user is
-- in it.
CREATE TABLE holding_tank (
    id                   UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tree_id              UUID NOT NULL,
    user_id              UUID NOT NULL,
    entry_reason         TEXT NOT NULL CHECK (entry_reason IN ('removal', 'admin', 'rank_access')),
    sponsor_id           UUID,
    enrolled_at          TIMESTAMPTZ NOT NULL,
    placed_version       BIGINT,
    first_placed_version BIGINT,
    entered_version      BIGINT NOT NULL,
    entered_at           TIMESTAMPTZ NOT NULL,
    entered_by_event_id  UUID NOT NULL,
    left_at              TIMESTAMPTZ,
    left_by_event_id     UUID
);

CREATE UNIQUE INDEX idx_holding_tank_tree_user_active ON holding_tank(tree_id, user_id)
    WHERE left_at IS NULL;

-- An event enters a user at most once.
CREATE UNIQUE INDEX idx_holding_tank_entry ON holding_tank(entered_by_event_id, user_id);

CREATE INDEX idx_holding_tank_order
    ON holding_tank(tree_id, COALESCE(first_placed_version, entered_version), user_id)
    WHERE left_at IS NULL;
