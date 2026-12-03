-- name: GetModelCapability :one
SELECT provider_id, model, images, pdfs, source, detected_at
FROM provider_model_capabilities
WHERE provider_id = sqlc.arg(provider_id) AND model = sqlc.arg(model);

-- name: ListModelCapabilitiesOfProvider :many
SELECT provider_id, model, images, pdfs, source, detected_at
FROM provider_model_capabilities
WHERE provider_id = sqlc.arg(provider_id)
ORDER BY model;

-- name: ListModelCapabilitiesOfOrganization :many
-- Every cached capability of an organization's providers, for a project's
-- providers list (one read, never a probe).
SELECT c.provider_id, c.model, c.images, c.pdfs, c.source, c.detected_at
FROM provider_model_capabilities c
JOIN providers p ON p.id = c.provider_id
WHERE p.organization_id = sqlc.arg(organization_id)
ORDER BY c.provider_id, c.model;

-- name: UpsertModelCapability :exec
INSERT INTO provider_model_capabilities (provider_id, model, images, pdfs, source, detected_at)
VALUES (sqlc.arg(provider_id), sqlc.arg(model), sqlc.arg(images), sqlc.arg(pdfs), sqlc.arg(source), now())
ON CONFLICT (provider_id, model) DO UPDATE
SET images = EXCLUDED.images, pdfs = EXCLUDED.pdfs, source = EXCLUDED.source, detected_at = EXCLUDED.detected_at;

-- name: DeleteModelCapabilitiesOfProvider :exec
DELETE FROM provider_model_capabilities WHERE provider_id = sqlc.arg(provider_id);

-- name: DeleteModelCapability :exec
DELETE FROM provider_model_capabilities WHERE provider_id = sqlc.arg(provider_id) AND model = sqlc.arg(model);
