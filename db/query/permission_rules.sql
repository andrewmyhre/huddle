-- name: AddProjectPermissionRule :one
-- Stores a rule (IMM-2417). A rule the project already has is kept as it
-- is, with its first creator and time, and returned.
INSERT INTO project_permission_rules (id, project_id, tool_name, rule_content, created_by)
VALUES (sqlc.arg(id), sqlc.arg(project_id), sqlc.arg(tool_name), sqlc.arg(rule_content), sqlc.arg(created_by))
ON CONFLICT (project_id, tool_name, rule_content)
DO UPDATE SET tool_name = EXCLUDED.tool_name
RETURNING id, project_id, tool_name, rule_content, created_by, created_at;

-- name: ListProjectPermissionRules :many
SELECT id, project_id, tool_name, rule_content, created_by, created_at
FROM project_permission_rules
WHERE project_id = sqlc.arg(project_id)
ORDER BY created_at, id;

-- name: DeleteProjectPermissionRule :execrows
-- A rule of another project is not touched.
DELETE FROM project_permission_rules
WHERE id = sqlc.arg(id) AND project_id = sqlc.arg(project_id);

-- name: DeleteProjectPermissionRulesByToolPrefix :execrows
-- IMM-2678. Drops a project's rules whose tool name starts with prefix
-- (mcp__<server>__), as a server is deleted or re-pointed. starts_with, not
-- LIKE: `_` is a LIKE wildcard.
DELETE FROM project_permission_rules
WHERE project_id = sqlc.arg(project_id) AND starts_with(tool_name, sqlc.arg(prefix)::text);
