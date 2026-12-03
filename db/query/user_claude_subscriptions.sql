-- User Claude subscriptions (IMM-2956): a registry of a user's own
-- subscriptions; the credential is in a volume, never here. Every query is
-- keyed by owner_user_id, so another user's row is simply not found, and
-- nothing here names anyone but the owner (an Admin has no way in).

-- name: ListClaudeSubscriptions :many
SELECT * FROM user_claude_subscriptions
WHERE owner_user_id = sqlc.arg(owner_user_id)
ORDER BY created_at, id;

-- name: GetClaudeSubscription :one
SELECT * FROM user_claude_subscriptions
WHERE owner_user_id = sqlc.arg(owner_user_id) AND id = sqlc.arg(id);

-- name: CountClaudeSubscriptions :one
SELECT count(*) FROM user_claude_subscriptions WHERE owner_user_id = sqlc.arg(owner_user_id);

-- name: InsertClaudeSubscription :one
INSERT INTO user_claude_subscriptions (id, owner_user_id, name, is_default)
VALUES (sqlc.arg(id), sqlc.arg(owner_user_id), sqlc.arg(name), sqlc.arg(is_default))
RETURNING *;

-- name: RenameClaudeSubscription :execrows
UPDATE user_claude_subscriptions SET name = sqlc.narg(name)
WHERE owner_user_id = sqlc.arg(owner_user_id) AND id = sqlc.arg(id);

-- name: ClearClaudeSubscriptionDefault :execrows
-- Run before SetClaudeSubscriptionDefault, so the partial unique index never sees two.
UPDATE user_claude_subscriptions SET is_default = false
WHERE owner_user_id = sqlc.arg(owner_user_id) AND is_default;

-- name: SetClaudeSubscriptionDefault :execrows
UPDATE user_claude_subscriptions SET is_default = sqlc.arg(is_default)
WHERE owner_user_id = sqlc.arg(owner_user_id) AND id = sqlc.arg(id);

-- name: DeleteClaudeSubscription :execrows
DELETE FROM user_claude_subscriptions
WHERE owner_user_id = sqlc.arg(owner_user_id) AND id = sqlc.arg(id);

-- name: TouchClaudeSubscription :execrows
UPDATE user_claude_subscriptions SET last_used_at = now()
WHERE owner_user_id = sqlc.arg(owner_user_id) AND id = sqlc.arg(id);

-- The login relay's transitions (IMM-2961). status is the state of the stored
-- login, and a login attempt never takes an active subscription out of service:
--
--   login started: login_started_at = now, login_error_at cleared; an active
--                  subscription stays active, any other becomes pending_login.
--   active:        status active, account recorded, last_login_at = now, both
--                  attempt columns cleared.
--   error:         login_started_at cleared, login_error_at = now; an active
--                  subscription stays active, any other becomes error.
--   signed out:    status signed_out, account forgotten, both attempt columns
--                  cleared, from any status.

-- name: MarkClaudeSubscriptionLoginStarted :execrows
UPDATE user_claude_subscriptions
SET status = CASE WHEN status = 'active' THEN 'active' ELSE 'pending_login' END,
    login_started_at = now(), login_error_at = NULL
WHERE owner_user_id = sqlc.arg(owner_user_id) AND id = sqlc.arg(id);

-- name: RestoreClaudeSubscriptionLoginMarker :execrows
-- Puts a row back as it was before MarkClaudeSubscriptionLoginStarted (IMM-2960),
-- only while it still holds the marker that call wrote (login_started_at equal
-- to written_started_at), so a login that really started meanwhile is kept.
UPDATE user_claude_subscriptions
SET status = sqlc.arg(status), login_started_at = sqlc.narg(login_started_at), login_error_at = sqlc.narg(login_error_at)
WHERE owner_user_id = sqlc.arg(owner_user_id) AND id = sqlc.arg(id)
  AND login_started_at = sqlc.arg(written_started_at);

-- name: MarkClaudeSubscriptionActive :execrows
UPDATE user_claude_subscriptions
SET status = 'active', account_email = sqlc.narg(account_email), account_org = sqlc.narg(account_org),
    last_login_at = now(), login_started_at = NULL, login_error_at = NULL
WHERE owner_user_id = sqlc.arg(owner_user_id) AND id = sqlc.arg(id);

-- name: MarkClaudeSubscriptionSignedOut :execrows
UPDATE user_claude_subscriptions
SET status = 'signed_out', account_email = NULL, account_org = NULL, login_started_at = NULL, login_error_at = NULL
WHERE owner_user_id = sqlc.arg(owner_user_id) AND id = sqlc.arg(id);

-- name: MarkClaudeSubscriptionSignedOutSince :execrows
-- IMM-2958: a run's failed login marks its subscription signed out only while
-- the subscription is active and has not been signed in again since the run
-- began (since), so a stale error cannot undo a fresh login.
UPDATE user_claude_subscriptions
SET status = 'signed_out', account_email = NULL, account_org = NULL, login_started_at = NULL, login_error_at = NULL
WHERE owner_user_id = sqlc.arg(owner_user_id) AND id = sqlc.arg(id)
  AND status = 'active'
  AND (last_login_at IS NULL OR last_login_at <= sqlc.arg(since)::timestamptz);

-- name: MarkClaudeSubscriptionError :execrows
UPDATE user_claude_subscriptions
SET status = CASE WHEN status = 'active' THEN 'active' ELSE 'error' END,
    login_started_at = NULL, login_error_at = now()
WHERE owner_user_id = sqlc.arg(owner_user_id) AND id = sqlc.arg(id);
