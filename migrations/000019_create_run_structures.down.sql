DROP TABLE IF EXISTS rank_evaluation_structures;
DROP INDEX IF EXISTS commission_results_run_structure_idx;
ALTER TABLE commission_results
    DROP COLUMN IF EXISTS plan_structure_id,
    ADD CONSTRAINT commission_results_run_id_fkey FOREIGN KEY (run_id) REFERENCES commission_runs (id);
CREATE INDEX commission_results_run_structure_idx ON commission_results (run_id, structure);
DROP TABLE IF EXISTS commission_run_structures;
ALTER TABLE commission_runs DROP COLUMN IF EXISTS run_number;
