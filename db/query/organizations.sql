-- name: ListOrganizations :many
SELECT id, slug, name, created_by, created_at, updated_at, is_install, personal_owner
FROM organizations
WHERE NOT is_install
ORDER BY slug;

-- name: GetOrganization :one
SELECT id, slug, name, created_by, created_at, updated_at, is_install, personal_owner
FROM organizations
WHERE id = sqlc.arg(id) AND NOT is_install;

-- name: GetOrganizationBySlug :one
SELECT id, slug, name, created_by, created_at, updated_at, is_install, personal_owner
FROM organizations
WHERE slug = sqlc.arg(slug) AND NOT is_install;

-- name: GetInstallOrganizationInternal :one
-- The one reader of the reserved install organization (IMM-2726). Every
-- other organization query leaves it out (NOT is_install), so it is never
-- listed, resolved by slug or id, renamed or deleted through the
-- organization routes. Only the Admin's install-provider code (IMM-2727)
-- may call this; it is keyed by the flag, never by a caller's id or slug.
SELECT id, slug, name, created_by, created_at, updated_at, is_install, personal_owner
FROM organizations
WHERE is_install;

-- name: EnsureInstallOrganizationInternal :exec
-- Creates the reserved install organization on the first install provider
-- (IMM-2727; migration 000037 leaves the row out). Idempotent on the fixed
-- id; a different organization already holding the slug fails the insert.
INSERT INTO organizations (id, slug, name, created_by, is_install)
VALUES (sqlc.arg(id), sqlc.arg(slug), 'Install', 'system', true)
ON CONFLICT (id) DO NOTHING;

-- name: CreateOrganization :one
INSERT INTO organizations (id, slug, name, created_by)
VALUES (sqlc.arg(id), sqlc.arg(slug), sqlc.arg(name), sqlc.arg(created_by))
RETURNING id, slug, name, created_by, created_at, updated_at, is_install, personal_owner;

-- name: DeleteOrganization :execrows
-- The projects reference is ON DELETE RESTRICT, so this fails with a
-- restrict violation (23001) while the organization has a project.
DELETE FROM organizations
WHERE id = sqlc.arg(id) AND NOT is_install;

-- name: UpdateOrganization :one
-- The slug is fixed at creation, like a project's: a UI path names the
-- organization by it (IMM-2185), so only the name changes.
UPDATE organizations
SET name = sqlc.arg(name),
    updated_at = now()
WHERE id = sqlc.arg(id) AND NOT is_install
RETURNING id, slug, name, created_by, created_at, updated_at, is_install, personal_owner;

-- name: DeleteOrganizationBindings :execrows
-- Every role binding made in an organization's domain (org: and its id),
-- removed in the same transaction as the organization (IMM-2184).
DELETE FROM casbin_rule
WHERE ptype = 'g' AND v2 = sqlc.arg(domain)::text;

-- name: ListOrganizationCounts :many
-- The Admin's operator view (IMM-2255): every organization with how many
-- projects and providers it holds and how many distinct subjects are bound
-- in it or in one of its projects. Counts only: no project, provider or
-- session content. A binding's domain is 'org:' and the id for the
-- organization, or the project's id for a project binding (db.OrganizationDomain).
SELECT o.id, o.slug, o.name, o.created_by, o.created_at, o.updated_at,
       (SELECT count(*) FROM projects p WHERE p.organization_id = o.id)::bigint AS project_count,
       (SELECT count(*) FROM providers pr WHERE pr.organization_id = o.id)::bigint AS provider_count,
       (SELECT count(DISTINCT c.v0) FROM casbin_rule c
         WHERE c.ptype = 'g'
           AND (c.v2 = 'org:' || o.id::text
                OR c.v2 IN (SELECT p.id::text FROM projects p WHERE p.organization_id = o.id)))::bigint AS member_count,
       -- IMM-2849: the Admin's override, null for the install default.
       (SELECT s.project_limit FROM organization_settings s WHERE s.organization_id = o.id) AS project_limit
FROM organizations o
WHERE NOT o.is_install
ORDER BY o.slug;

-- name: InsertPersonalOrganization :one
-- The insert half of EnsurePersonalOrganization (IMM-2733). A subject that
-- already owns a personal organization is not an error: the conflict on
-- personal_owner inserts nothing and returns no row (pgx.ErrNoRows), and the
-- caller reads the winner's. A slug conflict is an error (23505 on
-- organizations_slug_key) the caller retries with a longer slug.
INSERT INTO organizations (id, slug, name, created_by, personal_owner)
VALUES (sqlc.arg(id), sqlc.arg(slug), sqlc.arg(name), sqlc.arg(owner), sqlc.arg(owner))
ON CONFLICT (personal_owner) DO NOTHING
RETURNING id, slug, name, created_by, created_at, updated_at, is_install, personal_owner;

-- name: LockPersonalOrganization :one
-- Reads the personal organization of owner and locks its row until the
-- transaction ends, so two callers deciding whether to recreate General
-- take turns.
SELECT id, slug, name, created_by, created_at, updated_at, is_install, personal_owner
FROM organizations
WHERE personal_owner = sqlc.arg(owner)
FOR UPDATE;

-- name: CountOrganizationProjects :one
SELECT count(*)::bigint
FROM projects
WHERE organization_id = sqlc.arg(organization_id);

-- name: LockProjectCreates :exec
-- IMM-2849: the first statement of a project create. A transaction-scoped
-- advisory lock keyed by the organization (the key is namespaced with
-- huddle-go/project-limit/, so it cannot collide with the install MCP lock
-- or any other) makes two creates in one organization take turns: the second
-- waits here until the first commits or rolls back, then reads the count (a
-- new snapshot under READ COMMITTED) with the first's project visible, so two
-- creates racing at limit-1 cannot both pass. It is not a row lock, so the
-- organization's own writes (rename, email, instructions, MCP servers,
-- delete) are not held up behind a create's volume provisioning.
SELECT pg_advisory_xact_lock(hashtextextended('huddle-go/project-limit/' || sqlc.arg(organization_id)::text, 0));

-- name: ReadOrganizationForProjectCreate :one
-- The organization's slug and effective project limit, a plain read under
-- the LockProjectCreates lock. The limit is the organization's own, else the
-- default the caller passes (db.DefaultProjectLimit).
SELECT o.id, o.slug,
       COALESCE((SELECT s.project_limit FROM organization_settings s WHERE s.organization_id = o.id), sqlc.arg(default_limit)::integer)::integer AS project_limit
FROM organizations o
WHERE o.id = sqlc.arg(id) AND NOT o.is_install;

-- name: GetOrganizationProjectLimit :one
-- The organization's effective project limit and how many projects it has,
-- unlocked, for display. custom is true when the Admin has set one.
SELECT COALESCE(s.project_limit, sqlc.arg(default_limit)::integer)::integer AS project_limit,
       (s.project_limit IS NOT NULL)::boolean AS custom,
       (SELECT count(*) FROM projects p WHERE p.organization_id = o.id)::bigint AS project_count
FROM organizations o
LEFT JOIN organization_settings s ON s.organization_id = o.id
WHERE o.id = sqlc.arg(id) AND NOT o.is_install;

-- name: SetOrganizationProjectLimit :one
-- The install Admin's override; a null limit goes back to the default. Writes
-- only project_limit, so an organization's default provider (the same row)
-- is kept, and SetOrganizationDefault keeps the limit. A new row names the
-- organization as its own provider organization, which the table's CHECK
-- allows with no default provider.
INSERT INTO organization_settings (organization_id, provider_organization_id, project_limit)
VALUES (sqlc.arg(organization_id), sqlc.arg(organization_id), sqlc.narg(project_limit))
ON CONFLICT (organization_id) DO UPDATE
SET project_limit = excluded.project_limit,
    updated_at = now()
RETURNING project_limit;
