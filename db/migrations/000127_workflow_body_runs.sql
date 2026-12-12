-- +goose Up

-- IMM-3220 (ADR 0006 section 3.3, epic IMM-3215): a for-each with an inline
-- body runs the body as one child run per item. The child is an ordinary
-- workflow_runs row of the same workflow whose snapshot is the body; item holds
-- the item it runs for (any JSON value from the list), null on every other run.
-- Only a child run has one.
ALTER TABLE workflow_runs
    ADD COLUMN item jsonb,
    ADD CONSTRAINT workflow_runs_item_check CHECK (item IS NULL OR (parent_run_id IS NOT NULL AND pg_column_size(item) <= 65536));

-- scope is the outer scope a body for-each froze when it started (ADR 0006
-- section 3.4): the stored outputs of the outer steps its body's templates
-- reference. IMM-3221 writes it; null until then and on every other step.
ALTER TABLE workflow_run_steps
    ADD COLUMN scope jsonb,
    ADD CONSTRAINT workflow_run_steps_scope_check CHECK (scope IS NULL OR (jsonb_typeof(scope) = 'object' AND pg_column_size(scope) <= 262144));

-- +goose Down

ALTER TABLE workflow_run_steps
    DROP CONSTRAINT workflow_run_steps_scope_check,
    DROP COLUMN scope;
ALTER TABLE workflow_runs
    DROP CONSTRAINT workflow_runs_item_check,
    DROP COLUMN item;
