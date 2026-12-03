-- IMM-2905 (epic IMM-2903): always-allow rules at the organization and the
-- install tier, and a project's switch-off of an inherited one. Tables are in
-- migration 000067; the project tier is permission_rules.sql. Allow rules
-- only, in the SDK's own form: an empty rule_content is a rule on the whole
-- tool. The routes come with IMM-2906.

-- name: AddOrgPermissionRule :one
-- A rule the organization already has is kept as it is, with its first
-- creator and time, and returned.
INSERT INTO org_permission_rules (id, organization_id, tool_name, rule_content, created_by)
VALUES (sqlc.arg(id), sqlc.arg(organization_id), sqlc.arg(tool_name), sqlc.arg(rule_content), sqlc.arg(created_by))
ON CONFLICT (organization_id, tool_name, rule_content)
DO UPDATE SET tool_name = EXCLUDED.tool_name
RETURNING id, organization_id, tool_name, rule_content, created_by, created_at;

-- name: ListOrgPermissionRules :many
SELECT id, organization_id, tool_name, rule_content, created_by, created_at
FROM org_permission_rules
WHERE organization_id = sqlc.arg(organization_id)
ORDER BY created_at, id;

-- name: DeleteOrgPermissionRule :execrows
-- A rule of another organization is not touched. Its project switch-offs go
-- with it (ON DELETE CASCADE).
DELETE FROM org_permission_rules
WHERE id = sqlc.arg(id) AND organization_id = sqlc.arg(organization_id);

-- name: AddInstallPermissionRule :one
-- As AddOrgPermissionRule, for the install tier.
INSERT INTO install_permission_rules (id, tool_name, rule_content, created_by)
VALUES (sqlc.arg(id), sqlc.arg(tool_name), sqlc.arg(rule_content), sqlc.arg(created_by))
ON CONFLICT (tool_name, rule_content)
DO UPDATE SET tool_name = EXCLUDED.tool_name
RETURNING id, tool_name, rule_content, created_by, created_at;

-- name: ListInstallPermissionRules :many
SELECT id, tool_name, rule_content, created_by, created_at
FROM install_permission_rules
ORDER BY created_at, id;

-- name: DeleteInstallPermissionRule :execrows
-- Its project switch-offs go with it (ON DELETE CASCADE).
DELETE FROM install_permission_rules WHERE id = sqlc.arg(id);

-- name: PutOrgPermissionRuleOverride :execrows
-- Switch an organization rule off for one project. Idempotent. The table's
-- trigger refuses a rule of another organization than the project's.
INSERT INTO org_permission_rule_overrides (project_id, rule_id, created_by)
VALUES (sqlc.arg(project_id), sqlc.arg(rule_id), sqlc.arg(created_by))
ON CONFLICT (project_id, rule_id) DO NOTHING;

-- name: DeleteOrgPermissionRuleOverride :execrows
DELETE FROM org_permission_rule_overrides
WHERE project_id = sqlc.arg(project_id) AND rule_id = sqlc.arg(rule_id);

-- name: PutInstallPermissionRuleOverride :execrows
-- Switch an install rule off for one project. Idempotent.
INSERT INTO install_permission_rule_overrides (project_id, rule_id, created_by)
VALUES (sqlc.arg(project_id), sqlc.arg(rule_id), sqlc.arg(created_by))
ON CONFLICT (project_id, rule_id) DO NOTHING;

-- name: DeleteInstallPermissionRuleOverride :execrows
DELETE FROM install_permission_rule_overrides
WHERE project_id = sqlc.arg(project_id) AND rule_id = sqlc.arg(rule_id);

-- name: ListEffectivePermissionRules :many
-- A project's effective rules: its own, its organization's and the install's,
-- minus those the project switched off. A rule (same tool_name and
-- rule_content) present at more than one tier is returned ONCE, at the
-- narrowest tier: project, then organization, then install; tier says which.
-- As ListEffectiveSkills does, the winner is picked BEFORE switch-offs are
-- applied, so switching off the organization copy of a rule that the install
-- also holds removes the rule from this project instead of uncovering the
-- install copy (the list shows one rule, and switching it off must remove it).
-- A project's own rule is never switched off (it is deleted instead). An
-- unknown project has no rows. Oldest first.
SELECT id, tier, tool_name, rule_content, created_by, created_at
FROM (
    SELECT DISTINCT ON (u.tool_name, u.rule_content)
        u.id, u.tier, u.tool_name, u.rule_content, u.created_by, u.created_at, u.switched_off
    FROM (
        SELECT pr.id, 'project'::text AS tier, 0::int AS rank, pr.tool_name, pr.rule_content, pr.created_by, pr.created_at,
               false::boolean AS switched_off
        FROM project_permission_rules pr
        WHERE pr.project_id = sqlc.arg(project_id)
        UNION ALL
        SELECT orr.id, 'organization'::text, 1::int, orr.tool_name, orr.rule_content, orr.created_by, orr.created_at,
               (o.rule_id IS NOT NULL)::boolean
        FROM projects p
        JOIN org_permission_rules orr ON orr.organization_id = p.organization_id
        LEFT JOIN org_permission_rule_overrides o ON o.rule_id = orr.id AND o.project_id = p.id
        WHERE p.id = sqlc.arg(project_id)
        UNION ALL
        SELECT ir.id, 'install'::text, 2::int, ir.tool_name, ir.rule_content, ir.created_by, ir.created_at,
               (o.rule_id IS NOT NULL)::boolean
        FROM projects p
        CROSS JOIN install_permission_rules ir
        LEFT JOIN install_permission_rule_overrides o ON o.rule_id = ir.id AND o.project_id = p.id
        WHERE p.id = sqlc.arg(project_id)
    ) u
    ORDER BY u.tool_name, u.rule_content, u.rank
) w
WHERE NOT w.switched_off
ORDER BY w.created_at, w.id;

-- IMM-2906: the queries the tier routes need on top of the ones above.

-- name: GetOrgPermissionRule :one
-- Locked, so a delete reads the rule it audits. A rule of another
-- organization is not found.
SELECT id, organization_id, tool_name, rule_content, created_by, created_at
FROM org_permission_rules
WHERE id = sqlc.arg(id) AND organization_id = sqlc.arg(organization_id)
FOR UPDATE;

-- name: GetInstallPermissionRule :one
SELECT id, tool_name, rule_content, created_by, created_at
FROM install_permission_rules
WHERE id = sqlc.arg(id)
FOR UPDATE;

-- name: ListProjectPermissionRuleView :many
-- What GET .../permission-rules shows: the same winners as
-- ListEffectivePermissionRules (one row per tool and content, at the
-- narrowest tier, picked before switch-offs) but the switched-off ones are
-- kept and flagged, so a project can see what it turned off and turn it back
-- on. A project's own rule is never switched off. An unknown project has no
-- rows. Oldest first.
SELECT id, tier, tool_name, rule_content, created_by, created_at, switched_off
FROM (
    SELECT DISTINCT ON (u.tool_name, u.rule_content)
        u.id, u.tier, u.tool_name, u.rule_content, u.created_by, u.created_at, u.switched_off
    FROM (
        SELECT pr.id, 'project'::text AS tier, 0::int AS rank, pr.tool_name, pr.rule_content, pr.created_by, pr.created_at,
               false::boolean AS switched_off
        FROM project_permission_rules pr
        WHERE pr.project_id = sqlc.arg(project_id)
        UNION ALL
        SELECT orr.id, 'organization'::text, 1::int, orr.tool_name, orr.rule_content, orr.created_by, orr.created_at,
               (o.rule_id IS NOT NULL)::boolean
        FROM projects p
        JOIN org_permission_rules orr ON orr.organization_id = p.organization_id
        LEFT JOIN org_permission_rule_overrides o ON o.rule_id = orr.id AND o.project_id = p.id
        WHERE p.id = sqlc.arg(project_id)
        UNION ALL
        SELECT ir.id, 'install'::text, 2::int, ir.tool_name, ir.rule_content, ir.created_by, ir.created_at,
               (o.rule_id IS NOT NULL)::boolean
        FROM projects p
        CROSS JOIN install_permission_rules ir
        LEFT JOIN install_permission_rule_overrides o ON o.rule_id = ir.id AND o.project_id = p.id
        WHERE p.id = sqlc.arg(project_id)
    ) u
    ORDER BY u.tool_name, u.rule_content, u.rank
) w
ORDER BY w.created_at, w.id;

-- name: DeleteOrgPermissionRulesByToolPrefix :execrows
-- The always-allow rules of organizations for the tools of an MCP server
-- (mcp__<name>__...), as that server is deleted, re-pointed or shadowed: a
-- rule must not outlive the server it was stored for (IMM-2678). With an
-- organization, that organization's rules, always. With none (the install's
-- server went), every organization's, except an organization that has a
-- server of the same name of its own: its rules name that one.
DELETE FROM org_permission_rules r
WHERE (sqlc.narg(organization_id)::uuid IS NULL OR r.organization_id = sqlc.narg(organization_id)::uuid)
  AND starts_with(r.tool_name, sqlc.arg(prefix)::text)
  AND NOT (sqlc.narg(organization_id)::uuid IS NULL AND EXISTS (
      SELECT 1 FROM project_mcp_servers n
      WHERE n.name = sqlc.arg(name)::text AND n.project_id IS NULL AND n.owner_user_id IS NULL
        AND n.organization_id = r.organization_id));

-- name: DeleteInstallPermissionRulesByToolPrefix :execrows
-- The install tier's rules for the tools of an MCP server of the install tier
-- that is deleted or re-pointed.
DELETE FROM install_permission_rules
WHERE starts_with(tool_name, sqlc.arg(prefix)::text);
