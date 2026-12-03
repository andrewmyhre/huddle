-- +goose Up

-- IMM-2849: a limit on how many projects an organization may hold. Since
-- IMM-2841 a custom organization token holding Projects: Create makes
-- projects, each with two volume claims, and a person could always loop a
-- create, so the limit applies to every creator.
--
-- It is a column on organization_settings (migration 000048), the side table
-- keyed by the organization, for the reason that table gives: a column on
-- organizations would change the row type of every organizations query. NULL,
-- and no row at all, both mean the install default (db.DefaultProjectLimit,
-- 50). Only the install Admin sets it. An organization that already holds more
-- projects than its limit is not touched: a create is refused until it is
-- under the limit again, and nothing is deleted. 0 refuses every create.
ALTER TABLE organization_settings ADD COLUMN project_limit integer;
ALTER TABLE organization_settings ADD CONSTRAINT organization_settings_project_limit_check
    CHECK (project_limit IS NULL OR (project_limit >= 0 AND project_limit <= 100000));

-- +goose Down

ALTER TABLE organization_settings DROP CONSTRAINT organization_settings_project_limit_check;
ALTER TABLE organization_settings DROP COLUMN project_limit;
