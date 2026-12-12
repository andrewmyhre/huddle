-- +goose Up

-- IMM-3235: a run can be started in a chosen permission mode, and every step
-- session of the run and of the runs under it starts in that mode. NULL is
-- inherit: each step session takes the project's effective default, as before.
-- A child run copies its parent's at creation (InsertChildWorkflowRun).
ALTER TABLE workflow_runs
    ADD COLUMN permission_mode text,
    ADD CONSTRAINT workflow_runs_permission_mode_check CHECK (permission_mode IS NULL OR permission_mode IN ('ask', 'accept_edits', 'auto'));

-- +goose Down

ALTER TABLE workflow_runs
    DROP CONSTRAINT workflow_runs_permission_mode_check,
    DROP COLUMN permission_mode;
