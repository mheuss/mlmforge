-- One row per link from a plan structure to the saved structure that serves it.
-- ended_at is null while the link is active. replaces is null on a plan
-- structure's first link.
CREATE TABLE structure_links (
    id                 UUID PRIMARY KEY,
    plan_structure_id  UUID NOT NULL,
    saved_structure_id UUID NOT NULL,
    saved_kind         TEXT NOT NULL,
    replaces           UUID,
    metadata           JSONB NOT NULL,
    reason             TEXT NOT NULL,
    linked_at          TIMESTAMPTZ NOT NULL,
    ended_at           TIMESTAMPTZ,
    CONSTRAINT structure_links_plan_id_not_zero CHECK (plan_structure_id <> '00000000-0000-0000-0000-000000000000'),
    CONSTRAINT structure_links_saved_id_not_zero CHECK (saved_structure_id <> '00000000-0000-0000-0000-000000000000'),
    CONSTRAINT structure_links_known_kind CHECK (saved_kind IN
        ('unilevel_tree', 'binary_tree', 'matrix_tree', 'streamline', 'board')),
    CONSTRAINT structure_links_metadata_object CHECK (jsonb_typeof(metadata) = 'object'),
    CONSTRAINT structure_links_has_reason CHECK (reason <> ''),
    CONSTRAINT structure_links_not_its_own CHECK (replaces <> id),
    CONSTRAINT structure_links_replaced_once UNIQUE (replaces),
    -- The target of the foreign key below, which keeps a replacement on the same
    -- plan structure as the link it replaces.
    CONSTRAINT structure_links_id_and_plan UNIQUE (id, plan_structure_id),
    CONSTRAINT structure_links_replaces_same_plan FOREIGN KEY (replaces, plan_structure_id)
        REFERENCES structure_links (id, plan_structure_id)
);

CREATE UNIQUE INDEX structure_links_active_idx ON structure_links (plan_structure_id)
    WHERE ended_at IS NULL;

CREATE UNIQUE INDEX structure_links_first_idx ON structure_links (plan_structure_id)
    WHERE replaces IS NULL;
