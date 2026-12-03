-- name: ListProviders :many
SELECT id, name, kind, base_url, credential_ciphertext, created_at, updated_at, concurrency_limit, allowed_models, run_cap_seconds, inline_attachments, organization_id
FROM providers
WHERE organization_id = sqlc.arg(organization_id)
ORDER BY name;

-- name: GetProvider :one
-- IMM-2239: by (id, organization_id), so a provider id from another
-- organization is no row, the same as an id that does not exist.
SELECT id, name, kind, base_url, credential_ciphertext, created_at, updated_at, concurrency_limit, allowed_models, run_cap_seconds, inline_attachments, organization_id
FROM providers
WHERE id = sqlc.arg(id) AND organization_id = sqlc.arg(organization_id);

-- name: GetProviderByIDInternal :one
-- The one unscoped provider read. Three readers take a provider id that
-- something has already authorized and have no organization to hand: the
-- credential reader (ProviderAPI.Credential), the slot limit reader
-- (NewProviderAPI's limitOf) and the cached upstream listing (loadProvider).
-- The fourth is ProjectAPI.missingProviderEntry, a handler, which uses it only
-- to learn whether an id exists in another organization: it returns existence
-- and never a field or the credential.
SELECT id, name, kind, base_url, credential_ciphertext, created_at, updated_at, concurrency_limit, allowed_models, run_cap_seconds, inline_attachments, organization_id
FROM providers
WHERE id = sqlc.arg(id);

-- name: ListProviderChoices :many
-- What a project may choose from (IMM-2180): each provider's id, name and
-- allowed_models, and nothing else, so the list never reads a credential.
-- IMM-2728: the organization's own providers and the install's, since a
-- project may use an install provider (an unrestricted one lists them all,
-- a restricted one is narrowed by its project_providers).
-- own is the tier (IMM-2731): true for the organization's own provider,
-- false for an install one, as the WHERE leaves no third kind.
SELECT id, name, kind, allowed_models, (organization_id = sqlc.arg(organization_id))::bool AS own
FROM providers
WHERE organization_id = sqlc.arg(organization_id)
   OR organization_id IN (SELECT o.id FROM organizations o WHERE o.is_install)
ORDER BY name, id;

-- name: GetProviderIDByName :one
-- Session create takes a provider's name in place of its id
-- (IMM-2179); names are unique within an organization.
SELECT id
FROM providers
WHERE organization_id = sqlc.arg(organization_id) AND name = sqlc.arg(name);

-- name: GetProviderForUpdate :one
-- PATCH reads, merges and writes inside one transaction; the row lock keeps
-- two concurrent PATCHes from losing each other's change.
SELECT id, name, kind, base_url, credential_ciphertext, created_at, updated_at, concurrency_limit, allowed_models, run_cap_seconds, inline_attachments, organization_id
FROM providers
WHERE id = sqlc.arg(id) AND organization_id = sqlc.arg(organization_id)
FOR UPDATE;

-- name: CreateProvider :one
INSERT INTO providers (id, name, kind, base_url, credential_ciphertext, concurrency_limit, allowed_models, run_cap_seconds, inline_attachments, organization_id)
VALUES (sqlc.arg(id), sqlc.arg(name), sqlc.arg(kind), sqlc.arg(base_url), sqlc.narg(credential_ciphertext), sqlc.narg(concurrency_limit), sqlc.narg(allowed_models), sqlc.narg(run_cap_seconds), sqlc.arg(inline_attachments), sqlc.arg(organization_id))
RETURNING id, name, kind, base_url, credential_ciphertext, created_at, updated_at, concurrency_limit, allowed_models, run_cap_seconds, inline_attachments, organization_id;

-- name: UpdateProvider :one
UPDATE providers
SET name = sqlc.arg(name),
    base_url = sqlc.arg(base_url),
    credential_ciphertext = sqlc.narg(credential_ciphertext),
    concurrency_limit = sqlc.narg(concurrency_limit),
    allowed_models = sqlc.narg(allowed_models),
    run_cap_seconds = sqlc.narg(run_cap_seconds),
    inline_attachments = sqlc.arg(inline_attachments),
    updated_at = now()
WHERE id = sqlc.arg(id) AND organization_id = sqlc.arg(organization_id)
RETURNING id, name, kind, base_url, credential_ciphertext, created_at, updated_at, concurrency_limit, allowed_models, run_cap_seconds, inline_attachments, organization_id;

-- name: DeleteProvider :execrows
DELETE FROM providers
WHERE id = sqlc.arg(id) AND organization_id = sqlc.arg(organization_id);

-- name: GetProviderForProject :one
-- IMM-2728: a provider a project of organization_id may use: one of that
-- organization or one of the install row. Any other organization's is no
-- row, the same as GetProvider.
SELECT id, name, kind, base_url, credential_ciphertext, created_at, updated_at, concurrency_limit, allowed_models, run_cap_seconds, inline_attachments, organization_id
FROM providers
WHERE providers.id = sqlc.arg(id)
  AND (providers.organization_id = sqlc.arg(organization_id)
       OR providers.organization_id IN (SELECT o.id FROM organizations o WHERE o.is_install));

-- name: GetInstallSettings :one
-- The install-wide default; no row is no default.
SELECT default_provider_id, default_model, updated_at
FROM install_settings
WHERE singleton;

-- name: SetInstallDefault :one
-- Both null clears it. The caller checks the pair and the provider's tier;
-- the table's CHECK and key hold the rest.
INSERT INTO install_settings (singleton, default_provider_id, default_model)
VALUES (true, sqlc.narg(default_provider_id), sqlc.narg(default_model))
ON CONFLICT (singleton) DO UPDATE
SET default_provider_id = excluded.default_provider_id,
    default_model = excluded.default_model,
    updated_at = now()
RETURNING default_provider_id, default_model, updated_at;

-- name: GetOrganizationSettings :one
-- IMM-2730: an organization's default provider and model; no row is no
-- default.
SELECT default_provider_id, default_model, updated_at
FROM organization_settings
WHERE organization_id = sqlc.arg(organization_id);

-- name: SetOrganizationDefault :one
-- Both null clears it. The caller checks the pair and that the provider is
-- the organization's or the install's; the table's CHECK and key hold the
-- rest. provider_organization_id is derived on every write, as UpdateProject
-- derives its own: the provider's organization when it is this one or the
-- install, else (no default, or a provider that is neither) this one, which
-- the key then refuses a provider of another organization with.
INSERT INTO organization_settings (organization_id, default_provider_id, default_model, provider_organization_id)
VALUES (sqlc.arg(organization_id), sqlc.narg(default_provider_id), sqlc.narg(default_model), COALESCE((
    SELECT p.organization_id FROM providers p
    WHERE p.id = sqlc.narg(default_provider_id)
      AND (p.organization_id = sqlc.arg(organization_id)
           OR p.organization_id IN (SELECT o.id FROM organizations o WHERE o.is_install))
), sqlc.arg(organization_id)))
ON CONFLICT (organization_id) DO UPDATE
SET default_provider_id = excluded.default_provider_id,
    default_model = excluded.default_model,
    provider_organization_id = excluded.provider_organization_id,
    updated_at = now()
RETURNING default_provider_id, default_model, updated_at;
