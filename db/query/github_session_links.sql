-- name: ListGitHubSessionRepositories :many
-- The repositories a session of the project may push to (IMM-3004): its links
-- under the organization's own, enabled GitHub integration. A link whose
-- integration is in another organization than the project's is dropped, as
-- everywhere else. resource_external_id is GitHub's numeric repository id as
-- text ('' for a link that stored none).
SELECT l.resource_id, l.resource_external_id
FROM project_integration_links l
JOIN organization_integrations i ON i.id = l.integration_id
JOIN projects p ON p.id = l.project_id AND p.organization_id = i.organization_id
WHERE l.project_id = sqlc.arg(project_id)
  AND i.kind = 'github' AND i.enabled
  AND l.resource_kind = 'repository'
ORDER BY l.resource_id;
