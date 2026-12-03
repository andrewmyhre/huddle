-- +goose Up

-- Changing a session's model (IMM-2716) is audited as kind session_model,
-- action set, the subject `session <id>: <old provider>/<old model> to
-- <new provider>/<new model>`.
ALTER TABLE project_audit_events DROP CONSTRAINT project_audit_events_kind_check;
ALTER TABLE project_audit_events ADD CONSTRAINT project_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['secret'::text, 'egress'::text, 'image'::text, 'permission_mode'::text, 'instructions'::text, 'conversation_title'::text, 'participant'::text, 'mcp_server'::text, 'session_model'::text])));

-- +goose Down

DELETE FROM project_audit_events WHERE kind = 'session_model';
ALTER TABLE project_audit_events DROP CONSTRAINT project_audit_events_kind_check;
ALTER TABLE project_audit_events ADD CONSTRAINT project_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['secret'::text, 'egress'::text, 'image'::text, 'permission_mode'::text, 'instructions'::text, 'conversation_title'::text, 'participant'::text, 'mcp_server'::text])));
