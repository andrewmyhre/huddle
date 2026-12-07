-- name: GetSessionResources :one
-- The pod limits a session was launched with, as they were resolved then
-- (IMM-3094): its profile's, overridden by its step's. No rows: the session
-- has none of its own and runs its image's.
SELECT session_id, memory_limit, memory_request, cpu_limit
FROM session_resources
WHERE session_id = sqlc.arg(session_id);

-- name: PutSessionResources :exec
-- Idempotent: a step session that is created again (two servers overlapping)
-- keeps one row.
INSERT INTO session_resources (session_id, memory_limit, memory_request, cpu_limit)
VALUES (sqlc.arg(session_id), sqlc.narg(memory_limit), sqlc.narg(memory_request), sqlc.narg(cpu_limit))
ON CONFLICT (session_id) DO UPDATE
SET memory_limit = EXCLUDED.memory_limit, memory_request = EXCLUDED.memory_request, cpu_limit = EXCLUDED.cpu_limit;
