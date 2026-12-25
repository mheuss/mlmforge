-- run_number orders runs by when they were created.
ALTER TABLE commission_runs
    ADD COLUMN run_number BIGINT GENERATED ALWAYS AS IDENTITY,
    ADD CONSTRAINT commission_runs_run_number UNIQUE (run_number);

-- The saved structure that each plan structure used in a run. carried_not_used
-- holds the carried volume that carried_choice left unused.
CREATE TABLE commission_run_structures (
    run_id             UUID NOT NULL REFERENCES commission_runs (id),
    plan_structure_id  UUID NOT NULL,
    name               TEXT NOT NULL,
    saved_structure_id UUID NOT NULL,
    saved_kind         TEXT NOT NULL,
    carried_choice     TEXT,
    carried_not_used   JSONB,
    PRIMARY KEY (run_id, plan_structure_id),
    CONSTRAINT run_structures_plan_id_not_zero CHECK (plan_structure_id <> '00000000-0000-0000-0000-000000000000'),
    CONSTRAINT run_structures_has_name CHECK (name <> ''),
    CONSTRAINT run_structures_saved_id_not_zero CHECK (saved_structure_id <> '00000000-0000-0000-0000-000000000000'),
    CONSTRAINT run_structures_known_kind CHECK (saved_kind IN
        ('unilevel_tree', 'binary_tree', 'matrix_tree', 'streamline', 'board')),
    CONSTRAINT run_structures_known_choice CHECK (carried_choice IN ('keep', 'drop')),
    CONSTRAINT run_structures_choice_with_volume CHECK ((carried_choice IS NULL) = (carried_not_used IS NULL)),
    CONSTRAINT run_structures_volume_object CHECK (jsonb_typeof(carried_not_used) = 'object')
);

-- structure is a label: the name that the run recorded for the plan structure.
-- The new foreign key also proves that the run exists, so the old one would only
-- check each row twice.
ALTER TABLE commission_results
    DROP CONSTRAINT commission_results_run_id_fkey,
    ADD COLUMN plan_structure_id UUID NOT NULL,
    ADD CONSTRAINT commission_results_run_structure_fkey FOREIGN KEY (run_id, plan_structure_id)
        REFERENCES commission_run_structures (run_id, plan_structure_id);

-- Serves the DELETE that makes a retried save idempotent.
DROP INDEX commission_results_run_structure_idx;
CREATE INDEX commission_results_run_structure_idx ON commission_results (run_id, plan_structure_id);

-- The saved structure that each plan structure used in a period's latest rank
-- evaluation.
CREATE TABLE rank_evaluation_structures (
    period_id          TEXT COLLATE "C" NOT NULL,
    plan_structure_id  UUID NOT NULL,
    saved_structure_id UUID NOT NULL,
    PRIMARY KEY (period_id, plan_structure_id),
    CONSTRAINT rank_structures_has_period CHECK (period_id <> ''),
    CONSTRAINT rank_structures_plan_id_not_zero CHECK (plan_structure_id <> '00000000-0000-0000-0000-000000000000'),
    CONSTRAINT rank_structures_saved_id_not_zero CHECK (saved_structure_id <> '00000000-0000-0000-0000-000000000000')
);
