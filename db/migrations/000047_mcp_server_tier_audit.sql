-- +goose Up

-- IMM-2742 (plan item 4b of docs/personal-organization.md, epic IMM-2724):
-- the registry of an organization's MCP servers is audited in
-- organization_audit_events, and the install tier's in instance_audit_events,
-- both as kind mcp_server (set, replace, delete; the server's name as
-- subject), as a project's is in project_audit_events (IMM-2673). Never a
-- credential.
ALTER TABLE organization_audit_events DROP CONSTRAINT organization_audit_events_kind_check;
ALTER TABLE organization_audit_events ADD CONSTRAINT organization_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['instructions'::text, 'email'::text, 'mcp_server'::text])));
ALTER TABLE instance_audit_events DROP CONSTRAINT instance_audit_events_kind_check;
ALTER TABLE instance_audit_events ADD CONSTRAINT instance_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['image'::text, 'mcp_server'::text])));

-- +goose Down

DELETE FROM organization_audit_events WHERE kind = 'mcp_server';
DELETE FROM instance_audit_events WHERE kind = 'mcp_server';
ALTER TABLE instance_audit_events DROP CONSTRAINT instance_audit_events_kind_check;
ALTER TABLE instance_audit_events ADD CONSTRAINT instance_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['image'::text])));
ALTER TABLE organization_audit_events DROP CONSTRAINT organization_audit_events_kind_check;
ALTER TABLE organization_audit_events ADD CONSTRAINT organization_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['instructions'::text, 'email'::text])));
