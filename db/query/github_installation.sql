-- The GitHub App installation an organization holds, changed by GitHub's own
-- `installation` webhook (IMM-2982). Both statements match the installation id
-- as well as the organization, so a late event about an installation the
-- organization no longer holds changes nothing.

-- name: ClearGitHubInstallation :execrows
-- Unbinds the installation: the id, account and suspended flag leave the
-- config, so inbound routing for that installation stops.
UPDATE organization_integrations
SET config = config - 'installation_id' - 'account_login' - 'suspended',
    updated_by = sqlc.arg(updated_by), updated_at = now()
WHERE organization_id = sqlc.arg(organization_id) AND kind = 'github'
  AND config->>'installation_id' = sqlc.arg(installation_id)::text;

-- name: SetGitHubInstallationSuspended :execrows
-- Flags (or unflags) the installation as suspended on GitHub. A row already in
-- the requested state is not matched, so a repeat changes and audits nothing.
UPDATE organization_integrations
SET config = CASE WHEN sqlc.arg(suspended)::boolean THEN jsonb_set(config, '{suspended}', 'true'::jsonb) ELSE config - 'suspended' END,
    updated_by = sqlc.arg(updated_by), updated_at = now()
WHERE organization_id = sqlc.arg(organization_id) AND kind = 'github'
  AND config->>'installation_id' = sqlc.arg(installation_id)::text
  AND COALESCE((config->>'suspended')::boolean, false) IS DISTINCT FROM sqlc.arg(suspended)::boolean;
