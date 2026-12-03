-- IMM-2876: skills at the install, organization and project tiers. A "realm"
-- is the owner of a skill's row, as in mcp_server_tiers.sql: project_id set is
-- the project tier, organization_id set the organization tier, neither the
-- install tier. The two parameters are matched with IS NOT DISTINCT FROM, so
-- one query serves every tier and a skill of another realm is never found,
-- changed or removed. No query here moves a skill between tiers: the tier
-- columns are written by the insert only. Listing queries never read the
-- bundle; GetSkillBundleInRealm is the only reader of it.

-- name: ListSkillsInRealm :many
-- By name.
SELECT * FROM skills
WHERE project_id IS NOT DISTINCT FROM sqlc.narg(project_id)
  AND organization_id IS NOT DISTINCT FROM sqlc.narg(organization_id)
ORDER BY name;

-- name: GetSkillInRealm :one
SELECT * FROM skills
WHERE id = sqlc.arg(id)
  AND project_id IS NOT DISTINCT FROM sqlc.narg(project_id)
  AND organization_id IS NOT DISTINCT FROM sqlc.narg(organization_id);

-- name: LockSkillInRealm :one
-- The skill's row, locked for the rest of the transaction, so two uploads to
-- one skill run one after the other.
SELECT * FROM skills
WHERE id = sqlc.arg(id)
  AND project_id IS NOT DISTINCT FROM sqlc.narg(project_id)
  AND organization_id IS NOT DISTINCT FROM sqlc.narg(organization_id)
FOR UPDATE;

-- name: InsertSkill :one
-- A second skill of the same name in the realm is a unique violation.
INSERT INTO skills (id, project_id, organization_id, name, description, file_count, size_bytes, sha256, created_by, updated_by)
VALUES (sqlc.arg(id), sqlc.narg(project_id), sqlc.narg(organization_id), sqlc.arg(name), sqlc.arg(description),
        sqlc.arg(file_count), sqlc.arg(size_bytes), sqlc.arg(sha256), sqlc.arg(created_by), sqlc.arg(created_by))
RETURNING *;

-- name: ReplaceSkill :one
-- A re-upload: the name and description come from the new SKILL.md, so a
-- renamed bundle renames the skill (and may clash with another in the realm).
-- No rows: no such skill in the realm.
UPDATE skills SET name = sqlc.arg(name), description = sqlc.arg(description), file_count = sqlc.arg(file_count),
    size_bytes = sqlc.arg(size_bytes), sha256 = sqlc.arg(sha256), updated_by = sqlc.arg(updated_by), updated_at = now()
WHERE id = sqlc.arg(id)
  AND project_id IS NOT DISTINCT FROM sqlc.narg(project_id)
  AND organization_id IS NOT DISTINCT FROM sqlc.narg(organization_id)
RETURNING *;

-- name: PutSkillBundle :exec
INSERT INTO skill_bundles (skill_id, bundle) VALUES (sqlc.arg(skill_id), sqlc.arg(bundle))
ON CONFLICT (skill_id) DO UPDATE SET bundle = excluded.bundle;

-- name: GetSkillBundleInRealm :one
-- The stored zip. No rows: no such skill in the realm.
SELECT b.bundle FROM skill_bundles b JOIN skills s ON s.id = b.skill_id
WHERE s.id = sqlc.arg(id)
  AND s.project_id IS NOT DISTINCT FROM sqlc.narg(project_id)
  AND s.organization_id IS NOT DISTINCT FROM sqlc.narg(organization_id);

-- name: DeleteSkillInRealm :one
-- The bundle goes with it. No rows: no such skill in the realm.
DELETE FROM skills
WHERE id = sqlc.arg(id)
  AND project_id IS NOT DISTINCT FROM sqlc.narg(project_id)
  AND organization_id IS NOT DISTINCT FROM sqlc.narg(organization_id)
RETURNING id;

-- IMM-2878: resolving a project's skills across the tiers.

-- name: ListEffectiveSkills :many
-- A project's effective skills: its own, its organization's and the
-- install's, the narrowest tier winning on a name (project, then
-- organization, then install). The winner is picked BEFORE the project's
-- switch-offs are applied, so a switched-off organization skill does not
-- uncover an install skill of the same name: switched_off is a flag on the
-- winner, and the launch drops it. The bundle is never read. An unknown
-- project has no rows.
SELECT DISTINCT ON (s.name)
    s.id, s.name, s.description, s.file_count, s.size_bytes, s.sha256,
    s.project_id, s.organization_id, s.created_by, s.updated_by, s.created_at, s.updated_at,
    (CASE WHEN s.project_id IS NOT NULL THEN 'project'
          WHEN s.organization_id IS NOT NULL THEN 'organization'
          ELSE 'install' END)::text AS tier,
    (o.skill_id IS NOT NULL)::boolean AS switched_off
FROM skills s
JOIN projects p ON p.id = sqlc.arg(project_id)
LEFT JOIN skill_overrides o ON o.skill_id = s.id AND o.project_id = p.id
WHERE s.project_id = p.id
   OR s.organization_id = p.organization_id
   OR (s.project_id IS NULL AND s.organization_id IS NULL)
ORDER BY s.name,
    (CASE WHEN s.project_id IS NOT NULL THEN 0 WHEN s.organization_id IS NOT NULL THEN 1 ELSE 2 END);

-- name: PutSkillOverride :execrows
-- Switch an inherited skill off for a project. Idempotent. The table's
-- trigger refuses a project's own skill and another organization's.
INSERT INTO skill_overrides (project_id, skill_id, created_by)
VALUES (sqlc.arg(project_id), sqlc.arg(skill_id), sqlc.arg(created_by))
ON CONFLICT (project_id, skill_id) DO NOTHING;

-- name: DeleteSkillOverride :execrows
DELETE FROM skill_overrides WHERE project_id = sqlc.arg(project_id) AND skill_id = sqlc.arg(skill_id);

-- name: GetSkillBundleByID :one
-- The stored zip and the skill's digest, for a session's own fetch. The
-- caller has already checked the id against the session's resolved set.
SELECT s.sha256, b.bundle FROM skill_bundles b JOIN skills s ON s.id = b.skill_id
WHERE s.id = sqlc.arg(id);
