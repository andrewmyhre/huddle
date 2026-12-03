-- The Admin's directory (IMM-2931): organizations, projects and sessions with
-- the people in each. Metadata only: no title of a message, no transcript, no
-- event, no file, no prompt, no secret. Every list is keyset-paged on a total
-- order that ends in the row's id, because names are not unique (every
-- personal organization is "Personal").

-- name: ListDirectoryOrganizations :many
-- By slug (unique), after the slug the last page ended on. The member count is
-- the people bound in the organization itself (the same rows the members list
-- shows), never a token.
SELECT o.id, o.slug, o.name, o.created_at,
       (SELECT count(*) FROM projects p WHERE p.organization_id = o.id)::bigint AS project_count,
       (SELECT count(DISTINCT c.v0) FROM casbin_rule c
         WHERE c.ptype = 'g' AND c.v2 = 'org:' || o.id::text AND c.v0 NOT LIKE 'token:%')::bigint AS member_count
FROM organizations o
WHERE NOT o.is_install
  AND o.slug > sqlc.arg(after_slug)::text
ORDER BY o.slug
LIMIT sqlc.arg(page_size)::int;

-- name: ListDirectoryProjects :many
-- By organization name, organization id, project name, project id, after the
-- row the last page ended on (has_after false for the first page). The
-- organization filter is optional.
SELECT p.id, p.name, p.organization_id, o.name AS organization_name, o.slug AS organization_slug, p.created_at,
       (SELECT count(DISTINCT c.v0) FROM casbin_rule c
         WHERE c.ptype = 'g' AND c.v2 = p.id::text AND c.v0 NOT LIKE 'token:%')::bigint AS member_count,
       (SELECT count(*) FROM sessions s WHERE s.project_id = p.id)::bigint AS session_count
FROM projects p
JOIN organizations o ON o.id = p.organization_id
WHERE (sqlc.narg(organization_id)::uuid IS NULL OR p.organization_id = sqlc.narg(organization_id)::uuid)
  AND (NOT sqlc.arg(has_after)::bool
       OR (o.name, o.id, p.name, p.id) > (sqlc.arg(after_org_name)::text, sqlc.arg(after_org_id)::uuid, sqlc.arg(after_name)::text, sqlc.arg(after_id)::uuid))
ORDER BY o.name, o.id, p.name, p.id
LIMIT sqlc.arg(page_size)::int;

-- name: ListDirectorySessions :many
-- Newest activity first, by updated_at then id, after the row the last page
-- ended on. Filters by project, organization and status are optional. The
-- title is the session's name; nothing of what was said in it is read.
SELECT s.id, s.title, s.status, s.created_by, COALESCE(u.name, '')::text AS created_by_name,
       s.created_at, s.updated_at, s.project_id, p.name AS project_name,
       p.organization_id, o.name AS organization_name, o.slug AS organization_slug
FROM sessions s
JOIN projects p ON p.id = s.project_id
JOIN organizations o ON o.id = p.organization_id
LEFT JOIN users u ON u.subject = s.created_by
WHERE (sqlc.narg(project_id)::uuid IS NULL OR s.project_id = sqlc.narg(project_id)::uuid)
  AND (sqlc.narg(organization_id)::uuid IS NULL OR p.organization_id = sqlc.narg(organization_id)::uuid)
  AND (sqlc.narg(status)::text IS NULL OR s.status = sqlc.narg(status)::text)
  AND (NOT sqlc.arg(has_after)::bool
       OR (s.updated_at, s.id) < (sqlc.arg(after_updated_at)::timestamptz, sqlc.arg(after_id)::uuid))
ORDER BY s.updated_at DESC, s.id DESC
LIMIT sqlc.arg(page_size)::int;

-- name: ListDirectoryMembers :many
-- The people bound in one domain (an organization's, 'org:' and its id, or a
-- project's, its id), one row per person and role, by subject then role,
-- after the row the last page ended on. A token is never listed.
SELECT c.v0::text AS subject, c.v1::text AS role, COALESCE(u.name, '')::text AS name
FROM casbin_rule c
LEFT JOIN users u ON u.subject = c.v0
WHERE c.ptype = 'g' AND c.v2 = sqlc.arg(domain)::text AND c.v0 NOT LIKE 'token:%'
  AND (NOT sqlc.arg(has_after)::bool OR (c.v0, c.v1) > (sqlc.arg(after_subject)::text, sqlc.arg(after_role)::text))
ORDER BY c.v0, c.v1
LIMIT sqlc.arg(page_size)::int;

-- name: ListDirectoryParticipants :many
-- The people in a session now (owner, joined, invited), by user id, after the
-- user the last page ended on.
SELECT pa.user_id, pa.role, pa.state, COALESCE(u.name, '')::text AS name
FROM session_participants pa
LEFT JOIN users u ON u.subject = pa.user_id
WHERE pa.session_id = sqlc.arg(session_id) AND pa.state IN ('joined', 'invited')
  AND pa.user_id > sqlc.arg(after_user)::text
ORDER BY pa.user_id
LIMIT sqlc.arg(page_size)::int;

-- name: DirectoryOrganizationExists :one
SELECT EXISTS (SELECT 1 FROM organizations WHERE id = sqlc.arg(id) AND NOT is_install) AS found;

-- name: DirectoryProjectExists :one
SELECT EXISTS (SELECT 1 FROM projects WHERE id = sqlc.arg(id)) AS found;

-- name: DirectorySessionExists :one
SELECT EXISTS (SELECT 1 FROM sessions WHERE id = sqlc.arg(id)) AS found;
