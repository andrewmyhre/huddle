-- +goose Up

-- IMM-3002 (epic IMM-2989, ADR 0004 section 5.2): one person's own connection
-- to an organization's integration (their Google account, their Slack user).
-- The tokens are sealed as one secretbox bound to the row id and the column
-- tokens (server/userintegrations.go); nothing reads them back to a client.
-- A connection goes with its integration, so removing the organization's
-- integration drops every person's token for it.
CREATE TABLE user_integration_connections (
    id uuid NOT NULL,
    user_id text NOT NULL,
    integration_id uuid NOT NULL,
    external_id text NOT NULL,
    external_label text NOT NULL,
    scopes text[] DEFAULT '{}'::text[] NOT NULL,
    tokens_ciphertext bytea NOT NULL,
    status text DEFAULT 'connected'::text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT user_integration_connections_pkey PRIMARY KEY (id),
    CONSTRAINT user_integration_connections_integration_fkey FOREIGN KEY (integration_id) REFERENCES organization_integrations(id) ON DELETE CASCADE,
    CONSTRAINT user_integration_connections_user_id_check CHECK ((user_id <> ''::text)),
    CONSTRAINT user_integration_connections_external_id_check CHECK ((external_id <> ''::text)),
    CONSTRAINT user_integration_connections_status_check CHECK ((status = ANY (ARRAY['connected'::text, 'needs_reauth'::text]))),
    CONSTRAINT user_integration_connections_user_integration_key UNIQUE (user_id, integration_id)
);
CREATE INDEX user_integration_connections_integration_idx ON user_integration_connections (integration_id);

-- +goose Down

DROP TABLE user_integration_connections;
