-- +goose Up

-- IMM-2956 (epic IMM-2955): a user's own Claude subscriptions, login-only.
-- Huddle never stores a credential in its database: this table is a registry.
-- The credential lives in a per-subscription volume (claude-auth-<id>,
-- volumes/claudeauth.go), written and refreshed only by Claude Code itself,
-- and it is reached by name through server.ClaudeSubscriptionAPI.OpenSubscription.
-- There is deliberately NO credential column here.
--
-- The subscription is private to its user: owner_user_id is the OIDC subject
-- and every query is keyed by it, so no role reads another user's row.
--
-- status is the state of the stored login: pending_login (created, never
-- signed in), active (a login succeeded), signed_out (the user, or Claude Code,
-- ended it) or error (the first login failed). account_email and account_org
-- are what the login reported, kept for display only.
--
-- A re-login of an ACTIVE subscription must not stop it working, so the
-- attempt is recorded apart from the status: login_started_at is set while a
-- login is in progress, login_error_at when the last attempt failed. The login
-- relay (IMM-2961) moves them through the Mark* methods; the transitions are
-- in the queries (db/query/user_claude_subscriptions.sql) and docs/subscriptions.md.
CREATE TABLE user_claude_subscriptions (
    id uuid PRIMARY KEY,
    owner_user_id text NOT NULL REFERENCES users (subject) ON DELETE CASCADE,
    name text,
    is_default boolean NOT NULL DEFAULT false,
    status text NOT NULL DEFAULT 'pending_login',
    account_email text,
    account_org text,
    created_at timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz,
    last_login_at timestamptz,
    login_started_at timestamptz,
    login_error_at timestamptz,
    CONSTRAINT user_claude_subscriptions_status_check CHECK (status IN ('pending_login', 'active', 'signed_out', 'error')),
    CONSTRAINT user_claude_subscriptions_name_check CHECK (name IS NULL OR (char_length(name) BETWEEN 1 AND 64 AND name = btrim(name)))
);

-- A name is optional, and unique per user ignoring case.
CREATE UNIQUE INDEX user_claude_subscriptions_owner_name_key
    ON user_claude_subscriptions (owner_user_id, lower(name)) WHERE name IS NOT NULL;

-- At most one default per user.
CREATE UNIQUE INDEX user_claude_subscriptions_owner_default_key
    ON user_claude_subscriptions (owner_user_id) WHERE is_default;

CREATE INDEX user_claude_subscriptions_owner_idx
    ON user_claude_subscriptions (owner_user_id, created_at);

-- +goose Down

DROP TABLE user_claude_subscriptions;
