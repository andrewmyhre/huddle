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

-- The instance audit gains two actions: seed (the environment's value stored on
-- a first start) and reset (a delete that stored the environment's value again).
ALTER TABLE instance_audit_events DROP CONSTRAINT instance_audit_events_action_check;
ALTER TABLE instance_audit_events ADD CONSTRAINT instance_audit_events_action_check
    CHECK ((action = ANY (ARRAY['create'::text, 'patch'::text, 'delete'::text, 'list'::text, 'seed'::text, 'reset'::text])));

-- +goose Down

DELETE FROM instance_audit_events WHERE action IN ('seed', 'reset');
ALTER TABLE instance_audit_events DROP CONSTRAINT instance_audit_events_action_check;
ALTER TABLE instance_audit_events ADD CONSTRAINT instance_audit_events_action_check
    CHECK ((action = ANY (ARRAY['create'::text, 'patch'::text, 'delete'::text, 'list'::text])));
ALTER TABLE install_integrations
    DROP CONSTRAINT install_integrations_source_check,
    DROP COLUMN source;
