-- The event stream rebuilds what a snapshot holds, so a board plan's snapshots
-- and the record of its attempts can go. The DROPs lose every board plan row.
-- Applying the migration again creates empty tables.
DELETE FROM tree_snapshots WHERE tree_type = 'board_plan';
DELETE FROM tree_snapshot_attempts WHERE tree_id IN (SELECT structure_id FROM board_plans);

ALTER TABLE tree_snapshots
    DROP CONSTRAINT IF EXISTS tree_snapshots_tree_type_check,
    ADD CONSTRAINT tree_snapshots_tree_type_check CHECK (tree_type IN ('unilevel', 'binary', 'matrix', 'streamline'));

DROP TABLE IF EXISTS board_cycles;
DROP TABLE IF EXISTS board_members;
DROP TABLE IF EXISTS board_seats;
DROP TABLE IF EXISTS boards;
DROP TABLE IF EXISTS board_plans;
