-- +goose Up

-- IMM-3222 (ADR 0006 section 3.5, epic IMM-3215): a step in a for-each body
-- may be marked yield. Each finished execution of a yielding step appends one
-- entry, {item_index, step, answer, output}, to the for-each's yields. Only a
-- body step can yield: the step routes refuse yield on a top-level step (422),
-- and the CHECK holds the same rule for any other writer.
ALTER TABLE workflow_steps
    ADD COLUMN yield boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT workflow_steps_yield_body_check CHECK (NOT yield OR parent_step_id IS NOT NULL);

-- +goose Down

ALTER TABLE workflow_steps
    DROP CONSTRAINT workflow_steps_yield_body_check,
    DROP COLUMN yield;
