-- IMM-2890: named sub-agent profiles at the install, organization and project
-- tiers. A "realm" is the owner of a profile's row, as in skills.sql:
-- project_id set is the project tier, organization_id set the organization
-- tier, neither the install tier. The two parameters are matched with IS NOT
-- DISTINCT FROM, so one query serves every tier and a profile of another realm
-- is never found, changed or removed. No query here moves a profile between
-- tiers: the tier columns are written by the insert only.

-- name: ListProfilesInRealm :many
-- By name.
SELECT * FROM profiles
WHERE project_id IS NOT DISTINCT FROM sqlc.narg(project_id)
  AND organization_id IS NOT DISTINCT FROM sqlc.narg(organization_id)
ORDER BY name;

-- name: GetProfileInRealm :one
SELECT * FROM profiles
WHERE id = sqlc.arg(id)
  AND project_id IS NOT DISTINCT FROM sqlc.narg(project_id)
  AND organization_id IS NOT DISTINCT FROM sqlc.narg(organization_id);

-- name: InsertProfile :one
-- A second profile of the same name in the realm is a unique violation.
INSERT INTO profiles (id, project_id, organization_id, name, description, provider_id, model, allowed_tools, system_prompt, memory_limit, memory_request, cpu_limit, created_by, updated_by)
VALUES (sqlc.arg(id), sqlc.narg(project_id), sqlc.narg(organization_id), sqlc.arg(name), sqlc.arg(description),
        sqlc.narg(provider_id), sqlc.narg(model), sqlc.narg(allowed_tools), sqlc.arg(system_prompt),
        sqlc.narg(memory_limit), sqlc.narg(memory_request), sqlc.narg(cpu_limit), sqlc.arg(created_by), sqlc.arg(created_by))
RETURNING *;

-- name: UpdateProfileInRealm :one
-- Replaces every editable field, so the caller sends the whole profile. A
-- rename may clash with another profile in the realm. No rows: no such
-- profile in the realm.
UPDATE profiles SET name = sqlc.arg(name), description = sqlc.arg(description), provider_id = sqlc.narg(provider_id),
    model = sqlc.narg(model), allowed_tools = sqlc.narg(allowed_tools), system_prompt = sqlc.arg(system_prompt),
    memory_limit = sqlc.narg(memory_limit), memory_request = sqlc.narg(memory_request), cpu_limit = sqlc.narg(cpu_limit),
    updated_by = sqlc.arg(updated_by), updated_at = now()
WHERE id = sqlc.arg(id)
  AND project_id IS NOT DISTINCT FROM sqlc.narg(project_id)
  AND organization_id IS NOT DISTINCT FROM sqlc.narg(organization_id)
RETURNING *;

-- name: DeleteProfileInRealm :one
-- Its overrides go with it. No rows: no such profile in the realm.
DELETE FROM profiles
WHERE id = sqlc.arg(id)
  AND project_id IS NOT DISTINCT FROM sqlc.narg(project_id)
  AND organization_id IS NOT DISTINCT FROM sqlc.narg(organization_id)
RETURNING id;

-- name: ListEffectiveProfiles :many
-- A project's effective profiles: its own, its organization's and the
-- install's, the narrowest tier winning on a name (project, then
-- organization, then install). The winner is picked BEFORE the project's
-- switch-offs are applied, so a switched-off organization profile does not
-- uncover an install profile of the same name: switched_off is a flag on the
-- winner. An unknown project has no rows.
SELECT DISTINCT ON (p.name)
    p.id, p.name, p.description, p.provider_id, p.model, p.allowed_tools, p.system_prompt,
    p.memory_limit, p.memory_request, p.cpu_limit,
    p.project_id, p.organization_id, p.created_by, p.updated_by, p.created_at, p.updated_at,
    (CASE WHEN p.project_id IS NOT NULL THEN 'project'
          WHEN p.organization_id IS NOT NULL THEN 'organization'
          ELSE 'install' END)::text AS tier,
    (o.profile_id IS NOT NULL)::boolean AS switched_off
FROM profiles p
JOIN projects pr ON pr.id = sqlc.arg(project_id)
LEFT JOIN profile_overrides o ON o.profile_id = p.id AND o.project_id = pr.id
WHERE p.project_id = pr.id
   OR p.organization_id = pr.organization_id
   OR (p.project_id IS NULL AND p.organization_id IS NULL)
ORDER BY p.name,
    (CASE WHEN p.project_id IS NOT NULL THEN 0 WHEN p.organization_id IS NOT NULL THEN 1 ELSE 2 END);

-- name: PutProfileOverride :execrows
-- Switch an inherited profile off for a project. Idempotent. The table's
-- trigger refuses a project's own profile and another organization's.
INSERT INTO profile_overrides (project_id, profile_id, created_by)
VALUES (sqlc.arg(project_id), sqlc.arg(profile_id), sqlc.arg(created_by))
ON CONFLICT (project_id, profile_id) DO NOTHING;

-- name: DeleteProfileOverride :execrows
DELETE FROM profile_overrides WHERE project_id = sqlc.arg(project_id) AND profile_id = sqlc.arg(profile_id);
