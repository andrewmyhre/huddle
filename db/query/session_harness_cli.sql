-- name: GetSessionHarnessCli :one
-- IMM-3087: the harness CLI image a session's first injected launch ran. No
-- row: the session never ran an injected launch.
SELECT session_id, image, recorded_at
FROM session_harness_cli WHERE session_id = sqlc.arg(session_id);

-- name: RecordSessionHarnessCli :one
-- Records the harness CLI image of the session's first injected launch and
-- returns the recorded row: a session that has one keeps it (the conflict
-- rewrites it to itself), so a resume, or a launch that raced this one, runs
-- the image the session started on.
INSERT INTO session_harness_cli (session_id, image)
VALUES (sqlc.arg(session_id), sqlc.arg(image))
ON CONFLICT (session_id) DO UPDATE SET image = session_harness_cli.image
RETURNING session_id, image, recorded_at;
