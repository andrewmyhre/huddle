-- +goose Up

-- IMM-2725 (plan item 1a of docs/personal-organization.md): the schema for
-- install-owned providers, design option A.
--
-- The install organization is a reserved organizations row with the fixed id
-- db.InstallOrganizationID, flagged is_install, that owns the providers the
-- Admin registers for the whole install. providers.organization_id stays
-- NOT NULL. This migration does not create the row: until IMM-2726 hides it
-- from every reader of organizations, a row here would show in the Admin's
-- organization list and in the count NewMe reports. The first install
-- provider (plan item 1b) creates it. The CHECK below lets only
-- that one id carry the flag.
ALTER TABLE organizations
    ADD COLUMN is_install boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT organizations_install_id CHECK (NOT is_install OR id = '00000000-0000-4000-8000-0000000000ff');

-- A project's providers and its default provider now name the provider's
-- organization in a column of their own, provider_organization_id, so the
-- key to providers can name a provider of the install organization. Every
-- existing row gets its project's organization, because until now the keys
-- required the provider's organization to equal the project's.
ALTER TABLE project_providers ADD COLUMN provider_organization_id uuid;
UPDATE project_providers SET provider_organization_id = organization_id;
ALTER TABLE project_providers ALTER COLUMN provider_organization_id SET NOT NULL;

ALTER TABLE projects ADD COLUMN provider_organization_id uuid;
UPDATE projects SET provider_organization_id = organization_id;
ALTER TABLE projects ALTER COLUMN provider_organization_id SET NOT NULL;

-- A writer that names no provider organization gets the project's own, which
-- is what every writer meant before this migration (CreateProject,
-- AddProjectProvider, and the fixtures). The NOT NULL is checked after a
-- BEFORE trigger runs. Isolation does not rest on this trigger: the CHECKs
-- and keys below refuse any value but the project's organization or the
-- install's.
-- +goose StatementBegin
CREATE FUNCTION default_provider_organization() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.provider_organization_id IS NULL THEN
        NEW.provider_organization_id := NEW.organization_id;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER project_providers_default_provider_organization
    BEFORE INSERT ON project_providers
    FOR EACH ROW EXECUTE FUNCTION default_provider_organization();

CREATE TRIGGER projects_default_provider_organization
    BEFORE INSERT ON projects
    FOR EACH ROW EXECUTE FUNCTION default_provider_organization();

-- A project may use a provider of its own organization or of the install,
-- never one of another organization.
ALTER TABLE project_providers
    ADD CONSTRAINT project_providers_provider_organization CHECK (
        provider_organization_id = organization_id
        OR provider_organization_id = '00000000-0000-4000-8000-0000000000ff');

ALTER TABLE projects
    ADD CONSTRAINT projects_provider_organization CHECK (
        provider_organization_id = organization_id
        OR provider_organization_id = '00000000-0000-4000-8000-0000000000ff');

-- The keys to providers move from the project's organization to the
-- provider's, under the same names, so providerForeignKeys in
-- server/projects.go keeps matching them. The default keeps its column list:
-- a deleted provider nulls default_provider_id alone and leaves
-- default_model, which createChoice reads as "the default provider has been
-- deleted".
ALTER TABLE project_providers DROP CONSTRAINT project_providers_provider_org_fkey;
ALTER TABLE project_providers
    ADD CONSTRAINT project_providers_provider_org_fkey FOREIGN KEY (provider_id, provider_organization_id)
    REFERENCES providers(id, organization_id) ON DELETE CASCADE;

ALTER TABLE projects DROP CONSTRAINT projects_default_provider_org_fkey;
ALTER TABLE projects
    ADD CONSTRAINT projects_default_provider_org_fkey FOREIGN KEY (default_provider_id, provider_organization_id)
    REFERENCES providers(id, organization_id) ON DELETE SET NULL (default_provider_id);

-- +goose Down

-- The old keys cannot hold a project's use of an install provider, so the
-- down migration refuses while one exists rather than dropping it.
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM project_providers WHERE provider_organization_id <> organization_id)
       OR EXISTS (SELECT 1 FROM projects WHERE default_provider_id IS NOT NULL AND provider_organization_id <> organization_id) THEN
        RAISE EXCEPTION 'a project uses an install provider; remove it from every project before migrating down';
    END IF;
END;
$$;
-- +goose StatementEnd

ALTER TABLE projects DROP CONSTRAINT projects_default_provider_org_fkey;
ALTER TABLE projects
    ADD CONSTRAINT projects_default_provider_org_fkey FOREIGN KEY (default_provider_id, organization_id)
    REFERENCES providers(id, organization_id) ON DELETE SET NULL (default_provider_id);

ALTER TABLE project_providers DROP CONSTRAINT project_providers_provider_org_fkey;
ALTER TABLE project_providers
    ADD CONSTRAINT project_providers_provider_org_fkey FOREIGN KEY (provider_id, organization_id)
    REFERENCES providers(id, organization_id) ON DELETE CASCADE;

DROP TRIGGER projects_default_provider_organization ON projects;
DROP TRIGGER project_providers_default_provider_organization ON project_providers;
DROP FUNCTION default_provider_organization();

ALTER TABLE projects DROP COLUMN provider_organization_id;
ALTER TABLE project_providers DROP COLUMN provider_organization_id;

ALTER TABLE organizations DROP CONSTRAINT organizations_install_id, DROP COLUMN is_install;
