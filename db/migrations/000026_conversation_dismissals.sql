-- +goose Up

-- IMM-2618: a person's "Dismiss" of a failed or interrupted conversation. The
-- Sessions list keeps those two statuses in the active list until the person
-- moves them to History, and the status itself must stay failed or
-- interrupted (a failed conversation is never resumable), so the move is a
-- row here rather than a new status. A dismissal holds only while the
-- conversation is unchanged: a status change sets conversations.updated_at
-- past dismissed_at, so a dismissed interrupted conversation that is resumed
-- and later fails again is back in the active list with no write here. The
-- row goes with the conversation. A separate table, not a column, so
-- conversations (whose queries list their columns) is untouched.
CREATE TABLE conversation_dismissals (
    conversation_id uuid        PRIMARY KEY REFERENCES conversations (id) ON DELETE CASCADE,
    dismissed_at    timestamptz NOT NULL DEFAULT now()
);

-- +goose Down

DROP TABLE conversation_dismissals;
