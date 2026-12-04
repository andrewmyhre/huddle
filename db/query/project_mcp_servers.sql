-- name: ListProjectMCPServers :many
-- What the API shows: the server's own columns and two flags about its OAuth
-- row, never any ciphertext. By name.
SELECT sqlc.embed(s),
    (o.access_ciphertext IS NOT NULL)::boolean AS oauth_connected,
    (o.client_secret_ciphertext IS NOT NULL)::boolean AS client_secret_set
FROM project_mcp_servers s
LEFT JOIN project_mcp_oauth o ON o.server_id = s.id
WHERE s.project_id = sqlc.arg(project_id)
ORDER BY s.name;

-- name: GetProjectMCPServer :one
-- One server of the project; a server of another project is not found.
SELECT sqlc.embed(s),
    (o.access_ciphertext IS NOT NULL)::boolean AS oauth_connected,
    (o.client_secret_ciphertext IS NOT NULL)::boolean AS client_secret_set
FROM project_mcp_servers s
LEFT JOIN project_mcp_oauth o ON o.server_id = s.id
WHERE s.project_id = sqlc.arg(project_id) AND s.id = sqlc.arg(id);

-- name: LockProjectMCPServer :one
-- The server's row, locked for the rest of the transaction.
SELECT * FROM project_mcp_servers
WHERE project_id = sqlc.arg(project_id) AND id = sqlc.arg(id)
FOR UPDATE;

-- name: GetProjectMCPServerIDByName :one
SELECT id FROM project_mcp_servers
WHERE project_id = sqlc.arg(project_id) AND name = sqlc.arg(name);

-- name: InsertProjectMCPServer :one
INSERT INTO project_mcp_servers (id, project_id, name, url, transport, auth_kind, oauth_callback, header_name, header_secret_name, enabled, status, created_by, updated_by)
VALUES (sqlc.arg(id), sqlc.arg(project_id), sqlc.arg(name), sqlc.arg(url), sqlc.arg(transport), sqlc.arg(auth_kind), sqlc.arg(oauth_callback),
    sqlc.narg(header_name), sqlc.narg(header_secret_name), sqlc.arg(enabled), sqlc.arg(status), sqlc.arg(created_by), sqlc.arg(created_by))
RETURNING *;

-- name: UpdateProjectMCPServer :execrows
-- A server of another project is not touched. The name never changes: it is
-- the prefix of the server's tool names, and rules refer to it.
UPDATE project_mcp_servers
SET url = sqlc.arg(url), transport = sqlc.arg(transport), auth_kind = sqlc.arg(auth_kind), oauth_callback = sqlc.arg(oauth_callback),
    header_name = sqlc.narg(header_name), header_secret_name = sqlc.narg(header_secret_name),
    enabled = sqlc.arg(enabled), status = sqlc.arg(status), status_detail = sqlc.arg(status_detail),
    updated_by = sqlc.arg(updated_by), updated_at = now()
WHERE id = sqlc.arg(id) AND project_id = sqlc.arg(project_id);

-- name: DeleteProjectMCPServer :execrows
-- Its OAuth row goes with it (the foreign key cascades). A server of another
-- project is not touched.
DELETE FROM project_mcp_servers
WHERE id = sqlc.arg(id) AND project_id = sqlc.arg(project_id);

-- name: DeleteProjectMCPOAuth :execrows
-- Drops a server's connection: the tokens, the registered client and what
-- discovery found.
DELETE FROM project_mcp_oauth WHERE server_id = sqlc.arg(server_id);

-- name: GetProjectMCPOAuth :one
-- A server's OAuth row, ciphertexts included: only mcpauth's store reads it,
-- and it opens them with the server's id as additional data.
SELECT * FROM project_mcp_oauth WHERE server_id = sqlc.arg(server_id);

-- name: UpsertProjectMCPOAuth :exec
-- Writes the registration and the tokens. connected_by and connected_at are
-- not touched: MarkProjectMCPOAuthConnected sets them when a sign-in finishes,
-- so a refresh does not claim to be one.
INSERT INTO project_mcp_oauth (server_id, metadata, client_id, client_secret_ciphertext, registration_kind,
    access_ciphertext, refresh_ciphertext, expires_at, scopes)
VALUES (sqlc.arg(server_id), sqlc.arg(metadata), sqlc.narg(client_id), sqlc.narg(client_secret_ciphertext), sqlc.narg(registration_kind),
    sqlc.narg(access_ciphertext), sqlc.narg(refresh_ciphertext), sqlc.narg(expires_at), sqlc.arg(scopes))
ON CONFLICT (server_id) DO UPDATE SET
    metadata = EXCLUDED.metadata, client_id = EXCLUDED.client_id,
    client_secret_ciphertext = EXCLUDED.client_secret_ciphertext, registration_kind = EXCLUDED.registration_kind,
    access_ciphertext = EXCLUDED.access_ciphertext, refresh_ciphertext = EXCLUDED.refresh_ciphertext,
    expires_at = EXCLUDED.expires_at, scopes = EXCLUDED.scopes, updated_at = now();

-- name: MarkProjectMCPOAuthConnected :execrows
UPDATE project_mcp_oauth SET connected_by = sqlc.arg(connected_by), connected_at = now(), updated_at = now()
WHERE server_id = sqlc.arg(server_id);

-- name: ClearProjectMCPOAuthTokens :execrows
-- Disconnect: the tokens go, the registered client stays so Connect works
-- again without registering or typing a client again.
UPDATE project_mcp_oauth SET access_ciphertext = NULL, refresh_ciphertext = NULL, expires_at = NULL,
    connected_by = NULL, connected_at = NULL, updated_at = now()
WHERE server_id = sqlc.arg(server_id);

-- name: ForceProjectMCPServerStatus :execrows
-- A user-driven change of the status (connect, disconnect, a new client): it
-- is the user's intent, so it is not compare-and-set. The status detail is the
-- fixed text of an MCPDetailKind. A server of another project is not touched.
UPDATE project_mcp_servers SET status = sqlc.arg(status), status_detail = sqlc.arg(status_detail), updated_at = now()
WHERE id = sqlc.arg(id) AND project_id = sqlc.arg(project_id);

-- name: GetProjectMCPServerByName :one
-- The server a session's request names (IMM-2675); another project's is not found.
SELECT * FROM project_mcp_servers
WHERE project_id = sqlc.arg(project_id) AND name = sqlc.arg(name);

-- name: SetProjectMCPServerStatus :execrows
-- The proxy's outcome of a call (IMM-2675), compare-and-set: it applies only
-- to the very server (id) and the status and detail the call saw, so a
-- concurrent PATCH that reset the status, or a delete and re-register under
-- the same name, is never overwritten by a stale call. status_detail is the
-- fixed text of an MCPDetailKind. A write that changes nothing is skipped.
UPDATE project_mcp_servers
SET status = sqlc.arg(status), status_detail = sqlc.arg(status_detail), updated_at = now()
WHERE project_id = sqlc.arg(project_id) AND id = sqlc.arg(id)
  AND status = sqlc.arg(seen_status) AND status_detail = sqlc.arg(seen_detail)
  AND (status <> sqlc.arg(status) OR status_detail <> sqlc.arg(status_detail));

-- name: ListEffectiveProjectMCPServers :many
-- What a project sees (IMM-2741, tiers): its own servers, those of its
-- organization and those of the install, one per name. The nearest tier wins
-- a name, so a project's server shadows an organization's, which shadows the
-- install's. Personal servers are never inherited. override_enabled is the
-- project's override of an inherited server, NULL when it has none, and
-- effective_enabled is the server's flag and the override together. A
-- shadowed server is not listed, whatever its override. oauth_connected and
-- client_secret_set are the server's connection flags, for the registry read
-- (IMM-2742).
SELECT DISTINCT ON (s.name) sqlc.embed(s),
    (CASE WHEN s.project_id IS NOT NULL THEN 'project'
          WHEN s.organization_id IS NOT NULL THEN 'organization'
          ELSE 'install' END)::text AS tier,
    o.enabled AS override_enabled,
    (s.enabled AND COALESCE(o.enabled, true))::boolean AS effective_enabled,
    (c.access_ciphertext IS NOT NULL)::boolean AS oauth_connected,
    (c.client_secret_ciphertext IS NOT NULL)::boolean AS client_secret_set
FROM project_mcp_servers s
JOIN projects p ON p.id = sqlc.arg(project_id)
LEFT JOIN project_mcp_overrides o ON o.project_id = p.id AND o.server_id = s.id
LEFT JOIN project_mcp_oauth c ON c.server_id = s.id
WHERE s.project_id = p.id
   OR s.organization_id = p.organization_id
   OR (s.project_id IS NULL AND s.organization_id IS NULL AND s.owner_user_id IS NULL)
ORDER BY s.name,
    CASE WHEN s.project_id IS NOT NULL THEN 0 WHEN s.organization_id IS NOT NULL THEN 1 ELSE 2 END;

-- name: ListProjectMCPOverrides :many
SELECT * FROM project_mcp_overrides WHERE project_id = sqlc.arg(project_id) ORDER BY server_id;

-- name: UpsertProjectMCPOverride :exec
-- Sets whether the project uses an inherited server. The database refuses a
-- server the project does not inherit.
INSERT INTO project_mcp_overrides (project_id, server_id, enabled, created_by)
VALUES (sqlc.arg(project_id), sqlc.arg(server_id), sqlc.arg(enabled), sqlc.arg(created_by))
ON CONFLICT (project_id, server_id) DO UPDATE SET enabled = EXCLUDED.enabled, updated_at = now();

-- name: DeleteProjectMCPOverride :execrows
-- Back to inheriting the server as its tier set it.
DELETE FROM project_mcp_overrides WHERE project_id = sqlc.arg(project_id) AND server_id = sqlc.arg(server_id);

-- name: ListProjectMCPToolSelections :many
-- The project's restricted servers (IMM-2870): a server with no row offers
-- all its tools.
SELECT * FROM project_mcp_tool_selections WHERE project_id = sqlc.arg(project_id) ORDER BY server_id;

-- name: UpsertProjectMCPToolSelection :exec
INSERT INTO project_mcp_tool_selections (project_id, server_id, tools, created_by)
VALUES (sqlc.arg(project_id), sqlc.arg(server_id), sqlc.arg(tools)::text[], sqlc.arg(created_by))
ON CONFLICT (project_id, server_id) DO UPDATE SET tools = EXCLUDED.tools, updated_at = now();

-- name: DeleteProjectMCPToolSelection :execrows
-- Back to all of the server's tools.
DELETE FROM project_mcp_tool_selections WHERE project_id = sqlc.arg(project_id) AND server_id = sqlc.arg(server_id);

-- name: ListProjectBuiltinToolSelections :many
-- The project's restricted built-in servers (IMM-3001): a built-in with no
-- row offers all its tools.
SELECT * FROM project_builtin_tool_selections WHERE project_id = sqlc.arg(project_id) ORDER BY builtin_name;

-- name: UpsertProjectBuiltinToolSelection :exec
INSERT INTO project_builtin_tool_selections (project_id, builtin_name, tools, created_by)
VALUES (sqlc.arg(project_id), sqlc.arg(builtin_name), sqlc.arg(tools)::text[], sqlc.arg(created_by))
ON CONFLICT (project_id, builtin_name) DO UPDATE SET tools = EXCLUDED.tools, updated_at = now();

-- name: DeleteProjectBuiltinToolSelection :execrows
-- Back to all of the built-in server's tools.
DELETE FROM project_builtin_tool_selections WHERE project_id = sqlc.arg(project_id) AND builtin_name = sqlc.arg(builtin_name);
