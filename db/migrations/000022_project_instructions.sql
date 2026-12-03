-- +goose Up

-- IMM-2566: a project's agent instructions, the role an AGENTS.md or a
-- CLAUDE.md plays, kept server-side and edited in Project settings. Every
-- conversation launch (a create and a resume) hands the text to the harness,
-- which appends it to the system prompt; no file lands in /workspace, so no
-- files writer (a project token, the agent itself) can rewrite it. One row
-- per project: no row, and a row with an empty body, both mean none.
--
-- The 32768 byte cap is the API's (server/projectinstructions.go,
-- maxInstructionsBytes), repeated here so no other writer can exceed it.
CREATE TABLE project_instructions (
    project_id uuid NOT NULL,
    body text NOT NULL,
    updated_by text NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT project_instructions_pkey PRIMARY KEY (project_id),
    CONSTRAINT project_instructions_project_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE,
    CONSTRAINT project_instructions_body_check CHECK ((octet_length(body) <= 32768)),
    CONSTRAINT project_instructions_updated_by_check CHECK ((updated_by <> ''::text))
);

-- A change joins the project's audit: kind instructions, action set (new
-- text) or delete (cleared); the subject is fixed, since the text is not a
-- name. The text the change replaced is kept apart, so listing the audit
-- never carries up to 32 KB a row, and goes with its event.
ALTER TABLE project_audit_events DROP CONSTRAINT project_audit_events_kind_check;
ALTER TABLE project_audit_events ADD CONSTRAINT project_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['secret'::text, 'egress'::text, 'image'::text, 'permission_mode'::text, 'instructions'::text])));

CREATE TABLE project_instruction_revisions (
    audit_event_id uuid NOT NULL,
    previous_body text NOT NULL,
    CONSTRAINT project_instruction_revisions_pkey PRIMARY KEY (audit_event_id),
    CONSTRAINT project_instruction_revisions_event_fkey FOREIGN KEY (audit_event_id) REFERENCES project_audit_events(id) ON DELETE CASCADE,
    CONSTRAINT project_instruction_revisions_body_check CHECK ((octet_length(previous_body) <= 32768))
);

-- +goose Down

DROP TABLE project_instruction_revisions;
DELETE FROM project_audit_events WHERE kind = 'instructions';
ALTER TABLE project_audit_events DROP CONSTRAINT project_audit_events_kind_check;
ALTER TABLE project_audit_events ADD CONSTRAINT project_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['secret'::text, 'egress'::text, 'image'::text, 'permission_mode'::text])));
DROP TABLE project_instructions;
