-- name: GetProjectIntegrationConfig :one
-- No rows: the project has saved no config for that integration.
SELECT id, project_id, integration_id, config, secrets_ciphertext, secrets_version, updated_by, created_at, updated_at
FROM project_integration_configs
WHERE project_id = sqlc.arg(project_id) AND integration_id = sqlc.arg(integration_id);

-- name: ListProjectIntegrationConfigs :many
-- A project's saved config with the kind of the integration each is for. The
-- join drops one whose integration is in another organization than the
-- project's (which no route can create).
SELECT c.id, c.project_id, c.integration_id, i.kind AS integration_kind, c.config, c.secrets_ciphertext,
       c.secrets_version, c.updated_by, c.created_at, c.updated_at
FROM project_integration_configs c
JOIN organization_integrations i ON i.id = c.integration_id
JOIN projects p ON p.id = c.project_id AND p.organization_id = i.organization_id
WHERE c.project_id = sqlc.arg(project_id)
ORDER BY i.kind;

-- name: UpsertProjectIntegrationConfig :one
-- The row keeps its id when it exists (the sealed secrets are bound to it), so
-- the id argument only counts for a first insert.
INSERT INTO project_integration_configs (id, project_id, integration_id, config, secrets_ciphertext, secrets_version, updated_by)
VALUES (sqlc.arg(id), sqlc.arg(project_id), sqlc.arg(integration_id), sqlc.arg(config), sqlc.narg(secrets_ciphertext), sqlc.arg(secrets_version), sqlc.arg(updated_by))
ON CONFLICT (project_id, integration_id) DO UPDATE
SET config = excluded.config, secrets_ciphertext = excluded.secrets_ciphertext,
    secrets_version = excluded.secrets_version, updated_by = excluded.updated_by, updated_at = now()
RETURNING id, project_id, integration_id, config, secrets_ciphertext, secrets_version, updated_by, created_at, updated_at;

-- name: DeleteProjectIntegrationConfig :execrows
DELETE FROM project_integration_configs WHERE project_id = sqlc.arg(project_id) AND integration_id = sqlc.arg(integration_id);

-- name: ListOtherProjectIntegrationConfigs :many
-- Every other project's saved config of one organization integration: what an
-- organization-wide limit (the volumes cap) sums over. Called under the
-- organization lock a save takes.
SELECT project_id, config
FROM project_integration_configs
WHERE integration_id = sqlc.arg(integration_id) AND project_id <> sqlc.arg(project_id)
ORDER BY project_id;

-- name: ListProjectConfigsOfIntegration :many
-- Every project's saved config of one organization integration. The guard that
-- runs before the integration is removed reads these (removal cascades them).
SELECT project_id, config
FROM project_integration_configs
WHERE integration_id = sqlc.arg(integration_id)
ORDER BY project_id;

-- name: LockProjectForShare :one
-- Holds the project row against a concurrent delete for the rest of the
-- transaction. No rows: the project is gone.
SELECT id, organization_id FROM projects WHERE id = sqlc.arg(id) FOR SHARE;
