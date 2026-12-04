-- name: CreateIntegrationInstallState :exec
-- Stores the hash of a freshly issued install state (IMM-2981).
INSERT INTO integration_install_states (state_hash, organization_id, user_id, kind, expires_at)
VALUES (sqlc.arg(state_hash), sqlc.arg(organization_id), sqlc.arg(user_id), sqlc.arg(kind), sqlc.arg(expires_at));

-- name: ConsumeIntegrationInstallState :one
-- Takes a state exactly once: not used, not expired, issued to this user for
-- this kind. No rows means forged, expired, replayed or someone else's, and
-- the caller cannot tell which. A row of another user is left alone.
UPDATE integration_install_states
SET used_at = sqlc.arg(now)
WHERE state_hash = sqlc.arg(state_hash) AND user_id = sqlc.arg(user_id) AND kind = sqlc.arg(kind)
  AND used_at IS NULL AND expires_at > sqlc.arg(now)
RETURNING organization_id;

-- name: DeleteExpiredIntegrationInstallStates :execrows
-- Drops states that expired before the cutoff, used or not.
DELETE FROM integration_install_states WHERE expires_at < sqlc.arg(cutoff);
