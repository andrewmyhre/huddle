-- +goose Up

-- Creating, replacing and deleting a named sub-agent profile, and a project
-- switching an inherited one off or on, is audited (IMM-2891, epic IMM-2889) as
-- kind profile with the profile's name as subject and never its prompt: a
-- project's in project_audit_events (create, replace, delete; disable, enable
-- for a switch), an organization's in organization_audit_events (create, set,
-- delete) and the install tier's in instance_audit_events (create, patch,
-- delete), the actions each table already allows.
ALTER TABLE project_audit_events DROP CONSTRAINT project_audit_events_kind_check;
ALTER TABLE project_audit_events ADD CONSTRAINT project_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['secret'::text, 'egress'::text, 'image'::text, 'permission_mode'::text, 'instructions'::text, 'conversation_title'::text, 'participant'::text, 'mcp_server'::text, 'session_model'::text, 'session_image'::text, 'token'::text, 'skill'::text, 'permission_rule'::text, 'profile'::text])));
ALTER TABLE organization_audit_events DROP CONSTRAINT organization_audit_events_kind_check;
ALTER TABLE organization_audit_events ADD CONSTRAINT organization_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['instructions'::text, 'email'::text, 'mcp_server'::text, 'token'::text, 'project'::text, 'skill'::text, 'permission_rule'::text, 'profile'::text])));
ALTER TABLE instance_audit_events DROP CONSTRAINT instance_audit_events_kind_check;
ALTER TABLE instance_audit_events ADD CONSTRAINT instance_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['image'::text, 'mcp_server'::text, 'skill'::text, 'permission_rule'::text, 'egress_grant'::text, 'profile'::text])));

-- +goose Down

DELETE FROM project_audit_events WHERE kind = 'profile';
DELETE FROM organization_audit_events WHERE kind = 'profile';
DELETE FROM instance_audit_events WHERE kind = 'profile';
ALTER TABLE instance_audit_events DROP CONSTRAINT instance_audit_events_kind_check;
ALTER TABLE instance_audit_events ADD CONSTRAINT instance_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['image'::text, 'mcp_server'::text, 'skill'::text, 'permission_rule'::text, 'egress_grant'::text])));
ALTER TABLE organization_audit_events DROP CONSTRAINT organization_audit_events_kind_check;
ALTER TABLE organization_audit_events ADD CONSTRAINT organization_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['instructions'::text, 'email'::text, 'mcp_server'::text, 'token'::text, 'project'::text, 'skill'::text, 'permission_rule'::text])));
ALTER TABLE project_audit_events DROP CONSTRAINT project_audit_events_kind_check;
ALTER TABLE project_audit_events ADD CONSTRAINT project_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['secret'::text, 'egress'::text, 'image'::text, 'permission_mode'::text, 'instructions'::text, 'conversation_title'::text, 'participant'::text, 'mcp_server'::text, 'session_model'::text, 'session_image'::text, 'token'::text, 'skill'::text, 'permission_rule'::text])));
