-- A snapshot is a copy of what the event stream rebuilds, so these can go.
DELETE FROM tree_snapshots WHERE tree_type = 'streamline';

ALTER TABLE tree_snapshots
    DROP CONSTRAINT IF EXISTS tree_snapshots_tree_type_check,
    ADD CONSTRAINT tree_snapshots_tree_type_check CHECK (tree_type IN ('unilevel', 'binary', 'matrix'));

DROP TABLE IF EXISTS streamline_members;
DROP TABLE IF EXISTS streamline_seats;
DROP TABLE IF EXISTS streamline_streams;
DROP TABLE IF EXISTS streamlines;
