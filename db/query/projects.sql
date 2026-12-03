-- name: ListProjects :many
SELECT id, slug, name, created_by, restrict_providers, created_at, updated_at, default_provider_id, default_model, organization_id, provider_organization_id
FROM projects
ORDER BY slug;

-- name: GetProject :one
SELECT id, slug, name, created_by, restrict_providers, created_at, updated_at, default_provider_id, default_model, organization_id, provider_organization_id
FROM projects
WHERE id = sqlc.arg(id);

-- name: GetProjectIDBySlug :one
-- A project slug is unique per organization (IMM-2182), so a lookup within
-- one organization names it: the organization bindings API (IMM-2184)
-- resolves a project of the organization in its path this way. It is also how
-- the guard resolves a bare slug in a project path: within the request's
-- organization context, never across the instance.
SELECT id
FROM projects
WHERE organization_id = sqlc.arg(organization_id) AND slug = sqlc.arg(slug);


-- name: GetProjectOrganizationID :one
-- The guard reads the organization of the project a route names, so a
-- binding in that organization's domain applies there too (IMM-2183).
SELECT organization_id
FROM projects
WHERE id = sqlc.arg(id);

-- name: GetProjectForUpdate :one
-- PATCH reads, merges and writes inside one transaction; the row lock keeps
-- two concurrent PATCHes from losing each other's change.
SELECT id, slug, name, created_by, restrict_providers, created_at, updated_at, default_provider_id, default_model, organization_id, provider_organization_id
FROM projects
WHERE id = sqlc.arg(id)
FOR UPDATE;

-- name: CreateProject :one
-- The new project allows the stock harness image, as its default (IMM-2482),
-- in the same statement, so no project is ever without a default image.
WITH p AS (
    INSERT INTO projects (id, slug, name, created_by, restrict_providers, organization_id)
    VALUES (sqlc.arg(id), sqlc.arg(slug), sqlc.arg(name), sqlc.arg(created_by), sqlc.arg(restrict_providers), sqlc.arg(organization_id))
    RETURNING id, slug, name, created_by, restrict_providers, created_at, updated_at, default_provider_id, default_model, organization_id, provider_organization_id
), stock AS (
    INSERT INTO project_images (project_id, image_id, is_default, created_by)
    SELECT p.id, h.id, true, p.created_by FROM p, harness_images h WHERE h.builtin
)
SELECT id, slug, name, created_by, restrict_providers, created_at, updated_at, default_provider_id, default_model, organization_id, provider_organization_id FROM p;

-- name: UpdateProject :one
UPDATE projects
SET name = sqlc.arg(name),
    restrict_providers = sqlc.arg(restrict_providers),
    default_provider_id = sqlc.narg(default_provider_id),
    default_model = sqlc.narg(default_model),
    -- IMM-2728: the organization of the default provider, derived on every
    -- write so it cannot go stale: the provider's when it is the project's
    -- own organization's or the install's, else (no default, or a provider
    -- that is neither) the project's own, which the key then refuses a
    -- provider of another organization with.
    provider_organization_id = COALESCE((
        SELECT p.organization_id FROM providers p
        WHERE p.id = sqlc.narg(default_provider_id)
          AND (p.organization_id = projects.organization_id
               OR p.organization_id IN (SELECT o.id FROM organizations o WHERE o.is_install))
    ), organization_id),
    updated_at = now()
WHERE projects.id = sqlc.arg(id)
RETURNING id, slug, name, created_by, restrict_providers, created_at, updated_at, default_provider_id, default_model, organization_id, provider_organization_id;

-- name: DeleteProject :execrows
DELETE FROM projects
WHERE id = sqlc.arg(id);

-- name: ListProjectProviders :many
-- Every project's provider rows, for GET /projects; the caller groups them.
SELECT project_id, provider_id, models, organization_id, provider_organization_id
FROM project_providers
ORDER BY project_id, provider_id;

-- name: ListProvidersOfProject :many
SELECT project_id, provider_id, models, organization_id, provider_organization_id
FROM project_providers
WHERE project_id = sqlc.arg(project_id)
ORDER BY provider_id;

-- name: DeleteProvidersOfProject :exec
DELETE FROM project_providers
WHERE project_id = sqlc.arg(project_id);

-- name: AddProjectProvider :exec
-- IMM-2239: the caller passes the project's organization, which the
-- composite keys check against both the project's and the provider's.
-- IMM-2728: provider_organization_id is derived from the provider, as
-- UpdateProject does: its organization when that is the project's or the
-- install's, else the project's own (the key refuses it as before).
INSERT INTO project_providers (project_id, provider_id, models, organization_id, provider_organization_id)
VALUES (sqlc.arg(project_id), sqlc.arg(provider_id), sqlc.narg(models), sqlc.arg(organization_id), COALESCE((
    SELECT p.organization_id FROM providers p
    WHERE p.id = sqlc.arg(provider_id)
      AND (p.organization_id = sqlc.arg(organization_id)
           OR p.organization_id IN (SELECT o.id FROM organizations o WHERE o.is_install))
), sqlc.arg(organization_id)));

-- name: GetProvidersForShare :many
-- A project write reads the providers it lists with a share lock, so a
-- concurrent PATCH of a provider's allowed_models cannot slip in between the
-- narrowing check and the commit.
SELECT id, name, kind, base_url, credential_ciphertext, created_at, updated_at, concurrency_limit, allowed_models, run_cap_seconds, inline_attachments, organization_id
FROM providers
WHERE id = ANY(sqlc.arg(ids)::uuid[])
  AND (organization_id = sqlc.arg(organization_id)
       OR organization_id IN (SELECT o.id FROM organizations o WHERE o.is_install))
FOR SHARE;

-- name: ListProjectsOfProvider :many
-- A provider delete reads, under row locks in its own transaction, which
-- projects the cascade will take the provider off, so it can log them.
SELECT project_id
FROM project_providers
WHERE provider_id = sqlc.arg(provider_id)
ORDER BY project_id
FOR UPDATE;

-- name: ListAllProjects :many
-- Every project with its organization's name, by organization name, then
-- organization id (names are not unique: every personal organization is
-- "Personal", so projects of two of them must not interleave), then project
-- name and id (IMM-2930): the global Admin's project picker.
SELECT p.id, p.name, p.organization_id, o.name AS organization_name
FROM projects p
JOIN organizations o ON o.id = p.organization_id
ORDER BY o.name, o.id, p.name, p.id;
