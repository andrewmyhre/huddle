-- +goose Up

-- IMM-2728 (plan item 1c of docs/personal-organization.md): the install-wide
-- default provider and model, the last tier createChoice falls back to. One
-- row (the singleton column is the key and is always true); no row, and a
-- row with both columns NULL, both mean "no install default".
--
-- The pairing rule is the project's (projects_default_model_with_provider):
-- a provider needs a model. A model with no provider means the provider was
-- deleted: the key nulls default_provider_id alone, as projects'
-- does, so createChoice can refuse "the default provider has been deleted"
-- instead of falling through to a provider with a different bill.
--
-- provider_organization_id is pinned to the install organization, so the key
-- to providers can only name a provider of the install row, never an
-- organization's.
CREATE TABLE install_settings (
    singleton boolean PRIMARY KEY DEFAULT true,
    default_provider_id uuid,
    default_model text,
    provider_organization_id uuid NOT NULL DEFAULT '00000000-0000-4000-8000-0000000000ff',
    updated_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT install_settings_singleton CHECK (singleton),
    CONSTRAINT install_settings_provider_organization CHECK (provider_organization_id = '00000000-0000-4000-8000-0000000000ff'),
    CONSTRAINT install_settings_default_model_with_provider CHECK (default_provider_id IS NULL OR default_model IS NOT NULL),
    CONSTRAINT install_settings_default_provider_fkey FOREIGN KEY (default_provider_id, provider_organization_id)
        REFERENCES providers(id, organization_id) ON DELETE SET NULL (default_provider_id)
);

-- +goose Down

DROP TABLE install_settings;
