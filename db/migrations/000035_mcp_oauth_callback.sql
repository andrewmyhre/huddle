-- +goose Up

-- IMM-2708 (epic IMM-2672): which redirect URI an oauth MCP server signs in
-- with. web (the default) is Huddle's own callback, /api/v1/mcp/oauth/callback.
-- loopback is the RFC 8252 native-app redirect http://127.0.0.1:33418/callback,
-- for a provider that refuses Huddle's web callback but accepts a loopback one:
-- the user signs in, their browser fails to load the loopback address, and they
-- paste that address back into Huddle. Changing it drops the server's OAuth
-- row (the registered client was made for the other redirect URI); the API does
-- that, not this table.
ALTER TABLE project_mcp_servers ADD COLUMN oauth_callback text DEFAULT 'web' NOT NULL;
ALTER TABLE project_mcp_servers ADD CONSTRAINT project_mcp_servers_oauth_callback_check CHECK ((oauth_callback = ANY (ARRAY['web'::text, 'loopback'::text])));

-- +goose Down

ALTER TABLE project_mcp_servers DROP CONSTRAINT project_mcp_servers_oauth_callback_check;
ALTER TABLE project_mcp_servers DROP COLUMN oauth_callback;
