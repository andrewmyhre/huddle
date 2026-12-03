-- Idempotency keys (IMM-2218): see migration 000027. A key older than
-- retention_seconds (7 days) is ignored by every lookup here, and
-- ExpireIdempotencyKeys sets it to NULL.

-- name: CreateSessionWithIdempotencyKey :one
-- CreateSession for a create that carries an idempotency key. A key
-- the creator already holds in the project gives no rows and stores
-- nothing: of two creates racing with one key, the second waits for the
-- first's insert to commit, then gets no rows and answers the first. A
-- holder past retention must be cleared first (ExpireSessionKey).
INSERT INTO sessions (id, project_id, created_by, title, harness_kind, provider_id, provider_name, model, status, single_reply, unattended,
                           idempotency_key, request_hash, image_id, image_reference, subscription_id)
VALUES (sqlc.arg(id), sqlc.arg(project_id), sqlc.arg(created_by), sqlc.arg(title), sqlc.arg(harness_kind), sqlc.narg(provider_id),
        sqlc.arg(provider_name), sqlc.arg(model), sqlc.arg(status), sqlc.arg(single_reply), sqlc.arg(unattended),
        sqlc.arg(idempotency_key), sqlc.arg(request_hash), sqlc.narg(image_id), sqlc.arg(image_reference), sqlc.narg(subscription_id))
ON CONFLICT (project_id, created_by, idempotency_key) WHERE idempotency_key IS NOT NULL DO NOTHING
RETURNING id, project_id, created_by, title, harness_kind, provider_id, provider_name, model, status, summary, created_at, updated_at, generation, single_reply, unattended, idempotency_key, request_hash, image_id, image_reference, parent_session_id, parent_tool_call_id, depth, subscription_id;

-- name: GetSessionByIdempotencyKey :one
-- The session a create with this key made, while the key is kept.
SELECT id, project_id, created_by, title, harness_kind, provider_id, provider_name, model, status, summary, created_at, updated_at, generation, single_reply, unattended, idempotency_key, request_hash, image_id, image_reference, parent_session_id, parent_tool_call_id, depth, subscription_id
FROM sessions
WHERE project_id = sqlc.arg(project_id)
  AND created_by = sqlc.arg(created_by)
  AND idempotency_key = sqlc.arg(idempotency_key)
  AND created_at >= now() - make_interval(secs => sqlc.arg(retention_seconds)::float8);

-- name: ExpireSessionKey :execrows
-- Clears one create key past retention, so a new create can take it.
UPDATE sessions
SET idempotency_key = NULL, request_hash = NULL
WHERE project_id = sqlc.arg(project_id)
  AND created_by = sqlc.arg(created_by)
  AND idempotency_key = sqlc.arg(idempotency_key)
  AND created_at < now() - make_interval(secs => sqlc.arg(retention_seconds)::float8);

-- name: GetSessionMessageByIdempotencyKey :one
-- The stored message a follow-up with this key sent, while the key is kept.
SELECT session_id, n, prompt_id, prompt, sent_at, turn_id, completed_at, success, created_by,
       output_schema, structured_output, error, failure, reply, consumed_at, queued, temperature, fresh, attachments,
       idempotency_key, request_hash, priority
FROM session_messages
WHERE session_id = sqlc.arg(session_id)
  AND idempotency_key = sqlc.arg(idempotency_key)
  AND sent_at >= now() - make_interval(secs => sqlc.arg(retention_seconds)::float8);

-- name: ExpireMessageKey :execrows
-- Clears one follow-up key past retention, so a new message can take it.
-- Not fenced: it changes only a key the API already ignores.
UPDATE session_messages
SET idempotency_key = NULL, request_hash = NULL
WHERE session_id = sqlc.arg(session_id)
  AND idempotency_key = sqlc.arg(idempotency_key)
  AND sent_at < now() - make_interval(secs => sqlc.arg(retention_seconds)::float8);

-- name: ExpireSessionKeys :execrows
-- The hourly sweep's half for create keys past retention.
UPDATE sessions
SET idempotency_key = NULL, request_hash = NULL
WHERE idempotency_key IS NOT NULL
  AND created_at < now() - make_interval(secs => sqlc.arg(retention_seconds)::float8);

-- name: ExpireMessageKeys :execrows
-- The hourly sweep's half for follow-up keys past retention.
UPDATE session_messages
SET idempotency_key = NULL, request_hash = NULL
WHERE idempotency_key IS NOT NULL
  AND sent_at < now() - make_interval(secs => sqlc.arg(retention_seconds)::float8);

-- name: ClearSessionKey :execrows
-- Clears the key of a create that was refused after its row was written
-- (its harness could not launch), so a retry with the key is a new create.
UPDATE sessions
SET idempotency_key = NULL, request_hash = NULL
WHERE id = sqlc.arg(id);
