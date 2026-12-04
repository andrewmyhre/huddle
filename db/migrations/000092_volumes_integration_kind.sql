-- +goose Up

-- IMM-3029 (epic IMM-3023): the generic volumes integration kind. The kind
-- check on organization_integrations lists the compiled-in kinds, so a new
-- kind needs it widened. The volumes themselves are stored in the project's
-- integration config (project_integration_configs.config, migration 000091),
-- not in a table of their own: see integrations/volumes.
ALTER TABLE organization_integrations DROP CONSTRAINT organization_integrations_kind_check;
ALTER TABLE organization_integrations ADD CONSTRAINT organization_integrations_kind_check
    CHECK ((kind = ANY (ARRAY['github'::text, 'email'::text, 'slack'::text, 'google'::text, 'volumes'::text])));

-- +goose Down

DELETE FROM organization_integrations WHERE kind = 'volumes';
ALTER TABLE organization_integrations DROP CONSTRAINT organization_integrations_kind_check;
ALTER TABLE organization_integrations ADD CONSTRAINT organization_integrations_kind_check
    CHECK ((kind = ANY (ARRAY['github'::text, 'email'::text, 'slack'::text, 'google'::text])));
