-- +goose Up

-- IMM-2024: ListRequests (the request queue, polled) reads only the open
-- requests: a message still queued, or taken in and not completed. Without
-- an index it scans all of conversation_messages on every poll, and that
-- table only grows. This partial index holds just those rows, in the
-- query's own order (sent_at, conversation_id, n), so the planner reads the
-- open requests in order and stops at the limit.
--
-- The predicate is the union of the query's two arms: arm one is
-- "queued", which implies the first term; arm two is "NOT queued AND
-- consumed_at IS NOT NULL AND completed_at IS NULL", which implies the
-- second. The planner can use the index when each arm of the query's OR
-- implies the index predicate, as here. A message leaves the index when it
-- completes or is unqueued without being taken in (a stopped or failed
-- conversation), so the index stays as small as the live queue.
CREATE INDEX conversation_messages_open_requests
    ON conversation_messages (sent_at, conversation_id, n)
    WHERE queued OR (consumed_at IS NOT NULL AND completed_at IS NULL);

-- +goose Down

DROP INDEX conversation_messages_open_requests;
