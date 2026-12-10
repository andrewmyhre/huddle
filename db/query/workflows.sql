-- IMM-2028: workflows, owned by one organization. Every query takes the
-- organization, so a workflow of another organization is never found,
-- changed or removed through this one's route.

-- name: ListWorkflows :many
-- By name, ignoring case.
SELECT * FROM workflows
WHERE organization_id = sqlc.arg(organization_id)
ORDER BY lower(name), id;

-- name: GetWorkflow :one
SELECT * FROM workflows
WHERE id = sqlc.arg(id) AND organization_id = sqlc.arg(organization_id);

-- name: InsertWorkflow :one
-- A second workflow of the same name (ignoring case) in the organization is a
-- unique violation.
INSERT INTO workflows (id, organization_id, name, description, inputs, outputs, created_by, updated_by)
VALUES (sqlc.arg(id), sqlc.arg(organization_id), sqlc.arg(name), sqlc.arg(description), coalesce(sqlc.narg(inputs)::jsonb, '[]'::jsonb), coalesce(sqlc.narg(outputs)::jsonb, '[]'::jsonb), sqlc.arg(created_by), sqlc.arg(created_by))
RETURNING *;

-- name: UpdateWorkflow :one
-- Sets the name and the description; the caller sends the values to keep. A
-- rename may clash with another workflow in the organization. No rows: no such
-- workflow in the organization.
UPDATE workflows SET name = sqlc.arg(name), description = sqlc.arg(description),
    inputs = coalesce(sqlc.narg(inputs)::jsonb, inputs), outputs = coalesce(sqlc.narg(outputs)::jsonb, outputs), updated_by = sqlc.arg(updated_by), updated_at = now()
WHERE id = sqlc.arg(id) AND organization_id = sqlc.arg(organization_id)
RETURNING *;

-- name: DeleteWorkflow :execrows
DELETE FROM workflows
WHERE id = sqlc.arg(id) AND organization_id = sqlc.arg(organization_id);
