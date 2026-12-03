-- +goose Up

-- IMM-2413: a conversation whose next turn waits for a slot of its
-- provider (providers.concurrency_limit) is stored as 'queued', not
-- 'running'.
ALTER TABLE conversations DROP CONSTRAINT conversations_status_check;
ALTER TABLE conversations ADD CONSTRAINT conversations_status_check
    CHECK (status = ANY (ARRAY['running', 'queued', 'idle', 'failed', 'interrupted', 'stopped']));

-- +goose Down

UPDATE conversations SET status = 'running' WHERE status = 'queued';
ALTER TABLE conversations DROP CONSTRAINT conversations_status_check;
ALTER TABLE conversations ADD CONSTRAINT conversations_status_check
    CHECK (status = ANY (ARRAY['running', 'idle', 'failed', 'interrupted', 'stopped']));
