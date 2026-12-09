-- +goose Up

-- IMM-3176 (epic IMM-3162, ADR 0005 section 4.5, D11): a prompt step declares
-- its structured output as named, typed fields. The engine builds the agent's
-- output schema from them and validates the reply. An empty list is a step with
-- free output, which is what every existing step has.
--
-- Only prompt steps declare fields. The shape of each field (names, types, one
-- level of nesting) is held by the step routes, which return 422 for a bad
-- declaration; the database keeps it an array of at most 64 KiB.
ALTER TABLE workflow_steps
    ADD COLUMN output_fields jsonb NOT NULL DEFAULT '[]',
    ADD CONSTRAINT workflow_steps_output_fields_check CHECK (jsonb_typeof(output_fields) = 'array' AND pg_column_size(output_fields) <= 65536),
    ADD CONSTRAINT workflow_steps_output_fields_kind_check CHECK (kind = 'prompt' OR output_fields = '[]'::jsonb);

-- +goose Down

ALTER TABLE workflow_steps
    DROP CONSTRAINT workflow_steps_output_fields_kind_check,
    DROP CONSTRAINT workflow_steps_output_fields_check,
    DROP COLUMN output_fields;
