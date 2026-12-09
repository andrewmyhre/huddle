-- IMM-2030: the links between a workflow's steps. As for the steps, every query
-- names both the workflow and the organization and finds a link only through
-- that pair.

-- name: ListWorkflowStepLinks :many
-- Every link of the workflow, oldest first.
SELECT l.* FROM workflow_step_links l
WHERE l.workflow_id = sqlc.arg(workflow_id)
  AND l.workflow_id IN (SELECT w.id FROM workflows w WHERE w.id = sqlc.arg(workflow_id) AND w.organization_id = sqlc.arg(organization_id))
ORDER BY l.created_at, l.id;

-- name: InsertWorkflowStepLink :one
-- No rows: the from step is not in that workflow of that organization. A target
-- or an answer that does not belong is a foreign key violation, and the same
-- target twice from one output (or a second End) is a unique violation.
INSERT INTO workflow_step_links (id, workflow_id, from_step_id, answer_id, to_step_id, created_by)
SELECT sqlc.arg(id), s.workflow_id, s.id, sqlc.narg(answer_id)::uuid, sqlc.narg(to_step_id)::uuid, sqlc.arg(created_by)
FROM workflow_steps s
WHERE s.id = sqlc.arg(from_step_id) AND s.workflow_id = sqlc.arg(workflow_id)
  AND s.workflow_id IN (SELECT w.id FROM workflows w WHERE w.id = sqlc.arg(workflow_id) AND w.organization_id = sqlc.arg(organization_id))
RETURNING *;

-- name: ListWorkflowStepLinksOfOutput :many
-- The links of one output of a step: its answer, or Any when answer_id is NULL.
SELECT l.* FROM workflow_step_links l
WHERE l.from_step_id = sqlc.arg(from_step_id) AND l.answer_id IS NOT DISTINCT FROM sqlc.narg(answer_id)::uuid
  AND l.workflow_id = sqlc.arg(workflow_id)
  AND l.workflow_id IN (SELECT w.id FROM workflows w WHERE w.id = sqlc.arg(workflow_id) AND w.organization_id = sqlc.arg(organization_id))
ORDER BY l.created_at, l.id;

-- name: ClearWorkflowStepLinkOutput :exec
-- Removes the link of one output of a step: its answer, or Any when answer_id is NULL.
DELETE FROM workflow_step_links l
WHERE l.from_step_id = sqlc.arg(from_step_id) AND l.answer_id IS NOT DISTINCT FROM sqlc.narg(answer_id)::uuid
  AND l.workflow_id = sqlc.arg(workflow_id)
  AND l.workflow_id IN (SELECT w.id FROM workflows w WHERE w.id = sqlc.arg(workflow_id) AND w.organization_id = sqlc.arg(organization_id));

-- name: DeleteWorkflowStepLink :execrows
DELETE FROM workflow_step_links l
WHERE l.id = sqlc.arg(id) AND l.workflow_id = sqlc.arg(workflow_id)
  AND l.workflow_id IN (SELECT w.id FROM workflows w WHERE w.id = sqlc.arg(workflow_id) AND w.organization_id = sqlc.arg(organization_id));
