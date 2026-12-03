-- name: GetOrganizationPersonalMCPSwitch :one
-- IMM-2749. is_personal is the organization's kind, which decides the default;
-- explicit is the stored choice, NULL when none was made. No rows: no such
-- organization, or the install row.
SELECT (o.personal_owner IS NOT NULL)::boolean AS is_personal,
       s.allow_personal_mcp AS explicit
FROM organizations o
LEFT JOIN organization_mcp_settings s ON s.organization_id = o.id
WHERE o.id = sqlc.arg(organization_id) AND NOT o.is_install;

-- name: GetProjectPersonalMCPSwitches :one
-- Both switches of a project's launch: the organization's and the project's
-- own, each NULL when no choice was made, and the organization's kind. No
-- rows: no such project.
SELECT (o.personal_owner IS NOT NULL)::boolean AS is_personal,
       os.allow_personal_mcp AS organization_explicit,
       ps.allow_personal_mcp AS project_explicit
FROM projects p
JOIN organizations o ON o.id = p.organization_id
LEFT JOIN organization_mcp_settings os ON os.organization_id = o.id
LEFT JOIN project_mcp_settings ps ON ps.project_id = p.id
WHERE p.id = sqlc.arg(project_id);

-- name: SetOrganizationPersonalMCPSwitch :exec
INSERT INTO organization_mcp_settings (organization_id, allow_personal_mcp, updated_by)
VALUES (sqlc.arg(organization_id), sqlc.arg(allow_personal_mcp), sqlc.arg(updated_by))
ON CONFLICT (organization_id) DO UPDATE
SET allow_personal_mcp = excluded.allow_personal_mcp, updated_by = excluded.updated_by, updated_at = now();

-- name: SetProjectPersonalMCPSwitch :exec
INSERT INTO project_mcp_settings (project_id, allow_personal_mcp, updated_by)
VALUES (sqlc.arg(project_id), sqlc.arg(allow_personal_mcp), sqlc.arg(updated_by))
ON CONFLICT (project_id) DO UPDATE
SET allow_personal_mcp = excluded.allow_personal_mcp, updated_by = excluded.updated_by, updated_at = now();
