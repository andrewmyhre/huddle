-- +goose Up

-- IMM-2610: renaming a conversation joins the project's audit: kind
-- conversation_title, action set, the subject naming the conversation and
-- its new title, such as 'conversation <id>: renamed to Fix the build'.
ALTER TABLE project_audit_events DROP CONSTRAINT project_audit_events_kind_check;
ALTER TABLE project_audit_events ADD CONSTRAINT project_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['secret'::text, 'egress'::text, 'image'::text, 'permission_mode'::text, 'instructions'::text, 'conversation_title'::text])));

-- +goose Down

DELETE FROM project_audit_events WHERE kind = 'conversation_title';
ALTER TABLE project_audit_events DROP CONSTRAINT project_audit_events_kind_check;
ALTER TABLE project_audit_events ADD CONSTRAINT project_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['secret'::text, 'egress'::text, 'image'::text, 'permission_mode'::text, 'instructions'::text])));
