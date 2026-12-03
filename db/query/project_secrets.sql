-- name: LockProjectForSecrets :one
-- Locks the project's row for the rest of the transaction, so two writes to
-- one project's secrets run one after the other (the per-project count
-- holds), and answers its organization. No rows: no such project.
SELECT organization_id FROM projects WHERE id = sqlc.arg(id) FOR UPDATE;

-- name: GetProjectSecretID :one
-- The id of the project's secret with this name. No rows: none.
SELECT id FROM project_secrets
WHERE project_id = sqlc.arg(project_id) AND name = sqlc.arg(name);

-- name: CountProjectSecrets :one
SELECT count(*) FROM project_secrets WHERE project_id = sqlc.arg(project_id);

-- name: InsertProjectSecret :exec
INSERT INTO project_secrets (id, project_id, name, value_ciphertext, created_by, updated_by)
VALUES (sqlc.arg(id), sqlc.arg(project_id), sqlc.arg(name), sqlc.arg(value_ciphertext), sqlc.arg(created_by), sqlc.arg(created_by));

-- name: ReplaceProjectSecret :execrows
-- A secret of another project is not touched.
UPDATE project_secrets
SET value_ciphertext = sqlc.arg(value_ciphertext), updated_by = sqlc.arg(updated_by), updated_at = now()
WHERE id = sqlc.arg(id) AND project_id = sqlc.arg(project_id);

-- name: DeleteProjectSecret :execrows
-- A secret of another project is not touched.
DELETE FROM project_secrets
WHERE project_id = sqlc.arg(project_id) AND name = sqlc.arg(name);

-- name: ListProjectSecretNames :many
-- What the API shows: never the ciphertext.
SELECT id, name, created_by, updated_by, created_at, updated_at
FROM project_secrets
WHERE project_id = sqlc.arg(project_id)
ORDER BY name;

-- name: ListProjectSecretValues :many
-- The sealed values, for a session's launch only.
SELECT id, name, value_ciphertext
FROM project_secrets
WHERE project_id = sqlc.arg(project_id)
ORDER BY name;

-- name: InsertProjectAuditEvent :exec
INSERT INTO project_audit_events (id, project_id, actor, kind, action, subject)
VALUES (sqlc.arg(id), sqlc.arg(project_id), sqlc.arg(actor), sqlc.arg(kind), sqlc.arg(action), sqlc.arg(subject));

-- name: ListProjectAuditEvents :many
-- Newest first, of one kind, at most row_limit.
SELECT id, project_id, actor, kind, action, subject, at
FROM project_audit_events
WHERE project_id = sqlc.arg(project_id) AND kind = sqlc.arg(kind)
ORDER BY at DESC, id DESC
LIMIT sqlc.arg(row_limit);
