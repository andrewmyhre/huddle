-- +goose Up

-- IMM-2468: a project token can hold a chosen set of permissions instead of
-- one of the fixed roles. The set is stored on the token's row as
-- "Resource: Verb" strings (the form a role's rules take in docs/roles.md),
-- and the token's role is then 'Custom'. The row is the token's binding, so
-- the set is read with the token and revoking or expiring the row ends it
-- with no casbin rule to clean up.
--
-- The CHECK ties the two columns together, so a Custom token can never have
-- an empty set (which the guard would read as deny everything, a token that
-- can do nothing) and a fixed-role token can never carry a stray set that
-- the guard would then prefer over the role.
ALTER TABLE project_tokens ADD COLUMN permissions text[];

ALTER TABLE project_tokens DROP CONSTRAINT project_tokens_role_check;
ALTER TABLE project_tokens ADD CONSTRAINT project_tokens_role_check
    CHECK ((role = ANY (ARRAY['Agent Client'::text, 'Project Agent Client'::text, 'Project Files Writer'::text, 'Custom'::text])));
ALTER TABLE project_tokens ADD CONSTRAINT project_tokens_permissions_check
    CHECK (((role = 'Custom'::text) = (permissions IS NOT NULL AND cardinality(permissions) > 0)));

-- +goose Down

DELETE FROM project_tokens WHERE role = 'Custom';
ALTER TABLE project_tokens DROP CONSTRAINT project_tokens_permissions_check;
ALTER TABLE project_tokens DROP CONSTRAINT project_tokens_role_check;
ALTER TABLE project_tokens ADD CONSTRAINT project_tokens_role_check
    CHECK ((role = ANY (ARRAY['Agent Client'::text, 'Project Agent Client'::text, 'Project Files Writer'::text])));
ALTER TABLE project_tokens DROP COLUMN permissions;
