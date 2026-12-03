-- name: GetSessionProfile :one
-- The launch profile a child was dispatched under, as it was resolved then
-- (IMM-2892). No rows: the session runs the default launch.
SELECT session_id, profile, tier, allowed_tools, system_prompt
FROM session_profiles
WHERE session_id = sqlc.arg(session_id);
