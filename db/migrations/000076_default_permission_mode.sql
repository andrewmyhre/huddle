-- +goose Up

-- IMM-2928: the default permission mode for new sessions at three tiers.
-- A session created without a mode starts in the nearest tier that has one:
-- the project (project_permission_modes, IMM-2581, unchanged: a row is an
-- explicit choice, NO row now means inherit rather than ask), then the
-- organization, then the install, then ask.
--
-- The organization and install tiers are a nullable column on the settings
-- row each already has (organization_settings, install_settings), the shape
-- the project limit took in migration 000059: NULL means inherit, so there is
-- no new table and no second source of truth. A side table would only repeat
-- the singleton / per-organization keying those rows already give. The
-- project tier keeps its table because it carries the audit's previous_mode
-- and set_by, and moving it would rewrite every reader for nothing.
ALTER TABLE organization_settings ADD COLUMN default_permission_mode text;
ALTER TABLE organization_settings ADD CONSTRAINT organization_settings_default_permission_mode_check
    CHECK (default_permission_mode IS NULL OR default_permission_mode = ANY (ARRAY['ask'::text, 'accept_edits'::text, 'auto'::text]));
ALTER TABLE install_settings ADD COLUMN default_permission_mode text;
ALTER TABLE install_settings ADD CONSTRAINT install_settings_default_permission_mode_check
    CHECK (default_permission_mode IS NULL OR default_permission_mode = ANY (ARRAY['ask'::text, 'accept_edits'::text, 'auto'::text]));

-- A change at the organization or install tier is audited as kind
-- permission_mode, in the organization's audit and in the instance's. The
-- project tier already has the kind.
ALTER TABLE organization_audit_events DROP CONSTRAINT organization_audit_events_kind_check;
ALTER TABLE organization_audit_events ADD CONSTRAINT organization_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['instructions'::text, 'email'::text, 'mcp_server'::text, 'token'::text, 'project'::text, 'skill'::text, 'permission_rule'::text, 'profile'::text, 'permission_mode'::text])));
ALTER TABLE instance_audit_events DROP CONSTRAINT instance_audit_events_kind_check;
ALTER TABLE instance_audit_events ADD CONSTRAINT instance_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['image'::text, 'mcp_server'::text, 'skill'::text, 'permission_rule'::text, 'egress_grant'::text, 'profile'::text, 'permission_mode'::text])));

-- +goose Down

DELETE FROM organization_audit_events WHERE kind = 'permission_mode';
DELETE FROM instance_audit_events WHERE kind = 'permission_mode';
ALTER TABLE instance_audit_events DROP CONSTRAINT instance_audit_events_kind_check;
ALTER TABLE instance_audit_events ADD CONSTRAINT instance_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['image'::text, 'mcp_server'::text, 'skill'::text, 'permission_rule'::text, 'egress_grant'::text, 'profile'::text])));
ALTER TABLE organization_audit_events DROP CONSTRAINT organization_audit_events_kind_check;
ALTER TABLE organization_audit_events ADD CONSTRAINT organization_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['instructions'::text, 'email'::text, 'mcp_server'::text, 'token'::text, 'project'::text, 'skill'::text, 'permission_rule'::text, 'profile'::text])));
ALTER TABLE install_settings DROP CONSTRAINT install_settings_default_permission_mode_check;
ALTER TABLE install_settings DROP COLUMN default_permission_mode;
ALTER TABLE organization_settings DROP CONSTRAINT organization_settings_default_permission_mode_check;
ALTER TABLE organization_settings DROP COLUMN default_permission_mode;
