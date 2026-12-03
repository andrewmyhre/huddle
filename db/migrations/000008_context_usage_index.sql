-- +goose Up

-- IMM-2455: the conversation read takes the newest context_usage event of
-- a conversation (LatestConversationContextUsage). Without this the scan
-- walks the conversation's events backwards past every other kind, all of
-- them for a conversation that never had a reading, on every read. Partial,
-- so only the readings are indexed. Not CONCURRENTLY: goose runs each
-- migration in a transaction, and the build locks only conversation_events
-- writes while it runs.
CREATE INDEX conversation_events_context_usage_idx
    ON conversation_events (conversation_id, seq DESC)
    WHERE kind = 'context_usage';

-- +goose Down

DROP INDEX conversation_events_context_usage_idx;
