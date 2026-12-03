-- name: LockProjectForInstructions :one
-- Locks the project's row for the rest of the transaction, so two edits of
-- one project's instructions run one after the other and each audit row
-- keeps the text its own edit replaced, and answers its organization
-- (IMM-2567, for the combined cap). No rows: no such project.
SELECT organization_id FROM projects WHERE id = sqlc.arg(id) FOR UPDATE;

-- name: GetProjectInstructions :one
-- No rows: the project has none.
SELECT project_id, body, updated_by, updated_at
FROM project_instructions
WHERE project_id = sqlc.arg(project_id);

-- name: UpsertProjectInstructions :one
INSERT INTO project_instructions (project_id, body, updated_by)
VALUES (sqlc.arg(project_id), sqlc.arg(body), sqlc.arg(updated_by))
ON CONFLICT (project_id) DO UPDATE
SET body = excluded.body, updated_by = excluded.updated_by, updated_at = now()
RETURNING project_id, body, updated_by, updated_at;

-- name: DeleteProjectInstructions :execrows
DELETE FROM project_instructions WHERE project_id = sqlc.arg(project_id);

-- name: InsertProjectInstructionRevision :exec
-- The text an audit event's change replaced.
INSERT INTO project_instruction_revisions (audit_event_id, previous_body)
VALUES (sqlc.arg(audit_event_id), sqlc.arg(previous_body));
