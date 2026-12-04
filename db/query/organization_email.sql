-- name: LockOrganizationForEmail :one
-- Locks the organization's row for the rest of the transaction, so two edits
-- of its email backend run one after the other and a secret left out of the
-- second is read from what the first stored. No rows: no such organization.
SELECT id FROM organizations WHERE id = sqlc.arg(id) AND NOT is_install FOR UPDATE;
