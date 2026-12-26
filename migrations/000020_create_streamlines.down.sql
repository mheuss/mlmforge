-- The event stream rebuilds what a snapshot holds, so a streamline's snapshots
-- and the record of its attempts can go. The events stay, but nothing refills
-- the dropped tables. A streamline changed since its creation cannot be loaded
-- after a down and up.
DELETE FROM tree_snapshots WHERE tree_type = 'streamline';
DELETE FROM tree_snapshot_attempts WHERE tree_id IN (SELECT structure_id FROM streamlines);

ALTER TABLE tree_snapshots
    DROP CONSTRAINT IF EXISTS tree_snapshots_tree_type_check,
    ADD CONSTRAINT tree_snapshots_tree_type_check CHECK (tree_type IN ('unilevel', 'binary', 'matrix'));

DROP TABLE IF EXISTS streamline_members;
DROP TABLE IF EXISTS streamline_seats;
DROP TABLE IF EXISTS streamline_streams;
DROP TABLE IF EXISTS streamlines;
