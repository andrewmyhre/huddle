-- +goose Up

-- IMM-2025: "process next" moves a queued message to the top of its
-- conversation's queue. A conversation sends its queued messages by
-- priority, highest first, then by n (the order they were accepted), so
-- every message keeps priority 0 until someone moves it and a resume
-- keeps the order that was chosen.
ALTER TABLE conversation_messages
    ADD COLUMN priority bigint DEFAULT 0 NOT NULL;

-- +goose Down

ALTER TABLE conversation_messages DROP COLUMN priority;
