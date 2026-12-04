-- Inbound integration events (IMM-2997, ADR 0004 section 4). The routing
-- lookups name the kind as a literal so the planner can use the partial
-- unique indexes of migration 000086.

-- name: GetGitHubIntegrationByInstallation :one
-- The enabled GitHub integration bound to an App installation id, compared
-- as text as the index expression does.
SELECT id, organization_id
FROM organization_integrations
WHERE kind = 'github' AND config->>'installation_id' = sqlc.arg(installation_id)::text AND enabled;

-- name: GetSlackIntegrationByTeam :one
-- The enabled Slack integration bound to a Slack team id.
SELECT id, organization_id
FROM organization_integrations
WHERE kind = 'slack' AND config->>'team_id' = sqlc.arg(team_id)::text AND enabled;

-- name: ClaimIntegrationEvent :execrows
-- Claims a delivery for an organization. One row inserted means it is new;
-- zero means it was claimed before (see ReclaimIntegrationEvent).
INSERT INTO integration_event_seen (kind, organization_id, delivery_key)
VALUES (sqlc.arg(kind), sqlc.arg(organization_id), sqlc.arg(delivery_key))
ON CONFLICT (kind, organization_id, delivery_key) DO NOTHING;

-- name: ReclaimIntegrationEvent :execrows
-- Takes over a claim whose handler never finished: not done, and claimed
-- longer ago than stale_seconds. One row means this caller owns it now.
UPDATE integration_event_seen
SET claimed_at = now()
WHERE kind = sqlc.arg(kind) AND organization_id = sqlc.arg(organization_id) AND delivery_key = sqlc.arg(delivery_key)
  AND done_at IS NULL
  AND claimed_at < now() - make_interval(secs => sqlc.arg(stale_seconds)::float8);

-- name: CompleteIntegrationEvent :exec
-- Marks a delivery handled: from now on it is a replay.
UPDATE integration_event_seen SET done_at = now()
WHERE kind = sqlc.arg(kind) AND organization_id = sqlc.arg(organization_id) AND delivery_key = sqlc.arg(delivery_key);

-- name: ForgetIntegrationEvent :exec
-- Removes a claim after its handler failed, so the provider's redelivery is
-- handled and not dropped as a replay.
DELETE FROM integration_event_seen
WHERE kind = sqlc.arg(kind) AND organization_id = sqlc.arg(organization_id) AND delivery_key = sqlc.arg(delivery_key);

-- name: ExpireIntegrationEventsSeen :execrows
-- The sweep: deliveries recorded more than retention_seconds ago.
DELETE FROM integration_event_seen
WHERE claimed_at < now() - make_interval(secs => sqlc.arg(retention_seconds)::float8);
