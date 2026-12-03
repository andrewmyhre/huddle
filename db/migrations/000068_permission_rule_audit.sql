-- +goose Up

-- Adding and removing an always-allow rule at the organization or install
-- tier, and a project switching an inherited one off or on, is audited
-- (IMM-2906, epic IMM-2903) as kind permission_rule with the rule in its SDK
-- text form (Bash(npm test:*), or the bare tool name) as subject, cut to the
-- 200 characters the tables hold: an organization's in
-- organization_audit_events (create, delete), the install tier's in
-- instance_audit_events (create, delete) and a project's switch in
-- project_audit_events (disable, enable), the actions each table already
-- allows.
ALTER TABLE project_audit_events DROP CONSTRAINT project_audit_events_kind_check;
ALTER TABLE project_audit_events ADD CONSTRAINT project_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['secret'::text, 'egress'::text, 'image'::text, 'permission_mode'::text, 'instructions'::text, 'conversation_title'::text, 'participant'::text, 'mcp_server'::text, 'session_model'::text, 'session_image'::text, 'token'::text, 'skill'::text, 'permission_rule'::text])));
ALTER TABLE organization_audit_events DROP CONSTRAINT organization_audit_events_kind_check;
ALTER TABLE organization_audit_events ADD CONSTRAINT organization_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['instructions'::text, 'email'::text, 'mcp_server'::text, 'token'::text, 'project'::text, 'skill'::text, 'permission_rule'::text])));
ALTER TABLE instance_audit_events DROP CONSTRAINT instance_audit_events_kind_check;
ALTER TABLE instance_audit_events ADD CONSTRAINT instance_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['image'::text, 'mcp_server'::text, 'skill'::text, 'permission_rule'::text])));

-- +goose Down

DELETE FROM project_audit_events WHERE kind = 'permission_rule';
DELETE FROM organization_audit_events WHERE kind = 'permission_rule';
DELETE FROM instance_audit_events WHERE kind = 'permission_rule';
ALTER TABLE instance_audit_events DROP CONSTRAINT instance_audit_events_kind_check;
ALTER TABLE instance_audit_events ADD CONSTRAINT instance_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['image'::text, 'mcp_server'::text, 'skill'::text])));
ALTER TABLE organization_audit_events DROP CONSTRAINT organization_audit_events_kind_check;
ALTER TABLE organization_audit_events ADD CONSTRAINT organization_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['instructions'::text, 'email'::text, 'mcp_server'::text, 'token'::text, 'project'::text, 'skill'::text])));
ALTER TABLE project_audit_events DROP CONSTRAINT project_audit_events_kind_check;
ALTER TABLE project_audit_events ADD CONSTRAINT project_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['secret'::text, 'egress'::text, 'image'::text, 'permission_mode'::text, 'instructions'::text, 'conversation_title'::text, 'participant'::text, 'mcp_server'::text, 'session_model'::text, 'session_image'::text, 'token'::text, 'skill'::text])));
