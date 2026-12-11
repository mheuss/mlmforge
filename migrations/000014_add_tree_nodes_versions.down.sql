ALTER TABLE tree_nodes
    DROP COLUMN IF EXISTS rejected_by_event_id,
    DROP COLUMN IF EXISTS removed_version,
    DROP COLUMN IF EXISTS placed_version;
