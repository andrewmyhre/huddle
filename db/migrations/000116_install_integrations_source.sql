-- +goose Up

-- IMM-3150 (epic IMM-3148, ADR 0004 section 3.3 amendment A): the global level
-- is stored for every kind and the stored row wins; the deployment's
-- environment only seeds the first value. `source` says which wrote the row, so
-- the UI can say "set from the deployment's environment at first start" and an
-- audit reader can tell a seed from an edit. Existing rows were all written
-- from the UI, but until this migration the environment won over a stored row,
-- so a row for a kind the environment also supplies was stored and ignored.
-- Every EXISTING row is therefore marked 'legacy', and the api settles each one
-- once at startup (a valid environment value replaces it as a seed, which is
-- what was in use; otherwise the row is kept and becomes 'ui'). New rows
-- default to 'ui'; no 'legacy' row remains after that one pass.
ALTER TABLE install_integrations
    ADD COLUMN source text DEFAULT 'ui' NOT NULL,
    ADD CONSTRAINT install_integrations_source_check CHECK ((source = ANY (ARRAY['seed'::text, 'ui'::text, 'legacy'::text])));
UPDATE install_integrations SET source = 'legacy';

-- The instance audit gains two actions: seed (the environment's value stored on
-- a first start) and reset (a delete that stored the environment's value again).
ALTER TABLE instance_audit_events DROP CONSTRAINT instance_audit_events_action_check;
ALTER TABLE instance_audit_events ADD CONSTRAINT instance_audit_events_action_check
    CHECK ((action = ANY (ARRAY['create'::text, 'patch'::text, 'delete'::text, 'list'::text, 'seed'::text, 'reset'::text])));

-- +goose Down

-- The column goes with its 'legacy', 'seed' and 'ui' values.
DELETE FROM instance_audit_events WHERE action IN ('seed', 'reset');
ALTER TABLE instance_audit_events DROP CONSTRAINT instance_audit_events_action_check;
ALTER TABLE instance_audit_events ADD CONSTRAINT instance_audit_events_action_check
    CHECK ((action = ANY (ARRAY['create'::text, 'patch'::text, 'delete'::text, 'list'::text])));
ALTER TABLE install_integrations
    DROP CONSTRAINT install_integrations_source_check,
    DROP COLUMN source;
