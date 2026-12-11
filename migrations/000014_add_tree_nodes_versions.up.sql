-- placed_version has no default, so this fails on a table that holds rows.
ALTER TABLE tree_nodes
    ADD COLUMN placed_version BIGINT NOT NULL,
    ADD COLUMN removed_version BIGINT,
    ADD COLUMN rejected_by_event_id UUID;
