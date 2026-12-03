-- +goose Up

-- IMM-2733 (plan item 3a of docs/personal-organization.md): a personal
-- organization is a real organizations row owned by one user. personal_owner
-- holds that user's subject; NULL means a team organization (a plain unique
-- constraint, since NULLs do not collide). The unique constraint is what makes
-- db.OrganizationStore.EnsurePersonalOrganization idempotent and safe under
-- concurrent callers: the index decides, and the loser reads the winner's row.
--
-- The CHECKs: the owner is the creator, and the install organization is never
-- personal.
ALTER TABLE organizations
    ADD COLUMN personal_owner text,
    ADD CONSTRAINT organizations_personal_owner_key UNIQUE (personal_owner),
    ADD CONSTRAINT organizations_personal_owner_created_by CHECK (personal_owner IS NULL OR personal_owner = created_by),
    ADD CONSTRAINT organizations_personal_not_install CHECK (personal_owner IS NULL OR NOT is_install);

-- +goose Down

ALTER TABLE organizations
    DROP CONSTRAINT organizations_personal_not_install,
    DROP CONSTRAINT organizations_personal_owner_created_by,
    DROP CONSTRAINT organizations_personal_owner_key,
    DROP COLUMN personal_owner;
