-- +goose Up

-- IMM-2461 (ADR 0002, D4 and D7): a project's secrets and the audit of
-- every change to them.
--
-- A secret's value is sealed with secretbox under HUDDLE_CREDENTIALS_KEY,
-- bound as additional data to the row's id, project and name (secretAAD,
-- versioned), so a ciphertext copied onto another row, or a row moved to
-- another project or renamed, does not open. No route reads value_ciphertext back:
-- it is opened only when a conversation's harness is launched, into that
-- launch's environment. The name rule is the API's (server/projectsecrets.go)
-- and an environment variable's: upper case, digits and underscores.
CREATE TABLE project_secrets (
    id uuid NOT NULL,
    project_id uuid NOT NULL,
    name text NOT NULL,
    value_ciphertext bytea NOT NULL,
    created_by text NOT NULL,
    updated_by text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT project_secrets_pkey PRIMARY KEY (id),
    CONSTRAINT project_secrets_project_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE,
    CONSTRAINT project_secrets_name_check CHECK ((name ~ '^[A-Z_][A-Z0-9_]{0,63}$')),
    CONSTRAINT project_secrets_created_by_check CHECK ((created_by <> ''::text)),
    CONSTRAINT project_secrets_updated_by_check CHECK ((updated_by <> ''::text)),
    CONSTRAINT project_secrets_unique UNIQUE (project_id, name)
);

-- One row per change to a project's secrets (kind secret) and, later, its
-- egress (kind egress, IMM-2462). subject is the secret's name or the
-- egress target, never a value. Rows go with the project and are kept
-- otherwise.
CREATE TABLE project_audit_events (
    id uuid NOT NULL,
    project_id uuid NOT NULL,
    actor text NOT NULL,
    kind text NOT NULL,
    action text NOT NULL,
    subject text NOT NULL,
    at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT project_audit_events_pkey PRIMARY KEY (id),
    CONSTRAINT project_audit_events_project_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE,
    CONSTRAINT project_audit_events_actor_check CHECK ((actor <> ''::text)),
    CONSTRAINT project_audit_events_kind_check CHECK ((kind = ANY (ARRAY['secret'::text, 'egress'::text]))),
    CONSTRAINT project_audit_events_action_check CHECK ((action = ANY (ARRAY['set'::text, 'replace'::text, 'delete'::text, 'enable'::text, 'disable'::text]))),
    CONSTRAINT project_audit_events_subject_check CHECK (((char_length(subject) >= 1) AND (char_length(subject) <= 200)))
);

CREATE INDEX project_audit_events_project_at_idx ON project_audit_events (project_id, at DESC, id DESC);

-- +goose Down

DROP TABLE project_audit_events;
DROP TABLE project_secrets;
