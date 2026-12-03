-- Personal-tier MCP servers (IMM-2746, plan item 4f of
-- docs/personal-organization.md): a server a user added in their own account
-- settings, owner_user_id set, project_id and organization_id null. Every
-- query is keyed by the owner, so another user's server is simply not found
-- (and an Admin has no way in: nothing here names anyone but the owner).
-- No query changes project_id, organization_id or owner_user_id: the
-- project_mcp_overrides trigger does not re-check inheritance when a server's
-- tier columns change (IMM-2741), so a server never moves between tiers.

-- name: ListPersonalMCPServers :many
SELECT sqlc.embed(s),
    (o.access_ciphertext IS NOT NULL)::boolean AS oauth_connected,
    (o.client_secret_ciphertext IS NOT NULL)::boolean AS client_secret_set
FROM project_mcp_servers s
LEFT JOIN project_mcp_oauth o ON o.server_id = s.id
WHERE s.owner_user_id = sqlc.arg(owner_user_id)
ORDER BY s.name;

-- name: GetPersonalMCPServer :one
-- One server of the owner; another user's is not found.
SELECT sqlc.embed(s),
    (o.access_ciphertext IS NOT NULL)::boolean AS oauth_connected,
    (o.client_secret_ciphertext IS NOT NULL)::boolean AS client_secret_set
FROM project_mcp_servers s
LEFT JOIN project_mcp_oauth o ON o.server_id = s.id
WHERE s.owner_user_id = sqlc.arg(owner_user_id) AND s.id = sqlc.arg(id);

-- name: LockPersonalMCPServer :one
SELECT * FROM project_mcp_servers
WHERE owner_user_id = sqlc.arg(owner_user_id) AND id = sqlc.arg(id)
FOR UPDATE;

-- name: LockMCPOwner :one
-- The owner's user row, locked for the transaction: it serialises the
-- owner's creates, so the per-user limit cannot be passed by two at once.
SELECT subject FROM users WHERE subject = sqlc.arg(subject) FOR UPDATE;

-- name: CountPersonalMCPServers :one
SELECT count(*) FROM project_mcp_servers WHERE owner_user_id = sqlc.arg(owner_user_id);

-- name: GetPersonalMCPServerIDByName :one
SELECT id FROM project_mcp_servers
WHERE owner_user_id = sqlc.arg(owner_user_id) AND name = sqlc.arg(name);

-- name: InsertPersonalMCPServer :one
INSERT INTO project_mcp_servers (id, owner_user_id, name, url, transport, auth_kind, oauth_callback, enabled, status, created_by, updated_by)
VALUES (sqlc.arg(id), sqlc.arg(owner_user_id), sqlc.arg(name), sqlc.arg(url), sqlc.arg(transport), sqlc.arg(auth_kind), sqlc.arg(oauth_callback),
    sqlc.arg(enabled), sqlc.arg(status), sqlc.arg(owner_user_id), sqlc.arg(owner_user_id))
RETURNING *;

-- name: UpdatePersonalMCPServer :execrows
-- The name and the tier columns never change. A personal server has no header
-- credential (there are no personal secrets), so the header columns are not here.
UPDATE project_mcp_servers
SET url = sqlc.arg(url), transport = sqlc.arg(transport), auth_kind = sqlc.arg(auth_kind), oauth_callback = sqlc.arg(oauth_callback),
    enabled = sqlc.arg(enabled), status = sqlc.arg(status), status_detail = sqlc.arg(status_detail),
    updated_by = sqlc.arg(owner_user_id), updated_at = now()
WHERE id = sqlc.arg(id) AND owner_user_id = sqlc.arg(owner_user_id);

-- name: DeletePersonalMCPServer :execrows
-- Its OAuth row goes with it (the foreign key cascades).
DELETE FROM project_mcp_servers
WHERE id = sqlc.arg(id) AND owner_user_id = sqlc.arg(owner_user_id);

-- name: ListEnabledPersonalMCPServers :many
-- The owner's enabled servers, for a launch (IMM-2747). The owner is the
-- session's starter, never the caller, and a row is the owner's alone.
SELECT s.* FROM project_mcp_servers s
WHERE s.owner_user_id = sqlc.arg(owner_user_id) AND s.enabled
ORDER BY s.name;
