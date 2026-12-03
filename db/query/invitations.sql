-- name: DeleteExpiredInvitation :execrows
-- Clears an expired invitation for the same place, email and role, so the
-- inviter can invite again without the unique key refusing (IMM-2248).
DELETE FROM organization_invitations
WHERE organization_id = sqlc.arg(organization_id)
  AND project_id IS NOT DISTINCT FROM sqlc.narg(project_id)::uuid
  AND email = sqlc.arg(email)
  AND role = sqlc.arg(role)
  AND expires_at <= sqlc.arg(now)::timestamptz;

-- name: CreateInvitation :one
INSERT INTO organization_invitations (id, organization_id, project_id, email, role, invited_by, created_at, expires_at)
VALUES (sqlc.arg(id), sqlc.arg(organization_id), sqlc.narg(project_id)::uuid, sqlc.arg(email), sqlc.arg(role), sqlc.arg(invited_by), sqlc.arg(created_at), sqlc.arg(expires_at))
RETURNING id, organization_id, project_id, email, role, invited_by, created_at, expires_at, email_status, email_attempted_at;

-- name: ListPendingInvitations :many
-- An organization's unexpired invitations, its own and its projects',
-- newest first.
SELECT id, organization_id, project_id, email, role, invited_by, created_at, expires_at, email_status, email_attempted_at
FROM organization_invitations
WHERE organization_id = sqlc.arg(organization_id)
  AND expires_at > sqlc.arg(now)::timestamptz
ORDER BY created_at DESC, id;

-- name: GetInvitation :one
SELECT id, organization_id, project_id, email, role, invited_by, created_at, expires_at, email_status, email_attempted_at
FROM organization_invitations
WHERE id = sqlc.arg(id) AND organization_id = sqlc.arg(organization_id);

-- name: DeleteInvitation :execrows
DELETE FROM organization_invitations
WHERE id = sqlc.arg(id) AND organization_id = sqlc.arg(organization_id);

-- name: ListPendingInvitationsByEmail :many
-- Every unexpired invitation for a normalized email, oldest first, for the
-- sign-in gate. An expired one is not returned, so it grants nothing.
SELECT id, organization_id, project_id, email, role, invited_by, created_at, expires_at, email_status, email_attempted_at
FROM organization_invitations
WHERE email = sqlc.arg(email)
  AND expires_at > sqlc.arg(now)::timestamptz
ORDER BY created_at, id;

-- name: DeleteInvitationByID :execrows
-- Used by the gate once the binding exists (or the invitation is void).
DELETE FROM organization_invitations
WHERE id = sqlc.arg(id);

-- name: DeleteInvitationsByInviter :execrows
-- Voids every invitation a blocked user made (IMM-2256), pending or expired.
DELETE FROM organization_invitations WHERE invited_by = sqlc.arg(invited_by);

-- name: SetInvitationEmailStatus :execrows
-- Records the outcome of the email send for an invitation (IMM-2690).
UPDATE organization_invitations
SET email_status = sqlc.arg(email_status), email_attempted_at = sqlc.arg(attempted_at)
WHERE id = sqlc.arg(id);

-- name: ClaimInvitationResend :one
-- Takes the right to resend an invitation's email: it succeeds only when the
-- last attempt is older than the cutoff (or there was none) and the invitation
-- is unexpired, and stamps the attempt in the same statement, so two resends
-- at once send one email (IMM-2690).
UPDATE organization_invitations
SET email_attempted_at = sqlc.arg(now)
WHERE id = sqlc.arg(id) AND organization_id = sqlc.arg(organization_id)
  AND expires_at > sqlc.arg(now)::timestamptz
  AND (email_attempted_at IS NULL OR email_attempted_at <= sqlc.arg(cutoff)::timestamptz)
RETURNING id;
