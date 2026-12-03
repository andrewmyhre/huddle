-- name: LockOrganizationForInstructions :one
-- Locks the organization's row for the rest of the transaction, so two edits
-- of its instructions run one after the other and each audit row keeps the
-- text its own edit replaced. No rows: no such organization.
SELECT id FROM organizations WHERE id = sqlc.arg(id) AND NOT is_install FOR UPDATE;

-- name: GetOrganizationInstructions :one
-- No rows: the organization has none.
SELECT organization_id, body, updated_by, updated_at
FROM organization_instructions
WHERE organization_id = sqlc.arg(organization_id);

-- name: UpsertOrganizationInstructions :one
INSERT INTO organization_instructions (organization_id, body, updated_by)
VALUES (sqlc.arg(organization_id), sqlc.arg(body), sqlc.arg(updated_by))
ON CONFLICT (organization_id) DO UPDATE
SET body = excluded.body, updated_by = excluded.updated_by, updated_at = now()
RETURNING organization_id, body, updated_by, updated_at;

-- name: DeleteOrganizationInstructions :execrows
DELETE FROM organization_instructions WHERE organization_id = sqlc.arg(organization_id);

-- name: InsertOrganizationAuditEvent :exec
INSERT INTO organization_audit_events (id, organization_id, actor, kind, action, subject)
VALUES (sqlc.arg(id), sqlc.arg(organization_id), sqlc.arg(actor), sqlc.arg(kind), sqlc.arg(action), sqlc.arg(subject));

-- name: InsertOrganizationInstructionRevision :exec
-- The text an audit event's change replaced.
INSERT INTO organization_instruction_revisions (audit_event_id, previous_body)
VALUES (sqlc.arg(audit_event_id), sqlc.arg(previous_body));

-- name: LongestProjectInstructionsInOrganization :one
-- The most bytes any one project of the organization has in its own
-- instructions, 0 when none has, so the organization's text is only refused
-- when it would overflow the combined cap with some project's.
SELECT coalesce(max(octet_length(pi.body)), 0)::int AS longest
FROM project_instructions pi
JOIN projects p ON p.id = pi.project_id
WHERE p.organization_id = sqlc.arg(organization_id);
