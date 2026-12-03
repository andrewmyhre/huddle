-- +goose Up

-- IMM-2754 (epic IMM-2752): the Huddle Mail built-in MCP server.
--
-- project_huddle_mail is the per-project opt-in: a project with a row here
-- is offered the built-in "huddle_mail" server (tool send_email) at launch,
-- and one without it is refused every call, even from a session that was
-- launched while it was on. IMM-2755 writes the row from the project's MCP
-- tab; until then a row is written by hand or by the tests. Deleting the
-- project deletes its row.
CREATE TABLE project_huddle_mail (
    project_id uuid NOT NULL,
    enabled_by text NOT NULL,
    enabled_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT project_huddle_mail_pkey PRIMARY KEY (project_id),
    CONSTRAINT project_huddle_mail_project_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE,
    CONSTRAINT project_huddle_mail_enabled_by_check CHECK ((enabled_by <> ''::text))
);

-- huddle_mail_sends is the audit trail of the tool and the counter its rate
-- limits read: one row per attempt, written before the message is handed to
-- the backend and settled afterwards (status pending, then sent, failed, or unknown when the backend call was cut off by a cancelled or expired context and may have delivered).
-- A failed attempt counts against the limits, so an agent cannot retry a
-- refusing backend without bound. session_id has no foreign key on purpose:
-- the audit row outlives a deleted session, and a deleted project too:
-- project_id is then NULL (ON DELETE SET NULL) and project_name keeps what the
-- project was called. recipients are the addresses
-- the message went to (to and cc), as stored on the users table.
CREATE TABLE huddle_mail_sends (
    id uuid NOT NULL,
    project_id uuid,
    project_name text NOT NULL,
    organization_id uuid NOT NULL,
    session_id uuid NOT NULL,
    sent_by text NOT NULL,
    recipients text[] NOT NULL,
    subject text NOT NULL,
    status text DEFAULT 'pending'::text NOT NULL,
    message_id text DEFAULT ''::text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT huddle_mail_sends_pkey PRIMARY KEY (id),
    CONSTRAINT huddle_mail_sends_project_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE SET NULL,
    CONSTRAINT huddle_mail_sends_status_check CHECK ((status = ANY (ARRAY['pending'::text, 'sent'::text, 'failed'::text, 'unknown'::text])))
);

CREATE INDEX huddle_mail_sends_session_idx ON huddle_mail_sends (session_id, created_at);
CREATE INDEX huddle_mail_sends_organization_idx ON huddle_mail_sends (organization_id, created_at);

-- +goose Down

DROP TABLE huddle_mail_sends;
DROP TABLE project_huddle_mail;
