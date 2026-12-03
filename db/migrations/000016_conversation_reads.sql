-- +goose Up

-- IMM-2505: a per-person read marker per conversation, for the Sessions
-- dashboard's idle-with-unread state. seq is the last stored event
-- (conversation_events.seq) the person has seen. A person with no row has
-- seen nothing. The marker is private to the person: every read and write
-- is keyed by user_id, the OIDC subject, and no route lists other people's.
-- The row goes with the conversation.
CREATE TABLE conversation_reads (
    user_id         text        NOT NULL,
    conversation_id uuid        NOT NULL REFERENCES conversations (id) ON DELETE CASCADE,
    seq             bigint      NOT NULL CHECK (seq >= 0),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, conversation_id)
);

-- +goose Down

DROP TABLE conversation_reads;
