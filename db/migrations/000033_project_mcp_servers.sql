-- +goose Up

-- IMM-2673 (epic IMM-2672): the remote MCP servers a project's sessions may
-- use, and the OAuth connection of each.
--
-- name is the mcp__<name>__ prefix of the server's tools, so it is short,
-- lower case and cannot be 'huddle', which is the in-process dispatch
-- server. url is checked by the API (server/projectmcpservers.go) against
-- private, loopback, link-local and cluster addresses; the table only
-- bounds its size. header_secret_name names one of the project's secrets
-- (project_secrets.name) that holds a header's value: a soft reference, not
-- a foreign key, because deleting a secret must not delete the server, which
-- then reports an error status instead.
--
-- status is needs_auth (an oauth server that is not connected, or whose
-- refresh failed), connected, or error. A header or none server needs no
-- connecting step, so it starts connected. status_detail is a short reason,
-- never a token.
CREATE TABLE project_mcp_servers (
    id uuid NOT NULL,
    project_id uuid NOT NULL,
    name text NOT NULL,
    url text NOT NULL,
    transport text DEFAULT 'http' NOT NULL,
    auth_kind text DEFAULT 'oauth' NOT NULL,
    header_name text,
    header_secret_name text,
    enabled boolean DEFAULT true NOT NULL,
    status text DEFAULT 'needs_auth' NOT NULL,
    status_detail text DEFAULT '' NOT NULL,
    created_by text NOT NULL,
    updated_by text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT project_mcp_servers_pkey PRIMARY KEY (id),
    CONSTRAINT project_mcp_servers_project_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE,
    CONSTRAINT project_mcp_servers_name_check CHECK (((name ~ '^[a-z]([a-z0-9]|_[a-z0-9])*$') AND (char_length(name) <= 20) AND (name <> 'huddle'))),
    CONSTRAINT project_mcp_servers_url_check CHECK (((char_length(url) >= 1) AND (char_length(url) <= 2048))),
    CONSTRAINT project_mcp_servers_transport_check CHECK ((transport = ANY (ARRAY['http'::text, 'sse'::text]))),
    CONSTRAINT project_mcp_servers_auth_kind_check CHECK ((auth_kind = ANY (ARRAY['oauth'::text, 'header'::text, 'none'::text]))),
    CONSTRAINT project_mcp_servers_header_check CHECK ((
        (auth_kind = 'header' AND header_name IS NOT NULL AND header_secret_name IS NOT NULL)
        OR (auth_kind <> 'header' AND header_name IS NULL AND header_secret_name IS NULL))),
    CONSTRAINT project_mcp_servers_status_check CHECK ((status = ANY (ARRAY['needs_auth'::text, 'connected'::text, 'error'::text]))),
    CONSTRAINT project_mcp_servers_status_detail_check CHECK ((char_length(status_detail) <= 500)),
    CONSTRAINT project_mcp_servers_created_by_check CHECK ((created_by <> ''::text)),
    CONSTRAINT project_mcp_servers_updated_by_check CHECK ((updated_by <> ''::text)),
    CONSTRAINT project_mcp_servers_unique UNIQUE (project_id, name)
);

-- One row per oauth server: what discovery found, the client registered
-- with it, and the tokens. Every secret is sealed with secretbox under
-- HUDDLE_CREDENTIALS_KEY, bound to the server's id; no route reads one
-- back. The row exists before any connection (IMM-2674 fills it), so every
-- column but the key and the metadata may be empty.
CREATE TABLE project_mcp_oauth (
    server_id uuid NOT NULL,
    metadata jsonb DEFAULT '{}'::jsonb NOT NULL,
    client_id text,
    client_secret_ciphertext bytea,
    registration_kind text,
    access_ciphertext bytea,
    refresh_ciphertext bytea,
    expires_at timestamp with time zone,
    scopes text[] DEFAULT '{}'::text[] NOT NULL,
    connected_by text,
    connected_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT project_mcp_oauth_pkey PRIMARY KEY (server_id),
    CONSTRAINT project_mcp_oauth_server_fkey FOREIGN KEY (server_id) REFERENCES project_mcp_servers(id) ON DELETE CASCADE,
    CONSTRAINT project_mcp_oauth_registration_kind_check CHECK (((registration_kind IS NULL) OR (registration_kind = ANY (ARRAY['dynamic'::text, 'manual'::text]))))
);

-- Changes to a server are audited as kind mcp_server: set (registered),
-- replace (edited or enabled) and delete, the subject being the server's
-- name. Never a url's userinfo, a header's value or a token.
ALTER TABLE project_audit_events DROP CONSTRAINT project_audit_events_kind_check;
ALTER TABLE project_audit_events ADD CONSTRAINT project_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['secret'::text, 'egress'::text, 'image'::text, 'permission_mode'::text, 'instructions'::text, 'conversation_title'::text, 'participant'::text, 'mcp_server'::text])));

-- +goose Down

DELETE FROM project_audit_events WHERE kind = 'mcp_server';
ALTER TABLE project_audit_events DROP CONSTRAINT project_audit_events_kind_check;
ALTER TABLE project_audit_events ADD CONSTRAINT project_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['secret'::text, 'egress'::text, 'image'::text, 'permission_mode'::text, 'instructions'::text, 'conversation_title'::text, 'participant'::text])));
DROP TABLE project_mcp_oauth;
DROP TABLE project_mcp_servers;
