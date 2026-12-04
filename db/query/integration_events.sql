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

-- name: MarkIntegrationEventSeen :execrows
-- Records a delivery. One row inserted means it is new; zero means a replay.
INSERT INTO integration_event_seen (kind, delivery_key)
VALUES (sqlc.arg(kind), sqlc.arg(delivery_key))
ON CONFLICT (kind, delivery_key) DO NOTHING;

-- name: ForgetIntegrationEvent :exec
-- Removes a delivery's record after its handler failed, so the provider's
-- redelivery is handled and not dropped as a replay.
DELETE FROM integration_event_seen
WHERE kind = sqlc.arg(kind) AND delivery_key = sqlc.arg(delivery_key);

-- name: ExpireIntegrationEventsSeen :execrows
-- The sweep: deliveries recorded more than retention_seconds ago.
DELETE FROM integration_event_seen
WHERE received_at < now() - make_interval(secs => sqlc.arg(retention_seconds)::float8);
