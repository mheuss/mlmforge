-- format has no default, so this fails on a table that holds rows.
ALTER TABLE tree_snapshots
    ADD COLUMN format INTEGER NOT NULL CHECK (format >= 1);
