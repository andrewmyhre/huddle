-- name: ListGitHubRepositoryLinkProjects :many
-- The projects of an organization that follow one repository (IMM-2983). The
-- name is lowercased "owner/name". Only a link whose integration is the
-- organization's own, enabled GitHub row routes; the join to projects drops a
-- link whose project is in another organization than the integration.
SELECT DISTINCT l.project_id
FROM project_integration_links l
JOIN organization_integrations i ON i.id = l.integration_id
JOIN projects p ON p.id = l.project_id AND p.organization_id = i.organization_id
WHERE i.organization_id = sqlc.arg(organization_id)
  AND i.kind = 'github' AND i.enabled
  AND l.resource_kind = 'repository'
  AND l.resource_id = sqlc.arg(resource_id)
ORDER BY l.project_id;

-- name: RenameGitHubRepositoryLinks :execrows
-- A repository was renamed or transferred: rewrite the name of every link of
-- the organization's GitHub integration that holds this numeric repository
-- id. A project that already has a link under the new name is left alone, so
-- the unique key is never broken.
UPDATE project_integration_links l
SET resource_id = sqlc.arg(new_name), resource_label = sqlc.arg(new_label)
FROM organization_integrations i
WHERE i.id = l.integration_id
  AND i.organization_id = sqlc.arg(organization_id)
  AND i.kind = 'github'
  AND l.resource_kind = 'repository'
  AND l.resource_external_id = sqlc.arg(external_id)
  AND l.resource_id <> sqlc.arg(new_name)
  AND NOT EXISTS (
      SELECT 1 FROM project_integration_links o
      WHERE o.project_id = l.project_id AND o.integration_id = l.integration_id
        AND o.resource_kind = l.resource_kind AND o.resource_id = sqlc.arg(new_name));
