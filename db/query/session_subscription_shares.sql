-- name: GetSessionSubscriptionShare :one
-- IMM-2958: whether the session's owner has opted other participants in to
-- spend the session's subscription. No row: not shared.
SELECT session_id, shared_by, shared_at FROM session_subscription_shares WHERE session_id = sqlc.arg(session_id);

-- name: SetSessionSubscriptionShare :exec
-- The owner opts the session in. Idempotent.
INSERT INTO session_subscription_shares (session_id, shared_by)
VALUES (sqlc.arg(session_id), sqlc.arg(shared_by))
ON CONFLICT (session_id) DO NOTHING;

-- name: DeleteSessionSubscriptionShare :exec
DELETE FROM session_subscription_shares WHERE session_id = sqlc.arg(session_id);
