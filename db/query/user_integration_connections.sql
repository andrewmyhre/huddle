-- name: ListUserIntegrationConnections :many
-- One person's own connections, never the tokens, with the kind and the
-- organization of the integration each belongs to.
SELECT c.id, c.integration_id, i.organization_id, i.kind, c.external_id, c.external_label,
       c.scopes, c.status, c.created_at, c.updated_at, c.config, c.config_secrets_ciphertext
FROM user_integration_connections c
JOIN organization_integrations i ON i.id = c.integration_id
WHERE c.user_id = sqlc.arg(user_id)
ORDER BY i.kind, c.created_at, c.id;

-- name: UpsertUserIntegrationConnection :one
-- The row keeps its id when the person already has a connection to this
-- integration (the sealed tokens are bound to it), so the id argument only
-- counts for a first insert. A reconnect makes the connection healthy again.
INSERT INTO user_integration_connections (id, user_id, integration_id, external_id, external_label, scopes, tokens_ciphertext)
VALUES (sqlc.arg(id), sqlc.arg(user_id), sqlc.arg(integration_id), sqlc.arg(external_id), sqlc.arg(external_label), sqlc.arg(scopes), sqlc.arg(tokens_ciphertext))
ON CONFLICT (user_id, integration_id) DO UPDATE
SET external_id = excluded.external_id, external_label = excluded.external_label, scopes = excluded.scopes,
    tokens_ciphertext = excluded.tokens_ciphertext, status = 'connected', updated_at = now()
RETURNING id, user_id, integration_id, external_id, external_label, scopes, tokens_ciphertext, status, created_at, updated_at, config, config_secrets_ciphertext;

-- name: GetUserIntegrationConnection :one
-- The caller's own connection to one integration, with its sealed tokens, for
-- the server-side code that acts on it. No rows: the person has none.
SELECT id, user_id, integration_id, external_id, external_label, scopes, tokens_ciphertext, status, created_at, updated_at, config, config_secrets_ciphertext
FROM user_integration_connections
WHERE user_id = sqlc.arg(user_id) AND integration_id = sqlc.arg(integration_id);

-- name: DeleteUserIntegrationConnection :execrows
-- Keyed by the owner as well as the id: another person's id deletes nothing.
DELETE FROM user_integration_connections WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id);

-- name: GetActiveUserIntegrationConnection :one
-- The caller's connection to one integration, for use: only while the
-- integration is enabled and the person is still bound in its organization
-- (in the organization itself or one of its projects). No rows: none, or not
-- usable now.
SELECT c.id, c.user_id, c.integration_id, c.external_id, c.external_label, c.scopes, c.tokens_ciphertext, c.status, c.created_at, c.updated_at, c.config, c.config_secrets_ciphertext
FROM user_integration_connections c
JOIN organization_integrations i ON i.id = c.integration_id
WHERE c.user_id = sqlc.arg(user_id) AND c.integration_id = sqlc.arg(integration_id) AND i.enabled
  AND EXISTS (SELECT 1 FROM casbin_rule b
              WHERE b.ptype = 'g' AND b.v0 = c.user_id
                AND (b.v2 = 'org:' || i.organization_id::text
                     OR b.v2 IN (SELECT p.id::text FROM projects p WHERE p.organization_id = i.organization_id)));

-- name: IsUserBoundInOrganization :one
-- Whether the person holds a binding in the organization or one of its projects.
SELECT EXISTS (SELECT 1 FROM casbin_rule b
               WHERE b.ptype = 'g' AND b.v0 = sqlc.arg(user_id)::text
                 AND (b.v2 = 'org:' || sqlc.arg(organization_id)::uuid::text
                      OR b.v2 IN (SELECT p.id::text FROM projects p WHERE p.organization_id = sqlc.arg(organization_id)::uuid)))::bool AS bound;

-- name: LockUserIntegrationConnectionConfig :one
-- The caller's own connection with its integration's kind and state and its
-- stored config, locked for the rest of the transaction so two saves run one
-- after the other and a secret left out of the second is read from what the
-- first stored. Keyed by the owner as well as the id. No rows: not theirs, or
-- no such connection.
SELECT c.id, c.user_id, c.integration_id, i.organization_id, i.kind, i.enabled, c.config, c.config_secrets_ciphertext
FROM user_integration_connections c
JOIN organization_integrations i ON i.id = c.integration_id
WHERE c.id = sqlc.arg(id) AND c.user_id = sqlc.arg(user_id)
FOR UPDATE OF c;

-- name: UpdateUserIntegrationConfig :execrows
-- Keyed by the owner as well as the id.
UPDATE user_integration_connections
SET config = sqlc.arg(config), config_secrets_ciphertext = sqlc.narg(config_secrets_ciphertext), updated_at = now()
WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id);
