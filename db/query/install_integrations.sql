-- name: ListInstallIntegrations :many
-- The install tier's stored config of every kind (IMM-3040).
SELECT kind, config, secrets_ciphertext, secrets_version, updated_by, created_at, updated_at, source
FROM install_integrations
ORDER BY kind;

-- name: GetInstallIntegration :one
-- No rows: the Admin has set nothing for that kind in the UI.
SELECT kind, config, secrets_ciphertext, secrets_version, updated_by, created_at, updated_at, source
FROM install_integrations
WHERE kind = sqlc.arg(kind);

-- name: LockInstallIntegration :one
-- Serialises two saves of one kind: a secret left out of the second is read
-- from what the first stored. Always returns, a row or not.
SELECT pg_advisory_xact_lock(hashtext('install_integrations:' || sqlc.arg(kind)::text)) IS NOT NULL AS locked;

-- name: UpsertInstallIntegration :one
INSERT INTO install_integrations (kind, config, secrets_ciphertext, secrets_version, updated_by, source)
VALUES (sqlc.arg(kind), sqlc.arg(config), sqlc.narg(secrets_ciphertext), sqlc.arg(secrets_version), sqlc.arg(updated_by), sqlc.arg(source))
ON CONFLICT (kind) DO UPDATE
SET config = excluded.config, secrets_ciphertext = excluded.secrets_ciphertext,
    secrets_version = excluded.secrets_version, updated_by = excluded.updated_by, source = excluded.source, updated_at = now()
RETURNING kind, config, secrets_ciphertext, secrets_version, updated_by, created_at, updated_at, source;

-- name: SeedInstallIntegration :execrows
-- The first start's seed from the environment: only when no row exists (zero
-- rows affected means one does, and it wins).
INSERT INTO install_integrations (kind, config, secrets_ciphertext, secrets_version, updated_by, source)
VALUES (sqlc.arg(kind), sqlc.arg(config), sqlc.narg(secrets_ciphertext), sqlc.arg(secrets_version), sqlc.arg(updated_by), 'seed')
ON CONFLICT (kind) DO NOTHING;

-- name: SettleLegacyInstallIntegration :execrows
-- Keeps a pre-IMM-3150 row whose kind the environment does not supply: it
-- becomes an ordinary stored row. Zero rows: it was already settled.
UPDATE install_integrations SET source = 'ui' WHERE kind = sqlc.arg(kind) AND source = 'legacy';

-- name: DeleteInstallIntegration :execrows
DELETE FROM install_integrations WHERE kind = sqlc.arg(kind);

-- name: CreateIntegrationManifestState :exec
-- Stores the hash of a freshly issued manifest state.
INSERT INTO integration_manifest_states (state_hash, user_id, kind, expires_at, replace_confirmed)
VALUES (sqlc.arg(state_hash), sqlc.arg(user_id), sqlc.arg(kind), sqlc.arg(expires_at), sqlc.arg(replace_confirmed));

-- name: ConsumeIntegrationManifestState :one
-- Takes a state exactly once: not used, not expired, issued to this user for
-- this kind. No rows means forged, expired, replayed or someone else's, and a
-- row of another user is left alone.
UPDATE integration_manifest_states
SET used_at = sqlc.arg(now)
WHERE state_hash = sqlc.arg(state_hash) AND user_id = sqlc.arg(user_id) AND kind = sqlc.arg(kind)
  AND used_at IS NULL AND expires_at > sqlc.arg(now)
RETURNING replace_confirmed;

-- name: DeleteExpiredIntegrationManifestStates :execrows
DELETE FROM integration_manifest_states WHERE expires_at < sqlc.arg(cutoff);
