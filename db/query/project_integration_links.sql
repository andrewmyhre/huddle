-- name: ListProjectIntegrationLinks :many
-- A project's links with the kind of the integration each names, ordered so
-- the answer is stable. The join also drops a link whose integration is in
-- another organization than the project's (which no route can create).
SELECT l.id, l.project_id, l.integration_id, i.kind AS integration_kind,
       l.resource_kind, l.resource_id, l.resource_label, l.created_by, l.created_at
FROM project_integration_links l
JOIN organization_integrations i ON i.id = l.integration_id
JOIN projects p ON p.id = l.project_id AND p.organization_id = i.organization_id
WHERE l.project_id = sqlc.arg(project_id)
ORDER BY i.kind, l.resource_kind, l.resource_label, l.id;

-- name: InsertProjectIntegrationLink :one
-- A unique violation is a resource the project already has linked.
INSERT INTO project_integration_links (id, project_id, integration_id, resource_kind, resource_id, resource_label, created_by, resource_external_id)
VALUES (sqlc.arg(id), sqlc.arg(project_id), sqlc.arg(integration_id), sqlc.arg(resource_kind), sqlc.arg(resource_id), sqlc.arg(resource_label), sqlc.arg(created_by), sqlc.arg(resource_external_id))
RETURNING id, project_id, integration_id, resource_kind, resource_id, resource_label, created_by, created_at, resource_external_id;

-- name: GetProjectIntegrationLink :one
-- No rows: the project has no such link (a link of another project is none).
SELECT l.id, l.project_id, l.integration_id, i.kind AS integration_kind,
       l.resource_kind, l.resource_id, l.resource_label, l.created_by, l.created_at
FROM project_integration_links l
JOIN organization_integrations i ON i.id = l.integration_id
WHERE l.id = sqlc.arg(id) AND l.project_id = sqlc.arg(project_id);

-- name: DeleteProjectIntegrationLink :execrows
DELETE FROM project_integration_links WHERE id = sqlc.arg(id) AND project_id = sqlc.arg(project_id);
