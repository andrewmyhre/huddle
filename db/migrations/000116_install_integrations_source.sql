-- +goose Up

-- IMM-3150 (epic IMM-3148, ADR 0004 section 3.3 amendment A): the global level
-- is stored for every kind and the stored row wins; the deployment's
-- environment only seeds the first value. `source` says which wrote the row, so
-- the UI can say "set from the deployment's environment at first start" and an
-- audit reader can tell a seed from an edit. Existing rows were all written
-- from the UI.
ALTER TABLE install_integrations
    ADD COLUMN source text DEFAULT 'ui' NOT NULL,
    ADD CONSTRAINT install_integrations_source_check CHECK ((source = ANY (ARRAY['seed'::text, 'ui'::text])));

-- +goose Down

ALTER TABLE install_integrations
    DROP CONSTRAINT install_integrations_source_check,
    DROP COLUMN source;
