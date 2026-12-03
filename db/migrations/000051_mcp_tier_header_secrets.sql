-- +goose Up

-- IMM-2744 (plan item 4d of docs/personal-organization.md, epic IMM-2724):
-- sealed header credentials for the organization and install tiers.
--
-- A project's header server names one of the project's secrets
-- (header_secret_name), which an organization or install server has no
-- project to look in. Their credential is a row here instead: one per
-- server, sealed with secretbox under HUDDLE_CREDENTIALS_KEY and bound to the
-- server's id, written through the tier's own routes and never returned by
-- one. Only the MCP proxy opens it, per call. It goes with the server (the
-- foreign key cascades), and the API drops it when the server leaves auth
-- kind header or moves to another url.
CREATE TABLE mcp_server_header_secrets (
    server_id uuid NOT NULL,
    value_ciphertext bytea NOT NULL,
    updated_by text NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT mcp_server_header_secrets_pkey PRIMARY KEY (server_id),
    CONSTRAINT mcp_server_header_secrets_server_fkey FOREIGN KEY (server_id) REFERENCES project_mcp_servers(id) ON DELETE CASCADE,
    CONSTRAINT mcp_server_header_secrets_updated_by_check CHECK ((updated_by <> ''::text))
);

-- A header server always names its header. Its secret is named only at the
-- project tier (a project secret); the other tiers keep theirs in the table
-- above and leave header_secret_name empty.
ALTER TABLE project_mcp_servers DROP CONSTRAINT project_mcp_servers_header_check;
ALTER TABLE project_mcp_servers ADD CONSTRAINT project_mcp_servers_header_check CHECK ((
    (auth_kind = 'header' AND header_name IS NOT NULL AND ((project_id IS NOT NULL) = (header_secret_name IS NOT NULL)))
    OR (auth_kind <> 'header' AND header_name IS NULL AND header_secret_name IS NULL)));

-- +goose Down

-- A header server of the organization or install tier cannot exist under the
-- old rule, so it goes (its credential and its overrides with it).
DELETE FROM project_mcp_servers WHERE auth_kind = 'header' AND project_id IS NULL;
ALTER TABLE project_mcp_servers DROP CONSTRAINT project_mcp_servers_header_check;
ALTER TABLE project_mcp_servers ADD CONSTRAINT project_mcp_servers_header_check CHECK ((
    (auth_kind = 'header' AND header_name IS NOT NULL AND header_secret_name IS NOT NULL)
    OR (auth_kind <> 'header' AND header_name IS NULL AND header_secret_name IS NULL)));
DROP TABLE mcp_server_header_secrets;
