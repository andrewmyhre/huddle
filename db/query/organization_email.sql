-- name: LockOrganizationForEmail :one
-- Locks the organization's row for the rest of the transaction, so two edits
-- of its email backend run one after the other and a secret left out of the
-- second is read from what the first stored. No rows: no such organization.
SELECT id FROM organizations WHERE id = sqlc.arg(id) AND NOT is_install FOR UPDATE;

-- name: GetOrganizationEmailBackend :one
-- No rows: the organization has no email backend.
SELECT organization_id, kind, enabled, sender_address, sender_domain, address_template,
       ses_region, ses_access_key_id, ses_secret_ciphertext,
       smtp_host, smtp_port, smtp_tls, smtp_username, smtp_password_ciphertext,
       updated_by, created_at, updated_at
FROM organization_email_backends
WHERE organization_id = sqlc.arg(organization_id);

-- name: UpsertOrganizationEmailBackend :one
INSERT INTO organization_email_backends (
    organization_id, kind, enabled, sender_address, sender_domain, address_template,
    ses_region, ses_access_key_id, ses_secret_ciphertext,
    smtp_host, smtp_port, smtp_tls, smtp_username, smtp_password_ciphertext, updated_by)
VALUES (
    sqlc.arg(organization_id), sqlc.arg(kind), sqlc.arg(enabled), sqlc.arg(sender_address), sqlc.arg(sender_domain), sqlc.arg(address_template),
    sqlc.narg(ses_region), sqlc.narg(ses_access_key_id), sqlc.narg(ses_secret_ciphertext),
    sqlc.narg(smtp_host), sqlc.narg(smtp_port), sqlc.narg(smtp_tls), sqlc.narg(smtp_username), sqlc.narg(smtp_password_ciphertext), sqlc.arg(updated_by))
ON CONFLICT (organization_id) DO UPDATE
SET kind = excluded.kind, enabled = excluded.enabled, sender_address = excluded.sender_address,
    sender_domain = excluded.sender_domain, address_template = excluded.address_template,
    ses_region = excluded.ses_region, ses_access_key_id = excluded.ses_access_key_id,
    ses_secret_ciphertext = excluded.ses_secret_ciphertext,
    smtp_host = excluded.smtp_host, smtp_port = excluded.smtp_port, smtp_tls = excluded.smtp_tls,
    smtp_username = excluded.smtp_username, smtp_password_ciphertext = excluded.smtp_password_ciphertext,
    updated_by = excluded.updated_by, updated_at = now()
RETURNING organization_id, kind, enabled, sender_address, sender_domain, address_template,
       ses_region, ses_access_key_id, ses_secret_ciphertext,
       smtp_host, smtp_port, smtp_tls, smtp_username, smtp_password_ciphertext,
       updated_by, created_at, updated_at;
