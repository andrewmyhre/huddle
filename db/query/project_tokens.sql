-- name: CreateProjectToken :one
-- The caller mints the id and the secret; only the secret's SHA-256 is
-- stored (db.MintProjectToken).
-- project_id and organization_id are both nullable: the table's CHECK allows
-- exactly the pair scope names (IMM-2837).
INSERT INTO project_tokens (id, scope, project_id, organization_id, name, secret_sha256, role, created_by, expires_at, permissions)
VALUES (sqlc.arg(id), sqlc.arg(scope), sqlc.narg(project_id), sqlc.narg(organization_id), sqlc.arg(name), sqlc.arg(secret_sha256), sqlc.arg(role), sqlc.arg(created_by), sqlc.narg(expires_at), sqlc.narg(permissions))
RETURNING id, project_id, name, secret_sha256, role, created_by, created_at, last_used_at, expires_at, revoked_at, permissions, scope, organization_id, rotated_at, replaced_by;

-- name: GetProjectTokenBySecret :one
-- The token a presented secret's SHA-256 names, revoked or expired ones
-- included: the caller decides, so it can log why it refused.
SELECT id, project_id, name, secret_sha256, role, created_by, created_at, last_used_at, expires_at, revoked_at, permissions, scope, organization_id, rotated_at, replaced_by
FROM project_tokens
WHERE secret_sha256 = sqlc.arg(secret_sha256);

-- name: GetProjectTokenCreator :one
-- Who created the token a project's session message names (token:<name>), so
-- a personal MCP call made for that message acts for a person (IMM-2782).
-- Revoked tokens are included: the message was sent while it was valid.
SELECT created_by
FROM project_tokens
WHERE project_id = sqlc.arg(project_id)
  AND name = sqlc.arg(name);

-- name: TouchProjectToken :execrows
-- Records a use, at most once a minute: a use within a minute of the last
-- recorded one writes nothing.
UPDATE project_tokens
SET last_used_at = now()
WHERE id = sqlc.arg(id)
  AND (last_used_at IS NULL OR last_used_at < now() - interval '1 minute');

-- name: RevokeProjectToken :execrows
-- Revokes a token of a project. A token already revoked keeps its first
-- revoked_at, and one of another project is not touched.
UPDATE project_tokens
SET revoked_at = now()
WHERE id = sqlc.arg(id)
  AND project_id = sqlc.arg(project_id)
  AND revoked_at IS NULL;

-- name: ListProjectTokens :many
-- A project's tokens for the management API (IMM-2150), newest first,
-- revoked and expired ones included. secret_sha256 is not selected: the
-- hash never leaves the database on this path.
SELECT id, project_id, name, role, created_by, created_at, last_used_at, expires_at, revoked_at, permissions, rotated_at
FROM project_tokens
WHERE project_id = sqlc.arg(project_id)
ORDER BY created_at DESC, id;

-- name: ProjectTokenExists :one
-- Whether a token of the project exists, revoked or not: a revoke that
-- touched no row answers 204 for one already revoked and 404 for one the
-- project does not have.
SELECT EXISTS (
    SELECT 1 FROM project_tokens
    WHERE id = sqlc.arg(id) AND project_id = sqlc.arg(project_id)
);

-- name: GetProjectTokenInProject :one
-- A token of the project by id, what a revoke needs to audit it (IMM-2839):
-- its name and role, never its set. Another project's token is no row.
SELECT id, name, role
FROM project_tokens
WHERE id = sqlc.arg(id) AND project_id = sqlc.arg(project_id);

-- name: ListOrganizationTokens :many
-- An organization's own tokens for the management API (IMM-2839), newest
-- first, revoked and expired ones included. Never the secret's hash. The
-- tokens of its projects are project tokens and are not listed.
SELECT id, organization_id, name, role, created_by, created_at, last_used_at, expires_at, revoked_at, permissions, rotated_at
FROM project_tokens
WHERE organization_id = sqlc.arg(organization_id) AND scope = 'organization'
ORDER BY created_at DESC, id;

-- name: GetOrganizationToken :one
-- An organization token by id, name and role for the audit row of a revoke.
-- A token of another organization, or of another scope, is no row.
SELECT id, name, role
FROM project_tokens
WHERE id = sqlc.arg(id) AND organization_id = sqlc.arg(organization_id) AND scope = 'organization';

-- name: RevokeOrganizationToken :execrows
-- Revokes an organization's token. One already revoked keeps its first
-- revoked_at, and one of another organization is not touched.
UPDATE project_tokens
SET revoked_at = now()
WHERE id = sqlc.arg(id)
  AND organization_id = sqlc.arg(organization_id)
  AND scope = 'organization'
  AND revoked_at IS NULL;

-- name: ListInstallTokens :many
-- The install tokens for the Admin's management API (IMM-2840), newest
-- first, revoked and expired ones included. secret_sha256 is not selected:
-- the hash never leaves the database on this path.
SELECT id, name, role, created_by, created_at, last_used_at, expires_at, revoked_at, permissions, rotated_at
FROM project_tokens
WHERE scope = 'install'
ORDER BY created_at DESC, id;

-- name: GetInstallToken :one
-- One install token, revoked or not, without its hash: a revoke reads it to
-- tell a token that is gone (404) from one already revoked (204), and to
-- name it in the audit row. A token of another scope is never returned.
SELECT id, name, role, created_by, created_at, last_used_at, expires_at, revoked_at, permissions, rotated_at
FROM project_tokens
WHERE id = sqlc.arg(id) AND scope = 'install';

-- name: RevokeInstallToken :execrows
-- Revokes an install token. A token already revoked keeps its first
-- revoked_at, and a token of another scope is not touched.
UPDATE project_tokens
SET revoked_at = now()
WHERE id = sqlc.arg(id)
  AND scope = 'install'
  AND revoked_at IS NULL;

-- name: GetTokenForRotation :one
-- The token a rotation replaces (IMM-2842), locked so two rotations of one
-- token serialize: the second reads it after the first committed and sees
-- rotated_at. The row must be of the scope and the target the route names:
-- a project's route finds only that project's tokens, an organization's only
-- its own, the install's only install tokens, so another scope's id is no
-- row (404), and a user's route (created_by set, IMM-2871) finds only that
-- user's personal tokens. Revoked and expired rows are returned: the caller
-- decides.
-- predecessor_name is the name of the token this one replaced, empty if it
-- replaced none. Never the secret's hash.
SELECT t.id, t.name, t.role, t.permissions, t.created_by, t.created_at, t.expires_at, t.revoked_at, t.rotated_at,
       COALESCE((SELECT p.name FROM project_tokens p WHERE p.replaced_by = t.id LIMIT 1), '')::text AS predecessor_name
FROM project_tokens t
WHERE t.id = sqlc.arg(id)
  AND t.scope = sqlc.arg(scope)
  AND t.project_id IS NOT DISTINCT FROM sqlc.narg(project_id)::uuid
  AND t.organization_id IS NOT DISTINCT FROM sqlc.narg(organization_id)::uuid
  AND (sqlc.narg(created_by)::text IS NULL OR t.created_by = sqlc.narg(created_by)::text)
FOR UPDATE OF t;

-- name: TokenNameTaken :one
-- Whether the scope's target already has a token of this name, revoked ones
-- included (names stay taken): how a rotation picks the replacement's name
-- before it inserts. created_by narrows it to one user's tokens, which is the
-- target of a personal token (IMM-2871); NULL for every other scope.
SELECT EXISTS (
    SELECT 1 FROM project_tokens
    WHERE scope = sqlc.arg(scope)
      AND project_id IS NOT DISTINCT FROM sqlc.narg(project_id)::uuid
      AND organization_id IS NOT DISTINCT FROM sqlc.narg(organization_id)::uuid
      AND (sqlc.narg(created_by)::text IS NULL OR created_by = sqlc.narg(created_by)::text)
      AND name = sqlc.arg(name)
);

-- name: EndRotatedToken :execrows
-- Ends a rotated token at the grace deadline, never later than it already
-- ends: LEAST ignores a NULL (never expires), so a token with no expiry gets
-- the deadline and one that expires sooner keeps its own. It also records
-- the rotation (rotated_at, replaced_by), and touches nothing that is
-- revoked or already rotated. The scope and target are repeated so the id
-- alone can never reach another scope's row.
UPDATE project_tokens
SET expires_at = LEAST(expires_at, sqlc.arg(deadline)::timestamptz),
    rotated_at = sqlc.arg(rotated_at)::timestamptz,
    replaced_by = sqlc.arg(replaced_by)::uuid
WHERE id = sqlc.arg(id)
  AND scope = sqlc.arg(scope)
  AND project_id IS NOT DISTINCT FROM sqlc.narg(project_id)::uuid
  AND organization_id IS NOT DISTINCT FROM sqlc.narg(organization_id)::uuid
  AND (sqlc.narg(created_by)::text IS NULL OR created_by = sqlc.narg(created_by)::text)
  AND revoked_at IS NULL
  AND rotated_at IS NULL;

-- name: ListUserTokens :many
-- One user's personal tokens (IMM-2871), newest first, revoked and expired
-- ones included. created_by is the user the token acts as. Never the hash.
SELECT id, name, role, created_by, created_at, last_used_at, expires_at, revoked_at, permissions, rotated_at
FROM project_tokens
WHERE scope = 'user' AND created_by = sqlc.arg(created_by)
ORDER BY created_at DESC, id;

-- name: GetUserToken :one
-- One of a user's personal tokens, revoked or not, without its hash: a
-- revoke reads it to tell a token that is not theirs (404) from one already
-- revoked (204). Another user's token, or a token of another scope, is no row.
SELECT id, name, role, created_by, created_at, last_used_at, expires_at, revoked_at, permissions, rotated_at
FROM project_tokens
WHERE id = sqlc.arg(id) AND scope = 'user' AND created_by = sqlc.arg(created_by);

-- name: RevokeUserToken :execrows
-- Revokes a user's personal token. One already revoked keeps its first
-- revoked_at, and another user's token is not touched.
UPDATE project_tokens
SET revoked_at = now()
WHERE id = sqlc.arg(id)
  AND scope = 'user'
  AND created_by = sqlc.arg(created_by)
  AND revoked_at IS NULL;

-- name: InsertPersonalTokenMessageAudit :exec
-- A message sent with a personal token (IMM-2871) is audited in its
-- project: kind token, action message, actor the user the token acts as,
-- subject the token's name and id and the session. The stored message names
-- the user alone, so this row is what tells it from one the person typed.
INSERT INTO project_audit_events (id, project_id, actor, kind, action, subject)
VALUES (sqlc.arg(id), sqlc.arg(project_id), sqlc.arg(actor), 'token', 'message', sqlc.arg(subject));
