-- The integration outbox (IMM-2998, ADR 0004 section 6). Every time is an
-- argument rather than now(), so a test sets the clock and a worker and the
-- sweeper agree on one.

-- name: EnqueueIntegrationOutbox :one
-- For an event that is not a session status change (those are written by the
-- sessions_status_outbox trigger, in the status write's own transaction). Call
-- it on the same transaction as the change it reports.
INSERT INTO integration_outbox (organization_id, project_id, session_id, kind, actor_user_id, payload, next_attempt_at)
VALUES (sqlc.arg(organization_id), sqlc.narg(project_id), sqlc.narg(session_id), sqlc.arg(kind), sqlc.narg(actor_user_id), sqlc.arg(payload), sqlc.arg(now))
RETURNING *;

-- name: ClaimIntegrationOutbox :many
-- One statement claims up to batch due rows: FOR UPDATE SKIP LOCKED skips a
-- row another worker's claim holds, so two workers (or two pods during a
-- rollout) never take the same row. The claim stamps a lease and counts the
-- attempt, so a worker that dies after claiming has still used one.
UPDATE integration_outbox
SET attempts = attempts + 1, locked_until = sqlc.arg(lease_until)
WHERE id IN (
    SELECT o.id FROM integration_outbox o
    WHERE o.delivered_at IS NULL AND o.dead_at IS NULL AND o.locked_until IS NULL
      AND o.next_attempt_at <= sqlc.arg(now)
    ORDER BY o.next_attempt_at, o.id
    LIMIT sqlc.arg(batch)
    FOR UPDATE SKIP LOCKED)
  AND delivered_at IS NULL AND dead_at IS NULL AND locked_until IS NULL
RETURNING *;

-- name: ExtendIntegrationOutboxLease :execrows
-- Called just before a claimed row is delivered, so each row has its own full
-- lease however long the batch ahead of it took. It succeeds only while the
-- worker still holds the lease it was given (held); 0 rows means the lease was
-- lost (swept and claimed by another worker) and the row must be dropped.
UPDATE integration_outbox
SET locked_until = sqlc.arg(until)
WHERE id = sqlc.arg(id) AND locked_until = sqlc.arg(held) AND delivered_at IS NULL AND dead_at IS NULL;

-- name: MarkIntegrationOutboxDelivered :execrows
-- Guarded by the lease this worker holds: 0 rows means it was lost.
UPDATE integration_outbox
SET delivered_at = sqlc.arg(now), locked_until = NULL, last_error = ''
WHERE id = sqlc.arg(id) AND delivered_at IS NULL AND locked_until = sqlc.arg(lease);

-- name: FailIntegrationOutbox :execrows
-- A failed delivery, guarded by the lease this worker holds (0 rows: lost): free the row for next_attempt_at, or, when dead, give it
-- up (dead_at) and keep it for the retention window.
UPDATE integration_outbox
SET locked_until = NULL,
    last_error = sqlc.arg(last_error),
    next_attempt_at = sqlc.arg(next_attempt_at),
    dead_at = CASE WHEN sqlc.arg(dead)::boolean THEN sqlc.arg(now)::timestamptz ELSE NULL END
WHERE id = sqlc.arg(id) AND delivered_at IS NULL AND locked_until = sqlc.arg(lease);

-- name: DeadLetterExpiredIntegrationOutbox :execrows
-- A lease that ran out on a row already at its attempt cap: the worker that
-- held it died on the last try, so the row is given up rather than retried.
UPDATE integration_outbox
SET dead_at = sqlc.arg(now), locked_until = NULL, last_error = 'lease expired on the last attempt'
WHERE delivered_at IS NULL AND dead_at IS NULL
  AND locked_until IS NOT NULL AND locked_until < sqlc.arg(now)
  AND attempts >= sqlc.arg(max_attempts);

-- name: ReleaseExpiredIntegrationOutbox :execrows
-- A lease that ran out under the cap: the worker is presumed dead, so the
-- row is due again.
UPDATE integration_outbox
SET locked_until = NULL, next_attempt_at = sqlc.arg(now), last_error = 'lease expired'
WHERE delivered_at IS NULL AND dead_at IS NULL
  AND locked_until IS NOT NULL AND locked_until < sqlc.arg(now)
  AND attempts < sqlc.arg(max_attempts);

-- name: DeleteExpiredIntegrationOutbox :execrows
-- Retention: delivered rows after delivered_before, everything else
-- (undelivered and dead-lettered) after undelivered_before, by creation.
DELETE FROM integration_outbox
WHERE (delivered_at IS NOT NULL AND delivered_at < sqlc.arg(delivered_before))
   OR (delivered_at IS NULL AND created_at < sqlc.arg(undelivered_before));

-- name: GetIntegrationOutbox :one
SELECT * FROM integration_outbox WHERE id = sqlc.arg(id);
