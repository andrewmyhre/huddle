-- +goose Up

-- Every list of the Admin's directory (IMM-2931) is audited in the instance's
-- audit: kind directory, action list, the list's name as subject and the
-- filters and the number of rows returned as detail (never a row's content).
ALTER TABLE instance_audit_events DROP CONSTRAINT instance_audit_events_kind_check;
ALTER TABLE instance_audit_events ADD CONSTRAINT instance_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['image'::text, 'mcp_server'::text, 'skill'::text, 'permission_rule'::text, 'egress_grant'::text, 'profile'::text, 'permission_mode'::text, 'directory'::text])));
ALTER TABLE instance_audit_events DROP CONSTRAINT instance_audit_events_action_check;
ALTER TABLE instance_audit_events ADD CONSTRAINT instance_audit_events_action_check
    CHECK ((action = ANY (ARRAY['create'::text, 'patch'::text, 'delete'::text, 'list'::text])));

-- +goose Down

DELETE FROM instance_audit_events WHERE kind = 'directory';
ALTER TABLE instance_audit_events DROP CONSTRAINT instance_audit_events_action_check;
ALTER TABLE instance_audit_events ADD CONSTRAINT instance_audit_events_action_check
    CHECK ((action = ANY (ARRAY['create'::text, 'patch'::text, 'delete'::text])));
ALTER TABLE instance_audit_events DROP CONSTRAINT instance_audit_events_kind_check;
ALTER TABLE instance_audit_events ADD CONSTRAINT instance_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['image'::text, 'mcp_server'::text, 'skill'::text, 'permission_rule'::text, 'egress_grant'::text, 'profile'::text, 'permission_mode'::text])));
