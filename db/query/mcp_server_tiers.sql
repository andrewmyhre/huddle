-- IMM-2742 (plan item 4b, epic IMM-2724): the registry and connection queries
-- of the organization and install tiers. A "realm" is the owner of a server's
-- row: project_id set is the project tier, organization_id set the
-- organization tier, neither the install tier. The two parameters are matched
-- with IS NOT DISTINCT FROM, so one query serves every tier and a server of
-- another realm (or a personal one) is never found, changed or removed. No
-- query here moves a server between tiers: the tier columns are written by
-- the insert only (the project_mcp_overrides trigger checks inheritance only
-- on its own writes).

-- name: ListMCPServersInRealm :many
-- What the API shows: the server's own columns and three flags (its OAuth row,
-- its sealed header credential), never any ciphertext. By name.
SELECT sqlc.embed(s),
    (o.access_ciphertext IS NOT NULL)::boolean AS oauth_connected,
    (o.client_secret_ciphertext IS NOT NULL)::boolean AS client_secret_set,
    (h.server_id IS NOT NULL)::boolean AS header_value_set
FROM project_mcp_servers s
LEFT JOIN project_mcp_oauth o ON o.server_id = s.id
LEFT JOIN mcp_server_header_secrets h ON h.server_id = s.id
WHERE s.project_id IS NOT DISTINCT FROM sqlc.narg(project_id)
  AND s.organization_id IS NOT DISTINCT FROM sqlc.narg(organization_id)
  AND s.owner_user_id IS NULL
ORDER BY s.name;

-- name: GetMCPServerInRealm :one
-- owner_user_id is set only by the personal realm (IMM-2746): the owner's own
-- server, found by no one else.
SELECT sqlc.embed(s),
    (o.access_ciphertext IS NOT NULL)::boolean AS oauth_connected,
    (o.client_secret_ciphertext IS NOT NULL)::boolean AS client_secret_set,
    (h.server_id IS NOT NULL)::boolean AS header_value_set
FROM project_mcp_servers s
LEFT JOIN project_mcp_oauth o ON o.server_id = s.id
LEFT JOIN mcp_server_header_secrets h ON h.server_id = s.id
WHERE s.id = sqlc.arg(id)
  AND s.project_id IS NOT DISTINCT FROM sqlc.narg(project_id)
  AND s.organization_id IS NOT DISTINCT FROM sqlc.narg(organization_id)
  AND s.owner_user_id IS NOT DISTINCT FROM sqlc.narg(owner_user_id);

-- name: LockMCPServerInRealm :one
-- The server's row, locked for the rest of the transaction.
SELECT * FROM project_mcp_servers
WHERE id = sqlc.arg(id)
  AND project_id IS NOT DISTINCT FROM sqlc.narg(project_id)
  AND organization_id IS NOT DISTINCT FROM sqlc.narg(organization_id)
  AND owner_user_id IS NULL
FOR UPDATE;

-- name: GetMCPServerIDByNameInRealm :one
SELECT id FROM project_mcp_servers
WHERE name = sqlc.arg(name)
  AND project_id IS NOT DISTINCT FROM sqlc.narg(project_id)
  AND organization_id IS NOT DISTINCT FROM sqlc.narg(organization_id)
  AND owner_user_id IS NULL;

-- name: InsertOrganizationMCPServer :one
INSERT INTO project_mcp_servers (id, organization_id, name, url, transport, auth_kind, oauth_callback, header_name, enabled, status, created_by, updated_by)
VALUES (sqlc.arg(id), sqlc.arg(organization_id), sqlc.arg(name), sqlc.arg(url), sqlc.arg(transport), sqlc.arg(auth_kind), sqlc.arg(oauth_callback), sqlc.narg(header_name),
    sqlc.arg(enabled), sqlc.arg(status), sqlc.arg(created_by), sqlc.arg(created_by))
RETURNING *;

-- name: InsertInstallMCPServer :one
-- No tier column is set: a row with project_id, organization_id and
-- owner_user_id all NULL is the install tier.
INSERT INTO project_mcp_servers (id, name, url, transport, auth_kind, oauth_callback, header_name, enabled, status, created_by, updated_by)
VALUES (sqlc.arg(id), sqlc.arg(name), sqlc.arg(url), sqlc.arg(transport), sqlc.arg(auth_kind), sqlc.arg(oauth_callback), sqlc.narg(header_name),
    sqlc.arg(enabled), sqlc.arg(status), sqlc.arg(created_by), sqlc.arg(created_by))
RETURNING *;

-- name: UpdateMCPServerInRealm :execrows
-- The name never changes, and neither does the tier: no tier column is set.
-- header_secret_name is not set: it names a project secret, which these tiers
-- have none of (their credential is mcp_server_header_secrets, IMM-2744).
UPDATE project_mcp_servers
SET url = sqlc.arg(url), transport = sqlc.arg(transport), auth_kind = sqlc.arg(auth_kind), oauth_callback = sqlc.arg(oauth_callback),
    header_name = sqlc.narg(header_name),
    enabled = sqlc.arg(enabled), status = sqlc.arg(status), status_detail = sqlc.arg(status_detail),
    updated_by = sqlc.arg(updated_by), updated_at = now()
WHERE id = sqlc.arg(id)
  AND project_id IS NOT DISTINCT FROM sqlc.narg(project_id)
  AND organization_id IS NOT DISTINCT FROM sqlc.narg(organization_id)
  AND owner_user_id IS NULL;

-- name: DeleteMCPServerInRealm :execrows
-- Its OAuth row and its project_mcp_overrides rows go with it (the foreign
-- keys cascade).
DELETE FROM project_mcp_servers
WHERE id = sqlc.arg(id)
  AND project_id IS NOT DISTINCT FROM sqlc.narg(project_id)
  AND organization_id IS NOT DISTINCT FROM sqlc.narg(organization_id)
  AND owner_user_id IS NULL;

-- name: ForceMCPServerStatusInRealm :execrows
-- ForceProjectMCPServerStatus for any realm, the personal one (owner_user_id)
-- included: a user-driven change of the status, not compare-and-set.
UPDATE project_mcp_servers SET status = sqlc.arg(status), status_detail = sqlc.arg(status_detail), updated_at = now()
WHERE id = sqlc.arg(id)
  AND project_id IS NOT DISTINCT FROM sqlc.narg(project_id)
  AND organization_id IS NOT DISTINCT FROM sqlc.narg(organization_id)
  AND owner_user_id IS NOT DISTINCT FROM sqlc.narg(owner_user_id);

-- name: SetSharedMCPServerStatus :execrows
-- SetProjectMCPServerStatus for an organization or install server (IMM-2742):
-- the same compare-and-set, keyed by the server alone, because the row belongs
-- to no project. A personal or project row never matches.
UPDATE project_mcp_servers
SET status = sqlc.arg(status), status_detail = sqlc.arg(status_detail), updated_at = now()
WHERE id = sqlc.arg(id) AND project_id IS NULL AND owner_user_id IS NULL
  AND status = sqlc.arg(seen_status) AND status_detail = sqlc.arg(seen_detail)
  AND (status <> sqlc.arg(status) OR status_detail <> sqlc.arg(status_detail));

-- name: LockOrganizationForMCPServers :one
-- Locks the organization's row for the rest of the transaction, so two
-- registrations of one name run one after the other. No rows: no such
-- organization.
SELECT id FROM organizations WHERE id = sqlc.arg(id) AND NOT is_install FOR UPDATE;

-- name: LockInstallMCPServers :exec
-- Serialises writes to the install tier's registry, which has no row to lock.
SELECT pg_advisory_xact_lock(hashtext('huddle-go/install-mcp-servers'));

-- name: DeleteInheritedPermissionRulesByToolPrefix :many
-- The always-allow rules of the projects that used the server (mcp__<name>__...),
-- as an organization or install server is deleted or re-pointed: a rule must
-- not outlive the server it was stored for (IMM-2678). A project that has a
-- server of the same name nearer than this one (its own, or for an install
-- server its organization's) used that server instead, so its rules are not
-- touched. organization_id NULL is the install tier: every project. Returns
-- the project of each rule dropped.
DELETE FROM project_permission_rules r
USING projects p
WHERE r.project_id = p.id
  AND (sqlc.narg(organization_id)::uuid IS NULL OR p.organization_id = sqlc.narg(organization_id)::uuid)
  AND starts_with(r.tool_name, sqlc.arg(prefix)::text)
  AND NOT EXISTS (SELECT 1 FROM project_mcp_servers n
      WHERE n.name = sqlc.arg(name)::text
        AND (n.project_id = p.id
             OR (sqlc.narg(organization_id)::uuid IS NULL AND n.organization_id = p.organization_id)))
RETURNING r.project_id;

-- name: HasInheritedMCPServerNamed :one
-- Whether the project inherits a server of this name (its organization's or
-- the install's): a server the project creates of that name shadows it, and
-- the always-allow rules stored for the inherited one must not carry over.
SELECT EXISTS (
    SELECT 1 FROM project_mcp_servers s
    JOIN projects p ON p.id = sqlc.arg(project_id)
    WHERE s.name = sqlc.arg(name) AND s.project_id IS NULL AND s.owner_user_id IS NULL
      AND (s.organization_id IS NULL OR s.organization_id = p.organization_id)
)::boolean;
