-- name: LockOrganizationForIntegrations :one
-- Locks the organization's row for the rest of the transaction, so two edits
-- of its integrations run one after the other and a secret left out of the
-- second is read from what the first stored. No rows: no such organization.
SELECT id FROM organizations WHERE id = sqlc.arg(id) AND NOT is_install FOR UPDATE;

-- name: ListOrganizationIntegrations :many
SELECT id, organization_id, kind, enabled, config, secrets_ciphertext, secrets_version,
       updated_by, created_at, updated_at
FROM organization_integrations
WHERE organization_id = sqlc.arg(organization_id)
ORDER BY kind;

-- name: GetOrganizationIntegration :one
-- No rows: the organization has not installed that integration.
SELECT id, organization_id, kind, enabled, config, secrets_ciphertext, secrets_version,
       updated_by, created_at, updated_at
FROM organization_integrations
WHERE organization_id = sqlc.arg(organization_id) AND kind = sqlc.arg(kind);

-- name: UpsertOrganizationIntegration :one
-- The row keeps its id when it exists (the sealed secrets are bound to it), so
-- the id argument only counts for a first insert. A unique violation here is a
-- GitHub installation or Slack team another organization already holds.
INSERT INTO organization_integrations (id, organization_id, kind, enabled, config, secrets_ciphertext, secrets_version, updated_by)
VALUES (sqlc.arg(id), sqlc.arg(organization_id), sqlc.arg(kind), sqlc.arg(enabled), sqlc.arg(config), sqlc.narg(secrets_ciphertext), sqlc.arg(secrets_version), sqlc.arg(updated_by))
ON CONFLICT (organization_id, kind) DO UPDATE
SET enabled = excluded.enabled, config = excluded.config,
    secrets_ciphertext = excluded.secrets_ciphertext, secrets_version = excluded.secrets_version,
    updated_by = excluded.updated_by, updated_at = now()
RETURNING id, organization_id, kind, enabled, config, secrets_ciphertext, secrets_version,
       updated_by, created_at, updated_at;

-- name: DeleteOrganizationIntegration :execrows
DELETE FROM organization_integrations WHERE organization_id = sqlc.arg(organization_id) AND kind = sqlc.arg(kind);
