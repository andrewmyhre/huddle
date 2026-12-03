-- IMM-2744 (plan item 4d, epic IMM-2724): the sealed header credential of an
-- organization or install MCP server. The ciphertext is read only by the MCP
-- proxy; no route returns it.

-- name: UpsertMCPServerHeaderSecret :exec
INSERT INTO mcp_server_header_secrets (server_id, value_ciphertext, updated_by)
VALUES (sqlc.arg(server_id), sqlc.arg(value_ciphertext), sqlc.arg(updated_by))
ON CONFLICT (server_id) DO UPDATE
SET value_ciphertext = excluded.value_ciphertext, updated_by = excluded.updated_by, updated_at = now();

-- name: DeleteMCPServerHeaderSecret :execrows
DELETE FROM mcp_server_header_secrets WHERE server_id = sqlc.arg(server_id);

-- name: GetMCPServerHeaderSecret :one
SELECT value_ciphertext FROM mcp_server_header_secrets WHERE server_id = sqlc.arg(server_id);
