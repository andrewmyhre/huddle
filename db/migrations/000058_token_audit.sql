-- +goose Up

-- Creating, revoking and rotating an API token is audited (IMM-2839, decision
-- 6 of epic IMM-2836), for every kind of token: project tokens in
-- project_audit_events and organization tokens in organization_audit_events,
-- as kind token with the action create, revoke or rotate. The subject is the
-- token's name and role, never the permission set it holds and never a
-- secret. A project an organization token creates is audited too, as kind
-- project, action create (organization_audit_events only).
ALTER TABLE project_audit_events DROP CONSTRAINT project_audit_events_kind_check;
ALTER TABLE project_audit_events ADD CONSTRAINT project_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['secret'::text, 'egress'::text, 'image'::text, 'permission_mode'::text, 'instructions'::text, 'conversation_title'::text, 'participant'::text, 'mcp_server'::text, 'session_model'::text, 'session_image'::text, 'token'::text])));
ALTER TABLE project_audit_events DROP CONSTRAINT project_audit_events_action_check;
ALTER TABLE project_audit_events ADD CONSTRAINT project_audit_events_action_check
    CHECK ((action = ANY (ARRAY['set'::text, 'replace'::text, 'delete'::text, 'enable'::text, 'disable'::text, 'default'::text, 'invite'::text, 'join'::text, 'dismiss'::text, 'leave'::text, 'remove'::text, 'create'::text, 'revoke'::text, 'rotate'::text])));

ALTER TABLE organization_audit_events DROP CONSTRAINT organization_audit_events_kind_check;
ALTER TABLE organization_audit_events ADD CONSTRAINT organization_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['instructions'::text, 'email'::text, 'mcp_server'::text, 'token'::text, 'project'::text])));
ALTER TABLE organization_audit_events DROP CONSTRAINT organization_audit_events_action_check;
ALTER TABLE organization_audit_events ADD CONSTRAINT organization_audit_events_action_check
    CHECK ((action = ANY (ARRAY['set'::text, 'delete'::text, 'create'::text, 'revoke'::text, 'rotate'::text])));

-- +goose Down

DELETE FROM project_audit_events WHERE kind = 'token';
DELETE FROM organization_audit_events WHERE kind IN ('token', 'project');
ALTER TABLE organization_audit_events DROP CONSTRAINT organization_audit_events_action_check;
ALTER TABLE organization_audit_events ADD CONSTRAINT organization_audit_events_action_check
    CHECK ((action = ANY (ARRAY['set'::text, 'delete'::text])));
ALTER TABLE organization_audit_events DROP CONSTRAINT organization_audit_events_kind_check;
ALTER TABLE organization_audit_events ADD CONSTRAINT organization_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['instructions'::text, 'email'::text, 'mcp_server'::text])));
ALTER TABLE project_audit_events DROP CONSTRAINT project_audit_events_action_check;
ALTER TABLE project_audit_events ADD CONSTRAINT project_audit_events_action_check
    CHECK ((action = ANY (ARRAY['set'::text, 'replace'::text, 'delete'::text, 'enable'::text, 'disable'::text, 'default'::text, 'invite'::text, 'join'::text, 'dismiss'::text, 'leave'::text, 'remove'::text])));
ALTER TABLE project_audit_events DROP CONSTRAINT project_audit_events_kind_check;
ALTER TABLE project_audit_events ADD CONSTRAINT project_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['secret'::text, 'egress'::text, 'image'::text, 'permission_mode'::text, 'instructions'::text, 'conversation_title'::text, 'participant'::text, 'mcp_server'::text, 'session_model'::text, 'session_image'::text])));
