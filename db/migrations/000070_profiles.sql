-- +goose Up

-- IMM-2890 (epic IMM-2889): named sub-agent profiles ("coder", "reviewer") at
-- three tiers, copying the tiers of skills (migration 000063). A row sits at
-- exactly one tier:
--
--   project_id set      project tier
--   organization_id set organization tier
--   none set            install tier, managed by the Admin
--
-- There is no personal tier and no versioning (owner decision, 2026-11-29).
-- A name is unique within its tier and owner, and the narrowest tier wins a
-- name when a project resolves its profiles (the resolver is IMM-2891).
--
-- provider_id and model say which model the sub-agent runs on. Both may be
-- NULL, meaning "the dispatching session's own"; the pairing rule is the
-- project's (projects_default_model_with_provider): a provider needs a model.
-- A model with no provider means the provider was deleted, so the key nulls
-- provider_id alone, as install_settings does, and the server can refuse "the
-- profile's provider has been deleted" instead of silently using another
-- provider. Whether the project is allowed to use the model is the API's
-- check (IMM-2891), not the table's: allowance changes after a profile is
-- saved.
--
-- allowed_tools is the harness tool names the sub-agent may use. NULL means
-- the launch default; an empty array means no tools. The names are checked by
-- the server, not here, as session_profiles.profile is, so a new tool needs
-- no migration.
CREATE TABLE profiles (
    id uuid NOT NULL,
    project_id uuid,
    organization_id uuid,
    name text NOT NULL,
    description text NOT NULL DEFAULT '',
    provider_id uuid,
    model text,
    allowed_tools text[],
    system_prompt text NOT NULL DEFAULT '',
    created_by text NOT NULL,
    updated_by text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT profiles_pkey PRIMARY KEY (id),
    CONSTRAINT profiles_project_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE,
    CONSTRAINT profiles_organization_fkey FOREIGN KEY (organization_id) REFERENCES organizations(id) ON DELETE CASCADE,
    CONSTRAINT profiles_provider_fkey FOREIGN KEY (provider_id) REFERENCES providers(id) ON DELETE SET NULL (provider_id),
    CONSTRAINT profiles_tier_check CHECK (num_nonnulls(project_id, organization_id) <= 1),
    CONSTRAINT profiles_name_check CHECK (name ~ '^[a-z0-9]+(-[a-z0-9]+)*$' AND char_length(name) <= 64),
    CONSTRAINT profiles_description_check CHECK (char_length(description) <= 1024),
    CONSTRAINT profiles_model_check CHECK (model IS NULL OR char_length(model) BETWEEN 1 AND 200),
    CONSTRAINT profiles_model_with_provider CHECK (provider_id IS NULL OR model IS NOT NULL),
    CONSTRAINT profiles_allowed_tools_check CHECK (allowed_tools IS NULL OR (cardinality(allowed_tools) <= 64 AND array_position(allowed_tools, NULL) IS NULL AND array_position(allowed_tools, '') IS NULL)),
    CONSTRAINT profiles_system_prompt_check CHECK (char_length(system_prompt) <= 32768),
    CONSTRAINT profiles_created_by_check CHECK (created_by <> ''),
    CONSTRAINT profiles_updated_by_check CHECK (updated_by <> '')
);

-- Names are unique per tier: one partial index each, like skills.
CREATE UNIQUE INDEX profiles_project_name ON profiles (project_id, name) WHERE project_id IS NOT NULL;
CREATE UNIQUE INDEX profiles_organization_name ON profiles (organization_id, name) WHERE organization_id IS NOT NULL;
CREATE UNIQUE INDEX profiles_install_name ON profiles (name) WHERE project_id IS NULL AND organization_id IS NULL;
CREATE INDEX profiles_provider ON profiles (provider_id) WHERE provider_id IS NOT NULL;

-- A project switching off a profile it inherits from its organization or the
-- install, as skill_overrides (migration 000066) does for a skill. A row
-- means "this project does not use this profile". A project cannot switch off
-- its own profile (it deletes it instead), and a profile of another
-- organization is not inherited at all; the trigger below is the backstop for
-- both.
CREATE TABLE profile_overrides (
    project_id uuid NOT NULL,
    profile_id uuid NOT NULL,
    created_by text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT profile_overrides_pkey PRIMARY KEY (project_id, profile_id),
    CONSTRAINT profile_overrides_project_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE,
    CONSTRAINT profile_overrides_profile_fkey FOREIGN KEY (profile_id) REFERENCES profiles(id) ON DELETE CASCADE,
    CONSTRAINT profile_overrides_created_by_check CHECK (created_by <> '')
);

CREATE INDEX profile_overrides_profile ON profile_overrides (profile_id);

-- +goose StatementBegin
CREATE FUNCTION profile_overrides_inherited() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    p profiles%ROWTYPE;
    org uuid;
BEGIN
    SELECT * INTO p FROM profiles WHERE id = NEW.profile_id;
    SELECT organization_id INTO org FROM projects WHERE id = NEW.project_id;
    IF p.project_id IS NOT NULL
       OR (p.organization_id IS NOT NULL AND p.organization_id IS DISTINCT FROM org) THEN
        RAISE EXCEPTION 'profile_overrides: profile % is not inherited by project %', NEW.profile_id, NEW.project_id
            USING ERRCODE = 'check_violation', CONSTRAINT = 'profile_overrides_inherited';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER profile_overrides_inherited
    BEFORE INSERT OR UPDATE OF project_id, profile_id ON profile_overrides
    FOR EACH ROW EXECUTE FUNCTION profile_overrides_inherited();

-- +goose Down

DROP TRIGGER profile_overrides_inherited ON profile_overrides;
DROP FUNCTION profile_overrides_inherited();
DROP TABLE profile_overrides;
DROP TABLE profiles;
