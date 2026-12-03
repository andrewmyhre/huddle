-- +goose Up

-- IMM-2730 (plan item 2a of docs/personal-organization.md): an organization's
-- default provider and model, the tier createChoice reads between the
-- project's default and the install's.
--
-- It is a side table keyed by the organization rather than two columns on
-- organizations: every organizations query returns the table's full column
-- list, so new columns would change the row type of each of them and of every
-- caller, for a value only the session create and two routes read. No row,
-- and a row with both columns NULL, both mean "no organization default".
--
-- The rules are install_settings' (migration 000046): a provider needs a
-- model; a model with no provider means the provider was deleted, so the key
-- nulls default_provider_id alone and createChoice can refuse "the default
-- provider has been deleted" instead of falling through to a provider with a
-- different bill. provider_organization_id may be the organization's own or
-- the install row's, so the key can name a provider of either and never one
-- of another organization.
CREATE TABLE organization_settings (
    organization_id uuid PRIMARY KEY REFERENCES organizations(id) ON DELETE CASCADE,
    default_provider_id uuid,
    default_model text,
    provider_organization_id uuid NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT organization_settings_provider_organization CHECK (
        provider_organization_id = organization_id
        OR provider_organization_id = '00000000-0000-4000-8000-0000000000ff'),
    CONSTRAINT organization_settings_default_model_with_provider CHECK (default_provider_id IS NULL OR default_model IS NOT NULL),
    CONSTRAINT organization_settings_default_provider_fkey FOREIGN KEY (default_provider_id, provider_organization_id)
        REFERENCES providers(id, organization_id) ON DELETE SET NULL (default_provider_id)
);

-- +goose Down

DROP TABLE organization_settings;
