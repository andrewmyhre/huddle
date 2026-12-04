-- name: GetSessionGoal :one
-- IMM-3057: a session's goal. No row: it never had one.
SELECT session_id, objective, criteria, status, evidence, reason, updated_by, updated_at
FROM session_goals WHERE session_id = sqlc.arg(session_id);

-- name: SetSessionGoal :one
-- The owner sets or edits the goal: the objective and criteria are replaced
-- and the status goes back to active with no evidence or reason, whatever it
-- was (a cleared, met or blocked goal is set afresh).
INSERT INTO session_goals (session_id, objective, criteria, status, evidence, reason, updated_by)
VALUES (sqlc.arg(session_id), sqlc.arg(objective), sqlc.arg(criteria), 'active', '', '', sqlc.arg(updated_by))
ON CONFLICT (session_id) DO UPDATE
    SET objective = EXCLUDED.objective,
        criteria = EXCLUDED.criteria,
        status = 'active',
        evidence = '',
        reason = '',
        updated_by = EXCLUDED.updated_by,
        updated_at = now()
RETURNING session_id, objective, criteria, status, evidence, reason, updated_by, updated_at;

-- name: ClearSessionGoal :one
-- The owner clears the goal: the status becomes cleared and the objective is
-- kept. No row: the session has no goal.
UPDATE session_goals
SET status = 'cleared', evidence = '', reason = '', updated_by = sqlc.arg(updated_by), updated_at = now()
WHERE session_id = sqlc.arg(session_id)
RETURNING session_id, objective, criteria, status, evidence, reason, updated_by, updated_at;

-- name: RecordSessionGoalOutcome :one
-- The harness records that an active goal is met (with evidence) or blocked
-- (with a reason). expected_updated_at is the updated_at of the goal the report
-- is about: a goal the owner has edited since carries a newer one, so a report
-- for the old goal never lands on the new. No row: the session has no active
-- goal of that version, so a cleared goal is never revived by a late report.
UPDATE session_goals
SET status = sqlc.arg(status),
    evidence = sqlc.arg(evidence),
    reason = sqlc.arg(reason),
    updated_by = sqlc.arg(updated_by),
    updated_at = now()
WHERE session_id = sqlc.arg(session_id) AND status = 'active' AND updated_at = sqlc.arg(expected_updated_at)
RETURNING session_id, objective, criteria, status, evidence, reason, updated_by, updated_at;
