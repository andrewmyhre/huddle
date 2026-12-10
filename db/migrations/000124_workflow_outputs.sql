-- +goose Up

-- IMM-3177 (epic IMM-3162, ADR 0005 section 4.6, D12): a workflow declares named
-- outputs, each mapped from one field of one of its steps. When a run ends the
-- engine resolves them and stores them in workflow_runs.output. An empty list is
-- a workflow with no declared outputs, which is what every existing workflow
-- has; its runs keep the output of their last finished step.
--
-- The shape of each entry (name, label, description, from, type) is held by the
-- workflow route, which returns 422 for a bad declaration; the database keeps it
-- an array of at most 64 KiB.
ALTER TABLE workflows
    ADD COLUMN outputs jsonb NOT NULL DEFAULT '[]',
    ADD CONSTRAINT workflows_outputs_check CHECK (jsonb_typeof(outputs) = 'array' AND pg_column_size(outputs) <= 65536);

-- +goose Down

ALTER TABLE workflows
    DROP CONSTRAINT workflows_outputs_check,
    DROP COLUMN outputs;
