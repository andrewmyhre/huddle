-- +goose Up

-- IMM-3166 (epic IMM-3162, ADR 0005 section 5.3): child runs. A sub-workflow
-- step starts a child run of the workflow it calls: an ordinary workflow_runs
-- row in the same project, started by the root run's starter, walked by its own
-- goroutine. parent_run_id and parent_step_execution_id say which step of which
-- run started it, root_run_id is the top run of the tree (null on a top run),
-- depth is how far down the tree it is (0 on a top run, at most 5), and
-- item_index is 0 for a sub-workflow (the item's index for a for-each).
-- UNIQUE (parent_step_execution_id, item_index) makes creating a child
-- idempotent: a restart never makes a second child for the same item.
-- output is the run's final output, written with its final status.
ALTER TABLE workflow_runs
    ADD COLUMN parent_run_id uuid,
    ADD COLUMN parent_step_execution_id uuid,
    ADD COLUMN root_run_id uuid,
    ADD COLUMN depth integer NOT NULL DEFAULT 0,
    ADD COLUMN item_index integer,
    ADD COLUMN output jsonb,
    ADD CONSTRAINT workflow_runs_parent_run_fkey FOREIGN KEY (parent_run_id) REFERENCES workflow_runs(id) ON DELETE CASCADE,
    ADD CONSTRAINT workflow_runs_parent_step_fkey FOREIGN KEY (parent_step_execution_id) REFERENCES workflow_run_steps(id) ON DELETE CASCADE,
    ADD CONSTRAINT workflow_runs_root_run_fkey FOREIGN KEY (root_run_id) REFERENCES workflow_runs(id) ON DELETE CASCADE,
    ADD CONSTRAINT workflow_runs_depth_check CHECK (depth BETWEEN 0 AND 5),
    ADD CONSTRAINT workflow_runs_item_index_check CHECK (item_index IS NULL OR item_index >= 0),
    -- A top run has none of the tree columns and depth 0; a child has all of them and depth 1 or more.
    ADD CONSTRAINT workflow_runs_tree_check CHECK (
        (parent_run_id IS NULL AND parent_step_execution_id IS NULL AND root_run_id IS NULL AND item_index IS NULL AND depth = 0)
        OR (parent_run_id IS NOT NULL AND parent_step_execution_id IS NOT NULL AND root_run_id IS NOT NULL AND item_index IS NOT NULL AND depth >= 1)),
    -- The same cap as an execution's output, measured as pg_column_size.
    ADD CONSTRAINT workflow_runs_output_check CHECK (output IS NULL OR (jsonb_typeof(output) = 'object' AND pg_column_size(output) <= 65536)),
    ADD CONSTRAINT workflow_runs_child_key UNIQUE (parent_step_execution_id, item_index);

-- The children of a run, and the whole tree of a top run (cancel, the 200 child cap).
CREATE INDEX workflow_runs_parent ON workflow_runs (parent_run_id, created_at, id) WHERE parent_run_id IS NOT NULL;
CREATE INDEX workflow_runs_root ON workflow_runs (root_run_id) WHERE root_run_id IS NOT NULL;

-- +goose Down

DROP INDEX workflow_runs_root;
DROP INDEX workflow_runs_parent;
ALTER TABLE workflow_runs
    DROP CONSTRAINT workflow_runs_child_key,
    DROP CONSTRAINT workflow_runs_output_check,
    DROP CONSTRAINT workflow_runs_tree_check,
    DROP CONSTRAINT workflow_runs_item_index_check,
    DROP CONSTRAINT workflow_runs_depth_check,
    DROP CONSTRAINT workflow_runs_root_run_fkey,
    DROP CONSTRAINT workflow_runs_parent_step_fkey,
    DROP CONSTRAINT workflow_runs_parent_run_fkey,
    DROP COLUMN output,
    DROP COLUMN item_index,
    DROP COLUMN depth,
    DROP COLUMN root_run_id,
    DROP COLUMN parent_step_execution_id,
    DROP COLUMN parent_run_id;
