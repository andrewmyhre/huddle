-- +goose Up

-- IMM-2585: a session opens on its last stretch of events, and older
-- stretches load as the reader scrolls up (ListConversationEventsBefore).
-- The stretch is a time window measured back from an event, so its floor is
-- "the newest event at or before anchor - window": an equality on
-- conversation_id and a range on received_at, read newest first, one row.
-- This index answers that by an index probe whatever the window holds. The
-- primary key (conversation_id, seq) cannot: it would walk every event of
-- the window to find where the window ends, which for a busy session is the
-- scan the feature exists to avoid. seq is last so the order by
-- received_at DESC, seq DESC needs no sort. Not CONCURRENTLY, as 000015:
-- goose runs each migration in a transaction. So the build takes a lock that
-- blocks inserts into conversation_events until it finishes (reads go on). That
-- is acceptable here: the table is small and the data disposable.
CREATE INDEX conversation_events_received_idx
    ON conversation_events (conversation_id, received_at, seq);

-- +goose Down

DROP INDEX conversation_events_received_idx;
