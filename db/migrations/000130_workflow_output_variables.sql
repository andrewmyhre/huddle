-- +goose Up

-- IMM-3233: a declared output field of a step can be promoted to a workflow
-- variable, which later steps read as {{name}}. The promotion is stored on the
-- field, in the output_fields jsonb ("variable": true), so it needs no column.
-- A yielding step's fields cannot be promoted (the owner's rule, 2026-12-11):
-- the step routes and the import refuse it (422), and this CHECK holds the
-- same rule for any other writer. Names (input rules, unique across the
-- workflow, no clash with an input or a reserved name) are checked by the
-- routes, since they span rows and the workflow's inputs.
ALTER TABLE workflow_steps
    ADD CONSTRAINT workflow_steps_yield_variable_check CHECK (NOT yield OR NOT jsonb_path_exists(output_fields, '$[*] ? (@.variable == true)'));

-- +goose Down

ALTER TABLE workflow_steps
    DROP CONSTRAINT workflow_steps_yield_variable_check;
