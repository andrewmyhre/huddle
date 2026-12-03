-- +goose Up

-- IMM-2581: a conversation's permission mode, and a project's default for
-- new conversations. The mode is ask (every gated call waits for a person,
-- the behaviour before this migration) or auto (Huddle allows every call the
-- harness holds, recording each one as answered by AUTO). A row exists only
-- once a mode was set; no row means ask.
--
-- previous_mode is the mode before the last change. The write sets it from
-- the row it replaces in the same statement that audits the change, so the
-- audit's from and to cannot be raced by a second change (see
-- SetConversationPermissionMode). A conversation row is copied from the
-- project's default when the conversation is created (set_by is then
-- 'project default'), so a later change of the default does not move
-- conversations that already exist.
CREATE TABLE conversation_permission_modes (
    conversation_id uuid NOT NULL,
    mode text NOT NULL,
    previous_mode text NOT NULL DEFAULT 'ask'::text,
    set_by text NOT NULL,
    set_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT conversation_permission_modes_pkey PRIMARY KEY (conversation_id),
    CONSTRAINT conversation_permission_modes_conversation_fkey FOREIGN KEY (conversation_id) REFERENCES conversations(id) ON DELETE CASCADE,
    CONSTRAINT conversation_permission_modes_mode_check CHECK ((mode = ANY (ARRAY['ask'::text, 'auto'::text]))),
    CONSTRAINT conversation_permission_modes_previous_check CHECK ((previous_mode = ANY (ARRAY['ask'::text, 'auto'::text]))),
    CONSTRAINT conversation_permission_modes_set_by_check CHECK ((set_by <> ''::text))
);

CREATE TABLE project_permission_modes (
    project_id uuid NOT NULL,
    mode text NOT NULL,
    previous_mode text NOT NULL DEFAULT 'ask'::text,
    set_by text NOT NULL,
    set_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT project_permission_modes_pkey PRIMARY KEY (project_id),
    CONSTRAINT project_permission_modes_project_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE,
    CONSTRAINT project_permission_modes_mode_check CHECK ((mode = ANY (ARRAY['ask'::text, 'auto'::text]))),
    CONSTRAINT project_permission_modes_previous_check CHECK ((previous_mode = ANY (ARRAY['ask'::text, 'auto'::text]))),
    CONSTRAINT project_permission_modes_set_by_check CHECK ((set_by <> ''::text))
);

-- Mode changes join the project's audit: kind permission_mode, action set,
-- the subject naming the target and the change, such as
-- 'conversation <id>: ask -> auto' or 'project default: auto -> ask'.
ALTER TABLE project_audit_events DROP CONSTRAINT project_audit_events_kind_check;
ALTER TABLE project_audit_events ADD CONSTRAINT project_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['secret'::text, 'egress'::text, 'image'::text, 'permission_mode'::text])));

-- +goose Down

DELETE FROM project_audit_events WHERE kind = 'permission_mode';
ALTER TABLE project_audit_events DROP CONSTRAINT project_audit_events_kind_check;
ALTER TABLE project_audit_events ADD CONSTRAINT project_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['secret'::text, 'egress'::text, 'image'::text])));
DROP TABLE project_permission_modes;
DROP TABLE conversation_permission_modes;
