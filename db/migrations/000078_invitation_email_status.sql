-- +goose Up

-- IMM-2690: creating an invitation emails the invitee. The send never fails
-- the invitation, so its outcome is recorded here: none (no send was
-- attempted, every invitation made before this column), sent, failed, or
-- not_configured (the instance has no mail sender). email_attempted_at is the
-- last attempt, which also paces a resend.
ALTER TABLE organization_invitations
    ADD COLUMN email_status text NOT NULL DEFAULT 'none',
    ADD COLUMN email_attempted_at timestamptz,
    ADD CONSTRAINT organization_invitations_email_status_check
        CHECK ((email_status = ANY (ARRAY['none'::text, 'sent'::text, 'failed'::text, 'not_configured'::text])));

-- +goose Down

ALTER TABLE organization_invitations
    DROP CONSTRAINT organization_invitations_email_status_check,
    DROP COLUMN email_attempted_at,
    DROP COLUMN email_status;
