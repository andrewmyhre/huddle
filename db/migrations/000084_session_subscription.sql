-- +goose Up

-- IMM-2958 (epic IMM-2955): a session can run on its starter's own Claude
-- subscription (user_claude_subscriptions, 000083). subscription_id is that
-- subscription, NULL for every session on a provider. ON DELETE SET NULL: a
-- deleted subscription leaves the session (and its history) behind with
-- neither a subscription nor a provider, so its next launch is refused as that
-- of a session whose provider was deleted.
ALTER TABLE sessions
    ADD COLUMN subscription_id uuid REFERENCES user_claude_subscriptions (id) ON DELETE SET NULL;

-- The per-session opt-in for other participants to spend the owner's
-- subscription (mirrors session_personal_mcp, 000050). A subscription session
-- takes messages only from its owner unless a row is here; the owner is the
-- only one who resumes it either way. It is a table of its own, not a column
-- of sessions, because many queries list the columns of sessions by name, and
-- deleting the session deletes its row.
CREATE TABLE session_subscription_shares (
    session_id uuid NOT NULL,
    shared_by text NOT NULL,
    shared_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT session_subscription_shares_pkey PRIMARY KEY (session_id),
    CONSTRAINT session_subscription_shares_session_fkey FOREIGN KEY (session_id) REFERENCES sessions (id) ON DELETE CASCADE,
    CONSTRAINT session_subscription_shares_shared_by_check CHECK ((shared_by <> ''::text))
);

-- +goose Down

DROP TABLE session_subscription_shares;
ALTER TABLE sessions DROP COLUMN subscription_id;
