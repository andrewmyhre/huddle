-- name: ListGitHubRepositoryLinkProjects :many
-- The projects of an organization that follow one repository (IMM-2983). The
-- name is lowercased "owner/name". external_id is GitHub's numeric repository
-- id as text, or '' when the event had none: a link that stored an id routes
-- only that repository (a repository deleted and recreated under the same name
-- has a new id), and a link with no stored id (none is made today) routes by
-- name alone. An integration that is turned off routes nothing. Only a link whose integration is the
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
  AND (l.resource_external_id = sqlc.arg(external_id) OR l.resource_external_id = '' OR sqlc.arg(external_id)::text = '')
ORDER BY l.project_id;

-- name: RenameGitHubRepositoryLinks :execrows
-- A repository was renamed or transferred: rewrite the name of every link of
-- the organization's GitHub integration that holds this numeric repository
-- id. It applies whether or not the integration is enabled, so a link is
-- correct when it is turned back on. A project that already has a link under
-- the new name is left alone, so the unique key is never broken. A name whose
-- owner is not the installation's account (a transfer out) renames nothing: the
-- link keeps the old name, which no longer matches the repository's events.
UPDATE project_integration_links l
SET resource_id = sqlc.arg(new_name), resource_label = sqlc.arg(new_label)
FROM organization_integrations i
WHERE i.id = l.integration_id
  AND i.organization_id = sqlc.arg(organization_id)
  AND i.kind = 'github'
  AND l.resource_kind = 'repository'
  AND l.resource_external_id = sqlc.arg(external_id)
  AND l.resource_id <> sqlc.arg(new_name)
  AND (i.config->>'account_login' IS NULL OR lower(i.config->>'account_login') = lower(split_part(sqlc.arg(new_name)::text, '/', 1)))
  AND NOT EXISTS (
      SELECT 1 FROM project_integration_links o
      WHERE o.project_id = l.project_id AND o.integration_id = l.integration_id
        AND o.resource_kind = l.resource_kind AND o.resource_id = sqlc.arg(new_name));

-- name: CountGitHubRepositoryLinksNotNamed :one
-- Links of the organization that hold this repository id under another name
-- than new_name: after a rename these are the ones that were skipped (the new
-- name was taken in the project, or the owner is not the installation's).
SELECT count(*)
FROM project_integration_links l
JOIN organization_integrations i ON i.id = l.integration_id
WHERE i.organization_id = sqlc.arg(organization_id)
  AND i.kind = 'github'
  AND l.resource_kind = 'repository'
  AND l.resource_external_id = sqlc.arg(external_id)
  AND l.resource_id <> sqlc.arg(new_name);

-- name: ListProjectGitHubRepositoryLinks :many
-- The repositories a project has linked through its organization's GitHub
-- integration (IMM-3003), for the huddle_github tools. The name is the
-- lowercased "owner/name" and external_id GitHub's numeric repository id as
-- text. Resolved server-side from the session's project on every call, never
-- from tool input. Only links of the organization's own GitHub row count: the
-- join to projects drops a link whose integration is in another organization.
SELECT l.resource_id, l.resource_external_id
FROM project_integration_links l
JOIN organization_integrations i ON i.id = l.integration_id
JOIN projects p ON p.id = l.project_id AND p.organization_id = i.organization_id
WHERE l.project_id = sqlc.arg(project_id)
  AND i.kind = 'github'
  AND l.resource_kind = 'repository'
ORDER BY l.resource_id;
